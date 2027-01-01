package toolview

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

var names = Names{
	Thread: func(id string) string {
		return map[string]string{"thr_1": "Fix the build", "thr_2": "Glitched"}[id]
	},
	Path: func(file string) string { return strings.TrimPrefix(file, "/repo/") },
}

func TestTitles(t *testing.T) {
	for _, tc := range []struct{ tool, input, want string }{
		{"Read", "/repo/ui/timeline.go", "Read ui/timeline.go"},
		{"Read", "/a/b/timeline.go", "Read timeline.go"},
		{"Bash", "cd /home/user/repo && CGO_ENABLED=0 go test ./...", "Ran go test ./..."},
		{"Bash", `{"command":"go test ./...","description":"Test"}`, "Ran go test ./..."},
		{"commandExecution", "/bin/zsh -lc 'git status'", "Ran git status"},
		{"Grep", "PendingSteer", `Searched for "PendingSteer"`},
		{"Grep", `{"pattern":"total","path":"/repo/ui/chat"}`, `Searched for "total" in ui/chat`},
		{"Grep", `{"pattern":"total","path":"/repo/.github"}`, `Searched for "total" in .github`},
		{"Grep", `{"pattern":"total","path":"/repo"}`, `Searched for "total"`},
		{"Grep", `{"pattern":"total","path":"."}`, `Searched for "total"`},
		{"Grep", `{"pattern":"src","path":"src"}`, `Searched for "src" in src`},
		{"grep", `{"pattern":"total","path":"/usr/lib/go"}`, `Searched for "total" in go`},
		{"Glob", `{"pattern":"{a,b}/*.ts"}`, `Looked for files "{a,b}/*.ts"`},
		{"glob", `{"globPattern":"*.go","targetDirectory":"/repo/cmd"}`, `Looked for files "*.go" in cmd`},
		{"LS", "/repo/ui", "Listed ui"},
		{"WebFetch", "https://www.example.com/docs/", "Read example.com/docs"},
		{"mcp__nova__message_agent", `{"to":"thr_2","message":"Hi"}`, "Sent a message to Glitched"},
		{"mcp__nova__message_agent", `{"message":"Hi"}`, "Sent a message"},
		{"mcp__nova__message_agent", `{"to":"thr_unknown"}`, "Sent a message to another thread"},
		{"mcp__nova__issue_create", `{"title":"Timer","description":"It goes on and o...`, "Created issue: Timer"},
		{"mcp__nova__tool_call", `{"name":"thread_archive","arguments":{"thread_id":"thr_1","arch...`, "Archived Fix the build"},
		{"mcp__nova__tool_call", `{"name":"issue_create","arguments_json":"{\"title\":\"Timer\"}"}`, "Created issue: Timer"},
		{"mcp__linear__list_team_members", `{}`, "List team members · linear"},
		{"mcp__figma__getFileURL", ``, "Get file URL · figma"},
		{"TodoWrite", `{"todos":[]}`, "Updated to-dos"},
	} {
		got := Of(protocol.TurnItem{ToolName: tc.tool, Title: tc.tool, InputSummary: tc.input, Phase: protocol.TurnPhaseDone}, "", names)
		if got.Title != tc.want {
			t.Errorf("%s %s:\ngot  %s\nwant %s", tc.tool, tc.input, got.Title, tc.want)
		}
	}
	if got := Of(protocol.TurnItem{ToolName: "Read", InputSummary: "a.go", Phase: protocol.TurnPhaseRunning}, "", names).Title; got != "Read a.go" {
		t.Errorf("while it runs: %s", got)
	}
}

func TestSearchesForTools(t *testing.T) {
	for _, tc := range []struct{ query, want string }{
		{"select:Read", "Looked for tools: Read"},
		{"select:mcp__nova__tool_call,mcp__nova__tool_search", "Looked for tools: Tool call, Tool search"},
		{"select:TodoWrite, mcp__figma__getFileURL,Grep", "Looked for tools: Todo write, Get file URL, Grep"},
		{"select:Read,Edit,Grep,Glob,mcp__nova__wait", "Looked for tools: Read, Edit, Grep and 2 more"},
		{"select:Read,Edit,mcp__nova__thread_g...", "Looked for tools: Read, Edit and more"},
		{"select:Read,Edit,Grep,Glob,mcp__no…", "Looked for tools: Read, Edit, Grep and more"},
		{"select:mcp__nova__thr...", "Looked for tools"},
		{"Select:mcp__nova__wait", "Looked for tools: Wait"},
		{"select:", "Looked for tools"},
		{"+slack send", "Looked for tools: slack send"},
		{`"+slack" c++`, "Looked for tools: slack c++"},
		{`+"open pages" +mcp__nova__crew_spawn +mcp__linear`, "Looked for tools: open pages crew spawn linear"},
		{"how to read a very long page...", "Looked for tools: how to read a very long page..."},
	} {
		for _, tool := range []string{"ToolSearch", "mcp__nova__tool_search"} {
			input := `{"query":` + strconv.Quote(tc.query) + `,"max_results":5}`
			v := Of(protocol.TurnItem{ToolName: tool, Title: tool, InputSummary: tc.query}, "", names)
			if v.Title != tc.want {
				t.Errorf("%s %s:\ngot  %s\nwant %s", tool, tc.query, v.Title, tc.want)
			}
			if v = Of(protocol.TurnItem{ToolName: tool, Title: tool}, input, names); v.Title != tc.want || texts(v.Fields) != "Query="+tc.query+"|Max results=5" {
				t.Errorf("opened %s: %s, fields %q", input, v.Title, texts(v.Fields))
			}
		}
	}
}

// A tool has the same name in a search as in its own row.
func TestSearchNamesToolsAsTheirRowsDo(t *testing.T) {
	for _, name := range []string{"mcp__figma__getFileURL", "mcp__nova__pr_list", "NewTool"} {
		row, _, _ := strings.Cut(Of(protocol.TurnItem{ToolName: name, Title: name}, "", names).Title, " · ")
		if got := Of(protocol.TurnItem{ToolName: "ToolSearch", InputSummary: "select:" + name}, "", names).Title; got != "Looked for tools: "+row {
			t.Errorf("%s reads %q in its row, and %q", name, row, got)
		}
	}
}

func TestRowsHaveNoRawText(t *testing.T) {
	const uuid = "5f3c1f7e-0000-4000-8000-000000000000"
	for _, tc := range []struct{ tool, input, want string }{
		{"mcp__nova__issue_update", `{"id":"iss_` + uuid + `","stateId":"done"}`, "Updated an issue"},
		{"mcp__nova__issue_update", `{"id":"CAP-12"}`, "Updated issue CAP-12"},
		{"mcp__nova__issue_update", `{"id":"iss_1","title":"fix_it"}`, "Updated issue fix_it"},
		{"mcp__nova__issue_comment", `{"issueId":"` + uuid + `"}`, "Commented on an issue"},
		{"mcp__nova__issue_comment", `{"issueId":"CAP-12","body":"x"}`, "Commented on issue CAP-12"},
		{"ToolSearch", `{"query": "select:mcp__nov`, "Looked for tools"},
		{"ToolSearch", `{"query": "select:Read,mcp__nov`, "Looked for tools: Read and more"},
		{"mcp__nova__crew_read", `{"thread_id":"` + uuid + `"}`, "Read another thread"},
		{"mcp__nova__thread_archive", `{"thread_id":"this"}`, "Archived this thread"},
		{"mcp__nova__tool_call", `{"name":"mcp__linear__list_teams","arguments":{}}`, "List teams · linear"},
		{"mcp__nova__tool_call", `{"name":"mcp__nova__issue_create","arguments":{"title":"Timer"}}`, "Created issue: Timer"},
		{"mcp__claude_ai_Linear__list_teams", `{}`, "List teams · Linear"},
		{"mcp__nova-browser__browser_click", `{}`, "Browser click · nova browser"},
		{"shell", `{"command":["bash","-lc","git status"]}`, "Ran git status"},
		{"apply_patch", "*** Begin Patch\n*** Update File: a.go\n+x", "Edited files"},
	} {
		if got := Of(protocol.TurnItem{ToolName: tc.tool, Title: tc.tool, InputSummary: tc.input}, "", names).Title; got != tc.want {
			t.Errorf("%s %s:\ngot  %s\nwant %s", tc.tool, tc.input, got, tc.want)
		}
	}
}

// Older hubs picked the folder of a search as its main argument.
func TestSearchThatOnlyTellsItsFolder(t *testing.T) {
	for tool, want := range map[string]string{"Grep": "Searched the files in ui", "Glob": "Looked for files in ui", "Read": "Read ui"} {
		it := protocol.TurnItem{ToolName: tool, InputSummary: "/repo/ui", TouchedPaths: []string{"/repo/ui"}}
		if got := Of(it, "", names).Title; got != want {
			t.Errorf("%s: %s, want %s", tool, got, want)
		}
		if got := Of(it, `{"pattern":"total","path":"/repo/ui"}`, names).Title; tool == "Grep" && got != `Searched for "total" in ui` {
			t.Errorf("with its arguments: %s", got)
		}
	}
}

func TestFieldsHaveNoSyntax(t *testing.T) {
	v := Of(protocol.TurnItem{ToolName: "mcp__linear__find", InputSummary: `{"teamId":"thr_1","deep":{"a":[{"b":1},{"c":true}]},"tags":["x","y"],"text":"cut of...`}, "", names)
	var all []string
	for _, f := range v.Fields {
		all = append(all, f.Label+"="+f.Value)
	}
	if got, want := strings.Join(all, "|"), "Team=Fix the build|Deep=A: \n  • B: 1\n  • C: Yes|Tags=x, y|Text=cut of…"; got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// What agents call their tools and calls differs.
func TestTitlesThatAgentsGive(t *testing.T) {
	const command = protocol.TurnItemCommand
	for _, tc := range []struct {
		it            protocol.TurnItem
		want, command string
	}{
		{protocol.TurnItem{Kind: command, ToolName: "cd /a && rg x", Title: "cd /a && rg x", InputSummary: "cd /a && rg x"}, "Ran rg x", "cd /a && rg x"},
		{protocol.TurnItem{Kind: command, ToolName: "bash", Title: "Run unit tests"}, "Run unit tests", ""},
		{protocol.TurnItem{Kind: command, Title: "Build it", InputSummary: "make all"}, "Build it", "make all"},
		{protocol.TurnItem{Kind: protocol.TurnItemFileRead, ToolName: "Read ui/a.go", Title: "Read ui/a.go"}, "Read ui/a.go", ""},
	} {
		if v := Of(tc.it, "", names); v.Title != tc.want || v.Command != tc.command {
			t.Errorf("%+v:\ngot  %q, command %q\nwant %q, command %q", tc.it, v.Title, v.Command, tc.want, tc.command)
		}
	}
}

func TestLongPathKeepsTheFile(t *testing.T) {
	v := Of(protocol.TurnItem{ToolName: "Edit", InputSummary: "/repo/internal/ui/a.go", TouchedPaths: []string{"/repo/internal/ui/a.go", "/repo/b.go"}}, "", names)
	if v.Head != "Edited internal/ui" || v.Tail != "/a.go and 1 more" {
		t.Errorf("parts %q and %q", v.Head, v.Tail)
	}
	if v = Of(protocol.TurnItem{ToolName: "Bash", InputSummary: "ls /repo/a"}, "", names); v.Tail != "" {
		t.Errorf("a command is cut at its end: %q", v.Tail)
	}
}

func TestResultsThatSayNothing(t *testing.T) {
	edit := protocol.TurnItem{ToolName: "Edit", Kind: protocol.TurnItemFileEdit, Phase: protocol.TurnPhaseDone}
	for output, want := range map[string]bool{
		"The file /a/b.go has been updated successfully.":                     true,
		"File created successfully at: /a/b.go":                               true,
		`{"ok":true}`:                                                         true,
		"The file /a/b.go has been updated, but the linter found 2 problems.": false,
		`{"ok":true,"warning":"slow"}`:                                        false,
	} {
		if got := SaysNothing(edit, output); got != want {
			t.Errorf("%s: %v", output, got)
		}
	}
	failed, shell := edit, edit
	failed.Phase, shell.Kind = protocol.TurnPhaseFailed, protocol.TurnItemCommand
	if SaysNothing(failed, "Done") || SaysNothing(shell, "Done") {
		t.Error("a failure and what a command printed always show")
	}
}

func TestLimitOfACommand(t *testing.T) {
	for ms, want := range map[string]string{"600000": "10 min", "90000": "1.5 min", "5000": "5 s", "7200000": "2 h"} {
		if v := Of(protocol.TurnItem{ToolName: "Bash"}, `{"command":"ls","timeout":`+ms+`}`, names); texts(v.Fields) != "Timeout="+want {
			t.Errorf("%s ms reads %s", ms, texts(v.Fields))
		}
	}
}

func texts(fields []Field) string {
	var all []string
	for _, f := range fields {
		all = append(all, f.Label+"="+f.Value)
	}
	return strings.Join(all, "|")
}

func TestOpenedCallHasAllOfTheCommand(t *testing.T) {
	const cmd = "cd /repo && go test ./..."
	v := Of(protocol.TurnItem{ToolName: "Bash", InputSummary: "cd /repo && go..."}, `{"command":"`+cmd+`","description":"Test"}`, names)
	if v.Command != cmd || texts(v.Fields) != "Description=Test" {
		t.Errorf("command %q, fields %q", v.Command, texts(v.Fields))
	}
}

func TestIDsBesideATitleAreLeftOut(t *testing.T) {
	for _, tc := range []struct{ output, want string }{
		{`{"id":"iss_1","code":"CAP-131","title":"Timer"}`, "Code=CAP-131|Title=Timer"},
		{`{"issue":{"id":"5f3c1f7e-0000-4000-8000-000000000000","title":"Timer"}}`, "Issue=Title: Timer"},
		{`{"id":"iss_1","count":2}`, "ID=iss_1|Count=2"},
		{`{"id":"42","title":"Timer"}`, "ID=42|Title=Timer"},
	} {
		if fields, _ := Result(tc.output, names); texts(fields) != tc.want {
			t.Errorf("%s:\ngot  %s\nwant %s", tc.output, texts(fields), tc.want)
		}
	}
	if fields, text := Result(`{"ok":true}`, names); len(fields) > 0 || text != "Done" {
		t.Errorf("ok reads %v %q", fields, text)
	}
}

func TestTodos(t *testing.T) {
	want := []Todo{{"One", TodoDone}, {"Two", TodoActive}, {"Three", TodoOpen}, {"Four", TodoCanceled}}
	for tool, input := range map[string]string{
		"TodoWrite":            `{"todos":[{"content":"One","status":"completed"},{"content":"Two","status":"in_progress"},{"content":"Three","status":"pending"},{"content":"Four","status":"canceled"}]}`,
		"update_plan":          `{"plan":[{"step":"One","status":"completed"},{"step":"Two","status":"in_progress"},{"step":"Three","status":"pending"},{"step":"Four","status":"cancelled"}]}`,
		"mcp__nova__todos_set": `{"todos":[{"title":"One","status":"completed"},{"title":"Two","status":"in_progress"},{"title":"Three"},{"title":"Four","status":"canceled"}]}`,
	} {
		v := Of(protocol.TurnItem{ToolName: tool, Title: tool}, input, names)
		if v.Title != "Updated to-dos" || !slices.Equal(v.Todos, want) || len(v.Fields) > 0 {
			t.Errorf("%s: %+v", tool, v)
		}
	}
}

func TestMergeTodos(t *testing.T) {
	item := func(id, tool string, phase protocol.TurnItemPhase) protocol.TurnItem {
		return protocol.TurnItem{ID: id, ToolName: tool, Phase: phase}
	}
	const done, failed = protocol.TurnPhaseDone, protocol.TurnPhaseFailed
	in := []protocol.TurnItem{
		item("a", "TodoWrite", done), item("b", "mcp__nova__todos_set", done), item("c", "Bash", done),
		item("d", "TodoWrite", done), item("e", "TodoWrite", failed), item("f", "TodoWrite", done),
		{ID: "g", ToolName: "mcp__nova__tool_call", InputSummary: `{"name":"todos_set"}`, Phase: done},
	}
	var got string
	for _, it := range MergeTodos(in) {
		got += it.ID
	}
	if got != "bcdeg" || in[0].ID != "a" {
		t.Errorf("rows %s", got)
	}
}

func TestEditOfOnlySpaceShows(t *testing.T) {
	v := Of(protocol.TurnItem{ToolName: "Edit"}, `{"file_path":"a.py","old_string":"    return x","new_string":"        return x"}`, names)
	if d := Diff(v.Old, v.New); len(d) != 2 || d[0].Text != "-     return x" || d[1].Text != "+         return x" {
		t.Errorf("%+v", d)
	}
}

func TestResultInMoreThanOnePiece(t *testing.T) {
	for _, tc := range []struct{ output, fields, text string }{
		{"{\"code\":\"CAP-1\"}\n{\"ok\":true}", "Code=CAP-1", ""},
		{"{\"ok\":true}\n{\"code\":\"CAP-1\"}", "Code=CAP-1", ""},
		{"{\"code\":\"CAP-1\"}\nOK", "Code=CAP-1", ""},
		{"{\"code\":\"CAP-1\"}\nMade the issue.", "Code=CAP-1", "Made the issue."},
		{"{\"a\":1}\n{\"a\":2}\n{\"a\":3}", "", "{\"a\":1}\n{\"a\":2}\n{\"a\":3}"},
		{"{not json", "", "{not json"},
		{"[1,2]\nValidation failed", "", "[1,2]\nValidation failed"},
		{"{\"code\":\"CAP-1\"}\n[1,2]\nMade it.", "Code=CAP-1", "[1,2]\nMade it."},
	} {
		fields, text := Result(tc.output, names)
		if texts(fields) != tc.fields || text != tc.text {
			t.Errorf("%s gives %q and %q", tc.output, texts(fields), text)
		}
		if SaysNothing(protocol.TurnItem{Phase: protocol.TurnPhaseDone}, tc.output) {
			t.Errorf("%s is hidden", tc.output)
		}
	}
}

func TestDiff(t *testing.T) {
	for _, tc := range []struct{ old, new, want string }{
		{"a\nb\nc\nd\ne", "a\nb\nX\nd\ne", "  a\n  b\n- c\n+ X\n  d\n  e"},
		{"", "new\n", "+ new"},
		{"gone", "", "- gone"},
		{"", "\n", "+ "},
		{"\n", "", "- "},
		{"a", "a\na", "  a\n+ a"},
		{"a", "a\n", "  a\n+ "},
		{"a", "b\n", "- a\n+ b\n+ "},
		{"a\n", "b\n", "- a\n+ b"},
	} {
		var parts []string
		for _, p := range Diff(tc.old, tc.new) {
			parts = append(parts, p.Text)
		}
		if got := strings.Join(parts, "\n"); got != tc.want {
			t.Errorf("%q to %q:\ngot\n%s\nwant\n%s", tc.old, tc.new, got, tc.want)
		}
	}
	long := Diff("", strings.Repeat("x\n", 500))
	if n := strings.Count(long[0].Text, "\n"); n != diffLines {
		t.Errorf("a long text has %d lines", n)
	}
}
