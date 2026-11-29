package theme_test

import (
	"image"
	"testing"

	"github.com/egoist/mygo/ui"

	"capy/internal/ui/theme"
)

func assertNonEmptyRGBA(t *testing.T, img *image.RGBA) {
	t.Helper()
	if img == nil {
		t.Fatal("rendered image is nil")
	}
	b := img.Bounds()
	if b.Empty() {
		t.Fatalf("rendered image has empty bounds: %v", b)
	}
	first := img.RGBAAt(b.Min.X, b.Min.Y)
	diff := 0
	for y := b.Min.Y; y < b.Max.Y; y += 4 {
		for x := b.Min.X; x < b.Max.X; x += 4 {
			if img.RGBAAt(x, y) != first {
				diff++
			}
		}
	}
	if diff == 0 {
		t.Fatalf("rendered image is completely uniform (%v); expected visible widgets", first)
	}
}

func TestPalettesAndParseHex(t *testing.T) {
	light := theme.LightPalette(ui.Color{})
	dark := theme.DarkPalette(ui.Color{})
	if light.Dark || !dark.Dark {
		t.Fatalf("unexpected dark flags: light=%v dark=%v", light.Dark, dark.Dark)
	}
	if light.Panel == dark.Panel || light.Chrome == dark.Chrome {
		t.Fatal("expected distinct light and dark panel/chrome colors")
	}

	c, ok := theme.ParseHex("#3563EB")
	if !ok || c.R != 0x35 || c.G != 0x63 || c.B != 0xEB {
		t.Fatalf("ParseHex(#3563EB) = (%v, %v)", c, ok)
	}
	c3, ok := theme.ParseHex("f0a")
	if !ok || c3.R != 0xff || c3.G != 0x00 || c3.B != 0xaa {
		t.Fatalf("ParseHex(f0a) = (%v, %v)", c3, ok)
	}
	if _, ok := theme.ParseHex("not-a-color"); ok {
		t.Fatal("expected invalid hex to fail")
	}
}

func TestSoundPlayer(t *testing.T) {
	sp := theme.NewSoundPlayer()
	names := sp.Names()
	if len(names) < 4 {
		t.Fatalf("expected built-in cues, got %v", names)
	}
	sp.SetMuted(true)
	sp.SetVolume(0.5)
	// Playing while muted is a safe non-blocking no-op in headless CI.
	sp.Play("chime")
	sp.Play("nonexistent")
}

func TestThemeComponentsRenderHeadless(t *testing.T) {
	render := func(c *ui.Context) {
		p := theme.ApplyTheme(c, c.Theme().Dark, ui.Color{})
		ui.Column(c).Fill().Background(p.Panel).Padding(16).Gap(10).Children(func() {
			theme.SectionHeader(c, "COMPONENTS", func() {
				theme.Keycap(c, "⌘K")
			})
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				theme.Icon(c, "sparkles", 16, p.Accent)
				theme.IconFilled(c, "pin", 14, p.Warning)
				theme.Spinner(c, 14, p.Accent)
				theme.ThinkingDots(c, 10, p.Accent)
				theme.Badge(c, "42", p.Accent, p.AccentSoft)
				theme.Pill(c, "checkmark", "Ready", p.Success, p.SuccessSoft)
				theme.IconButton(c, "gearshape", "Settings", true)
			})
			theme.Divider(c)
			theme.GlassPanel(c, 10).Padding(12).Children(func() {
				ui.Text(c, "Native Liquid Glass Surface").TextColor(p.Text)
			})
			theme.EmptyState(c, "folder", "No files open", "Select a file from the workspace tree.", nil)
		})
	}

	tt := ui.NewTester(render, 640, 480)
	if !tt.HasText("Native Liquid Glass Surface") {
		t.Fatalf("missing expected glass panel text; texts=%q", tt.Texts())
	}
	lightImg := tt.Image()
	assertNonEmptyRGBA(t, lightImg)

	tt.SetDark(true)
	tt.Frame()
	darkImg := tt.Image()
	assertNonEmptyRGBA(t, darkImg)

	if lightImg.RGBAAt(2, 2) == darkImg.RGBAAt(2, 2) {
		t.Fatal("expected distinct background pixels between Light and Dark themes")
	}
}
