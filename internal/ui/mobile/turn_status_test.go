package mobile

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/timeline"
)

// onBothApps runs a test on the desktop's chat and on the phone's.
func onBothApps(t *testing.T, add func(*state.AppState, time.Time), test func(t *testing.T, st *state.AppState, tt *ui.Tester)) {
	for name, open := range map[string]func(*testing.T, float32, ...messageKind) *ui.Tester{"desktop": desktopKinds, "phone": phoneKinds} {
		t.Run(name, func(t *testing.T) {
			var st *state.AppState
			tt := open(t, 900, messageKind{name: "x", add: func(s *state.AppState, at time.Time) {
				st = s
				add(s, at)
			}})
			test(t, st, tt)
		})
	}
}

func saysNow(t *testing.T, tt *ui.Tester, when string, there bool, wants ...string) {
	t.Helper()
	texts := strings.Join(tt.Texts(), "\n")
	for _, w := range wants {
		if strings.Contains(texts, w) != there {
			t.Errorf("%s: shows %q is %v, want %v; texts=%q", when, w, !there, there, tt.Texts())
		}
	}
}

func TestWorkingSignTellsTheTime(t *testing.T) {
	onBothApps(t, func(st *state.AppState, at time.Time) {
		started := at.Add(3*time.Minute + 25*time.Second) // 2m 05s ago
		withThread(func(th *protocol.Thread) {
			th.Status, th.ActiveRunID, th.LastRunStartedAt = protocol.ThreadStatusWorking, "r", &started
		})(st, at)
	}, func(t *testing.T, st *state.AppState, tt *ui.Tester) {
		saysNow(t, tt, "at first", true, state.WorkingTitle, "2m 05s")
		// Within a second of the real time, as the clock goes on each second.
		clockNow := func() (string, ui.Rect, bool) {
			for _, late := range []time.Duration{0, time.Second} {
				th, _ := st.FindThread(kindsThread)
				text := timeline.FormatElapsed(tt.Now().Sub(*th.LastRunStartedAt) - late)
				if r, ok := tt.Find(text); ok {
					return text, r, true
				}
			}
			return "", ui.Rect{}, false
		}
		advanceFrames(tt, 3*time.Second)
		saysNow(t, tt, "seconds later", false, "2m 05s")
		title, _ := tt.Find(state.WorkingTitle)
		_, clock, ok := clockNow()
		if gap := clock.X - title.X - title.W; !ok || gap < 0 || gap > 20 {
			t.Errorf("the time is at %v, not beside the title at %v", clock, title)
		}
		withThread(func(th *protocol.Thread) { th.Retry = &protocol.ProviderRetry{Attempt: 2, Of: 10, Status: 529} })(st, time.Time{})
		advanceFrames(tt, 100*time.Millisecond)
		saysNow(t, tt, "while the provider is overloaded", true, "Provider is overloaded, retry 2 of 10")
		if _, _, ok := clockNow(); !ok {
			t.Errorf("no time beside the retry; texts=%q", tt.Texts())
		}
		withThread(func(th *protocol.Thread) { th.Retry = nil })(st, time.Time{})
		advanceFrames(tt, 100*time.Millisecond)
		saysNow(t, tt, "once it answers", true, state.WorkingTitle)
		withThread(func(th *protocol.Thread) { th.WaitsForUpdate = true })(st, time.Time{})
		advanceFrames(tt, 100*time.Millisecond)
		th, _ := st.FindThread(kindsThread)
		saysNow(t, tt, "while its CLI is updated", true, "Waiting for the update of "+st.ProviderName(th.ProviderID))
		withThread(func(th *protocol.Thread) { th.WaitsForUpdate = false })(st, time.Time{})
		advanceFrames(tt, 100*time.Millisecond)
		saysNow(t, tt, "after the update", true, state.WorkingTitle)
	})
}

// BACK-02. The list stays until the last task has finished.
func TestBackgroundWorkHasNames(t *testing.T) {
	onBothApps(t, func(st *state.AppState, at time.Time) {
		withThread(func(th *protocol.Thread) {
			th.Status = protocol.ThreadStatusBackground
			th.Background = []protocol.BackgroundTask{{Name: "full suite", StartedAt: at}, {StartedAt: at.Add(5 * time.Minute)}}
		})(st, at)
	}, func(t *testing.T, st *state.AppState, tt *ui.Tester) {
		saysNow(t, tt, "two tasks", true, state.BackgroundTitle, "full suite", "5m 30s", "Unnamed task", "30s", "Stop")
		withThread(func(th *protocol.Thread) { th.Background = th.Background[1:] })(st, time.Time{})
		advanceFrames(tt, 2*time.Second)
		saysNow(t, tt, "one is done", false, "full suite")
		saysNow(t, tt, "one is done", true, "Unnamed task", "Stop")
		saysNow(t, tt, "seconds later", false, "30s")
		st.UpdateThreadCopies(kindsThread, func(th *protocol.Thread) {
			th.Background = nil
			th.Status = protocol.ThreadStatusIdle
		})
		tt.Frame()
		saysNow(t, tt, "both done", false, "Waiting for background work", "Unnamed task", "Stop")
	})
}

func TestStoppedCommandDidNotFail(t *testing.T) {
	onBothApps(t, addItem(protocol.TurnItem{Kind: protocol.TurnItemCommand, ToolName: "Bash", InputSummary: "make", Phase: protocol.TurnPhaseFailed, Error: protocol.ToolStopped}), func(t *testing.T, _ *state.AppState, tt *ui.Tester) {
		const line = "Ran a command · 1 stopped"
		if err := tt.Click(line); err != nil {
			t.Fatalf("%v; texts=%q", err, tt.Texts())
		}
		advanceFrames(tt, time.Second)
		saysNow(t, tt, "open", true, "stopped")
		saysNow(t, tt, "open", false, "failed", "exit")
	})
}

// A finished turn is one line, which opens to all of it. The search finds what it
// hides, and closes it again.
func TestFinishedTurnOpens(t *testing.T) {
	onBothApps(t, func(st *state.AppState, at time.Time) {
		for i, text := range []string{"Zebra first.", "The answer."} {
			addMessage(protocol.Message{ID: "m" + text[:1], RunID: "r", Role: agent, Text: text})(st, at.Add(time.Duration(i)*time.Minute))
		}
		addItem(protocol.TurnItem{MessageID: "mZ-x", RunID: "r", Kind: protocol.TurnItemCommand, ToolName: "Bash", InputSummary: "make"})(st, at)
	}, func(t *testing.T, st *state.AppState, tt *ui.Tester) {
		const line = "Worked for 1m 00s · Ran a command"
		saysNow(t, tt, "closed", true, "The answer.")
		saysNow(t, tt, "closed", false, "Zebra")
		press := func() {
			t.Helper()
			if err := tt.Click(line); err != nil {
				t.Fatalf("%v; texts=%q", err, tt.Texts())
			}
			advanceFrames(tt, time.Second)
		}
		press()
		saysNow(t, tt, "open", true, "Zebra first.", "Ran a command", "The answer.")
		press()
		saysNow(t, tt, "closed again", false, "Zebra")

		if strings.HasSuffix(t.Name(), "phone") {
			findOnPhone(t, tt, "zebra")
		} else {
			tt.Key(ui.Cmd, ui.KeyF)
			advanceFrames(tt, time.Second)
			tt.Type("zebra")
			advanceFrames(tt, time.Second)
		}
		saysNow(t, tt, "found", true, "Zebra first.", "1 of 1")
		tt.Key(0, ui.KeyEscape)
		advanceFrames(tt, time.Second)
		saysNow(t, tt, "after the search", false, "Zebra")

		st.JumpToMessage(kindsThread, "mZ-x")
		advanceFrames(tt, time.Second)
		saysNow(t, tt, "after a link to it", true, "Zebra first.")
	})
}

// A turn folds as it ends, but not under someone who reads it.
func TestTurnFoldsOnlyAtTheEnd(t *testing.T) {
	for _, reads := range []bool{false, true} {
		onBothApps(t, func(st *state.AppState, at time.Time) {
			addMessage(protocol.Message{ID: "mL", RunID: "r", Role: agent, Text: strings.Repeat("Long line.\n\n", 80)})(st, at)
			addMessage(protocol.Message{ID: "mA", RunID: "r", Role: agent, Text: strings.Repeat("The answer.\n\n", 80)})(st, at.Add(time.Minute))
			withThread(func(th *protocol.Thread) { th.Status, th.ActiveRunID = protocol.ThreadStatusWorking, "r" })(st, at)
		}, func(t *testing.T, st *state.AppState, tt *ui.Tester) {
			advanceFrames(tt, time.Second)
			if reads {
				tt.Scroll(ui.Point{X: 200, Y: 400}, 0, -6000)
				advanceFrames(tt, time.Second)
				saysNow(t, tt, "scrolled up", true, "Long line.")
			}
			withThread(func(th *protocol.Thread) { th.Status, th.ActiveRunID = protocol.ThreadStatusIdle, "" })(st, time.Time{})
			advanceFrames(tt, time.Second)
			if reads {
				saysNow(t, tt, "ended while read", true, "Long line.")
				return
			}
			saysNow(t, tt, "ended", true, "The answer.")
			tt.Scroll(ui.Point{X: 200, Y: 400}, 0, -20000)
			advanceFrames(tt, time.Second)
			saysNow(t, tt, "ended, at the start", true, "Worked for 1m 00s")
			saysNow(t, tt, "ended, at the start", false, "Long line.")
		})
	}
}

// A closed thought shows its first four lines, and a button only if there is more.
func TestLongThoughtOffersAllOfIt(t *testing.T) {
	const rest = "the end of it"
	for name, tc := range map[string]struct {
		thought string
		more    bool
	}{
		"four lines": {"one\n\ntwo\nthree\nfour", false},
		"five lines": {"one\n\ntwo\nthree\nfour\nfive\n" + rest, true},
		"wraps":      {strings.Repeat("a long line that has to wrap ", 60) + "\n1\n2\n3\n4\n" + rest, true},
		"one line":   {strings.Repeat("a long line that has to wrap ", 60), true},
	} {
		t.Run(name, func(t *testing.T) {
			onBothApps(t, addMessage(protocol.Message{ID: "a", Role: agent, Text: "Answered", Reasoning: tc.thought}), func(t *testing.T, _ *state.AppState, tt *ui.Tester) {
				saysNow(t, tt, "closed", tc.more, chat.ShowAll)
				saysNow(t, tt, "closed", false, rest)
				if !tc.more {
					return
				}
				if err := tt.Focus(chat.ShowAll); err != nil {
					t.Fatal(err)
				}
				tt.Key(0, ui.KeyEnter)
				advanceFrames(tt, time.Second)
				if !tt.Focused("Thinking") {
					t.Error("the keyboard loses its place")
				}
				saysNow(t, tt, "open", false, chat.ShowAll)
				if strings.Contains(tc.thought, rest) {
					saysNow(t, tt, "open", true, rest)
				}
				if err := tt.Click("Thinking"); err != nil {
					t.Fatal(err)
				}
				advanceFrames(tt, time.Second)
				saysNow(t, tt, "closed again", true, chat.ShowAll)
			})
		})
	}
}
