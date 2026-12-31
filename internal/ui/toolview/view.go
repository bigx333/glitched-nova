// Package toolview puts a tool call into words: a short sentence for its row,
// and its arguments and result as labelled lines. The desktop and the phone
// draw them their own way.
//
// It only rewrites what the hub gave, where secrets are masked already.
package toolview

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"glitched-nova/internal/protocol"
)

// Field is a labelled line of an opened call.
type Field struct {
	Label, Value string
	Long         bool // has the label above it rather than beside it
}

// View is a tool call as the chat shows it.
type View struct {
	Icon    string
	Title   string // "Read timeline.go"
	Command string // of a shell call, all of it
	Old     string // text that an edit replaced
	New     string // and by what
	Fields  []Field
}

// Names returns the title of a thread, or "".
type Names func(threadID string) string

// Of puts a call into words. input is all of its arguments if the hub has them,
// or "".
func Of(it protocol.TurnItem, input string, names Names) View {
	name, server := splitName(cmp.Or(it.ToolName, it.Title, string(it.Kind)))
	args, whole := parseObject(cmp.Or(input, it.InputSummary))
	if server == "nova" && name == "tool_call" {
		if inner := args.text("name", "tool"); inner != "" {
			name = inner
			args = args.object("arguments", "arguments_json", "argumentsJson")
		}
	}
	spec, known := lookup(name, server)
	summary := strings.TrimSpace(it.InputSummary)
	if !whole && len(args) == 0 && summary != "" && !strings.HasPrefix(summary, "{") && summary != it.ToolName && len(spec.keys) > 0 {
		args = object{{spec.keys[0], summary}} // the hub picked the main argument
	}
	running := it.Phase == protocol.TurnPhaseForming || it.Phase == protocol.TurnPhaseRunning

	v := View{Icon: spec.icon}
	if !known {
		v.Title = Words(name)
		if server != "" {
			v.Title += " · " + server
		}
		// Agents that name their calls themselves do it better than that.
		if own := oneLine(it.Title); server == "" && own != "" && own != it.ToolName {
			v.Title = own
		}
		v.Fields = args.fields(names)
		return v
	}
	key, object := "", ""
	for _, k := range spec.keys {
		if s := args.text(k); s != "" {
			key, object = k, s
			break
		}
	}
	if object == "" && spec.arg == file && len(it.TouchedPaths) > 0 {
		object = it.TouchedPaths[0]
	}
	v.Title = spec.sentence(object, running, names)
	if spec.arg == file && len(it.TouchedPaths) > 1 {
		v.Title += fmt.Sprintf(" and %d more", len(it.TouchedPaths)-1)
	}
	rest := slices.DeleteFunc(slices.Clone(args), func(m member) bool {
		return m.key == key && spec.arg == command
	})
	if spec.arg == command {
		v.Command = object
	}
	if old, new := args.text("old_string", "old_str"), args.text("new_string", "new_str"); old != "" || new != "" {
		v.Old, v.New = old, new
		rest = slices.DeleteFunc(rest, func(m member) bool {
			return slices.Contains([]string{"old_string", "old_str", "new_string", "new_str"}, m.key)
		})
	}
	v.Fields = rest.fields(names)
	return v
}

func lookup(name, server string) (tool, bool) {
	if server == "" || server == "nova" {
		if spec, ok := novaTools[name]; ok {
			return spec, true
		}
	}
	if server == "" {
		if spec, ok := agentTools[strings.ToLower(name)]; ok {
			return spec, true
		}
	}
	return tool{icon: "wrench.and.screwdriver"}, false
}

func (t tool) sentence(object string, running bool, names Names) string {
	switch t.arg {
	case file:
		if object != "" {
			object = path.Base(strings.TrimRight(object, "/"))
		}
	case quoted:
		if object != "" {
			object = `"` + oneLine(object) + `"`
		}
	case command:
		object = ShortCommand(object)
	case thread:
		object = threadName(object, names)
	case address:
		if u, err := url.Parse(object); err == nil && u.Host != "" {
			object = strings.TrimSuffix(strings.TrimPrefix(u.Host, "www.")+u.Path, "/")
		}
	}
	form := t.done
	if running {
		form = t.doing
	}
	if !strings.Contains(form, "%") {
		return form
	}
	if object = oneLine(object); object == "" {
		return t.none
	}
	return strings.Replace(form, "%", object, 1)
}

func threadName(id string, names Names) string {
	if id == "" {
		return ""
	}
	if names != nil {
		if title := names(id); title != "" {
			return title
		}
	}
	if strings.HasPrefix(id, "thr_") || strings.Contains(id, ", ") {
		return "another thread"
	}
	return id
}

var (
	setsUp  = regexp.MustCompile(`^\s*(?:cd\s+(?:"[^"]*"|'[^']*'|[^\s;&|]+)\s*(?:&&|;|\n)|[A-Za-z_][A-Za-z0-9_]*=(?:"[^"$]*"|'[^']*'|[^\s"'$;&|]*)\s+|export\s+[^\s;&|]+\s*(?:&&|;|\n))\s*`)
	wrapped = regexp.MustCompile(`(?s)^\s*(?:/\S*/)?(?:ba|z)?sh\s+-l?c\s+(?:'(.*)'|"(.*)"|(.*))\s*$`)
)

// ShortCommand is what a shell command does: without the shell around it, the
// folder it goes to and the variables that it sets.
func ShortCommand(cmd string) string {
	if m := wrapped.FindStringSubmatch(cmd); m != nil {
		cmd = cmp.Or(m[1], m[2], m[3])
	}
	for {
		loc := setsUp.FindStringIndex(cmd)
		if loc == nil || strings.TrimSpace(cmd[loc[1]:]) == "" {
			break
		}
		cmd = cmd[loc[1]:]
	}
	return strings.TrimSpace(cmd)
}

// splitName takes the server off the name of an MCP tool.
func splitName(name string) (tool, server string) {
	name = strings.TrimSpace(name)
	if rest, ok := strings.CutPrefix(name, "mcp__"); ok {
		if server, tool, ok := strings.Cut(rest, "__"); ok {
			return tool, server
		}
	}
	return name, ""
}

// Words writes a name such as list_team_members or listTeamMembers as words.
func Words(name string) string {
	var b strings.Builder
	var prev rune
	for _, r := range name {
		switch {
		case r == '_' || r == '-' || r == '.':
			r = ' '
		case unicode.IsUpper(r) && (unicode.IsLower(prev) || unicode.IsDigit(prev)):
			b.WriteByte(' ')
		}
		b.WriteRune(r)
		prev = r
	}
	words := strings.Fields(b.String())
	for i, w := range words {
		switch low := strings.ToLower(w); low {
		case "id", "url", "pr", "html", "json", "api":
			words[i] = strings.ToUpper(low)
		default:
			if w != strings.ToUpper(w) || i > 0 {
				words[i] = low
			}
			if i == 0 {
				r := []rune(words[i])
				words[i] = string(unicode.ToUpper(r[0])) + string(r[1:])
			}
		}
	}
	return strings.Join(words, " ")
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// longValue is from where on a value stands under its label.
const longValue = 60

func (o object) fields(names Names) []Field {
	var out []Field
	for _, m := range o {
		value := readable(m.value, 0)
		if value == "" {
			continue
		}
		label := Words(m.key)
		if name, ok := strings.CutSuffix(label, " ID"); ok {
			label = name
		}
		if names != nil {
			if title := names(value); title != "" {
				value = title
			}
		}
		out = append(out, Field{Label: label, Value: value, Long: len(value) > longValue || strings.Contains(value, "\n")})
	}
	return out
}

// readable writes a value of JSON without its syntax.
func readable(v any, depth int) string {
	indent := strings.Repeat("  ", depth)
	switch v := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(v)
	case bool:
		if v {
			return "Yes"
		}
		return "No"
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case []any:
		flat := !slices.ContainsFunc(v, func(e any) bool {
			switch e.(type) {
			case object, []any:
				return true
			}
			return false
		})
		var parts []string
		for _, e := range v {
			if s := readable(e, depth+1); s != "" {
				parts = append(parts, strings.TrimSpace(s))
			}
		}
		if flat {
			return strings.Join(parts, ", ")
		}
		for i, s := range parts {
			parts[i] = indent + "• " + s
		}
		return strings.Join(parts, "\n")
	case object:
		var parts []string
		for _, m := range v {
			if s := readable(m.value, depth+1); s != "" {
				if strings.Contains(s, "\n") {
					s = "\n" + s
				}
				parts = append(parts, indent+Words(m.key)+": "+s)
			}
		}
		if depth > 0 && len(parts) > 0 && !strings.Contains(strings.Join(parts, ""), "\n") {
			for i := range parts {
				parts[i] = strings.TrimSpace(parts[i])
			}
			return strings.Join(parts, " · ")
		}
		return strings.Join(parts, "\n")
	}
	return fmt.Sprint(v)
}

// Input returns all the arguments of a call that the hub has kept, or "".
func Input(it protocol.TurnItem) string {
	var meta struct {
		Input json.RawMessage `json:"input"`
	}
	if len(it.Meta) == 0 || json.Unmarshal(it.Meta, &meta) != nil || !strings.HasPrefix(string(meta.Input), "{") {
		return ""
	}
	return string(meta.Input)
}

// PreviewLines is how much of a long text an opened call shows at first.
const PreviewLines = 12

// Preview cuts s to its first lines, or with tail to its last, and returns how
// many it left out.
func Preview(s string, tail bool) (shown string, left int) {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if left = len(lines) - PreviewLines; left <= 1 {
		return strings.Join(lines, "\n"), 0
	}
	if tail {
		return strings.Join(lines[left:], "\n"), left
	}
	return strings.Join(lines[:PreviewLines], "\n"), left
}
