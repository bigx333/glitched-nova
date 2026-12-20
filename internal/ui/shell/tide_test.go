package shell_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/thread"
)

func TestTideCaptainAndTriage(t *testing.T) {
	st := state.NewAppState(&glitchedShellMockBackend{})
	st.ThemeMode = "dark"
	st.Threads = []protocol.Thread{
		{ID: "team", Kind: protocol.ThreadKindCaptain, Title: "Streaming transport", Status: protocol.ThreadStatusIdle, ProviderID: "codex"},
		{ID: "a", Kind: protocol.ThreadKindThread, CaptainID: "team", Title: "Runner", ProviderID: "codex", Status: protocol.ThreadStatusWorking},
		{ID: "b", Kind: protocol.ThreadKindThread, CaptainID: "team", Title: "Transport", ProviderID: "claude", Status: protocol.ThreadStatusWaiting},
	}
	st.CaptainRosters = map[string][]protocol.Thread{"team": {{ID: "c", Kind: protocol.ThreadKindSubagent, Title: "Timeline", ProviderID: "gemini"}}}
	st.Navigate(state.Route{Kind: state.RouteThread, ID: "team"})
	tt := ui.NewTester(func() {
		ui.Current().SetMenuPresentation(ui.PopoverMenus)
		shell.RootView(st, shell.RouteRenderer{RenderThread: thread.ChatView})
	}, 1150, 820)
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatalf("%s: %v; %q", label, err, tt.Texts())
		}
		tt.Frame()
		tt.Advance(250 * time.Millisecond)
	}
	click("Crew")
	if !tt.HasText("Crew · 1 working of 3") || !tt.HasText("Timeline") {
		t.Fatalf("missing live crew: %q", tt.Texts())
	}
	click("Zoom out")
	if !tt.HasText("Everyone agrees at this scale.") {
		t.Fatal("map did not zoom")
	}
	tt.Resize(640, 680)
	tt.Frame()
	tt.Frame()
	if _, ok := tt.AccessNamed("Open Timeline"); !ok {
		t.Fatal("lost roster in narrow tile")
	}
	click("Review")
	if st.ActiveRoute().ID != "b" {
		t.Fatal("review must open the waiting member")
	}
	tt.Resize(1150, 820)
	tt.Frame()
	click("Settle")
	if len(st.Toasts) == 0 || st.Toasts[0].Beats[2] != "FINAL_FINAL_v2" {
		t.Fatal("missing settle confirmation")
	}
	tt.Advance(time.Second)
	if !tt.HasText("FINAL_FINAL_v2") {
		t.Fatal("settle confirmation did not advance")
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("untracked reads: %v", u)
	}
}

func TestTideInspectorKeepsDraft(t *testing.T) {
	st := seedTestState()
	backend := &threadLinkBackend{}
	st.Backend = backend
	st.OpenOrFocusThread("th-3")
	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{RenderThread: func(st *state.AppState, id string) ui.Element {
			return thread.ThreadWorkspaceView(st, id, nil)
		}})
	}, 1440, 900)
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatalf("click %s: %v", label, err)
		}
		tt.Frame()
	}
	click(composerPlaceholder)
	tt.Type("Do not drop this draft")
	before, _ := tt.Find(composerPlaceholder)
	const toggle = "Issues, tasks and pull requests"
	click(toggle)
	wide, ok := tt.Find(composerPlaceholder)
	if !ok || wide.X+wide.W/2 <= before.X+before.W/2 {
		t.Fatalf("editor did not expand: %+v -> %+v", before, wide)
	}
	click(toggle)
	if restored, ok := tt.Find(composerPlaceholder); !ok || restored != before {
		t.Fatalf("editor did not restore: %+v -> %+v", before, restored)
	}
	click("Send")
	sent, _ := backend.snapshot()
	if len(sent) != 1 || sent[0].Text != "Do not drop this draft" {
		t.Fatalf("draft lost across toggle: %v", sent)
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("untracked reads: %v", u)
	}
}

func TestTideWindowHeaderAlignment(t *testing.T) {
	st := seedTestState()
	st.Sidebar.Width = 268
	tt := ui.NewTester(func() { shell.RootView(st, shell.RouteRenderer{}) }, 1440, 900)
	bar := ui.TitleBar{Left: 80, ControlsLeft: 20, Bottom: 37, Height: 60}
	tt.SetTitleBar(bar)
	check := func(name string) {
		t.Helper()
		tt.Frame()
		tt.Frame()
		title, found := tt.Find(name)
		toggle, ok := tt.Find("Toggle Sidebar (⌘B)")
		if !found || !ok || title.X > 24 || title.Y < bar.Bottom || title.X+title.W > st.Sidebar.Width || toggle.Center().Y != bar.Height/2 {
			t.Fatalf("%s header %+v should be left-aligned below the window buttons %+v, toolbar %+v", name, title, bar, toggle)
		}
	}
	for _, width := range []float32{268, 240, 224, 330} {
		st.SetSidebarWidth(width)
		check("Glitched Nova")
		title, _ := tt.Find("Glitched Nova")
		action, ok := tt.Find("New Thread (⌘N)")
		if !ok || title.Center().Y != action.Center().Y || action.X < title.X+title.W {
			t.Fatalf("width %v: New Thread %+v should sit beside the wordmark %+v", width, action, title)
		}
	}
	tt.SetTitleBar(ui.TitleBar{})
	tt.Frame()
	tt.Frame()
	if title, ok := tt.Find("Glitched Nova"); !ok || title.X > 24 || title.Y >= bar.Bottom {
		t.Fatalf("unexpected empty title bar space without native controls: %+v", title)
	}
	tt.SetTitleBar(bar)
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "appearance"})
	check("Settings")
	st.ToggleSidebar()
	tt.Frame()
	if toggle, ok := tt.Find("Toggle Sidebar (⌘B)"); !ok || toggle.X < bar.Left {
		t.Fatalf("collapsed sidebar overlaps window controls: %+v", toggle)
	}
}

func TestTideWordmarkOnlyPlaysGag(t *testing.T) {
	st := seedTestState()
	st.OpenOrFocusThread("th-3")
	tt := ui.NewTester(func() { shell.RootView(st, shell.RouteRenderer{RenderThread: thread.ChatView}) }, 1440, 900)
	n := len(st.Tabs)
	if err := tt.Click("Glitched Nova"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Fixed Nova") {
		t.Fatal("logo gag did not play")
	}
	tt.Advance(4 * time.Second)
	if route := st.ActiveRoute(); route.Kind != state.RouteThread || route.ID != "th-3" || len(st.Tabs) != n {
		t.Fatalf("logo changed navigation: %+v (%d tabs)", route, len(st.Tabs))
	}
}

func TestTideWordmarkFitsDuringLogoTest(t *testing.T) {
	for _, width := range []float32{224, 240, 268, 330} {
		st := seedTestState()
		st.Sidebar.Width = width
		tt := ui.NewTester(func() { shell.RootView(st, shell.RouteRenderer{}) }, 1440, 900)
		tt.SetTitleBar(ui.TitleBar{Left: 80, Bottom: 37, Height: 60, ControlsLeft: 20})
		tt.Frame()
		tt.Frame()
		title, _ := tt.Find("Glitched Nova")
		action, _ := tt.Find("New Thread (⌘N)")
		filter, _ := tt.Find("Filter threads...")
		check := func(text string) {
			t.Helper()
			tt.Advance(250 * time.Millisecond)
			tt.Frame()
			line, ok := tt.Find(text)
			if !ok || line.X+line.W > action.X || line.Y < title.Y || line.Y+line.H > title.Y+title.H || line.W < float32(len([]rune(text)))*6 {
				t.Fatalf("width %v: %q at %+v does not fit between title %+v and New Thread %+v", width, text, line, title, action)
			}
			current, _ := tt.Find("Glitched Nova")
			button, _ := tt.Find("New Thread (⌘N)")
			field, _ := tt.Find("Filter threads...")
			if current.X != title.X || current.Center().Y != title.Center().Y || button != action || field != filter {
				t.Fatalf("width %v: header shifted during %q", width, text)
			}
		}
		if err := tt.Click("Glitched Nova"); err != nil {
			t.Fatal(err)
		}
		check("0 glitches found")
		tt.Advance(650 * time.Millisecond)
		tt.Frame()
		failed, reduced := "Expected 1. Reverting…", "1 glitch. As expected."
		if width <= 240 {
			failed, reduced = "Expected 1. Undo.", "1 glitch. Passed."
		}
		check(failed)
		tt.Advance(1100 * time.Millisecond)
		tt.Frame()
		check("1 test passed")
		tt.Advance(1300 * time.Millisecond)
		tt.Frame()
		if tt.HasText("1 test passed") || !tt.HasExactText("Glitched Nova") {
			t.Fatal("wordmark did not reset")
		}
		tt.SetPreferences(ui.Preferences{ReduceMotion: true})
		tt.Frame()
		if err := tt.Click("Glitched Nova"); err != nil {
			t.Fatal(err)
		}
		check(reduced)
	}
}

// refusingBackend rejects every thread update, as a daemon that is up but
// will not save does.
type refusingBackend struct{ state.BaseBackend }

func (refusingBackend) UpdateThread(context.Context, protocol.ThreadUpdateParams) (protocol.Thread, error) {
	return protocol.Thread{}, errors.New("daemon refused")
}

// A triage the daemon refuses comes undone: the thread returns to its
// bucket and the confirmation gives way to the error.
func TestTideTriageRollsBackRefusedSave(t *testing.T) {
	for _, tc := range []struct {
		name, fail string
		do         []string
	}{
		{"settle", "Failed to settle thread", []string{"Settle"}},
		{"snooze", "Failed to snooze thread", []string{"Snooze", "Later today"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := state.NewAppState(refusingBackend{})
			st.Threads = []protocol.Thread{{ID: "a", Kind: protocol.ThreadKindThread, Title: "Runner", Status: protocol.ThreadStatusIdle}}
			st.Navigate(state.Route{Kind: state.RouteThread, ID: "a"})
			tt := ui.NewTester(func() {
				ui.Current().SetMenuPresentation(ui.PopoverMenus)
				shell.RootView(st, shell.RouteRenderer{RenderThread: thread.ChatView})
			}, 1150, 820)
			for _, label := range tc.do {
				if err := tt.Click(label); err != nil {
					t.Fatalf("%s: %v; %q", label, err, tt.Texts())
				}
				tt.Frame()
			}
			th, _ := st.FindThread("a")
			if th.Disposition != "" || th.Settled || th.SnoozedUntil != nil {
				t.Fatalf("refused %s stayed applied: %+v", tc.name, th)
			}
			if len(st.Toasts) != 1 || st.Toasts[0].Kind != state.ToastError || st.Toasts[0].Title != tc.fail {
				t.Fatalf("toasts = %+v, want only %q", st.Toasts, tc.fail)
			}
		})
	}
}

// Staggered snoozes each wake on time, the second included, and the chat
// header drops Back to inbox once its thread's snooze ends.
func TestTideSnoozesWakeOnTime(t *testing.T) {
	start := time.Unix(1_000_000, 0)
	first, second := start.Add(10*time.Minute), start.Add(20*time.Minute)
	st := state.NewAppState(&glitchedShellMockBackend{})
	st.Threads = []protocol.Thread{
		{ID: "x", ProjectID: "p", Title: "First nap", Status: protocol.ThreadStatusIdle, Disposition: protocol.DispositionSnoozed, SnoozedUntil: &first},
		{ID: "y", ProjectID: "p", Title: "Second nap", Status: protocol.ThreadStatusIdle, Disposition: protocol.DispositionSnoozed, SnoozedUntil: &second},
	}
	st.Sidebar.Mode = state.SidebarModeActivity
	st.Navigate(state.Route{Kind: state.RouteThread, ID: "y"})
	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{RenderThread: thread.ChatView})
	}, 1280, 800)
	tt.Frame()
	// The open tab and the chat header name y too; a woken thread adds
	// its sidebar row.
	shown := map[string]int{"First nap": 0, "Second nap": 2}
	inbox := func(title string) bool {
		n := 0
		for _, text := range tt.Texts() {
			if text == title {
				n++
			}
		}
		return n > shown[title]
	}
	if inbox("First nap") || inbox("Second nap") {
		t.Fatalf("snoozed threads shown before waking; texts=%q", tt.Texts())
	}
	if _, ok := tt.Find("Back to inbox"); !ok {
		t.Fatal("snoozed thread's header lacks Back to inbox")
	}
	tt.Advance(11 * time.Minute)
	if !inbox("First nap") || inbox("Second nap") {
		t.Fatalf("after 11m want only First nap awake; texts=%q", tt.Texts())
	}
	tt.Advance(10 * time.Minute)
	if !inbox("Second nap") {
		t.Fatalf("second snooze never woke; texts=%q", tt.Texts())
	}
	if _, ok := tt.Find("Back to inbox"); ok {
		t.Fatal("header kept Back to inbox after the snooze ended")
	}
}

// Clearing a sidebar filter that hid a snoozed thread schedules its wake
// before it expires.
func TestTideClearingFilterSchedulesSnoozeWake(t *testing.T) {
	start := time.Unix(1_000_000, 0)
	until := start.Add(10 * time.Minute)
	st := state.NewAppState(&glitchedShellMockBackend{})
	st.Threads = []protocol.Thread{
		{ID: "x", ProjectID: "p", Title: "Hidden nap", Status: protocol.ThreadStatusIdle, Disposition: protocol.DispositionSnoozed, SnoozedUntil: &until},
	}
	st.Sidebar.Mode = state.SidebarModeActivity
	st.Sidebar.ThreadFilter = "other"
	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 800)
	tt.Frame()
	st.Sidebar.ThreadFilter = ""
	st.Touch(state.DomainSidebar)
	tt.Frame()
	if tt.HasText("Hidden nap") {
		t.Fatalf("snoozed thread appeared before waking; texts=%q", tt.Texts())
	}
	tt.Advance(11 * time.Minute)
	if !tt.HasText("Hidden nap") {
		t.Fatalf("snoozed thread did not wake after clearing filter; texts=%q", tt.Texts())
	}
}

// Each of the three page navigation positions is one choice away in the
// sidebar's display options, from any other, as in Settings.
func TestSidebarMenuSelectsEveryPagesPosition(t *testing.T) {
	st := state.NewAppState(&glitchedShellMockBackend{})
	tt := ui.NewTester(func() {
		ui.Current().SetMenuPresentation(ui.PopoverMenus)
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 800)
	for _, tc := range []struct {
		label         string
		want          state.NavPosition
		atTop, docked bool
	}{
		{"Bottom bar", state.NavBottom, false, false},
		{"Page dock", state.NavDock, false, true},
		{"Pages at top", state.NavTop, true, false},
		{"Bottom bar", state.NavBottom, false, false},
	} {
		if err := tt.Click("Sidebar display options"); err != nil {
			t.Fatalf("open display options: %v", err)
		}
		if err := tt.Hover("Pages navigation"); err != nil {
			t.Fatalf("open Pages navigation: %v", err)
		}
		if err := tt.Click(tc.label); err != nil {
			t.Fatalf("choose %s: %v; %q", tc.label, err, tt.Texts())
		}
		tt.Frame()
		if st.Sidebar.NavPosition != tc.want || st.Preferences.PagesAtTop != tc.atTop || st.Preferences.PagesDocked != tc.docked {
			t.Fatalf("%s: nav=%q atTop=%v docked=%v", tc.label, st.Sidebar.NavPosition, st.Preferences.PagesAtTop, st.Preferences.PagesDocked)
		}
	}
}

func TestTideContinuousWindowMaterial(t *testing.T) {
	st := seedTestState()
	st.Sidebar.Width = 268
	st.OpenOrFocusThread("th-3")
	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{RenderThread: func(st *state.AppState, id string) ui.Element {
			return thread.ThreadWorkspaceView(st, id, nil)
		}})
	}, 1440, 900)
	tt.SetVibrancy(true)
	tt.Frame()
	check := func(glass bool) {
		t.Helper()
		tt.Frame()
		im := tt.Image()
		// Empty space inside the sidebar, tab strip and chat pane, away from the controls.
		side, tabs, chat := im.RGBAAt(6, 400), im.RGBAAt(850, 25), im.RGBAAt(280, 450)
		if glass {
			if side.A == 255 || tabs.A == 255 || tabs != chat {
				t.Fatalf("lost continuous glass: sidebar=%v tabs=%v chat=%v", side, tabs, chat)
			}
		} else if side.A != 255 || tabs.A != 255 || chat.A != 255 {
			t.Fatalf("expected opaque shell: sidebar=%v tabs=%v chat=%v", side, tabs, chat)
		}
	}
	check(true)
	tt.SetDark(true)
	check(true)
	tt.SetPreferences(ui.Preferences{ReduceTransparency: true})
	check(false)
	tt.SetPreferences(ui.Preferences{HighContrast: true})
	check(false)
	tt.SetPreferences(ui.Preferences{})
	check(true)
	tt.SetVibrancy(false)
	check(false)
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("untracked reads: %v", u)
	}
}
