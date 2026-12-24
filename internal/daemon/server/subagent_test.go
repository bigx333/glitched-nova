package server_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

func TestSubagentTwoDaemonReportAndCleanup(t *testing.T) {
	ctx := t.Context()
	hub := startTestServer(t)
	peer := startTestServer(t, provider.NewMockAdapter(provider.MockTurnScript{TextChunks: []string{"peer proof"}}, provider.MockTurnScript{WaitUntilStopped: true}))
	client := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	remote := newConnectedClient(t, peer, peer.Tokens().Full, protocol.ScopeFull)
	agent := newConnectedClient(t, hub, hub.Tokens().Agent, protocol.ScopeAgent)
	pair, err := remote.HostPairCreate(ctx, protocol.HostPairCreateParams{Label: "peer", TTLSeconds: 300})
	if err != nil {
		t.Fatal(err)
	}
	host, err := client.HostAdd(ctx, protocol.HostAddParams{Name: "worker", Transport: protocol.HostTransportDirect, Address: peer.URL(), PairCode: pair.Code})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.HostConnect(ctx, host.ID); err != nil {
		t.Fatal(err)
	}
	parent, err := client.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Parent", ProviderID: provider.MockDriverID})
	if err != nil {
		t.Fatal(err)
	}
	d, err := agent.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: parent.ID, Title: "Peer task", Prompt: "inspect", HostID: host.ID, ModelID: "mock-sonnet", ProviderID: provider.MockDriverID, Effort: "high"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.SubagentStart(ctx, protocol.SubagentStartParams{ParentThreadID: parent.ID, Ref: "1", Placement: protocol.SubagentPlacementFresh}); err == nil {
		t.Fatal("fresh remote placement requires a project")
	}
	if _, err := peer.Store().GetThread(ctx, d.Thread.ID); err == nil {
		t.Fatal("failed start left a stale peer draft")
	}
	if _, err := agent.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: parent.ID, Ref: "1", Prompt: "inspect revised task"}); err != nil {
		t.Fatal(err)
	}
	result, err := agent.SubagentStart(ctx, protocol.SubagentStartParams{ParentThreadID: parent.ID, Ref: "1", Placement: protocol.SubagentPlacementShared})
	if err != nil {
		t.Fatal(err)
	}
	if result.RunID == "" || result.Thread.HostID != host.ID || result.Thread.ID != d.Thread.ID || result.Thread.WorktreePath == parent.WorktreePath || result.Thread.Effort != "high" {
		t.Fatalf("wrong route: %+v", result)
	}
	th, err := peer.Store().GetThread(ctx, result.Thread.ID)
	if err != nil || th.ParentThreadID != parent.ID || th.Subagent == nil || th.Subagent.Path != "1" {
		t.Fatalf("peer child: %+v %v", th, err)
	}
	eventually(t, 8*time.Second, func() bool {
		items, _ := hub.Store().ListTurnItems(ctx, parent.ID, "")
		return len(items) == 1 && items[0].Kind == protocol.TurnItemKindNotification && strings.Contains(items[0].OutputPreview, "peer proof")
	}, "peer did not wake the local parent")
	read, err := agent.SubagentRead(ctx, protocol.SubagentReadParams{ParentThreadID: parent.ID, Ref: d.Thread.ID})
	if err != nil || len(read.Messages) < 2 || read.Messages[0].Text != "inspect revised task" || read.Thread.Subagent.Status != protocol.SubagentStatusDone || read.Thread.Subagent.ReportAt != nil {
		t.Fatalf("peer read: %+v %v", read, err)
	}
	if state, err := peer.Store().GetSubagentState(ctx, d.Thread.ID); err != nil || state.ReportAt != nil {
		t.Fatalf("peer receipt: %+v %v", state, err)
	}
	follow, err := agent.SubagentMessage(ctx, protocol.SubagentMessageParams{ParentThreadID: parent.ID, Ref: "1", Text: "check again"})
	if err != nil || follow.RunID == "" || follow.RunID == result.RunID {
		t.Fatalf("peer follow-up: %+v %v", follow, err)
	}
	// Mixing all=true with explicit refs must fail without stopping any working descendant.
	if _, err := agent.SubagentStop(ctx, protocol.SubagentStopParams{ParentThreadID: parent.ID, All: true, Refs: []string{"1"}}); err == nil {
		t.Fatal("mixed all=true and refs should fail")
	}
	if stillRunning, err := peer.Store().GetThread(ctx, d.Thread.ID); err != nil || stillRunning.Subagent.Status != protocol.SubagentStatusWorking {
		t.Fatalf("mixed stop interrupted working subagent: %+v %v", stillRunning.Subagent, err)
	}
	stop, err := agent.SubagentStop(ctx, protocol.SubagentStopParams{ParentThreadID: parent.ID, Refs: []string{"1", d.Thread.ID}, Teardown: true})
	if err != nil || stop.Count != 1 || stop.Stopped[0] != d.Thread.ID {
		t.Fatalf("peer stop: %+v %v", stop, err)
	}
	if stopped, err := hub.Store().GetThread(ctx, d.Thread.ID); err != nil || stopped.Subagent.Status != protocol.SubagentStatusIdle || stopped.Subagent.ReportAt != nil {
		t.Fatalf("unexpected peer result after stop: %+v %v", stopped.Subagent, err)
	}
	if _, err := client.ThreadDelete(ctx, parent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := peer.Store().GetThread(ctx, result.Thread.ID); err == nil {
		t.Fatal("remote child left behind")
	}
}

func TestSubagentFreshDiffOwnershipScopeAndCascade(t *testing.T) {
	ctx := t.Context()
	srv := startTestServer(t)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	agent := newConnectedClient(t, srv, srv.Tokens().Agent, protocol.ScopeAgent)
	repo := initTempGitRepo(t)
	project, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "review", RootPath: repo, DefaultBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	root, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{ProjectID: project.ID, Title: "root", ProviderID: provider.MockDriverID})
	if err != nil {
		t.Fatal(err)
	}
	other, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "unrelated"})
	if err != nil {
		t.Fatal(err)
	}
	draft, err := agent.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: root.ID, Title: "child", Prompt: "before"})
	if err != nil {
		t.Fatal(err)
	}
	id := draft.Thread.ID
	if _, err := agent.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: other.ID, Ref: id, Prompt: "forbidden"}); err == nil {
		t.Fatal("unowned draft revised")
	}
	revised, err := agent.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: root.ID, Ref: "Subagent 1", Prompt: "review"})
	if err != nil || revised.Thread.Subagent.Prompt != "review" {
		t.Fatalf("revision %+v %v", revised, err)
	}
	started, err := agent.SubagentStart(ctx, protocol.SubagentStartParams{ParentThreadID: root.ID, Ref: id, Placement: protocol.SubagentPlacementFresh})
	if err != nil {
		t.Fatal(err)
	}
	dir := started.Thread.WorktreePath
	if dir == root.WorktreePath || started.Thread.Subagent.BaseBranch != "main" || started.Thread.Branch == "main" {
		t.Fatal("not isolated")
	}
	eventually(t, 5*time.Second, func() bool {
		th, _ := srv.Store().GetThread(ctx, id)
		return th.Subagent != nil && th.Subagent.Status == protocol.SubagentStatusDone
	}, "worker did not settle")
	if _, err := agent.SubagentRead(ctx, protocol.SubagentReadParams{ParentThreadID: root.ID, Ref: "1", Limit: 21}); err == nil {
		t.Fatal("invalid limit")
	}
	if _, err := agent.SubagentDiff(ctx, protocol.SubagentDiffParams{ParentThreadID: other.ID, Ref: id}); err == nil {
		t.Fatal("unowned diff")
	}
	if _, err := agent.SubagentOpenPR(ctx, protocol.SubagentOpenPRParams{ParentThreadID: root.ID, Ref: id}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "forbidden") {
		t.Fatalf("agent publish: %v", err)
	}
	if _, err := cli.SubagentOpenPR(ctx, protocol.SubagentOpenPRParams{ParentThreadID: other.ID, Ref: id}); err == nil {
		t.Fatal("unowned publish")
	}
	for name, body := range map[string]string{"README.md": "changed\n", "new.go": "package main\n", "go.sum": "one\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	diff, err := agent.SubagentDiff(ctx, protocol.SubagentDiffParams{ParentThreadID: root.ID, Ref: "1"})
	if err != nil || len(diff.Files) != 3 {
		t.Fatalf("diff %+v %v", diff, err)
	}
	for _, file := range diff.Files {
		if (file.Path == "go.sum") != (file.Patch == "") {
			t.Fatalf("unexpected patch %+v", file)
		}
	}
	lock, err := agent.SubagentDiff(ctx, protocol.SubagentDiffParams{ParentThreadID: root.ID, Ref: "1", Path: "go.sum"})
	if err != nil || len(lock.Files) != 1 || lock.Files[0].Patch == "" {
		t.Fatalf("lock diff: %+v %v", lock, err)
	}
	d, err := agent.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: root.ID, Prompt: "stack"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.SubagentStart(ctx, protocol.SubagentStartParams{ParentThreadID: root.ID, Ref: d.Thread.ID, Placement: protocol.SubagentPlacementFresh, StackOn: "1"}); err == nil || !strings.Contains(err.Error(), "push") {
		t.Fatalf("unpushed stack: %v", err)
	}
	if _, err := cli.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: root.ID, Value: true}); err != nil {
		t.Fatal(err)
	}
	archived, err := cli.ThreadGet(ctx, id)
	if err != nil || !archived.Archived {
		t.Fatalf("archive: %+v %v", archived, err)
	}
	wt, err := srv.Store().GetWorktreeByPath(ctx, dir)
	if err != nil || wt.ArchivedAt == nil {
		t.Fatalf("worktree archive: %+v %v", wt, err)
	}
	if _, err := cli.ThreadDelete(ctx, root.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("worktree survived deletion: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, "README.md")); err != nil {
		t.Fatal("source checkout affected")
	}
	cmd := exec.Command("git", "-C", repo, "worktree", "list")
	if out, err := cmd.Output(); err != nil || strings.Contains(string(out), dir) {
		t.Fatalf("worktree list: %s %v", out, err)
	}
}
