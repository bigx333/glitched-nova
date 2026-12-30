package panes_test

import (
	"context"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/browse"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/terminals"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/tile"
)

func surfaceTester(t *testing.T, st *state.AppState, mgr *panes.Manager, tid string) *ui.Tester {
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		tile.Surface(st, tid, mgr.RendererForThread(st, tid, nil))
	}, 1200, 760)
	t.Cleanup(tt.Close)
	return tt
}

func sideTabPath(st *state.AppState, tid, tabID string) string {
	for _, tab := range st.LayoutForThread(tid).Root.FindNode("side").Tabs {
		if tab.ID == tabID {
			return tab.Path
		}
	}
	return ""
}

func TestShellCmdFFollowsActivePane(t *testing.T) {
	st := state.NewAppState(nil)
	tid := "thread-cmdf"
	mgr := panes.NewManager()
	defer mgr.Close()

	shellID := st.OpenPaneTab(tid, "side", state.PaneTab{Kind: state.PaneShell, Title: "Shell"})
	st.FocusPaneTab(tid, "main", "")
	tt := surfaceTester(t, st, mgr, tid)

	tt.Key(ui.Cmd, ui.KeyF)
	if mgr.ShellFindOpen(tid, shellID) {
		t.Fatal("Cmd+F opened the find bar of a shell in an inactive pane")
	}

	st.FocusPaneTab(tid, "side", shellID)
	tt.Frame()
	tt.Key(ui.Cmd, ui.KeyF)
	if !mgr.ShellFindOpen(tid, shellID) {
		t.Fatal("Cmd+F did not open the find bar after the shell pane became active")
	}
	if !tt.Focused("Find in terminal scrollback...") {
		t.Fatal("Cmd+F did not focus the find field")
	}
}

func TestBrowserOmniboxSubmitsConsecutiveURLs(t *testing.T) {
	st := state.NewAppState(nil)
	tid := "thread-omnibox"
	mgr := panes.NewManager()
	defer mgr.Close()
	mgr.SetBrowserOpener(func(u string, events browse.Events) (browse.Page, error) {
		return newFakeBrowsePage(u, events), nil
	})

	brID := st.OpenPaneTab(tid, "side", state.PaneTab{Kind: state.PaneBrowser, Title: "Browser", Path: "https://one.example"})
	tt := surfaceTester(t, st, mgr, tid)

	const omnibox = "Enter URL (https://...)"
	if err := tt.Focus(omnibox); err != nil {
		t.Fatalf("focus omnibox: %v", err)
	}
	for _, u := range []string{"https://two.example", "https://three.example"} {
		tt.Key(ui.Cmd, ui.KeyA)
		tt.Type(u)
		tt.Key(0, ui.KeyEnter)
		if got := sideTabPath(st, tid, brID); got != u {
			t.Fatalf("after submitting %q the tab shows %q", u, got)
		}
		if !tt.Focused(omnibox) {
			t.Fatalf("omnibox lost focus after submitting %q", u)
		}
	}
}

func TestBrowserActiveTabFollowsActivePane(t *testing.T) {
	st := state.NewAppState(nil)
	tid := "thread-active-browser"
	mgr := panes.NewManager()
	defer mgr.Close()
	mgr.SetBrowserOpener(func(u string, events browse.Events) (browse.Page, error) {
		return newFakeBrowsePage(u, events), nil
	})

	st.OpenPaneTab(tid, "main", state.PaneTab{Kind: state.PaneBrowser, Title: "Left", Path: "https://left.example", ResourceID: "left"})
	st.OpenPaneTab(tid, "side", state.PaneTab{Kind: state.PaneBrowser, Title: "Right", Path: "https://right.example", ResourceID: "right"})
	tt := surfaceTester(t, st, mgr, tid)
	ab := mgr.AgentBrowser(st)

	shown := func() string {
		rep, err := callBrowserTool(t, ab, context.Background(), "browser_tabs", map[string]any{"action": "list"})
		if err != nil {
			t.Fatalf("browser_tabs list: %v", err)
		}
		for _, line := range strings.Split(rep.Text, "\n") {
			if strings.Contains(line, "(shown") {
				return line
			}
		}
		return ""
	}

	for _, leaf := range []string{"main", "side", "main"} {
		st.FocusPaneTab(tid, leaf, "")
		tt.Frame()
		want := map[string]string{"main": "left.example", "side": "right.example"}[leaf]
		if line := shown(); !strings.Contains(line, want) {
			t.Fatalf("with %s active, shown tab is %q, want %s", leaf, line, want)
		}
	}
}

func TestFlushBeforeFocusOnShownInputs(t *testing.T) {
	cases := []struct {
		name   string
		tab    state.PaneTab
		button string
		input  string
	}{
		{"shell find", state.PaneTab{ID: "tab-shell", Kind: state.PaneShell}, "Find", "Find in terminal scrollback..."},
		{"files new", state.PaneTab{ID: "tab-files", Kind: state.PaneFiles}, "New", "New file path"},
		{"overview todo", state.PaneTab{ID: "tab-overview", Kind: state.PaneOverview}, "Add", "Add thread todo..."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := state.NewAppState(nil)
			tid := "thread-focus"
			st.Threads = append(st.Threads, protocol.Thread{ID: tid, Title: "Focus"})
			mgr := panes.NewManager()
			defer mgr.Close()
			tt := ui.NewTester(func() {
				theme.ApplySystemTheme(theme.Overrides{})
				mgr.RenderPane(st, tid, tc.tab, "side", true)
			}, 1100, 720)
			t.Cleanup(tt.Close)
			if err := tt.Click(tc.button); err != nil {
				t.Fatalf("click %s: %v", tc.button, err)
			}
			if !tt.Focused(tc.input) {
				t.Fatalf("%s did not focus %q; texts=%q", tc.button, tc.input, tt.Texts())
			}
		})
	}
}

type trackingConn struct {
	io.ReadWriteCloser
	closed atomic.Bool
}

func (c *trackingConn) Close() error {
	c.closed.Store(true)
	return c.ReadWriteCloser.Close()
}

func TestClosingConnectingShellClosesOpenedConn(t *testing.T) {
	st := state.NewAppState(nil)
	const tid = "thread-shell-race"
	tabID := st.OpenPaneTab(tid, "side", state.PaneTab{Kind: state.PaneShell, Title: "Terminal"})
	mgr := panes.NewManager()
	defer mgr.Close()

	started := make(chan struct{})
	release := make(chan struct{})
	var opened atomic.Pointer[trackingConn]
	mgr.TerminalOpener = func(context.Context, string, terminals.Place) (io.ReadWriteCloser, string, error) {
		close(started)
		<-release
		a, b := net.Pipe()
		go func() { _, _ = io.Copy(io.Discard, b) }()
		tc := &trackingConn{ReadWriteCloser: a}
		opened.Store(tc)
		return tc, "sess-late", nil
	}

	tt := surfaceTester(t, st, mgr, tid)
	tt.Frame()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("terminal opener did not start")
	}

	// Close the pane while attachShell is still in flight, then let opener finish.
	mgr.ClosePane(tid, tabID)
	close(release)

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if tc := opened.Load(); tc != nil && tc.closed.Load() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("late terminal connection was not closed after pane close")
}

func TestReconnectWhileConnectingStartsNewAttempt(t *testing.T) {
	st := state.NewAppState(nil)
	const tid = "thread-shell-reconnect"
	st.OpenPaneTab(tid, "side", state.PaneTab{Kind: state.PaneShell, Title: "Terminal"})
	mgr := panes.NewManager()
	defer mgr.Close()

	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var calls atomic.Int32
	var firstConn atomic.Pointer[trackingConn]
	secondOpened := make(chan struct{})

	mgr.TerminalOpener = func(context.Context, string, terminals.Place) (io.ReadWriteCloser, string, error) {
		n := calls.Add(1)
		a, b := net.Pipe()
		go func() { _, _ = io.Copy(io.Discard, b) }()
		if n == 1 {
			close(firstStarted)
			<-releaseFirst
			tc := &trackingConn{ReadWriteCloser: a}
			firstConn.Store(tc)
			return tc, "sess-1", nil
		}
		close(secondOpened)
		return a, "sess-2", nil
	}

	tt := surfaceTester(t, st, mgr, tid)
	tt.Frame()
	select {
	case <-firstStarted:
	case <-time.After(time.Second):
		t.Fatal("first terminal attach did not start")
	}

	// Click Reconnect while the first attach is still in flight.
	if err := tt.Click("Reconnect"); err != nil {
		t.Fatalf("click Reconnect: %v", err)
	}
	tt.Frame()
	select {
	case <-secondOpened:
	case <-time.After(time.Second):
		t.Fatal("Reconnect did not start a second attach while connecting")
	}

	// Unblock the first attach; it must close cleanly and not strand the pane.
	close(releaseFirst)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if fc := firstConn.Load(); fc != nil && fc.closed.Load() && !tt.HasText("Connecting") {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("pane did not finish reconnecting cleanly (firstClosed=%v, texts=%q)",
		firstConn.Load() != nil && firstConn.Load().closed.Load(), tt.Texts())
}
func pipeTerminal(context.Context, string, terminals.Place) (io.ReadWriteCloser, string, error) {
	a, b := net.Pipe()
	go func() { _, _ = io.Copy(io.Discard, b) }()
	return a, "sess-1", nil
}

func TestPaneBodiesWriteNoSignals(t *testing.T) {
	cases := []struct {
		name string
		tab  state.PaneTab
	}{
		{"shell", state.PaneTab{ID: "tab-shell", Kind: state.PaneShell}},
		{"browser", state.PaneTab{ID: "tab-br", Kind: state.PaneBrowser, Path: "https://nova.local"}},
		{"service preview", state.PaneTab{ID: "tab-sp", Kind: state.PaneServicePreview, Path: ":3000"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := state.NewAppState(nil)
			tid := "thread-owned"
			mgr := panes.NewManager()
			defer mgr.Close()
			mgr.TerminalOpener = pipeTerminal
			mgr.SetBrowserOpener(func(u string, events browse.Events) (browse.Page, error) {
				return newFakeBrowsePage(u, events), nil
			})
			tt := ui.NewTester(func() {
				theme.ApplySystemTheme(theme.Overrides{})
				mgr.RenderPane(st, tid, tc.tab, "side", true)
			}, 1100, 720)
			t.Cleanup(tt.Close)
			tt.Frame()
			if w := tt.OwnedWrites(); len(w) > 0 {
				t.Fatalf("view bodies wrote signals: %v", w)
			}
		})
	}
}
