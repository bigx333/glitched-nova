package thread_test

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
)

// askingChat is a chat at work whose agent takes the reason of a denial, or not.
func askingChat(t *testing.T, takesReason bool, reqs ...protocol.RuntimeRequest) (*mockBackend, *state.AppState, *ui.Tester) {
	mb, st, tt := cardGuardChat(t, reqs...)
	st.SetProviders([]protocol.ProviderInfo{{ID: "agent", Capabilities: protocol.ProviderCapabilities{DenyReason: takesReason}}})
	st.UpsertThread(protocol.Thread{ID: "th", Title: "Cards", ProviderID: "agent", Status: protocol.ThreadStatusWaiting, ActiveRunID: "run", CreatedAt: time.Now(), UpdatedAt: time.Now()})
	st.Touch(state.DomainThreads, state.DomainData)
	tt.Frame()
	return mb, st, tt
}

const composerHint = "Queue a follow-up message... (/ for commands, @ for context)"

func focusComposer(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if err := tt.Click(composerHint); err != nil {
		t.Fatalf("%v; texts=%q", err, tt.Texts())
	}
}

// Escape denies the request that shows and leaves the turn alone, from the composer or
// from nowhere. It is held to a card that has been there for a moment, and a second
// press is still for the first card.
func TestEscapeDeniesARequestOnly(t *testing.T) {
	for _, inComposer := range []bool{true, false} {
		mb, _, tt := askingChat(t, true, permissionRequest("First"), permissionRequest("Second"))
		if inComposer {
			focusComposer(t, tt)
		}
		esc := func() { tt.Key(0, ui.KeyEscape) }
		wants := func(when string, n int) {
			t.Helper()
			if len(mb.resolvedRequests) != n || len(mb.stoppedThreads) != 0 {
				t.Fatalf("composer %v, %s: answers %+v, stopped %v", inComposer, when, mb.resolvedRequests, mb.stoppedThreads)
			}
		}
		esc()
		wants("too soon", 0)
		readCard(tt)
		esc()
		wants("once", 1)
		if r := mb.resolvedRequests[0]; r.ID != "r1" || r.ThreadID != "th" || r.Resolution.Decision != "deny" || r.Resolution.Note != "" {
			t.Fatalf("answer = %+v", r)
		}
		esc()
		wants("twice", 1)
		readCard(tt)
		esc()
		wants("at the second card", 2)
		esc()
		wants("right after the last one", 2)
		if inComposer {
			readCard(tt)
			esc()
			if len(mb.stoppedThreads) != 1 {
				t.Errorf("without a card Escape stops %d turns", len(mb.stoppedThreads))
			}
		}
	}
}

// A draft isn't lost or answered with: Escape does nothing then, as without a card.
func TestEscapeWithADraftLeavesTheRequest(t *testing.T) {
	mb, _, tt := askingChat(t, true, permissionRequest("First"))
	focusComposer(t, tt)
	tt.Type("a draft")
	readCard(tt)
	tt.Key(0, ui.KeyEscape)
	if len(mb.resolvedRequests) != 0 || len(mb.stoppedThreads) != 0 {
		t.Fatalf("answers %+v, stopped %v", mb.resolvedRequests, mb.stoppedThreads)
	}
}

// The reason goes with a denial only, and while there is one no key allows.
func TestReasonGoesWithADenial(t *testing.T) {
	for name, tc := range map[string]struct {
		do       func(tt *ui.Tester)
		decision string
		note     string
	}{
		"Deny":      {func(tt *ui.Tester) { _ = tt.Click("Deny") }, "deny", "Use make"},
		"Enter":     {func(tt *ui.Tester) { tt.Key(0, ui.KeyEnter) }, "deny", "Use make"},
		"Escape":    {func(tt *ui.Tester) { tt.Key(0, ui.KeyEscape) }, "deny", "Use make"},
		"Cmd+Enter": {func(tt *ui.Tester) { tt.Key(ui.Cmd, ui.KeyEnter) }, "", ""},
		"Allow":     {func(tt *ui.Tester) { _ = tt.Click("Allow") }, "allow", ""},
		"Later":     {func(tt *ui.Tester) { _ = tt.Click("Later") }, "later", ""},
	} {
		t.Run(name, func(t *testing.T) {
			mb, _, tt := askingChat(t, true, permissionRequest("First"), permissionRequest("Second"))
			readCard(tt)
			if err := tt.Click(chat.DenyReasonName); err != nil {
				t.Fatalf("%v; texts=%q", err, tt.Texts())
			}
			tt.Key(0, ui.KeyEnter)
			if len(mb.resolvedRequests) != 0 {
				t.Fatal("Enter in the empty field answered")
			}
			if name == "Deny" || name == "Cmd+Enter" {
				tt.Compose("Use make", 8)
			} else {
				tt.Type("Use make")
			}
			tc.do(tt)
			if tc.decision == "" {
				if len(mb.resolvedRequests) != 0 {
					t.Fatalf("answers = %+v", mb.resolvedRequests)
				}
				return
			}
			if len(mb.resolvedRequests) != 1 {
				t.Fatalf("answers = %+v", mb.resolvedRequests)
			}
			if r := mb.resolvedRequests[0]; r.ID != "r1" || r.Resolution.Decision != tc.decision || r.Resolution.Note != tc.note {
				t.Errorf("answer = %+v", r)
			}
			if _, ok := tt.Find("Use make"); ok {
				t.Error("the reason stands on the next card")
			}
		})
	}
}

func TestNoReasonFieldForAnAgentThatTakesNone(t *testing.T) {
	_, _, tt := askingChat(t, false, permissionRequest("First"))
	if tt.HasText(chat.DenyReasonHint) || tt.HasText(chat.DenyReasonName) {
		t.Error("the card offers a reason that nobody would get")
	}
}

// Once the last card is answered, also with the mouse, the composer has the cursor.
func TestAnswerGivesTheCursorBack(t *testing.T) {
	question := protocol.RuntimeRequest{Kind: protocol.RequestKindClarify, Title: "Choose", Questions: []protocol.ClarifyQuestion{{ID: "q", Prompt: "Which?", Options: []protocol.ClarifyOption{{ID: "a", Label: "Left"}}}}}
	for name, tc := range map[string]struct {
		req    protocol.RuntimeRequest
		clicks []string
	}{
		"Allow":   {permissionRequest("First"), []string{"Allow"}},
		"Deny":    {permissionRequest("First"), []string{"Deny"}},
		"Confirm": {question, []string{"Left", "Confirm"}},
		"Dismiss": {question, []string{"Dismiss"}},
	} {
		t.Run(name, func(t *testing.T) {
			mb, st, tt := askingChat(t, true, permissionRequest("Before"), tc.req)
			readCard(tt)
			if err := tt.Click("Deny"); err != nil {
				t.Fatal(err)
			}
			tt.Frame()
			if tt.Focused(composerHint) || len(mb.resolvedRequests) != 1 {
				t.Fatalf("with a card left the composer took the cursor; answers %+v", mb.resolvedRequests)
			}
			readCard(tt)
			for _, label := range tc.clicks {
				if err := tt.Click(label); err != nil {
					t.Fatal(err)
				}
			}
			tt.Frame()
			tt.Frame()
			tt.Type("on it goes")
			if field, _ := tt.AccessNamed(composerHint); len(mb.resolvedRequests) != 2 || field.Value != "on it goes" {
				t.Errorf("answers %d, typing went nowhere; toasts %v", len(mb.resolvedRequests), st.Toasts)
			}
		})
	}
}

// The queue says that it is paused after a stop, a failure and a restart.
func TestQueueSaysThatItIsPaused(t *testing.T) {
	const runs = "Runs next when current turn settles"
	for name, tc := range map[string]struct {
		th     protocol.Thread
		held   bool
		paused bool
	}{
		"at work":           {protocol.Thread{Status: protocol.ThreadStatusWorking, ActiveRunID: "r", LastRunStatus: protocol.RunStatusRunning}, false, false},
		"stopped":           {protocol.Thread{Status: protocol.ThreadStatusIdle, LastRunStatus: protocol.RunStatusInterrupted}, false, true},
		"failed":            {protocol.Thread{Status: protocol.ThreadStatusError, LastRunStatus: protocol.RunStatusFailed}, false, true},
		"about to go on":    {protocol.Thread{Status: protocol.ThreadStatusIdle, LastRunStatus: protocol.RunStatusCompleted}, false, false},
		"after a restart":   {protocol.Thread{Status: protocol.ThreadStatusWorking, ActiveRunID: "r"}, true, true},
		"at a usage limit":  {protocol.Thread{Status: protocol.ThreadStatusError, LastRunStatus: protocol.RunStatusFailed, LastRunLimit: &protocol.RunLimit{Then: protocol.LimitContinues}}, false, false},
		"limit, user's say": {protocol.Thread{Status: protocol.ThreadStatusError, LastRunStatus: protocol.RunStatusFailed, LastRunLimit: &protocol.RunLimit{Then: protocol.LimitWaits}}, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			_, st, tt := cardGuardChat(t)
			tc.th.ID, tc.th.Title, tc.th.CreatedAt, tc.th.UpdatedAt = "th", "Cards", time.Now(), time.Now()
			st.UpsertThread(tc.th)
			st.QueuedMessages["th"] = []protocol.QueuedMessage{{ID: "q", ThreadID: "th", Text: "next", Mode: "queue", Held: tc.held}}
			st.TouchThreadMessages("th")
			st.Touch(state.DomainThreads, state.DomainData)
			tt.Frame()
			if tt.HasText(state.QueuePausedNote) != tc.paused || tt.HasText(runs) == tc.paused {
				t.Errorf("texts = %q", tt.Texts())
			}
		})
	}
}
