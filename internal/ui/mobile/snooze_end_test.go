package mobile

import (
	"fmt"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// Snoozes end on time on the phone too, one after another, with nothing else
// happening.
func TestSnoozesEndOnTimeOnThePhone(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	start := time.Unix(1_000_000, 0)
	st.Threads = nil
	for i := range 3 {
		until := start.Add(time.Duration(i+1)*10*time.Minute + 30*time.Second) // Between two looks at the clock.
		st.Threads = append(st.Threads, protocol.Thread{ID: fmt.Sprint("th-", i), Title: fmt.Sprint("Nap ", i), Status: protocol.ThreadStatusIdle, Disposition: protocol.DispositionSnoozed, SnoozedUntil: &until, UpdatedAt: start})
	}
	tt := newPhoneTester(t, st, NewShell())
	tt.Advance(40 * time.Second)
	for i := range 3 {
		if tt.HasText(fmt.Sprint("Nap ", i)) {
			t.Fatalf("Nap %d is in the inbox before its time; texts=%q", i, tt.Texts())
		}
		tt.Advance(10 * time.Minute)
		if !tt.HasText(fmt.Sprint("Nap ", i)) {
			t.Fatalf("Nap %d is not in the inbox after its time; texts=%q", i, tt.Texts())
		}
		if until := st.Threads[i].SnoozedUntil.Local().Format("Mon 3:04 PM"); tt.HasText("Until " + until) {
			t.Errorf("the row of Nap %d still says until %s", i, until)
		}
	}
}
