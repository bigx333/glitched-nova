package server_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestImportedSessionsHideCredentials(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	const fake = "made-up-for-import"
	// The old preview limits would cut through the value in the output and the title.
	output := strings.Repeat("x", 493)
	title := strings.Repeat("y", 73)
	for file, content := range map[string]string{
		".claude/projects/-repo/one.jsonl": `{"type":"summary","summary":"Change made-up-for-import"}
{"type":"user","uuid":"u","timestamp":"2026-11-28T10:00:01Z","message":{"content":"run made-up-for-import"}}
{"type":"assistant","uuid":"a","timestamp":"2026-11-28T10:00:02Z","message":{"content":[{"type":"text","text":"ran made-up-for-import"},{"type":"thinking","thinking":"check made-up-for-import"},{"type":"tool_use","id":"cmd","name":"Bash","input":{"command":"echo made-up-for-import","path":"dir/made-up-for-import"}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"cmd","content":"` + output + `made-up-for-import","is_error":true}]}}`,
		".codex/sessions/made-up-for-import/two.jsonl": `{"type":"session_meta","payload":{"cwd":"/work/made-up-for-import"}}
{"type":"response_item","payload":{"type":"message","role":"user","content":"` + title + `made-up-for-import"}}
{"type":"response_item","payload":{"type":"function_call","call_id":"call","name":"mcp__made-up-for-import__send","arguments":"{\"note\":\"made\\u002dup-for-import\",\"password\":\"dummy-password\",\"body\":\"` + strings.Repeat("z", 300) + `\"}"}}
{"type":"response_item","payload":{"type":"function_call_output","call_id":"call","output":"got dummy-vault-value"}}`,
	} {
		path := filepath.Join(home, file)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	srv := startTestServer(t)
	srv.Engine().SetExtraRedactions(func() map[string]string { return map[string]string{"KEY": fake} })
	if err := srv.Engine().Vault().PutGlobal(map[string]string{"OTHER": "dummy-vault-value"}); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	var scan protocol.ImportScanResult
	if err := cli.Call(ctx, protocol.MethodImportScan, protocol.ImportScanParams{}, &scan); err != nil || len(scan.Candidates) != 2 {
		t.Fatalf("scan returned %d sessions, %v", len(scan.Candidates), err)
	}
	for _, c := range scan.Candidates {
		var res protocol.ImportResult
		if err := cli.Call(ctx, protocol.MethodImportRun, protocol.ImportRunParams{CandidateIDs: []string{c.ID}}, &res); err != nil || len(res.Errors) != 0 || len(res.ThreadIDs) != 1 {
			t.Fatalf("import: %+v, %v", res, err)
		}
		th, err := srv.Store().GetThread(ctx, res.ThreadIDs[0])
		if err != nil {
			t.Fatal(err)
		}
		if c.Title != th.Title || c.ProjectPath != th.WorktreePath || strings.Contains(c.SourcePath, fake) {
			t.Error("the scan and the stored thread should hide the same values")
		}
		list, err := srv.Store().ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID})
		if err != nil || len(list.TurnItems) != 1 {
			t.Fatalf("%s: got %d calls, %v", c.Source, len(list.TurnItems), err)
		}
		it := list.TurnItems[0]
		input, err := srv.Store().ToolInput(ctx, th.ID, it.ID)
		if err != nil {
			t.Fatal(err)
		}
		switch c.Source {
		case "claude":
			if th.Title != "Change [KEY]" || len(list.Messages) != 2 || list.Messages[0].Text != "run [KEY]" ||
				list.Messages[1].Text != "ran [KEY]" || list.Messages[1].Reasoning != "check [KEY]" {
				t.Error("Claude title, messages or reasoning were not redacted")
			}
			if it.InputSummary != "echo [KEY]" || len(it.TouchedPaths) != 1 || it.TouchedPaths[0] != "dir/[KEY]" ||
				it.OutputPreview != output+"[KEY]" || it.Error != it.OutputPreview {
				t.Error("Claude command, paths, output or error were not redacted before clipping")
			}
		case "codex":
			if th.Title != title+"[KEY]" || th.WorktreePath != "/work/[KEY]" || it.Title != "mcp__[KEY]__send" || it.ToolName != it.Title || !strings.HasPrefix(it.OutputPreview, "got [") {
				t.Error("Codex title, tool name or output were not redacted")
			}
			if len(it.InputSummary) > 200 || len(input) <= len(it.InputSummary) {
				t.Error("the short form should fit without cutting the stored arguments")
			}
			for _, raw := range []string{it.InputSummary, input} {
				var args map[string]string
				if json.Unmarshal([]byte(raw), &args) != nil || args["note"] != "[KEY]" || args["password"] != "[hidden]" || args["body"] == "" {
					t.Error("expected valid, filtered JSON arguments in both the summary and stored input")
				}
			}
		}
	}
	if ids, err := srv.Store().GetSettingRaw(ctx, "imported_sessions"); err != nil || strings.Contains(string(ids), fake) {
		t.Error("the import history should hide the source path's secret")
	}
}

func TestImportedSessionsAreWhole(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".claude", "projects", "-repo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	const shared = `{"type":"user","uuid":"u0","isMeta":true,"timestamp":"2026-11-28T10:00:00Z","message":{"role":"user","content":"Caveat: The messages below were generated"}}
{"type":"user","uuid":"u1","sessionId":"SID","timestamp":"2026-11-28T10:00:01Z","message":{"role":"user","content":"Fix the race"}}
{"type":"user","uuid":"s1","isSidechain":true,"timestamp":"2026-11-28T10:00:02Z","message":{"role":"user","content":"You are a subagent"}}
{"type":"assistant","uuid":"s2","isSidechain":true,"timestamp":"2026-11-28T10:00:03Z","message":{"role":"assistant","content":[{"type":"text","text":"notes of the subagent"}]}}
{"type":"assistant","uuid":"a1","timestamp":"2026-11-28T10:00:05Z","message":{"role":"assistant","content":[{"type":"text","text":"Done."},{"type":"tool_use","id":"tu_1","name":"Bash","input":{"command":"ls"}}]}}
`
	for _, sid := range []string{"one", "forked"} {
		if err := os.WriteFile(filepath.Join(dir, sid+".jsonl"), []byte(strings.ReplaceAll(shared, "SID", sid)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	srv := startTestServer(t)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	ctx := t.Context()
	var scan protocol.ImportScanResult
	if err := cli.Call(ctx, protocol.MethodImportScan, protocol.ImportScanParams{}, &scan); err != nil || len(scan.Candidates) != 2 {
		t.Fatalf("scan: %+v, %v", scan, err)
	}
	ids := []string{scan.Candidates[0].ID, scan.Candidates[1].ID}
	// Nobody waits for the first import, and another one is asked for at once.
	gone, cancel := context.WithTimeout(ctx, time.Millisecond)
	defer cancel()
	_ = cli.Call(gone, protocol.MethodImportRun, protocol.ImportRunParams{CandidateIDs: ids}, nil)
	var res protocol.ImportResult
	if err := cli.Call(ctx, protocol.MethodImportRun, protocol.ImportRunParams{CandidateIDs: ids}, &res); err != nil || len(res.Errors) != 0 {
		t.Fatalf("import: %+v, %v", res, err)
	}
	threads, err := srv.Store().ListThreads(ctx, protocol.ThreadListParams{})
	if err != nil || len(threads.Threads) != 2 {
		t.Fatalf("2 sessions became %d threads (%v)", len(threads.Threads), err)
	}
	for _, th := range threads.Threads {
		list, err := srv.Store().ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID})
		var texts []string
		for _, m := range list.Messages {
			texts = append(texts, m.Text)
		}
		if err != nil || strings.Join(texts, "|") != "Fix the race|Done." || th.Title != "Fix the race" {
			t.Errorf("%q has %q (%v)", th.Title, texts, err)
		}
		if len(list.TurnItems) != 1 || list.TurnItems[0].MessageID != list.Messages[1].ID {
			t.Errorf("%q has the steps %+v", th.Title, list.TurnItems)
		}
	}
}
