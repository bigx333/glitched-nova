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
// matches the longer one.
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
		for n := min(len(h.value)-1, len(body)); n >= minCut; n-- {
			if strings.HasSuffix(body, h.value[:n]) {
				return body[:len(body)-n] + "[" + h.name + "]..."
			}
		}
	}
	return s
}

// Tail is Text for text of which only the end was kept: it may begin
// in the middle of a secret, whose end is then hidden too.
func Tail(s string, values map[string]string) string {
	s = Text(s, values)
	for _, h := range hiddenValues(values) {
		for n := min(len(h.value)-1, len(s)); n >= minCut; n-- {
			if strings.HasPrefix(s, h.value[len(h.value)-n:]) {
				return "[" + h.name + "]" + s[n:]
			}
		}
	}
	return s
}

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
	longest := len(hidden[0].value)
	var out strings.Builder
	i := 0
	for i < len(s) {
		if hold && len(s)-i < longest && couldStart(s[i:], hidden) {
			break
		}
		matched := false
		for _, h := range hidden {
			if strings.HasPrefix(s[i:], h.value) {
				out.WriteString("[" + h.name + "]")
				i += len(h.value)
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

// couldStart reports whether rest, shorter than some value, is a prefix of
// one of them so more streamed text could complete it.
func couldStart(rest string, hidden []secret) bool {
	return slices.ContainsFunc(hidden, func(h secret) bool {
		return len(rest) < len(h.value) && strings.HasPrefix(h.value, rest)
	})
}

// Output is Text for what a tool printed: it may be a JSON document, or have
// some among its lines, with secrets written as JSON escapes them.
func Output(s string, values map[string]string) string {
	if len(hiddenValues(values)) == 0 {
		return s
	}
	s = Text(s, values)
	document := func(s string) (string, bool) {
		in := strings.TrimSpace(s)
		if !strings.HasPrefix(in, "{") && !strings.HasPrefix(in, "[") && !strings.HasPrefix(in, `"`) || !json.Valid([]byte(in)) {
			return s, false
		}
		return string(JSON(json.RawMessage(s), values)), true
	}
	if whole, ok := document(s); ok {
		return whole
	}
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i], _ = document(l)
	}
	return strings.Join(lines, "\n")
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
			s := Output(v, values) // JSON in a string has its own escapes.
			changed = changed || s != v
			return s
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
