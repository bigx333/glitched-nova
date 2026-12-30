package thread_test

import (
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// TestHeaderBrowserToggle: the thread header's browser toggle shows as
// AppState.BrowserToggle says: "Open browser" with no page, "Show browser"
// for a hidden one, active "Hide browser" while it floats, active and
// inert while a pane shows it, none where the app shows no pages; each
// click toggling.
func TestHeaderBrowserToggle(t *testing.T) {
	st := state.NewAppState(nil)
	tid := "th-browser-toggle"
	st.UpsertThread(protocol.Thread{ID: tid, Title: "Browser toggle", Status: protocol.ThreadStatusIdle})
	// The mode is a signal, as the real toggle's sources are: the header
	// reads it in a binding and follows it.
	mode, toggles := ui.NewSignal(state.BrowserToggleNone), 0
	st.BrowserToggle = func(threadID string) (state.BrowserToggleMode, func()) {
		if threadID != tid {
			t.Errorf("BrowserToggle asked for %q", threadID)
		}
		return mode.Get(), func() {
			toggles++
			if mode.Peek() == state.BrowserToggleHide {
				mode.Set(state.BrowserToggleShow)
			} else {
				mode.Set(state.BrowserToggleHide)
			}
		}
	}
	tt := ui.NewTester(func() {
		theme.ApplyTheme(ui.Untrack(ui.Current().Theme).Dark, s.Color{})
		thread.ChatView(st, tid)
	}, 920, 760)
	t.Cleanup(tt.Close)

	for _, label := range []string{"Open browser", "Show browser", "Hide browser", "Browser is in a pane"} {
		if _, ok := tt.Find(label); ok {
			t.Fatalf("the header shows %q where the app shows no pages", label)
		}
	}
	mode.Set(state.BrowserToggleOpen)
	tt.Frame()
	if err := tt.Click("Open browser"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if toggles != 1 {
		t.Fatalf("Open browser toggled %d times, want 1", toggles)
	}
	if err := tt.Click("Hide browser"); err != nil {
		t.Fatalf("a floating page's toggle doesn't offer to hide it: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Show browser"); err != nil || toggles != 3 {
		t.Fatalf("Show browser: toggles=%d, err=%v", toggles, err)
	}
	mode.Set(state.BrowserToggleInPane)
	tt.Frame()
	if err := tt.Click("Browser is in a pane"); err == nil && toggles != 3 {
		t.Fatalf("the in-pane toggle toggled (%d)", toggles)
	} else if _, ok := tt.Find("Browser is in a pane"); !ok {
		t.Fatal("no toggle while a pane shows the page")
	}
	tt.Advance(2 * time.Second) // the clicked button's hover and press fade out
	if tt.FrameRequested() {
		t.Fatal("the browser toggle asks for frames while idle")
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("untracked reads: %v", u)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("owned writes: %v", w)
	}
}
