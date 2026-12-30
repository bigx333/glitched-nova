package shell_test

import (
	"context"
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

// confirmDelete answers the question that comes before a Captain is deleted.
func confirmDelete(t *testing.T, tt *ui.Tester, st *state.AppState, captainID string) {
	t.Helper()
	tt.Frame()
	if _, there := st.FindThread(captainID); !there || st.Modal == nil {
		t.Fatalf("it was not asked: there %v, modal %+v", there, st.Modal)
	}
	st.Modal.OnConfirm()
	st.Modal = nil
	st.Touch(state.DomainModal)
	tt.Frame()
}

type menuBackend struct {
	state.BaseBackend
	stopped, deleted []string
}

func (b *menuBackend) StopThread(_ context.Context, p protocol.ThreadStopParams) error {
	b.stopped = append(b.stopped, p.ThreadID)
	return nil
}

func (b *menuBackend) DeleteThread(_ context.Context, p protocol.ThreadDeleteParams) error {
	b.deleted = append(b.deleted, p.ID)
	return nil
}

// The menus of a thread and of a Captain have the phone's entries, in its order
// (CAP-135).
func TestThreadMenusHaveThePhonesEntries(t *testing.T) {
	be := &menuBackend{}
	st := state.NewAppState(be)
	st.Sound.SetMuted(true)
	st.UpsertThread(protocol.Thread{ID: "cap", Kind: protocol.ThreadKindCaptain, Title: "Ada", Status: protocol.ThreadStatusWorking, ActiveRunID: "r1"})
	st.UpsertThread(protocol.Thread{ID: "th", Title: "Plain thread", Status: protocol.ThreadStatusWorking, ActiveRunID: "r2"})
	tt := ui.NewTester(func() { shell.RootView(st, shell.RouteRenderer{}) }, 1280, 900)
	t.Cleanup(tt.Close)
	tt.Frame()
	open := func(title string) []string {
		t.Helper()
		if err := tt.RightClick(title); err != nil {
			t.Fatal(err)
		}
		return tt.Texts()
	}
	choose := func(title, item string) {
		t.Helper()
		open(title)
		if err := choosePopoverMenuItem(tt, item); err != nil {
			t.Fatalf("%s in the menu of %q: %v", item, title, err)
		}
		tt.Frame()
	}
	for title, want := range map[string][]string{
		"Plain thread": {"Stop run", "Rename…", "Pin Thread", "Copy link", "Snooze", "Mark settled", "Move to Project", "Archive"},
		"Ada":          {"Stop run", "Rename…", "Copy link", "Demote to Thread", "Archive", "Delete"},
	} {
		texts, at := open(title), -1
		for _, item := range want {
			i := slices.Index(texts[at+1:], item)
			if i < 0 {
				t.Fatalf("%q has no %q after the entries before it: %q", title, item, texts)
			}
			at += 1 + i
		}
		tt.Key(0, ui.KeyEscape)
		tt.Frame()
	}

	choose("Plain thread", "Copy link")
	if got := tt.Clipboard(); got != "nova://thread/th" {
		t.Errorf("copied %q", got)
	}
	for title, id := range map[string]string{"Plain thread": "th", "Ada": "cap"} {
		choose(title, "Stop run")
		if !slices.Contains(be.stopped, id) || st.CanStop(id) {
			t.Errorf("%s: stopped %v", title, be.stopped)
		}
		if texts := open(title); slices.Contains(texts, "Stop run") {
			t.Errorf("%s has nothing to stop: %q", title, texts)
		}
		tt.Key(0, ui.KeyEscape)
		tt.Frame()

		// The entry stays as the run ends with the menu open, and does nothing.
		working := func(run string, status protocol.ThreadStatus) {
			st.UpdateThreadCopies(id, func(th *protocol.Thread) { th.Status, th.ActiveRunID = status, run })
			st.Notify()
			tt.Frame()
		}
		working("again", protocol.ThreadStatusWorking)
		open(title)
		working("", protocol.ThreadStatusIdle)
		n := len(be.stopped)
		if err := tt.Click("Stop run"); err != nil || len(be.stopped) != n {
			t.Errorf("%s: click %v, stopped %v", title, err, be.stopped)
		}
		tt.Frame()
	}

	// Another client makes it a thread while the user is asked.
	choose("Ada", "Delete")
	if st.Modal == nil || len(be.deleted) != 0 {
		t.Fatalf("it didn't ask: deleted %v", be.deleted)
	}
	st.UpdateThreadCopies("cap", func(th *protocol.Thread) { th.Kind = protocol.ThreadKindThread })
	st.Modal.OnConfirm()
	if len(be.deleted) != 0 {
		t.Errorf("deleted a thread: %v", be.deleted)
	}
	st.UpdateThreadCopies("cap", func(th *protocol.Thread) { th.Kind = protocol.ThreadKindCaptain })
	st.Modal.OnConfirm()
	if !slices.Equal(be.deleted, []string{"cap"}) {
		t.Errorf("deleted %v", be.deleted)
	}
}
