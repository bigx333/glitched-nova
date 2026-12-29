package theme_test

import (
	"bytes"
	"image"
	"strings"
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

	// Light ladder: the chrome sits under the panel and the card.
	if lc, lp, lk := theme.Luminance(light.Chrome), theme.Luminance(light.Panel), theme.Luminance(light.Card); lc >= lp || lc >= lk {
		t.Fatalf("light chrome luminance %.4f must be below panel %.4f and card %.4f", lc, lp, lk)
	}
	// Dark ladder: each step is at least as light as the one below it.
	darkLadder := []struct {
		name   string
		col    s.Color
		strict bool // strictly lighter than the previous step
	}{
		{"Chrome", dark.Chrome, false},
		{"Panel", dark.Panel, true},
		{"Card", dark.Card, true},
		{"SurfaceElevated", dark.SurfaceElevated, false},
		{"Popover", dark.Popover, false},
	}
	for i := 1; i < len(darkLadder); i++ {
		prev, cur := darkLadder[i-1], darkLadder[i]
		lp, lc := theme.Luminance(prev.col), theme.Luminance(cur.col)
		if lc < lp || (cur.strict && lc == lp) {
			t.Fatalf("dark ladder out of order: %s %.4f after %s %.4f", cur.name, lc, prev.name, lp)
		}
	}

	for _, p := range []theme.Palette{light, dark} {
		if p.Canvas != p.Panel || p.Sidebar != p.Chrome || p.Surface != p.Card {
			t.Fatalf("alias tokens drifted: canvas=%v panel=%v sidebar=%v chrome=%v surface=%v card=%v", p.Canvas, p.Panel, p.Sidebar, p.Chrome, p.Surface, p.Card)
		}
	}

	if len(theme.Accents) == 0 {
		t.Fatal("expected at least one curated accent")
	}
	def := theme.AccentByName(theme.DefaultAccentName)
	if light.Accent != def || dark.Accent != def {
		t.Fatalf("default palettes accent = (%v, %v), want default accent %v", light.Accent, dark.Accent, def)
	}
	for _, a := range theme.Accents {
		for _, name := range []string{a.Name, strings.ToUpper(a.Name), "accent-" + strings.ToLower(a.Name), " Accent-" + a.Name + " "} {
			if got := theme.AccentByName(name); got != a.Color {
				t.Fatalf("AccentByName(%q) = %v, want %v", name, got, a.Color)
			}
		}
	}
	if got := theme.AccentByName("unknown"); got != def {
		t.Fatalf("AccentByName(unknown) = %v, want default %v", got, def)
	}

	var other theme.AccentOption
	for _, a := range theme.Accents {
		if a.Color != dark.Accent {
			other = a
			break
		}
	}
	if other.Name != "" {
		tinted := theme.WithAccent(dark, other.Name)
		if tinted.Accent != other.Color {
			t.Fatalf("WithAccent(dark, %s).Accent = %v, want %v", other.Name, tinted.Accent, other.Color)
		}
		if tinted.Selection == dark.Selection || tinted.FocusRing == dark.FocusRing {
			t.Fatalf("WithAccent(dark, %s) did not recompute selection/focus: sel=%v focus=%v", other.Name, tinted.Selection, tinted.FocusRing)
		}
	}

	radii := []struct {
		name string
		v    float32
	}{
		{"KbdRadius", theme.KbdRadius},
		{"ControlRadius", theme.ControlRadius},
		{"RowRadius", theme.RowRadius},
		{"CardRadius", theme.CardRadius},
		{"PanelRadius", theme.PanelRadius},
		{"ModalRadius", theme.ModalRadius},
	}
	for i, r := range radii {
		if r.v <= 0 {
			t.Fatalf("%s = %v, want positive", r.name, r.v)
		}
		if i > 0 && r.v < radii[i-1].v {
			t.Fatalf("%s %v is smaller than %s %v", r.name, r.v, radii[i-1].name, radii[i-1].v)
		}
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
		p := theme.ApplySystemTheme(theme.Overrides{Accent: theme.AccentByName("Violet")})
		root := ui.Column().Style(
			s.Width(s.Fill),
			s.Height(s.Fill),
			s.Background(func() s.Color { return theme.Current().Canvas }),
			s.Padding(16),
			s.Gap(10),
		)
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
				theme.WorkingGlow(card, func() bool { return true }, 14, p.Accent)
				ui.Text("Glitched Frosted Surface").Style(s.TextColor(func() s.Color { return theme.Current().Text }))
				ui.Row().Style(s.Width(s.Fill)).Children(func() {
					theme.ShimmerText("Working on Glitched Nova…", 13, p.TextMuted, p.Text)
				})
			})
			theme.GlassPanel(10).Style(s.Padding(12)).Children(func() {
				ui.Text("Native Liquid Glass Surface").Style(s.TextColor(func() s.Color { return theme.Current().Text }))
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
	if theme.DefaultThemePresetID != "glitched-dark" {
		t.Fatalf("DefaultThemePresetID = %q, want %q", theme.DefaultThemePresetID, "glitched-dark")
	}
	if theme.DefaultLightThemePresetID != "glitched-light" {
		t.Fatalf("DefaultLightThemePresetID = %q, want %q", theme.DefaultLightThemePresetID, "glitched-light")
	}
	if got := theme.DefaultPresetID(true); got != "glitched-dark" {
		t.Fatalf("DefaultPresetID(true) = %q, want glitched-dark", got)
	}
	if got := theme.DefaultPresetID(false); got != "glitched-light" {
		t.Fatalf("DefaultPresetID(false) = %q, want glitched-light", got)
	}
	for dark, id := range map[bool]string{true: theme.DefaultThemePresetID, false: theme.DefaultLightThemePresetID} {
		p, ok := theme.FindBuiltInPreset(id)
		if !ok {
			t.Fatalf("missing default preset %q", id)
		}
		if want := map[bool]string{true: "dark", false: "light"}[dark]; p.Appearance != want {
			t.Fatalf("default preset %q appearance = %q, want %q", id, p.Appearance, want)
		}
	}

	for _, id := range []string{"glitched", " Glitched ", "glitched-dark", "glitched-light", "emerald-pine", "amber-studio", "rose-quartz", "violet-dusk"} {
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
	if forest.Appearance != "dark" {
		t.Fatalf("emerald-pine appearance = %q, want dark", forest.Appearance)
	}
	wantBg, okBg := theme.ParseHex(forest.BgHex)
	wantSurf, okSurf := theme.ParseHex(forest.SurfaceHex)
	wantAcc, okAcc := theme.ParseHex(forest.AccentHex)
	if !okBg || !okSurf || !okAcc {
		t.Fatalf("unparsable emerald-pine preset: %+v", forest)
	}

	var applied, fromCurrent theme.Palette
	var ctxBg, ctxSurf s.Color
	tt := ui.NewTester(func() {
		applied = theme.ApplyThemeWithOverrides(true, theme.Overrides{
			Accent:     wantAcc,
			Background: wantBg,
			Surface:    wantSurf,
		})
		th := ui.Current().Theme()
		ctxBg = th.Background
		ctxSurf = th.Surface
		fromCurrent = theme.Current()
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
		t.Fatalf("rendered canvas pixel = (%d,%d,%d), want emerald-pine (%d,%d,%d)", px.R, px.G, px.B, wantBg.R, wantBg.G, wantBg.B)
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
		{"antigravity", "Antigravity", "Antigravity", s.Hex("#1a73e8")},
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
		theme.ApplySystemTheme(theme.Overrides{})
		ui.Column().Style(
			s.Width(s.Fill),
			s.Height(s.Fill),
			s.Background(func() s.Color { return theme.Current().Canvas }),
			s.Padding(24),
			s.Gap(16),
		).Children(func() {
			ui.Row().Style(s.Gap(20), s.Align(s.Center)).Children(func() {
				ui.Box().Style(
					s.Width(120), s.Height(32), s.Radius(7),
					s.Background(func() s.Color { return theme.Current().Surface }),
					s.Align(s.Center), s.Justify(s.Center),
				).Children(func() {
					theme.ElectricBorder("fast", since, 7)
					ui.Icon(theme.ZapSVG(true)).Style(s.Width(14), s.Height(14), s.TextColor(theme.ElectricBlue))
				})
				ui.Box().Style(
					s.Width(120), s.Height(32), s.Radius(7),
					s.Background(func() s.Color { return theme.Current().Surface }),
					s.Align(s.Center), s.Justify(s.Center),
				).Children(func() {
					theme.ElectricBorder("ultrafast", since, 7)
					ui.Icon(theme.ZapSVG(true)).Style(s.Width(14), s.Height(14), s.TextColor(theme.UltrafastColor))
				})
				ui.Box().Style(
					s.Width(80), s.Height(32), s.Radius(7),
					s.Background(func() s.Color { return theme.Current().Surface }),
					s.Align(s.Center), s.Justify(s.Center),
				).Children(func() {
					theme.ElectricBorder("standard", since, 7)
					theme.ProviderTile("grok", 22)
				})
			})
			ui.Box().Style(
				s.Width(240), s.Height(140),
				s.Background(func() s.Color { return theme.Current().Surface }),
			).Draw(func(p *ui.Painter, r ui.Rect) {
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

func TestAppLogoAndAmbientGlowRender(t *testing.T) {
	bmp := theme.AppLogoBitmap()
	if bmp == nil {
		t.Fatal("AppLogoBitmap() returned nil")
	}
	if theme.AppLogoBitmap() != bmp {
		t.Fatal("AppLogoBitmap() should return the same lazily decoded bitmap instance")
	}

	render := func() {
		p := theme.ApplySystemTheme(theme.Overrides{Accent: theme.AccentByName(theme.DefaultAccentName)})
		ui.Column().Style(
			s.Width(s.Fill), s.Height(s.Fill),
			s.Background(func() s.Color { return theme.Current().Canvas }),
			s.Padding(24), s.Gap(12),
		).Children(func() {
			theme.AmbientGlow(p.Accent)
			theme.AppLogo(48)
		})
	}

	tt := ui.NewTester(render, 180, 140)
	lightImg := tt.Image()
	assertNonEmptyRGBA(t, lightImg)

	tt.SetDark(true)
	tt.Frame()
	darkImg := tt.Image()
	assertNonEmptyRGBA(t, darkImg)

	if bytes.Equal(lightImg.Pix, darkImg.Pix) {
		t.Fatal("expected Light and Dark renders of AmbientGlow + AppLogo to differ")
	}
}

func TestBuiltInPresetsHaveOneCanonicalGlitchedDark(t *testing.T) {
	type paletteKey struct {
		appearance          string
		bg, surface, accent s.Color
	}
	seen := map[paletteKey]string{}
	for _, p := range theme.BuiltInPresets {
		bg, okBg := theme.ParseHex(p.BgHex)
		surf, okSurf := theme.ParseHex(p.SurfaceHex)
		acc, okAcc := theme.ParseHex(p.AccentHex)
		if !okBg || !okSurf || !okAcc {
			t.Fatalf("preset %q has unparsable hex: %+v", p.ID, p)
		}
		key := paletteKey{p.Appearance, bg, surf, acc}
		if prev, dup := seen[key]; dup {
			t.Fatalf("presets %q and %q share the same palette", prev, p.ID)
		}
		seen[key] = p.ID
	}

	if len(theme.BuiltInPresets) < 2 {
		t.Fatalf("expected at least 2 built-in presets, got %d", len(theme.BuiltInPresets))
	}
	if first := theme.BuiltInPresets[0]; first.ID != "glitched-dark" || first.Name != "Glitched Dark" {
		t.Fatalf("BuiltInPresets[0] = %q/%q, want glitched-dark/Glitched Dark", first.ID, first.Name)
	}
	if second := theme.BuiltInPresets[1]; second.ID != "glitched-light" || second.Name != "Glitched Light" {
		t.Fatalf("BuiltInPresets[1] = %q/%q, want glitched-light/Glitched Light", second.ID, second.Name)
	}

	legacy, ok := theme.FindBuiltInPreset("glitched")
	if !ok || legacy.ID != "glitched-dark" {
		t.Fatalf("FindBuiltInPreset(\"glitched\") = %q (ok=%v), want glitched-dark", legacy.ID, ok)
	}
}
