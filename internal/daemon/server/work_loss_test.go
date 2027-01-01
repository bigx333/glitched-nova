package server_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/daemon/orchestrator"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// The work of all subagents is asked about in one go, also of those on another
// machine, before any of them goes.
func TestDeletingAThreadAsksForItsSubagentsOnEveryMachine(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	hub, peer := startTestServer(t), startTestServer(t)
	user := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	host, err := user.HostAdd(ctx, protocol.HostAddParams{Name: "worker", Transport: protocol.HostTransportDirect, HTTPURL: peer.URL(), WSURL: peer.WSURL(), Token: peer.Tokens().Full})
	if err != nil {
		t.Fatal(err)
	}
	here, err := user.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "here", RootPath: initTempGitRepo(t), DefaultBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	there, err := peer.Store().CreateProject(ctx, protocol.ProjectCreateParams{Name: "there", RootPath: initTempGitRepo(t), DefaultBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	parent, err := user.ThreadCreate(ctx, protocol.ThreadCreateParams{ProjectID: here.ID, Title: "Parent", ProviderID: provider.MockDriverID, ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	var dirs, ids []string
	for _, on := range []protocol.SubagentDraftParams{{}, {HostID: host.ID, ProjectID: there.ID}} {
		on.ParentThreadID, on.Title, on.Prompt = parent.ID, "Task", "inspect"
		d, err := user.SubagentDraft(ctx, on)
		if err != nil {
			t.Fatal(err)
		}
		got, err := user.SubagentStart(ctx, protocol.SubagentStartParams{ParentThreadID: parent.ID, Ref: d.Thread.ID, Placement: protocol.SubagentPlacementFresh})
		if err != nil {
			t.Fatal(err)
		}
		srv := hub
		if on.HostID != "" {
			srv = peer
		}
		eventually(t, 8*time.Second, func() bool {
			th, _ := srv.Store().GetThread(ctx, got.Thread.ID)
			return th.Subagent != nil && th.Subagent.Status == protocol.SubagentStatusDone
		}, "the subagent did not settle")
		th, err := srv.Store().GetThread(ctx, got.Thread.ID)
		if err != nil {
			t.Fatal(err)
		}
		dirs, ids = append(dirs, th.WorktreePath), append(ids, th.ID)
	}
	for i, name := range []string{"here.go", "there.go"} {
		if err := os.WriteFile(filepath.Join(dirs[i], name), []byte("package x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	var all protocol.ThreadDeletePreviewResult
	if err := user.Call(ctx, protocol.MethodThreadDeletePreview, protocol.ThreadDeletePreviewParams{IDs: []string{parent.ID}}, &all); err != nil || len(all.Losses) != 2 {
		t.Fatalf("the preview has %+v, %v", all, err)
	}
	if err := user.Call(ctx, protocol.MethodThreadDeletePreview, protocol.ThreadDeletePreviewParams{IDs: ids}, &all); err != nil || len(all.Losses) != 2 {
		t.Fatalf("the preview of threads on two machines has %+v, %v", all, err)
	}

	_, err = user.ThreadDelete(ctx, parent.ID)
	losses := protocol.WorkLossesToConfirm(err)
	if len(losses) != 2 || !strings.Contains(err.Error(), "here.go") || !strings.Contains(err.Error(), "there.go") {
		t.Fatalf("got %v, want both subagents' files", err)
	}
	// One yes isn't enough, and takes nothing.
	for _, l := range losses {
		if _, err := user.ThreadDeleteWith(ctx, protocol.ThreadDeleteParams{ID: parent.ID, Agreed: []string{l.ID}}); len(protocol.WorkLossesToConfirm(err)) != 2 {
			t.Fatalf("with a yes to one of two: %v", err)
		}
	}
	// The one there, deleted by itself, asks through the hub.
	if _, err := user.ThreadDelete(ctx, ids[1]); len(protocol.WorkLossesToConfirm(err)) != 1 {
		t.Fatalf("the remote subagent alone: %v", err)
	}
	for _, dir := range dirs {
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("a refused deletion took %s", dir)
		}
	}
	// What the one there still writes until it is stopped is asked about, too.
	peer.Engine().AddOnThreadStop(func(id string) string {
		if id == ids[1] {
			if err := os.WriteFile(filepath.Join(dirs[1], "late.go"), []byte("package x\n"), 0o644); err != nil && !os.IsNotExist(err) {
				t.Error(err)
			}
		}
		return ""
	})
	_, err = user.ThreadDeleteWith(ctx, protocol.ThreadDeleteParams{ID: parent.ID, Agreed: []string{losses[0].ID, losses[1].ID}})
	if losses = protocol.WorkLossesToConfirm(err); len(losses) != 2 || !strings.Contains(err.Error(), "late.go") {
		t.Fatalf("got %v, want a question about the late file there", err)
	}
	if _, err := os.Stat(dirs[0]); err != nil {
		t.Fatalf("a refused deletion took %s", dirs[0])
	}
	if _, err := user.ThreadDeleteWith(ctx, protocol.ThreadDeleteParams{ID: parent.ID, Agreed: []string{losses[0].ID, losses[1].ID}}); err != nil {
		t.Fatal(err)
	}
	for _, dir := range dirs {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("%s is still there: %v", dir, err)
		}
	}
}

// What a subagent still writes while the threads are stopped is asked about, and
// the subagents before it are still there.
func TestARefusedDeletionTakesNoSubagent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	srv := startTestServer(t)
	user := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	project, err := user.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "here", RootPath: initTempGitRepo(t), DefaultBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	parent, err := user.ThreadCreate(ctx, protocol.ThreadCreateParams{ProjectID: project.ID, Title: "Parent", ProviderID: provider.MockDriverID, ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	var subagents []protocol.Thread
	for range 2 {
		d, err := user.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: parent.ID, Title: "Task", Prompt: "inspect"})
		if err != nil {
			t.Fatal(err)
		}
		got, err := user.SubagentStart(ctx, protocol.SubagentStartParams{ParentThreadID: parent.ID, Ref: d.Thread.ID, Placement: protocol.SubagentPlacementFresh})
		if err != nil {
			t.Fatal(err)
		}
		var th protocol.Thread
		eventually(t, 8*time.Second, func() bool {
			th, _ = srv.Store().GetThread(ctx, got.Thread.ID)
			return th.Subagent != nil && th.Subagent.Status == protocol.SubagentStatusDone
		}, "the subagent did not settle")
		subagents = append(subagents, th)
	}
	first, last := subagents[0], subagents[1]
	var stops atomic.Int32 // Of the last.
	deleting, cancel := context.WithCancel(ctx)
	defer cancel()
	srv.Engine().AddOnThreadStop(func(id string) string {
		if id == last.ID {
			switch stops.Add(1) {
			case 1: // All were asked about, and nothing may start again.
				_, err := srv.Engine().MessageSubagent(ctx, protocol.SubagentMessageParams{ParentThreadID: parent.ID, Ref: first.ID, Text: "go on"})
				wantRefusal(t, "a message to a subagent", err, protocol.ErrCodePrecondition, "being deleted")
				_, err = srv.Engine().DeliverAgentNotification(ctx, orchestrator.AgentNotificationParams{TargetThreadID: first.ID, Summary: "done"})
				wantRefusal(t, "a report to a subagent", err, protocol.ErrCodePrecondition, "being deleted")
				draft, err := srv.Engine().DraftSubagent(ctx, protocol.SubagentDraftParams{ParentThreadID: parent.ID, Title: "Later", Prompt: "inspect"})
				if err != nil {
					t.Error(err)
				}
				_, err = srv.Engine().StartSubagent(ctx, protocol.SubagentStartParams{ParentThreadID: parent.ID, Ref: draft.Thread.ID, Placement: protocol.SubagentPlacementFresh})
				wantRefusal(t, "a new subagent", err, protocol.ErrCodePrecondition, "being deleted")
			case 3: // The first is gone by now.
				if _, err := srv.Store().GetThread(ctx, first.ID); !errors.Is(err, store.ErrNotFound) {
					t.Errorf("the first subagent: %v", err)
				}
				cancel()
				time.Sleep(300 * time.Millisecond) // For the server to hear of it.
			}
			if err := os.WriteFile(filepath.Join(last.WorktreePath, "late.go"), []byte("package x\n"), 0o644); err != nil {
				t.Error(err)
			}
		}
		return ""
	})
	var agreed protocol.ThreadDeletePreviewResult
	if err := user.Call(ctx, protocol.MethodThreadDeletePreview, protocol.ThreadDeletePreviewParams{IDs: []string{parent.ID}}, &agreed); err != nil {
		t.Fatal(err)
	}
	yes := protocol.ThreadDeleteParams{ID: parent.ID}
	for _, l := range agreed.Losses {
		yes.Agreed = append(yes.Agreed, l.ID)
	}
	_, err = user.ThreadDeleteWith(ctx, yes)
	losses := protocol.WorkLossesToConfirm(err)
	if len(losses) == 0 || !strings.Contains(err.Error(), "late.go") {
		t.Fatalf("got %v, want a question about the late file", err)
	}
	for _, th := range append(subagents, *parent) {
		if _, err := srv.Store().GetThread(ctx, th.ID); err != nil {
			t.Errorf("%s is gone: %v", th.ID, err)
		}
	}
	if _, err := os.Stat(subagents[0].WorktreePath); err != nil {
		t.Errorf("the folder of the first is gone: %v", err)
	}
	for _, l := range losses {
		yes.Agreed = append(yes.Agreed, l.ID)
	}
	// It goes on to its end if the one who asked for it doesn't wait.
	if _, err := user.ThreadDeleteWith(deleting, yes); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	eventually(t, 8*time.Second, func() bool {
		_, err := srv.Store().GetThread(ctx, parent.ID)
		return errors.Is(err, store.ErrNotFound)
	}, "the thread is left")
	for _, th := range subagents {
		if _, err := os.Stat(th.WorktreePath); !os.IsNotExist(err) {
			t.Errorf("the folder of a subagent is left: %v", err)
		}
	}
}

// subagentBeyond has a machine start a subagent of its thread on a further one,
// with a file that is only there. It returns the file.
func subagentBeyond(t *testing.T, on *server.Server, parentID string) (file string) {
	t.Helper()
	ctx := t.Context()
	third := startTestServer(t)
	cli := newConnectedClient(t, on, on.Tokens().Full, protocol.ScopeFull)
	host, err := cli.HostAdd(ctx, protocol.HostAddParams{Name: "third", Transport: protocol.HostTransportDirect, HTTPURL: third.URL(), WSURL: third.WSURL(), Token: third.Tokens().Full})
	if err != nil {
		t.Fatal(err)
	}
	proj, err := third.Store().CreateProject(ctx, protocol.ProjectCreateParams{Name: "third", RootPath: initTempGitRepo(t), DefaultBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := cli.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: parentID, Title: "Beyond", Prompt: "inspect", HostID: host.ID, ProjectID: proj.ID})
	if err != nil {
		t.Fatal(err)
	}
	got, err := cli.SubagentStart(ctx, protocol.SubagentStartParams{ParentThreadID: parentID, Ref: d.Thread.ID, Placement: protocol.SubagentPlacementFresh})
	if err != nil {
		t.Fatal(err)
	}
	var th protocol.Thread
	eventually(t, 8*time.Second, func() bool {
		th, _ = third.Store().GetThread(ctx, got.Thread.ID)
		return th.Subagent != nil && th.Subagent.Status == protocol.SubagentStatusDone
	}, "the subagent beyond did not settle")
	file = filepath.Join(th.WorktreePath, "beyond.go")
	if err := os.WriteFile(file, []byte("package x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return file
}

// A subagent on another machine has one on a third. The question names its work
// and where that is.
func TestDeletingAThreadAsksForWorkBeyondTheNextMachine(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	hub, peer := startTestServer(t), startTestServer(t)
	user := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	host, err := user.HostAdd(ctx, protocol.HostAddParams{Name: "worker", Transport: protocol.HostTransportDirect, HTTPURL: peer.URL(), WSURL: peer.WSURL(), Token: peer.Tokens().Full})
	if err != nil {
		t.Fatal(err)
	}
	here, err := user.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "here", RootPath: initTempGitRepo(t), DefaultBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	there, err := peer.Store().CreateProject(ctx, protocol.ProjectCreateParams{Name: "there", RootPath: initTempGitRepo(t), DefaultBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	parent, err := user.ThreadCreate(ctx, protocol.ThreadCreateParams{ProjectID: here.ID, Title: "Parent", ProviderID: provider.MockDriverID, ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := user.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: parent.ID, Title: "Task", Prompt: "inspect", HostID: host.ID, ProjectID: there.ID})
	if err != nil {
		t.Fatal(err)
	}
	got, err := user.SubagentStart(ctx, protocol.SubagentStartParams{ParentThreadID: parent.ID, Ref: d.Thread.ID, Placement: protocol.SubagentPlacementFresh})
	if err != nil {
		t.Fatal(err)
	}
	var th protocol.Thread
	eventually(t, 8*time.Second, func() bool {
		th, _ = peer.Store().GetThread(ctx, got.Thread.ID)
		return th.Subagent != nil && th.Subagent.Status == protocol.SubagentStatusDone
	}, "the subagent did not settle")
	if err := os.WriteFile(filepath.Join(th.WorktreePath, "there.go"), []byte("package x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	beyond := subagentBeyond(t, peer, th.ID)

	_, err = user.ThreadDelete(ctx, parent.ID)
	// What a machine forwards says where it is, too.
	if on := protocol.WorkLossesToConfirm(func() error { _, err := user.ThreadDelete(ctx, th.ID); return err }()); len(on) != 2 || on[0].Machine != "worker" || on[1].Machine != "third" {
		t.Fatalf("the refusal that the hub passes on has %+v", on)
	}
	losses := protocol.WorkLossesToConfirm(err)
	if len(losses) != 2 || losses[0].Machine != "worker" || losses[1].Machine != "third" {
		t.Fatalf("got %v, want the work on both machines", err)
	}
	if _, err := os.Stat(beyond); err != nil {
		t.Fatal(err)
	}
	if _, err := user.ThreadDeleteWith(ctx, protocol.ThreadDeleteParams{ID: parent.ID, Agreed: []string{losses[0].ID, losses[1].ID}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(beyond); !os.IsNotExist(err) {
		t.Fatalf("the work beyond is still there: %v", err)
	}
}

func TestWorktreeDeletePreview(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	srv := startTestServer(t)
	user := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	proj, err := user.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "p", RootPath: initTempGitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	th, err := user.ThreadCreate(ctx, protocol.ThreadCreateParams{ProjectID: proj.ID, Title: "Work", WorktreeMode: "worktree"})
	if err != nil {
		t.Fatal(err)
	}
	list, err := user.WorktreeList(ctx, protocol.WorktreeListParams{ProjectID: proj.ID})
	if err != nil || len(list.Worktrees) != 1 {
		t.Fatalf("%+v, %v", list, err)
	}
	id := list.Worktrees[0].ID
	if err := os.WriteFile(filepath.Join(th.WorktreePath, "mine.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	var loss protocol.WorkLoss
	if err := user.Call(ctx, protocol.MethodWorktreeDeletePreview, protocol.IDParams{ID: id}, &loss); err != nil || loss.ChangedCount != 1 {
		t.Fatalf("%+v, %v", loss, err)
	}
	if _, err := user.WorktreeDelete(ctx, protocol.WorktreeDeleteParams{ID: id}); len(protocol.WorkLossesToConfirm(err)) != 1 {
		t.Fatalf("deleted unasked: %v", err)
	}
	if _, err := user.WorktreeDelete(ctx, protocol.WorktreeDeleteParams{ID: id, Agreed: []string{loss.ID}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(th.WorktreePath); !os.IsNotExist(err) {
		t.Fatal("it is still there")
	}
}

// Each turn makes the folder for a thread's screenshots. Only what is in it is work.
func TestDeletingAThreadAsksOnlyForScreenshotsThatExist(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	srv := startTestServer(t)
	user := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	proj, err := user.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "p", RootPath: initTempGitRepo(t), DefaultBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	parent, err := user.ThreadCreate(ctx, protocol.ThreadCreateParams{ProjectID: proj.ID, Title: "Parent", ProviderID: provider.MockDriverID, ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := user.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: parent.ID, Title: "Task", Prompt: "inspect"})
	if err != nil {
		t.Fatal(err)
	}
	started, err := user.SubagentStart(ctx, protocol.SubagentStartParams{ParentThreadID: parent.ID, Ref: d.Thread.ID, Placement: protocol.SubagentPlacementFresh})
	if err != nil {
		t.Fatal(err)
	}
	var sub protocol.Thread
	eventually(t, 8*time.Second, func() bool {
		sub, _ = srv.Store().GetThread(ctx, started.Thread.ID)
		return sub.Subagent != nil && sub.Subagent.Status == protocol.SubagentStatusDone
	}, "the subagent did not settle")
	shots, err := store.OpenWorkspaceArtifacts(sub.WorktreePath, sub.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer shots.Close()
	losses := func() []protocol.WorkLoss {
		t.Helper()
		var res protocol.ThreadDeletePreviewResult
		if err := user.Call(ctx, protocol.MethodThreadDeletePreview, protocol.ThreadDeletePreviewParams{IDs: []string{parent.ID}}, &res); err != nil {
			t.Fatal(err)
		}
		return res.Losses
	}

	if err := shots.WriteFile("shot.png", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := losses(); len(got) != 1 || got[0].IgnoredCount != 1 {
		t.Errorf("with a screenshot the preview has %+v", got)
	}
	if _, err := user.ThreadDelete(ctx, parent.ID); len(protocol.WorkLossesToConfirm(err)) != 1 {
		t.Errorf("a screenshot went unasked: %v", err)
	}
	if err := shots.Remove("shot.png"); err != nil {
		t.Fatal(err)
	}
	if got := losses(); len(got) != 0 {
		t.Errorf("without screenshots the preview has %+v", got)
	}
	if _, err := user.ThreadDelete(ctx, parent.ID); err != nil {
		t.Errorf("without screenshots: %v", err)
	}
}

// Two subagents have work on a sandbox that goes with them. The user is asked
// about the sandbox, and that is enough, although they are deleted one by one.
func TestAYesToASandboxCoversTheWorkOnIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	peer := startTestServer(t)
	adapter := newMockSandboxAdapter(t, protocol.SandboxProviderBoat, nil)
	adapter.targetServers = []*server.Server{peer}
	dir := t.TempDir()
	secrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: dir, DisableKeychain: true, DisableEnv: true})
	hub := startPoolServer(t, ctx, server.Config{DataDir: dir, ListenAddr: "127.0.0.1:0", Registry: provider.NewRegistry(provider.NewMockAdapter()), Sandboxes: sandbox.NewRegistry(secrets, adapter), SkipSandboxBootstrap: true})
	user := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	seedMockBoatOAuth(t, secrets, "boat_live_covers_1234")
	box, err := user.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "box", Ephemeral: true})
	if err != nil || box.Host == nil {
		t.Fatalf("%+v, %v", box, err)
	}
	here, err := user.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "here", RootPath: initTempGitRepo(t), DefaultBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	there, err := peer.Store().CreateProject(ctx, protocol.ProjectCreateParams{Name: "there", RootPath: initTempGitRepo(t), DefaultBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	parent, err := user.ThreadCreate(ctx, protocol.ThreadCreateParams{ProjectID: here.ID, Title: "Parent", ProviderID: provider.MockDriverID, ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	var onBox []string
	for range 2 {
		d, err := user.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: parent.ID, Title: "Task", Prompt: "inspect", HostID: box.Host.ID, ProjectID: there.ID})
		if err != nil {
			t.Fatal(err)
		}
		got, err := user.SubagentStart(ctx, protocol.SubagentStartParams{ParentThreadID: parent.ID, Ref: d.Thread.ID, Placement: protocol.SubagentPlacementFresh})
		if err != nil {
			t.Fatal(err)
		}
		eventually(t, 8*time.Second, func() bool {
			th, _ := peer.Store().GetThread(ctx, got.Thread.ID)
			return th.Subagent != nil && th.Subagent.Status == protocol.SubagentStatusDone
		}, "the subagent did not settle")
		th, err := peer.Store().GetThread(ctx, got.Thread.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(th.WorktreePath, "mine.go"), []byte("package x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		onBox = append(onBox, th.ID)
	}
	beyond := subagentBeyond(t, peer, onBox[0]) // A yes to the sandbox isn't one to this.
	var goes protocol.ThreadDeletePreviewResult
	// One of the two alone doesn't take the sandbox, where the other has work.
	if err := user.Call(ctx, protocol.MethodThreadDeletePreview, protocol.ThreadDeletePreviewParams{IDs: onBox[1:]}, &goes); err != nil || len(goes.Sandboxes) != 0 || len(goes.Losses) != 1 {
		t.Fatalf("the preview of one of two has %+v, %v", goes, err)
	}
	if _, err := user.ThreadDelete(ctx, onBox[1]); len(protocol.WorkLossesToConfirm(err)) != 1 || len(protocol.SandboxDeletesToConfirm(err)) != 0 {
		t.Fatalf("one of two: %v", err)
	}
	// Nor does it when the other is archived, which keeps its folder.
	if _, err := peer.Store().SetThreadArchived(ctx, onBox[0], true); err != nil {
		t.Fatal(err)
	}
	goes = protocol.ThreadDeletePreviewResult{}
	if err := user.Call(ctx, protocol.MethodThreadDeletePreview, protocol.ThreadDeletePreviewParams{IDs: onBox[1:]}, &goes); err != nil || len(goes.Sandboxes) != 0 {
		t.Fatalf("the preview of one of two, the other archived, has %+v, %v", goes, err)
	}
	if _, err := peer.Store().SetThreadArchived(ctx, onBox[0], false); err != nil {
		t.Fatal(err)
	}
	goes = protocol.ThreadDeletePreviewResult{}
	if err := user.Call(ctx, protocol.MethodThreadDeletePreview, protocol.ThreadDeletePreviewParams{IDs: []string{parent.ID}}, &goes); err != nil || len(goes.Sandboxes) != 1 || len(goes.Losses) != 1 || goes.Losses[0].Machine != "third" {
		t.Fatalf("the preview has %+v, %v", goes, err)
	}
	if _, err := user.ThreadDeleteWith(ctx, protocol.ThreadDeleteParams{ID: parent.ID, DeleteSandbox: true, AllowHistoryLoss: true, Agreed: []string{"sandbox-delete:another"}}); len(protocol.SandboxDeletesToConfirm(err)) != 1 || adapter.deleteCalls.Load() != 0 {
		t.Fatalf("a yes for another sandbox: %v", err)
	}
	box0 := goes.Sandboxes[0].AgreeID()
	if _, err := user.ThreadDeleteWith(ctx, protocol.ThreadDeleteParams{ID: parent.ID, Agreed: []string{box0}}); len(protocol.WorkLossesToConfirm(err)) != 1 || adapter.deleteCalls.Load() != 0 {
		t.Fatalf("a yes to the sandbox alone: %v", err)
	}
	if _, err := os.Stat(beyond); err != nil {
		t.Fatal(err)
	}
	if _, err := user.ThreadDeleteWith(ctx, protocol.ThreadDeleteParams{ID: parent.ID, Agreed: []string{box0, goes.Losses[0].ID}}); err != nil {
		t.Fatalf("asked again: %v", err)
	}
	if _, err := os.Stat(beyond); !os.IsNotExist(err) {
		t.Fatalf("the work beyond is still there: %v", err)
	}
	if n := adapter.deleteCalls.Load(); n != 1 {
		t.Fatalf("the sandbox was deleted %d times", n)
	}
}

// Work that comes on a further machine after the user has agreed keeps the
// sandbox, and work that comes on the sandbox itself doesn't.
func TestTakeOffSandboxTellsOfNewWorkBeyondIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	box := startTestServer(t)
	cli := newConnectedClient(t, box, box.Tokens().Full, protocol.ScopeFull)
	proj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "box", RootPath: initTempGitRepo(t), DefaultBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	parent, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{ProjectID: proj.ID, Title: "Parent", ProviderID: provider.MockDriverID, ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := cli.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: parent.ID, Title: "Task", Prompt: "inspect"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := cli.SubagentStart(ctx, protocol.SubagentStartParams{ParentThreadID: parent.ID, Ref: d.Thread.ID, Placement: protocol.SubagentPlacementFresh})
	if err != nil {
		t.Fatal(err)
	}
	var th protocol.Thread
	eventually(t, 8*time.Second, func() bool {
		th, _ = box.Store().GetThread(ctx, got.Thread.ID)
		return th.Subagent != nil && th.Subagent.Status == protocol.SubagentStatusDone
	}, "the subagent did not settle")
	if err := os.WriteFile(filepath.Join(th.WorktreePath, "on.go"), []byte("package x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	beyond := subagentBeyond(t, box, parent.ID)

	yes := protocol.ThreadDeleteParams{Agreed: []string{"sandbox-delete:box"}}
	losses := protocol.WorkLossesToConfirm(server.TakeOffSandbox(ctx, cli, []string{parent.ID}, &yes, 10*time.Second))
	if len(losses) != 1 || losses[0].Machine != "third" {
		t.Fatalf("asks about %+v, want only what is beyond", losses)
	}
	if _, err := os.Stat(beyond); err != nil {
		t.Fatal(err)
	}
	if err := server.TakeOffSandbox(ctx, cli, []string{parent.ID}, nil, 10*time.Second); err != nil {
		t.Fatalf("the machine stays, but: %v", err)
	}
	if _, err := os.Stat(beyond); err != nil {
		t.Fatal(err)
	}
	yes.Agreed = append(yes.Agreed, losses[0].ID)
	if err := server.TakeOffSandbox(ctx, cli, []string{parent.ID}, &yes, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := box.Store().GetThread(ctx, parent.ID); err == nil {
		t.Fatal("the thread is still there")
	}
}
