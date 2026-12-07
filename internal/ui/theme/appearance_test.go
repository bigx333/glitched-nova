package theme_test

import (
	"image/color"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
)

func rgbOf(c s.Color) color.RGBA { return color.RGBA{c.R, c.G, c.B, 255} }

// A mounted field follows the window from Light to Dark: its fill is the
// card of the appearance showing, not the one it was made in.
func TestFieldFillFollowsAppearance(t *testing.T) {
	query := ui.NewSignal("")
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(16)).Children(func() {
			theme.Field(query, theme.FieldSpec{}).Key("q").Label("Query").Style(s.Width(240))
		})
	}, 320, 120)
	fill := func() color.RGBA {
		t.Helper()
		r, ok := tt.Find("Query")
		if !ok {
			t.Fatalf("no field; texts=%q", tt.Texts())
		}
		px := tt.Image().RGBAAt(int(r.X+r.W-6), int(r.Y+r.H/2))
		px.A = 255
		return px
	}
	if got, want := fill(), rgbOf(theme.LightPalette(s.Color{}).Card); got != want {
		t.Fatalf("light field fill = %v, want %v", got, want)
	}
	tt.SetDark(true)
	tt.Advance(time.Second) // let a theme cross-fade settle
	if got, want := fill(), rgbOf(theme.DarkPalette(s.Color{}).Card); got != want {
		t.Fatalf("dark field fill = %v, want %v (stuck on the Light card)", got, want)
	}
}

// ApplySystemTheme returns the palette of the theme it leaves showing, read
// after SetThemes chose it, not the one shown before.
func TestApplySystemThemeReturnsThePaletteShowing(t *testing.T) {
	mode := ui.NewSignal("dark")
	var got theme.Palette
	var showingDark bool
	tt := ui.NewTester(func() {
		ui.Watch(mode.Get, func(m, _ string) {
			if m == "dark" {
				got = theme.ApplyThemeWithOverrides(true, theme.Overrides{})
			} else {
				got = theme.ApplySystemTheme(theme.Overrides{})
			}
			showingDark = ui.Current().Theme().Dark
		})
	}, 120, 80)
	if !got.Dark {
		t.Fatal("explicit Dark returned a Light palette")
	}
	mode.Set("system")
	tt.Frame()
	if got.Dark != showingDark {
		t.Fatalf("system palette Dark=%v, window theme Dark=%v", got.Dark, showingDark)
	}
}

// Mounted CardButton, Button, ListRow, and Chip controls follow Light <-> Dark
// live without being remounted (regression check for Settings Appearance theme cards).
func TestMountedThemeControlsFollowAppearance(t *testing.T) {
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(16), s.Gap(8)).Children(func() {
			theme.CardButton("card-btn").Style(s.Width(200), s.Height(48)).Label("Theme Card").Children(func() {
				theme.Label(theme.BodyStrong, "Glitched", s.Color{})
			})
			theme.Button("sec-btn", theme.ButtonSpec{Variant: theme.ButtonSecondary, Label: "Secondary"})
			theme.ListRow("sel-row", theme.ListRowSpec{Selected: true}).Label("Selected Row").Children(func() {
				ui.Text("Row")
			})
			theme.NeutralChip("Chip")
		})
	}, 320, 260)

	sampleRight := func(name string) color.RGBA {
		t.Helper()
		r, ok := tt.Find(name)
		if !ok {
			t.Fatalf("control %q missing; texts=%q", name, tt.Texts())
		}
		px := tt.Image().RGBAAt(int(r.X+r.W-4), int(r.Y+r.H/2))
		px.A = 255
		return px
	}

	if got, want := sampleRight("Theme Card"), rgbOf(theme.LightPalette(s.Color{}).Card); got != want {
		t.Fatalf("light CardButton fill = %v, want %v", got, want)
	}
	if got, want := sampleRight("Secondary"), rgbOf(theme.LightPalette(s.Color{}).Card); got != want {
		t.Fatalf("light ButtonSecondary fill = %v, want %v", got, want)
	}

	tt.SetDark(true)
	tt.Advance(time.Second)

	if got, want := sampleRight("Theme Card"), rgbOf(theme.DarkPalette(s.Color{}).Card); got != want {
		t.Fatalf("dark CardButton fill = %v, want %v (stuck on Light)", got, want)
	}
	if got, want := sampleRight("Secondary"), rgbOf(theme.DarkPalette(s.Color{}).Card); got != want {
		t.Fatalf("dark ButtonSecondary fill = %v, want %v (stuck on Light)", got, want)
	}

	tt.SetDark(false)
	tt.Advance(time.Second)

	if got, want := sampleRight("Theme Card"), rgbOf(theme.LightPalette(s.Color{}).Card); got != want {
		t.Fatalf("re-light CardButton fill = %v, want %v (stuck on Dark)", got, want)
	}
	if got, want := sampleRight("Secondary"), rgbOf(theme.LightPalette(s.Color{}).Card); got != want {
		t.Fatalf("re-light ButtonSecondary fill = %v, want %v (stuck on Dark)", got, want)
	}
}
