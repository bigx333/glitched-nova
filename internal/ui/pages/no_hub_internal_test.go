package pages

import (
	"testing"

	"glitched-nova/internal/ui/state"
)

// A setting that no hub has saved says so. A change of the window's layout,
// which SavePreferences saves, doesn't.
func TestSettingWithoutAHub(t *testing.T) {
	st := state.NewAppState(state.BaseBackend{})
	st.SavePreferences(st.Preferences)
	if len(st.Toasts) != 0 {
		t.Fatalf("layout: toasts %+v", st.Toasts)
	}
	persistPrefs(st)
	if len(st.Toasts) != 1 || st.Toasts[0].Title != "Settings not saved" {
		t.Errorf("toasts %+v", st.Toasts)
	}
}
