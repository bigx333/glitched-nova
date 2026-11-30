package theme_test

import (
	"image"
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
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

func TestPalettesAccentsAndParseHex(t *testing.T) {
	light := theme.LightPalette(ui.Color{})
	dark := theme.DarkPalette(ui.Color{})
	if light.Dark || !dark.Dark {
		t.Fatalf("unexpected dark flags: light=%v dark=%v", light.Dark, dark.Dark)
	}
	if light.Panel == dark.Panel || light.Chrome == dark.Chrome {
		t.Fatal("expected distinct light and dark panel/chrome colors")
	}
	// Glitched Light palette
	if light.Canvas != ui.Hex("#ffffff") || light.Sidebar != ui.Hex("#f6f6f7") || light.Surface != ui.Hex("#ffffff") {
		t.Fatalf("unexpected light surface tokens: canvas=%v sidebar=%v surface=%v", light.Canvas, light.Sidebar, light.Surface)
	}
	if light.Chrome != ui.Hex("#f6f6f7") || light.Panel != ui.Hex("#ffffff") {
		t.Fatalf("unexpected light chrome/panel tokens: chrome=%v panel=%v", light.Chrome, light.Panel)
	}
	if light.Text != ui.Hex("#18181b") || light.TextMuted != ui.Hex("#64646d") || light.TextFaint != ui.Hex("#6f6f78") {
		t.Fatalf("unexpected light text tokens: text=%v muted=%v faint=%v", light.Text, light.TextMuted, light.TextFaint)
	}
	if light.Green != ui.Hex("#16a34a") || light.Red != ui.Hex("#dc2626") || light.Amber != ui.Hex("#d97706") || light.Blue != ui.Hex("#2563eb") {
		t.Fatalf("unexpected light semantic tokens")
	}
	if light.Danger != ui.Hex("#f97316") || light.DangerDeep != ui.Hex("#dc2626") {
		t.Fatalf("unexpected light danger tokens: danger=%v deep=%v", light.Danger, light.DangerDeep)
	}

	// Glitched Dark palette
	if dark.Canvas != ui.Hex("#0c0c0e") || dark.Sidebar != ui.Hex("#111113") || dark.Surface != ui.Hex("#18181b") {
		t.Fatalf("unexpected dark surface tokens: canvas=%v sidebar=%v surface=%v", dark.Canvas, dark.Sidebar, dark.Surface)
	}
	if dark.Chrome != ui.Hex("#111113") || dark.Panel != ui.Hex("#0c0c0e") {
		t.Fatalf("unexpected dark chrome/panel tokens: chrome=%v panel=%v", dark.Chrome, dark.Panel)
	}
	if dark.Text != ui.Hex("#ececf0") || dark.TextMuted != ui.Hex("#8e8e98") || dark.TextFaint != ui.Hex("#85858d") {
		t.Fatalf("unexpected dark text tokens: text=%v muted=%v faint=%v", dark.Text, dark.TextMuted, dark.TextFaint)
	}
	if dark.Green != ui.Hex("#4ade80") || dark.Red != ui.Hex("#f87171") || dark.Amber != ui.Hex("#fbbf24") || dark.Blue != ui.Hex("#60a5fa") {
		t.Fatalf("unexpected dark semantic tokens")
	}
	if dark.Danger != ui.Hex("#f97316") || dark.DangerDeep != ui.Hex("#dc2626") {
		t.Fatalf("unexpected dark danger tokens: danger=%v deep=%v", dark.Danger, dark.DangerDeep)
	}

	// Default Violet accent
	violet := ui.Hex("#8b7cf6")
	if light.Accent != violet || dark.Accent != violet {
		t.Fatalf("unexpected default accent tokens: light=%v dark=%v", light.Accent, dark.Accent)
	}
	if len(theme.Accents) != 5 {
		t.Fatalf("expected 5 curated Glitched accents, got %d", len(theme.Accents))
	}
	if got := theme.AccentByName("Teal"); got != ui.Hex("#14b8a6") {
		t.Fatalf("AccentByName(Teal) = %v", got)
	}
	if got := theme.AccentByName("accent-pink"); got != ui.Hex("#ec4899") {
		t.Fatalf("AccentByName(accent-pink) = %v", got)
	}
	if got := theme.AccentByName("unknown"); got != violet {
		t.Fatalf("AccentByName(unknown) = %v, want Violet %v", got, violet)
	}

	tinted := theme.WithAccent(dark, "Orange")
	if tinted.Accent != ui.Hex("#f97316") || tinted.Selection != ui.Hex("#f97316").Alpha(0.35) || tinted.FocusRing != ui.Hex("#f97316").Alpha(0.6) {
		t.Fatalf("WithAccent(dark, Orange) did not recompute accent tokens: accent=%v sel=%v focus=%v", tinted.Accent, tinted.Selection, tinted.FocusRing)
	}

	if theme.ControlRadius != 6 || theme.SidebarRowRadius != 7 || theme.CardRadius != 8 || theme.PanelRadius != 12 {
		t.Fatalf("unexpected radii: control=%v row=%v card=%v panel=%v", theme.ControlRadius, theme.SidebarRowRadius, theme.CardRadius, theme.PanelRadius)
	}

	c, ok := theme.ParseHex("#8b7cf6")
	if !ok || c.R != 0x8b || c.G != 0x7c || c.B != 0xf6 {
		t.Fatalf("ParseHex(#8b7cf6) = (%v, %v)", c, ok)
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

func TestThemeComponentsAndGlitchedPrimitivesRenderHeadless(t *testing.T) {
	render := func(c *ui.Context) {
		p := theme.ApplyTheme(c, c.Theme().Dark, theme.AccentByName("Violet"))
		root := ui.Column(c).Fill().Background(p.Canvas).Padding(16).Gap(10)
		theme.NoteGPU(root)
		root.Children(func() {
			theme.AmbientGlow(c, p.Accent)
			theme.SectionHeader(c, "COMPONENTS", func() {
				theme.Kbd(c, p, "⌘", "K")
			})
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				theme.Icon(c, "sparkles", 16, p.Accent)
				theme.IconFilled(c, "pin", 14, p.Warning)
				theme.Spinner(c, 14, p.Accent)
				theme.ThinkingDots(c, 10, p.Accent)
				theme.Badge(c, "42", p.Accent, p.AccentSoft)
				theme.Pill(c, "checkmark", "Ready", p.Success, p.SuccessSoft)
				theme.IconButton(c, "gearshape", "Settings", true)
				theme.GhostButton(c, "ghost-demo", p, false).Children(func() {
					ui.Text(c, "Ghost Action").FontSize(12)
				})
				theme.ProviderTile(c, "claude", 22)
				theme.ProviderTile(c, "codex", 22)
				theme.ProviderTile(c, "antigravity", 22)
				theme.ProviderTile(c, "custom", 22)
			})
			theme.Divider(c)
			card := theme.Frosted(c, ui.Column(c).FillWidth().Radius(14).Padding(12).Gap(6), p)
			card.Children(func() {
				theme.WorkingGlow(c, card, true, 14, p.Accent)
				ui.Text(c, "Glitched Frosted Surface").TextColor(p.Text)
				ui.Row(c).FillWidth().Children(func() {
					theme.ShimmerText(c, "Working on Glitched Nova…", 13, p.TextMuted, p.Text)
				})
			})
			theme.GlassPanel(c, 10).Padding(12).Children(func() {
				ui.Text(c, "Native Liquid Glass Surface").TextColor(p.Text)
			})
			theme.EmptyState(c, "folder", "No files open", "Select a file from the workspace tree.", nil)
		})
	}

	tt := ui.NewTester(render, 720, 560)
	for _, want := range []string{"Native Liquid Glass Surface", "Glitched Frosted Surface", "Ghost Action", "C", "X", "A"} {
		if !tt.HasText(want) {
			t.Fatalf("missing expected text %q; texts=%q", want, tt.Texts())
		}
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

func TestBuiltInPresetsAndThemeOverridesPropagation(t *testing.T) {
	for _, id := range []string{"glitched-dark", "glitched-light", "emerald-pine", "amber-studio", "rose-quartz", "violet-dusk", "nova-dark", "nova-light"} {
		if _, ok := theme.FindBuiltInPreset(id); !ok {
			t.Fatalf("expected built-in preset %q to exist", id)
		}
	}

	forest, ok := theme.FindBuiltInPreset("emerald-pine")
	if !ok {
		t.Fatal("missing emerald-pine preset")
	}
	wantBg, ok := theme.ParseHex(forest.BgHex)
	if !ok || wantBg != ui.Hex("#111917") {
		t.Fatalf("unexpected Forest Pine bg: %q -> %v (ok=%v)", forest.BgHex, wantBg, ok)
	}
	wantSurf, ok := theme.ParseHex(forest.SurfaceHex)
	if !ok || wantSurf != ui.Hex("#18221F") {
		t.Fatalf("unexpected Forest Pine surface: %q -> %v (ok=%v)", forest.SurfaceHex, wantSurf, ok)
	}
	wantAcc, ok := theme.ParseHex(forest.AccentHex)
	if !ok || wantAcc != ui.Hex("#10B981") {
		t.Fatalf("unexpected Forest Pine accent: %q -> %v (ok=%v)", forest.AccentHex, wantAcc, ok)
	}

	var applied, fromCurrent theme.Palette
	var ctxBg, ctxSurf ui.Color
	tt := ui.NewTester(func(c *ui.Context) {
		applied = theme.ApplyThemeWithOverrides(c, true, theme.Overrides{
			Accent:     wantAcc,
			Background: wantBg,
			Surface:    wantSurf,
		})
		ctxBg = c.Theme().Background
		ctxSurf = c.Theme().Surface
		fromCurrent = theme.Current(c)
		ui.Box(c).Fill().Background(fromCurrent.Canvas)
	}, 200, 120)

	if ctxBg != wantBg {
		t.Fatalf("c.Theme().Background = %v, want %v", ctxBg, wantBg)
	}
	if ctxSurf != wantSurf {
		t.Fatalf("c.Theme().Surface = %v, want %v", ctxSurf, wantSurf)
	}
	if applied.Canvas != wantBg || applied.Panel != wantBg {
		t.Fatalf("applied canvas/panel = (%v, %v), want %v", applied.Canvas, applied.Panel, wantBg)
	}
	if applied.Surface != wantSurf || applied.Card != wantSurf {
		t.Fatalf("applied surface/card = (%v, %v), want %v", applied.Surface, applied.Card, wantSurf)
	}
	if fromCurrent.Canvas != wantBg || fromCurrent.Panel != wantBg {
		t.Fatalf("theme.Current(c) canvas/panel = (%v, %v), want %v", fromCurrent.Canvas, fromCurrent.Panel, wantBg)
	}
	if fromCurrent.Surface != wantSurf || fromCurrent.Card != wantSurf {
		t.Fatalf("theme.Current(c) surface/card = (%v, %v), want %v", fromCurrent.Surface, fromCurrent.Card, wantSurf)
	}
	if fromCurrent.Accent != wantAcc {
		t.Fatalf("theme.Current(c) accent = %v, want %v", fromCurrent.Accent, wantAcc)
	}
	if fromCurrent.Chrome != applied.Chrome || fromCurrent.Sidebar != applied.Sidebar {
		t.Fatalf("theme.Current(c) chrome/sidebar (%v, %v) != applied (%v, %v)", fromCurrent.Chrome, fromCurrent.Sidebar, applied.Chrome, applied.Sidebar)
	}

	px := tt.Image().RGBAAt(100, 60)
	if px.R != wantBg.R || px.G != wantBg.G || px.B != wantBg.B {
		t.Fatalf("rendered canvas pixel = (%d,%d,%d), want Forest Pine (%d,%d,%d)", px.R, px.G, px.B, wantBg.R, wantBg.G, wantBg.B)
	}
}
