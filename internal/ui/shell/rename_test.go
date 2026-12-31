package shell_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

type renameBackend struct {
	state.BaseBackend
	mu    sync.Mutex
	fail  error
	calls []protocol.ThreadUpdateParams
}

func (b *renameBackend) UpdateThread(_ context.Context, p protocol.ThreadUpdateParams) (protocol.Thread, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, p)
	if b.fail != nil {
		return protocol.Thread{}, b.fail
	}
	return protocol.Thread{ID: p.ID, Title: *p.Title, TitleCustom: true}, nil
}

func (b *renameBackend) Calls() []protocol.ThreadUpdateParams {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]protocol.ThreadUpdateParams(nil), b.calls...)
}

func renameSidebarTester(t *testing.T, be *renameBackend) (*ui.Tester, *state.AppState) {
	t.Helper()
	st := state.NewAppState(be)
	st.Sound.SetMuted(true)
	st.UpsertThread(protocol.Thread{ID: "cap-1", Kind: protocol.ThreadKindCaptain, Title: "Old Captain", Status: protocol.ThreadStatusIdle, CaptainMeta: &protocol.CaptainMeta{Alias: "nova"}})
	st.UpsertThread(protocol.Thread{ID: "thr-1", Title: "Plain thread", Status: protocol.ThreadStatusIdle})
	tt := ui.NewTester(func() { shell.RootView(st, shell.RouteRenderer{}) }, 1280, 800)
	t.Cleanup(tt.Close)
	tt.SetDark(true)
	tt.Frame()
	return tt, st
}

func openSidebarRename(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if err := tt.RightClick("Old Captain"); err != nil {
		t.Fatalf("right-click captain: %v", err)
	}
	if err := choosePopoverMenuItem(tt, "Rename…"); err != nil {
		t.Fatalf("choose Rename…: %v; texts=%q", err, tt.Texts())
	}
	tt.Frame()
	if !tt.Focused("Captain name") {
		t.Fatalf("expected focused rename field; texts=%q", tt.Texts())
	}
}

func TestSidebarCaptainRenameEnterSaves(t *testing.T) {
	be := &renameBackend{}
	tt, st := renameSidebarTester(t, be)
	openSidebarRename(t, tt)

	tt.Type("Release Captain") // the prefilled name is selected, so typing replaces it
	tt.Key(0, ui.KeyEnter)
	tt.Frame()

	calls := be.Calls()
	if len(calls) != 1 || calls[0].ID != "cap-1" || calls[0].Title == nil || *calls[0].Title != "Release Captain" || calls[0].TitleCustom == nil || !*calls[0].TitleCustom {
		t.Fatalf("expected thread.update{cap-1, Release Captain, titleCustom}, got %+v", calls)
	}
	if st.Rename.ThreadID != "" || tt.Focused("Captain name") {
		t.Fatalf("expected rename field closed, rename=%+v", st.Rename)
	}
	if !tt.HasText("Release Captain") || tt.HasText("Old Captain") {
		t.Fatalf("expected sidebar to show new name; texts=%q", tt.Texts())
	}
}

func TestSidebarCaptainRenameEscapeCancels(t *testing.T) {
	be := &renameBackend{}
	tt, st := renameSidebarTester(t, be)
	openSidebarRename(t, tt)
	tt.Type("Discarded")
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if len(be.Calls()) != 0 || st.Rename.ThreadID != "" {
		t.Fatalf("escape must close without saving, calls=%+v rename=%+v", be.Calls(), st.Rename)
	}
	if !tt.HasText("Old Captain") || tt.HasText("Discarded") {
		t.Fatalf("expected original name; texts=%q", tt.Texts())
	}
}

func TestSidebarCaptainRenameBlurSaves(t *testing.T) {
	be := &renameBackend{}
	tt, _ := renameSidebarTester(t, be)
	openSidebarRename(t, tt)
	tt.Type("Blurred Captain")
	if r, ok := tt.Find("Plain thread"); ok {
		tt.ClickAt(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2})
	} else {
		t.Fatalf("plain thread row not found; texts=%q", tt.Texts())
	}
	tt.Frame()
	calls := be.Calls()
	if len(calls) != 1 || *calls[0].Title != "Blurred Captain" {
		t.Fatalf("expected blur to save, got %+v", calls)
	}
}

func TestSidebarCaptainRenameEmptyCancels(t *testing.T) {
	be := &renameBackend{}
	tt, st := renameSidebarTester(t, be)
	openSidebarRename(t, tt)
	tt.Key(0, ui.KeyBackspace)
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if len(be.Calls()) != 0 || st.Rename.ThreadID != "" {
		t.Fatalf("empty name must cancel, calls=%+v rename=%+v", be.Calls(), st.Rename)
	}
	if !tt.HasText("Old Captain") {
		t.Fatalf("expected original name; texts=%q", tt.Texts())
	}
}

func TestSidebarCaptainRenameFailureRollsBack(t *testing.T) {
	be := &renameBackend{fail: errors.New("hub offline")}
	tt, _ := renameSidebarTester(t, be)
	openSidebarRename(t, tt)
	tt.Type("Doomed Captain")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if len(be.Calls()) != 1 {
		t.Fatalf("expected one thread.update, got %+v", be.Calls())
	}
	if !tt.HasText("Old Captain") || tt.HasText("Doomed Captain") {
		t.Fatalf("expected rollback to original name; texts=%q", tt.Texts())
	}
	if !tt.HasText("Couldn't rename Captain") {
		t.Fatalf("expected error toast; texts=%q", tt.Texts())
	}
}

// Every thread is renamed in its row, in each layout of the sidebar (CAP-135).
func TestSidebarThreadRename(t *testing.T) {
	for _, mode := range []state.SidebarMode{state.SidebarModeActivity, state.SidebarHybrid} {
		t.Run(fmt.Sprint(mode), func(t *testing.T) {
			be := &renameBackend{}
			tt, st := renameSidebarTester(t, be)
			st.Sidebar.Mode = mode
			st.Touch(state.DomainSidebar)
			tt.Frame()
			open := func() {
				t.Helper()
				if err := tt.RightClick("Plain thread"); err != nil {
					t.Fatal(err)
				}
				if err := choosePopoverMenuItem(tt, "Rename…"); err != nil {
					t.Fatal(err)
				}
				tt.Frame()
				if !tt.Focused("Thread name") {
					t.Fatalf("no field; texts=%q", tt.Texts())
				}
			}
			open()
			tt.Type("New")
			// The hub reports something while the user types.
			st.UpsertThread(protocol.Thread{ID: "cap-1", Kind: protocol.ThreadKindCaptain, Title: "Busy Captain", Status: protocol.ThreadStatusWorking})
			st.UpdateThreadCopies("thr-1", func(th *protocol.Thread) { th.UnreadCount = 2 })
			st.Notify()
			tt.Frame()
			if !tt.Focused("Thread name") || st.Rename.Draft != "New" {
				t.Fatalf("an update ended the rename: %+v", st.Rename)
			}
			tt.Type(" name")
			tt.Key(0, ui.KeyEnter)
			tt.Frame()
			if calls := be.Calls(); len(calls) != 1 || calls[0].ID != "thr-1" || *calls[0].Title != "New name" {
				t.Fatalf("calls %+v", calls)
			}
			if tt.Focused("Thread name") || !tt.HasText("New name") || st.ActiveRoute().ID == "thr-1" {
				t.Fatalf("after Enter: route %+v, texts=%q", st.ActiveRoute(), tt.Texts())
			}
			// LIST-05. Escape and blur also work while the thread is busy.
			st.UpdateThreadCopies("thr-1", func(th *protocol.Thread) {
				th.Title, th.Status = "Plain thread", protocol.ThreadStatusWorking
			})
			tt.Frame()
			open()
			tt.Type("Other")
			tt.Key(0, ui.KeyEscape)
			tt.Frame()
			if len(be.Calls()) != 1 || st.Rename.ThreadID != "" || !tt.HasText("Plain thread") {
				t.Fatalf("after Escape: calls %+v, texts=%q", be.Calls(), tt.Texts())
			}
			open()
			tt.Type("Saved on blur")
			if err := tt.Click("Busy Captain"); err != nil {
				t.Fatal(err)
			}
			tt.Frame()
			if calls := be.Calls(); len(calls) != 2 || calls[1].ID != "thr-1" || *calls[1].Title != "Saved on blur" || !tt.HasText("Saved on blur") {
				t.Fatalf("after blur: calls %+v, texts=%q", calls, tt.Texts())
			}
		})
	}
}

// The field goes with a thread that another client deletes or archives, and the
// rows follow the hub again.
func TestSidebarThreadRenameEndsWithItsThread(t *testing.T) {
	for how, drop := range map[string]func(*state.AppState){
		"deleted": func(st *state.AppState) { st.RemoveThread("thr-1") },
		"archived": func(st *state.AppState) {
			st.UpdateThreadCopies("thr-1", func(th *protocol.Thread) { th.Archived = true })
		},
	} {
		t.Run(how, func(t *testing.T) {
			be := &renameBackend{}
			tt, st := renameSidebarTester(t, be)
			if err := tt.RightClick("Plain thread"); err != nil {
				t.Fatal(err)
			}
			if err := choosePopoverMenuItem(tt, "Rename…"); err != nil {
				t.Fatal(err)
			}
			tt.Frame()
			tt.Type("New")
			tt.MoveTo(ui.Point{X: 900, Y: 400})
			drop(st)
			st.UpsertThread(protocol.Thread{ID: "thr-2", Title: "Newcomer", Status: protocol.ThreadStatusIdle})
			tt.Frame()
			tt.Frame()
			if tt.Focused("Thread name") || st.Rename.ThreadID != "" || len(be.Calls()) != 0 || !tt.HasText("Newcomer") {
				t.Fatalf("rename %+v, calls %+v, texts=%q", st.Rename, be.Calls(), tt.Texts())
			}
		})
	}
}

func TestSidebarCaptainRenameFieldCapsLength(t *testing.T) {
	be := &renameBackend{}
	tt, st := renameSidebarTester(t, be)
	openSidebarRename(t, tt)
	tt.Type(strings.Repeat("x", state.MaxThreadTitleLen+15))
	tt.Frame()
	if n := utf8.RuneCountInString(st.Rename.Draft); n != state.MaxThreadTitleLen {
		t.Fatalf("expected the field to stop at %d chars, draft has %d", state.MaxThreadTitleLen, n)
	}
}

func TestSidebarCaptainRenameRowDoesNotOpenThreadWhileEditing(t *testing.T) {
	tt, st := renameSidebarTester(t, &renameBackend{})
	before := st.ActiveRoute()
	openSidebarRename(t, tt)
	if err := tt.Click("@nova"); err != nil {
		t.Fatalf("click subtitle: %v", err)
	}
	tt.Frame()
	if r := st.ActiveRoute(); r.Kind == state.RouteThread && r.ID == "cap-1" {
		t.Fatalf("clicking the editing row must not open the Captain, route=%+v (was %+v)", r, before)
	}
}

func TestSidebarCaptainRenameCancelsWhenSidebarCollapses(t *testing.T) {
	be := &renameBackend{}
	tt, st := renameSidebarTester(t, be)
	openSidebarRename(t, tt)
	tt.Type("Half typed")
	st.Sidebar.Open = false
	st.Touch(state.DomainSidebar)
	tt.Frame()
	tt.Frame()
	if len(be.Calls()) != 0 || st.Rename.ThreadID != "" {
		t.Fatalf("collapsing the sidebar must cancel, calls=%+v rename=%+v", be.Calls(), st.Rename)
	}
	st.Sidebar.Open = true
	st.Touch(state.DomainSidebar)
	tt.Frame()
	if tt.Focused("Captain name") || !tt.HasText("Old Captain") {
		t.Fatalf("field must not come back with a stale draft; texts=%q", tt.Texts())
	}
}

func TestSidebarCaptainRenameSurvivesBackgroundUpdates(t *testing.T) {
	be := &renameBackend{}
	tt, st := renameSidebarTester(t, be)
	openSidebarRename(t, tt)
	tt.Type("New")
	// A daemon update to another thread, then a full Notify, while editing.
	st.UpsertThread(protocol.Thread{ID: "thr-1", Title: "Plain thread", Status: protocol.ThreadStatusWorking})
	st.Touch(state.DomainThreads, state.DomainData)
	tt.Frame()
	st.Notify()
	tt.Frame()
	if st.Rename.ThreadID != "cap-1" || !tt.Focused("Captain name") {
		t.Fatalf("background update ended the rename: rename=%+v texts=%q", st.Rename, tt.Texts())
	}
	tt.Type(" Name")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	calls := be.Calls()
	if len(calls) != 1 || calls[0].Title == nil || *calls[0].Title != "New Name" {
		t.Fatalf("rename calls = %+v, want one with title %q", calls, "New Name")
	}
}
