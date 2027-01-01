package state

import (
	"time"

	"glitched-nova/internal/protocol"
)

const resetDate = "Mon, Jan 2 3:04 PM"

// LocalTimes writes the times in a text of the hub for the user. One that has passed
// gets its date, as the text may be old.
func LocalTimes(text string) string {
	return protocol.ShowMinutes(text, func(t time.Time) string {
		if now := time.Now(); t.After(now) {
			return ResetTime(t, now)
		}
		return t.Local().Format(resetDate)
	})
}

// ResetTime renders a reset moment for its distance from now: "3:40 PM"
// within a day, "Mon 9:00 AM" within six days, and "Mon, Dec 14 9:00 AM"
// further out, where a weekday alone would be ambiguous.
func ResetTime(at, now time.Time) string {
	local := at.Local()
	switch d := at.Sub(now); {
	case d < 24*time.Hour:
		return local.Format("3:04 PM")
	case d <= 6*24*time.Hour:
		return local.Format("Mon 3:04 PM")
	}
	return local.Format(resetDate)
}
