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
	s = Text(s, values)
	body, cut := strings.CutSuffix(s, "...")
	if !cut {
		return s
	}
	for _, h := range hiddenValues(values) {
		for i := range len(body) {
			if _, begun := find(body[i:], h.value); begun >= minCut {
				return body[:i] + "[" + h.name + "]..."
			}
		}
	}
	return s
}

// EndsIn reports whether s ends within one of values, as text does that isn't
// complete yet.
func EndsIn(s string, values map[string]string) bool {
	return slices.ContainsFunc(hiddenValues(values), func(h secret) bool {
		for i := range len(s) {
			if _, begun := find(s[i:], h.value); begun >= minCut {
				return true
			}
		}
		return false
	})
}

// JSONEndsIn is EndsIn for each text in a JSON document.
func JSONEndsIn(raw json.RawMessage, values map[string]string) bool {
	var v any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if !json.Valid(raw) || d.Decode(&v) != nil {
		return EndsIn(string(raw), values)
	}
	var ends func(any) bool
	ends = func(v any) bool {
		switch v := v.(type) {
		case string:
			if in := strings.TrimSpace(v); strings.HasPrefix(in, "{") || strings.HasPrefix(in, "[") {
				if json.Valid([]byte(in)) {
					return JSONEndsIn(json.RawMessage(in), values)
				}
			}
			return EndsIn(v, values)
		case json.Number:
			return EndsIn(v.String(), values)
		case []any:
			return slices.ContainsFunc(v, ends)
		case map[string]any:
			for k, x := range v {
				if ends(k) || ends(x) {
					return true
				}
			}
		}
		return false
	}
	return ends(v)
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
	slices.SortStableFunc(hidden, func(a, b secret) int { return cmp.Compare(len(b.value), len(a.value)) })
	return hidden
}

func redact(s string, values map[string]string, hold bool) (string, string) {
	hidden := hiddenValues(values)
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
				i += end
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
// raw unchanged when no secret is present.
func JSON(raw json.RawMessage, values map[string]string) json.RawMessage {
	var v any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if !json.Valid(raw) || d.Decode(&v) != nil {
		if s := Text(string(raw), values); s != string(raw) {
			return json.RawMessage(s)
		}
		return raw
	}
	changed := false
	var walk func(any) any
	walk = func(v any) any {
		switch v := v.(type) {
		case string:
			// JSON in a string has to stay whole, for what else is hidden in it.
			if in := strings.TrimSpace(v); (strings.HasPrefix(in, "{") || strings.HasPrefix(in, "[")) && json.Valid([]byte(in)) {
				s := string(JSON(json.RawMessage(v), values))
				changed = changed || s != v
				return s
			}
			s := Text(v, values)
			changed = changed || s != v
			return s
		case json.Number:
			if s := Text(v.String(), values); s != v.String() {
				changed = true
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
	v = walk(v)
	if !changed {
		return raw
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return json.RawMessage(bytes.TrimSpace(b.Bytes()))
}
