// Package toolview puts a tool call into words: a short sentence for its row,
// and its arguments and result as labelled lines. The desktop and the phone
// draw them their own way.
//
// It only rewrites what the hub gave, where secrets are masked already.
package toolview

import (
	"cmp"
	"fmt"
	"math"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// Field is a labelled line of an opened call.
type Field struct{ Label, Value string }

// Todo is an item of a to-do list.
type Todo struct {
	Text  string
	State TodoState
}

// TodoState is how far a to-do is.
type TodoState uint8

const (
	TodoOpen TodoState = iota
	TodoActive
	TodoDone
	TodoCanceled
)

// View is a tool call as the chat shows it.
type View struct {
	Icon    string
	Title   string // "Read internal/ui/thread/timeline.go"
	Head    string // Title in two parts, where Head can be cut: "Read internal/ui/thread"
	Tail    string // "/timeline.go", or ""
	Command string // of a shell call, all of it
	Old     string // text that an edit replaced
	New     string // and by what
	Todos   []Todo // the list as the call left it
	Fields  []Field

	path string // that Title ends with, as it stands there
}

// Names tells what the app knows of the things that calls are about.
type Names struct {
	Thread func(id string) string   // the title of a thread, or ""
	Path   func(file string) string // a file's path from the project's folder on
}

func (n Names) thread(id string) string {
	if n.Thread == nil {
		return ""
	}
	return n.Thread(id)
}

func (n Names) path(file string) string {
	if n.Path == nil {
		return file
	}
	return n.Path(file)
}

// folder returns how a sentence calls a folder: "" for that of the project.
func (n Names) folder(dir string) string {
	if dir = strings.TrimSpace(dir); dir == "" {
		return ""
	}
	// Only what is in the project's folder has a path from there.
	switch dir = path.Dir(n.path(path.Join(dir, "x"))); {
	case dir == ".":
		return ""
	case strings.HasPrefix(dir, "/"):
		dir = path.Base(dir) // The opened call says where.
	}
	return oneLine(dir)
}

// Of puts a call into words. input is all of its arguments if the hub has them,
// or "".
func Of(it protocol.TurnItem, input string, names Names) View {
	v := of(it, input, names)
	v.Head = v.Title
	if v.path != "" {
		if i := strings.LastIndex(v.Title[:strings.Index(v.Title, v.path)+len(v.path)], "/"); i > 0 {
			v.Head, v.Tail = v.Title[:i], v.Title[i:]
		}
	}
	return v
}

func of(it protocol.TurnItem, input string, names Names) View {
	name, server := splitName(cmp.Or(it.ToolName, it.Title, string(it.Kind)))
	args, whole := parseObject(cmp.Or(input, it.InputSummary))
	if server == "nova" && name == "tool_call" {
		if inner := args.text("name", "tool"); inner != "" {
			name = inner
			if tool, of := splitName(inner); of != "" {
				name, server = tool, of
			}
			args = args.object("arguments", "arguments_json", "argumentsJson")
		}
	}
	spec, known := lookup(name, server)
	summary := strings.TrimSpace(it.InputSummary)
	if !known && server == "" && it.Kind == protocol.TurnItemCommand && it.Title == it.ToolName && strings.Contains(name, " ") {
		// Some agents give the command as the name of its tool.
		spec, known, summary = shell, true, cmp.Or(summary, name)
	}
	if !whole && len(args) == 0 && summary != "" && !strings.HasPrefix(summary, "{") && (summary != it.ToolName || strings.Contains(summary, " ")) && len(spec.keys) > 0 {
		args = object{{spec.keys[0], summary}} // the hub picked the main argument
		if len(spec.folder) > 0 && slices.Contains(it.TouchedPaths, summary) {
			args[0].key = spec.folder[0] // Older hubs picked the folder of a search.
		}
	}
	v := View{Icon: spec.icon}
	if state.IsVisualPreviewTool(it.ToolName) {
		v.Title = "Previewed visual"
		if it.Phase == protocol.TurnPhaseForming || it.Phase == protocol.TurnPhaseRunning {
			v.Title = "Previewing visual"
		}
		v.Fields = args.fields(names)
		return v
	}
	if IsTodos(it) {
		v.Title, v.Todos = spec.with, args.todos()
		return v
	}
	if !known {
		v.Title = toolName(name)
		if server != "" {
			v.Title += " · " + serverName(server)
		}
		// Agents that name their calls themselves do it better than that.
		if own := oneLine(it.Title); server == "" && own != "" && (own != it.ToolName || strings.Contains(own, " ")) {
			v.Title = own
		}
		v.Fields = args.fields(names)
		if len(args) == 0 && summary != "" && !strings.HasPrefix(summary, "{") && summary != it.ToolName && summary != it.Title {
			if it.Kind == protocol.TurnItemCommand {
				v.Command = summary
			} else {
				v.Fields = []Field{{"Input", summary}}
			}
		}
		return v
	}
	key, object := "", ""
	for _, k := range spec.keys {
		s := args.text(k)
		if list, ok := args.get(k).([]any); ok && spec.arg == command {
			s = joined(list)
		}
		if spec.arg == plain && strings.HasSuffix(strings.ToLower(k), "id") && opaque.MatchString(s) {
			continue // The opened call has it.
		}
		if s != "" {
			key, object = k, s
			break
		}
	}
	if object == "" && spec.arg == file && len(it.TouchedPaths) > 0 {
		object = it.TouchedPaths[0]
	}
	if spec.arg == file && strings.Contains(object, "\n") {
		object = "" // a patch, which some agents give as plain text
		if len(it.TouchedPaths) > 0 {
			object = it.TouchedPaths[0]
		}
	}
	if spec.arg == file && object != "" {
		if object = names.path(object); strings.HasPrefix(object, "/") {
			object = path.Base(object) // The opened call says where.
		}
		v.path = oneLine(object)
	}
	v.Title = spec.sentence(object, names)
	if folder := names.folder(args.text(spec.folder...)); folder != "" {
		v.Title += " in " + folder
	}
	if own := oneLine(it.Title); object == "" && spec.arg == command && own != "" && own != it.ToolName && own != "Run command" {
		v.Title = own
	}
	if spec.arg == file && len(it.TouchedPaths) > 1 {
		v.Title += fmt.Sprintf(" and %d more", len(it.TouchedPaths)-1)
	}
	if spec.arg == command {
		// Only shells tell their limit without its unit, in milliseconds.
		args = args.withLimit()
	}
	rest := slices.DeleteFunc(slices.Clone(args), func(m member) bool {
		file, _ := m.value.(string)
		return m.key == key && spec.arg == command || file != "" && slices.Contains(it.TouchedPaths, file) // has a button
	})
	if spec.arg == command {
		v.Command = object
	}
	if old, new := args.exact("old_string", "old_str"), args.exact("new_string", "new_str"); old != "" || new != "" {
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

func (t tool) sentence(object string, names Names) string {
	switch t.arg {
	case quoted:
		if object != "" {
			object = `"` + oneLine(object) + `"`
		}
	case command:
		object = ShortCommand(object)
	case tools:
		object = toolNames(object)
	case thread:
		object = threadName(object, names)
	case address:
		if u, err := url.Parse(object); err == nil && u.Host != "" {
			object = strings.TrimSuffix(strings.TrimPrefix(u.Host, "www.")+u.Path, "/")
		}
	}
	if object = oneLine(object); object == "" {
		return t.none
	}
	return strings.Replace(t.with, "%", object, 1)
}

func threadName(id string, names Names) string {
	if id == "" {
		return ""
	}
	if title := names.thread(id); title != "" {
		return title
	}
	if id == "this" {
		return "this thread"
	}
	if strings.HasPrefix(id, "thr_") || strings.Contains(id, ", ") || opaque.MatchString(id) {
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

// toolName is how the chat calls a tool, in its own row and in a search for it.
func toolName(name string) string {
	tool, server := splitName(name)
	return Words(cmp.Or(tool, server))
}

// serverName is how the chat calls the server of a tool.
func serverName(name string) string {
	return oneLine(strings.NewReplacer("_", " ", "-", " ").Replace(strings.TrimPrefix(name, "claude_ai_")))
}

// shownTools is how many tools the row of a search names.
const shownTools = 3

// toolNames puts the query of a search for tools into words: the names after
// "select:", or what to look for.
func toolNames(query string) string {
	whole := strings.TrimSuffix(strings.TrimSuffix(query, "..."), "…")
	cut := whole != query // by the hub
	mode, list, ok := strings.Cut(whole, ":")
	if !ok || !strings.EqualFold(mode, "select") {
		words := strings.Fields(query)
		for i, w := range words {
			w = strings.TrimRight(strings.TrimLeft(w, `+"`), `"`)
			tool, server := splitName(w)
			words[i] = strings.ReplaceAll(strings.TrimPrefix(cmp.Or(tool, server), "mcp__"), "_", " ")
		}
		return strings.Join(words, " ")
	}
	parts := strings.Split(list, ",")
	if cut {
		parts = parts[:len(parts)-1] // The last one may have lost its end, also while the agent writes it.
	}
	var names []string
	for _, p := range parts {
		if name := toolName(p); name != "" {
			names = append(names, name)
		}
	}
	more := len(names) - shownTools
	text := strings.Join(names[:min(len(names), shownTools)], ", ")
	switch {
	case cut && text != "":
		text += " and more" // Nobody knows how many.
	case more > 0:
		text += fmt.Sprintf(" and %d more", more)
	}
	return text
}

// joined writes a command that came as a list of its words.
func joined(list []any) string {
	words := make([]string, len(list))
	for i, w := range list {
		words[i] = readable(w, 0)
	}
	return strings.Join(words, " ")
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

// opaque matches IDs that only a program can read.
var opaque = regexp.MustCompile(`^(?:[a-z]{2,8}_[A-Za-z0-9-]+|[0-9a-f]{8}-[0-9a-f-]{27})$`)

// withoutIDs leaves out the IDs of a thing that has a code, a title or a name
// too, and that a call went well: its sign says it.
func (o object) withoutIDs() object {
	named := o.text("code", "identifier", "title", "name", "url") != ""
	return slices.DeleteFunc(slices.Clone(o), func(m member) bool {
		if m.key == "ok" && m.value == true {
			return true
		}
		id, _ := m.value.(string)
		return named && opaque.MatchString(id) && strings.HasSuffix(strings.ToLower(m.key), "id")
	})
}

// withLimit writes how long a command may take as people do.
func (o object) withLimit() object {
	o = slices.Clone(o)
	for i, m := range o {
		if ms, ok := m.value.(float64); ok && (m.key == "timeout" || m.key == "timeout_ms") {
			o[i] = member{"timeout", span(ms)}
		}
	}
	return o
}

func span(ms float64) string {
	unit, name := 1.0, "ms"
	for _, u := range []struct {
		ms   float64
		name string
	}{{3600e3, "h"}, {60e3, "min"}, {1e3, "s"}} {
		if ms >= u.ms {
			unit, name = u.ms, u.name
			break
		}
	}
	return strconv.FormatFloat(math.Round(ms/unit*10)/10, 'f', -1, 64) + " " + name
}

// empty matches results that only say that a call went well.
var empty = regexp.MustCompile(`(?i)^(?:done|ok|success|null|the file .{0,400}has been (?:updated|created|written|edited)(?: successfully)?|(?:file|todos?) .{0,400}successfully.{0,200})\.?$`)

// SaysNothing reports whether the result of a call tells no more than its sign
// does.
func SaysNothing(it protocol.TurnItem, output string) bool {
	if it.Phase != protocol.TurnPhaseDone || it.Error != "" || strings.TrimSpace(output) == "" {
		return false
	}
	if IsTodos(it) {
		return true // The list says it.
	}
	if it.Kind == protocol.TurnItemCommand {
		return false // It is what the command printed.
	}
	fields, text := Result(output, Names{})
	return len(fields) == 0 && empty.MatchString(strings.TrimSpace(text))
}

func (o object) fields(names Names) []Field {
	var out []Field
	for _, m := range o.withoutIDs() {
		value := readable(m.value, 0)
		if value == "" {
			continue
		}
		label := Words(m.key)
		if name, ok := strings.CutSuffix(label, " ID"); ok {
			label = name
		}
		value = cmp.Or(names.thread(value), value)
		if strings.HasPrefix(value, "/") && !strings.Contains(value, "\n") {
			value = names.path(value)
		}
		out = append(out, Field{Label: label, Value: value})
	}
	return out
}

// IsTodos reports whether a call writes the agent's to-do list.
func IsTodos(it protocol.TurnItem) bool { return it.IsTodos() }

// MergeTodos leaves only the last of updates of the to-do list that directly
// follow each other. One that failed stays.
func MergeTodos(items []protocol.TurnItem) []protocol.TurnItem {
	out := make([]protocol.TurnItem, 0, len(items))
	for _, it := range items {
		if n := len(out); n > 0 && out[n-1].Phase != protocol.TurnPhaseFailed && it.Phase != protocol.TurnPhaseFailed &&
			it.AtPlace(out[n-1].MessageID, out[n-1].Place) && IsTodos(out[n-1]) && IsTodos(it) {
			out[n-1] = it
			continue
		}
		out = append(out, it)
	}
	return out
}

func (o object) todos() []Todo {
	var list []any
	for _, key := range []string{"todos", "items", "plan", "tasks"} {
		if l, ok := o.get(key).([]any); ok {
			list = l
			break
		}
	}
	var out []Todo
	for _, e := range list {
		item, _ := e.(object)
		text := oneLine(item.text("content", "title", "step", "text", "description"))
		if text == "" {
			continue
		}
		t := Todo{Text: text}
		switch strings.ToLower(item.text("status", "state")) {
		case "completed", "done", "complete":
			t.State = TodoDone
		case "in_progress", "inprogress", "active", "running":
			t.State = TodoActive
		case "canceled", "cancelled":
			t.State = TodoCanceled
		}
		if item.get("completed") == true || item.get("done") == true {
			t.State = TodoDone
		}
		out = append(out, t)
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
		for _, m := range v.withoutIDs() {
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

// PreviewLines is how much of a long text an opened call shows at first.
const PreviewLines = 12

// Preview cuts s to its first lines, or with tail to its last, and returns how
// many it left out.
func Preview(s string, tail bool) (shown string, left int) {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if left = len(lines) - PreviewLines; left <= 1 {
		return s, 0
	}
	if tail {
		return strings.Join(lines[left:], "\n"), left
	}
	return strings.Join(lines[:PreviewLines], "\n"), left
}
