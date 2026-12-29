package state

import (
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
)

// Snoozed reports whether th is snoozed at now. The hub keeps a snooze that
// has ended, so th.Disposition alone does not tell.
func Snoozed(th protocol.Thread, now time.Time) bool {
	return th.Disposition == protocol.DispositionSnoozed && (th.SnoozedUntil == nil || now.Before(*th.SnoozedUntil))
}

// WakeSnoozed touches DomainThreads as each snooze ends, while the view that
// calls it shows.
func (s *AppState) WakeSnoozed() {
	c := ui.Current()
	stop := func() {}
	ui.OnCleanup(func() { stop() })
	var wait func()
	wait = func() {
		stop()
		stop = func() {}
		now := c.Now()
		var next time.Time
		for _, th := range s.Threads {
			if !th.Archived && th.SnoozedUntil != nil && Snoozed(th, now) && (next.IsZero() || th.SnoozedUntil.Before(next)) {
				next = *th.SnoozedUntil
			}
		}
		if next.IsZero() {
			return
		}
		// Timers stand still while the device sleeps, so look at the clock
		// every minute.
		stop = c.After(min(next.Sub(now), time.Minute), func() {
			if c.Now().Before(next) {
				wait()
			} else {
				s.Touch(DomainThreads) // Runs the Watch below, which waits for the next one.
			}
		})
	}
	ui.Watch(func() uint64 { return s.Track(DomainThreads) }, func(_, _ uint64) { wait() })
}
