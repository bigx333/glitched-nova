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
	messagesLoaded(st, sh, "th-1")
	tt := newPhoneTester(t, st, sh)
	tt.Resize(320, 640)
	tt.Frame()
	return be, st, sh, tt
}

func press(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	err := tt.Click(label)
	if err != nil { // below the edge of a small screen
		tt.Scroll(ui.Point{X: 160, Y: 500}, 0, 2000)
		advanceFrames(tt, time.Second)
		err = tt.Click(label)
	}
	if err != nil {
		t.Fatalf("%v; texts=%q", err, tt.Texts())
	}
	advanceFrames(tt, time.Second)
}

// pressRow taps a row of the thread menu, which scrolls once it has more rows
// than fit.
func pressRow(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	for range 10 { // the menu is scrolled as far as it takes
		if tt.Click(label) == nil {
			advanceFrames(tt, time.Second)
			return
		}
		tt.Scroll(ui.Point{X: 195, Y: 600}, 0, 200)
		advanceFrames(tt, 300*time.Millisecond)
	}
	press(t, tt, label)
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
		"idle":    {th, "diffs files setup crew artifacts shells preview todos linked rename pin copy snooze settle project host archive"},
		"working": {with(th, func(t *protocol.Thread) { t.Status = protocol.ThreadStatusWorking }), "stop diffs files setup crew artifacts shells preview todos linked rename pin copy snooze settle project host archive"},
		"settled": {with(th, func(t *protocol.Thread) { t.Settled = true }), "diffs files setup crew artifacts shells preview todos linked rename pin copy snooze reopen project host archive"},
		"captain": {captain, "stop issues crew artifacts shells preview todos linked rename copy project demote archive delete"},
		"failed captain": {with(captain, func(t *protocol.Thread) { t.Status = protocol.ThreadStatusError }),
			"retry issues crew artifacts shells preview todos linked rename copy project demote archive delete"},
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

// LIST-05. The rename sheet stays available while the agent works.
func TestThreadMenuRenames(t *testing.T) {
	be, st, sh, tt := menuPhone(t)
	st.SetThreadStatus("th-1", protocol.ThreadStatusWorking)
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
	pressRow(t, tt, "Copy link")
	if got := tt.Clipboard(); got != "nova://thread/th-1" {
		t.Fatalf("copied %q", got)
	}
	press(t, tt, "Thread menu")
	pressRow(t, tt, "Move to Project")
	press(t, tt, "capy-swarm")
	press(t, tt, "Current checkout")
	if len(be.updated) != 1 || *be.updated[0].ProjectID != "proj-1" || *be.updated[0].WorktreeMode != "checkout" {
		t.Fatalf("sent %+v", be.updated)
	}
	archive := threadMenuRows(st, sh, st.Threads[0])
	archive[len(archive)-1].do()
	advanceFrames(tt, time.Second)
	if !slices.Equal(be.archived, []string{"th-1"}) || sh.ActiveThreadID != "" || !tt.HasText("Archived") {
		t.Fatalf("archived %q, still on %q", be.archived, sh.ActiveThreadID)
	}
}

func TestPhoneSaysArchivedOnlyWhenItIs(t *testing.T) {
	be, st, _, tt := menuPhone(t)
	be.archiveErr = errors.New("no network")
	archiveThread(st, "th-1")
	archiveThread(st, "nobody")
	advanceFrames(tt, time.Second)
	if tt.HasText("Archived") || !tt.HasText("Failed to archive thread") {
		t.Fatalf("texts=%q", tt.Texts())
	}
}

// Delete asks first.
func TestThreadMenuDeletesACaptain(t *testing.T) {
	_, st, sh, tt := menuPhone(t)
	messagesLoaded(st, sh, "cap-1")
	sh.openThread(st, "cap-1")
	advanceFrames(tt, time.Second)
	press(t, tt, "Thread menu")
	pressRow(t, tt, "Delete")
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
			pressRow(t, tt, label)
		}
		be.rpcCalls = slices.DeleteFunc(be.rpcCalls, func(call rpcCallRecord) bool { return call.Method == protocol.MethodThreadDeletePreview }) // It only looks.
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
			pressRow(t, tt, l)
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
// the move and is not writing there, else a notice offers it.
func TestThreadMenuFollowsAMoveOnlyFromTheSamePlace(t *testing.T) {
	for name, c := range map[string]struct {
		inChat, follows bool
		meanwhile       func(*state.AppState, *Shell)
	}{
		"stayed in the list": {false, true, func(*state.AppState, *Shell) {}},
		"stayed in the chat": {true, true, func(*state.AppState, *Shell) {}},
		"another tab":        {false, false, func(_ *state.AppState, sh *Shell) { sh.ActiveTab = TabIssues }},
		"a reply":            {true, false, func(_ *state.AppState, sh *Shell) { sh.DraftText = "Wait" }},
		"a question":         {true, false, func(st *state.AppState, _ *Shell) { st.Confirm("Sure?", "", "Yes", func() {}) }},
	} {
		be, st, sh, tt := menuPhone(t)
		if c.inChat {
			sh.openThread(st, "th-1")
		}
		be.moveHost = func() protocol.ThreadMoveHostResult {
			c.meanwhile(st, sh)
			return protocol.ThreadMoveHostResult{TargetThread: protocol.Thread{ID: "th-2", Title: "Deploy mobile shell", HostID: "host-boat-1"}}
		}
		sh.openThreadMenu(st, "th-1")
		advanceFrames(tt, time.Second)
		pressRow(t, tt, "Move to Machine / Sandbox")
		tapByLabel(t, tt, "boat-worker")
		if got := sh.ActiveThreadID; (got == "th-2") != c.follows {
			t.Fatalf("%s: on %q", name, got)
		}
		if st.Modal != nil {
			st.Modal = nil
			st.Touch(state.DomainModal)
		}
		advanceFrames(tt, time.Second)
		if _, ok := tt.Find("Open"); ok == c.follows {
			t.Fatalf("%s: the notice offers to open it: %v", name, ok)
		}
		if !c.follows {
			if tapByLabel(t, tt, "Open"); sh.ActiveThreadID != "th-2" || len(st.Toasts) != 0 {
				t.Fatalf("%s: Open led to %q, toasts %+v", name, sh.ActiveThreadID, st.Toasts)
			}
		}
	}
}

// A move that the hub gives up leaves the phone on the old thread, with the reason.
func TestThreadMenuShowsWhyAMoveFailed(t *testing.T) {
	be, st, sh, tt := menuPhone(t)
	be.moveHostErr = errors.New("the conversation didn't arrive, so the old thread stays active")
	sh.openThread(st, "th-1")
	sh.openThreadMenu(st, "th-1")
	advanceFrames(tt, time.Second)
	pressRow(t, tt, "Move to Machine / Sandbox")
	tapByLabel(t, tt, "boat-worker")
	advanceFrames(tt, time.Second)
	if th, ok := st.FindThread("th-1"); sh.ActiveThreadID != "th-1" || !ok || th.Archived {
		t.Errorf("on %q, the old thread is %+v", sh.ActiveThreadID, th)
	}
	if len(st.Toasts) != 1 || !strings.Contains(st.Toasts[0].Body, "stays active") {
		t.Errorf("toasts = %+v", st.Toasts)
	}
}

// The notice of a move outlives a switch to another hub; its button then opens
// nothing.
func TestMoveNoticeStaysWithItsHub(t *testing.T) {
	be, st, _, _ := menuPhone(t)
	be.moveHost = func() protocol.ThreadMoveHostResult {
		return protocol.ThreadMoveHostResult{TargetThread: protocol.Thread{ID: "th-2"}}
	}
	st.MoveThreadToHost(phoneRunCall(st), "th-1", "host-boat-1", func(id string) { t.Error("opened", id) }, func() bool { return false })
	st.ResetForHubSwitch()
	st.Toasts[0].OnAction()
}

// A choice on a second page goes by what is there at the tap.
func TestThreadMenuChecksTheChoice(t *testing.T) {
	open := func(taps ...string) (*mockMobileBackend, *state.AppState, *Shell, *ui.Tester) {
		be, st, sh, tt := menuPhone(t)
		sh.openThreadMenu(st, "th-1")
		advanceFrames(tt, time.Second)
		for _, l := range taps {
			pressRow(t, tt, l)
		}
		return be, st, sh, tt
	}
	be, st, _, tt := open("Move to Machine / Sandbox")
	st.Hosts[1].Status = protocol.HostStatusError
	st.Hosts = append(st.Hosts, protocol.Host{ID: "h2", Name: "other", Kind: protocol.HostKindSandbox, Enabled: true})
	tapByLabel(t, tt, "boat-worker")
	if len(be.rpcCalls) != 0 || st.Toasts[0].Title != "The thread has changed" {
		t.Fatalf("calls %+v, toasts %+v", be.rpcCalls, st.Toasts)
	}
	be, st, _, tt = open("Move to Project", "capy-swarm")
	st.Projects[0].DefaultBranch = "trunk"
	tapByLabel(t, tt, "New worktree")
	if len(be.updated) != 1 || *be.updated[0].BaseBranch != "trunk" {
		t.Fatalf("sent %+v", be.updated)
	}
	be, st, sh, tt := open("Move to Project", "capy-swarm")
	st.Projects = nil
	tapByLabel(t, tt, "New worktree")
	if len(be.updated) != 0 || sh.threadMenu.open.Peek() {
		t.Fatalf("sent %+v", be.updated)
	}
}

// The Snooze sheet leaves a thread alone that became a Captain meanwhile.
func TestSnoozeSheetChecksTheThread(t *testing.T) {
	for _, prefix := range []string{"Later today", "Settle"} {
		be, st, sh, tt := menuPhone(t)
		tt.Resize(390, 844)
		sh.openThreadMenu(st, "th-1")
		advanceFrames(tt, time.Second)
		press(t, tt, "Snooze")
		st.Threads[0].Kind = protocol.ThreadKindCaptain
		all := tt.AccessAll()
		i := slices.IndexFunc(all, func(a ui.AccessInfo) bool { return strings.HasPrefix(a.Name, prefix+", ") })
		if i < 0 {
			t.Fatalf("no %q", prefix)
		}
		press(t, tt, all[i].Name)
		if len(be.updated) != 0 || sh.anySheetOpen() || st.Toasts[0].Title != "The thread has changed" {
			t.Fatalf("%s: sent %+v, toasts %+v", prefix, be.updated, st.Toasts)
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
