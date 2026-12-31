package redact

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Suspicion is why a text that people write by hand may hold a secret.
type Suspicion struct {
	Line  int  // from 1
	Known bool // one of the values given, and not just something that looks like one
}

var (
	// The password in an address, and in a curl command, up to the next command.
	addressLogin = regexp.MustCompile(`://[^/\s:@]*:([^/\s@]+)@`)
	curlLogin    = regexp.MustCompile(`\bcurl\b(?:[^\n;|&]|[;|&][^\s;|&]|\\\n)*?\s(?:-u|--user)[ =]*(?:` +
		`'[^':\n]*:([^'\n]+)'|"[^":\n]*:([^"\n]+)"|[^\s:]*:["']?([^\s"']+))`)
	// The forms of common keys.
	keyForms = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY` +
		`|(?i:\b(?:bearer|basic)\s+[A-Za-z0-9._~+/=-]{16,})` +
		`|\b(?:sk|pk|rk)[-_][A-Za-z0-9_-]{16,}` +
		`|\bgh[a-z]_[A-Za-z0-9]{16,}|\bgithub_pat_[A-Za-z0-9_]{16,}|\bglpat-[A-Za-z0-9_-]{16,}` +
		`|\bxox[a-z]-[A-Za-z0-9-]{10,}|\b(?:AKIA|ASIA)[0-9A-Z]{16}\b|\bAIza[A-Za-z0-9_-]{30,}` +
		`|\bnpm_[A-Za-z0-9]{20,}|\bhf_[A-Za-z0-9]{20,}|\beyJ[A-Za-z0-9_-]{10,}\.`)
	// A name for a secret, and what it is said to be.
	named = regexp.MustCompile("(?i)(pass(?:word|wd|phrase|code)?|pwd|pin|secret|token|credentials?|(?:api|access|private|auth)[ _-]?key)[\\w-]*[\"'`*]*\\s*(=|:|\\bis\\b)[ \\t\"'`*]*([^\\s\"'`*]+)")
	// What stands between quotes for a password to fill in.
	fillIn = regexp.MustCompile(`(?i)^(?:(?:your|enter|insert)\b[ \w-]*\b)?(?:password|passphrase|passcode|pin)(?: here)?$`)
	// A long word of letters and digits. The IDs of threads have hyphens.
	longWord = regexp.MustCompile(`[A-Za-z0-9+]{20,}`)
	// What stands before a hash that is no secret.
	hashOf = regexp.MustCompile("(?i)(?:\\b(?:commit|revision|rev|sha)[ \\t:=]+[\"'`]?|/commit/|\\bsha256:)$")
	hash   = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
	// Instead of the password of a login: $NAME, <name>, {{name}} or %NAME%.
	variable = regexp.MustCompile(`^(?:\$[({]?[A-Za-z_]\w*[)}]*|<[\w.-]+>|\{\{[\w.-]+\}\}|%\w+%)$`)
	// Instead of a secret: $NAME, <name>, {{name}}, [name], (name), %NAME%, a path
	// or a flag.
	placeholder = regexp.MustCompile(`^(?:\$[({]?[A-Za-z_]\w*[)}]*|<[\w.-]+>|<[A-Za-z_-]+|\{+[\w.-]+\}+|\{+[A-Za-z_.-]*|\[[A-Za-z_ -]*\]?|\([A-Za-z_ -]*\)?|%\w+%|~?(?:/[\w.@-]+){2,}/?|~?/[A-Za-z_.-]+/?|--?[A-Za-z][A-Za-z-]*)$`)
)

// Suspect looks for secrets in text, such as instructions for agents: one of
// known, or what looks like a login. It says nothing about ordinary sentences on
// how to treat secrets. A password that is a plain word within a sentence can't
// be told from one.
func Suspect(text string, known []string) (Suspicion, bool) {
	first := func(at int) int { return 1 + strings.Count(text[:at], "\n") }
	for _, value := range known {
		if at := indexKnown(text, strings.TrimSpace(value)); at >= 0 {
			return Suspicion{Line: first(at), Known: true}, true
		}
	}
	at := -1
	note := func(i int) {
		if at < 0 || i < at {
			at = i
		}
	}
	if m := keyForms.FindStringIndex(text); m != nil {
		note(m[0])
	}
	for _, m := range addressLogin.FindAllStringSubmatchIndex(text, -1) {
		if !variable.MatchString(text[m[2]:m[3]]) {
			note(m[0])
		}
	}
	for _, m := range curlLogin.FindAllStringSubmatchIndex(text, -1) {
		password := text[max(m[2], m[4], m[6]):max(m[3], m[5], m[7])]
		if m[6] >= 0 && !strings.HasPrefix(text[m[7]:], `"`) && !strings.HasPrefix(text[m[7]:], "'") {
			password = strings.TrimRight(password, "`.,;") // Not quoted, so of the sentence.
		}
		if !variable.MatchString(password) {
			note(m[0])
		}
	}
	for from := 0; ; {
		m := named.FindStringSubmatchIndex(text[from:])
		if m == nil {
			break
		}
		part := text[from:]
		rest, _, _ := strings.Cut(part[m[7]:], "\n")
		// Between quotes, a password can have spaces.
		quote := part[m[6]-1]
		quoted := false
		if strings.IndexByte("\"'`", quote) >= 0 {
			var phrase string
			phrase, _, quoted = strings.Cut(rest, string(quote))
			quoted = quoted && !fillIn.MatchString(part[m[6]:m[7]]+phrase)
		}
		if looksSecret(strings.ToLower(part[m[2]:m[3]]), part[m[4]:m[5]], part[m[6]:m[7]], rest, quoted) {
			note(from + m[0])
			break
		}
		from += m[3] // What it is said to be can be the next name.
	}
	for _, m := range longWord.FindAllStringIndex(text, -1) {
		word := text[m[0]:m[1]]
		if hash.MatchString(word) && hashOf.MatchString(text[max(0, m[0]-32):m[0]]) {
			continue
		}
		if letters, digits := mix(word); letters && digits {
			note(m[0])
		}
	}
	if at < 0 {
		return Suspicion{}, false
	}
	return Suspicion{Line: first(at)}, true
}

// indexKnown finds a saved value in text. A short one, such as a PIN, counts only
// as a whole word, and one of three characters or fewer is in any text.
func indexKnown(text, value string) int {
	if len(value) < 4 {
		return -1
	}
	if len(value) >= MinLength {
		return strings.Index(text, value)
	}
	inWord := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
	for from := 0; ; {
		at := strings.Index(text[from:], value)
		if at < 0 {
			return -1
		}
		at += from
		before, _ := utf8.DecodeLastRuneInString(text[:at])
		after, _ := utf8.DecodeRuneInString(text[at+len(value):])
		if !inWord(before) && !inWord(after) {
			return at
		}
		from = at + 1
	}
}

// looksSecret reports whether "name op value rest" gives a secret away.
func looksSecret(name, op, value, rest string, quoted bool) bool {
	value = strings.TrimRight(value, ".,;:!?)")
	if value == "" || placeholder.MatchString(value) {
		return false
	}
	letters, digits := mix(value)
	password := slices.Contains([]string{"password", "passwd", "passphrase", "passcode", "pass", "pwd", "pin"}, name)
	switch {
	case letters && digits && len(value) >= 6, op == "=" && len(value) >= MinLength:
		return true
	case password && (quoted || digits && len(value) >= 4):
		return true
	}
	// "Password: hunter" and nothing after it.
	return password && op != "is" && strings.Trim(rest, "\"'`*.,;:!?) \t\r") == ""
}

func mix(s string) (letters, digits bool) {
	return strings.ContainsFunc(s, unicode.IsLetter), strings.ContainsFunc(s, unicode.IsDigit)
}
