package main

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/mobile"
	"glitched-nova/internal/ui/pages"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/visuals"
)

// cardApp is an app whose Captain has a crew thread, with what it notifies of.
type cardApp struct {
	*testing.T
	st   *state.AppState
	b    *clientBackend
	tt   *ui.Tester
	win  *ui.Context
	told func(quiet bool) string // The question that it notified of last, or "".
}

func (a *cardApp) fill(st *state.AppState, b *clientBackend) {
	a.st, a.b = st, b
	st.Sound.SetMuted(true)
	st.Connection = state.ConnConnected
	st.Captains = []protocol.Thread{{ID: "cap", Kind: protocol.ThreadKindCaptain, Title: "Apollo"}}
	st.Threads = []protocol.Thread{st.Captains[0], {ID: "crew", CaptainID: "cap", Title: "Painter"}, {ID: "alone", Title: "Alone"}}
}

func (a *cardApp) send(threadID, id string, status protocol.RuntimeRequestStatus) {
	ev := protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{
		Kind: protocol.DeltaRuntimeRequest, ThreadID: threadID, RuntimeRequest: &protocol.RuntimeRequestDelta{Request: protocol.RuntimeRequest{
			ID: id, ThreadID: threadID, Kind: protocol.RequestKindPermission, Status: status, Title: id, CreatedAt: time.Now()}},
	}}
	a.st.ApplyRealtimeEvent(ev)
	a.b.handleSideEffectsOnUI(a.st, ev, nil)
}

func (a *cardApp) ask(when, threadID, id string, quiet bool) {
	a.Helper()
	a.send(threadID, id, protocol.RequestStatusPending)
	want := id
	if quiet {
		want = ""
	}
	if got := a.told(quiet); got != want {
		a.Errorf("%s, %s asks: told of %q, want %q", when, threadID, got, want)
	}
}

func (a *cardApp) frames() {
	a.st.Notify()
	for range 3 {
		a.tt.Frame()
	}
}

func (a *cardApp) card(when, want string) {
	a.Helper()
	a.frames()
	if got := a.st.CardOnScreen(); got != want {
		a.Errorf("%s: the card on the screen is %q, want %q", when, got, want)
	}
}

// questions asks in the Captain's chat, which is open.
func (a *cardApp) questions() {
	a.Helper()
	asked := false
	a.win.Post(func() { // Both come before the app draws.
		a.ask("no card yet", "crew", "first", true)
		a.ask("a card about to be drawn", "cap", "before it", false) // The chat lists its own requests first.
		asked = true
	})
	if a.frames(); !asked {
		a.Fatal("the questions never came")
	}
	a.card("two questions", "crew/first")
	a.ask("another card in front", "crew", "second", false)
	a.ask("the Captain's chat open", "alone", "other", false)
	a.card("four questions", "crew/first")
	a.send("cap", "before it", protocol.RequestStatusResolved)
	a.send("crew", "second", protocol.RequestStatusResolved)
	a.card("one question again", "crew/first")

	if err := a.tt.Click("Minimize"); err != nil {
		a.Fatal(err)
	}
	a.card("made small", "")
	a.ask("the card made small", "crew", "third", false)
	a.send("crew", "third", protocol.RequestStatusResolved)
	a.frames()
	if err := a.tt.Click("Expand"); err != nil {
		a.Fatal(err)
	}
	a.card("in full again", "crew/first")
}

// covers opens and closes what hides the card.
func (a *cardApp) covers(all map[string][2]func()) {
	a.Helper()
	for what, do := range all {
		do[0]()
		a.frames()
		a.win.Blur() // As the phone does when its keyboard goes.
		a.card(what, "")
		do[1]()
		a.card("after "+what, "crew/first")
	}
}

// A question gives no notification while its card is what the user looks at. In
// doubt it does.
func TestNoNotificationForTheCardOnTheDesktop(t *testing.T) {
	st, last := state.NewAppState(nil), ""
	a := &cardApp{T: t, told: func(bool) string { defer func() { last = "" }(); return last }}
	a.fill(st, newClientBackend(nil))
	st.VisualRuntime = visuals.NewRuntime(visuals.RuntimeConfig{})
	st.Preferences.SystemNotifications = true
	a.b.SetNotifyFunc(func(_, _, body, _ string) { last = body })
	paneMgr := panes.NewManager()
	t.Cleanup(paneMgr.Close)
	routes := buildRouteRenderer(paneMgr, pages.NewPages())
	st.Navigate(state.Route{Kind: state.RouteThread, ID: "cap"})
	a.tt = ui.NewTester(func() { a.win = ui.Current(); renderGUIRoot(st, routes, paneMgr) }, 1440, 900)
	t.Cleanup(a.tt.Close)
	a.frames()
	a.questions()

	chat := st.LayoutForThread("cap").ChatLeaf()
	menu := func() {
		if err := a.tt.Click("Model: Select model"); err != nil {
			a.Fatal(err)
		}
	}
	menu()
	a.card("a menu of the composer", "")
	menu()
	a.card("after the menu", "crew/first")
	expand := func() { st.ToggleExpandPane("cap", "side") }
	a.covers(map[string][2]func(){
		"the command palette": {func() { st.CommandPalette.Open = true }, func() { st.CommandPalette.Open = false }},
		"a new Captain":       {func() { st.ShowNewCaptainModal = true }, func() { st.ShowNewCaptainModal = false }},
		"adding a project":    {func() { st.AddProjectModal.Open = true }, func() { st.AddProjectModal.Open = false }},
		"a question":          {func() { st.Modal = &state.ModalState{Title: "Sure?"} }, func() { st.Modal = nil }},
		"an image":            {func() { st.VisualRuntime.Lightbox.Open.Set(true) }, func() { st.VisualRuntime.Lightbox.Open.Set(false) }},
		"an expanded pane":    {expand, expand},
		"another pane tab": {func() {
			chat.Tabs = append(chat.Tabs, state.PaneTab{ID: "files", Kind: state.PaneFiles, Title: "Files"})
			chat.ActiveTabID = "files"
		}, func() { chat.ActiveTabID = "tab-chat" }},
		"the settings": {func() { st.Navigate(state.Route{Kind: state.RouteSettings}) }, func() { st.Navigate(state.Route{Kind: state.RouteThread, ID: "cap"}) }},
	})
	a.send("crew", "first", protocol.RequestStatusResolved)
	a.frames()
	a.tt.SetWindowActive(false)
	a.ask("another app in front", "crew", "last", false)
}

// The end of a run gives none while the user looks at its thread.
func TestNoNotificationForTheThreadOnTheDesktop(t *testing.T) {
	st, last := state.NewAppState(nil), ""
	a := &cardApp{T: t}
	a.fill(st, newClientBackend(nil))
	st.VisualRuntime = visuals.NewRuntime(visuals.RuntimeConfig{})
	st.Preferences.SystemNotifications = true
	st.ActiveHub.ID = "hub-1"
	link := ""
	a.b.SetNotifyFunc(func(id, title, body, _ string) { link, last = id, title+": "+body })
	paneMgr := panes.NewManager()
	t.Cleanup(paneMgr.Close)
	routes := buildRouteRenderer(paneMgr, pages.NewPages())
	st.Navigate(state.Route{Kind: state.RouteThread, ID: "alone"})
	a.tt = ui.NewTester(func() { a.win = ui.Current(); renderGUIRoot(st, routes, paneMgr) }, 1440, 900)
	t.Cleanup(a.tt.Close)
	ends := func(when, threadID, want string) {
		t.Helper()
		a.frames()
		last = ""
		a.b.tellOfRunEnd(st, threadID, protocol.RunEndDelta{Status: protocol.RunStatusCompleted, StartedBy: protocol.RunByUser, Answer: "## Result\n\nIt **works**."})
		if last != want {
			t.Errorf("%s: told of %q, want %q", when, last, want)
		}
	}
	ends("its chat is open", "alone", "")
	ends("another chat is open", "cap", "Apollo: It works.")
	if route, ok := parseNovaURL(link); !ok || route.Kind != state.RouteThread || route.ID != "cap" || onOtherHub(link, st) {
		t.Errorf("a click opens %+v from %q", route, link)
	}
	st.ActiveHub.ID = "hub-2"
	if !onOtherHub(link, st) || onOtherHub("nova://thread/cap", st) {
		t.Error("a click after a change of the hub")
	}
	st.CommandPalette.Open = true
	ends("the command palette is over it", "alone", "Alone: It works.")
	st.CommandPalette.Open = false
	a.tt.SetWindowActive(false)
	ends("another app is in front", "alone", "Alone: It works.")
	a.tt.SetWindowActive(true)
	ends("back again", "alone", "")
	st.Navigate(state.Route{Kind: state.RouteSettings})
	ends("the settings are open", "alone", "Alone: It works.")
}

func TestNoNotificationForTheCardOnThePhone(t *testing.T) {
	f := newFakePhone(true, true)
	st, sh := f.n.st, f.n.sh
	a := &cardApp{T: t, told: func(quiet bool) string { // It comes from a goroutine.
		wait := 10 * time.Second
		if quiet {
			wait = 100 * time.Millisecond
		}
		select {
		case n := <-f.notes:
			return n.body
		case <-time.After(wait):
			return ""
		}
	}}
	a.fill(st, newClientBackend(nil))
	a.b.setPhoneNotifier(f.n)
	sh.ActiveThreadID = "cap"
	a.tt = ui.NewTester(func() { a.win = ui.Current(); mobile.RootView(st, sh) }, 390, 844)
	t.Cleanup(a.tt.Close)
	a.frames()
	a.questions()

	a.covers(map[string][2]func(){
		"a visual":       {func() { sh.VisualSheetOpen = true; sh.Sync() }, func() { sh.VisualSheetOpen = false; sh.Sync() }},
		"the model list": {func() { sh.ModelSheetOpen = true; sh.Sync() }, func() { sh.ModelSheetOpen = false; sh.Sync() }},
		"a question":     {func() { st.Modal = &state.ModalState{Title: "Sure?"} }, func() { st.Modal = nil }},
		"another screen": {func() { sh.ActiveThreadID = ""; sh.ActiveTab = mobile.TabMore; sh.Sync() }, func() { sh.ActiveThreadID = "cap"; sh.Sync() }},
	})
	a.send("crew", "first", protocol.RequestStatusResolved)
	a.frames()
	f.n.suspend()
	a.ask("the app in the background", "crew", "last", false)
}
