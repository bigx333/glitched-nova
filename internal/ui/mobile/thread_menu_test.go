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
	sh.MessagesLoaded["cap-1"] = true
	sh.openThread(st, "cap-1")
	advanceFrames(tt, time.Second)
	press(t, tt, "Thread menu")
	press(t, tt, "Delete")
	if len(st.Captains) != 1 {
		t.Fatal("deleted without asking")
	}
	press(t, tt, "Delete")
	if len(st.Captains) != 0 || sh.ActiveThreadID != "" || sh.LastThreadID != "" {
		t.Fatalf("%d Captains, still on %q", len(st.Captains), sh.ActiveThreadID)
	}
}

// What a tap does goes by the thread as it is then: one that no longer has the
// entry is left alone.
func TestThreadMenuLeavesAChangedThreadAlone(t *testing.T) {
	demote := func(st *state.AppState) {
		st.UpdateThreadCopies("cap-1", func(th *protocol.Thread) { th.Kind = protocol.ThreadKindThread })
	}
	recover := func(st *state.AppState) { st.SetThreadStatus("cap-1", protocol.ThreadStatusWorking) }
	for name, c := range map[string]struct {
		taps   []string
		change func(*state.AppState)
	}{
		"delete, demoted in the menu":     {[]string{"Delete"}, demote},
		"delete, demoted at the question": {[]string{"Delete", "Delete"}, demote},
		"retry, recovered":                {[]string{"Retry"}, recover},
		"rename, archived": {[]string{"Rename…", "Save name"}, func(st *state.AppState) {
			st.UpdateThreadCopies("cap-1", func(th *protocol.Thread) { th.Archived = true })
		}},
	} {
		be, st, sh, tt := menuPhone(t)
		st.SetThreadStatus("cap-1", protocol.ThreadStatusError)
		sh.openThreadMenu(st, "cap-1")
		advanceFrames(tt, time.Second)
		for i, label := range c.taps {
			if i == len(c.taps)-1 {
				if label == "Save name" {
					tt.Type("X")
				}
				c.change(st)
				tt.Frame()
			}
			press(t, tt, label)
		}
		if len(st.Toasts) != 1 || st.Toasts[0].Title != "The thread has changed" || len(st.Captains) != 1 || len(be.sent)+len(be.updated)+len(be.rpcCalls) != 0 {
			t.Errorf("%s: toasts %+v, sent %d, updated %d, calls %+v", name, st.Toasts, len(be.sent), len(be.updated), be.rpcCalls)
		}
	}
}

// A switch to another hub closes the menu and what it opened, and a move that
// ends later changes nothing there.
func TestThreadMenuEndsWithItsHub(t *testing.T) {
	be, st, sh, tt := menuPhone(t)
	for _, taps := range [][]string{nil, {"Snooze"}, {"Rename…"}} {
		st.UpsertThread(protocol.Thread{ID: "th-1", Title: "A"})
		sh.openThreadMenu(st, "th-1")
		advanceFrames(tt, time.Second)
		for _, l := range taps {
			press(t, tt, l)
		}
		if !sh.anySheetOpen() {
			t.Fatalf("%q: nothing opened", taps)
		}
		st.ResetForHubSwitch()
		advanceFrames(tt, time.Second)
		if sh.anySheetOpen() {
			t.Fatalf("%q: still open", taps)
		}
	}
	st.UpsertThread(protocol.Thread{ID: "th-1", Title: "A"})
	be.moveHost = func() protocol.ThreadMoveHostResult {
		st.ResetForHubSwitch()
		return protocol.ThreadMoveHostResult{TargetThread: protocol.Thread{ID: "th-2"}}
	}
	st.MoveThreadToHost(phoneRunCall(st), "th-1", "host-boat-1", func(id string) { t.Error("opened", id) }, nil)
	if len(st.Threads)+len(st.Toasts) != 0 {
		t.Fatalf("threads %+v, toasts %+v", st.Threads, st.Toasts)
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
