package pages

import (
	"glitched-nova/internal/ui/state"
)

// back returns a value to what it was, unless it has changed again since it
// was tried.
func back[V comparable](cur *V, tried, was V) { state.Back(cur, tried, was) }
