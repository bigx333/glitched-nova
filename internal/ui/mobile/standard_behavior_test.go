package mobile

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// PHONE-01. Check the field itself as well as the bottom of a long chat.
func TestKeyboardKeepsTheFieldAndLastReplyTogether(t *testing.T) {
	_, _, tt := toolsChat(t, 390, 20, false)
	if err := tt.Focus("Message"); err != nil {
		t.Fatal(err)
	}
	tt.Type("a draft")
	tt.Frame()
	// The controls below the editor keep their space as the keyboard moves.
	field := findRect(t, tt, "Message")
	for _, bottom := range []float32{336, 260, 34} {
		tt.SetInsets(47, 0, bottom, 0)
		tt.Frame()
		tt.Frame()
		inChat(t, tt, "after the keyboard moved", "Answer 19")
		box := findRect(t, tt, "Message")
		if box.Y+box.H > 844-bottom || math.Abs(float64(box.Y-(field.Y+34-bottom))) > 1 {
			t.Errorf("inset 34 to %g moved the field from %+v to %+v", bottom, field, box)
		}
	}
}

// PHONE-02, PHONE-04, CONN-01. Return to a previously read chat without
// letting a new response from the hub supply its messages.
func TestPhoneReopensTheChatWhileReconnecting(t *testing.T) {
	st, _, tt := navPhone(t)
	history := st.ActiveMessages["n1"]
	open := func() {
		t.Helper()
		tapByLabel(t, tt, "Chat 1")
		inChat(t, tt, "on opening", "Line 39")
		if _, ok := tt.Find("Search threads"); ok {
			t.Error("the Inbox still occupies part of the phone")
		}
	}
	open()
	if err := tt.Focus("Message"); err != nil {
		t.Fatal(err)
	}
	tt.Type("a draft")
	tt.Frame()
	check := func(want int) {
		t.Helper()
		inChat(t, tt, "connection changed", "Line 39")
		if box, ok := tt.AccessNamed("Message"); !ok || box.Value != "a draft" {
			t.Errorf("draft = %q, texts %q", box.Value, tt.Texts())
		}
		if got := strings.Count(allText(tt), "Reconnecting to hub"); got != want {
			t.Errorf("got %d notices, want %d: %q", got, want, tt.Texts())
		}
	}
	st.SetConnection(state.ConnReconnecting)
	st.Touch(state.DomainConnection)
	tt.Frame()
	tt.Advance(reconnectGrace)
	tt.Frame()
	check(1)
	back(tt)
	findRect(t, tt, "Search threads")
	open()
	wantNoTexts(t, tt, "Loading messages")
	// Only now may the hub return the same history.
	st.Backend = hubAnswer{res: protocol.MessageListResult{Messages: history}}
	st.SetConnection(state.ConnConnected)
	st.Touch(state.DomainConnection)
	tt.Frame()
	tt.Frame()
	check(0)
}

// SET-01. With a conversation already on screen, only an actual report
// should put numbers on the meter, including the lower one after compaction.
func TestContextFallsAfterCompaction(t *testing.T) {
	onBothApps(t, addMessage(protocol.Message{ID: "m", Role: agent, Text: "A reply before the first usage report."}), func(t *testing.T, st *state.AppState, tt *ui.Tester) {
		findRect(t, tt, "Context not reported yet")
		for _, report := range []struct {
			used  int64
			label string
		}{
			{150_000, "Context 150K / 200K (75%)"},
			{20_000, "Context 20K / 200K (10%)"},
		} {
			st.UpdateThreadCopies(kindsThread, func(th *protocol.Thread) {
				th.ContextUsage = &protocol.ContextUsage{UsedTokens: report.used, LimitTokens: 200_000}
			})
			tt.Frame()
			findRect(t, tt, report.label)
		}
	})
}

// DIFF-01. A Git change can arrive before the hub has counted the lines.
func TestDiffCountStaysUntilTheRecountArrives(t *testing.T) {
	onBothApps(t, withThread(func(th *protocol.Thread) { th.WorktreePath = "/project" }), func(t *testing.T, st *state.AppState, tt *ui.Tester) {
		for _, step := range []struct {
			stat *protocol.DiffStat
			want string
		}{
			{&protocol.DiffStat{Additions: 12, Deletions: 3, FilesChanged: 1}, "Diff stat +12 -3"},
			{nil, "Diff stat +12 -3"},
			{&protocol.DiffStat{Additions: 4, Deletions: 1, FilesChanged: 1}, "Diff stat +4 -1"},
			{&protocol.DiffStat{}, ""},
		} {
			st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{
				Kind: protocol.DeltaGitChange, GitChange: &protocol.GitChangeDelta{WorktreePath: "/project", DiffStat: step.stat},
			}})
			tt.Frame()
			if got := diffStatLabel(tt); got != step.want {
				t.Fatalf("update %+v: got %q, want %q; texts=%q", step.stat, got, step.want, tt.Texts())
			}
		}
	})
}

// DIFF-04. The linked page follows the state of this thread's pull request.
func TestPhoneLinkedPullChangesState(t *testing.T) {
	hub, st, _, tt := linkedPhone(t)
	press(t, tt, "Thread menu")
	pressRow(t, tt, "Pull requests & issues")
	pr := hub.pulls[1]
	for _, step := range []struct {
		state protocol.PullState
		label string
	}{
		{protocol.PullStateDraft, "Draft"}, {protocol.PullStateOpen, "Open"}, {protocol.PullStateClosed, "Closed"}, {protocol.PullStateMerged, "Merged"},
	} {
		pr.State = step.state
		st.MergePulls([]protocol.PullRequest{pr})
		tt.Frame()
		if step.state == protocol.PullStateClosed {
			press(t, tt, "Show 2 merged/closed")
		}
		wantTexts(t, tt, pr.Title, step.label+" · ")
		if step.state == protocol.PullStateMerged {
			wantNoTexts(t, tt, "Closed · ")
		}
	}
}

// DIFF-02, PHONE-03. Tap a line other than the first in the hunk so a
// comment accidentally anchored at the start of the file cannot pass.
func TestPhoneSendsTheCommentOnTheTappedLine(t *testing.T) {
	hub, st, sh, tt := diffsPhone(t)
	name := openDiffsFile(st, sh, tt)
	tapLine(t, tt, 1) // the deleted line, 211 on the old side
	press(t, tt, "Comment")
	wantTexts(t, tt, name+":211")
	if err := tt.Focus("Review comment"); err != nil {
		t.Fatal(err)
	}
	tt.Type("Keep the scroll position")
	tt.Frame()
	press(t, tt, "Send comment")
	wantTexts(t, tt, "Sent · L211", "Keep the scroll position")
	if len(hub.sent) != 1 || hub.sent[0].ThreadID != "th-1" || !strings.Contains(hub.sent[0].Text, name+":211") || !strings.Contains(hub.sent[0].Text, "Keep the scroll position") {
		t.Fatalf("sent %+v", hub.sent)
	}
}

// CONN-03. The partial reply remains readable and distinguishable from
// one stopped by the user.
func TestChatKeepsTheCutOffReply(t *testing.T) {
	onBothApps(t, func(st *state.AppState, at time.Time) {
		addMessage(protocol.Message{ID: "ask", Role: user, Text: "Check the build"})(st, at)
		addMessage(protocol.Message{ID: "answer", Role: agent, RunID: "r", Text: "I found a warning in", Status: "aborted", CutOff: true})(st, at.Add(time.Second))
	}, func(t *testing.T, _ *state.AppState, tt *ui.Tester) {
		saysNow(t, tt, "after restart", true, "Check the build", "I found a warning in", "Cut off by a restart")
		saysNow(t, tt, "after restart", false, "Stopped")
	})
}
