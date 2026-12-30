package panes_test

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
)

// driveHub has the files of one volume. The digest of a file is its text.
type driveHub struct {
	state.BaseBackend
	mu     sync.Mutex
	files  map[string]string
	writes []protocol.DriveWriteParams
	reads  int
	during func() // while a write is answered
	noSHA  bool
	noRead bool
	kind   string // of what is read, "text" if empty
	cutOff bool
	lost   bool // the next write is done, but not answered
}

func (h *driveHub) Call(_ context.Context, method string, params, result any) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch method {
	case protocol.MethodDriveRead:
		h.reads++
		if h.noRead {
			return protocol.NewRPCError(protocol.ErrCodeUnavailable, "no answer", false)
		}
		text := h.files[params.(protocol.DriveReadParams).Path]
		fc := protocol.FileContent{Content: text, Kind: cmp.Or(h.kind, "text"), Truncated: h.cutOff, SHA256: text}
		if h.noSHA {
			fc.SHA256 = ""
		}
		*result.(*protocol.FileContent) = fc
		return nil
	case protocol.MethodDriveWrite:
		p := params.(protocol.DriveWriteParams)
		h.writes = append(h.writes, p)
		if was := h.files[p.Path]; p.BaseSHA256 != nil && *p.BaseSHA256 != was {
			return protocol.NewRPCError(protocol.ErrCodeConflict, "changed", false)
		}
		h.files[p.Path] = p.Content
		if h.lost {
			h.lost = false
			return protocol.NewRPCError(protocol.ErrCodeUnavailable, "no answer", false)
		}
		if entry, ok := result.(*protocol.DriveEntry); ok {
			*entry = protocol.DriveEntry{VolumeID: p.VolumeID, Path: p.Path, SHA256: p.Content}
		}
		if during := h.during; during != nil {
			h.during = nil
			h.mu.Unlock()
			during()
			h.mu.Lock()
		}
		return nil
	}
	return state.ErrBackendUnavailable
}

func (h *driveHub) file(name string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.files[name]
}

func (h *driveHub) set(name, text string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.files[name] = text
}

func newDriveFile(t *testing.T, hub *driveHub) (*state.AppState, *ui.Tester, func() *editor.Buffer) {
	t.Helper()
	hub.files = map[string]string{"plan.md": "one"}
	st := state.NewAppState(hub)
	st.UpsertThread(protocol.Thread{ID: "thr-1", WorktreePath: "/wt/one"})
	mgr := panes.NewManager()
	t.Cleanup(mgr.Close)
	tab := state.PaneTab{ID: "drive", Kind: state.PaneDriveFile, Title: "plan.md", Path: "plan.md", ResourceID: "vol"}
	tt := ui.NewTester(func() { mgr.RenderPane(st, "thr-1", tab, "side", true) }, 900, 600)
	t.Cleanup(tt.Close)
	buffer := func() *editor.Buffer { return panes.FileBufferForTest(mgr, "thr-1", "drive") }
	waitUntil(t, tt, "the file", func() bool { return buffer().String() == "one" && tt.HasText("Save") })
	return st, tt, buffer
}

func clickSave(t *testing.T, tt *ui.Tester) {
	t.Helper()
	tt.Frame()
	if err := tt.Click("Save"); err != nil {
		t.Fatal(err)
	}
}

// Each save of a Drive file is made from the one before.
func TestDriveFileIsSavedFromItsVersion(t *testing.T) {
	hub := &driveHub{}
	st, tt, buffer := newDriveFile(t, hub)
	for _, text := range []string{"two", "three"} {
		buffer().Set(text)
		clickSave(t, tt)
		waitUntil(t, tt, "the save", func() bool { return hub.file("plan.md") == text && !buffer().Modified() })
	}
	if st.Modal != nil {
		t.Errorf("asks %q", st.Modal.Title)
	}
}

// Another one's version isn't replaced without a question.
func TestDriveFileAsksBeforeItReplacesAnother(t *testing.T) {
	begin := func(t *testing.T, hub *driveHub) (*state.AppState, *ui.Tester, func() *editor.Buffer) {
		t.Helper()
		st, tt, buffer := newDriveFile(t, hub)
		hub.set("plan.md", "theirs")
		buffer().Set("mine")
		clickSave(t, tt)
		waitUntil(t, tt, "the question", func() bool { return st.Modal != nil })
		if hub.file("plan.md") != "theirs" || !buffer().Modified() || st.Modal.AltLabel != "Keep Both" {
			t.Fatalf("the file is %q, asks %+v", hub.file("plan.md"), st.Modal)
		}
		return st, tt, buffer
	}
	t.Run("replace", func(t *testing.T) {
		hub := &driveHub{}
		st, tt, buffer := begin(t, hub)
		st.Modal.OnConfirm()
		waitUntil(t, tt, "the save", func() bool { return hub.file("plan.md") == "mine" && !buffer().Modified() })
		buffer().Set("mine again")
		clickSave(t, tt)
		waitUntil(t, tt, "the next save", func() bool { return hub.file("plan.md") == "mine again" })
	})
	t.Run("keep both", func(t *testing.T) {
		hub := &driveHub{}
		st, tt, buffer := begin(t, hub)
		hub.set("plan-2.md", "another")
		reads := hub.reads
		st.Modal.OnAlt()
		waitUntil(t, tt, "their version", func() bool { return buffer().String() == "theirs" })
		if hub.file("plan.md") != "theirs" || hub.file("plan-2.md") != "another" || hub.file("plan-3.md") != "mine" || buffer().Modified() {
			t.Errorf("the files are %q", hub.files)
		}
		// Another read would replace what is typed until it is answered.
		if hub.reads != reads+1 {
			t.Errorf("read %d times", hub.reads-reads)
		}
		if last := st.Toasts[len(st.Toasts)-1]; last.Body != "Your text is in plan-3.md" {
			t.Errorf("says %+v", last)
		}
	})
	t.Run("keep both, and typed since", func(t *testing.T) {
		hub := &driveHub{}
		st, tt, buffer := begin(t, hub)
		typed := make(chan struct{})
		hub.during = func() { <-typed }
		st.Modal.OnAlt()
		buffer().Set("mine, and more")
		tt.Frame()
		close(typed)
		toasts := len(st.Toasts)
		waitUntil(t, tt, "the copy", func() bool { return len(st.Toasts) > toasts })
		for range 5 {
			tt.Frame()
		}
		if hub.file("plan-2.md") != "mine" || buffer().String() != "mine, and more" || !buffer().Modified() {
			t.Errorf("the copy is %q, and it shows %q", hub.file("plan-2.md"), buffer().String())
		}
		st.Modal = nil
		clickSave(t, tt) // still not made from their version
		waitUntil(t, tt, "the question", func() bool { return st.Modal != nil })
	})
	// Undone while the copy is written, the text is in no file of the two.
	for name, noRead := range map[string]bool{"undone": false, "undone, and the other isn't read": true} {
		t.Run("keep both, and "+name, func(t *testing.T) {
			hub := &driveHub{}
			st, tt, buffer := begin(t, hub)
			typed := make(chan struct{})
			hub.during = func() { <-typed }
			hub.noRead = noRead
			st.Modal.OnAlt()
			buffer().Undo()
			st.Toasts = nil
			close(typed)
			waitUntil(t, tt, "the copy", func() bool { return len(st.Toasts) > 0 })
			tt.Frame()
			if hub.file("plan-2.md") != "mine" || buffer().String() != "one" || !tt.HasText("Modified") {
				t.Errorf("the copy is %q, and it shows %q: %q", hub.file("plan-2.md"), buffer().String(), tt.Texts())
			}
			if !noRead {
				buffer().Set("theirs")
				waitUntil(t, tt, "no edits", func() bool { return !tt.HasText("Modified") })
				buffer().Undo()
			}
			st.Modal = nil
			clickSave(t, tt)
			waitUntil(t, tt, "the question", func() bool { return st.Modal != nil })
		})
	}
	t.Run("keep both, and the other isn't read", func(t *testing.T) {
		hub := &driveHub{}
		st, tt, buffer := begin(t, hub)
		hub.noRead = true
		st.Modal.OnAlt()
		waitUntil(t, tt, "the error", func() bool { return tt.HasText("no answer") })
		buffer().Undo()
		tt.Frame()
		if hub.file("plan-2.md") != "mine" || buffer().String() != "one" || !tt.HasText("Modified") {
			t.Errorf("shows %q: %q", buffer().String(), tt.Texts())
		}
	})
	for name, change := range map[string]func(*driveHub){
		"too large": func(h *driveHub) { h.cutOff = true },
		"not text":  func(h *driveHub) { h.kind = "binary" },
	} {
		t.Run("keep both, and the other is "+name, func(t *testing.T) {
			hub := &driveHub{}
			st, tt, buffer := begin(t, hub)
			change(hub)
			st.Modal.OnAlt()
			waitUntil(t, tt, "the reason", func() bool {
				return tt.HasText("The other version is too large or isn’t text, so your text stays open here.")
			})
			if hub.file("plan-2.md") != "mine" || buffer().String() != "mine" || !tt.HasText("Modified") {
				t.Errorf("shows %q: %q", buffer().String(), tt.Texts())
			}
		})
	}
	t.Run("keep both, and typed the same", func(t *testing.T) {
		hub := &driveHub{}
		st, tt, buffer := begin(t, hub)
		typed := make(chan struct{})
		hub.during = func() { <-typed }
		st.Modal.OnAlt()
		buffer().Set("mine, and more")
		buffer().Undo()
		close(typed)
		waitUntil(t, tt, "their version", func() bool { return buffer().String() == "theirs" && !buffer().Modified() })
	})
	t.Run("no name is free", func(t *testing.T) {
		hub := &driveHub{}
		st, tt, buffer := begin(t, hub)
		for _, name := range []string{"2", "3", "4", "5", "6", "7", "8", "9", "10", "11"} {
			hub.set("plan-"+name+".md", "taken")
		}
		st.Modal.OnAlt()
		waitUntil(t, tt, "the error", func() bool { return tt.HasText("There are files of all the names that were tried.") })
		if buffer().String() != "mine" || !buffer().Modified() || slices.ContainsFunc(hub.writes, func(p protocol.DriveWriteParams) bool { return p.BaseSHA256 == nil }) {
			t.Errorf("shows %q", buffer().String())
		}
		buffer().Undo()
		tt.Frame()
		if tt.HasText("Modified") {
			t.Error("counts as unsaved, but nothing was written")
		}
	})
}

// If it isn't known which version the text began from, it asks as well.
func TestDriveFileOfAnUnknownVersion(t *testing.T) {
	hub := &driveHub{noSHA: true}
	st, tt, buffer := newDriveFile(t, hub)
	buffer().Set("mine")
	clickSave(t, tt)
	waitUntil(t, tt, "the question", func() bool { return st.Modal != nil })
	if len(hub.writes) != 0 {
		t.Errorf("wrote %+v", hub.writes)
	}
}

// A save without an answer may have been written. A refused one after it doesn't
// change that, so the text still counts as unsaved.
func TestDriveFileAfterASaveWithoutAnAnswer(t *testing.T) {
	hub := &driveHub{lost: true}
	st, tt, buffer := newDriveFile(t, hub)
	buffer().Set("mine")
	clickSave(t, tt)
	waitUntil(t, tt, "the error", func() bool { return tt.HasText("no answer") })
	buffer().Undo()
	clickSave(t, tt)
	waitUntil(t, tt, "the question", func() bool { return st.Modal != nil })
	keepBoth := st.Modal.OnAlt
	st.Modal = nil // Cancel
	tt.Frame()
	if hub.file("plan.md") != "mine" || buffer().String() != "one" || !tt.HasText("Modified") {
		t.Errorf("the file is %q, and it shows %q: %q", hub.file("plan.md"), buffer().String(), tt.Texts())
	}

	// Nor does a copy, if the pane keeps its text because of what was typed since.
	typed := make(chan struct{})
	hub.during = func() { <-typed }
	keepBoth()
	buffer().Set("mine") // as in the file now, but the lost save can still come
	st.Toasts = nil
	close(typed)
	waitUntil(t, tt, "the copy", func() bool { return len(st.Toasts) > 0 })
	tt.Frame()
	if hub.file("plan-2.md") != "one" || buffer().String() != "mine" || buffer().Modified() || !tt.HasText("Modified") {
		t.Errorf("the copy is %q, and it shows %q: %q", hub.file("plan-2.md"), buffer().String(), tt.Texts())
	}
}

// Once the pane shows the other version, a save before that has no say in it.
func TestDriveFileShownAnewAfterASaveWithoutAnAnswer(t *testing.T) {
	hub := &driveHub{lost: true}
	st, tt, buffer := newDriveFile(t, hub)
	buffer().Set("mine")
	clickSave(t, tt)
	waitUntil(t, tt, "the error", func() bool { return tt.HasText("no answer") })
	buffer().Undo()
	clickSave(t, tt)
	waitUntil(t, tt, "the question", func() bool { return st.Modal != nil })
	st.Modal.OnAlt()
	waitUntil(t, tt, "the version in Drive", func() bool { return buffer().String() == "mine" })
	tt.Frame()
	if tt.HasText("Modified") {
		t.Errorf("counts as unsaved: %q", tt.Texts())
	}
	hub.set("plan.md", "newer")
	moveThread(st, tt, "", "/wt/two") // reads it again, unless there is unsaved text
	waitUntil(t, tt, "the newer version", func() bool { return buffer().String() == "newer" })
}
