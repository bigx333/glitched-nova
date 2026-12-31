package shell_test

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/thread"
)

type reorderBackend struct {
	state.BaseBackend
	mu    sync.Mutex
	saved [][]string
}

func (b *reorderBackend) UpdateSettings(_ context.Context, p protocol.AppPreferences) (protocol.AppPreferences, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.saved = append(b.saved, p.SidebarThreadOrder)
	return p, nil
}

// Call takes every change, as moving a thread to a folder, and notes an order.
func (b *reorderBackend) Call(_ context.Context, method string, params, _ any) error {
	if method == protocol.MethodSettingsUpdate {
		var p protocol.AppPreferences
		if err := json.Unmarshal(params.(protocol.SettingsUpdateParams).Patch, &p); err != nil {
			return err
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		b.saved = append(b.saved, p.SidebarThreadOrder)
	}
	return nil
}

// lastSaved returns the last persisted sidebar order and how many saves ran.
func (b *reorderBackend) lastSaved() ([]string, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.saved) == 0 {
		return nil, 0
	}
	return b.saved[len(b.saved)-1], len(b.saved)
}

func reorderThreads() []protocol.Thread {
	now := time.Now()
	return []protocol.Thread{
		{ID: "a", Title: "Alpha task", ProjectID: "proj-1", FolderID: "fld-1", Status: protocol.ThreadStatusIdle, UpdatedAt: now},
		{ID: "b", Title: "Bravo task", ProjectID: "proj-1", FolderID: "fld-1", Status: protocol.ThreadStatusIdle, UpdatedAt: now},
		{ID: "c", Title: "Charlie task", ProjectID: "proj-2", FolderID: "fld-2", Status: protocol.ThreadStatusIdle, UpdatedAt: now},
		{ID: "d", Title: "Delta task", ProjectID: "proj-2", Status: protocol.ThreadStatusIdle, UpdatedAt: now},
		{ID: "p", Title: "Pinned plan", Pinned: true, Status: protocol.ThreadStatusIdle, UpdatedAt: now},
	}
}

func newReorderTester(t *testing.T, mode state.SidebarMode, grouping state.ThreadGrouping) (*state.AppState, *reorderBackend, *ui.Tester) {
	t.Helper()
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	st.Projects = []protocol.Project{{ID: "proj-1", Name: "Proj One"}, {ID: "proj-2", Name: "Proj Two"}}
	st.Folders = []protocol.Folder{{ID: "fld-1", Name: "Core UI"}, {ID: "fld-2", Name: "Docs"}}
	st.Threads = reorderThreads()
	st.Captains = []protocol.Thread{
		{ID: "cap-1", Kind: protocol.ThreadKindCaptain, Title: "Release Captain", Status: protocol.ThreadStatusIdle},
		{ID: "cap-2", Kind: protocol.ThreadKindCaptain, Title: "Docs Captain", Status: protocol.ThreadStatusIdle},
	}
	st.Sidebar.Mode = mode
	st.Sidebar.ThreadGrouping = grouping
	be := &reorderBackend{}
	st.Backend = be
	tt := ui.NewTester(func() {
		// The home page would draw its wave in software for every frame, which
		// takes most of the time and is nothing these tests look at.
		shell.RootView(st, shell.RouteRenderer{RenderThread: thread.ChatView})
	}, 1440, 900)
	t.Cleanup(tt.Close)
	tt.Frame()
	return st, be, tt
}

func rowBounds(t *testing.T, tt *ui.Tester, title string) ui.Rect {
	t.Helper()
	a, ok := tt.AccessByRole(ui.RoleButton, title)
	if !ok {
		t.Fatalf("row %q not found; texts=%q", title, tt.Texts())
	}
	return a.Bounds
}

// edgePoint is a point in the upper (before) or lower (after) half of r.
func edgePoint(r ui.Rect, edge state.ThreadDropEdge) ui.Point {
	y := r.Y + r.H/4
	if edge == state.DropAfter {
		y = r.Y + r.H*3/4
	}
	return ui.Point{X: r.X + r.W/2, Y: y}
}

func dragRowTo(t *testing.T, tt *ui.Tester, title string, to ui.Point) {
	t.Helper()
	from := center(rowBounds(t, tt, title))
	tt.PressButton(from, 0, 1)
	tt.MoveTo(ui.Point{X: from.X + 12, Y: from.Y + 4})
	tt.MoveTo(to)
	tt.Frame()
	tt.ReleaseButton(to, 0)
	tt.Frame()
}

func dragRow(t *testing.T, tt *ui.Tester, title, target string, edge state.ThreadDropEdge) {
	t.Helper()
	dragRowTo(t, tt, title, edgePoint(rowBounds(t, tt, target), edge))
}

// shownOrder returns titles sorted by where their rows show, top first.
func shownOrder(t *testing.T, tt *ui.Tester, titles ...string) []string {
	t.Helper()
	out := slices.Clone(titles)
	ys := make(map[string]float32, len(titles))
	for _, title := range titles {
		ys[title] = rowBounds(t, tt, title).Y
	}
	sort.SliceStable(out, func(i, j int) bool { return ys[out[i]] < ys[out[j]] })
	return out
}

func assertShown(t *testing.T, tt *ui.Tester, want ...string) {
	t.Helper()
	if got := shownOrder(t, tt, want...); !slices.Equal(got, want) {
		t.Fatalf("rows show as %q, want %q", got, want)
	}
}

func assertNoSave(t *testing.T, be *reorderBackend) {
	t.Helper()
	if order, n := be.lastSaved(); n != 0 {
		t.Fatalf("saved order %v, want no save", order)
	}
}

func TestSidebarDragReordersFlatThreadsAndPersists(t *testing.T) {
	st, be, tt := newReorderTester(t, state.SidebarHybrid, state.GroupFlat)
	assertShown(t, tt, "Alpha task", "Bravo task", "Charlie task", "Delta task")

	dragRow(t, tt, "Delta task", "Alpha task", state.DropBefore)
	assertShown(t, tt, "Delta task", "Alpha task", "Bravo task", "Charlie task")
	dragRow(t, tt, "Alpha task", "Charlie task", state.DropAfter)
	assertShown(t, tt, "Delta task", "Bravo task", "Charlie task", "Alpha task")

	want := []string{"d", "b", "c", "a"}
	if order, n := be.lastSaved(); n != 2 || !slices.Equal(order, want) {
		t.Fatalf("saved %d times, last %v; want 2 saves ending %v", n, order, want)
	}
	if got := shell.VisibleSidebarThreadIDs(st, time.Now()); !slices.Equal(got, []string{"cap-1", "cap-2", "p", "d", "b", "c", "a"}) {
		t.Fatalf("VisibleSidebarThreadIDs = %v", got)
	}

	// A refresh brings threads back in default order, plus a new one.
	tt.MoveTo(ui.Point{X: 900, Y: 400})
	st.Threads = append([]protocol.Thread{{ID: "n", Title: "New task", Status: protocol.ThreadStatusIdle, UpdatedAt: time.Now()}}, reorderThreads()...)
	st.Touch(state.DomainThreads, state.DomainData)
	tt.Frame()
	assertShown(t, tt, "New task", "Delta task", "Bravo task", "Charlie task", "Alpha task")
}

func TestSidebarDragAcrossFlatOrProjectGroupsIsIgnored(t *testing.T) {
	_, be, tt := newReorderTester(t, state.SidebarHybrid, state.GroupFlat)
	dragRow(t, tt, "Alpha task", "Pinned plan", state.DropBefore)
	assertShown(t, tt, "Pinned plan", "Alpha task", "Bravo task")
	assertNoSave(t, be)

	st, be, tt := newReorderTester(t, state.SidebarHybrid, state.GroupProjects)
	dragRow(t, tt, "Alpha task", "Charlie task", state.DropAfter)
	assertShown(t, tt, "Alpha task", "Bravo task", "Charlie task", "Delta task")
	assertNoSave(t, be)
	if th, _ := st.FindThread("a"); th.ProjectID != "proj-1" {
		t.Fatalf("thread moved to project %q", th.ProjectID)
	}
}

func TestSidebarDragReordersWithinProject(t *testing.T) {
	st, be, tt := newReorderTester(t, state.SidebarHybrid, state.GroupProjects)
	dragRow(t, tt, "Bravo task", "Alpha task", state.DropBefore)
	assertShown(t, tt, "Bravo task", "Alpha task", "Charlie task", "Delta task")
	if order, n := be.lastSaved(); n != 1 || !slices.Equal(order, []string{"b", "a"}) {
		t.Fatalf("saved %d times, last %v; want 1 save [b a]", n, order)
	}
	// Dropping a row back onto its own slot does nothing.
	dragRow(t, tt, "Bravo task", "Alpha task", state.DropBefore)
	if _, n := be.lastSaved(); n != 1 {
		t.Fatalf("no-op drop saved; %d saves", n)
	}
	// An untouched project still follows fresh activity order from the daemon.
	tt.MoveTo(ui.Point{X: 900, Y: 400})
	refreshed := reorderThreads()
	refreshed[2], refreshed[3] = refreshed[3], refreshed[2] // Delta now newer than Charlie
	st.Threads = refreshed
	st.Touch(state.DomainThreads, state.DomainData)
	tt.Frame()
	assertShown(t, tt, "Bravo task", "Alpha task", "Delta task", "Charlie task")
}

func TestSidebarDragFilesAndPositionsAcrossFolders(t *testing.T) {
	st, _, tt := newReorderTester(t, state.SidebarHybrid, state.GroupFolders)
	assertShown(t, tt, "Alpha task", "Bravo task", "Charlie task", "Delta task")

	dragRow(t, tt, "Alpha task", "Bravo task", state.DropAfter)
	assertShown(t, tt, "Bravo task", "Alpha task", "Charlie task", "Delta task")

	// Delta is unfiled; dropping it above Charlie files it in Docs there.
	dragRow(t, tt, "Delta task", "Charlie task", state.DropBefore)
	if th, _ := st.FindThread("d"); th.FolderID != "fld-2" {
		t.Fatalf("Delta folder = %q, want fld-2", th.FolderID)
	}
	assertShown(t, tt, "Bravo task", "Alpha task", "Delta task", "Charlie task")

	// The folder header still files a thread.
	hdr, ok := tt.Find("Core UI")
	if !ok {
		t.Fatalf("folder header not found")
	}
	dragRowTo(t, tt, "Charlie task", center(hdr))
	if th, _ := st.FindThread("c"); th.FolderID != "fld-1" {
		t.Fatalf("Charlie folder = %q, want fld-1", th.FolderID)
	}

	// Dropping a Captain onto an occupied folder row does not silently file it.
	dragRow(t, tt, "Release Captain", "Alpha task", state.DropBefore)
	if capTh, _ := st.FindThread("cap-1"); capTh.FolderID != "" {
		t.Fatalf("Captain folder = %q, want empty", capTh.FolderID)
	}
}

func TestSidebarDragReordersWithinActivityBucket(t *testing.T) {
	st, be, tt := newReorderTester(t, state.SidebarModeActivity, state.GroupFlat)
	st.Threads[3].Status = protocol.ThreadStatusWorking // Delta is Working
	st.Touch(state.DomainThreads)
	tt.Frame()

	dragRow(t, tt, "Charlie task", "Alpha task", state.DropBefore)
	assertShown(t, tt, "Charlie task", "Alpha task", "Bravo task")
	if _, n := be.lastSaved(); n != 1 {
		t.Fatalf("saved %d times, want 1", n)
	}
	dragRow(t, tt, "Delta task", "Alpha task", state.DropBefore)
	if _, n := be.lastSaved(); n != 1 {
		t.Fatal("a drag from Working reordered Inbox")
	}
}

func TestSidebarDragReordersCaptainsOnly(t *testing.T) {
	_, be, tt := newReorderTester(t, state.SidebarHybrid, state.GroupFlat)
	dragRow(t, tt, "Release Captain", "Alpha task", state.DropBefore)
	dragRow(t, tt, "Alpha task", "Docs Captain", state.DropAfter)
	assertNoSave(t, be)

	dragRow(t, tt, "Docs Captain", "Release Captain", state.DropBefore)
	assertShown(t, tt, "Docs Captain", "Release Captain", "Alpha task")
	order, n := be.lastSaved()
	if n != 1 || !slices.Equal(order[:2], []string{"cap-2", "cap-1"}) {
		t.Fatalf("saved %d times, last %v; want captains reordered", n, order)
	}
}

func TestSidebarDragCancelledWithEscapeKeepsOrder(t *testing.T) {
	_, be, tt := newReorderTester(t, state.SidebarHybrid, state.GroupFlat)
	from := center(rowBounds(t, tt, "Delta task"))
	to := edgePoint(rowBounds(t, tt, "Alpha task"), state.DropBefore)
	tt.PressButton(from, 0, 1)
	tt.MoveTo(ui.Point{X: from.X + 12, Y: from.Y + 4})
	tt.MoveTo(to)
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	tt.ReleaseButton(to, 0)
	tt.Frame()
	assertShown(t, tt, "Alpha task", "Bravo task", "Charlie task", "Delta task")
	assertNoSave(t, be)
}

// A section of the Activity view has only some threads of a project. The others
// keep their places in it.
func TestSidebarDragInActivityKeepsTheRestOfTheProject(t *testing.T) {
	st, _, tt := newReorderTester(t, state.SidebarModeActivity, state.GroupProjects)
	for i := range st.Threads {
		st.Threads[i].ProjectID = "proj-1"
	}
	st.Threads = append([]protocol.Thread{{ID: "busy", Title: "Busy task", ProjectID: "proj-1", Status: protocol.ThreadStatusWorking, ActiveRunID: "run"}}, st.Threads...)
	st.Touch(state.DomainThreads)
	tt.Frame()
	dragRow(t, tt, "Bravo task", "Alpha task", state.DropBefore)
	if got := st.Preferences.SidebarThreadOrder; len(got) < 3 || !slices.Equal(got[:3], []string{"busy", "b", "a"}) {
		t.Fatalf("order = %v, want busy, b, a first", got)
	}
}

// The order can name threads that the app doesn't know now, as of a machine that
// is off. They and the other groups keep their places.
func TestSidebarDragKeepsThreadsThatAreNotKnown(t *testing.T) {
	for _, tc := range []struct {
		name         string
		grouping     state.ThreadGrouping
		drag, target string
		order, want  []string
	}{
		{"project", state.GroupProjects, "Bravo task", "Alpha task", []string{"?", "a", "??", "b", "c"}, []string{"?", "b", "a", "??", "c"}},
		{"second project", state.GroupProjects, "Delta task", "Charlie task", []string{"a", "?", "b", "c", "??", "d"}, []string{"a", "?", "b", "d", "c", "??"}},
		{"folder", state.GroupFolders, "Bravo task", "Alpha task", []string{"?", "a", "b"}, []string{"?", "b", "a"}},
		{"into a folder", state.GroupFolders, "Delta task", "Charlie task", []string{"d", "?", "c", "??"}, []string{"?", "d", "c", "??"}},
		{"flat", state.GroupFlat, "Delta task", "Alpha task", []string{"?", "a", "b", "c", "d"}, []string{"?", "d", "a", "b", "c"}},
		{"Captains", state.GroupFlat, "Docs Captain", "Release Captain", []string{"?", "cap-1", "cap-2"}, []string{"?", "cap-2", "cap-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, be, tt := newReorderTester(t, state.SidebarHybrid, tc.grouping)
			st.Preferences.SidebarThreadOrder = tc.order
			st.Touch(state.DomainThreads, state.DomainSidebar)
			tt.Frame()
			dragRow(t, tt, tc.drag, tc.target, state.DropBefore)
			if order, n := be.lastSaved(); n != 1 || !slices.Equal(order, tc.want) {
				t.Errorf("saved %d times, last %v, want %v", n, order, tc.want)
			}
		})
	}
}

// A row can be held where its group no longer has it. A drop on it counts, with
// a filter too.
func TestSidebarDragOnAHeldRowUnderAFilter(t *testing.T) {
	st, be, tt := newReorderTester(t, state.SidebarModeActivity, state.GroupFlat)
	st.Sidebar.ThreadFilter = "task"
	st.Touch(state.DomainSidebar)
	tt.Frame()
	tt.MoveTo(center(rowBounds(t, tt, "Charlie task")))
	st.Threads[0].Status = protocol.ThreadStatusWorking // Alpha
	st.Touch(state.DomainThreads)
	tt.Frame()
	assertShown(t, tt, "Alpha task", "Bravo task", "Charlie task")
	dragRow(t, tt, "Charlie task", "Alpha task", state.DropBefore)
	if saved, n := be.lastSaved(); n != 1 {
		t.Fatalf("saved %d times: %v", n, saved)
	}
	tt.MoveTo(away)
	tt.Frame()
	assertShown(t, tt, "Charlie task", "Bravo task")
}
