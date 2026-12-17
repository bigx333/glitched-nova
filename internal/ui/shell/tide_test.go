package shell_test

import (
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
