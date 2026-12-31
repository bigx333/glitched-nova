package mobile

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/threads"
)

// phoneThreadHub keeps threads as the hub does: it lists the archived ones
// only if asked to.
type phoneThreadHub struct {
	*mockMobileBackend
	threads []protocol.Thread
	fail    error
}

func (h *phoneThreadHub) ListThreads(_ context.Context, p protocol.ThreadListParams) (protocol.ThreadListResult, error) {
	list := slices.DeleteFunc(slices.Clone(h.threads), func(th protocol.Thread) bool { return th.Archived && !p.IncludeArchived })
	return protocol.ThreadListResult{Threads: list}, h.fail
}

func (h *phoneThreadHub) ArchiveThread(_ context.Context, id string, archived bool) error {
	for i := range h.threads {
		if h.threads[i].ID == id && h.fail == nil {
			h.threads[i].Archived = archived
		}
	}
	return h.fail
}

func (h *phoneThreadHub) GetThread(_ context.Context, id string) (protocol.Thread, error) {
	for _, th := range h.threads {
		if th.ID == id {
			return th, h.fail
		}
	}
	return protocol.Thread{}, errors.New("no such thread")
}

func (h *phoneThreadHub) DeleteThread(_ context.Context, p protocol.ThreadDeleteParams) error {
	h.threads = slices.DeleteFunc(h.threads, func(th protocol.Thread) bool { return th.ID == p.ID })
	return h.fail
}

func phoneThreads(now time.Time) []protocol.Thread {
	return []protocol.Thread{
		{ID: "t1", Code: "NOVA-1", Title: "Keep the scroll position", ProjectID: "p1", FolderID: "f1", Pinned: true, UpdatedAt: now},
		{ID: "t2", Code: "NOVA-2", Title: "Paste an image", ProjectID: "p2", Tags: []string{"tag_1"}, UnreadCount: 2, UpdatedAt: now.Add(-time.Hour)},
		{ID: "t3", Code: "NOVA-3", Title: "Rename a project", ProjectID: "p1", Settled: true, Disposition: protocol.DispositionSettled, UpdatedAt: now.Add(-2 * time.Hour)},
		{ID: "a1", Code: "NOVA-4", Title: "Put away last week", ProjectID: "p1", Archived: true, UpdatedAt: now.Add(-200 * time.Hour)},
		{ID: "a2", Code: "NOVA-5", Title: "Put away last month", Archived: true, UpdatedAt: now.Add(-900 * time.Hour)},
	}
}

func threadsPhone(t *testing.T) (*phoneThreadHub, *state.AppState, *threadsUI, *ui.Tester) {
	t.Helper()
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	hub := &phoneThreadHub{mockMobileBackend: be, threads: phoneThreads(time.Now())}
	st.Backend = hub
	st.Threads, st.Captains = hub.threads[:3:3], nil
	st.Projects = []protocol.Project{{ID: "p1", Name: "nova"}, {ID: "p2", Name: "site"}}
	st.Folders = []protocol.Folder{{ID: "f1", Name: "Release"}}
	st.Tags = []protocol.Tag{{ID: "tag_1", Name: "phone"}}
	sh := NewShell()
	sh.MachinesFetched, sh.HubsFetched = true, true
	tt := newPhoneTester(t, st, sh)
	t.Cleanup(tt.Close)
	sh.openPage(threadsPage, "")
	advanceFrames(tt, 300*time.Millisecond)
	return hub, st, perHub(sh, newThreadsUI), tt
}

func (h *phoneThreadHub) MarkThreadRead(context.Context, string, bool) error { return h.fail }

func showView(m *threadsUI, tt *ui.Tester, v threads.View) {
	m.ViewTab.Set(v)
	advanceFrames(tt, 300*time.Millisecond)
}

func TestPhoneThreadsViewsFiltersAndGroups(t *testing.T) {
	_, _, m, tt := threadsPhone(t)
	wantTexts(t, tt, "3 threads", "Paste an image", "Rename a project")
	wantNoTexts(t, tt, "Put away last week")
	press(t, tt, "Show Pinned")
	wantTexts(t, tt, "1 thread", "Keep the scroll position")
	wantNoTexts(t, tt, "Paste an image")
	press(t, tt, "Show Active")
	wantNoTexts(t, tt, "Rename a project")

	showView(m, tt, threads.ViewArchived)
	press(t, tt, "Show Archived") // its chip has come into view
	showView(m, tt, threads.ViewAll)
	press(t, tt, "Filter")
	press(t, tt, "Tag")
	press(t, tt, "phone")
	wantTexts(t, tt, "Filter threads", "Clear filters") // back on the first page
	m.sheet.Set(false)
	advanceFrames(tt, time.Second)
	wantTexts(t, tt, "1 thread", "Filter · 1", "Paste an image")
	press(t, tt, "Filter · 1")
	press(t, tt, "Clear filters")
	wantTexts(t, tt, "3 threads")

	press(t, tt, "Filter")
	press(t, tt, "Group by")
	press(t, tt, "Projects")
	m.sheet.Set(false)
	advanceFrames(tt, time.Second)
	wantTexts(t, tt, "nova", "site")

	m.Search.Set("nova-2")
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "1 thread", "Paste an image")
	m.Search.Set("zebra")
	advanceFrames(tt, 300*time.Millisecond)
	press(t, tt, "Clear filters")
	wantTexts(t, tt, "3 threads")
}

// What the phone archived is found again and comes back, one at a time or
// several at once.
func TestPhoneArchivedThreadsComeBack(t *testing.T) {
	hub, st, m, tt := threadsPhone(t)
	showView(m, tt, threads.ViewArchived)
	wantTexts(t, tt, "Put away last week", "Put away last month")
	press(t, tt, "Unarchive Put away last week")
	wantTexts(t, tt, "1 thread")
	press(t, tt, "Select")
	press(t, tt, "Select all")
	press(t, tt, "Unarchive selected")
	wantTexts(t, tt, "No archived threads")
	if slices.ContainsFunc(hub.threads, func(th protocol.Thread) bool { return th.Archived }) {
		t.Errorf("still archived on the hub: %+v", hub.threads)
	}

	st.Archived = state.ArchivedThreads{}
	hub.fail = errors.New("the hub said no")
	st.LoadArchivedThreads()
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "Couldn't load the archived threads", "the hub said no")
	hub.fail, hub.threads[0].Archived = nil, true
	st.Threads = slices.Clone(hub.threads[1:]) // as the hub's list has them
	press(t, tt, "Try again")
	wantTexts(t, tt, "Keep the scroll position")
}

func TestPhoneThreadsBulkActions(t *testing.T) {
	hub, st, m, tt := threadsPhone(t)
	find := func(id string) protocol.Thread {
		th, _ := st.FindThread(id)
		return *th
	}
	pick := func(ids ...string) {
		press(t, tt, "Select")
		for _, id := range ids {
			m.Selected.Add(id)
		}
		advanceFrames(tt, 300*time.Millisecond)
		wantTexts(t, tt, fmt.Sprint(len(ids), " selected"))
	}
	pick("t2")
	press(t, tt, "More for selected")
	press(t, tt, "Mark read")
	if find("t2").UnreadCount != 0 || m.selecting.Peek() {
		t.Errorf("read: %+v, still selecting %v", find("t2"), m.selecting.Peek())
	}
	pick("t1", "t2")
	press(t, tt, "More for selected")
	press(t, tt, "Move to folder")
	press(t, tt, "Release")
	if find("t2").FolderID != "f1" {
		t.Errorf("folder: %+v", find("t2"))
	}
	pick("t1")
	press(t, tt, "More for selected")
	press(t, tt, "Add tag")
	press(t, tt, "phone")
	if !slices.Equal(find("t1").Tags, []string{"tag_1"}) {
		t.Errorf("tag: %+v", find("t1"))
	}
	pick("t1", "t2")
	press(t, tt, "Archive selected")
	wantTexts(t, tt, "Archived 4")
	pick("t3")
	press(t, tt, "More for selected")
	press(t, tt, "Delete…")
	press(t, tt, "Delete")
	if slices.ContainsFunc(hub.threads, func(th protocol.Thread) bool { return th.ID == "t3" }) {
		t.Error("not deleted")
	}
	wantTexts(t, tt, "No threads yet")
	st.NoteCrewRead("t1", state.CrewRead{Children: []protocol.Thread{{ID: "t3"}}})
	if _, ok := st.KnownThread("t3"); ok {
		t.Error("a late answer brings the deleted thread back")
	}
}

// Holding an archived row starts the selection with it; a tap opens it with
// its title.
func TestPhoneArchivedRow(t *testing.T) {
	_, _, m, tt := threadsPhone(t)
	showView(m, tt, threads.ViewArchived)
	r, ok := tt.Find("Put away last week")
	if !ok {
		t.Fatal("no row")
	}
	at := ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2}
	tt.FingerDown(at)
	advanceFrames(tt, time.Second)
	tt.FingerUp(at)
	advanceFrames(tt, 300*time.Millisecond)
	if !m.selecting.Peek() || !m.Selected.PeekHas("a1") {
		t.Errorf("selecting %v, a1 selected %v", m.selecting.Peek(), m.Selected.PeekHas("a1"))
	}
	press(t, tt, "Done")
	tapRect(tt, r)
	advanceFrames(tt, time.Second)
	wantTexts(t, tt, "Put away last week")
	wantNoTexts(t, tt, "Put away last month")
}

// Only the rows on the screen are built.
func TestPhoneThreadsBuildsVisibleRows(t *testing.T) {
	_, st, _, tt := threadsPhone(t)
	var many []protocol.Thread
	for i := range 3000 {
		many = append(many, protocol.Thread{ID: fmt.Sprint("m", i), Title: fmt.Sprintf("Thread number %d", i), UpdatedAt: time.Now()})
	}
	st.Threads = many
	st.Touch(state.DomainThreads)
	advanceFrames(tt, 100*time.Millisecond)
	built := 0
	for i := range many {
		if tt.HasText(many[i].Title) {
			built++
		}
	}
	if built == 0 || built > 40 {
		t.Errorf("%d rows built", built)
	}
}

// The sheet acts on the threads it was opened for, and closes when the
// selection becomes another.
func TestPhoneThreadsSheetFollowsTheSelection(t *testing.T) {
	hub, st, m, tt := threadsPhone(t)
	for name, change := range map[string]func(){
		"a hidden one comes back": func() {
			st.UpdateThreadCopies("t3", func(th *protocol.Thread) { th.Title = "Paste a project" })
		},
		"it goes": func() {
			st.UpdateThreadCopies("t2", func(th *protocol.Thread) { th.Title = "Another" })
		},
	} {
		st.Threads = phoneThreads(time.Now())[:3]
		m.Search.Set("paste")
		m.selecting.Set(true)
		m.Selected.Clear()
		m.Selected.Add("t2")
		m.Selected.Add("t3")
		st.Touch(state.DomainThreads)
		advanceFrames(tt, 300*time.Millisecond)
		press(t, tt, "More for selected")
		wantTexts(t, tt, "1 thread", "Delete…")
		change()
		st.Touch(state.DomainThreads)
		advanceFrames(tt, time.Second)
		if m.sheet.Peek() || tt.HasText("Delete…") {
			t.Errorf("%s: the sheet stays open", name)
		}
	}

	// Another order is the same selection.
	st.Threads = phoneThreads(time.Now())[:3]
	m.Search.Set("")
	m.selecting.Set(true)
	m.Selected.Add("t1")
	m.Selected.Add("t2")
	st.Touch(state.DomainThreads)
	advanceFrames(tt, 300*time.Millisecond)
	press(t, tt, "More for selected")
	press(t, tt, "Move to folder")
	st.Threads = []protocol.Thread{st.Threads[1], st.Threads[0], st.Threads[2]}
	st.Touch(state.DomainThreads)
	advanceFrames(tt, time.Second)
	if !m.sheet.Peek() {
		t.Error("the picker closes as the threads change places")
	}
	if len(hub.threads) != 5 {
		t.Error("something was deleted")
	}
}

func TestPhoneThreadsSheetFollowsTheHub(t *testing.T) {
	_, st, m, tt := threadsPhone(t)
	st.Folders = append(st.Folders, protocol.Folder{ID: "f2", Name: "Later"})
	press(t, tt, "Select")
	m.Selected.Add("t2")
	advanceFrames(tt, 300*time.Millisecond)
	press(t, tt, "More for selected")
	press(t, tt, "Move to folder")
	wantTexts(t, tt, "Release", "Later")
	st.Folders = []protocol.Folder{{ID: "f1", Name: "Shipped"}}
	st.Touch(state.DomainData)
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "Shipped")
	wantNoTexts(t, tt, "Release", "Later")

	// Tapped before the row went.
	for _, r := range m.page.Peek().rows() {
		if r.title == "Shipped" {
			st.Folders = nil
			r.do()
		}
	}
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "The folder is gone")
	if th, _ := st.FindThread("t2"); th.FolderID != "" {
		t.Errorf("moved to %q", th.FolderID)
	}
}

func TestGroupRowCutsALongValue(t *testing.T) {
	tt := ui.NewTester(func() {
		Group(func() {
			GroupRow("row", GroupRowSpec{Leading: func() { IconTile("folder", nil) }, Title: "Provider", Value: "/home/user/a/very/long/path/to/some/project/folder", Chevron: true})
		})
	}, 288, 100)
	defer tt.Close()
	tt.Frame()
	title, ok1 := tt.Find("Provider")
	arrow, ok2 := tt.Find("chevron.right")
	if !ok1 || !ok2 {
		t.Fatalf("texts=%q", tt.Texts())
	}
	if title.W < 60 || arrow.X+arrow.W > 288-ScreenMargin+1 {
		t.Errorf("title %+v, chevron %+v", title, arrow)
	}
}

func TestPhoneThreadsRowsSayWhatTheDesktopsDo(t *testing.T) {
	_, st, _, tt := threadsPhone(t)
	st.Tags = append(st.Tags, protocol.Tag{ID: "tag_2", Name: "later"}, protocol.Tag{ID: "tag_3", Name: "third"}, protocol.Tag{ID: "tag_4", Name: "fourth"})
	st.UpdateThreadCopies("t1", func(th *protocol.Thread) {
		th.ModelID, th.Tags = "opus-9", []string{"tag_1", "tag_2", "tag_3", "tag_4"}
	})
	st.Touch(state.DomainThreads)
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "NOVA-1 · opus-9 · Release", "phone", "later", "+2", "NOVA-3")
	wantNoTexts(t, tt, "tag_") // no ID, in sight or in a label
	if !tt.HasText("Keep the scroll position, nova, Remote hub · Prod VPS, Pinned, NOVA-1 · opus-9 · Release, tagged phone, later, third, fourth") {
		t.Errorf("no such label in %q", tt.Texts())
	}

	// On a narrow phone a long folder is cut, not the model.
	tt.Resize(320, 844)
	st.Folders[0].Name = "Things for later that nobody has looked at yet, and then some more of them"
	st.Tags[0].Name = "handset"
	st.Touch(state.DomainData)
	advanceFrames(tt, 300*time.Millisecond)
	details := findRect(t, tt, "NOVA-1 · opus-9 · "+st.Folders[0].Name)
	one := findRect(t, tt, "NOVA-3")
	wantTexts(t, tt, "handset")
	if details.H < 1.5*one.H || details.H > 2.5*one.H || details.X+details.W > 320 {
		t.Errorf("details %+v, one line %+v", details, one)
	}

	// A folder that isn't listed has no name to show.
	id := st.Folders[0].ID
	st.Folders = nil
	st.Touch(state.DomainData)
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "NOVA-1 · opus-9, tagged")
	wantNoTexts(t, tt, "opus-9 · ", id)
}

func TestInboxSearchFindsTheBranch(t *testing.T) {
	st := state.NewAppState(nil)
	th := protocol.Thread{ID: "t1", Title: "Paste an image", Branch: "Fix/Clipboard"}
	if !threadMatchesQuery(st, th, "clipboard") || threadMatchesQuery(st, th, "keyboard") {
		t.Error("the branch isn't searched")
	}
}

func TestCaptainRowCountsWorkingCrew(t *testing.T) {
	st := state.NewAppState(nil)
	captain := protocol.Thread{ID: "c", Kind: protocol.ThreadKindCaptain, CaptainMeta: &protocol.CaptainMeta{CrewIDs: []string{"a", "b", "far"}, Description: "Ships it"}}
	st.Threads = []protocol.Thread{{ID: "a", CaptainID: "c", Status: protocol.ThreadStatusWorking}, {ID: "b", CaptainID: "c", Status: protocol.ThreadStatusIdle}}
	// Nova has nothing of the third yet, so no list can show it.
	if got := captainItem(st, captain, st.CrewGrouper()).meta; got != "2 crew · 1 working · Ships it" {
		t.Errorf("got %q", got)
	}
}
