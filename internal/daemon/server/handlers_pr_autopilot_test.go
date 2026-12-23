package server_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestPRAutopilotRPC(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(`#!/bin/sh
echo '{"data":{"repository":{"pullRequest":{"headRefOid":"123","headRefName":"fix","state":"OPEN","mergeable":"MERGEABLE"}}}}'
`), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	s := startTestServer(t)
	cli := newConnectedClient(t, s, s.Tokens().Full, protocol.ScopeFull)
	ctx := t.Context()
	th, err := s.Store().CreateThread(ctx, protocol.ThreadCreateParams{WorktreePath: dir})
	if err != nil {
		t.Fatal(err)
	}
	p := protocol.PRAutopilotParams{ThreadID: th.ID}
	if a, err := cli.PRAutopilotGet(ctx, p); err != nil || a.Enabled || a.ThreadID != th.ID {
		t.Fatal(a, err)
	}
	yes, no := true, false
	set := protocol.PRAutopilotSetParams{ThreadID: th.ID, Enabled: &yes, PRNumber: 11, RepoFullName: "../unsafe"}
	if _, err := cli.PRAutopilotSet(ctx, set); err == nil {
		t.Fatal("accepted invalid repo")
	}
	set.RepoFullName = "org/repo"
	if a, err := cli.PRAutopilotSet(ctx, set); err != nil || !a.Enabled {
		t.Fatal(a, err)
	}
	if _, err := cli.PRAutopilotTrigger(ctx, p); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		list, err := cli.PRAutopilotList(ctx, protocol.PRAutopilotListParams{EnabledOnly: true})
		if err != nil || len(list.Items) != 1 {
			t.Fatal(list, err)
		}
		if a := list.Items[0]; a.HeadSHA == "123" && a.ReadinessStatus == protocol.PRDone {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(list)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if a, err := cli.PRAutopilotSet(ctx, protocol.PRAutopilotSetParams{ThreadID: th.ID, Enabled: &no}); err != nil || a.Enabled || a.PRNumber != 11 {
		t.Fatal(a, err)
	}
	if _, err := cli.PRAutopilotTrigger(ctx, p); err == nil {
		t.Fatal("triggered disabled autopilot")
	}
}
