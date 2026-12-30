package state

import (
	"context"
	"slices"

	"github.com/egoist/mygo/ui"
)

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
	f.ensure()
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

// Run makes the call named key, unless it is under way already.
func (f *InFlight) Run(s *AppState, key string, call func(ctx context.Context) error, onDone func(err error)) {
	f.ensure()
	if f.keys[key] || s.Backend == nil {
		return
	}
	keys, rev := f.keys, f.rev // f is another one after a hub switch.
	set := func(on bool) {
		keys[key] = on
		rev.Set(rev.Peek() + 1)
	}
	set(true)
	s.runAsync(issueTimeout, call, func(err error) {
		set(false)
		if onDone != nil {
			onDone(err)
		}
	})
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
