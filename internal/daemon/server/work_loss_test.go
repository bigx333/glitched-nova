package server_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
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
		if _, err := user.ThreadDeleteWith(ctx, protocol.ThreadDeleteParams{ID: parent.ID, LoseWork: []string{l.ID}}); len(protocol.WorkLossesToConfirm(err)) != 2 {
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
	if _, err := user.ThreadDeleteWith(ctx, protocol.ThreadDeleteParams{ID: parent.ID, LoseWork: []string{losses[0].ID, losses[1].ID}}); err != nil {
		t.Fatal(err)
	}
	for _, dir := range dirs {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("%s is still there: %v", dir, err)
		}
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
	if _, err := user.WorktreeDelete(ctx, protocol.WorktreeDeleteParams{ID: id, LoseWork: []string{loss.ID}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(th.WorktreePath); !os.IsNotExist(err) {
		t.Fatal("it is still there")
	}
}
