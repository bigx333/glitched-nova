package panes_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
)

// archiveBackend serves a Captain's archived crew through thread.list.
type archiveBackend struct {
	state.BaseBackend
	archived []protocol.Thread
	fail     atomic.Bool
	lists    atomic.Int32
}

func (b *archiveBackend) Call(_ context.Context, method string, params, result any) error {
	if method != protocol.MethodThreadList {
		return nil
	}
	b.lists.Add(1)
	if b.fail.Load() {
		return state.ErrBackendUnavailable
	}
	if p := params.(protocol.ThreadListParams); p.CaptainID != "thr_cap" || !p.IncludeArchived || !p.IncludeSubagent || p.HostID != "" {
		return fmt.Errorf("unexpected params %+v", p)
	}
	result.(*protocol.ThreadListResult).Threads = slices.Clone(b.archived)
	return nil
}

type crewList struct {
	t       *testing.T
	st      *state.AppState
	tid     string
	be      *archiveBackend
	mgr     *panes.Manager
	tt      *ui.Tester
	crew    []protocol.Thread
	visible *ui.Signal[bool]
}

func crewMember(id string, status protocol.ThreadStatus, minutesAgo int) protocol.Thread {
	at := time.Unix(1_000_000, 0).Add(-time.Duration(minutesAgo) * time.Minute)
	return protocol.Thread{ID: id, Title: id, CaptainID: "thr_cap", Kind: protocol.ThreadKindSubagent, Status: status, LastMessageAt: &at, UpdatedAt: at}
}

func openCrewList(t *testing.T, width float32, be *archiveBackend, crew ...protocol.Thread) *crewList {
	t.Helper()
	st, tid := crewCaptainState(be)
	st.Threads[0].CaptainMeta.CrewIDs = nil
	st.Captains = []protocol.Thread{st.Threads[0]}
	l := &crewList{t: t, st: st, tid: tid, be: be, mgr: panes.NewManager(), crew: crew, visible: ui.NewSignal(true)}
	l.sync()
	pane := crewView(l.mgr, st, tid)
	l.tt = ui.NewTester(func() { ui.Show(l.visible.Get, pane) }, width, 2600)
	t.Cleanup(func() { l.tt.Close(); l.mgr.Close() })
	l.settle()
	return l
}

// sync is what the roster sync does when a thread changes.
func (l *crewList) sync() {
	l.st.ApplyCaptainRosters(l.st.Captains, map[string][]protocol.Thread{l.tid: slices.Clone(l.crew)}, l.st.NextRosterGen(), l.st.RequestsSeq())
}

func (l *crewList) settle() {
	for range 5 {
		l.tt.Frame()
		time.Sleep(4 * time.Millisecond)
	}
	l.tt.Frame()
}

func (l *crewList) set(id string, change func(*protocol.Thread)) {
	i := slices.IndexFunc(l.crew, func(t protocol.Thread) bool { return t.ID == id })
	change(&l.crew[i])
	l.sync()
	l.tt.Frame()
}

func (l *crewList) click(label string) {
	l.t.Helper()
	if err := l.tt.Click(label); err != nil {
		l.t.Fatalf("click %q: %v; texts=%q", label, err, l.tt.Texts())
	}
	l.tt.MoveTo(ui.Point{})
	l.settle()
}

// rows returns the titles shown, top to bottom.
func (l *crewList) rows() string {
	type row struct {
		id string
		y  float32
	}
	var rows []row
	seen := map[string]bool{}
	for _, t := range slices.Concat(l.crew, l.be.archived) {
		if r, ok := l.tt.Find(t.ID); ok && !seen[t.ID] && l.tt.HasExactText(t.ID) {
			seen[t.ID] = true
			rows = append(rows, row{t.ID, r.Y})
		}
	}
	slices.SortFunc(rows, func(a, b row) int { return int(a.y - b.y) })
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = r.id
	}
	return strings.Join(ids, " ")
}

func (l *crewList) wantRows(when, want string) {
	l.t.Helper()
	if got := l.rows(); got != want {
		l.t.Errorf("%s:\n got %s\nwant %s", when, got, want)
	}
}

func (l *crewList) wantTexts(want ...string) {
	l.t.Helper()
	for _, w := range want {
		if !l.tt.HasExactText(w) {
			l.t.Errorf("missing %q; texts=%q", w, l.tt.Texts())
		}
	}
}

const (
	idle    = protocol.ThreadStatusIdle
	working = protocol.ThreadStatusWorking
	waiting = protocol.ThreadStatusWaiting
)

func settled(t protocol.Thread) protocol.Thread {
	t.Disposition, t.Settled = protocol.DispositionSettled, true
	return t
}

func archived(t protocol.Thread) protocol.Thread {
	t.Archived = true
	return t
}

func mixedCrew() []protocol.Thread {
	return []protocol.Thread{
		crewMember("i-old", idle, 50), crewMember("w-old", working, 40), settled(crewMember("d-new", idle, 1)),
		crewMember("i-new", idle, 5), crewMember("w-new", working, 2), crewMember("needs", waiting, 90),
	}
}

func TestCrewListGroupsCountsAndOrder(t *testing.T) {
	be := &archiveBackend{archived: []protocol.Thread{archived(crewMember("a-1", idle, 3)), crewMember("i-old", idle, 50)}}
	l := openCrewList(t, 720, be, mixedCrew()...)

	// It opens on those at work, with those that need the user on top. These
	// count as idle, and archived ones not at all.
	l.wantTexts("6", "Working 2", "Idle 3", "Done 1")
	if l.tt.HasText("All 6") {
		t.Error("the filter still offers all")
	}
	l.wantRows("opened", "needs w-new w-old")

	// Crew that need the user stay, whatever the filter.
	l.click("Idle 3")
	l.wantRows("idle", "needs i-new i-old")
	l.click("Done 1")
	l.wantRows("done", "needs d-new a-1")
	l.wantTexts("done", "Archived", "archived")
	l.click("Working 2")
	l.wantRows("working again", "needs w-new w-old")

	// Only a change of membership fetches archived crew again.
	n := be.lists.Load()
	for i := range 20 {
		l.set("w-old", func(t *protocol.Thread) { t.UpdatedAt = t.UpdatedAt.Add(time.Duration(i) * time.Second) })
	}
	l.settle()
	if got := be.lists.Load(); got != n {
		t.Errorf("updates fetched archived crew %d more times", got-n)
	}
	be.archived = append(be.archived, archived(l.crew[0]))
	l.crew = l.crew[1:]
	l.sync()
	l.settle()
	if got := be.lists.Load(); got != n+1 {
		t.Errorf("archiving a member fetched archived crew %d times, want once", got-n)
	}
	l.wantTexts("5", "Idle 2", "Done 1")
	l.click("Done 1")
	l.wantRows("archived", "needs d-new a-1 i-old")

	// One added and archived while the card was away is found on return.
	l.visible.Set(false)
	l.settle()
	be.archived = append(be.archived, archived(crewMember("a-2", idle, 4)))
	l.visible.Set(true)
	l.settle()
	l.wantTexts("5", "Done 1")
	l.wantRows("archived meanwhile", "needs d-new a-2 a-1 i-old")
}

// Crew whose run completed are done without anybody settling them.
func TestCrewListOpensOnWhatIsUseful(t *testing.T) {
	finished := func(id string, minutes int) protocol.Thread {
		th := crewMember(id, idle, minutes)
		th.LastRunStatus = protocol.RunStatusCompleted
		return th
	}
	crew := []protocol.Thread{finished("f-old", 9), finished("f-new", 3), crewMember("i-1", idle, 1), crewMember("i-2", idle, 2), crewMember("i-3", idle, 4), crewMember("w-1", working, 5)}
	l := openCrewList(t, 720, &archiveBackend{}, crew...)
	l.wantRows("somebody works", "w-1")
	l.wantTexts("Working 1", "Idle 3", "Done 2")
	l.set("w-1", func(t *protocol.Thread) { t.Status, t.LastRunStatus = idle, protocol.RunStatusCompleted })
	l.settle()
	l.wantRows("the last one finished", "f-new w-1 f-old")
	if !l.tt.Checked("Done 3") {
		t.Error("the filter doesn't say what it shows")
	}
	// It stays there, and goes back when it is opened again.
	l.set("i-1", func(t *protocol.Thread) { t.Status = working })
	l.settle()
	l.wantRows("one starts", "f-new w-1 f-old")
	l.visible.Set(false)
	l.settle()
	l.visible.Set(true)
	l.settle()
	l.wantRows("opened again", "i-1")
	// What the user chose stays.
	l.click("Idle 2")
	l.visible.Set(false)
	l.settle()
	l.visible.Set(true)
	l.settle()
	l.wantRows("chosen", "i-2 i-3")
	// Somebody that needs the user is reason enough to stay on Working.
	l = openCrewList(t, 720, &archiveBackend{}, append(crew[:2:2], settled(crewMember("d-1", idle, 1)), settled(crewMember("d-2", idle, 1)), settled(crewMember("d-3", idle, 1)), crewMember("needs", waiting, 9))...)
	l.wantRows("needs you", "needs")
}


func TestCrewListKeepsStillWhileRead(t *testing.T) {
	l := openCrewList(t, 720, &archiveBackend{}, mixedCrew()...)
	l.wantRows("start", "needs w-new w-old")

	// Activity alone moves nothing.
	l.set("w-old", func(t *protocol.Thread) { now := t.LastMessageAt.Add(24 * time.Hour); t.LastMessageAt = &now })
	l.wantRows("after a message", "needs w-new w-old")

	// Under the pointer rows hold their place, though they still update.
	if err := l.tt.Hover("w-new"); err != nil {
		t.Fatal(err)
	}
	l.settle()
	l.set("w-new", func(t *protocol.Thread) { t.Status = idle })
	l.set("i-old", func(t *protocol.Thread) { t.Status = working })
	l.wantRows("hovered", "needs w-new w-old")
	l.wantTexts("Working 2", "Idle 3")

	// So does one that leaves the crew.
	l.crew = slices.DeleteFunc(l.crew, func(t protocol.Thread) bool { return t.ID == "w-old" })
	l.sync()
	l.tt.Frame()
	if !l.tt.HasExactText("w-old") || !l.tt.HasExactText("5") {
		t.Errorf("a row under the pointer left with its crew; texts=%q", l.tt.Texts())
	}

	l.tt.MoveTo(ui.Point{})
	l.settle()
	l.wantRows("pointer gone", "needs i-old")
}

// An archived crew thread is not in the cache. Its pane must not show, or send
// to, another child of the Captain instead.
func TestArchivedCrewPaneShowsNoOtherThread(t *testing.T) {
	st, tid := crewCaptainState(&archiveBackend{})
	st.Threads = append(st.Threads, protocol.Thread{ID: "thr_other", ParentThreadID: tid, Title: "Other child"})
	mgr := panes.NewManager()
	defer mgr.Close()
	tt := ui.NewTester(func() {
		mgr.RenderPane(st, tid, state.PaneTab{ID: "tab-a", Kind: state.PaneTask, Title: "Archived one", ResourceID: "a-1"}, "side", true)
	}, 720, 600)
	defer tt.Close()
	if tt.HasText("Other child") || !tt.HasText("Archived one") {
		t.Errorf("another thread opened; texts=%q", tt.Texts())
	}
}

// Crew that is brought back leaves the list when the hub's threads change, also
// where no list of threads names it.
func TestArchivedCrewBroughtBackLeavesTheList(t *testing.T) {
	gone := crewMember("a-1", idle, 5)
	gone.Archived = true
	l := openCrewList(t, 720, &archiveBackend{archived: []protocol.Thread{gone}}, crewMember("c-1", idle, 1))
	l.click("Done 0")
	l.wantRows("archived", "a-1")
	asked := l.be.lists.Load()
	l.be.archived = nil
	l.st.ShowThreads(l.st.Threads)
	l.st.Touch(state.DomainThreads)
	l.settle()
	if l.tt.HasExactText("a-1") || l.be.lists.Load() != asked+1 {
		t.Errorf("still listed after %d requests; texts=%q", l.be.lists.Load()-asked, l.tt.Texts())
	}
}

func TestCrewListPaging(t *testing.T) {
	var crew []protocol.Thread
	for i := range 40 {
		crew = append(crew, crewMember(fmt.Sprintf("c%02d", i), idle, i))
	}
	l := openCrewList(t, 720, &archiveBackend{}, crew...)
	count := func(want int) {
		t.Helper()
		if got := len(strings.Fields(l.rows())); got != want {
			t.Errorf("%d rows, want %d", got, want)
		}
	}
	count(8) // Nobody works, so it opens on the idle ones.
	l.click("Working 0")
	count(0)
	l.wantTexts("No working crew.")
	l.click("Idle 40")
	count(8)
	l.wantTexts("Show more (32 left)")

	// One that needs the user comes to the top from any page.
	l.set("c35", func(t *protocol.Thread) { t.NeedsAttention = true })
	l.wantRows("needs you", "c35 c00 c01 c02 c03 c04 c05 c06")
	l.wantTexts("needs you")
	// Under the pointer it joins at the end, so nothing moves.
	if err := l.tt.Hover("c03"); err != nil {
		t.Fatal(err)
	}
	l.settle()
	l.set("c30", func(t *protocol.Thread) { t.NeedsAttention = true })
	l.wantRows("needs you, hovered", "c35 c00 c01 c02 c03 c04 c05 c06 c30")
	l.tt.MoveTo(ui.Point{})
	l.settle()

	l.click("Show more (32 left)")
	count(28)
	l.wantTexts("Show more (12 left)", "Show less")
	l.click("Show more (12 left)")
	count(40)
	if l.tt.HasText("Show more") {
		t.Error("nothing is left to show")
	}

	// The page and the filter outlast updates and leaving the pane.
	l.set("c01", func(t *protocol.Thread) { t.Title = "c01" })
	l.visible.Set(false)
	l.settle()
	l.visible.Set(true)
	l.settle()
	count(40)
	if !l.tt.Checked("Idle 40") {
		t.Error("the filter was lost")
	}
	l.click("Show less")
	count(8)

	// Nor does "Show less" appear under the pointer. Eight working crew and the
	// two that need the user are as many as go without it.
	for i := range 8 {
		l.crew[i].Status = working
	}
	l.sync()
	l.settle()
	l.click("Show more (24 left)")
	l.click("Working 8")
	count(10)
	if err := l.tt.Hover("c03"); err != nil {
		t.Fatal(err)
	}
	l.settle()
	l.set("c20", func(t *protocol.Thread) { t.NeedsAttention = true })
	if !l.tt.HasExactText("c20") || l.tt.HasText("Show less") {
		t.Errorf("paging changed under the pointer; texts=%q", l.tt.Texts())
	}
}

func TestCrewListShortAndEmpty(t *testing.T) {
	l := openCrewList(t, 720, &archiveBackend{}, crewMember("one", working, 1), crewMember("two", idle, 2))
	if l.tt.HasText("Idle 1") || l.tt.HasText("Show more") {
		t.Errorf("a very short list needs no controls; texts=%q", l.tt.Texts())
	}
	l.wantRows("without a filter", "one two")
	l.wantTexts("1 working")
	// The filter does not push rows down under the pointer. Once there it stays.
	if err := l.tt.Hover("two"); err != nil {
		t.Fatal(err)
	}
	l.settle()
	l.crew = append(l.crew, mixedCrew()...)
	l.sync()
	l.tt.Frame()
	if l.tt.HasText("Idle 4") || l.tt.HasText("Show more") {
		t.Error("the filter or paging came while the pointer was over the rows")
	}
	l.tt.MoveTo(ui.Point{})
	l.settle()
	l.click("Idle 4")
	l.crew = l.crew[:2]
	l.sync()
	l.visible.Set(false)
	l.settle()
	l.visible.Set(true)
	l.settle()
	l.wantRows("filter kept", "two")
	l.crew = nil
	l.sync()
	l.settle()
	l.click("Working 0")
	l.wantTexts("No working crew.")
	// However short the list, the filter leads to archived crew.
	l = openCrewList(t, 720, &archiveBackend{archived: []protocol.Thread{archived(crewMember("a-1", idle, 3))}})
	l.wantTexts("0", "Archived")
	l.wantRows("archived only", "a-1")

	var crew []protocol.Thread
	for i := range 10 {
		crew = append(crew, crewMember(fmt.Sprintf("c%d", i), idle, i))
	}
	be := &archiveBackend{}
	be.fail.Store(true)
	l = openCrewList(t, 720, be, crew...)
	if l.tt.HasText("Show more") || len(strings.Fields(l.rows())) != 10 {
		t.Errorf("ten rows need no paging; texts=%q", l.tt.Texts())
	}
	l.click("Done 0")
	if !l.tt.HasText("Couldn't load archived crew") {
		t.Errorf("a failed fetch is not shown; texts=%q", l.tt.Texts())
	}
	be.fail.Store(false)
	be.archived = []protocol.Thread{archived(crewMember("a-1", idle, 3))}
	l.click("Retry")
	l.wantRows("after a retry", "a-1")

	// One that needs the user stays in sight, and then nothing says there is none.
	l = openCrewList(t, 720, &archiveBackend{}, crew...)
	l.click("Done 0")
	l.wantTexts("No done crew.")
	l.set("c3", func(t *protocol.Thread) { t.NeedsAttention = true })
	l.wantRows("needs you in an empty group", "c3")
	if l.tt.HasText("No done crew.") {
		t.Error("the row above it is there")
	}
}

func TestCrewListKeyboardAndNames(t *testing.T) {
	var crew []protocol.Thread
	for i := range 20 {
		crew = append(crew, crewMember(fmt.Sprintf("c%02d", i), idle, i))
	}
	crew[0].Status = working
	l := openCrewList(t, 720, &archiveBackend{}, crew...)
	if _, ok := l.tt.AccessNamed("Filter crew"); !ok {
		t.Error("the filter has no name")
	}
	if err := l.tt.Focus("Working 1"); err != nil {
		t.Fatal(err)
	}
	l.tt.Key(0, ui.KeyRight)
	l.settle()
	if !l.tt.Checked("Idle 19") {
		t.Fatal("the arrows do not choose a filter")
	}
	// A count that changes keeps the focus, so the arrows go on working.
	l.set("c01", func(t *protocol.Thread) { t.Status = working })
	l.settle()
	l.tt.Key(0, ui.KeyRight)
	l.settle()
	if !l.tt.Checked("Done 0") {
		t.Errorf("the filter lost the focus when a count changed")
	}
	l.tt.Key(0, ui.KeyLeft)
	l.settle()
	if err := l.tt.Focus("Show more (10 left)"); err != nil {
		t.Fatal(err)
	}
	l.tt.Key(0, ui.KeyEnter)
	l.settle()
	if got := len(strings.Fields(l.rows())); got != 18 {
		t.Errorf("Enter on Show more: %d rows, want 18", got)
	}
}

func TestCrewListNarrow(t *testing.T) {
	const width = 280
	for _, n := range []int{20, 99, 120} {
		var crew []protocol.Thread
		for i := range n {
			crew = append(crew, crewMember(fmt.Sprintf("c%03d", i), idle, i))
		}
		l := openCrewList(t, width, &archiveBackend{}, crew...)
		labels := []string{"Working 0", fmt.Sprintf("Idle %d", n), "Done 0"}
		l.click(labels[1])
		for _, dark := range []bool{true, false} {
			l.tt.SetDark(dark)
			l.settle()
			right := float32(0)
			for _, label := range labels {
				r, ok := l.tt.Find(label)
				if !ok {
					t.Fatalf("missing %q; texts=%q", label, l.tt.Texts())
				}
				// With three digits the filter scrolls instead.
				if r.X < right || n < 100 && r.X+r.W > width {
					t.Errorf("%q overlaps or clips: %+v after %v", label, r, right)
				}
				right = r.X + r.W
			}
			more := fmt.Sprintf("Show more (%d left)", n-8)
			if r, ok := l.tt.Find(more); !ok || r.X < 0 || r.X+r.W > width {
				t.Errorf("%q clips: %+v", more, r)
			}
		}
		if err := l.tt.Focus(labels[0]); err != nil {
			t.Fatal(err)
		}
		for range len(labels) - 1 {
			l.tt.Key(0, ui.KeyRight)
			l.settle()
		}
		if r, _ := l.tt.Find("Done 0"); !l.tt.Checked("Done 0") || r.X+r.W > width {
			t.Errorf("%d crew: the arrows do not bring the last filter into view: %+v", n, r)
		}
	}
}

// A hundred crew cost no more rows than a page, and updates that change
// nothing shown rebuild nothing.
func TestCrewListWithAHundredCrew(t *testing.T) {
	var crew []protocol.Thread
	for i := range 100 {
		crew = append(crew, crewMember(fmt.Sprintf("c%03d", i), working, i))
	}
	l := openCrewList(t, 720, &archiveBackend{}, crew...)
	if got := len(strings.Fields(l.rows())); got != 8 {
		t.Fatalf("%d rows, want 8", got)
	}
	crewSites := func() int {
		n := 0
		for _, r := range l.tt.Remakes() {
			if strings.Contains(r.At, "overview_crew.go") {
				n++
			}
		}
		return n
	}
	before := crewSites()
	for i := range 50 {
		l.set(fmt.Sprintf("c%03d", i), func(t *protocol.Thread) {
			now := t.LastMessageAt.Add(time.Hour)
			t.LastMessageAt, t.UpdatedAt = &now, now
		})
	}
	if n := crewSites() - before; n != 0 {
		t.Errorf("50 updates rebuilt parts of the crew list %d times", n)
	}
	l.set("c001", func(t *protocol.Thread) { t.Title = "renamed" })
	if !l.tt.HasExactText("renamed") {
		t.Error("a shown row no longer updates")
	}
}
