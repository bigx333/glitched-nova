package mobile

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func menuPhone(t *testing.T) (*mockMobileBackend, *state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	sh := NewShell()
	sh.MessagesLoaded["th-1"] = true
	tt := newPhoneTester(st, sh)
	tt.Resize(320, 640)
	tt.Frame()
	return be, st, sh, tt
}

func press(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	if err := tt.Click(label); err != nil {
		t.Fatalf("%v; texts=%q", err, tt.Texts())
	}
	advanceFrames(tt, time.Second)
}

func menuKeys(rows []threadMenuRow) string {
	var keys []string
	for _, r := range rows {
		keys = append(keys, r.key)
	}
	return strings.Join(keys, " ")
}

// Each kind of thread offers what its menu on the desktop does.
func TestThreadMenuEntries(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	th := st.Threads[0]
	captain := st.Captains[0]
	with := func(th protocol.Thread, change func(*protocol.Thread)) protocol.Thread {
		change(&th)
		return th
	}
	for name, c := range map[string]struct {
		th   protocol.Thread
		want string
	}{
		"idle":    {th, "rename pin copy snooze settle project host archive"},
		"working": {with(th, func(t *protocol.Thread) { t.Status = protocol.ThreadStatusWorking }), "stop rename pin copy snooze settle project host archive"},
		"settled": {with(th, func(t *protocol.Thread) { t.Settled = true }), "rename pin copy snooze reopen project host archive"},
		"captain": {captain, "stop rename copy demote archive delete"},
		"failed captain": {with(captain, func(t *protocol.Thread) { t.Status = protocol.ThreadStatusError }),
			"retry rename copy demote archive delete"},
	} {
		st.UpsertThread(c.th)
		if got := menuKeys(threadMenuRows(st, NewShell(), c.th)); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// Holding a row opens the menu, not the thread, in the Inbox and in Agents.
func TestHoldingARowOpensTheThreadMenu(t *testing.T) {
	_, _, sh, tt := menuPhone(t)
	for tab, title := range map[int]string{TabInbox: "Deploy mobile shell", TabAgents: "Release Captain"} {
		sh.ActiveTab = tab
		sh.Sync()
		advanceFrames(tt, time.Second)
		holdByLabel(t, tt, title)
		if pg := sh.threadMenu.page.Peek(); !sh.threadMenu.open.Peek() || pg.title != title {
			t.Fatalf("tab %d: no menu for %q", tab, title)
		}
		if sh.ActiveThreadID != "" {
			t.Fatal("holding the row opened the thread")
		}
		sh.threadMenu.open.Set(false)
		advanceFrames(tt, time.Second)
	}
}

func TestThreadMenuRenames(t *testing.T) {
	be, st, sh, tt := menuPhone(t)
	sh.openThread(st, "th-1")
	advanceFrames(tt, time.Second)
	press(t, tt, "Thread menu")
	press(t, tt, "Rename…")
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("Ship the phone app")
	tt.Frame()
	press(t, tt, "Save name")
	if len(be.updated) != 1 || *be.updated[0].Title != "Ship the phone app" || st.Threads[0].Title != "Ship the phone app" {
		t.Fatalf("sent %+v, title %q", be.updated, st.Threads[0].Title)
	}
	if sh.threadMenu.open.Peek() {
		t.Fatal("the sheet stayed open")
	}
}

// Crew known only from its Captain's roster can be renamed and pinned too, and
// a pin that the hub refuses is taken back.
func TestThreadMenuChangesCrewOfARoster(t *testing.T) {
	be, st, sh, _ := menuPhone(t)
	st.CaptainRosters = map[string][]protocol.Thread{"cap-1": {{ID: "crew-1", Title: "Crew", CaptainID: "cap-1"}}}
	crew := func() protocol.Thread { return st.CaptainRosters["cap-1"][0] }
	if !st.RenameThread("crew-1", "Tests") || crew().Title != "Tests" {
		t.Fatalf("title %q", crew().Title)
	}
	pin := func() {
		rows := threadMenuRows(st, sh, crew())
		rows[slices.IndexFunc(rows, func(r threadMenuRow) bool { return r.key == "pin" })].do()
	}
	pin()
	if !crew().Pinned || !slices.Equal(be.pinned, []string{"crew-1 true"}) {
		t.Fatalf("pinned %v, sent %q", crew().Pinned, be.pinned)
	}
	be.pinErr = errors.New("no")
	pin()
	if !crew().Pinned || len(st.Toasts) == 0 {
		t.Fatal("a refused change must be taken back and told")
	}
}

// Who can't hold Send, as with a screen reader, stops from the menu; the draft
// stays.
func TestThreadMenuStops(t *testing.T) {
	be, st, sh, tt := busyPhone(t, true, "")
	sh.DraftText = "also run the tests"
	sh.Sync()
	tt.Frame()
	press(t, tt, "Thread menu")
	press(t, tt, "Stop run")
	if len(be.stopped) != 1 || sh.threadMenu.open.Peek() || sh.DraftText != "also run the tests" {
		t.Fatalf("stopped %d, open %v, draft %q", len(be.stopped), sh.threadMenu.open.Peek(), sh.DraftText)
	}
	// A run that ends while the menu is open leaves nothing to stop.
	changeChat(st, tt, func() { st.Threads[0].Status = protocol.ThreadStatusWorking })
	press(t, tt, "Thread menu")
	changeChat(st, tt, func() { st.Threads[0].Status, st.Threads[0].ActiveRunID = protocol.ThreadStatusIdle, "" })
	press(t, tt, "Stop run")
	if len(be.stopped) != 1 {
		t.Fatal("stopped a run that had ended")
	}
}

func TestThreadMenuMovesCopiesAndArchives(t *testing.T) {
	be, st, sh, tt := menuPhone(t)
	sh.openThread(st, "th-1")
	advanceFrames(tt, time.Second)
	press(t, tt, "Thread menu")
	press(t, tt, "Copy link")
	if got := tt.Clipboard(); got != "nova://thread/th-1" {
		t.Fatalf("copied %q", got)
	}
	press(t, tt, "Thread menu")
	press(t, tt, "Move to Project")
	press(t, tt, "capy-swarm")
	press(t, tt, "Current checkout")
	if len(be.updated) != 1 || *be.updated[0].ProjectID != "proj-1" || *be.updated[0].WorktreeMode != "checkout" {
		t.Fatalf("sent %+v", be.updated)
	}
	archive := threadMenuRows(st, sh, st.Threads[0])
	archive[len(archive)-1].do()
	advanceFrames(tt, time.Second)
	if !slices.Equal(be.archived, []string{"th-1"}) || sh.ActiveThreadID != "" {
		t.Fatalf("archived %q, still on %q", be.archived, sh.ActiveThreadID)
	}
}

// Delete asks first.
func TestThreadMenuDeletesACaptain(t *testing.T) {
	_, st, sh, tt := menuPhone(t)
	rows := threadMenuRows(st, sh, st.Captains[0])
	rows[len(rows)-1].do()
	advanceFrames(tt, time.Second)
	if len(st.Captains) != 1 {
		t.Fatal("deleted without asking")
	}
	press(t, tt, "Delete")
	if len(st.Captains) != 0 {
		t.Fatal("the Captain is still there")
	}
}

// The thread opens on its new machine if the user stayed where they asked for
// the move, else a notice offers it.
func TestThreadMenuFollowsAMoveOnlyFromTheSamePlace(t *testing.T) {
	for _, left := range []bool{false, true} {
		be, st, sh, tt := menuPhone(t)
		moved := protocol.Thread{ID: "th-2", Title: "Deploy mobile shell", HostID: "host-boat-1"}
		be.moveHost = func() protocol.ThreadMoveHostResult {
			if left {
				sh.ActiveTab = TabIssues
			}
			return protocol.ThreadMoveHostResult{TargetThread: moved}
		}
		sh.openThreadMenu(st, "th-1")
		advanceFrames(tt, time.Second)
		press(t, tt, "Move to Machine / Sandbox")
		tapByLabel(t, tt, "boat-worker")
		if got := sh.ActiveThreadID; (got == "th-2") == left {
			t.Fatalf("left %v: on %q", left, got)
		}
		toast := st.Toasts[len(st.Toasts)-1]
		if (toast.ActionLabel == "Open") != left {
			t.Fatalf("left %v: toast %+v", left, toast)
		}
		if left {
			if toast.OnAction(); sh.ActiveThreadID != "th-2" {
				t.Fatal("Open must open it")
			}
		}
	}
}

// A pin shows on the row at once, in both lists.
func TestPinnedThreadShowsItsMark(t *testing.T) {
	_, st, sh, tt := menuPhone(t)
	st.UpsertThread(protocol.Thread{ID: "crew-1", Title: "Crew", CaptainID: "cap-1", Status: protocol.ThreadStatusWorking, ActiveRunID: "r", UpdatedAt: time.Now()})
	marked := func(title string) bool {
		return slices.ContainsFunc(tt.AccessAll(), func(a ui.AccessInfo) bool {
			return strings.HasPrefix(a.Name, title+", ") && strings.HasSuffix(a.Name, ", Pinned")
		})
	}
	for tab, th := range map[int][2]string{TabInbox: {"th-1", "Deploy mobile shell"}, TabAgents: {"crew-1", "Crew"}} {
		sh.ActiveTab = tab
		sh.Sync()
		advanceFrames(tt, time.Second)
		for _, pinned := range []bool{true, false} {
			st.PinThread(phoneRunCall(st), th[0], pinned)
			tt.Frame()
			tt.Frame()
			if marked(th[1]) != pinned {
				t.Fatalf("tab %d: want pinned %v", tab, pinned)
			}
		}
	}
}
