// Package redact hides secrets in text, for the daemon and for the apps.
package redact

import (
	"bytes"
	"cmp"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

// MinLength is the shortest value Text hides: a shorter one, such as a PIN,
// would hide unrelated short strings throughout a transcript.
const MinLength = 8

// Text replaces each of values in s, MinLength bytes or longer, with
// its name in brackets, longest first, so a value contained inside another
// matches the longer one. It finds them as JSON writes them too.
func Text(s string, values map[string]string) string {
	s, _ = redact(s, values, false)
	return s
}

// Stream is Text for streaming text: it returns the redacted prefix
// safe to emit now, and keeps back any trailing suffix that could be the
// beginning of a secret value for the next chunk. When final is true, all
// remaining text is flushed.
func Stream(s string, values map[string]string, final bool) (shown, kept string) {
	return redact(s, values, !final)
}

// minCut is the shortest piece of a secret that Cut and Tail hide.
// Shorter ones say little, and are part of many words.
const minCut = 6

// Cut is Text for text that may have been cut to a length, with "..."
// for the rest: the cut may have gone through a secret, whose beginning is
// then hidden too.
func Cut(s string, values map[string]string) string {
	body, cut := strings.CutSuffix(s, "...")
	if at, name := cutAt(body, values); cut && name != "" {
		return Text(body[:at], values) + "[" + name + "]..."
	}
	return Text(s, values)
}

// Part is Text for text that isn't complete yet, or was cut, with a mark for the
// rest or without: the beginning of a secret at its end is hidden too.
func Part(s string, values map[string]string) string {
	if at, name, mark := partAt(s, values); name != "" {
		return Text(s[:at], values) + "[" + name + "]" + mark
	}
	return Text(s, values)
}

// EndsIn reports whether Part hides the end of s. It needs the original: a value
// that Text has replaced may be a part of the one that s ends in.
func EndsIn(s string, values map[string]string) bool {
	_, name, _ := partAt(s, values)
	return name != ""
}

// partAt is cutAt for text that may end in a mark for the rest, or in a secret
// that has the same characters.
func partAt(s string, values map[string]string) (at int, name, mark string) {
	at, name = cutAt(s, values)
	for _, m := range []string{"...", "…"} {
		if body, cut := strings.CutSuffix(s, m); cut {
			if i, n := cutAt(body, values); n != "" && (name == "" || i < at) {
				at, name, mark = i, n, m
			}
		}
	}
	return at, name, mark
}

// cutAt finds the secret that s ends in, and where to cut s so that neither a
// part of it is left nor one of a whole secret that overlaps it. The name is
// blank if there is none.
func cutAt(s string, values map[string]string) (at int, name string) {
	hidden := hiddenValues(values)
	for ; at < len(s) && name == ""; at++ {
		for _, h := range hidden {
			if _, begun := find(s[at:], h.value); begun >= minCut {
				name = h.name
				break
			}
		}
	}
	if name == "" {
		return len(s), ""
	}
	at--
	for i := at - 1; i >= 0; i-- {
		for _, h := range hidden {
			if end, _ := find(s[i:], h.value); i+end > at {
				at = i
			}
		}
	}
	return at, name
}

// JSONEndsIn is EndsIn for each text in a JSON document.
func JSONEndsIn(raw json.RawMessage, values map[string]string) bool {
	return anyText(raw, func(s string) bool { return EndsIn(s, values) })
}

// CutIn looks for what JSONEndsIn finds. If there is any, hide is Text for other
// texts that quote the document: it hides those beginnings of secrets too,
// wherever they are.
func CutIn(raw json.RawMessage, values map[string]string) (hide func(string) string, found bool) {
	hidden := hiddenValues(values)
	anyText(raw, func(s string) bool {
		if at, name, mark := partAt(s, values); name != "" {
			// Who quotes it may have trimmed it.
			if end := strings.TrimSpace(strings.TrimSuffix(s[at:], mark)); end != "" {
				hidden, found = append(hidden, secret{name, end}), true
			}
		}
		return false
	})
	longestFirst(hidden)
	return func(s string) string {
		s, _ = redactAll(s, hidden, false)
		return s
	}, found
}

// anyText reports whether is holds for a key, a text or a number in a JSON
// document, also in one of which a parser drops the first, as in
// {"a":"x","a":"y"}. What isn't JSON is one text.
func anyText(raw json.RawMessage, is func(string) bool) bool {
	if !json.Valid(raw) {
		return is(string(raw))
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	for {
		tok, err := d.Token()
		if err != nil {
			return false
		}
		switch v := tok.(type) {
		case string:
			if in, ok := nested(v); ok && anyText(in, is) || !ok && is(v) {
				return true
			}
		case json.Number:
			if is(v.String()) {
				return true
			}
		}
	}
}

// nested returns the JSON document that s is, if it is one.
func nested(s string) (json.RawMessage, bool) {
	in := json.RawMessage(strings.TrimSpace(s))
	return in, len(in) > 0 && (in[0] == '{' || in[0] == '[') && json.Valid(in)
}

// Tail is Text for text of which only the end was kept: it may begin
// in the middle of a secret, whose end is then hidden too, or of an escape in it.
func Tail(s string, values map[string]string) string {
	s = Text(s, values)
	for _, h := range hiddenValues(values) {
		for n := min(len(h.value)-1, len(s)); n >= minCut; n-- {
			for skip := 0; skip <= min(maxEscape, len(s)-1); skip++ {
				if skip > 0 && !strings.ContainsRune(`\"/bfnrtu0123456789abcdefABCDEF`, rune(s[skip-1])) {
					break
				}
				if end, _ := find(s[skip:], h.value[len(h.value)-n:]); end > 0 {
					return "[" + h.name + "]" + s[skip+end:]
				}
			}
		}
	}
	return s
}

// maxEscape is longer than what JSON writes for one character, which is up to
// two escapes with their backslashes escaped again.
const maxEscape = 32

type secret struct{ name, value string }

// hiddenValues returns the values long enough to hide, longest first.
func hiddenValues(values map[string]string) []secret {
	var hidden []secret
	for _, name := range slices.Sorted(maps.Keys(values)) {
		if v := values[name]; len(v) >= MinLength {
			hidden = append(hidden, secret{name, v})
		}
	}
	longestFirst(hidden)
	return hidden
}

func longestFirst(hidden []secret) {
	slices.SortStableFunc(hidden, func(a, b secret) int { return cmp.Compare(len(b.value), len(a.value)) })
}

func redact(s string, values map[string]string, hold bool) (string, string) {
	return redactAll(s, hiddenValues(values), hold)
}

func redactAll(s string, hidden []secret, hold bool) (string, string) {
	if len(hidden) == 0 {
		return s, ""
	}
	var out strings.Builder
	i := 0
	for i < len(s) {
		if hold && slices.ContainsFunc(hidden, func(h secret) bool {
			_, begun := find(s[i:], h.value)
			return begun >= 0
		}) {
			break // More streamed text could complete it.
		}
		matched := false
		for _, h := range hidden {
			if end, _ := find(s[i:], h.value); end > 0 {
				out.WriteString("[" + h.name + "]")
				end += i
				for i++; i < end && !hold; i++ { // One that overlaps it goes with it.
					for _, h := range hidden {
						if n, _ := find(s[i:], h.value); n > 0 {
							end = max(end, i+n)
						}
					}
				}
				i = end
				matched = true
				break
			}
		}
		if !matched {
			_, n := utf8.DecodeRuneInString(s[i:])
			out.WriteString(s[i : i+n])
			i += n
		}
	}
	return out.String(), s[i:]
}

// JSON is Text for a JSON document: it redacts each decoded string
// value and object key so JSON-escaped secrets are caught too, and returns
// raw unchanged when no secret is present. Of a key that is there twice, only
// the last value stays if there is one.
func JSON(raw json.RawMessage, values map[string]string) json.RawMessage {
	if !anyText(raw, func(s string) bool { return Text(s, values) != s }) {
		return raw
	}
	var v any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if !json.Valid(raw) || d.Decode(&v) != nil {
		return json.RawMessage(Text(string(raw), values))
	}
	var walk func(any) any
	walk = func(v any) any {
		switch v := v.(type) {
		case string:
			// JSON in a string has to stay whole, for what else is hidden in it.
			if _, ok := nested(v); ok {
				return string(JSON(json.RawMessage(v), values))
			}
			return Text(v, values)
		case json.Number:
			if s := Text(v.String(), values); s != v.String() {
				return s
			}
		case []any:
			for i := range v {
				v[i] = walk(v[i])
			}
		case map[string]any:
			out := make(map[string]any, len(v))
			for k, x := range v {
				out[walk(k).(string)] = walk(x)
			}
			return out
		}
		return v
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(walk(v))
	return json.RawMessage(bytes.TrimSpace(b.Bytes()))
}
