package theme_test

import (
	"image/color"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
)

// A mounted field follows the window from Light to Dark and back: its fill
// repaints for the appearance showing, not the one it was made in.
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
	light := fill()
	tt.SetDark(true)
	tt.Advance(time.Second) // let a theme cross-fade settle
	if dark := fill(); dark == light {
		t.Fatalf("field fill stayed %v after switching to Dark", dark)
	}
	tt.SetDark(false)
	tt.Advance(time.Second)
	if got := fill(); got != light {
		t.Fatalf("field fill = %v after returning to Light, want %v", got, light)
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

	controls := []string{"Theme Card", "Secondary"}
	light := map[string]color.RGBA{}
	for _, name := range controls {
		light[name] = sampleRight(name)
	}

	tt.SetDark(true)
	tt.Advance(time.Second)
	for _, name := range controls {
		if got := sampleRight(name); got == light[name] {
			t.Fatalf("%s fill stayed %v after switching to Dark (stuck on Light)", name, got)
		}
	}

	tt.SetDark(false)
	tt.Advance(time.Second)
	for _, name := range controls {
		if got := sampleRight(name); got != light[name] {
			t.Fatalf("%s fill = %v after returning to Light, want %v (stuck on Dark)", name, got, light[name])
		}
	}
}
