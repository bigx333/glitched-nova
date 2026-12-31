package provider

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"glitched-nova/internal/textdiff"
)

// Nova's own question to the user needs no permission. Its other tools do, and so
// does a tool of that name on another server.
func TestClaudeAsksTheUserWithoutPermission(t *testing.T) {
	asked := func(config, tool, extra string) bool {
		out := &bufferWriteCloser{}
		s := &claudeSession{stdin: out, events: make(chan AgentEvent, 8), req: SessionRequest{MCPConfigPath: config}, allowedTools: map[string]bool{}, pendingRequests: map[string]*claudePendingRequest{}}
		s.handleLine([]byte(`{"type":"control_request","request_id":"r","request":{"subtype":"can_use_tool","tool_name":"` + tool + `","input":{}` + extra + `}}`))
		allowed := strings.Contains(out.String(), `"behavior":"allow"`)
		if events := len(s.events); allowed == (events > 0) {
			t.Fatalf("%s: allowed %v with %d cards", tool, allowed, events)
		}
		return !allowed
	}
	if asked("/c.json", "mcp__nova__clarify_questions", "") {
		t.Error("the user is asked whether they may be asked")
	}
	for _, tool := range []string{"mcp__nova__request_credentials", "mcp__nova__tool_call", "mcp__no_va__clarify_questions", "mcp__Nova__clarify_questions", "mcp__plugin_x_nova__clarify_questions", "clarify_questions"} {
		if !asked("/c.json", tool, "") {
			t.Errorf("%s runs without a question", tool)
		}
	}
	if !asked("", "mcp__nova__clarify_questions", "") {
		t.Error("a server that Nova didn't set up counts as its own")
	}
	if !asked("/c.json", "mcp__nova__clarify_questions", `,"suppress_always_allow_rule":true`) {
		t.Error("a safety check isn't asked")
	}
}

func TestFileEdits(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(path, []byte("one\r\ntwo\r\nthree\r\ntwo\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin"), []byte{0, 1}, 0o644); err != nil {
		t.Fatal(err)
	}
	claude := func(tool, input string) []FileEdit {
		var in map[string]any
		if err := json.Unmarshal([]byte(input), &in); err != nil {
			t.Fatal(err)
		}
		return claudeFileEdits(tool, in, dir)
	}
	codex := func(frames ...string) []FileEdit {
		s := newFrameCodexSession()
		for _, f := range frames {
			s.handleMessage([]byte(f))
		}
		for _, ev := range drainEvents(s.events) {
			if ev.RuntimeRequest != nil {
				return ev.RuntimeRequest.Edits
			}
		}
		return nil
	}
	acpS := &acpSession{events: make(chan AgentEvent, 8), openItems: map[string]*acpOpenItem{}, serverRequests: map[string]*acpPendingRequest{}, req: SessionRequest{Cwd: dir}}
	acpS.handleToolCallUpdate([]byte(`{"toolCallId":"c","kind":"edit","content":[{"type":"diff","path":"n.txt","newText":"x\n"}]}`), nil, true)
	acpS.handleToolCallUpdate([]byte(`{"toolCallId":"c","content":null}`), nil, false)
	acpS.handleServerRequest([]byte("1"), "session/request_permission", []byte(`{"toolCall":{"toolCallId":"c","title":"login made_up_an","content":null}}`), nil)
	if req := acpS.serverRequests["acp_req_1"].Request; req.ID != "acp_req_1" || req.Title != "" {
		t.Errorf("a cancel would tell the journal %+v", req)
	}
	var acp []FileEdit
	for _, ev := range drainEvents(acpS.events) {
		if ev.RuntimeRequest != nil {
			acp = ev.RuntimeRequest.Edits
			if in := string(ev.RuntimeRequest.Input); !strings.Contains(in, `"newText":"x\n"`) || !strings.Contains(in, `"toolCallId":"c"`) {
				t.Errorf("the request was made of more than %s", in)
			}
		}
	}
	const approve = `{"id":1,"method":"item/fileChange/requestApproval","params":{"threadId":"own","turnId":"t","itemId":"i"}}`
	for _, tc := range []struct {
		name         string
		got          []FileEdit
		status, note string
		patch        string
	}{
		{"edit", claude("Edit", `{"file_path":"a.txt","old_string":"three","new_string":"3"}`), "modified", "", "@@ -1,4 +1,4 @@\n one\n two\n-three\n+3\n two\n"},
		{"ambiguous edit", claude("Edit", `{"file_path":"a.txt","old_string":"two\n","new_string":""}`), "modified", "more than once", "@@ -1,1 +0,0 @@\n-two\n"},
		{"too large", claude("Edit", `{"file_path":"a.txt","old_string":"two\n","new_string":"`+strings.Repeat("x", maxComparedFile/2)+`\n","replace_all":true}`), "modified", "too large", "@@ -1,1 +1,1 @@\n-two\n+" + strings.Repeat("x", maxComparedFile/2) + "\n"},
		{"replace all", claude("Edit", `{"file_path":"a.txt","old_string":"two","new_string":"2","replace_all":true}`), "modified", "", "@@ -1,4 +1,4 @@\n one\n-two\n+2\n three\n-two\n+2\n"},
		{"two edits", claude("MultiEdit", `{"file_path":"a.txt","edits":[{"old_string":"one","new_string":"1"},{"old_string":"1\n","new_string":""}]}`), "modified", "", "@@ -1,4 +1,3 @@\n-one\n two\n three\n two\n"},
		{"text that isn't there", claude("Edit", `{"file_path":"a.txt","old_string":"four","new_string":"4","replace_all":true}`), "modified", "everywhere", "@@ -1,1 +1,1 @@\n-four\n\\ No newline at end of file\n+4\n\\ No newline at end of file\n"},
		{"write over a file", claude("Write", `{"file_path":"`+path+`","content":"one\r\ntwo\r\nthree\r\n"}`), "modified", "", "@@ -1,4 +1,3 @@\n one\n two\n three\n-two\n"},
		{"write other line ends", claude("Write", `{"file_path":"a.txt","content":"one\ntwo\nthree\ntwo\n"}`), "modified", "CRLF to LF", ""},
		{"write mixed line ends", claude("Write", `{"file_path":"a.txt","content":"one\r\ntwo\nthree\r\ntwo\r\n"}`), "modified", "both CRLF and LF", ""},
		{"write a new file", claude("Write", `{"file_path":"new.txt","content":"x\n"}`), "added", "", "@@ -0,0 +1,1 @@\n+x\n"},
		{"write over what can't be shown", claude("Write", `{"file_path":"bin","content":"x\n"}`), "modified", "isn't text", "@@ -0,0 +1,1 @@\n+x\n"},
		{"codex update", codex(`{"method":"item/started","params":{"threadId":"own","item":{"id":"i","type":"fileChange","changes":[{"path":"a.txt","kind":{"type":"update","move_path":null},"diff":"@@ -7,2 +7,2 @@\n seven\n-eight\n+8\n"}]}}}`, approve), "modified", "", "@@ -7,2 +7,2 @@\n seven\n-eight\n+8\n"},
		{"codex new file", codex(`{"method":"item/started","params":{"threadId":"own","item":{"id":"i","type":"fileChange","changes":[{"path":"n","kind":"add","diff":"x\n"}]}}}`, approve), "added", "", "@@ -0,0 +1,1 @@\n+x\n"},
		{"codex move", codex(`{"method":"item/started","params":{"threadId":"own","item":{"id":"i","type":"fileChange","changes":[{"path":"n","kind":{"type":"update","move_path":"m"},"diff":""}]}}}`, approve), "renamed", "", ""},
		{"older codex", codex(`{"id":1,"method":"applyPatchApproval","params":{"callId":"c","fileChanges":{"n":{"type":"delete","content":"x\n"}}}}`), "deleted", "", "@@ -1,1 +0,0 @@\n-x\n"},
		{"acp part of a file", acpFileEdits(json.RawMessage(`[{"type":"content"},{"type":"diff","path":"a.txt","oldText":"three","newText":"3"}]`), dir), "modified", "", "@@ -1,4 +1,4 @@\n one\n two\n-three\n+3\n two\n"},
		{"acp new file", acpFileEdits(json.RawMessage(`[{"type":"diff","path":"n.txt","oldText":null,"newText":"x\n"}]`), dir), "added", "", "@@ -0,0 +1,1 @@\n+x\n"},
		{"acp diff of an earlier update", acp, "added", "", "@@ -0,0 +1,1 @@\n+x\n"},
		{"acp place unknown", acpFileEdits(json.RawMessage(`[{"type":"diff","path":"a.txt","oldText":"two\n","newText":""}]`), dir), "modified", "more than once", "@@ -1,1 +0,0 @@\n-two\n"},
	} {
		if len(tc.got) != 1 {
			t.Errorf("%s: %+v", tc.name, tc.got)
			continue
		}
		e := tc.got[0]
		patch, _, _ := textdiff.Hunks(e.Spans)
		if e.Status != tc.status || patch != tc.patch || (tc.note == "") != (e.Note == "") || !strings.Contains(e.Note, tc.note) {
			t.Errorf("%s: %s, note %q\n%s", tc.name, e.Status, e.Note, patch)
		}
	}
	if got := claude("Bash", `{"command":"ls"}`); got != nil {
		t.Errorf("a command changes %+v", got)
	}
}
