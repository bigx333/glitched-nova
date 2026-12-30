package pages

import (
	"slices"

	"glitched-nova/internal/ui/state"
)

// back returns a value to what it was, unless it has changed again since it
// was tried.
func back[V comparable](cur *V, tried, was V) { state.Back(cur, tried, was) }

// withNewest puts what was just made in front of a list, once: the hub may
// have told of it before it answered.
func withNewest[T any](list []T, made T, id func(T) string) []T {
	out := slices.Clone(list)
	if i := slices.IndexFunc(out, func(x T) bool { return id(x) == id(made) }); i >= 0 {
		out[i] = made
		return out
	}
	return append([]T{made}, out...)
}
