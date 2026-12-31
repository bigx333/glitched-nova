package toolview

import (
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

func names(id string) string {
	return map[string]string{"thr_1": "Fix the build", "thr_2": "Glitched"}[id]
}

func TestTitles(t *testing.T) {
	for _, tc := range []struct{ tool, input, want string }{
		{"Read", "/a/b/timeline.go", "Read timeline.go"},
		{"Bash", "cd /home/user/repo && CGO_ENABLED=0 go test ./...", "Ran go test ./..."},
		{"Bash", `{"command":"go test ./...","description":"Test"}`, "Ran go test ./..."},
		{"commandExecution", "/bin/zsh -lc 'git status'", "Ran git status"},
		{"Grep", "PendingSteer", `Searched for "PendingSteer"`},
		{"WebFetch", "https://www.example.com/docs/", "Read example.com/docs"},
		{"mcp__nova__message_agent", `{"to":"thr_2","message":"Hi"}`, "Sent a message to Glitched"},
		{"mcp__nova__message_agent", `{"message":"Hi"}`, "Sent a message"},
		{"mcp__nova__message_agent", `{"to":"thr_unknown"}`, "Sent a message to another thread"},
		{"mcp__nova__issue_create", `{"title":"Timer","description":"It goes on and o...`, "Created issue: Timer"},
		{"mcp__nova__tool_call", `{"name":"thread_archive","arguments":{"thread_id":"thr_1","arch...`, "Archived Fix the build"},
		{"mcp__nova__tool_call", `{"name":"issue_create","arguments_json":"{\"title\":\"Timer\"}"}`, "Created issue: Timer"},
		{"mcp__linear__list_team_members", `{}`, "List team members · linear"},
		{"mcp__figma__getFileURL", ``, "Get file URL · figma"},
		{"TodoWrite", `{"todos":[]}`, "Updated the to-do list"},
	} {
		got := Of(protocol.TurnItem{ToolName: tc.tool, Title: tc.tool, InputSummary: tc.input, Phase: protocol.TurnPhaseDone}, "", names)
		if got.Title != tc.want {
			t.Errorf("%s %s:\ngot  %s\nwant %s", tc.tool, tc.input, got.Title, tc.want)
		}
	}
	if got := Of(protocol.TurnItem{ToolName: "Read", InputSummary: "a.go", Phase: protocol.TurnPhaseRunning}, "", nil).Title; got != "Reading a.go" {
		t.Errorf("while it runs: %s", got)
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
