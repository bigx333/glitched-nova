package server_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func (f *folderFixture) write(dir, text string) {
	f.Helper()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte(text), 0o644); err != nil {
		f.Fatal(err)
	}
}

func (f *folderFixture) has(dir, want string) {
	f.Helper()
	if got, err := os.ReadFile(filepath.Join(dir, "a.txt")); err != nil || string(got) != want {
		f.Errorf("%s has %q, want %q, %v", dir, got, want, err)
	}
}

func (f *folderFixture) preview(id, checkpoint string) (p protocol.ThreadRollbackPreview, err error) {
	err = f.user.Call(f.Context(), protocol.MethodThreadRollbackPreview, protocol.ThreadRollbackParams{ThreadID: id, CheckpointID: checkpoint}, &p)
	return p, err
}

// worked is a thread whose turn left "one" in dir, and the preview of a rollback to it.
func (f *folderFixture) worked(th *protocol.Thread, dir string) (p protocol.ThreadRollbackPreview) {
	f.Helper()
	f.write(dir, "one")
	f.send(th.ID)
	f.rest(th.ID)
	eventually(f.T, 20*time.Second, func() bool {
		var err error
		p, err = f.preview(th.ID, "")
		return err == nil && p.CheckpointID != ""
	}, "the turn has no checkpoint")
	return p
}

func (f *folderFixture) rollBack(id string) *protocol.RollbackUndo {
	f.Helper()
	p, err := f.preview(id, "")
	if err != nil || len(p.Files) != 1 {
		f.Fatalf("the rollback changes %+v, %v", p.Files, err)
	}
	res, err := f.user.ThreadRollback(f.Context(), p.Agreed(id))
	if err != nil || res.Undo == nil {
		f.Fatalf("%+v, %v", res, err)
	}
	return res.Undo
}

// A rollback never writes the files of one folder into another, wherever the thread is.
func TestRollbackStaysInItsFolder(t *testing.T) {
	t.Parallel()
	f := newFolderFixture(t)
	th := f.thread("T", "checkout")
	at := f.worked(th, f.old)
	other := must[*protocol.Project](t, "project")(f.user.ProjectCreate(t.Context(), protocol.ProjectCreateParams{Name: "other", RootPath: f.newRepo("other")}))
	f.write(other.RootPath, "of the other")
	moveTo := func(p *protocol.Project) {
		t.Helper()
		if now, err := f.user.ThreadUpdate(t.Context(), protocol.ThreadUpdateParams{ID: th.ID, ProjectID: &p.ID}); err != nil || now.WorktreePath != p.RootPath {
			t.Fatalf("%+v, %v", now, err)
		}
	}
	undoRPC := func(undo *protocol.RollbackUndo) error {
		return f.user.Call(t.Context(), protocol.MethodThreadRollbackUndo, protocol.ThreadRollbackUndoParams{ThreadID: th.ID, UndoID: undo.ID}, nil)
	}

	moveTo(other)
	says := "These files belong to " + f.old + ", where this thread worked then. Move the thread back there to roll them back."
	_, err := f.preview(th.ID, "")
	f.refused(err, says)
	_, err = f.preview(th.ID, at.CheckpointID)
	f.refused(err, says)
	_, err = f.user.ThreadRollback(t.Context(), protocol.ThreadRollbackParams{ThreadID: th.ID, CheckpointID: at.CheckpointID, State: at.State})
	f.refused(err, says)
	f.has(other.RootPath, "of the other")

	moveTo(f.project)
	f.write(f.old, "two")
	undo := f.rollBack(th.ID)
	f.has(f.old, "one")
	moveTo(other)
	if err := undoRPC(undo); err == nil {
		t.Error("the undo was allowed in another folder")
	}
	f.has(other.RootPath, "of the other")
	f.has(f.old, "one")
	moveTo(f.project)
	if err := undoRPC(undo); err != nil {
		t.Error(err)
	}
	f.has(f.old, "two")

	moveTo(other)
	if err := os.RemoveAll(f.old); err != nil {
		t.Fatal(err)
	}
	_, err = f.preview(th.ID, "")
	f.refused(err, "These files were saved for "+f.old+", which isn't there any more. Newer turns can be rolled back.")
	f.worked(th, other.RootPath)
	f.write(other.RootPath, "two")
	f.rollBack(th.ID)
	f.has(other.RootPath, "one")
}

// A folder that was moved is still the one that its checkpoints are of.
func TestRollbackFollowsAMovedFolder(t *testing.T) {
	t.Parallel()
	f := newFolderFixture(t)
	checkout, worktree := f.thread("In the checkout", "checkout"), f.thread("In a worktree", "worktree")
	f.worked(checkout, f.old)
	f.worked(worktree, worktree.WorktreePath)
	to := f.move("old", "new")
	if _, err := f.set(to); err != nil {
		t.Fatal(err)
	}
	for id, dir := range map[string]string{checkout.ID: to, worktree.ID: worktree.WorktreePath} {
		f.write(dir, "two")
		f.rollBack(id)
		f.has(dir, "one")
	}
}

// While the old folder is still there, its files aren't those of a copy.
func TestRollbackLeavesACopyAlone(t *testing.T) {
	t.Parallel()
	f := newFolderFixture(t)
	th := f.thread("T", "checkout")
	f.worked(th, f.old)
	to := f.at("copy")
	if out, err := exec.Command("cp", "-a", f.old, to).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if _, err := f.set(to); err != nil {
		t.Fatal(err)
	}
	if _, err := f.preview(th.ID, ""); err == nil || !strings.Contains(err.Error(), "These files belong to "+f.old+",") {
		t.Errorf("%v", err)
	}
}

// A link can lead to another folder later. The files are those of the one it led to.
func TestRollbackBehindALink(t *testing.T) {
	t.Parallel()
	f := newFolderFixture(t)
	link, other := f.at("link"), f.at("other")
	point := func(to string) {
		t.Helper()
		_ = os.Remove(link)
		if err := os.Symlink(to, link); err != nil {
			t.Fatal(err)
		}
	}
	point(f.old)
	th := must[*protocol.Thread](t, "thread")(f.user.ThreadCreate(t.Context(), protocol.ThreadCreateParams{
		ProjectID: f.project.ID, Title: "T", WorktreeMode: "checkout", WorktreePath: link, ProviderID: "mock", ModelID: "mock-sonnet"}))
	if th.WorktreePath != link {
		t.Fatalf("the thread is in %s, so this tests nothing", th.WorktreePath)
	}
	f.worked(th, f.old)
	f.git(f.old, "worktree", "add", "-q", other)
	f.write(other, "of the other")
	point(other)
	_, err := f.preview(th.ID, "")
	f.refused(err, "These files belong to "+f.old+",")

	point(f.old)
	f.write(f.old, "two")
	f.rollBack(th.ID)
	f.has(f.old, "one")
	f.has(other, "of the other")

	point(other)
	f.move("old", "new")
	_, err = f.preview(th.ID, "")
	f.refused(err, "These files were saved for "+f.old+", which isn't there any more.")
}
