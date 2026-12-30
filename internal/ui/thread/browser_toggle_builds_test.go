package thread_test

import (
	"context"
	"encoding/json"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/browse"
	"glitched-nova/internal/browsermcp"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// stubPage is a page that does nothing.
type stubPage struct{}

func (stubPage) LoadURL(string) error                             { return nil }
func (stubPage) LoadHTML(string)                                  {}
func (stubPage) Reload()                                          {}
func (stubPage) Stop()                                            {}
func (stubPage) GoBack()                                          {}
func (stubPage) GoForward()                                       {}
func (stubPage) CanGoBack() bool                                  { return false }
func (stubPage) CanGoForward() bool                               { return false }
func (stubPage) IsLoading() bool                                  { return false }
func (stubPage) EvalContext(context.Context, string) (any, error) { return nil, nil }
func (stubPage) Show() ui.Element                                 { return ui.Box() }
func (stubPage) Close()                                           {}

// TestHeaderBrowserToggleBuildsOnModeChange: the header's globe, made from
// the app's browser toggle, builds again only as its mode changes, not on
// each agent call or pane change, which tell the floats to look again.
func TestHeaderBrowserToggleBuildsOnModeChange(t *testing.T) {
	builds, restore := thread.CountBrowserToggleBuilds()
	defer restore()
	st := state.NewAppState(nil)
	tid := "th-browser-builds"
	st.UpsertThread(protocol.Thread{ID: tid, Title: "Browser builds", Status: protocol.ThreadStatusIdle})
	mgr := panes.NewManager()
	defer mgr.Close()
	mgr.SetBrowserOpener(func(string, browse.Events) (browse.Page, error) { return stubPage{}, nil })
	ab := panes.NewAgentBrowser(mgr, st, nil)
	st.BrowserToggle = func(threadID string) (state.BrowserToggleMode, func()) {
		return mgr.BrowserToggle(st, threadID)
	}
	tt := ui.NewTester(func() {
		theme.ApplyTheme(ui.Untrack(ui.Current().Theme).Dark, s.Color{})
		thread.ChatView(st, tid)
	}, 920, 760)
	t.Cleanup(tt.Close)
	tt.Frame()
	if err := tt.Click("Open browser"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if _, ok := tt.Find("Hide browser"); !ok {
		t.Fatal("no Hide browser for the page opened")
	}
	before := *builds
	list, _ := json.Marshal(map[string]any{"action": "list"})
	for range 5 {
		if _, err := ab.Call(browsermcp.WithThread(context.Background(), tid), "browser_tabs", list); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
	}
	if got := *builds - before; got != 0 {
		t.Fatalf("5 agent calls built the globe %d more times, want 0", got)
	}
	for range 5 {
		st.Touch(state.DomainTiles)
		tt.Frame()
	}
	if got := *builds - before; got != 0 {
		t.Fatalf("5 pane changes built the globe %d more times, want 0", got)
	}
	if err := tt.Click("Hide browser"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if _, ok := tt.Find("Show browser"); !ok || *builds-before != 1 {
		t.Fatalf("hiding the page: Show browser shown %v, %d builds, want 1", ok, *builds-before)
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked reads: %v", u)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Errorf("owned writes: %v", w)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("static effects: %v", se)
	}
}
