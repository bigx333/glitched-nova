package mobile

import (
	"testing"

	"github.com/egoist/mygo"

	"glitched-nova/internal/ui/state"
)

// The phone's own icons follow the app's look, not the phone's.
func TestPhoneBarsFollowTheTheme(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	st.ThemeMode = "dark"
	sh := NewShell()
	var got []mygo.BarStyle
	sh.setBars = func(s mygo.BarStyle) { got = append(got, s) }
	tt := newPhoneTester(t, st, sh)
	last := func(want mygo.BarStyle) {
		t.Helper()
		if len(got) == 0 || got[len(got)-1] != want {
			t.Fatalf("the bars were set to %v, not %v at last", got, want)
		}
	}
	last(mygo.BarStyleLight)
	st.ThemeMode = "light"
	st.Touch(state.DomainTheme)
	tt.Frame()
	tt.Frame()
	last(mygo.BarStyleDark)
}
