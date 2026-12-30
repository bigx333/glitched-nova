package server

import (
	"testing"
	"testing/synctest"
	"time"
)

// A question that comes twice has one note, one that comes after its end has
// none, and the end of an earlier note with its ID leaves what came later alone.
func TestCaptainNotesWithOneID(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pl := newPlacements()
		start := time.Now()
		ask := func(when string, refused bool, want int) {
			t.Helper()
			done, err := pl.place("vm", false, func() error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			if err := pl.hold("vm ask", done); (err != nil) != refused {
				t.Errorf("asked %s: %v", when, err)
			}
			pl.mu.Lock()
			defer pl.mu.Unlock()
			if got := len(pl.arrivals["vm"]); got != want {
				t.Errorf("asked %s: %d notes, want %d", when, got, want)
			}
		}
		at := func(d time.Duration) {
			time.Sleep(time.Until(start.Add(d)))
			synctest.Wait()
		}
		ask("once", false, 1)
		ask("twice", false, 1)
		at(captainMakeLimit / 2)
		pl.letGo("vm ask")
		if pl.holds("vm ask") || pl.arriving("vm", false) {
			t.Error("the note is there after its end")
		}
		ask("after the end", true, 0)
		at(captainMakeLimit + time.Second) // The first note would have gone by itself now.
		ask("when only the first note's time is over", true, 0)
		at(captainMakeLimit*3/2 + time.Second)
		ask("much later", false, 1)
		at(captainMakeLimit * 3)
		if pl.holds("vm ask") || pl.arriving("vm", false) || len(pl.arrivals) != 0 {
			t.Error("a note that nobody let go stays")
		}

		pl.letGo("vm early")
		done, err := pl.place("vm", false, func() error { return nil })
		if err != nil || pl.hold("vm early", done) == nil || pl.arriving("vm", false) {
			t.Error("a question whose end came first has a note")
		}
	})
}
