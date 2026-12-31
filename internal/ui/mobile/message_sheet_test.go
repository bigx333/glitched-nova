package mobile

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
)

// messagePhone shows a question with two versions and its answer.
func messagePhone(t *testing.T) (*mockMobileBackend, *state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	st.ActiveMessages["th-1"] = []protocol.Message{
		{ID: "u1", ThreadID: "th-1", RunID: "r1", Role: protocol.RoleUser, Text: "Second try", CreatedAt: time.Now(), ActiveVersion: 2, VersionCount: 2,
			Versions: []protocol.MessageVersion{{Index: 1, Text: "First try"}, {Index: 2, Text: "Second try"}}},
		{ID: "a1", ThreadID: "th-1", RunID: "r1", Role: protocol.RoleAssistant, Status: "aborted", Text: "Harbor lights", CreatedAt: time.Now()},
	}
	st.ActiveTurnItems["th-1"], st.ActiveRequests["th-1"] = nil, nil
	st.SetThreadStatus("th-1", protocol.ThreadStatusIdle)
	st.UpdateThreadCopies("th-1", func(th *protocol.Thread) { th.LastRunStatus = protocol.RunStatusInterrupted })
	sh := NewShell()
	messagesLoaded(st, sh, "th-1")
	tt := newPhoneTester(t, st, sh)
	tt.Resize(320, 640)
	sh.openThread(st, "th-1")
	advanceFrames(tt, time.Second)
	return be, st, sh, tt
}

// Holding a message, also right on its text, opens what the desktop offers
// for it.
func TestHoldingAMessageOffersItsActions(t *testing.T) {
	all := []string{"Copy", "Select text", "Edit", "Retry", "Fork here", "Previous version", "Next version", "Add to chat"}
	for text, want := range map[string][]string{
		"Second try":    {"Copy", "Select text", "Edit", "Retry", "Fork here", "Previous version"},
		"Harbor lights": {"Copy", "Select text", "Add to chat"},
	} {
		_, _, sh, tt := messagePhone(t)
		holdByLabel(t, tt, text)
		if !sh.anySheetOpen() {
			t.Fatalf("%s: nothing opened", text)
		}
		for _, a := range all {
			if _, ok := tt.Find(a); ok != slices.Contains(want, a) {
				t.Errorf("%s: %q offered: %v", text, a, ok)
			}
		}
	}
}

// Without a turn that ended badly there is nothing to retry.
func TestAnAnsweredMessageOffersNoRetry(t *testing.T) {
	_, st, _, tt := messagePhone(t)
	st.UpdateThreadCopies("th-1", func(th *protocol.Thread) { th.LastRunStatus = protocol.RunStatusCompleted })
	holdByLabel(t, tt, "Second try")
	if tt.HasText("Retry") || !tt.HasText("Edit") {
		t.Errorf("texts=%q", tt.Texts())
	}
	// The open sheet follows the chat.
	st.ActiveMessages["th-1"] = st.ActiveMessages["th-1"][:1]
	for _, as := range []protocol.RunStatus{protocol.RunStatusInterrupted, protocol.RunStatusRunning} {
		st.UpdateThreadCopies("th-1", func(th *protocol.Thread) { th.LastRunStatus = as })
		st.Touch(state.DomainThreads)
		advanceFrames(tt, time.Second)
		if want := as == protocol.RunStatusInterrupted; tt.HasText("Retry") != want || !tt.HasText("Edit") {
			t.Errorf("%s: texts=%q", as, tt.Texts())
		}
	}
}

// After a reconnect the thread can say that its turn was stopped before the messages do.
func TestTheOpenSheetFollowsTheMessages(t *testing.T) {
	_, st, _, tt := messagePhone(t)
	answer := &st.ActiveMessages["th-1"][1]
	answer.Status = "streaming"
	st.TouchThreadMessages("th-1")
	holdByLabel(t, tt, "Second try")
	if tt.HasText("Retry") {
		t.Fatalf("too early; texts=%q", tt.Texts())
	}
	answer.Status = "aborted"
	st.TouchThreadMessages("th-1")
	advanceFrames(tt, time.Second)
	if !tt.HasText("Retry") {
		t.Errorf("texts=%q", tt.Texts())
	}
}

func TestMessageActionsOnThePhone(t *testing.T) {
	be, st, sh, tt := messagePhone(t)
	do := func(text, action string) {
		t.Helper()
		st.Toasts = nil // The last notice may cover the message.
		st.Touch(state.DomainToasts)
		advanceFrames(tt, time.Second)
		holdByLabel(t, tt, text)
		press(t, tt, action)
		if action != "Edit" && sh.anySheetOpen() {
			t.Fatalf("%s: still open", action)
		}
	}
	if do("Harbor lights", "Copy"); tt.Clipboard() != "Harbor lights" {
		t.Fatalf("copied %q", tt.Clipboard())
	}
	if do("Harbor lights", "Add to chat"); sh.DraftText != "> Harbor lights\n\n" {
		t.Fatalf("draft %q", sh.DraftText)
	}
	do("Second try", "Previous version")
	if got := be.asked(protocol.MethodMessageSwitchVer); len(got) != 1 || got[0].(protocol.MessageSwitchVersionParams).Version != 1 || !tt.HasText("First try") || !tt.HasText("1/2") {
		t.Fatalf("switched %+v; texts=%q", got, tt.Texts())
	}
	do("First try", "Retry")
	if got := be.asked(protocol.MethodMessageRetry); len(got) != 1 || got[0].(protocol.MessageRetryParams).MessageID != "u1" {
		t.Fatalf("retried %+v", got)
	}
	do("First try", "Fork here")
	if got := be.asked(protocol.MethodThreadFork); len(got) != 1 || got[0].(protocol.ThreadForkParams).FromMessageID != "u1" {
		t.Fatalf("forked %+v", got)
	}
}

// typeEdit replaces the text that is being edited, as the user does.
func typeEdit(t *testing.T, tt *ui.Tester, sh *Shell, text string) {
	t.Helper()
	box, ok := tt.AccessByRole(ui.RoleTextField, "Message")
	if !ok {
		t.Fatal("no message is being edited")
	}
	tapRect(tt, box.Bounds)
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type(text)
	advanceFrames(tt, time.Second)
	if got := sh.message.page.Peek().draft.Text.Peek(); got != text {
		t.Fatalf("typed %q, not %q", got, text)
	}
}

// A text that is being edited survives the sheet; Cancel and saving end it.
func TestEditingAMessageOnThePhone(t *testing.T) {
	be, _, sh, tt := messagePhone(t)
	edit := func() *messagePage {
		t.Helper()
		holdByLabel(t, tt, "Second try")
		press(t, tt, "Edit")
		return sh.message.page.Peek()
	}
	edit()
	typeEdit(t, tt, sh, "Third try")
	sh.message.open.Set(false)
	advanceFrames(tt, time.Second)
	if got := edit().draft.Text.Peek(); got != "Third try" {
		t.Fatalf("the text is %q again", got)
	}
	press(t, tt, "Cancel")
	pg := edit()
	if got := pg.draft.Text.Peek(); got != "Second try" {
		t.Fatalf("after Cancel the text is %q", got)
	}
	typeEdit(t, tt, sh, "  ")
	_ = tt.Click("Save & Branch")
	if !sh.anySheetOpen() || len(be.asked(protocol.MethodMessageEdit)) != 0 {
		t.Fatal("saved nothing")
	}
	typeEdit(t, tt, sh, "Third try ")
	press(t, tt, "Save & Branch")
	if got := be.asked(protocol.MethodMessageEdit); len(got) != 1 || got[0].(protocol.MessageEditParams).Text != "Third try" || !tt.HasText("3/3") || sh.anySheetOpen() {
		t.Fatalf("sent %+v; texts=%q", got, tt.Texts())
	}
}

// What the user has typed stays when the message changes, and when the hub takes
// an earlier text of it while the user types on.
func TestDraftOfAnEditOutlivesChanges(t *testing.T) {
	_, st, sh, tt := messagePhone(t)
	edit := func(shown string) *messagePage {
		t.Helper()
		holdByLabel(t, tt, shown)
		press(t, tt, "Edit")
		return sh.message.page.Peek()
	}
	dismiss := func() {
		sh.message.open.Set(false)
		advanceFrames(tt, time.Second)
	}
	edit("Second try")
	typeEdit(t, tt, sh, "Mine")
	dismiss()
	st.ActiveMessages["th-1"][0].Text = "Elsewhere"
	st.Touch(state.DomainMessages)
	advanceFrames(tt, time.Second)
	if got := edit("Elsewhere").draft.Text.Peek(); got != "Mine" {
		t.Fatalf("Edit begins with %q", got)
	}

	hub := &slowHub{mockMobileBackend: st.Backend.(*mockMobileBackend)}
	st.Backend = hub
	hub.during = func() { // The user opens Edit again before the hub answers.
		sh.message.open.Set(true)
	}
	press(t, tt, "Save & Branch")
	typeEdit(t, tt, sh, "Mine, and more")
	dismiss()
	if got := edit("Mine").draft.Text.Peek(); got != "Mine, and more" {
		t.Fatalf("after the save, Edit begins with %q", got)
	}
}

// A draft stays also if it is the text from before the save under way.
func TestDraftBackToTheOldTextStays(t *testing.T) {
	_, st, sh, tt := messagePhone(t)
	edit := func(shown string) string {
		t.Helper()
		holdByLabel(t, tt, shown)
		press(t, tt, "Edit")
		return sh.message.page.Peek().draft.Text.Peek()
	}
	dismiss := func() {
		sh.message.open.Set(false)
		advanceFrames(tt, time.Second)
	}
	edit("Second try")
	typeEdit(t, tt, sh, "Mine")
	dismiss()
	var answer func()
	chat.SaveDraft(st, func(_ time.Duration, work func(context.Context) error, done func(error)) {
		answer = func() { done(work(context.Background())) }
	}, "th-1", "u1")
	st.Notify()
	advanceFrames(tt, time.Second)
	if got := edit("Mine"); got != "Mine" {
		t.Errorf("during the save, Edit begins with %q", got)
	}
	typeEdit(t, tt, sh, "Second try")
	dismiss()
	if got := edit("Mine"); got != "Second try" {
		t.Errorf("during the save, the draft became %q", got)
	}
	dismiss()
	answer()
	st.Notify()
	advanceFrames(tt, time.Second)
	if got := edit("Mine"); got != "Second try" {
		t.Errorf("after the save, the draft became %q", got)
	}
}

// One save of a message is under way at a time, which its sheet shows also when
// it is opened again. The user can type on meanwhile, and that draft stays.
func TestOneSaveOfAMessageAtATime(t *testing.T) {
	be, st, sh, tt := messagePhone(t)
	edit := func(shown string) string {
		t.Helper()
		holdByLabel(t, tt, shown)
		press(t, tt, "Edit")
		return sh.message.page.Peek().draft.Text.Peek()
	}
	settle := func() {
		st.Notify()
		advanceFrames(tt, time.Second)
	}
	var answers []func(err error)
	save := func() {
		chat.SaveDraft(st, func(_ time.Duration, work func(context.Context) error, done func(error)) {
			answers = append(answers, func(err error) {
				if err == nil {
					err = work(context.Background())
				}
				done(err)
			})
		}, "th-1", "u1")
		sh.message.open.Set(false)
		settle()
	}
	busy := func(want bool) {
		t.Helper()
		n, ok := tt.AccessNamed("Save & Branch")
		if !ok || n.Disabled != want {
			t.Fatalf("Save is there %v, busy %v, want %v", ok, n.Disabled, want)
		}
	}
	edit("Second try")
	typeEdit(t, tt, sh, "B")
	busy(false)
	save()

	edit("B")
	busy(true)
	typeEdit(t, tt, sh, "C")
	_ = tt.Click("Save & Branch")
	save()
	if len(answers) != 1 || len(be.asked(protocol.MethodMessageEdit)) != 0 {
		t.Fatalf("%d saves at once", len(answers))
	}
	if got := edit("B"); got != "C" {
		t.Fatalf("during the save, the draft became %q", got)
	}
	press(t, tt, "Cancel")
	if got := edit("B"); got != "B" {
		t.Fatalf("after Cancel, Edit begins with %q", got)
	}
	busy(true)
	typeEdit(t, tt, sh, "D")
	answers[0](nil)
	settle()
	busy(false)

	save() // D, which the hub refuses.
	edit("D")
	busy(true)
	be.messages = map[string][]protocol.Message{"th-1": slices.Clone(st.ActiveMessages["th-1"])}
	be.messages["th-1"][0].Text = "B"
	answers[1](errors.New("no"))
	settle()
	busy(false)
	if got := sh.message.page.Peek().draft.Text.Peek(); got != "D" {
		t.Fatalf("after the refusal, the draft is %q", got)
	}
	sh.message.open.Set(false)
	settle()
	if got := edit("B"); got != "D" {
		t.Fatalf("after the refusal, Edit begins with %q", got)
	}
}

// What the hub refuses to save is the draft again, also if the user has dropped
// a later one meanwhile. What the user has typed since then wins.
func TestRefusedSaveIsTheDraftAgain(t *testing.T) {
	for since, want := range map[string]string{"": "B", "D": "D"} {
		be, st, sh, tt := messagePhone(t)
		be.messages = map[string][]protocol.Message{"th-1": slices.Clone(st.ActiveMessages["th-1"])}
		edit := func(shown string) string {
			t.Helper()
			st.Toasts = nil // The notice may cover the message.
			st.Touch(state.DomainToasts)
			advanceFrames(tt, time.Second)
			holdByLabel(t, tt, shown)
			press(t, tt, "Edit")
			return sh.message.page.Peek().draft.Text.Peek()
		}
		dismiss := func() {
			sh.message.open.Set(false)
			st.Notify()
			advanceFrames(tt, time.Second)
		}
		edit("Second try")
		typeEdit(t, tt, sh, "B")
		var refuse func()
		chat.SaveDraft(st, func(_ time.Duration, _ func(context.Context) error, done func(error)) {
			refuse = func() { done(errors.New("no")) }
		}, "th-1", "u1")
		dismiss()
		edit("B")
		typeEdit(t, tt, sh, "C")
		press(t, tt, "Cancel")
		if since != "" {
			edit("B")
			typeEdit(t, tt, sh, since)
			dismiss()
		}
		refuse()
		dismiss()
		for range 2 { // It stays until it is saved or cancelled.
			if got := edit("Second try"); got != want {
				t.Errorf("with %q typed since, Edit begins with %q, not %q", since, got, want)
			}
			dismiss()
		}
		edit("Second try")
		press(t, tt, "Cancel")
		if got := edit("Second try"); got != "Second try" {
			t.Errorf("after Cancel, Edit begins with %q", got)
		}
	}
}

// slowHub does something before it answers an edit.
type slowHub struct {
	*mockMobileBackend
	during func()
}

func (h *slowHub) Call(ctx context.Context, method string, params, result any) error {
	if method == protocol.MethodMessageEdit {
		h.during()
	}
	return h.mockMobileBackend.Call(ctx, method, params, result)
}

// The hub refuses an edit. The message is as before, and the text is still
// there to send again.
func TestRefusedEditKeepsItsText(t *testing.T) {
	be, st, sh, tt := messagePhone(t)
	be.messages = map[string][]protocol.Message{"th-1": slices.Clone(st.ActiveMessages["th-1"])}
	save := func(shown, edited string) (began string) {
		t.Helper()
		st.Toasts = nil
		st.Touch(state.DomainToasts)
		advanceFrames(tt, time.Second)
		holdByLabel(t, tt, shown)
		press(t, tt, "Edit")
		pg := sh.message.page.Peek()
		began = pg.draft.Text.Peek()
		typeEdit(t, tt, sh, edited)
		press(t, tt, "Save & Branch")
		return began
	}
	be.refuse = &refusal{protocol.MethodMessageEdit, errors.New("no")}
	save("Second try", "Third try")
	if got := save("Second try", "Third try!"); got != "Third try" {
		t.Fatalf("Edit begins with %q", got)
	}
	be.refuse = nil
	st.ActiveMessages["th-1"][0].Text = "Elsewhere" // Another app has edited it.
	st.Touch(state.DomainMessages)
	if got := save("Elsewhere", "Fourth try"); got != "Third try!" || !tt.HasText("Fourth try") {
		t.Fatalf("Edit begins with %q; texts=%q", got, tt.Texts())
	}
	st.ActiveMessages["th-1"][0].Text = "Elsewhere again"
	st.Touch(state.DomainMessages)
	if got := save("Elsewhere again", "Fifth try"); got != "Elsewhere again" {
		t.Fatalf("Edit begins with %q, which the hub has taken", got)
	}
}

// A thread that failed before it had a message is asked to start again, by the
// hub that has it.
func TestRetryWithoutAMessage(t *testing.T) {
	be, st, sh, _ := messagePhone(t)
	st.ActiveMessages["th-1"] = nil
	st.SetThreadStatus("th-1", protocol.ThreadStatusError)
	be.refuse = &refusal{protocol.MethodMessageSend, errors.New("no")}
	th, _ := st.FindThread("th-1")
	retryMobileThread(st, sh, th, "th-1")
	th, _ = st.FindThread("th-1")
	if len(be.sent) != 1 || th.Status != protocol.ThreadStatusError || st.ThreadErrors["th-1"] != "no" || len(st.ActiveMessages["th-1"]) != 0 {
		t.Fatalf("sent %+v; the thread is %s, error %q, messages %+v", be.sent, th.Status, st.ThreadErrors["th-1"], st.ActiveMessages["th-1"])
	}
}

// Select text shows the message where holding a word selects it.
func TestSelectingTextOfAMessage(t *testing.T) {
	_, _, sh, tt := messagePhone(t)
	holdByLabel(t, tt, "Harbor lights")
	press(t, tt, "Select text")
	at := findRect(t, tt, "Harbor lights") // the one in the sheet
	p := ui.Point{X: at.X + 12, Y: at.Y + at.H/2}
	tt.FingerDown(p)
	advanceFrames(tt, time.Second)
	tt.FingerUp(p)
	tt.Key(ui.Cmd, ui.KeyC)
	if got := strings.TrimSpace(tt.Clipboard()); got != "Harbor" {
		t.Fatalf("copied %q", got)
	}
	press(t, tt, "Done")
	if sh.anySheetOpen() {
		t.Fatal("still open")
	}
}

// A message that is gone, or its hub, by the tap is left alone.
func TestMessageSheetGoesByTheMessageNow(t *testing.T) {
	be, st, sh, tt := messagePhone(t)
	holdByLabel(t, tt, "Second try")
	st.ActiveMessages["th-1"] = nil
	st.Touch(state.DomainMessages)
	press(t, tt, "Retry")
	if len(be.asked(protocol.MethodMessageRetry)) != 0 || !tt.HasText("The message has changed") || sh.anySheetOpen() {
		t.Fatalf("texts=%q", tt.Texts())
	}

	_, st, sh, tt = messagePhone(t)
	holdByLabel(t, tt, "Second try")
	press(t, tt, "Edit")
	typeEdit(t, tt, sh, "Third try")
	st.ResetForHubSwitch()
	advanceFrames(tt, time.Second)
	if sh.anySheetOpen() || st.MessageEdits("th-1").Draft("u1").Edited {
		t.Fatal("still open on another hub")
	}
}

// Holding a reply does nothing while it is written: Copy would take half of it.
func TestReplyBeingWrittenOffersNoCopy(t *testing.T) {
	_, st, sh, tt := messagePhone(t)
	write := func(status string) {
		msgs := st.ActiveMessages["th-1"]
		for i := range msgs {
			if msgs[i].Text == "Harbor lights" {
				msgs[i].Status = status
			}
		}
		st.TouchThreadMessages("th-1")
		advanceFrames(tt, time.Second)
	}
	write("streaming")
	if holdByLabel(t, tt, "Harbor lights"); sh.anySheetOpen() {
		t.Fatalf("offers %q", tt.Texts())
	}
	write("complete")
	if holdByLabel(t, tt, "Harbor lights"); !sh.message.open.Peek() || !tt.HasText("Copy") {
		t.Fatalf("the written reply offers %q", tt.Texts())
	}
	if write("streaming"); sh.anySheetOpen() {
		t.Fatalf("still offers %q as the agent writes on", tt.Texts())
	}
}
