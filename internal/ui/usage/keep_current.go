package usage

import (
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// RedrawIn wakes the view when a reading expires, even if only the rings
// are visible. Open details also update countdowns and poll the hub.
func RedrawIn(st *state.AppState, now time.Time, shown []protocol.ProviderRateLimits, details bool) time.Duration {
	var wait time.Duration
	if details {
		wait = st.RateLimitRefreshIn(now, shown...)
	} else if d, ok := state.RateLimitNextChange(now, shown...); ok {
		wait = max(d, time.Second)
	}
	for _, rl := range shown {
		if rl.Unavailable == "" {
			continue
		}
		if d := graceLeft(rl, now); d > 0 && (wait == 0 || d < wait) {
			wait = d
		}
	}
	return wait
}

// KeepCurrent keeps the usage that the calling view shows current. Views read
// the returned tick to redraw for countdowns and resets. Hydration loads usage
// and streamed deltas update it, so the hub is only polled while open is true:
// that is, while the details show.
func KeepCurrent(st *state.AppState, now func() time.Time, open func() bool) *ui.Signal[uint64] {
	c := ui.Current()
	tick := ui.NewSignal(uint64(0))
	var cancel func()
	stop := func() {
		if cancel != nil {
			cancel()
			cancel = nil
		}
	}
	schedule := func(wait time.Duration) {
		cancel = c.After(wait, func() {
			cancel = nil
			tick.Update(func(v uint64) uint64 { return v + 1 })
		})
	}
	ui.OnCleanup(stop)

	type pollState struct {
		open      bool
		winActive bool
		connected bool
		hub       uint64
		dataGen   uint64
		tick      uint64
	}
	ui.Watch(func() pollState {
		return pollState{
			open:      open(),
			winActive: c.WindowActive().Get(),
			dataGen:   st.Track(state.DomainData, state.DomainConnection),
			connected: !st.HubSwitching && (st.Connection == "" || st.Connection == state.ConnConnected),
			hub:       st.HubEpoch(),
			tick:      tick.Get(),
		}
	}, func(cur, prev pollState) {
		now := now()
		stop()
		if st.HubSwitching { // The answer could still be the old hub's.
			return
		}
		// If the first load failed, nothing else may fetch until a reconnect:
		// retry here (polls back off failures) and wake for the next attempt.
		if _, failed := st.RateLimitRetryIn(now); failed && cur.winActive {
			st.PollRateLimits(now, false, false)
			if wait, failed := st.RateLimitRetryIn(now); failed {
				schedule(wait)
				return
			}
		}
		if cur.open {
			// Only poll on open, timer tick, activation, or reconnect, so that
			// synchronous PollRateLimits completions on DomainData do not
			// re-trigger themselves.
			if !prev.open || cur.tick != prev.tick || (cur.winActive && !prev.winActive) || (cur.connected && !prev.connected) || cur.hub != prev.hub {
				st.PollRateLimits(now, cur.winActive, false)
			}
		}
		if wait := RedrawIn(st, now, Reporting(st), cur.open); wait > 0 {
			schedule(wait)
		}
	})
	return tick
}
