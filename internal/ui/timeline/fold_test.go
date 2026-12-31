package timeline_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/timeline"
)

// foldChat is a chat of one turn: a thought, a text, two edits in a message each,
// and an answer after 125 seconds.
func foldChat(change func(st *state.AppState, th *protocol.Thread)) *state.AppState {
	st := state.NewAppState(nil)
	at := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	msg := func(id, text string, from, to time.Duration) protocol.Message {
		return protocol.Message{ID: id, ThreadID: chat, RunID: "r", Role: protocol.RoleAssistant, Status: "complete", Text: text, CreatedAt: at.Add(from), UpdatedAt: at.Add(to)}
	}
	first := msg("m1", "I look.", 0, 20*time.Second)
	first.Reasoning = "Hm."
	st.ActiveMessages[chat] = []protocol.Message{
		{ID: "u1", ThreadID: chat, Role: protocol.RoleUser, Status: "complete", Text: "Go", CreatedAt: at},
		first, msg("m2", "Now the other.", 20*time.Second, time.Minute), msg("m3", "Done.", time.Minute, 125*time.Second),
	}
	edit := func(id, message string) protocol.TurnItem {
		return protocol.TurnItem{ID: id, ThreadID: chat, MessageID: message, RunID: "r", Kind: protocol.TurnItemFileEdit, Phase: protocol.TurnPhaseDone, TouchedPaths: []string{id + ".go"}, CreatedAt: at, Place: &protocol.Place{Text: 100, Thought: 100}}
	}
	st.ActiveTurnItems[chat] = []protocol.TurnItem{edit("a", "m1"), edit("b", "m2")}
	th := protocol.Thread{ID: chat, Status: protocol.ThreadStatusIdle}
	if change != nil {
		change(st, &th)
	}
	st.UpsertThread(th)
	return st
}

func shown(st *state.AppState, open bool) string {
	th, _ := st.FindThread(chat)
	msgs := st.MessagesFor(chat)
	var out []string
	for _, e := range timeline.Shown(timeline.Rows(st, chat, th), func(string) bool { return open }) {
		switch e.Kind {
		case timeline.KindTurn:
			what, _ := timeline.TurnWork(e)
			out = append(out, "("+e.Title+", "+what+")")
		case timeline.KindUserMessage:
			out = append(out, "> "+msgs[e.MessageIdx].Text)
		case timeline.KindAgentMessage:
			if s := e.Part.Text(msgs[e.MessageIdx]); s != "" {
				out = append(out, s)
			}
		case timeline.KindThinking:
			out = append(out, "~")
		case timeline.KindActivityCluster:
			out = append(out, "["+e.Items[0].ID+"]")
		case timeline.KindDiffCard:
			out = append(out, "{"+strings.Join(e.DiffPaths, " ")+"}")
		}
	}
	return strings.Join(out, " ")
}

func TestFinishedTurnFolds(t *testing.T) {
	compacted := protocol.Message{ID: "s1", ThreadID: chat, Role: protocol.RoleSystem, Status: "complete", Text: "Compacted", Parts: []protocol.ContentPart{{Type: protocol.PartCompact}}}
	const line = "(Worked for 2m 05s, Edited 2 files)"
	const all = "~ I look. [a] {a.go} Now the other. [b] {b.go} Done."
	for _, tc := range []struct {
		name         string
		change       func(st *state.AppState, th *protocol.Thread)
		closed, open string
	}{
		{"finished", nil, "> Go " + line + " {a.go b.go} Done.", "> Go " + line + " " + all},
		{"goes on", func(_ *state.AppState, th *protocol.Thread) {
			th.Status, th.ActiveRunID = protocol.ThreadStatusWorking, "r"
		}, "> Go " + all, ""},
		{"waits for work in the background", func(_ *state.AppState, th *protocol.Thread) {
			th.Status = protocol.ThreadStatusBackground
		}, "> Go " + all, ""},
		{"stopped", func(st *state.AppState, _ *protocol.Thread) {
			st.ActiveMessages[chat][3].Status = "aborted"
		}, "> Go " + all, ""},
		{"compacted while idle", func(st *state.AppState, _ *protocol.Thread) {
			st.ActiveMessages[chat] = append(st.ActiveMessages[chat], compacted)
		}, "> Go " + line + " {a.go b.go} Done.", "> Go " + line + " " + all},
		{"compacted as it waits", func(st *state.AppState, th *protocol.Thread) {
			st.ActiveMessages[chat] = append(st.ActiveMessages[chat], compacted)
			th.Status = protocol.ThreadStatusBackground
		}, "> Go " + all, ""},
		{"stopped as it waited", func(_ *state.AppState, th *protocol.Thread) {
			th.LastRunStatus = protocol.RunStatusInterrupted
		}, "> Go " + all, ""},
		{"a call failed on the way", func(st *state.AppState, _ *protocol.Thread) {
			st.ActiveTurnItems[chat][0].Phase = protocol.TurnPhaseFailed
		}, "> Go (Worked for 2m 05s, Edited 2 files · 1 failed) {a.go b.go} Done.", ""},
		{"only calls", func(st *state.AppState, _ *protocol.Thread) {
			for i := range st.ActiveMessages[chat][1:] {
				st.ActiveMessages[chat][1+i].Text, st.ActiveMessages[chat][1+i].Reasoning = "", ""
			}
		}, "> Go (Worked for 2m 05s, Edited 2 files) {a.go b.go}", ""},
		{"a helper still works", func(st *state.AppState, _ *protocol.Thread) {
			st.ActiveTurnItems[chat][0].Phase = protocol.TurnPhaseRunning
		}, "> Go " + all, ""},
		{"at once", func(st *state.AppState, _ *protocol.Thread) {
			for i := range st.ActiveMessages[chat] {
				st.ActiveMessages[chat][i].UpdatedAt = st.ActiveMessages[chat][i].CreatedAt
				st.ActiveMessages[chat][i].CreatedAt = st.ActiveMessages[chat][0].CreatedAt
				st.ActiveMessages[chat][i].UpdatedAt = st.ActiveMessages[chat][0].CreatedAt
			}
		}, "> Go " + all, ""},
		{"with a message in the middle", func(st *state.AppState, _ *protocol.Thread) {
			msgs := st.ActiveMessages[chat]
			st.ActiveMessages[chat] = slices.Insert(msgs, 2, protocol.Message{ID: "u2", ThreadID: chat, Role: protocol.RoleUser, Status: "complete", Text: "And b", CreatedAt: msgs[2].CreatedAt})
		}, "> Go (Worked for 20s, Edited a file) I look. {a.go} > And b (Worked for 1m 45s, Edited a file) {b.go} Done.", ""},
		{"the next turn goes on", func(st *state.AppState, th *protocol.Thread) {
			st.ActiveMessages[chat] = append(st.ActiveMessages[chat], protocol.Message{ID: "u2", ThreadID: chat, Role: protocol.RoleUser, Status: "complete", Text: "More", CreatedAt: st.ActiveMessages[chat][3].UpdatedAt})
			th.Status = protocol.ThreadStatusWorking
		}, "> Go " + line + " {a.go b.go} Done. > More", ""},
	} {
		st := foldChat(tc.change)
		if got := shown(st, false); got != tc.closed {
			t.Errorf("%s: shows\n %s, want\n %s", tc.name, got, tc.closed)
		}
		if got := shown(st, true); tc.open != "" && got != tc.open {
			t.Errorf("%s: open, shows\n %s, want\n %s", tc.name, got, tc.open)
		}
	}
}

func TestFormatElapsed(t *testing.T) {
	for d, want := range map[time.Duration]string{
		-time.Second: "0s", 12*time.Second + 900*time.Millisecond: "12s", 125 * time.Second: "2m 05s", 3720 * time.Second: "1h 02m", 26 * time.Hour: "26h 00m",
	} {
		if got := timeline.FormatElapsed(d); got != want {
			t.Errorf("%v is %q, want %q", d, got, want)
		}
	}
}

func TestRetryTitle(t *testing.T) {
	for want, r := range map[string]protocol.ProviderRetry{
		"Provider is overloaded, retry 2 of 10": {Attempt: 2, Of: 10, Status: 529},
		"Provider limits requests, retry 1":     {Attempt: 1, Status: 429},
		"Provider doesn't answer, trying again": {},
	} {
		if got := timeline.RetryTitle(r); got != want {
			t.Errorf("%+v is %q, want %q", r, got, want)
		}
	}
}

func TestStoppedCallIsNoFailure(t *testing.T) {
	stopped := protocol.TurnItem{Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseFailed, Error: protocol.ToolStopped}
	if s := timeline.ToolFailure(stopped); s != "" {
		t.Errorf("a stopped call failed: %q", s)
	}
	if got := timeline.Stats([]protocol.TurnItem{stopped}); got.Failed != 0 || got.Label() != "Ran a command · 1 stopped" {
		t.Errorf("a stopped call counts as %+v, %q", got, got.Label())
	}
}
