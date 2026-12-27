package shell

import (
	"testing"

	"glitched-nova/internal/ui/state"
)

// A prompt typed in the palette starts a thread as it was typed, without
// the palette's own filters (54).
func TestPalettePromptIsAsTyped(t *testing.T) {
	st := state.NewAppState(nil)
	for query, want := range map[string]string{
		"Fix README.md in API":               "Fix README.md in API",
		"Fix project:web HTTP://Example.Com": "Fix HTTP://Example.Com",
		"https://x.dev/a":                    "https://x.dev/a", // (233)
		"see main.go:12 at 12:30":            "see main.go:12 at 12:30",
	} {
		for _, it := range buildPaletteItemsForQuery(st, query) {
			if it.ID == "quick-new-thread" {
				it.Run()
			}
		}
		if got := st.CommandPalette.ComposeDraft; got != want {
			t.Errorf("%q starts with %q, want %q", query, got, want)
		}
	}
}
