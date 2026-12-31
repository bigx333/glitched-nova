package redact

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Suspicion is why a text that people write by hand may hold a secret.
type Suspicion struct {
	Line  int  // from 1
	Known bool // one of the values given, and not just something that looks like one
}

var (
	// The forms of common keys and logins.
	keyForms = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY` +
		`|://[^/\s:@]*:[^/\s@]+@` +
		`|(?i:\b(?:bearer|basic)\s+[A-Za-z0-9._~+/=-]{16,})` +
		`|\b(?:sk|pk|rk)[-_][A-Za-z0-9_-]{16,}` +
		`|\bgh[a-z]_[A-Za-z0-9]{16,}|\bgithub_pat_[A-Za-z0-9_]{16,}|\bglpat-[A-Za-z0-9_-]{16,}` +
		`|\bxox[a-z]-[A-Za-z0-9-]{10,}|\b(?:AKIA|ASIA)[0-9A-Z]{16}\b|\bAIza[A-Za-z0-9_-]{30,}` +
		`|\bnpm_[A-Za-z0-9]{20,}|\bhf_[A-Za-z0-9]{20,}|\beyJ[A-Za-z0-9_-]{10,}\.`)
	// A name for a secret, and what it is said to be.
	named = regexp.MustCompile("(?i)(pass(?:word|wd|phrase|code)?|pwd|pin|secret|token|credentials?|(?:api|access|private|auth)[ _-]?key)[\\w-]*[\"'`*]*\\s*(=|:|\\bis\\b)[ \\t\"'`*]*([^\\s\"'`*]+)([^\\n]*)")
	// A long word of letters and digits. The IDs of threads have hyphens.
	longWord = regexp.MustCompile(`[A-Za-z0-9+]{20,}`)
)

// Suspect looks for secrets in text, such as instructions for agents: one of
// known, or what looks like a login. It says nothing about ordinary sentences on
// how to treat secrets. A password that is a plain word within a sentence can't
// be told from one.
func Suspect(text string, known []string) (Suspicion, bool) {
	first := func(at int) int { return 1 + strings.Count(text[:at], "\n") }
	for _, value := range known {
		if value = strings.TrimSpace(value); len(value) >= MinLength {
			if at := strings.Index(text, value); at >= 0 {
				return Suspicion{Line: first(at), Known: true}, true
			}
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
	for _, m := range named.FindAllStringSubmatchIndex(text, -1) {
		name, op, value, rest := strings.ToLower(text[m[2]:m[3]]), text[m[4]:m[5]], text[m[6]:m[7]], text[m[8]:m[9]]
		if looksSecret(name, op, value, rest) {
			note(m[0])
		}
	}
	for _, m := range longWord.FindAllStringIndex(text, -1) {
		if letters, digits := mix(text[m[0]:m[1]]); letters && digits {
			note(m[0])
		}
	}
	if at < 0 {
		return Suspicion{}, false
	}
	return Suspicion{Line: first(at)}, true
}

// looksSecret reports whether "name op value rest" gives a secret away.
func looksSecret(name, op, value, rest string) bool {
	value = strings.TrimRight(value, ".,;:!?)")
	if value == "" || strings.ContainsAny(value[:1], "$<{[(%/#-") { // a placeholder, a path or a flag
		return false
	}
	letters, digits := mix(value)
	password := slices.Contains([]string{"password", "passwd", "passphrase", "passcode", "pass", "pwd", "pin"}, name)
	switch {
	case letters && digits && len(value) >= 6, op == "=" && len(value) >= MinLength:
		return true
	case password && digits && len(value) >= 4:
		return true
	}
	// "Password: hunter" and nothing after it.
	return password && op != "is" && strings.Trim(rest, "\"'`*.,;:!?) \t\r") == ""
}

func mix(s string) (letters, digits bool) {
	return strings.ContainsFunc(s, unicode.IsLetter), strings.ContainsFunc(s, unicode.IsDigit)
}
