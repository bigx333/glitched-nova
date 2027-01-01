package state

import (
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestTimesOfTheHubAreLocal(t *testing.T) {
	at := time.Now().Add(2 * time.Hour).Truncate(time.Minute)
	got := LocalTimes("Boat allows no more starts until " + protocol.UTCMinute(at) + ". Nova tries again then.")
	if want := "Boat allows no more starts until " + at.Local().Format("3:04 PM") + ". Nova tries again then."; got != want {
		t.Errorf("%q, want %q", got, want)
	}
	old := time.Now().Add(-70 * time.Hour)
	if got, want := LocalTimes(protocol.UTCMinute(old)), old.Add(time.Minute-1).Local().Format("Jan 2 3:04 PM"); !strings.Contains(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
	if text := "See 2027-99-99T00:00Z and v2027-01-01T00:00:00Z."; LocalTimes(text) != text {
		t.Errorf("%q", LocalTimes(text))
	}
	title, reason := WaitingTitle([]protocol.QueuedMessage{{ID: "a", Reason: "Until " + protocol.UTCMinute(at)}})
	if title != "Waiting for the machine to wake (1)" || strings.Contains(reason, "Z") || !strings.HasPrefix(reason, "Until ") {
		t.Errorf("%q %q", title, reason)
	}
}
