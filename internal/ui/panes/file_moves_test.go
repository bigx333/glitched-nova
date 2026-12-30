package panes_test

import (
	"context"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
)

const leftBehind = "This thread has moved. This file is still in its old folder."

func moveThread(st *state.AppState, tt *ui.Tester, hostID, root string) {
	st.Threads[0].HostID, st.Threads[0].WorktreePath = hostID, root
	st.Touch(state.DomainThreads, state.DomainData)
	for range 3 {
		tt.Frame()
	}
}

// Unsaved text stays when the thread moves, and is saved where the file is.
func TestUnsavedFileStaysWhenItsThreadMoves(t *testing.T) {
	for name, to := range map[string][2]string{
		"folder":  {"", "/wt/two"},
		"machine": {"h-vps", "/wt/one"},
		"both":    {"h-vps", "/wt/two"},
	} {
		t.Run(name, func(t *testing.T) {
			b, st, _, tt, buffer := newRootedFile(t, "one")
			b.mu.Lock()
			b.files["/wt/two|notes.txt"] = "the other"
			b.mu.Unlock()
			mine := buffer()
			mine.Set("mine")
			tt.Frame()
			moveThread(st, tt, to[0], to[1])
			if buffer() != mine || mine.String() != "mine" || len(st.UnsavedWork()) != 1 {
				t.Fatalf("shows %q, unsaved %q", buffer().String(), st.UnsavedWork())
			}
			if !tt.HasText(leftBehind) {
				t.Errorf("doesn't tell of the move: %q", tt.Texts())
			}
			if err := tt.Click("Save"); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, tt, "the save", func() bool { return len(st.Toasts) > 0 })
			b.mu.Lock()
			if w := b.writes[0]; w.HostID != "" || w.RootPath != "/wt/one" || w.Content != "mine" || w.ExpectedSHA != "sha-1" {
				t.Errorf("wrote %+v", w)
			}
			b.mu.Unlock()

			// Saved, it is still that file, until it is read again.
			st.Preferences.CodeFontSize++
			st.Touch(state.DomainTheme)
			tt.Frame()
			if buffer() != mine || !tt.HasText(leftBehind) {
				t.Errorf("after the save it shows %q: %q", buffer().String(), tt.Texts())
			}
			if err := tt.Click("Reload file"); err != nil {
				t.Fatal(err)
			}
			want := b.files[to[1]+"|notes.txt"]
			waitUntil(t, tt, "the thread's file", func() bool { return buffer() != mine && buffer().String() == want })
			b.mu.Lock()
			if r := b.reads[len(b.reads)-1]; r.HostID != to[0] || r.RootPath != to[1] {
				t.Errorf("read %+v", r)
			}
			b.mu.Unlock()
			if tt.HasText(leftBehind) {
				t.Error("still says that it is in the old folder")
			}
		})
	}
}

// Back in its folder, the thread has the file again. One without edits follows it.
func TestFileFollowsItsThread(t *testing.T) {
	b, st, _, tt, buffer := newRootedFile(t, "one")
	b.mu.Lock()
	b.files["/wt/two|notes.txt"] = "the other"
	b.mu.Unlock()
	buffer().Set("mine")
	tt.Frame()
	moveThread(st, tt, "", "/wt/two")
	moveThread(st, tt, "", "/wt/one")
	if buffer().String() != "mine" || tt.HasText(leftBehind) {
		t.Errorf("back it shows %q: %q", buffer().String(), tt.Texts())
	}
	buffer().Undo()
	tt.Frame()
	if buffer().Modified() {
		t.Fatal("it has edits")
	}
	moveThread(st, tt, "", "/wt/two")
	waitUntil(t, tt, "the other file", func() bool { return buffer().String() == "the other" })
	if tt.HasText(leftBehind) {
		t.Error("says that it is in the old folder")
	}
}

// A save that fails as its machine goes to sleep leaves the text, also once that is
// awake.
func TestUnsavedFileStaysWhileItsMachineSleeps(t *testing.T) {
	b, st, _, tt, buffer := newRootedFile(t, "one")
	st.Hosts = []protocol.Host{{ID: "h-boat", Kind: protocol.HostKindSandbox}}
	st.Sandboxes = []protocol.SandboxInstance{{ID: "sb", ProviderID: protocol.SandboxProviderBoat, HostID: "h-boat", State: "running"}}
	moveThread(st, tt, "h-boat", "/wt/one")
	waitUntil(t, tt, "the file on the machine", func() bool { return buffer().String() == "one" && tt.HasText("Save") })
	mine := buffer()
	mine.Set("mine")
	tt.Frame()
	b.mu.Lock()
	b.writeErr = protocol.NewRPCError(protocol.ErrCodeUnavailable, "it went to sleep", false)
	b.mu.Unlock()
	if err := tt.Click("Save"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, tt, "the error", func() bool { return tt.HasText("it went to sleep") })
	b.mu.Lock()
	reads := len(b.reads)
	b.mu.Unlock()
	for _, s := range []string{"stopped", "running"} {
		st.Sandboxes[0].State = s
		st.Touch(state.DomainData)
		for range 5 {
			tt.Frame()
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if buffer() != mine || mine.String() != "mine" || !tt.HasText("Save") || len(b.reads) != reads {
		t.Errorf("shows %q after %d more reads: %q", buffer().String(), len(b.reads)-reads, tt.Texts())
	}
}

// A Drive file isn't in the folder of the thread, and its text stays too.
func TestUnsavedDriveFileStaysWhenItsThreadMoves(t *testing.T) {
	st := state.NewAppState(&rootedFSBackend{})
	st.UpsertThread(protocol.Thread{ID: "thr-1", WorktreePath: "/wt/one"})
	mgr := panes.NewManager()
	t.Cleanup(mgr.Close)
	tab := state.PaneTab{ID: "drive", Kind: state.PaneDriveFile, Title: "a.md", Path: "a.md", ResourceID: "vol"}
	tt := ui.NewTester(func() { mgr.RenderPane(st, "thr-1", tab, "side", true) }, 900, 600)
	t.Cleanup(tt.Close)
	buffer := func() *editor.Buffer { return panes.FileBufferForTest(mgr, "thr-1", "drive") }
	waitUntil(t, tt, "the file", func() bool { return buffer().String() == "in Drive" })
	mine := buffer()
	mine.Set("mine")
	tt.Frame()
	moveThread(st, tt, "h-vps", "/wt/two")
	if buffer() != mine || mine.String() != "mine" || tt.HasText(leftBehind) {
		t.Errorf("shows %q: %q", buffer().String(), tt.Texts())
	}
}

// If the old folder is gone, a save says so and the text stays.
func TestUnsavedFileStaysWhenItsFolderIsGone(t *testing.T) {
	b, st, _, tt, buffer := newRootedFile(t, "one")
	buffer().Set("mine")
	tt.Frame()
	moveThread(st, tt, "", "/wt/two")
	b.mu.Lock()
	b.writeErr = protocol.NewRPCError(protocol.ErrCodeNotFound, "workspace fs: resolve root: no such file", false)
	b.mu.Unlock()
	if err := tt.Click("Save"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, tt, "the error", func() bool { return tt.HasText("The folder that this file was in isn't there any more.") })
	if buffer().String() != "mine" || !buffer().Modified() {
		t.Errorf("shows %q", buffer().String())
	}
}

// A save on its way holds the text and its place, also if it is undone meanwhile.
func TestUndoWhileASaveIsOnItsWay(t *testing.T) {
	for name, fail := range map[string]bool{"saved": false, "failed": true} {
		t.Run(name, func(t *testing.T) {
			b, st, _, tt, buffer := newRootedFile(t, "one")
			b.files["/wt/two|notes.txt"] = "the other"
			b.writeGate = make(chan struct{})
			if fail {
				b.writeErr = protocol.NewRPCError(protocol.ErrCodeUnavailable, "no answer", false)
			}
			mine := buffer()
			mine.Set("mine")
			tt.Frame()
			if err := tt.Click("Save"); err != nil {
				t.Fatal(err)
			}
			mine.Undo()
			tt.Frame()
			if mine.String() != "one" || mine.Modified() || len(st.UnsavedWork()) != 1 {
				t.Fatalf("shows %q, unsaved %q", mine.String(), st.UnsavedWork())
			}
			if !fail {
				moveThread(st, tt, "", "/wt/two")
			}
			close(b.writeGate)
			waitUntil(t, tt, "the reply", func() bool { return len(st.Toasts) > 0 })
			if fail { // It may have been written.
				moveThread(st, tt, "", "/wt/two")
			}
			for range 3 {
				tt.Frame()
			}
			if buffer() != mine || mine.String() != "one" || len(st.UnsavedWork()) != 1 || !fail && !tt.HasText(leftBehind) {
				t.Errorf("shows %q, unsaved %q: %q", buffer().String(), st.UnsavedWork(), tt.Texts())
			}
		})
	}
}

// The reply to a save doesn't count for a file that was read since.
func TestLateReplyToASaveOfAnotherFile(t *testing.T) {
	b, st, _, tt, buffer := newRootedFile(t, "one")
	b.files["/wt/two|notes.txt"] = "the other"
	b.writeGate = make(chan struct{})
	if err := tt.Click("Save"); err != nil { // without an edit
		t.Fatal(err)
	}
	moveThread(st, tt, "", "/wt/two")
	if err := tt.Click("Reload file"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if st.Modal == nil {
		t.Fatal("doesn't ask before it gives up a text that is being saved")
	}
	st.Modal.OnConfirm()
	waitUntil(t, tt, "the other file", func() bool { return buffer().String() == "the other" })
	close(b.writeGate)
	waitUntil(t, tt, "the write", func() bool { b.mu.Lock(); defer b.mu.Unlock(); return len(b.writes) == 1 })
	time.Sleep(50 * time.Millisecond) // The reply says nothing to wait for.
	tt.Frame()
	if len(st.Toasts) != 0 {
		t.Errorf("says %+v", st.Toasts)
	}
	buffer().Set("the other, edited")
	tt.Frame()
	if err := tt.Click("Save"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, tt, "the save", func() bool { return len(st.Toasts) == 1 })
	b.mu.Lock()
	defer b.mu.Unlock()
	if w := b.writes[1]; w.RootPath != "/wt/two" || w.ExpectedSHA != "sha-1" {
		t.Errorf("wrote %+v", w)
	}
}

// pinningHub notes which hub a write was meant for.
type pinningHub struct {
	*rootedFSBackend
	hub     string
	wroteTo chan string
}

func (h *pinningHub) PinHub(shown state.HubProfileView) state.Backend {
	return &pinningHub{h.rootedFSBackend, shown.ID, h.wroteTo}
}

func (h *pinningHub) Call(ctx context.Context, method string, params, result any) error {
	if method == protocol.MethodFSWrite {
		h.wroteTo <- h.hub
	}
	return h.rootedFSBackend.Call(ctx, method, params, result)
}

// A save goes to the hub on screen when it was asked for, and its reply counts only
// there.
func TestSaveWhileTheHubIsSwitched(t *testing.T) {
	b, st, _, tt, buffer := newRootedFile(t, "one")
	hub := &pinningHub{b, "any", make(chan string, 1)}
	st.Backend = hub
	st.SetActiveHub(state.HubProfileView{ID: "a"})
	b.writeGate = make(chan struct{})
	mine := buffer()
	mine.Set("mine")
	tt.Frame()
	if err := tt.Click("Save"); err != nil {
		t.Fatal(err)
	}
	if to := <-hub.wroteTo; to != "a" {
		t.Errorf("wrote to %q", to)
	}
	st.SetActiveHub(state.HubProfileView{ID: "b"})
	close(b.writeGate)
	waitUntil(t, tt, "the write", func() bool { b.mu.Lock(); defer b.mu.Unlock(); return len(b.writes) == 1 })
	time.Sleep(50 * time.Millisecond) // The reply says nothing to wait for.
	tt.Frame()
	if len(st.Toasts) != 0 || !mine.Modified() || len(st.UnsavedWork()) != 1 {
		t.Errorf("says %+v, unsaved %q", st.Toasts, st.UnsavedWork())
	}
}

// A save that is refused wrote nothing, but one before it without an answer may have.
func TestRefusedSaveOfAFile(t *testing.T) {
	for name, lost := range map[string]bool{"alone": false, "after one without an answer": true} {
		t.Run(name, func(t *testing.T) {
			b, st, _, tt, buffer := newRootedFile(t, "one")
			save := func(err error) {
				t.Helper()
				b.mu.Lock()
				b.writeErr = err
				b.mu.Unlock()
				st.Toasts = nil
				tt.Frame()
				if err := tt.Click("Save"); err != nil {
					t.Fatal(err)
				}
				waitUntil(t, tt, "the reply", func() bool { return len(st.Toasts) > 0 })
				tt.Frame()
			}
			if lost {
				buffer().Set("mine")
				save(context.DeadlineExceeded)
				buffer().Undo()
			}
			save(protocol.NewRPCError(protocol.ErrCodeNotFound, "workspace fs: resolve root: no such file", false))
			if unsaved := len(st.UnsavedWork()) == 1; buffer().Modified() || unsaved != lost {
				t.Errorf("unsaved: %q", st.UnsavedWork())
			}
			if save(nil); len(st.UnsavedWork()) != 0 {
				t.Errorf("saved, but unsaved: %q", st.UnsavedWork())
			}
		})
	}
}

// A save goes to the machine that the file was read from, also in the moment in
// which the pane hasn't seen yet that the thread is on another.
func TestSaveBeforeThePaneSeesTheMove(t *testing.T) {
	b, st, _, tt, buffer := newRootedFile(t, "one")
	buffer().Set("mine")
	tt.Frame()
	st.Threads[0].HostID = "h-vps" // without a Touch
	if err := tt.Click("Save"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, tt, "the save", func() bool { return len(st.Toasts) > 0 })
	b.mu.Lock()
	defer b.mu.Unlock()
	if w := b.writes[0]; w.HostID != "" {
		t.Errorf("wrote %+v", w)
	}
}
