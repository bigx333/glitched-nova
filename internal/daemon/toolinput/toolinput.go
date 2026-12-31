// Package toolinput decides what the hub keeps of a tool call's arguments.
package toolinput

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	// maxStored is how much is kept of a call for the chat to show when it is
	// opened. Agents write whole files with a call.
	maxStored = 4 << 10
	// maxSummary is how much of it every list of calls has.
	maxSummary = 200
)

const hidden = "[hidden]"

var (
	// Tools whose arguments are, or ask for, what somebody types. It may go into
	// a password field, which the call doesn't tell.
	typing = regexp.MustCompile(`(?i)(^|[^a-z0-9])(type|type_text|fill|fill_form|set_value|press_key|clipboard_write|request_credentials)($|[^a-z0-9_])`)
	// Arguments that hold a secret by their name.
	secretKey = regexp.MustCompile(`(?i)(^|[_-])(password|passwd|passphrase|passcode|pin|secret|token|api_?key|access_?key|private_?key|client_?secret|credentials?|authorization|cookie)$`)
	// Joins of words in camelCase.
	hump = regexp.MustCompile(`([a-z0-9])([A-Z])`)
)

// Keep returns what to store of a call as its item's metadata, and a short form
// of its arguments for lists; "" for either means that there is nothing new.
// input is all of the arguments, summary what the agent's adapter made of them.
//
// Secrets the hub knows must be hidden in both already: what is cut here can't
// be found any more.
func Keep(toolName, input, summary string) (meta json.RawMessage, short string) {
	name := bareName(toolName)
	raw := strings.HasPrefix(strings.TrimSpace(summary), "{")
	if !raw {
		short = summary // a command, a path or a question
	}
	if typing.MatchString(name) {
		return nil, short
	}
	v, whole := parse(input)
	if !whole {
		// Not all of it is there yet. For the agent's own tools its beginning
		// is of use; other tools may be about to say a secret.
		if input != "" && raw && name != "tool_call" && !strings.Contains(toolName, "__") {
			short = summary
		}
		return nil, short
	}
	if name == "tool_call" {
		if inner := innerName(v); typing.MatchString(bareName(inner)) {
			b, _ := json.Marshal(map[string]string{"name": inner})
			return nil, string(b)
		}
	}
	v = hide(v)
	if stored := fit(v, maxStored); stored != "" {
		meta = json.RawMessage(`{"input":` + stored + `}`)
	}
	if raw {
		short = fit(v, maxSummary)
	}
	return meta, short
}

// FromMeta returns the arguments that Keep stored, or "".
func FromMeta(meta json.RawMessage) string {
	var m struct {
		Input json.RawMessage `json:"input"`
	}
	if len(meta) == 0 || json.Unmarshal(meta, &m) != nil {
		return ""
	}
	return string(m.Input)
}

func bareName(name string) string {
	if i := strings.LastIndex(name, "__"); i >= 0 {
		name = name[i+2:]
	}
	return hump.ReplaceAllString(strings.TrimSpace(name), "${1}_${2}")
}

func innerName(v any) string {
	o, _ := v.(object)
	for _, key := range []string{"name", "tool"} {
		for _, m := range o {
			if s, ok := m.value.(string); ok && m.key == key && s != "" {
				return s
			}
		}
	}
	return ""
}

// hide replaces the arguments that hold a secret by their name, also in JSON
// that is passed as a text.
func hide(v any) any {
	switch v := v.(type) {
	case object:
		for i, m := range v {
			if secretKey.MatchString(hump.ReplaceAllString(m.key, "${1}_${2}")) && holdsText(m.value) {
				v[i].value = hidden
			} else {
				v[i].value = hide(m.value)
			}
		}
	case []any:
		for i := range v {
			v[i] = hide(v[i])
		}
	case string:
		if in, whole := parse(v); whole {
			if raw, err := json.Marshal(hide(in)); err == nil {
				return string(raw)
			}
		}
	}
	return v
}

// holdsText tells a token from a number of tokens.
func holdsText(v any) bool {
	switch v := v.(type) {
	case string:
		return v != ""
	case []any, object:
		return true
	}
	return false
}

// fit writes v in at most limit bytes, still as JSON: its long texts lose their
// ends first, then its biggest arguments go. It returns "" if nothing fits.
func fit(v any, limit int) string {
	for text := limit; text >= 24; text = text * 3 / 4 {
		if raw, err := marshal(shorten(v, text)); err == nil && len(raw) <= limit {
			return string(raw)
		}
	}
	o, _ := shorten(v, 24).(object)
	for len(o) > 1 {
		biggest, size := 0, 0
		for i, m := range o {
			if raw, _ := marshal(m.value); len(raw) > size {
				biggest, size = i, len(raw)
			}
		}
		o = slices.Delete(o, biggest, biggest+1)
		if raw, err := marshal(o); err == nil && len(raw) <= limit {
			return string(raw)
		}
	}
	return ""
}

func shorten(v any, limit int) any {
	switch v := v.(type) {
	case object:
		out := make(object, len(v))
		for i, m := range v {
			out[i] = member{m.key, shorten(m.value, limit)}
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = shorten(v[i], limit)
		}
		return out
	case string:
		if len(v) <= limit {
			return v
		}
		end := limit
		for end > 0 && !utf8.RuneStart(v[end]) {
			end--
		}
		return v[:end] + "…"
	}
	return v
}
