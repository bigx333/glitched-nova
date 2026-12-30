package state

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/egoist/mygo/ui"
)

// RunAsync runs work off the UI thread and then apply on it, or both at once
// when there is no window, as in tests. Without a backend it does nothing.
func (s *AppState) RunAsync(timeout time.Duration, work func(ctx context.Context) error, apply func(err error)) {
	if s == nil || s.Backend == nil || work == nil {
		return
	}
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	s.runAsync(timeout, work, func(err error) {
		if apply != nil {
			apply(err)
		}
	})
}

// InFlight holds the calls that are on their way, by name. A button whose
// call is under way is off, so a second press posts nothing twice.
type InFlight struct {
	keys map[string]bool
	rev  *ui.Signal[uint64]
}

func (f *InFlight) ensure() {
	if f.rev == nil {
		f.keys, f.rev = make(map[string]bool), ui.NewSignal(uint64(0))
	}
}

// forget has nothing under way any more, as on another hub.
func (f *InFlight) forget() {
	if !slices.Contains(slices.Collect(maps.Values(f.keys)), true) {
		return
	}
	f.keys = make(map[string]bool)
	f.rev.Set(f.rev.Peek() + 1)
}

// Has reports whether the call named key is under way.
func (f *InFlight) Has(key string) func() bool {
	f.ensure()
	return func() bool {
		_ = f.rev.Get()
		return f.keys[key]
	}
}

// Run makes the call named key, unless it is under way already. It has the names in
// also, too: it isn't made while one of those is under way, nor the other way round.
func (f *InFlight) Run(st *AppState, key string, call func(ctx context.Context) error, onDone func(err error), also ...string) {
	if st.Backend == nil {
		return
	}
	end := f.Begin(append([]string{key}, also...)...)
	if end == nil {
		return
	}
	st.RunAsync(0, call, func(err error) {
		end()
		if onDone != nil {
			onDone(err)
		}
	})
}

// Begin has calls with these names under way until end, for one that Run doesn't
// make. It returns nil if one of them is already.
func (f *InFlight) Begin(names ...string) (end func()) {
	f.ensure()
	if slices.ContainsFunc(names, func(name string) bool { return f.keys[name] }) {
		return nil
	}
	keys, rev := f.keys, f.rev // f is another one after a hub switch.
	set := func(on bool) {
		for _, name := range names {
			keys[name] = on
		}
		rev.Set(rev.Peek() + 1)
	}
	set(true)
	return func() { set(false) }
}

// RunOnHub is Run for a change that goes to the hub on screen. What comes back
// after a switch to another one is dropped.
func (f *InFlight) RunOnHub(st *AppState, key string, call func(ctx context.Context, hub Backend) error, done func(err error), also ...string) {
	hub, epoch := st.PinHub(), st.HubEpoch()
	f.Run(st, key, func(ctx context.Context) error { return call(ctx, hub) }, func(err error) {
		if epoch == st.HubEpoch() {
			done(err)
		}
	}, also...)
}

// WithNewest puts what was just made in front of a list, once: the hub may
// have told of it before it answered.
func WithNewest[T any](list []T, made T, id func(T) string) []T {
	out := slices.Clone(list)
	if i := slices.IndexFunc(out, func(x T) bool { return id(x) == id(made) }); i >= 0 {
		out[i] = made
		return out
	}
	return append([]T{made}, out...)
}
