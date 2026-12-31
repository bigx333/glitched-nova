package chat

import (
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func TestLimitNoticeSaysWhatIsTrue(t *testing.T) {
	now := time.Date(2026, 5, 4, 12, 0, 0, 0, time.UTC)
	soon, past := now.Add(3*time.Hour), now.Add(-time.Minute)
	clock := func(at, _ time.Time) string { return at.Format("3:04 PM") }
	const reached, reset = "Claude Code: usage limit reached", "The Claude Code usage limit has reset."
	for _, tc := range []struct {
		at           *time.Time
		then         protocol.LimitThen
		text, button string
	}{
		{&soon, protocol.LimitContinues, reached + " · continues at 3:00 PM", CancelAtReset},
		{&soon, protocol.LimitWaits, reached + " · resets 3:00 PM", ContinueAtReset},
		{&soon, protocol.LimitForUser, reached + " · resets 3:00 PM", Continue},
		{&soon, protocol.LimitOtherLogin, reached + " · resets 3:00 PM", Continue},
		{&soon, protocol.LimitAsleep, reached + " · resets 3:00 PM, then continues once its machine is awake", CancelAtReset},
		{&past, protocol.LimitContinues, reset + " This chat continues soon.", Continue},
		{&past, protocol.LimitWaits, reset, Continue},
		{&past, protocol.LimitForUser, reset, Continue},
		{&past, protocol.LimitOtherLogin, reset + " The account may be another one now, so this chat waits for you.", Continue},
		{&past, protocol.LimitAsleep, reset + " This chat continues once its machine is awake.", Continue},
		{nil, protocol.LimitContinues, reached, Continue}, // Without a time nothing goes on by itself.
		{&soon, "from a later hub", reached + " · resets 3:00 PM", Continue},
	} {
		st := state.NewAppState(&continueHub{})
		st.Connection = state.ConnConnected
		th := protocol.Thread{ID: tid, Status: protocol.ThreadStatusError, LastRunStatus: protocol.RunStatusFailed, LastRunLimit: &protocol.RunLimit{RunID: "r1", ResetsAt: tc.at, Then: tc.then}}
		st.ShowThreads([]protocol.Thread{th})
		n, ok := LimitOf(st, tid, "Claude Code", now, clock)
		if !ok || n.Text != tc.text || n.Button != tc.button || (n.Press == nil) != (tc.button == "") {
			t.Errorf("%s at %v: %v, %q with %q, want %q with %q", tc.then, tc.at, ok, n.Text, n.Button, tc.text, tc.button)
		}
		for name, change := range map[string]func(*protocol.Thread){
			"an older hub": func(th *protocol.Thread) { th.LastRunLimit = nil },
			"at work":      func(th *protocol.Thread) { th.Status, th.ActiveRunID = protocol.ThreadStatusWorking, "r2" },
			"archived":     func(th *protocol.Thread) { th.Archived = true },
		} {
			other := th
			change(&other)
			st.ShowThreads([]protocol.Thread{other})
			if n, ok := LimitOf(st, tid, "Claude Code", now, clock); ok {
				t.Errorf("%s: it says %q", name, n.Text)
			}
		}
	}
}
