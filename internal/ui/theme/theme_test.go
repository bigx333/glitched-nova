package theme_test

import (
	"image"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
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
	light := theme.LightPalette(s.Color{})
	dark := theme.DarkPalette(s.Color{})
	if light.Dark || !dark.Dark {
		t.Fatalf("unexpected dark flags: light=%v dark=%v", light.Dark, dark.Dark)
	}
	if light.Panel == dark.Panel || light.Chrome == dark.Chrome {
		t.Fatal("expected distinct light and dark panel/chrome colors")
	}
	// Light surface ladder: chrome under the panel, card and popover on it.
	wantLight := [5]s.Color{s.Hex("#f3f3f5"), s.Hex("#ffffff"), s.Hex("#fafafb"), s.Hex("#ffffff"), s.Hex("#ffffff")}
	if got := [5]s.Color{light.Chrome, light.Panel, light.Card, light.SurfaceElevated, light.Popover}; got != wantLight {
		t.Fatalf("light ladder = %v, want %v", got, wantLight)
	}
	if light.Text != s.Hex("#18181b") || light.TextSecondary != s.Hex("#4b4b55") || light.TextMuted != s.Hex("#686872") || light.TextFaint != s.Hex("#878791") {
		t.Fatalf("unexpected light text ranks: text=%v secondary=%v muted=%v faint=%v", light.Text, light.TextSecondary, light.TextMuted, light.TextFaint)
	}
	if light.Green != s.Hex("#16a34a") || light.Red != s.Hex("#dc2626") || light.Amber != s.Hex("#d97706") || light.Blue != s.Hex("#2563eb") {
		t.Fatalf("unexpected light semantic tokens")
	}
	if light.Danger != light.Red || light.DangerDeep != s.Hex("#dc2626") {
		t.Fatalf("unexpected light danger tokens: danger=%v deep=%v", light.Danger, light.DangerDeep)
	}

	// Dark surface ladder: each step is lighter than the one below it.
	wantDark := [5]s.Color{s.Hex("#0a0a0c"), s.Hex("#111114"), s.Hex("#17171b"), s.Hex("#1d1d22"), s.Hex("#202026")}
	if got := [5]s.Color{dark.Chrome, dark.Panel, dark.Card, dark.SurfaceElevated, dark.Popover}; got != wantDark {
		t.Fatalf("dark ladder = %v, want %v", got, wantDark)
	}
	if dark.Text != s.Hex("#ededf0") || dark.TextSecondary != s.Hex("#adadb8") || dark.TextMuted != s.Hex("#878792") || dark.TextFaint != s.Hex("#6c6c76") {
		t.Fatalf("unexpected dark text ranks: text=%v secondary=%v muted=%v faint=%v", dark.Text, dark.TextSecondary, dark.TextMuted, dark.TextFaint)
	}
	if dark.Green != s.Hex("#4ade80") || dark.Red != s.Hex("#f87171") || dark.Amber != s.Hex("#fbbf24") || dark.Blue != s.Hex("#60a5fa") {
		t.Fatalf("unexpected dark semantic tokens")
	}
	if dark.Danger != dark.Red || dark.DangerDeep != s.Hex("#dc2626") {
		t.Fatalf("unexpected dark danger tokens: danger=%v deep=%v", dark.Danger, dark.DangerDeep)
	}
	for _, p := range []theme.Palette{light, dark} {
		if p.Canvas != p.Panel || p.Sidebar != p.Chrome || p.Surface != p.Card {
			t.Fatalf("alias tokens drifted: canvas=%v panel=%v sidebar=%v chrome=%v surface=%v card=%v", p.Canvas, p.Panel, p.Sidebar, p.Chrome, p.Surface, p.Card)
		}
	}

	// Default Violet accent
	violet := s.Hex("#8b7cf6")
	if light.Accent != violet || dark.Accent != violet {
		t.Fatalf("unexpected default accent tokens: light=%v dark=%v", light.Accent, dark.Accent)
	}
	if len(theme.Accents) != 5 {
		t.Fatalf("expected 5 curated Glitched accents, got %d", len(theme.Accents))
	}
	if got := theme.AccentByName("Teal"); got != s.Hex("#14b8a6") {
		t.Fatalf("AccentByName(Teal) = %v", got)
	}
	if got := theme.AccentByName("accent-pink"); got != s.Hex("#ec4899") {
		t.Fatalf("AccentByName(accent-pink) = %v", got)
	}
	if got := theme.AccentByName("unknown"); got != violet {
		t.Fatalf("AccentByName(unknown) = %v, want Violet %v", got, violet)
	}

	tinted := theme.WithAccent(dark, "Orange")
	if tinted.Accent != s.Hex("#f97316") || tinted.Selection != s.Hex("#f97316").Alpha(0.35) || tinted.FocusRing != s.Hex("#f97316").Alpha(0.7) {
		t.Fatalf("WithAccent(dark, Orange) did not recompute accent tokens: accent=%v sel=%v focus=%v", tinted.Accent, tinted.Selection, tinted.FocusRing)
	}

	if theme.KbdRadius != 4 || theme.ControlRadius != 7 || theme.RowRadius != 8 || theme.CardRadius != 10 || theme.PanelRadius != 12 || theme.ModalRadius != 14 {
		t.Fatalf("unexpected radii: kbd=%v control=%v row=%v card=%v panel=%v modal=%v", theme.KbdRadius, theme.ControlRadius, theme.RowRadius, theme.CardRadius, theme.PanelRadius, theme.ModalRadius)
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
	render := func() {
		c := ui.Current()
		p := theme.ApplyTheme(c.Theme().Dark, theme.AccentByName("Violet"))
		// TODO(mygo 1.0): .Background(p.Canvas) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		root := ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(p.Canvas), s.Padding(16), s.Gap(10))
		theme.NoteGPU(root)
		root.Children(func() {
			theme.AmbientGlow(p.Accent)
			theme.SectionHeader("COMPONENTS", func() {
				theme.Kbd(p, "⌘", "K")
			})
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				theme.Icon("sparkles", 16, p.Accent)
				theme.IconFilled("pin", 14, p.Warning)
				theme.Spinner(14, p.Accent)
				theme.ThinkingDots(10, p.Accent)
				theme.Badge("42", p.Accent, p.AccentSoft)
				theme.Pill("checkmark", "Ready", p.Success, p.SuccessSoft)
				theme.IconButton("gearshape", "Settings", true)
				theme.GhostButton("ghost-demo", p, false).Children(func() {
					ui.Text("Ghost Action").Style(s.FontSize(12))
				})
				theme.ProviderTile("claude", 22)
				theme.ProviderTile("codex", 22)
				theme.ProviderTile("antigravity", 22)
				theme.ProviderTile("custom", 22)
			})
			theme.Divider()
			card := theme.Frosted(ui.Column().Style(s.Width(s.Fill), s.Radius(14), s.Padding(12), s.Gap(6)), p)
			card.Children(func() {
				theme.WorkingGlow(card, true, 14, p.Accent)
				// TODO(mygo 1.0): .TextColor(p.Text) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Text("Glitched Frosted Surface").Style(s.TextColor(p.Text))
				ui.Row().Style(s.Width(s.Fill)).Children(func() {
					theme.ShimmerText("Working on Glitched Nova…", 13, p.TextMuted, p.Text)
				})
			})
			theme.GlassPanel(10).Padding(12).Children(func() {
				// TODO(mygo 1.0): .TextColor(p.Text) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Text("Native Liquid Glass Surface").Style(s.TextColor(p.Text))
			})
			theme.EmptyState("folder", "No files open", "Select a file from the workspace tree.", nil)
		})
	}

	tt := ui.NewTester(render, 720, 560)
	for _, want := range []string{"Native Liquid Glass Surface", "Glitched Frosted Surface", "Ghost Action"} {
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
	if theme.DefaultThemePresetID != "glitched" {
		t.Fatalf("DefaultThemePresetID = %q, want %q", theme.DefaultThemePresetID, "glitched")
	}
	if len(theme.BuiltInPresets) == 0 || theme.BuiltInPresets[0].ID != "glitched" {
		t.Fatalf("expected BuiltInPresets[0] to be %q, got %+v", "glitched", theme.BuiltInPresets)
	}
	defPreset, ok := theme.FindBuiltInPreset(theme.DefaultThemePresetID)
	if !ok {
		t.Fatal("missing default glitched preset")
	}
	if defPreset.Name != "Glitched" || defPreset.Appearance != "dark" ||
		defPreset.AccentHex != "#8B7CF6" || defPreset.SurfaceHex != "#17171B" || defPreset.BgHex != "#111114" {
		t.Fatalf("unexpected default glitched preset: %+v", defPreset)
	}

	for _, id := range []string{"glitched", "glitched-dark", "glitched-light", "emerald-pine", "amber-studio", "rose-quartz", "violet-dusk"} {
		if _, ok := theme.FindBuiltInPreset(id); !ok {
			t.Fatalf("expected built-in preset %q to exist", id)
		}
	}
	for _, removed := range []string{"nova-dark", "nova-light"} {
		if p, ok := theme.FindBuiltInPreset(removed); ok {
			t.Fatalf("expected removed preset %q to be absent, got %+v", removed, p)
		}
	}

	forest, ok := theme.FindBuiltInPreset("emerald-pine")
	if !ok {
		t.Fatal("missing emerald-pine preset")
	}
	wantBg, ok := theme.ParseHex(forest.BgHex)
	if !ok || wantBg != s.Hex("#111917") {
		t.Fatalf("unexpected Forest Pine bg: %q -> %v (ok=%v)", forest.BgHex, wantBg, ok)
	}
	wantSurf, ok := theme.ParseHex(forest.SurfaceHex)
	if !ok || wantSurf != s.Hex("#18221F") {
		t.Fatalf("unexpected Forest Pine surface: %q -> %v (ok=%v)", forest.SurfaceHex, wantSurf, ok)
	}
	wantAcc, ok := theme.ParseHex(forest.AccentHex)
	if !ok || wantAcc != s.Hex("#10B981") {
		t.Fatalf("unexpected Forest Pine accent: %q -> %v (ok=%v)", forest.AccentHex, wantAcc, ok)
	}

	var applied, fromCurrent theme.Palette
	var ctxBg, ctxSurf s.Color
	tt := ui.NewTester(func() {
		applied = theme.ApplyThemeWithOverrides(true, theme.Overrides{
			Accent:     wantAcc,
			Background: wantBg,
			Surface:    wantSurf,
		})
		ctxBg = s.Palette.Background
		ctxSurf = s.Palette.Surface
		fromCurrent = theme.Current()
		// TODO(mygo 1.0): .Background(fromCurrent.Canvas) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(fromCurrent.Canvas))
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

func TestLabHelpersAndGlitchedSVGs(t *testing.T) {
	cases := []struct {
		id       string
		name     string
		subtitle string
		color    s.Color
	}{
		{"claude", "Anthropic", "Claude", s.Hex("#d97757")},
		{"codex", "OpenAI", "Codex", s.Hex("#10a37f")},
		{"antigravity", "Google", "Antigravity", s.Hex("#1a73e8")},
		{"gemini", "Google", "Gemini", s.Hex("#4f7cf7")},
		{"grok", "xAI", "Grok", s.Hex("#2c2c31")},
		{"custom", "Custom", "Custom", s.Hex("#6b7280")},
	}
	for _, tc := range cases {
		if got := theme.LabName(tc.id); got != tc.name {
			t.Fatalf("LabName(%q) = %q, want %q", tc.id, got, tc.name)
		}
		if got := theme.LabSubtitle(tc.id); got != tc.subtitle {
			t.Fatalf("LabSubtitle(%q) = %q, want %q", tc.id, got, tc.subtitle)
		}
		if got := theme.LabColor(tc.id); got != tc.color {
			t.Fatalf("LabColor(%q) = %v, want %v", tc.id, got, tc.color)
		}
		if got := theme.LabSVG(tc.id); got == nil {
			t.Fatalf("LabSVG(%q) returned nil", tc.id)
		}
	}
	if theme.LabSVG("claude") == theme.LabSVG("codex") ||
		theme.LabSVG("claude") == theme.LabSVG("gemini") ||
		theme.LabSVG("gemini") != theme.LabSVG("antigravity") ||
		theme.LabSVG("grok") == theme.LabSVG("claude") {
		t.Fatal("unexpected LabSVG brand mark mapping")
	}

	if theme.ZapSVG(false) == nil || theme.ZapSVG(true) == nil || theme.ZapSVG(false) == theme.ZapSVG(true) {
		t.Fatal("expected distinct non-nil outline and filled ZapSVG icons")
	}

	for _, name := range []string{"inbox", "clock", "check-circle", "hand", "shield-check", "shield-warning", "undo", "sparkles"} {
		if got := theme.GlitchedSVG(name); got == nil {
			t.Fatalf("GlitchedSVG(%q) returned nil", name)
		}
	}
	if got := theme.GlitchedSVG("does-not-exist"); got != nil {
		t.Fatalf("GlitchedSVG(does-not-exist) = %v, want nil", got)
	}
}

func TestElectricBorderAndFXHelpersHeadless(t *testing.T) {
	if theme.ElectricBlue != s.Hex("#60c3ff") ||
		theme.BoltGlow != s.Hex("#3b9eff") ||
		theme.BoltCore != s.Hex("#e8f7ff") ||
		theme.BoltCool != s.Hex("#7a4dff") ||
		theme.UltrafastColor != s.Hex("#d946ef") ||
		theme.UltraHot != s.Hex("#fff5ff") ||
		theme.UltraCool != s.Hex("#a21caf") {
		t.Fatal("unexpected exported electric color tokens")
	}

	since := time.Now().Add(-50 * time.Millisecond)
	render := func() {
		c := ui.Current()
		p := theme.ApplyTheme(c.Theme().Dark, s.Color{})
		// TODO(mygo 1.0): .Background(p.Canvas) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(p.Canvas), s.Padding(24), s.Gap(16)).Children(func() {
			ui.Row().Style(s.Gap(20), s.Align(s.Center)).Children(func() {
				// TODO(mygo 1.0): .Background(p.Surface) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Box().Size(120, 32).Style(s.Radius(7), s.Background(p.Surface), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
					theme.ElectricBorder("fast", since, 7)
					ui.Icon(theme.ZapSVG(true)).Style(s.FontSize(14), s.TextColor(theme.ElectricBlue))
				})
				// TODO(mygo 1.0): .Background(p.Surface) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Box().Size(120, 32).Style(s.Radius(7), s.Background(p.Surface), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
					theme.ElectricBorder("ultrafast", since, 7)
					ui.Icon(theme.ZapSVG(true)).Style(s.FontSize(14), s.TextColor(theme.UltrafastColor))
				})
				// TODO(mygo 1.0): .Background(p.Surface) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Box().Size(80, 32).Style(s.Radius(7), s.Background(p.Surface), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
					theme.ElectricBorder("standard", since, 7)
					theme.ProviderTile("grok", 22)
				})
			})
			// TODO(mygo 1.0): .Background(p.Surface) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Box().Size(240, 140).Style(s.Background(p.Surface)).Draw(func(p *ui.Painter, r ui.Rect) {
				theme.DrawGlowDot(p, r.X+40, r.Y+70, 24, theme.BoltGlow, 0.7)
				theme.DrawBoltStrike(p, r.X+90, r.Y+70, 16, 0.05, false)
				theme.DrawBoltStrike(p, r.X+140, r.Y+70, 16, 0.05, true)
				theme.DrawConfettiBurst(p, r.X+195, r.Y+70, 24, 32, 0.35, nil)
				// Boundary progress values must be safe no-ops.
				theme.DrawBoltStrike(p, r.X, r.Y, 16, 0, false)
				theme.DrawBoltStrike(p, r.X, r.Y, 16, 1, true)
				theme.DrawConfettiBurst(p, r.X, r.Y, 12, 24, 0, nil)
				theme.DrawConfettiBurst(p, r.X, r.Y, 12, 24, 1, nil)
			})
		})
	}

	tt := ui.NewTester(render, 520, 280)
	assertNonEmptyRGBA(t, tt.Image())

	tt.SetDark(true)
	tt.Frame()
	assertNonEmptyRGBA(t, tt.Image())
}

func TestAppLogoAndPureBlackAmbientGlow(t *testing.T) {
	bmp := theme.AppLogoBitmap()
	if bmp == nil {
		t.Fatal("AppLogoBitmap() returned nil")
	}
	if theme.AppLogoBitmap() != bmp {
		t.Fatal("AppLogoBitmap() should return the same lazily decoded bitmap instance")
	}

	render := func() {
		c := ui.Current()
		p := theme.ApplyTheme(c.Theme().Dark, theme.AccentByName("Violet"))
		// TODO(mygo 1.0): .Background(p.Canvas) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(p.Canvas), s.Padding(24), s.Gap(12)).Children(func() {
			theme.AmbientGlow(p.Accent)
			theme.AppLogo(48)
		})
	}

	// Light mode: pure white canvas (#ffffff) with no gradient wash, plus visible app logo.
	tt := ui.NewTester(render, 180, 140)
	lightImg := tt.Image()
	assertNonEmptyRGBA(t, lightImg)
	lightBg := lightImg.RGBAAt(150, 12)
	wantLight := s.Hex("#ffffff")
	if lightBg.R != wantLight.R || lightBg.G != wantLight.G || lightBg.B != wantLight.B {
		t.Fatalf("light top canvas pixel = (%d,%d,%d), want pure white (%d,%d,%d) without gradient wash",
			lightBg.R, lightBg.G, lightBg.B, wantLight.R, wantLight.G, wantLight.B)
	}

	// Dark mode: flat panel canvas with no gradient wash, plus visible app logo.
	tt.SetDark(true)
	tt.Frame()
	darkImg := tt.Image()
	assertNonEmptyRGBA(t, darkImg)
	darkBg := darkImg.RGBAAt(150, 12)
	wantDark := theme.DarkPalette(s.Color{}).Canvas
	if darkBg.R != wantDark.R || darkBg.G != wantDark.G || darkBg.B != wantDark.B {
		t.Fatalf("dark top canvas pixel = (%d,%d,%d), want pure dark (%d,%d,%d) without gradient wash",
			darkBg.R, darkBg.G, darkBg.B, wantDark.R, wantDark.G, wantDark.B)
	}
}
