package theme

import (
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Inks that can't be told apart in one appearance must be one color in the other
// too, or a text could follow the wrong one.
func TestInksAreToldApart(t *testing.T) {
	light, dark := LightPalette(style.Color{}), DarkPalette(style.Color{})
	for i, a := range inks {
		for j, b := range inks[:i] {
			if (a(light) == b(light)) != (a(dark) == b(dark)) {
				t.Errorf("inks %d and %d are the same in one appearance only", j, i)
			}
			if a(light) == b(dark) || a(dark) == b(light) {
				t.Errorf("ink %d of one appearance is ink %d of the other", j, i)
			}
		}
	}
}

func TestFollowKeepsToTheTheme(t *testing.T) {
	light, dark := LightPalette(style.Color{}), DarkPalette(style.Color{})
	var fromLight, fromDark func() style.Color
	tt := ui.NewTester(func() {
		ApplyTheme(false, style.Color{})
		fromLight, _ = Follow(light.TextSecondary)
		fromDark, _ = Follow(dark.DangerInk)
		if _, ok := Follow(style.Hex("#123456")); ok {
			t.Error("a color that isn't the theme's follows it")
		}
		ui.Button("Dark").OnClick(func() { ApplyTheme(true, style.Color{}) })
	}, 200, 200)
	check := func(p Palette) {
		t.Helper()
		if got := []style.Color{fromLight(), fromDark()}; got[0] != p.TextSecondary || got[1] != p.DangerInk {
			t.Errorf("dark %v: %v", p.Dark, got)
		}
	}
	check(light)
	if err := tt.Click("Dark"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	check(dark)
}

func BenchmarkFollow(b *testing.B) {
	p := LightPalette(style.Color{})
	ui.NewTester(func() {
		for b.Loop() {
			ink, _ := Follow(p.DiffDel)
			ink()
		}
	}, 10, 10)
}
