package shell_test

import (
	"image/color"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

type openMenuCase struct {
	name string
	id   string
	view func(*state.AppState)
	set  func(*state.AppState)
	open func(*ui.Tester) error
	// sub is a submenu of the menu, and item an item in it.
	sub, item string
}

func openMenuCases() []openMenuCase {
	root := func(st *state.AppState) { shell.RootView(st, shell.RouteRenderer{}) }
	rightClick := func(label string) func(*ui.Tester) error {
		return func(tt *ui.Tester) error { return tt.RightClick(label) }
	}
	grouping := func(g state.ThreadGrouping) func(*state.AppState) {
		return func(st *state.AppState) { st.Sidebar.Mode, st.Sidebar.ThreadGrouping = state.SidebarHybrid, g }
	}
	const sub, item = "Move to Project", "Scratch (no project)"
	return []openMenuCase{
		{"captain row", "cap-1", root, grouping(state.GroupFlat), rightClick("Release Captain"), "Access: Supervised", "Auto-accept edits"},
		{"thread row", "th-1", root, grouping(state.GroupFlat), rightClick("Native shell foundation"), sub, item},
		{"thread row by project", "th-1", root, grouping(state.GroupProjects), rightClick("Native shell foundation"), sub, item},
		{"thread row by folder", "th-1", root, grouping(state.GroupFolders), rightClick("Native shell foundation"), sub, item},
		{"display options", "th-1", root, grouping(state.GroupFlat), func(tt *ui.Tester) error { return tt.Click("Sidebar display options") }, "Group threads by", "Projects"},
		{"thread row's button", "th-1", root, grouping(state.GroupFlat), func(tt *ui.Tester) error {
			if err := tt.Hover("Native shell foundation"); err != nil {
				return err
			}
			return tt.Click("Thread actions")
		}, sub, item},
		{"activity row", "th-1", root, func(st *state.AppState) { st.Sidebar.Mode = state.SidebarModeActivity }, rightClick("Native shell foundation"), sub, item},
		{"settled activity row", "th-3", root, func(st *state.AppState) {
			st.Sidebar.Mode = state.SidebarModeActivity
			st.Sidebar.CollapsedGroups = map[string]bool{"activity-settled": false}
		}, rightClick("Refactor diff parser"), sub, item},
		{"chat header", "cap-1", func(st *state.AppState) { thread.ChatView(st, "cap-1") }, func(*state.AppState) {}, rightClick("Release Captain"), "Access: Supervised", "Auto-accept edits"},
	}
}

// isOpen says whether the menu shows. The composer names a Captain's access as
// the menu of the header does.
func (tc openMenuCase) isOpen(tt *ui.Tester) bool {
	if tc.name == "chat header" {
		return tt.HasText("Rename…")
	}
	return tt.HasText(tc.sub)
}

func openMenu(t *testing.T, tc openMenuCase) (*state.AppState, *ui.Tester) {
	t.Helper()
	st := seedTestState()
	st.Preferences.DefaultPermissions = protocol.PermissionSupervised
	st.ActiveMessages["cap-1"] = []protocol.Message{{ID: "m1", ThreadID: "cap-1", Role: protocol.RoleUser, Status: "complete", Text: "hello"}}
	tc.set(st)
	tt := ui.NewTester(func() { theme.ApplyTheme(true, style.Color{}); tc.view(st) }, 1280, 820)
	t.Cleanup(tt.Close)
	if err := tc.open(tt); err != nil {
		t.Fatal(err)
	}
	if !tc.isOpen(tt) {
		t.Fatalf("no menu; texts=%q", tt.Texts())
	}
	return st, tt
}

// An open menu stays open, and works, while threads work and the sidebar
// updates.
func TestOpenThreadMenuSurvivesUpdates(t *testing.T) {
	for _, tc := range openMenuCases() {
		t.Run(tc.name, func(t *testing.T) {
			st, tt := openMenu(t, tc)
			update := func(when string, want string) {
				t.Helper()
				for i, status := range []protocol.ThreadStatus{protocol.ThreadStatusWorking, protocol.ThreadStatusWaiting, protocol.ThreadStatusIdle} {
					st.UpdateThreadCopies(tc.id, func(th *protocol.Thread) { th.Status, th.UnreadCount = status, i })
					st.UpsertThread(protocol.Thread{ID: "new-" + when + string(status), Title: "Another thread", Status: status})
					st.Touch(state.DomainThreads, state.DomainData, state.DomainSidebar)
					tt.Advance(100 * time.Millisecond)
					tt.Frame()
					st.Notify()
					tt.Frame()
					if !tt.HasText(want) {
						t.Fatalf("%s: the menu closed on an update to %s", when, status)
					}
				}
			}
			update("menu", tc.sub)
			if err := tt.Hover(tc.sub); err != nil {
				t.Fatal(err)
			}
			update("submenu", tc.item)
			if err := tt.Click(tc.item); err != nil {
				t.Fatal(err)
			}
			tt.Frame()
			if tc.isOpen(tt) {
				t.Fatal("the menu stayed open after a pick")
			}
		})
	}
}

// The rows show what changed meanwhile once the menu closes.
func TestSidebarCatchesUpAfterItsMenuCloses(t *testing.T) {
	for _, tc := range openMenuCases() {
		if !slices.Contains([]string{"captain row", "thread row", "activity row", "settled activity row"}, tc.name) {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			st, tt := openMenu(t, tc)
			st.UpdateThreadCopies(tc.id, func(th *protocol.Thread) { th.Title = "Renamed meanwhile" })
			st.Touch(state.DomainThreads)
			tt.Frame()
			tt.Key(0, ui.KeyEscape)
			tt.Frame()
			if tt.HasText(tc.sub) || !tt.HasText("Renamed meanwhile") {
				t.Fatalf("after closing the menu: texts=%q", tt.Texts())
			}
		})
	}
}

// The menu of a thread that goes away closes.
func TestThreadMenuClosesWithItsThread(t *testing.T) {
	for how, drop := range map[string]func(*state.AppState, string){
		"deleted": func(st *state.AppState, id string) {
			is := func(th protocol.Thread) bool { return th.ID == id }
			st.Threads, st.Captains = slices.DeleteFunc(st.Threads, is), slices.DeleteFunc(st.Captains, is)
		},
		"archived": func(st *state.AppState, id string) {
			st.UpdateThreadCopies(id, func(th *protocol.Thread) { th.Archived = true })
		},
	} {
		for _, tc := range openMenuCases() {
			if tc.name == "display options" {
				continue
			}
			if tc.name == "chat header" && how == "archived" {
				continue // The chat stays, and so do its menu's actions.
			}
			t.Run(tc.name+" "+how, func(t *testing.T) {
				st, tt := openMenu(t, tc)
				if err := tt.Hover(tc.sub); err != nil {
					t.Fatal(err)
				}
				drop(st, tc.id)
				st.Touch(state.DomainThreads)
				tt.Frame()
				tt.Frame()
				if tc.isOpen(tt) || tt.HasText(tc.item) {
					t.Fatalf("the menu of a thread that is %s is open; texts=%q", how, tt.Texts())
				}
			})
		}
	}
}

// Switching between Light and Dark reaches the rows with a menu open.
func TestSidebarFollowsAppearanceWithAMenuOpen(t *testing.T) {
	row := func(menu bool) []color.RGBA {
		st := seedTestState()
		dark := ui.NewSignal(true)
		tt := ui.NewTester(func() {
			theme.ApplyTheme(true, style.Color{})
			ui.Watch(dark.Get, func(dark, _ bool) { theme.ApplyTheme(dark, style.Color{}) })
			shell.RootView(st, shell.RouteRenderer{})
		}, 1280, 820)
		t.Cleanup(tt.Close)
		if menu {
			if err := tt.RightClick("Native shell foundation"); err != nil {
				t.Fatal(err)
			}
		}
		dark.Set(false)
		tt.Advance(time.Second)
		tt.Frame()
		at, ok := tt.Find("Release Captain")
		if !ok {
			t.Fatal("no Captain row")
		}
		img := tt.Image()
		scale := float32(img.Bounds().Dx()) / 1280
		var px []color.RGBA
		for y := int(at.Y * scale); y < int((at.Y+at.H)*scale); y++ {
			for x := int(at.X * scale); x < int((at.X+at.W)*scale); x++ {
				px = append(px, img.RGBAAt(x, y))
			}
		}
		return px
	}
	if !slices.Equal(row(true), row(false)) {
		t.Error("a Captain row keeps its old colors while a menu is open")
	}
}

// A press on another row closes the menu and reaches that row, though the rows
// have moved meanwhile and catch up after it.
func TestPressOnAnotherRowWithAMenuOpen(t *testing.T) {
	for _, mode := range []state.SidebarMode{state.SidebarHybrid, state.SidebarModeActivity} {
		for _, row := range []struct{ id, title, item string }{{"cap-1", "Release Captain", "Demote to Thread"}, {"th-2", "Approve database migration", "Unpin Thread"}} {
			for _, what := range []string{"click", "right-click"} {
				t.Run(string(mode)+" "+row.id+" "+what, func(t *testing.T) {
					st := seedTestState()
					st.Sidebar.Mode = mode
					tt := ui.NewTester(func() { theme.ApplyTheme(true, style.Color{}); shell.RootView(st, shell.RouteRenderer{}) }, 1280, 820)
					t.Cleanup(tt.Close)
					if err := tt.RightClick("Nightly test sweep"); err != nil {
						t.Fatal(err)
					}
					st.UpdateThreadCopies(row.id, func(th *protocol.Thread) { th.UnreadCount++; th.Pinned = true })
					tt.Frame()
					at, ok := tt.Find(row.title)
					if !ok || !tt.HasText("Pin Thread") {
						t.Fatalf("no row or no menu; texts=%q", tt.Texts())
					}
					p := ui.Point{X: at.X + 20, Y: at.Y + at.H/2}
					if what == "click" {
						tt.MoveTo(p)
						tt.Press(p, 0)
						tt.Frame()
						tt.Release(p)
					} else {
						tt.RightClickAt(p)
					}
					tt.Frame()
					if moved, _ := tt.Find(row.title); what == "click" && mode == state.SidebarHybrid && row.id == "th-2" && moved == at {
						t.Error("the rows did not catch up after the click")
					}
					if r := st.ActiveRoute(); what == "click" && (r.ID != row.id || tt.HasText("Pin Thread")) {
						t.Errorf("the click did not open the thread: %+v", r)
					}
					if what == "right-click" && !tt.HasText(row.item) {
						t.Errorf("the right-click opened no menu; texts=%q", tt.Texts())
					}
				})
			}
		}
	}
}
