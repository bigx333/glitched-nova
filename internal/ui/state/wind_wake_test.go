package state_test

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// Composer keystrokes wake the wind through their own signal: they must not
// rebuild everything that follows the theme, and do nothing with the wind off.
func TestWakeWindWakesOnlyWindReaders(t *testing.T) {
	st := state.NewAppState(nil)
	st.Preferences.BackgroundMode = theme.BgEffectWind
	themeRuns, windRuns := 0, 0
	tt := ui.NewTester(func() {
		ui.Watch(func() uint64 { return st.Track(state.DomainTheme) }, func(_, _ uint64) { themeRuns++ })
		ui.Watch(st.TrackWindWake, func(_, _ uint64) { windRuns++ })
	}, 80, 60)
	themeRuns, windRuns = 0, 0

	st.WakeWind()
	tt.Frame()
	if themeRuns != 0 || windRuns != 1 {
		t.Fatalf("wind on: theme runs = %d, wind runs = %d, want 0 and 1", themeRuns, windRuns)
	}

	st.Preferences.BackgroundMode = theme.BgEffectColor
	seq := st.WindWakeSeq
	st.WakeWind()
	tt.Frame()
	if themeRuns != 0 || windRuns != 1 || st.WindWakeSeq != seq {
		t.Fatalf("wind off: theme runs = %d, wind runs = %d, seq %d -> %d, want no change", themeRuns, windRuns, seq, st.WindWakeSeq)
	}
}
