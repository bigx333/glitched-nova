// Package toolinput decides what the hub keeps of a tool call's arguments.
package toolinput

import (
	"bytes"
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

// nameKeys hold the name of a tool that is called through another.
var nameKeys = []string{"name", "tool", "toolName", "title"}

// argumentKeys hold the arguments of a call in the messages of agents.
var argumentKeys = []string{"input", "arguments", "arguments_json", "argumentsJson", "rawInput"}

// jsonKeys are those that hold JSON if they are a text, and the only ones where a
// tool is given another tool to call.
var jsonKeys = []string{"arguments", "arguments_json", "argumentsJson"}

var (
	// Tools whose arguments are, or ask for, what somebody types. It may go into
	// a password field, which the call doesn't tell.
	typing = regexp.MustCompile(`(?i)(^|[^a-z0-9])(type|type_text|fill|fill_form|set_value|press_key|clipboard_write|request_credentials)($|[^a-z0-9_])`)
	// Arguments that hold a secret by their name.
	secretKey = regexp.MustCompile(`(?i)(^|[_-])(password|passwd|passphrase|passcode|pin|secret|token|api_?key|access_?key|private_?key|client_?secret|credentials?|authorization|cookie)$`)
	// Joins of words in camelCase.
	hump = regexp.MustCompile(`([a-z0-9])([A-Z])`)
)

// MainKeys are the arguments that stand for all of them in a list of calls, the
// first that is there.
var MainKeys = []string{"command", "cmd", "file_path", "filePath", "path", "pattern", "query", "url", "description"}

var (
	// The agents' own tools that search. What they are given a path for is only
	// where to look.
	searches = []string{"grep", "glob", "find", "search"}
	// What a search looks for, and where, as Claude Code, OpenCode, Cursor and
	// Antigravity call it. Codex searches with shell commands.
	soughtKeys = []string{"pattern", "globPattern", "Pattern", "query", "Query"}
	folderKeys = []string{"path", "directory", "target_directory", "targetDirectory", "SearchPath", "SearchDirectory"}
)

// ofSearch returns the short form of a search, or "" if v isn't one: what it
// looks for, and as a JSON object if there is a folder or it reads as JSON.
func ofSearch(name string, v any) string {
	sought, folder := firstText(v, soughtKeys), firstText(v, folderKeys)
	switch {
	case sought == "" || !isOneOf(name, searches):
		return ""
	case folder != "":
		return fit(object{{"pattern", sought}, {"path", folder}}, maxSummary)
	case beginsAsJSON(sought):
		return fit(object{{"pattern", sought}}, maxSummary)
	}
	return cut(sought, maxSummary)
}

// Filter returns what the hub may keep and show of a call's arguments, and
// their short form for lists: the main one of an agent's own tool, and otherwise
// a JSON object, which a search in a folder has too. "" for either means that there is nothing new. summary is what
// the agent's adapter made of the arguments.
//
// Secrets the hub knows must be hidden in both already: what is cut here can't
// be found any more.
func Filter(toolName string, mcp bool, input, summary string) (string, string) {
	name := bareName(toolName)
	mcp = mcp || name == "tool_call" || strings.Contains(toolName, "__")
	raw := strings.HasPrefix(strings.TrimSpace(summary), "{")
	if Typing(toolName) {
		return "", ""
	}
	v, whole := parse(input)
	switch {
	case whole:
		v = hide(v)
		if b, err := marshal(v); err == nil {
			input = string(b)
		}
		if short := ofSearch(name, v); short != "" && !mcp {
			return input, short
		}
		if main := firstText(v, MainKeys); main != "" && !mcp {
			return input, cut(main, maxSummary)
		}
		if mcp || raw {
			summary = fit(v, maxSummary)
		}
		return input, summary
	case input != "" && mcp:
		return "", "" // Not all of it is there, and it may be about to tell a secret.
	case input == "" && raw:
		return "", "" // The adapter cut it before its secrets were hidden.
	}
	return input, summary
}

// ImportSummary finishes a preview after Filter. Imported custom calls can
// supply plain text or a whole array instead of an adapter's short summary.
func ImportSummary(input, summary string) string {
	if input == "" {
		return cut(summary, maxSummary)
	}
	if strings.HasPrefix(strings.TrimSpace(input), "[") {
		// Use the filtered arguments, not the original array in summary.
		v, ok := parse(input)
		if !ok {
			return ""
		}
		return fit(v, maxSummary)
	}
	return summary
}

// Typing reports whether nothing of a tool's arguments may be kept.
func Typing(toolName string) bool { return typing.MatchString(bareName(toolName)) }

// Raw hides the arguments that Filter does in a message of an agent.
func Raw(message json.RawMessage) json.RawMessage {
	v, whole := parse(string(message))
	if !whole {
		return message
	}
	if b, err := marshal(hideIn(v, argumentKeys)); err == nil {
		return b
	}
	return nil
}

// Stored returns what to keep of arguments for the chat to show, or "".
func Stored(input string) string {
	v, whole := parse(input)
	if !whole {
		return ""
	}
	return fit(v, maxStored)
}

// firstText returns the first of keys that is a text in v.
func firstText(v any, keys []string) string {
	o, _ := v.(object)
	for _, key := range keys {
		for _, m := range o {
			if s, ok := m.value.(string); ok && m.key == key && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func bareName(name string) string {
	if i := strings.LastIndex(name, "__"); i >= 0 {
		name = name[i+2:]
	}
	return hump.ReplaceAllString(strings.TrimSpace(name), "${1}_${2}")
}

// hide replaces the arguments that hold a secret by their name, also in JSON
// that is passed as a text, and all arguments of a tool that somebody types to.
func hide(v any) any { return hideIn(v, jsonKeys) }

// hideIn is hide for a part of a message. callKeys are what a call in there has
// its arguments in, if there can be one: a tool may be given a list of records
// with a name and an input, or a file of them, which are no calls.
func hideIn(v any, callKeys []string) any {
	switch v := v.(type) {
	case object:
		if len(callKeys) > 0 && slices.ContainsFunc(v, func(m member) bool {
			name, _ := m.value.(string)
			return isOneOf(m.key, nameKeys) && typing.MatchString(bareName(name))
		}) {
			for i, m := range v {
				if isOneOf(m.key, callKeys) {
					v[i].value = hidden
				}
			}
		}
		for i, m := range v {
			text, isText := m.value.(string)
			inJSON := isText && isOneOf(m.key, jsonKeys)
			within := callKeys
			if len(callKeys) > 0 && isOneOf(m.key, argumentKeys) {
				within = jsonKeys
			}
			switch {
			case secretKey.MatchString(hump.ReplaceAllString(m.key, "${1}_${2}")) && holdsText(m.value),
				inJSON && broken(text): // Nobody can tell what is in it.
				v[i].value = hidden
			case inJSON:
				v[i].value = hideInText(text, within)
			default:
				v[i].value = hideIn(m.value, within)
			}
		}
	case []any:
		for i := range v {
			v[i] = hideIn(v[i], callKeys)
		}
	case string:
		return hideInText(v, nil)
	}
	return v
}

// hideInText returns s as it is unless it is JSON with something to hide.
func hideInText(s string, callKeys []string) string {
	in, whole := parse(s)
	if !whole {
		return s
	}
	was, _ := marshal(in)
	if raw, err := marshal(hideIn(in, callKeys)); err == nil && !bytes.Equal(raw, was) {
		return string(raw)
	}
	return s
}

// isOneOf ignores case, as the reader of the arguments does.
func isOneOf(key string, keys []string) bool {
	return slices.ContainsFunc(keys, func(k string) bool { return strings.EqualFold(k, key) })
}

// broken reports whether s begins like JSON arguments but can't be read.
func broken(s string) bool {
	_, whole := parse(s)
	return !whole && beginsAsJSON(s)
}

// holdsText leaves out settings such as "pin": true.
func holdsText(v any) bool {
	if _, isBool := v.(bool); isBool || v == nil || v == "" {
		return false
	}
	return true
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
		return cut(v, limit)
	}
	return v
}

func cut(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	end := limit - len("...")
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end] + "..."
}
