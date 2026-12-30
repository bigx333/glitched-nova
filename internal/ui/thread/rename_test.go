package thread_test

import (
	"context"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

type headerRenameBackend struct {
	state.BaseBackend
	calls []protocol.ThreadUpdateParams
}

func (b *headerRenameBackend) UpdateThread(_ context.Context, p protocol.ThreadUpdateParams) (protocol.Thread, error) {
	b.calls = append(b.calls, p)
	return protocol.Thread{ID: p.ID, Title: *p.Title, TitleCustom: true}, nil
}

func headerRenameTester(t *testing.T, kind protocol.ThreadKind, title string) (*ui.Tester, *state.AppState, *headerRenameBackend, string) {
	t.Helper()
	be := &headerRenameBackend{}
	st := state.NewAppState(be)
	st.Sound.SetMuted(true)
	id := "thr-hdr-1"
	st.UpsertThread(protocol.Thread{ID: id, Kind: kind, Title: title, Status: protocol.ThreadStatusIdle})
	// A message keeps the empty-state (which repeats the title) out of the way.
	st.ActiveMessages[id] = []protocol.Message{{ID: "m1", ThreadID: id, Role: protocol.RoleUser, Status: "complete", Text: "hello crew"}}
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, style.Color{})
		thread.ChatView(st, id)
	}, 980, 760)
	t.Cleanup(tt.Close)
	tt.SetDark(true)
	tt.Frame()
	if !tt.HasText("hello crew") {
		t.Fatalf("expected seeded message; texts=%q", tt.Texts())
	}
	return tt, st, be, id
}

func doubleClickText(t *testing.T, tt *ui.Tester, s string) {
	t.Helper()
	r, ok := tt.Find(s)
	if !ok {
		t.Fatalf("%q not found; texts=%q", s, tt.Texts())
	}
	pt := ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2}
	tt.ClickCount(pt, 2)
	tt.Frame()
}

func TestCaptainHeaderDoubleClickRenames(t *testing.T) {
	tt, st, be, id := headerRenameTester(t, protocol.ThreadKindCaptain, "Old Captain")
	doubleClickText(t, tt, "Old Captain")
	if !st.Rename.Editing(id, state.RenameSurfaceHeader) || !tt.Focused("Captain name") {
		t.Fatalf("expected header rename field focused, rename=%+v", st.Rename)
	}
	tt.Type("Header Captain")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if len(be.calls) != 1 || *be.calls[0].Title != "Header Captain" || !*be.calls[0].TitleCustom {
		t.Fatalf("expected thread.update with new title, got %+v", be.calls)
	}
	if !tt.HasText("Header Captain") || tt.HasText("Old Captain") {
		t.Fatalf("expected header to show new name; texts=%q", tt.Texts())
	}
}

func TestCaptainHeaderMenuRenameAndEscape(t *testing.T) {
	tt, st, be, _ := headerRenameTester(t, protocol.ThreadKindCaptain, "Old Captain")
	if err := tt.RightClick("Old Captain"); err != nil {
		t.Fatalf("right-click header title: %v", err)
	}
	if len(tt.Menu()) > 0 {
		if err := tt.ChooseMenuItem("Rename…"); err != nil {
			t.Fatalf("choose Rename…: %v; menu=%q", err, tt.Menu())
		}
	} else if err := tt.Click("Rename…"); err != nil {
		t.Fatalf("choose Rename…: %v; texts=%q", err, tt.Texts())
	}
	tt.Frame()
	if !tt.Focused("Captain name") {
		t.Fatalf("expected focused rename field; texts=%q", tt.Texts())
	}
	tt.Type("Nope")
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if len(be.calls) != 0 || st.Rename.ThreadID != "" || !tt.HasText("Old Captain") {
		t.Fatalf("escape must cancel, calls=%+v rename=%+v texts=%q", be.calls, st.Rename, tt.Texts())
	}
}

func TestRegularThreadHeaderHasNoRename(t *testing.T) {
	tt, st, _, _ := headerRenameTester(t, protocol.ThreadKindThread, "Plain thread")
	doubleClickText(t, tt, "Plain thread")
	if st.Rename.ThreadID != "" || tt.Focused("Captain name") {
		t.Fatalf("regular thread header must not open rename, rename=%+v", st.Rename)
	}
}

func TestCaptainHeaderRenameCancelsOnThreadSwitch(t *testing.T) {
	be := &headerRenameBackend{}
	st := state.NewAppState(be)
	st.Sound.SetMuted(true)
	st.UpsertThread(protocol.Thread{ID: "cap-a", Kind: protocol.ThreadKindCaptain, Title: "Captain A", Status: protocol.ThreadStatusIdle})
	st.UpsertThread(protocol.Thread{ID: "cap-b", Kind: protocol.ThreadKindCaptain, Title: "Captain B", Status: protocol.ThreadStatusIdle})
	shown := ui.NewSignal("cap-a")
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, style.Color{})
		ui.DynamicOn(shown.Get, func(tid string) {
			thread.ChatView(st, tid)
		})
	}, 980, 760)
	t.Cleanup(tt.Close)
	tt.Frame()
	st.BeginThreadRename("cap-a", state.RenameSurfaceHeader)
	tt.Frame()
	tt.Type("Half typed")
	shown.Set("cap-b")
	tt.Frame()
	tt.Frame()
	if len(be.calls) != 0 || st.Rename.ThreadID != "" {
		t.Fatalf("switching threads must cancel, calls=%+v rename=%+v", be.calls, st.Rename)
	}
	if th, _ := st.FindThread("cap-a"); th.Title != "Captain A" {
		t.Fatalf("title changed to %q", th.Title)
	}
}
