package panes

import (
	"errors"
	"strings"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/browse"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// TestPruneOfDetachedPageDoesNotBumpFloat: pruning a thread whose page is
// already detached changes nothing, so it doesn't tell the floats and the
// header globe to look again.
func TestPruneOfDetachedPageDoesNotBumpFloat(t *testing.T) {
	m := NewManager()
	defer m.Close()
	bt := m.browserTabForPane("th", "tab-1", "http://x.example/")
	bt.userFloat = true // kept as its pane tab goes
	m.PruneThread("th", nil)
	if !bt.detached {
		t.Fatal("the user's float wasn't kept, detached, as its pane tab went")
	}
	rev := m.floatSig().Peek()
	for range 5 {
		m.PruneThread("th", nil)
	}
	if got := m.floatSig().Peek() - rev; got != 0 {
		t.Fatalf("5 prunes of a detached page bumped the floats %d times, want 0", got)
	}
}

// TestQueuedWorkRunsOutsidePaneBody: work posted to the UI before any view
// mounts, as a headless reap's, runs as the first pane mounts, not inside
// its body, where its signal writes would be the body's.
func TestQueuedWorkRunsOutsidePaneBody(t *testing.T) {
	m := NewManager()
	defer m.Close()
	st := state.NewAppState(nil)
	rev := m.floatSig().Peek()
	m.postUI(st, m.bumpFloat)
	tab := state.PaneTab{ID: "b1", Kind: state.PaneBrowser, Title: "Browser", Path: "http://x.example/"}
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		m.RenderPane(st, "th", tab, "leaf", true)
	}, 900, 700)
	t.Cleanup(tt.Close)
	tt.Frame()
	if m.floatSig().Peek() == rev {
		t.Fatal("the work queued before the pane mounted didn't run")
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("owned writes: %v", w)
	}
}

// TestOpenBrowserFailureToastsAndKeepsActiveTab: Open browser where no
// page can start says why in an error toast, and leaves the tab the agent
// and the user had active as it was.
func TestOpenBrowserFailureToastsAndKeepsActiveTab(t *testing.T) {
	m := NewManager()
	defer m.Close()
	st := state.NewAppState(nil)
	first := m.browserTabForPane("th", "tab-1", "http://one.example/")
	m.browserTabForPane("th", "tab-2", "http://two.example/")
	m.setActiveBrowserID(first.id)
	m.SetBrowserOpener(func(string, browse.Events) (browse.Page, error) { return nil, errors.New("no engine") })
	if bt := m.openFloatingBrowser(st, "th"); bt != nil {
		t.Fatal("Open browser with no page to make returned a tab")
	}
	if got := m.activeBrowserTab(); got != first {
		t.Fatalf("the active tab is %v after a failed Open browser, want the first (%d)", got, first.id)
	}
	if len(st.Toasts) != 1 || st.Toasts[0].Kind != state.ToastError || st.Toasts[0].Title != "Browser couldn't start" || !strings.Contains(st.Toasts[0].Body, "no engine") {
		t.Fatalf("toasts %+v, want one error toast saying the opener's error", st.Toasts)
	}
}
