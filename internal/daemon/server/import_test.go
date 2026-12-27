package server_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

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
