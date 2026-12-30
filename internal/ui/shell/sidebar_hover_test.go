package shell_test

import (
	"image"
	"image/color"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// hoverChange is something that remakes the sidebar's rows while agents work.
type hoverChange struct {
	name string
	// moves says that another row may be under the pointer after it.
	moves  bool
	change func(st *state.AppState)
}

func eachThread(st *state.AppState, fn func(th *protocol.Thread)) {
	for _, id := range []string{"a", "b", "c", "d", "p", "cap-1", "cap-2"} {
		st.UpdateThreadCopies(id, fn)
	}
	st.Touch(state.DomainThreads)
}

var hoverChanges = []hoverChange{
	{name: "nothing shown", change: func(st *state.AppState) { st.Touch(state.DomainThreads) }},
	{name: "project data", change: func(st *state.AppState) { st.Touch(state.DomainData) }},
	{name: "unread", change: func(st *state.AppState) {
		eachThread(st, func(th *protocol.Thread) { th.UnreadCount++ })
	}},
	{name: "time", change: func(st *state.AppState) {
		eachThread(st, func(th *protocol.Thread) { th.UpdatedAt = th.UpdatedAt.Add(-2 * time.Hour) })
	}},
	{name: "crew", change: func(st *state.AppState) {
		st.ApplyCaptainRosters(st.Captains, map[string][]protocol.Thread{"cap-1": {subCrew("c1", protocol.ThreadStatusWorking)}}, st.NextRosterGen(), st.RequestsSeq())
		st.UpdateThreadCopies("sub", func(th *protocol.Thread) { th.Title = "Renamed helper" })
		st.Touch(state.DomainThreads)
	}},
	{name: "status", moves: true, change: func(st *state.AppState) {
		eachThread(st, func(th *protocol.Thread) { th.Status = protocol.ThreadStatusWorking })
	}},
	{name: "order", moves: true, change: func(st *state.AppState) {
		st.Preferences.SidebarThreadOrder = []string{"cap-2", "cap-1", "p", "d", "c", "b", "a"}
		st.Touch(state.DomainThreads)
	}},
}

// hoverWidth is the least that the window can have.
const hoverWidth = 900

func openHoverSidebar(t *testing.T, mode state.SidebarMode, grouping state.ThreadGrouping, tab state.SplitSidebarTab, dark, reduce bool) (*state.AppState, *ui.Tester) {
	t.Helper()
	st, _, tt := newReorderTester(t, mode, grouping)
	t.Cleanup(tt.Close)
	st.Sidebar.ActiveSplitTab = tab
	st.UpsertThread(protocol.Thread{ID: "sub", Kind: protocol.ThreadKindSubagent, ParentThreadID: "a", Title: "Helper", Status: protocol.ThreadStatusIdle})
	st.Touch(state.DomainSidebar)
	tt.SetDark(dark)
	tt.SetReduceMotion(reduce)
	tt.Resize(hoverWidth, 900) // Each look at a pixel draws the whole window.
	tt.Advance(time.Second)
	return st, tt
}

// rowGround is a point of the row r that no content covers: the pointer rests
// there, and the pixel shows the row's background.
func rowGround(r ui.Rect) ui.Point { return ui.Point{X: r.X + r.W/2, Y: r.Y + r.H - 2} }

func pixelAt(tt *ui.Tester, p ui.Point) color.RGBA {
	img := tt.Image()
	scale := float32(img.Bounds().Dx()) / hoverWidth
	return img.RGBAAt(int(p.X*scale), int(p.Y*scale))
}

// The highlight of the row under a still pointer shows in full in every frame
// after an update, which makes the rows anew. Where rows move, the one that is
// under the pointer then has it.
func TestSidebarHoverHoldsUnderStillPointer(t *testing.T) {
	const sub = "Helper"
	for _, tc := range []struct {
		name     string
		mode     state.SidebarMode
		grouping state.ThreadGrouping
		tab      state.SplitSidebarTab
		rows     []string
	}{
		{"flat", state.SidebarHybrid, state.GroupFlat, state.SplitTabThreads, []string{"Alpha task", sub, "Release Captain", "Captains", "Recent"}},
		{"projects", state.SidebarHybrid, state.GroupProjects, state.SplitTabThreads, []string{"Alpha task", sub, "Proj One", "+ Add project"}},
		{"folders", state.SidebarHybrid, state.GroupFolders, state.SplitTabThreads, []string{"Alpha task", sub, "Core UI"}},
		{"split threads", state.SidebarSplit, state.GroupFlat, state.SplitTabThreads, []string{"Alpha task", sub}},
		{"split captains", state.SidebarSplit, state.GroupFlat, state.SplitTabCaptains, []string{"Release Captain"}},
		{"activity", state.SidebarModeActivity, state.GroupFlat, state.SplitTabThreads, []string{"Alpha task", "Release Captain", "Captains"}},
	} {
		for _, row := range tc.rows {
			t.Run(tc.name+"/"+row, func(t *testing.T) {
				st, tt := openHoverSidebar(t, tc.mode, tc.grouping, tc.tab, true, false)
				at := rowGround(rowBounds(t, tt, row))
				rest := pixelAt(tt, at)
				tt.MoveTo(at)
				tt.Advance(time.Second)
				want := pixelAt(tt, at)
				for _, ch := range hoverChanges {
					ch.change(st)
					var shown []color.RGBA
					for range 4 {
						tt.Frame()
						shown = append(shown, pixelAt(tt, at))
					}
					tt.Advance(200 * time.Millisecond)
					if ch.moves {
						// A header may be there now, highlighted in its own color.
						want = pixelAt(tt, at)
					}
					if want == rest {
						t.Fatalf("%s: nothing is highlighted under the pointer", ch.name)
					}
					for i, got := range shown {
						if got != want {
							t.Errorf("%s: frame %d after the update shows %v under the pointer, want the highlight %v (at rest %v)", ch.name, i, got, want, rest)
							break
						}
					}
				}
			})
		}
	}
}

// Nothing of a hovered row changes in an update that changes nothing it shows:
// not its actions, nor the highlight of the one under the pointer. The actions
// of an Activity row are made once the new row is hovered, so the one under the
// pointer is hovered a frame later.
func TestSidebarHoveredRowStandsStillAcrossUpdates(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode state.SidebarMode
		dark bool
		at   func(r ui.Rect) ui.Point
		late int // frames after an update that are not compared
	}{
		{"row", state.SidebarHybrid, true, rowGround, 0},
		{"row menu button", state.SidebarHybrid, true, func(r ui.Rect) ui.Point { return ui.Point{X: r.X + r.W - 18, Y: r.Y + 14} }, 0},
		{"activity row, light", state.SidebarModeActivity, false, rowGround, 0},
		{"activity action", state.SidebarModeActivity, true, func(r ui.Rect) ui.Point { return ui.Point{X: 230, Y: r.Y + r.H/2} }, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, tt := openHoverSidebar(t, tc.mode, state.GroupFlat, state.SplitTabThreads, tc.dark, false)
			r := rowBounds(t, tt, "Bravo task")
			tt.MoveTo(tc.at(r))
			tt.Advance(3 * time.Second) // Past the tooltip's delay.
			crop := func() *image.RGBA {
				return tt.Image().SubImage(image.Rect(0, int(r.Y), 256, int(r.Y+r.H))).(*image.RGBA)
			}
			pixels := func(img *image.RGBA) (px []color.RGBA) {
				for y := img.Rect.Min.Y; y < img.Rect.Max.Y; y++ {
					for x := img.Rect.Min.X; x < img.Rect.Max.X; x++ {
						px = append(px, img.RGBAAt(x, y))
					}
				}
				return px
			}
			want := pixels(crop())
			for i := range 3 {
				st.Touch(state.DomainThreads)
				for f := range 4 {
					tt.Frame()
					if f >= tc.late && !slices.Equal(want, pixels(crop())) {
						t.Fatalf("update %d, frame %d: the hovered row does not look as before", i, f)
					}
				}
			}
		})
	}
}

// An update takes no more than the frame that draws it, and a pointer that
// leaves the row takes the highlight along, also as the appearance switches
// and with less motion.
func TestSidebarHoverDrawsOnceAndFollowsAppearance(t *testing.T) {
	for _, reduce := range []bool{false, true} {
		st, tt := openHoverSidebar(t, state.SidebarHybrid, state.GroupFlat, state.SplitTabThreads, true, reduce)
		at := rowGround(rowBounds(t, tt, "Alpha task"))
		darkRest := pixelAt(tt, at)
		tt.MoveTo(at)
		tt.Advance(time.Second)
		dark := pixelAt(tt, at)

		frames := func() int {
			before := tt.Stats().Frames
			tt.Advance(time.Second)
			return tt.Stats().Frames - before
		}
		idle := frames()
		st.Touch(state.DomainThreads)
		if n := frames(); n > idle+2 {
			t.Errorf("reduce=%v: %d frames in the second after an update, %d without one", reduce, n, idle)
		}

		tt.SetDark(false)
		tt.Advance(time.Second)
		light := pixelAt(tt, at)
		tt.MoveTo(ui.Point{X: hoverWidth - 40, Y: 880})
		tt.Advance(time.Second)
		lightRest := pixelAt(tt, at)
		if light == lightRest || light == dark || lightRest == darkRest {
			t.Errorf("reduce=%v: dark %v at rest %v, light %v at rest %v", reduce, dark, darkRest, light, lightRest)
		}
	}
}

// A window tab is made anew as its title changes, and keeps its highlight.
func TestTabHoverHoldsAcrossTitleChange(t *testing.T) {
	st, tt := openHoverSidebar(t, state.SidebarHybrid, state.GroupFlat, state.SplitTabThreads, true, false)
	st.NewTab(state.Route{Kind: state.RouteThread, ID: "c"})
	st.NewTab(state.Route{Kind: state.RouteThread, ID: "d"})
	tt.Advance(time.Second)
	var tab ui.Rect
	for _, a := range tt.AccessAll() {
		if a.Bounds.Y < 40 && a.Bounds.X > 256 && a.Name == "Charlie task" {
			tab = a.Bounds
		}
	}
	if tab.W == 0 {
		t.Fatalf("no tab for the thread; texts=%q", tt.Texts())
	}
	at := ui.Point{X: tab.X + tab.W/2, Y: tab.Y + tab.H - 1}
	rest := pixelAt(tt, at)
	tt.MoveTo(at)
	tt.Advance(time.Second)
	want := pixelAt(tt, at)
	if want == rest {
		t.Fatal("hovering the tab does not highlight it")
	}
	for i := range st.Tabs {
		if st.Tabs[i].Route.ID == "c" {
			st.Tabs[i].Title = "Charlie job"
		}
	}
	st.Touch(state.DomainNav)
	for i := range 4 {
		tt.Frame()
		if got := pixelAt(tt, at); got != want {
			t.Fatalf("frame %d after the title changed shows %v, want the highlight %v", i, got, want)
		}
	}
	if !tt.HasText("Charlie job") {
		t.Fatal("the title did not change")
	}
}
