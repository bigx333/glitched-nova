package server

import (
	"testing"
	"testing/synctest"
	"time"
)

// A question that comes twice has one note, and the end of an earlier note with
// its ID leaves a later one alone.
func TestCaptainNotesWithOneID(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pl := newPlacements()
		ask := func() {
			t.Helper()
			done, err := pl.place("vm", false, func() error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			pl.hold("vm ask", done)
		}
		notes := func(when string, want int) {
			t.Helper()
			synctest.Wait()
			pl.mu.Lock()
			defer pl.mu.Unlock()
			if got := len(pl.arrivals["vm"]); got != want {
				t.Errorf("%s: %d notes, want %d", when, got, want)
			}
		}
		ask()
		ask()
		notes("asked twice", 1)
		pl.letGo("vm ask")
		notes("done", 0)
		time.Sleep(captainMakeLimit / 2)
		ask()
		time.Sleep(captainMakeLimit/2 + time.Second)
		notes("after the first one's time", 1)
		time.Sleep(captainMakeLimit)
		notes("after its own time", 0)
	})
}
