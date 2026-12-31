package server_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

func TestSubagentTwoDaemonReportAndCleanup(t *testing.T) {
	t.Parallel()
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
	// The peer checks the model, against its own providers.
	if _, err := agent.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: parent.ID, Ref: "1", ProviderID: "codex", ModelID: "claude-opus-5-6"}); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.SubagentStart(ctx, protocol.SubagentStartParams{ParentThreadID: parent.ID, Ref: "1", Placement: protocol.SubagentPlacementShared}); err == nil || !strings.Contains(err.Error(), `belongs to provider "claude"`) {
		t.Fatalf("the peer started Codex with a Claude model: %v", err)
	}
	if _, err := agent.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: parent.ID, Ref: "1", Prompt: "inspect revised task", ProviderID: provider.MockDriverID, ModelID: "mock-sonnet"}); err != nil {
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

// subagentsOnTwo has a parent on hub with subagents that work until they are stopped,
// by turns on hub and on peer.
func subagentsOnTwo(t *testing.T, n int) (hub, peer *server.Server, cli, remote *client.Client, parent string, ids []string) {
	t.Helper()
	ctx := t.Context()
	hub = startTestServer(t, provider.NewMockAdapter(provider.MockTurnScript{WaitUntilStopped: true}, provider.MockTurnScript{WaitUntilStopped: true}))
	peer = startTestServer(t, provider.NewMockAdapter(provider.MockTurnScript{WaitUntilStopped: true}, provider.MockTurnScript{WaitUntilStopped: true}))
	cli = newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	remote = newConnectedClient(t, peer, peer.Tokens().Full, protocol.ScopeFull)
	pair, err := remote.HostPairCreate(ctx, protocol.HostPairCreateParams{Label: "peer", TTLSeconds: 300})
	if err != nil {
		t.Fatal(err)
	}
	host, err := cli.HostAdd(ctx, protocol.HostAddParams{Name: "worker", Transport: protocol.HostTransportDirect, Address: peer.URL(), PairCode: pair.Code})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.HostConnect(ctx, host.ID); err != nil {
		t.Fatal(err)
	}
	th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Parent", ProviderID: provider.MockDriverID})
	if err != nil {
		t.Fatal(err)
	}
	for i := range n {
		hostID := []string{"", host.ID}[i%2]
		d, err := cli.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: th.ID, Title: "Child", Prompt: "wait", HostID: hostID, ModelID: "mock-sonnet", ProviderID: provider.MockDriverID})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cli.SubagentStart(ctx, protocol.SubagentStartParams{ParentThreadID: th.ID, Ref: d.Thread.ID, Placement: protocol.SubagentPlacementShared}); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, d.Thread.ID)
	}
	return hub, peer, cli, remote, th.ID, ids
}

// A stop that fails partway says which threads it stopped, also when it is
// another machine that fails.
func TestSubagentStopNamesWhatItStopped(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	hub, peer, cli, _, parent, ids := subagentsOnTwo(t, 4)
	stop := func(refs ...string) *protocol.RPCError {
		t.Helper()
		_, err := cli.SubagentStop(ctx, protocol.SubagentStopParams{ParentThreadID: parent, Refs: refs})
		var refused *protocol.RPCError
		if !errors.As(err, &refused) {
			t.Fatalf("got %v, want a refusal", err)
		}
		return refused
	}
	// Without its run ending first: the hub would note that if it looked in between.
	if err := peer.Store().DeleteThread(ctx, ids[1]); err != nil {
		t.Fatal(err)
	}
	gone := stop(ids[0], ids[1])
	if gone.Code != protocol.ErrCodeNotFound || !strings.HasPrefix(gone.Message, "thread "+ids[1]+": ") || !strings.HasSuffix(gone.Message, " (already stopped: "+ids[0]+")") {
		t.Fatalf("got %v, want the failed %s and the stopped %s", gone, ids[1], ids[0])
	}
	eventually(t, 8*time.Second, func() bool {
		first, err := hub.Store().GetThread(ctx, ids[0])
		return err == nil && first.Subagent.Status == protocol.SubagentStatusIdle
	}, "the first one isn't stopped")

	// The machine stops the last one, but the hub can't note it.
	if _, err := hub.Store().WriteTx(ctx, []sqlite.Statement{{SQL: `CREATE TRIGGER disk_full BEFORE UPDATE ON threads WHEN NEW.id='` + ids[3] + `' BEGIN SELECT RAISE(ABORT, 'disk full'); END`}}); err != nil {
		t.Fatal(err)
	}
	if err := stop(ids[2], ids[3]); !strings.Contains(err.Message, "disk full") || !strings.HasSuffix(err.Message, " (already stopped: "+ids[2]+", "+ids[3]+")") {
		t.Fatalf("got %v, want the stopped %s and %s", err, ids[2], ids[3])
	}
}

// One that has ended isn't stopped again, and the answer doesn't say that it was,
// whether the hub has heard of its end or not, and also if it is gone by then.
func TestSubagentStopLeavesOutWhatHasEnded(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ unheard, gone bool }{"heard": {}, "heard, gone": {gone: true}, "unheard": {unheard: true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			hub, _, cli, remote, parent, ids := subagentsOnTwo(t, 2)
			if _, err := remote.ThreadStop(ctx, protocol.ThreadStopParams{ThreadID: ids[1]}); err != nil {
				t.Fatal(err)
			}
			status := func() protocol.SubagentStatus {
				th, err := hub.Store().GetThread(ctx, ids[1])
				if err != nil {
					t.Fatal(err)
				}
				return th.Subagent.Status
			}
			eventually(t, 8*time.Second, func() bool { return status() == protocol.SubagentStatusIdle }, "the hub doesn't hear that it ended")
			if c.unheard { // As it was before. The hub no longer asks for news of it.
				if _, err := hub.Store().WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE subagent_peers SET summary_json = json_set(summary_json, '$.status', 'working') WHERE thread_id = ?`, Args: []any{ids[1]}}}); err != nil {
					t.Fatal(err)
				}
				if got := status(); got != protocol.SubagentStatusWorking {
					t.Fatalf("the hub has it as %s", got)
				}
			}
			if c.gone {
				if _, err := remote.ThreadDelete(ctx, ids[1]); err != nil {
					t.Fatal(err)
				}
			}
			res, err := cli.SubagentStop(ctx, protocol.SubagentStopParams{ParentThreadID: parent, Refs: ids})
			if err != nil || res.Count != 1 || !slices.Equal(res.Stopped, ids[:1]) {
				t.Errorf("got %+v, %v, want only %s", res, err, ids[0])
			}
			if got := status(); got != protocol.SubagentStatusIdle {
				t.Errorf("the hub has it as %s after that", got)
			}
		})
	}
}

func TestSubagentFreshDiffOwnershipScopeAndCascade(t *testing.T) {
	t.Parallel()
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
	_, err = agent.SubagentOpenPR(ctx, protocol.SubagentOpenPRParams{ParentThreadID: root.ID, Ref: id})
	wantForbidden(t, "agent publish", err)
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
	// The subagent's files aren't committed, so an app that doesn't ask can't delete them.
	_, err = cli.ThreadDelete(ctx, root.ID)
	losses := protocol.WorkLossesToConfirm(err)
	if len(losses) != 1 || losses[0].ChangedCount != 3 || !strings.Contains(err.Error(), "new.go") {
		t.Fatalf("deleting a subagent's work without asking: %v", err)
	}
	// More work since the question: it is asked again, and nothing has gone.
	if err := os.WriteFile(filepath.Join(dir, "later.go"), []byte("package main\n"), 0644); err != nil {
		t.Fatal(err)
	}
	_, err = cli.ThreadDeleteWith(ctx, protocol.ThreadDeleteParams{ID: root.ID, Agreed: []string{losses[0].ID}})
	again := protocol.WorkLossesToConfirm(err)
	if len(again) != 1 || again[0].ChangedCount != 4 || again[0].ID == losses[0].ID {
		t.Fatalf("deleting work that came later: %v", err)
	}
	for _, id := range []string{root.ID, id} {
		if _, err := cli.ThreadGet(ctx, id); err != nil {
			t.Fatalf("the refused deletion took %s: %v", id, err)
		}
	}
	if _, err := cli.ThreadDeleteWith(ctx, protocol.ThreadDeleteParams{ID: root.ID, Agreed: []string{again[0].ID}}); err != nil {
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

func TestSubagentPeerDeactivationAndColdCacheOwnerFailClosed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	hub := startTestServer(t)
	peer1 := startTestServer(t,
		provider.NewMockAdapter(
			provider.MockTurnScript{TextChunks: []string{"peer1 done"}},
			provider.MockTurnScript{TextChunks: []string{"nested done"}},
		),
	)
	peer2 := startTestServer(t, provider.NewMockAdapter(provider.MockTurnScript{TextChunks: []string{"peer2 done"}}))

	hubClient := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	p1Client := newConnectedClient(t, peer1, peer1.Tokens().Full, protocol.ScopeFull)
	p2Client := newConnectedClient(t, peer2, peer2.Tokens().Full, protocol.ScopeFull)
	agent := newConnectedClient(t, hub, hub.Tokens().Agent, protocol.ScopeAgent)

	pair1, err := p1Client.HostPairCreate(ctx, protocol.HostPairCreateParams{Label: "peer1", TTLSeconds: 300})
	if err != nil {
		t.Fatal(err)
	}
	host1, err := hubClient.HostAdd(ctx, protocol.HostAddParams{Name: "peer1", Transport: protocol.HostTransportDirect, Address: peer1.URL(), PairCode: pair1.Code})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hubClient.HostConnect(ctx, host1.ID); err != nil {
		t.Fatal(err)
	}

	pair2, err := p2Client.HostPairCreate(ctx, protocol.HostPairCreateParams{Label: "peer2", TTLSeconds: 300})
	if err != nil {
		t.Fatal(err)
	}
	host2, err := p1Client.HostAdd(ctx, protocol.HostAddParams{Name: "peer2", Transport: protocol.HostTransportDirect, Address: peer2.URL(), PairCode: pair2.Code})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p1Client.HostConnect(ctx, host2.ID); err != nil {
		t.Fatal(err)
	}

	root, err := hubClient.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Root", ProviderID: provider.MockDriverID})
	if err != nil {
		t.Fatal(err)
	}
	localChildDraft, err := agent.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: root.ID, Title: "LocalParent", Prompt: "run", ProviderID: provider.MockDriverID})
	if err != nil {
		t.Fatal(err)
	}
	localChild, err := agent.SubagentStart(ctx, protocol.SubagentStartParams{ParentThreadID: root.ID, Ref: localChildDraft.Thread.ID, Placement: protocol.SubagentPlacementShared})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, func() bool {
		th, _ := hub.Store().GetThread(ctx, localChild.Thread.ID)
		return th.Subagent != nil && th.Subagent.Status == protocol.SubagentStatusDone
	}, "local child did not settle")

	// Remote grandchild 1.1 on peer1 settles cleanly.
	remoteDraft, err := agent.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: localChild.Thread.ID, Title: "RemoteChild", Prompt: "inspect", HostID: host1.ID, ProviderID: provider.MockDriverID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.SubagentStart(ctx, protocol.SubagentStartParams{ParentThreadID: localChild.Thread.ID, Ref: remoteDraft.Thread.ID, Placement: protocol.SubagentPlacementShared}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 8*time.Second, func() bool {
		th, _ := hub.Store().GetThread(ctx, remoteDraft.Thread.ID)
		return th.Subagent != nil && th.Subagent.Status == protocol.SubagentStatusDone && th.Subagent.ReportAt == nil
	}, "remote child did not settle and wake parent")
	eventually(t, 8*time.Second, func() bool {
		th, _ := hub.Store().GetThread(ctx, localChild.Thread.ID)
		return th.Subagent != nil && th.Subagent.Status == protocol.SubagentStatusDone
	}, "local child did not finish wake turn")

	// Simulate a rejected forwarded mutation leaving the settled peer active when localChild finishes,
	// so localChild genuinely defers its report; then verify the unchanged terminal peer poll clears
	// active and releases localChild's deferred report (S19/S25).
	nowNS := time.Now().UnixNano()
	if _, err := hub.Store().WriteTx(ctx, []sqlite.Statement{
		{SQL: `UPDATE subagent_peers SET active=1 WHERE thread_id=?`, Args: []any{remoteDraft.Thread.ID}},
		{SQL: `UPDATE subagent_states SET deferred_report_at=?,report_at=NULL WHERE thread_id=?`, Args: []any{nowNS, localChild.Thread.ID}},
	}); err != nil {
		t.Fatal(err)
	}
	if st, err := hub.Store().GetSubagentState(ctx, localChild.Thread.ID); err != nil || st.DeferredReportAt == nil || st.ReportAt != nil {
		t.Fatalf("localChild not deferred before peer poll: %+v %v", st, err)
	}
	// Polling the unchanged terminal peer via SubagentRead clears active and must release localChild's deferred report.
	if _, err := agent.SubagentRead(ctx, protocol.SubagentReadParams{ParentThreadID: localChild.Thread.ID, Ref: remoteDraft.Thread.ID}); err != nil {
		t.Fatal(err)
	}
	if active, err := hub.Store().ActivePeerSubagents(ctx); err != nil || len(active) != 0 {
		t.Fatalf("peer watch still active after unchanged terminal poll: %v %v", active, err)
	}
	if st, err := hub.Store().GetSubagentState(ctx, localChild.Thread.ID); err != nil || st.DeferredReportAt != nil {
		t.Fatalf("unchanged terminal peer poll did not release deferred ancestor: %+v %v", st, err)
	}

	// Only its machine says what a nested subagent may do, so the hub takes it to be everything.
	nested, err := p1Client.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: remoteDraft.Thread.ID, Title: "Nested", Prompt: "local", ProviderID: provider.MockDriverID})
	if err != nil {
		t.Fatal(err)
	}
	_, err = newAgentClient(t, hub, root.ID).SubagentStart(ctx, protocol.SubagentStartParams{ParentThreadID: localChild.Thread.ID, Ref: nested.Thread.ID, Placement: protocol.SubagentPlacementShared})
	wantRefusal(t, "a subagent below one elsewhere", err, protocol.ErrCodeForbidden, "may do more than you")
	for _, mode := range []string{"plan", "supervised"} { // The default here says nothing of a draft there.
		if _, err := hub.Store().UpdatePreferences(ctx, []byte(`{"defaultPermissions":"`+mode+`"}`)); err != nil {
			t.Fatal(err)
		}
		_, err = newAgentClient(t, hub, root.ID).SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: localChild.Thread.ID, Ref: nested.Thread.ID, Prompt: "Mine"})
		wantForbidden(t, "a new prompt for a draft below one elsewhere, with the default "+mode+" here", err)
	}

	// S20: create nested subagent 1.1.1 on peer1 and 1.1.2 on peer2 directly on peer1 so hub's cache is cold.
	nestedLocal, err := p1Client.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: remoteDraft.Thread.ID, Title: "NestedLocal", Prompt: "local", ProviderID: provider.MockDriverID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p1Client.SubagentStart(ctx, protocol.SubagentStartParams{ParentThreadID: remoteDraft.Thread.ID, Ref: nestedLocal.Thread.ID, Placement: protocol.SubagentPlacementShared}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, func() bool {
		th, _ := peer1.Store().GetThread(ctx, nestedLocal.Thread.ID)
		return th.Subagent != nil && th.Subagent.Status == protocol.SubagentStatusDone
	}, "nested local did not settle")

	nestedRemote, err := p1Client.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: remoteDraft.Thread.ID, Title: "NestedRemote", Prompt: "remote", HostID: host2.ID, ProviderID: provider.MockDriverID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p1Client.SubagentStart(ctx, protocol.SubagentStartParams{ParentThreadID: remoteDraft.Thread.ID, Ref: nestedRemote.Thread.ID, Placement: protocol.SubagentPlacementShared}); err != nil {
		t.Fatal(err)
	}
	// Shut down peer2 so peer1's subtree lookup for remoteDraft fails.
	if err := peer2.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	_, _ = p1Client.HostDisconnect(ctx, host2.ID)
	// Cold-cache forward to nestedLocal must fail closed instead of forwarding without a peer watch.
	beforeMsgs, err := peer1.Store().ListMessages(ctx, protocol.MessageListParams{ThreadID: nestedLocal.Thread.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hubClient.MessageSend(ctx, protocol.MessageSendParams{ThreadID: nestedLocal.Thread.ID, Text: "should fail closed"}); err == nil {
		t.Fatal("cold-cache forward succeeded despite failed subtree ownership lookup")
	}
	afterMsgs, err := peer1.Store().ListMessages(ctx, protocol.MessageListParams{ThreadID: nestedLocal.Thread.ID})
	if err != nil || len(afterMsgs.Messages) != len(beforeMsgs.Messages) {
		t.Fatalf("failed cold-cache lookup still forwarded message: before=%d after=%d err=%v", len(beforeMsgs.Messages), len(afterMsgs.Messages), err)
	}
}

// A blank access is the default of the hub, where the draft was made, not that
// of the machine that it starts on.
func TestADraftWithoutAnAccessStartsWithTheHubsDefault(t *testing.T) {
	const plan, asks, full = protocol.PermissionPlan, protocol.PermissionSupervised, protocol.PermissionFullAccess
	ctx := t.Context()
	hub, peer := startTestServer(t), startTestServer(t)
	user := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	host, err := user.HostAdd(ctx, protocol.HostAddParams{Name: "worker", Transport: protocol.HostTransportDirect, HTTPURL: peer.URL(), WSURL: peer.WSURL(), Token: peer.Tokens().Full})
	if err != nil {
		t.Fatal(err)
	}
	repo := initTempGitRepo(t)
	here, err := user.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "here", RootPath: repo, DefaultBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	there, err := peer.Store().CreateProject(ctx, protocol.ProjectCreateParams{Name: "there", RootPath: initTempGitRepo(t), DefaultBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	defaults := func(srv *server.Server, mode protocol.PermissionMode) {
		t.Helper()
		if _, err := srv.Store().UpdatePreferences(ctx, []byte(`{"defaultPermissions":"`+string(mode)+`"}`)); err != nil {
			t.Fatal(err)
		}
	}
	defaults(peer, full)
	parent, err := user.ThreadCreate(ctx, protocol.ThreadCreateParams{ProjectID: here.ID, Title: "Parent", ProviderID: provider.MockDriverID, ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	start := func(p protocol.SubagentDraftParams, now protocol.PermissionMode) (*protocol.SubagentResult, error) {
		t.Helper()
		defaults(hub, full)
		p.ParentThreadID, p.Title, p.Prompt = parent.ID, "Task", "inspect"
		d, err := user.SubagentDraft(ctx, p)
		if err != nil || d.Thread.PermissionMode != "" {
			t.Fatalf("draft: %+v, %v", d, err)
		}
		defaults(hub, now)
		return user.SubagentStart(ctx, protocol.SubagentStartParams{ParentThreadID: parent.ID, Ref: d.Thread.ID, Placement: protocol.SubagentPlacementFresh})
	}
	for _, now := range []protocol.PermissionMode{asks, plan} {
		got, err := start(protocol.SubagentDraftParams{HostID: host.ID, ProjectID: there.ID}, now)
		if err != nil {
			t.Fatalf("default %q: %v", now, err)
		}
		if th, err := peer.Store().GetThread(ctx, got.Thread.ID); err != nil || th.PermissionMode != now {
			t.Errorf("default %q: started there with %q, %v", now, th.PermissionMode, err)
		}
	}
	// A start that failed left a copy there, from before the user lowered it.
	defaults(hub, full)
	left, err := user.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: parent.ID, Title: "Left", Prompt: "inspect", HostID: host.ID, ProjectID: there.ID})
	if err != nil {
		t.Fatal(err)
	}
	copied := left.Thread
	copied.ProjectID, copied.PermissionMode = there.ID, full
	if _, err := peer.Store().ImportSubagentDraft(ctx, copied); err != nil {
		t.Fatal(err)
	}
	defaults(hub, plan)
	if _, err := user.SubagentStart(ctx, protocol.SubagentStartParams{ParentThreadID: parent.ID, Ref: copied.ID, Placement: protocol.SubagentPlacementFresh}); err != nil {
		t.Fatal(err)
	}
	if th, err := peer.Store().GetThread(ctx, copied.ID); err != nil || th.PermissionMode != plan {
		t.Errorf("the copy started with %q, %v", th.PermissionMode, err)
	}
	if _, err := start(protocol.SubagentDraftParams{}, plan); err != nil {
		t.Errorf("here, on Plan: %v", err)
	}

	// Its parent may do less than the default.
	defaults(hub, full)
	d, err := user.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: parent.ID, Title: "Late", Prompt: "inspect", HostID: host.ID, ProjectID: there.ID})
	if err != nil {
		t.Fatal(err)
	}
	mode := asks
	if _, err := user.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: parent.ID, PermissionMode: &mode}); err != nil {
		t.Fatal(err)
	}
	if _, err := user.SubagentStart(ctx, protocol.SubagentStartParams{ParentThreadID: parent.ID, Ref: d.Thread.ID, Placement: protocol.SubagentPlacementFresh}); err == nil {
		t.Error("it started with more than its parent has")
	}

	defaults(hub, plan)
	th, err := user.ThreadCreate(ctx, protocol.ThreadCreateParams{HostID: host.ID, ProjectID: there.ID, Title: "New", ProviderID: provider.MockDriverID, ModelID: "mock-sonnet"})
	if err != nil || th.PermissionMode != plan {
		t.Errorf("a new thread there: %+v, %v", th, err)
	}

	// Without an access again, it gets the default of the hub as well.
	defaults(hub, asks)
	none := protocol.PermissionMode("")
	if got, err := user.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &none}); err != nil || got.PermissionMode != asks {
		t.Errorf("cleared there: %+v, %v", got, err)
	}
	if got, err := user.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: parent.ID, PermissionMode: &none}); err != nil || got.PermissionMode != "" {
		t.Errorf("cleared here: %+v, %v", got, err)
	}
}

// A start that never went out leaves nothing to watch, unless an earlier one
// may have arrived: its answer was lost, so only the machine knows.
func TestAStartThatNeverWentOutKeepsAnEarlierWatch(t *testing.T) {
	ctx := t.Context()
	hub, peer := startTestServer(t), startTestServer(t)
	user := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	host, err := user.HostAdd(ctx, protocol.HostAddParams{Name: "worker", Transport: protocol.HostTransportDirect, HTTPURL: peer.URL(), WSURL: peer.WSURL(), Token: peer.Tokens().Full})
	if err != nil {
		t.Fatal(err)
	}
	parent, err := user.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Parent", ProviderID: provider.MockDriverID, ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	var drafts []string
	for _, title := range []string{"First", "Again"} {
		d, err := user.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: parent.ID, Title: title, Prompt: "inspect", HostID: host.ID})
		if err != nil {
			t.Fatal(err)
		}
		drafts = append(drafts, d.Thread.ID)
	}
	if _, err := hub.Store().SetPeerActive(ctx, drafts[1], true); err != nil {
		t.Fatal(err)
	}
	down, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_ = peer.Shutdown(down)
	for _, id := range drafts {
		if _, err := user.SubagentStart(ctx, protocol.SubagentStartParams{ParentThreadID: parent.ID, Ref: id, Placement: protocol.SubagentPlacementFresh}); err == nil {
			t.Fatal("it started on a machine that is off")
		}
	}
	if ids, err := hub.Store().ActivePeerSubagents(ctx); err != nil || len(ids) != 1 || ids[0] != drafts[1] {
		t.Errorf("the hub watches %v, %v; want only %s", ids, err, drafts[1])
	}
}
