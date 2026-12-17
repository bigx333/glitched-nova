package state_test

import (
	"testing"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// Only wallpaper effects shine through Home and Chat. Tide is told apart
// on its own, so Chat keeps its opaque canvas and scroll edge under it.
func TestCanvasBackgroundExcludesTide(t *testing.T) {
	for mode, want := range map[string][2]bool{
		"":                   {false, true},
		theme.BgEffectTide:   {false, true},
		theme.BgEffectColor:  {false, false},
		theme.BgEffectWind:   {true, false},
		theme.BgEffectAurora: {true, false},
		theme.BgEffectImage:  {true, false},
	} {
		st := state.NewAppState(nil)
		st.Preferences.BackgroundMode = mode
		if got := [2]bool{st.HasCanvasBackground(), st.IsTideBackground()}; got != want {
			t.Errorf("mode %q: canvas, tide = %v, want %v", mode, got, want)
		}
	}
}
