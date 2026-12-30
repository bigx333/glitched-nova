package mobile

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// The desktop's settings fit a phone: nothing is cut at its sides, and what
// one taps is large enough.
func TestSharedSettingsFitThePhone(t *testing.T) {
	for _, slug := range []string{"general", "appearance", "notifications"} {
		st, sh, tt := navPhone(t)
		st.Preferences.BackgroundMode = theme.BgEffectImage
		sh.openPage(settingsPage(slug), "")
		tt.Frame()
		if slug == "appearance" {
			tapByLabel(t, tt, "Custom")
		}
		for _, w := range []float32{320, 390, 430} {
			tt.Resize(w, 6000) // all of it at once
			advanceFrames(tt, 300*time.Millisecond)
			seen := 0
			for _, a := range tt.AccessAll() {
				b := a.UnclippedBounds
				if b.W == 0 || b.H == 0 {
					continue
				}
				if b.X < 0 || b.X+b.W > w+0.5 {
					t.Errorf("%s, %v wide: %q (%v) is cut: %+v", slug, w, a.Name, a.Role, b)
				}
				switch a.Role {
				case ui.AccessRole(ui.RoleSwitch): // has the system's size
					seen++
				case ui.AccessRole(ui.RoleButton), ui.AccessRole(ui.RoleTextField), ui.AccessRole(ui.RoleColorWell):
					if seen++; b.W < HitMin || b.H < HitMin {
						t.Errorf("%s, %v wide: %q is %v by %v", slug, w, a.Name, b.W, b.H)
					}
				}
			}
			if seen < 5 {
				t.Fatalf("%s: only %d controls found", slug, seen)
			}
		}
	}
}

// The screen keyboard doesn't cover the text one types. MyGo scrolls the
// caret's line above it, not all of the field's box.
func TestKeyboardLeavesTheSettingsField(t *testing.T) {
	_, sh, tt := navPhone(t)
	sh.openPage(settingsPage("appearance"), "")
	tt.Frame()
	tapByLabel(t, tt, "Custom")
	tt.Resize(390, 844)
	tt.Frame()
	const field = "Surface hex"
	if err := tt.Focus(field); err != nil {
		t.Fatal(err)
	}
	advanceFrames(tt, 300*time.Millisecond)
	const keyboard = 340
	tt.SetInsets(47, 0, keyboard, 0)
	advanceFrames(tt, 300*time.Millisecond)
	b, ok := tt.Find(field)
	const halfLine = 8
	if !ok || b.Y < 47 || b.Y+b.H/2+halfLine > 844-keyboard {
		t.Fatalf("the field is at %+v, the keyboard from %v", b, 844-keyboard)
	}
}

// What one typed in a setting for one hub is gone on the next, where Save
// would write it.
func TestSettingsFormsAreOfOneHub(t *testing.T) {
	st, sh, tt := navPhone(t)
	st.CustomThemes = []protocol.CustomTheme{{ID: "custom-sea", Name: "Sea", Appearance: "dark", Tokens: map[string]string{"accent": "#112233"}}}
	for _, tc := range []struct{ page, field, tap string }{
		{machinesPage, "/var/lib/nova/worktrees", ""},
		{settingsPage("appearance"), "Custom theme name", "Custom"},
	} {
		sh.openPage(tc.page, "")
		tt.Resize(390, 6000)
		tt.Frame()
		if tc.tap != "" {
			tapByLabel(t, tt, tc.tap)
			tt.Frame()
		}
		if err := tt.Focus(tc.field); err != nil {
			t.Fatal(err)
		}
		tt.Type("typed-for-A")
		if !strings.Contains(fieldValue(tt, tc.field), "typed-for-A") {
			t.Fatalf("%s: typed text not found", tc.field)
		}
		st.ResetForHubSwitch()
		st.Touch(state.DomainConnection, state.DomainData)
		tt.Frame()
		if tc.tap != "" {
			tapByLabel(t, tt, tc.tap)
			tt.Frame()
		}
		if v := fieldValue(tt, tc.field); strings.Contains(v, "typed-for-A") || strings.Contains(v, "Sea") {
			t.Errorf("%s still has %q of the hub before", tc.field, v)
		}
	}
}

func fieldValue(tt *ui.Tester, name string) string {
	for _, a := range tt.AccessAll() {
		if a.Name == name && a.Role == ui.AccessRole(ui.RoleTextField) {
			return a.Value
		}
	}
	return "no field " + name
}
