package mobile

import (
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

func needsYouAsk(threadID string, kind protocol.RuntimeRequestKind, title, option string) []protocol.RuntimeRequest {
	return []protocol.RuntimeRequest{{
		ID: "req-" + threadID, ThreadID: threadID, Kind: kind, Status: protocol.RequestStatusPending, Title: title,
		Questions: []protocol.ClarifyQuestion{{ID: "q", Prompt: title, Options: []protocol.ClarifyOption{{ID: "o", Label: option}}}},
	}}
}

// needsYouState has every kind of waiting thread, and some that don't wait.
func needsYouState() *state.AppState {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	st.Sound.SetMuted(true)
	now := time.Now()
	later := now.Add(20 * time.Hour)
	ago := func(m int) time.Time { return now.Add(-time.Duration(m) * time.Minute) }
	st.Captains = []protocol.Thread{
		{ID: "cap-card", Kind: protocol.ThreadKindCaptain, Title: "Release Captain", Status: protocol.ThreadStatusWorking, UpdatedAt: ago(50)},
		{ID: "cap-idle", Kind: protocol.ThreadKindCaptain, Title: "Idle Captain", Status: protocol.ThreadStatusIdle, UpdatedAt: ago(1)},
	}
	st.Threads = []protocol.Thread{
		{ID: "failed", Title: "Failed thread", Status: protocol.ThreadStatusError, NeedsAttention: true, AttentionReason: "Provider exited", UpdatedAt: ago(30)},
		{ID: "crew", Kind: protocol.ThreadKindSubagent, CaptainID: "cap-card", HostID: "host-boat-1", Title: "Crew thread", Status: protocol.ThreadStatusWaiting, UpdatedAt: ago(20)},
		{ID: "crew-alone", Kind: protocol.ThreadKindSubagent, CaptainID: "cap-gone", HostID: "host-boat-1", Title: "Crew without Captain", Status: protocol.ThreadStatusWaiting, UpdatedAt: ago(20)},
		{ID: "snoozed", Title: "Snoozed thread", Status: protocol.ThreadStatusIdle, Disposition: protocol.DispositionSnoozed, SnoozedUntil: &later, UpdatedAt: ago(10)},
		{ID: "failed-seen", Title: "Seen failure", Status: protocol.ThreadStatusError, UpdatedAt: ago(5)},
		{ID: "working", Title: "Working thread", Status: protocol.ThreadStatusWorking, UpdatedAt: ago(2)},
	}
	st.ActiveRequests["cap-card"] = needsYouAsk("cap-card", protocol.RequestKindClarify, "Ship the release?", "Ship it")
	st.ActiveRequests["crew"] = needsYouAsk("crew", protocol.RequestKindPermission, "Run shell command", "")
	st.ActiveRequests["crew-alone"] = needsYouAsk("crew-alone", protocol.RequestKindPermission, "Delete a folder", "")
	st.ActiveRequests["snoozed"] = needsYouAsk("snoozed", protocol.RequestKindClarify, "Which index?", "Composite")
	return st
}

func answerAll(st *state.AppState) {
	clear(st.ActiveRequests)
	for i := range st.Threads {
		if st.Threads[i].Status == protocol.ThreadStatusWaiting {
			st.Threads[i].Status = protocol.ThreadStatusIdle
		}
		st.Threads[i].NeedsAttention = false
	}
}

// The phone lists the same threads as the desktop's Needs you menu, in the
// same order and with the same reasons.
func TestNeedsYouIsTheSameOnPhoneAndDesktop(t *testing.T) {
	st := needsYouState()
	var known []string
	for _, th := range slices.Concat(st.Captains, st.Threads) {
		known = append(known, th.Title)
		if st.NeedsYou(th) { // the others' would be "Needs you", the list's title
			known = append(known, st.AttentionSubtitle(th))
		}
	}
	rows := func(tt *ui.Tester) (out []string) {
		for _, text := range tt.Texts() {
			if slices.Contains(known, text) {
				out = append(out, text)
			}
		}
		return slices.Compact(out) // a row's label and its text are the same
	}

	desktop := ui.NewTester(func() { shell.NeedsYouPill(st) }, 600, 600)
	t.Cleanup(desktop.Close)
	if err := desktop.Click("4 Needs you"); err != nil {
		t.Fatalf("desktop pill: %v; texts=%q", err, desktop.Texts())
	}
	want := rows(desktop)
	if len(want) != 8 {
		t.Fatalf("the desktop shows %q, want four threads with their reasons", want)
	}

	sh := NewShell()
	sh.ActiveTab = TabMore
	phone := newPhoneTester(t, st, sh)
	tapByLabel(t, phone, "4 Needs you")
	advanceFrames(phone, 600*time.Millisecond)
	if got := rows(phone); !slices.Equal(got, want) {
		t.Fatalf("the phone shows %q, the desktop %q", got, want)
	}

	// Nothing waits any more: the open list says so, and the way in goes.
	answerAll(st)
	st.Notify()
	advanceFrames(phone, 600*time.Millisecond)
	if got := rows(phone); len(got) > 0 || !phone.HasText("All caught up") {
		t.Fatalf("with nothing waiting: %q", phone.Texts())
	}
	sh.setNeedsYouSheet(false)
	advanceFrames(phone, 600*time.Millisecond)
	if phone.HasText("Needs you") {
		t.Fatalf("the phone still has a way to an empty list: %q", phone.Texts())
	}
}

func TestNeedsYouOpensThreadsWithTheirCard(t *testing.T) {
	st := needsYouState()
	sh := NewShell()
	tt := newPhoneTester(t, st, sh)
	for tab := TabInbox; tab <= TabMore; tab++ {
		sh.ActiveTab = tab
		sh.Sync()
		st.Notify()
		tt.Frame()
		if _, ok := tt.Find("4 Needs you"); !ok {
			t.Fatalf("tab %d has no Needs you: %q", tab, tt.Texts())
		}
	}

	sh.TakeoverMinimized["cap-card"] = true
	tapByLabel(t, tt, "4 Needs you")
	advanceFrames(tt, 600*time.Millisecond)
	if err := tt.Click("Ship the release?"); err != nil {
		t.Fatal(err)
	}
	advanceFrames(tt, 600*time.Millisecond)
	if sh.ActiveThreadID != "cap-card" || sh.NeedsYouSheetOpen || !tt.HasText("Ship it") {
		t.Fatalf("thread %q, list open %v; texts=%q", sh.ActiveThreadID, sh.NeedsYouSheetOpen, tt.Texts())
	}

	// Next goes round in the order of the list.
	for _, want := range []string{"snoozed", "crew-alone", "failed", "cap-card"} {
		tapByLabel(t, tt, "Jump to next thread")
		advanceFrames(tt, 300*time.Millisecond)
		if sh.ActiveThreadID != want {
			t.Fatalf("next opened %q, want %q", sh.ActiveThreadID, want)
		}
	}

	// The Chat tab, which shows the same thread, has the bar once, above the card.
	sh.ActiveThreadID, sh.ActiveTab = "", TabChat
	sh.Sync()
	st.Notify()
	tt.Frame()
	bar, ok := tt.Find("Jump to next thread")
	cardRect, found := tt.Find("Ship it")
	if !ok || !found || bar.Y >= cardRect.Y {
		t.Fatalf("bar at %v (%v), card at %v (%v); texts=%q", bar, ok, cardRect, found, tt.Texts())
	}

	// The chat of the only thread that waits has no way to a next one.
	card := st.ActiveRequests["cap-card"]
	answerAll(st)
	st.ActiveRequests["cap-card"] = card
	for _, open := range []string{"", "cap-card"} { // in the Chat tab, and pushed
		sh.ActiveThreadID = open
		sh.Sync()
		st.Notify()
		tt.Frame()
		if tt.HasText("1 Needs you") || !tt.HasText("Ship it") {
			t.Fatalf("want only the card; texts=%q", tt.Texts())
		}
	}
}

func TestInboxHasTheCaptainsThatNeedYou(t *testing.T) {
	st := needsYouState()
	sh := NewShell()
	tt := newPhoneTester(t, st, sh)
	if !tt.HasText("Release Captain") || tt.HasText("Idle Captain") {
		t.Fatalf("want only the Captain with a card; texts=%q", tt.Texts())
	}
	// The Captain stands for its crew thread, which is with those at work.
	if tt.HasText("Crew thread") || !tt.HasText("Crew without Captain") {
		t.Fatalf("want the crew thread only if no Captain stands for it; texts=%q", tt.Texts())
	}
	if b, _ := classifyMobileThreadBucket(st, st.Threads[1], time.Now()); b != bucketWorking {
		t.Fatalf("the crew thread is in %q", b)
	}
	if _, ok := tt.Find("Settle Release Captain"); ok {
		t.Fatal("a Captain can be settled from the Inbox")
	}
	// Of a crew thread without a Captain, maybe only a list of crew is loaded.
	st.CaptainRosters = map[string][]protocol.Thread{"cap-gone": {st.Threads[2]}}
	st.Threads = slices.Delete(st.Threads, 2, 3)
	st.Notify()
	tt.Frame()
	if !tt.HasText("Crew without Captain") {
		t.Fatalf("the Inbox lost the crew thread; texts=%q", tt.Texts())
	}
	answerAll(st)
	st.Notify()
	tt.Frame()
	if tt.HasText("Release Captain") {
		t.Fatalf("the Captain stays after its answer; texts=%q", tt.Texts())
	}
}
