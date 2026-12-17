package theme_test

import (
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
)

// presetPalette builds the palette a built-in preset produces in the app.
func presetPalette(t *testing.T, preset theme.Preset) theme.Palette {
	t.Helper()
	accent, okA := theme.ParseHex(preset.AccentHex)
	bg, okB := theme.ParseHex(preset.BgHex)
	surface, okS := theme.ParseHex(preset.SurfaceHex)
	if !okA || !okB || !okS {
		t.Fatalf("preset %q has an unparsable color: %+v", preset.ID, preset)
	}
	base := theme.LightPalette(accent)
	if preset.Appearance == "dark" {
		base = theme.DarkPalette(accent)
	}
	return theme.ApplyPaletteOverrides(base, theme.Overrides{Accent: accent, Background: bg, Surface: surface})
}

func TestTextRanksMeetContrastOnEveryBuiltInPreset(t *testing.T) {
	for _, preset := range theme.BuiltInPresets {
		p := presetPalette(t, preset)
		surfaces := map[string]style.Color{"chrome": p.Chrome, "panel": p.Panel, "card": p.Card}
		ranks := []struct {
			name string
			col  style.Color
			min  float64
		}{
			{"Text", p.Text, theme.ContrastText},
			{"TextSecondary", p.TextSecondary, theme.ContrastText},
			{"TextMuted", p.TextMuted, theme.ContrastText},
			{"TextFaint", p.TextFaint, theme.ContrastFaint},
		}
		for surfaceName, surface := range surfaces {
			for _, r := range ranks {
				if got := theme.ContrastRatio(r.col, surface); got < r.min {
					t.Errorf("%s: %s on %s is %.2f:1, want at least %.1f:1", preset.ID, r.name, surfaceName, got, r.min)
				}
			}
		}
		// The ranks stay distinct steps after any lifting for contrast.
		if !(theme.ContrastRatio(p.Text, p.Panel) > theme.ContrastRatio(p.TextSecondary, p.Panel) &&
			theme.ContrastRatio(p.TextSecondary, p.Panel) > theme.ContrastRatio(p.TextMuted, p.Panel) &&
			theme.ContrastRatio(p.TextMuted, p.Panel) > theme.ContrastRatio(p.TextFaint, p.Panel)) {
			t.Errorf("%s: text ranks are not ordered on the panel", preset.ID)
		}
	}
}

func TestToneInksMeetContrastOnTheirTonalFill(t *testing.T) {
	tones := []theme.Tone{theme.ToneAccent, theme.ToneSuccess, theme.ToneWarning, theme.ToneDanger, theme.ToneInfo, theme.ToneNeutral}
	for _, preset := range theme.BuiltInPresets {
		p := presetPalette(t, preset)
		for _, surface := range []style.Color{p.Panel, p.Card} {
			for _, tone := range tones {
				tc := p.Tone(tone)
				fill := theme.Over(tc.Soft, surface)
				if got := theme.ContrastRatio(tc.Ink, fill); got < theme.ContrastText {
					t.Errorf("%s: tone %d ink on its fill is %.2f:1, want at least %.1f:1", preset.ID, tone, got, theme.ContrastText)
				}
			}
		}
	}
}

func TestCustomThemeDerivesAnOrderedLadder(t *testing.T) {
	cases := []struct {
		name        string
		dark        bool
		bg, surface string
	}{
		{"ocean", true, "#0b192c", "#12263f"},
		{"background only", true, "#101820", ""},
		{"paper", false, "#fbf7ef", "#f3ecdf"},
		{"surface only", false, "", "#eef2f7"},
	}
	for _, tc := range cases {
		base := theme.LightPalette(style.Color{})
		if tc.dark {
			base = theme.DarkPalette(style.Color{})
		}
		var ov theme.Overrides
		ov.Background, _ = theme.ParseHex(tc.bg)
		ov.Surface, _ = theme.ParseHex(tc.surface)
		p := theme.ApplyPaletteOverrides(base, ov)

		if tc.bg != "" && (p.Panel != ov.Background || p.Canvas != ov.Background) {
			t.Errorf("%s: panel=%v canvas=%v, want the custom background %v", tc.name, p.Panel, p.Canvas, ov.Background)
		}
		if tc.surface != "" && (p.Card != ov.Surface || p.Surface != ov.Surface) {
			t.Errorf("%s: card=%v surface=%v, want the custom surface %v", tc.name, p.Card, p.Surface, ov.Surface)
		}
		lum := theme.Luminance
		if tc.dark {
			if !(lum(p.Chrome) < lum(p.Panel) && lum(p.Panel) < lum(p.Card) && lum(p.Card) < lum(p.SurfaceElevated) && lum(p.SurfaceElevated) < lum(p.Popover)) {
				t.Errorf("%s: dark ladder is not ascending: %v %v %v %v %v", tc.name, p.Chrome, p.Panel, p.Card, p.SurfaceElevated, p.Popover)
			}
		} else if !(lum(p.Chrome) < lum(p.Panel) && lum(p.Chrome) < lum(p.Card) && lum(p.Popover) >= lum(p.Card)) {
			t.Errorf("%s: light chrome is not below the panel and card: %v %v %v", tc.name, p.Chrome, p.Panel, p.Card)
		}
		if got := theme.ContrastRatio(p.TextMuted, p.Card); got < theme.ContrastText {
			t.Errorf("%s: TextMuted on card is %.2f:1", tc.name, got)
		}
		if again := theme.ApplyPaletteOverrides(p, ov); again != p {
			t.Errorf("%s: applying the same overrides twice changed the palette", tc.name)
		}
	}
}

func TestCurrentRebuildsACustomThemeFromTheContext(t *testing.T) {
	ov := theme.Overrides{Background: style.Hex("#101820")} // no surface: the card is derived
	var applied, current theme.Palette
	ui.NewTester(func() {
		applied = theme.ApplyThemeWithOverrides(true, ov)
		current = theme.Current()
		ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill))
	}, 120, 80)
	if applied != current {
		t.Fatalf("Current(c) differs from the palette ApplyThemeWithOverrides returned:\napplied=%+v\ncurrent=%+v", applied, current)
	}
}

func TestTypeScaleAndControlSizesAreOrdered(t *testing.T) {
	for s := theme.Body; s <= theme.Prose; s++ {
		spec := s.Spec()
		if spec.Size < 10 {
			t.Errorf("style %d is %.1fpx; nothing is smaller than 10", s, spec.Size)
		}
		if spec.Weight <= 0 {
			t.Errorf("style %d has weight %d; want a positive weight", s, spec.Weight)
		}
	}
	order := []struct {
		name string
		s    theme.TextStyle
	}{
		{"Display", theme.Display},
		{"Heading", theme.Heading},
		{"Title", theme.Title},
		{"Body", theme.Body},
		{"Small", theme.Small},
		{"Caption", theme.Caption},
	}
	for i := 1; i < len(order); i++ {
		if prev, cur := order[i-1], order[i]; cur.s.Spec().Size > prev.s.Spec().Size {
			t.Errorf("%s (%.1f) is larger than %s (%.1f)", cur.name, cur.s.Spec().Size, prev.name, prev.s.Spec().Size)
		}
	}
	compact, def, large := theme.SizeCompact.Height(), theme.SizeDefault.Height(), theme.SizeLarge.Height()
	if !(0 < compact && compact < def && def < large) {
		t.Errorf("control heights compact=%v default=%v large=%v, want 0 < compact < default < large", compact, def, large)
	}
}

func TestPrimitivesRespondToInput(t *testing.T) {
	var (
		view     = ui.NewSignal(0)
		changed  int
		clicks   int
		rowClick int
		query    = ui.NewSignal("")
		disabled int
	)
	tt := ui.NewTester(func() {
		p := theme.ApplyTheme(ui.Current().Theme().Dark, style.Color{})
		ui.Watch(view.Get, func(_, prev int) {
			if prev != view.Peek() {
				changed++
			}
		})
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(p.Panel), style.Padding(16), style.Gap(12), style.Align(style.Start)).Children(func() {
			theme.Segmented(view, "List", "Board").Key("view").Label("View")
			theme.Button("create", theme.ButtonSpec{Variant: theme.ButtonPrimary, Icon: "plus", Label: "Create"}).OnClick(func() {
				clicks++
			})
			theme.Button("off", theme.ButtonSpec{Label: "Unavailable", Disabled: true}).OnClick(func() {
				disabled++
			})
			theme.Button("icon-only", theme.ButtonSpec{Variant: theme.ButtonGhost, Icon: "gearshape", Tooltip: "Preferences"}).OnClick(func() {
				clicks += 10
			})
			theme.Field(query, theme.FieldSpec{}).Placeholder("Search").Key("query").Style(style.Width(240)).Label("Search")
			theme.ListRow("row", theme.ListRowSpec{Selected: true, AccentBar: true}).OnClick(func() {
				rowClick++
			}).Children(func() {
				theme.Label(theme.BodyStrong, "Relay reconnect backoff", p.Text)
			})
		})
	}, 480, 320)
	// Skip initial Watch firing count if any.
	changed = 0

	if err := tt.Click("Board"); err != nil {
		t.Fatalf("click Board segment: %v", err)
	}
	tt.Frame()
	if view.Peek() != 1 || changed != 1 {
		t.Fatalf("after clicking Board: view=%d changed=%d, want 1 and 1", view.Peek(), changed)
	}
	if err := tt.Click("Create"); err != nil {
		t.Fatalf("click Create: %v", err)
	}
	tt.Frame()
	if clicks != 1 {
		t.Fatalf("primary button clicks = %d, want 1", clicks)
	}
	// An icon-only button is reachable by its tooltip as its accessible name.
	if err := tt.Click("Preferences"); err != nil {
		t.Fatalf("click icon-only button by name: %v", err)
	}
	tt.Frame()
	if clicks != 11 {
		t.Fatalf("icon-only button did not report its click: clicks=%d", clicks)
	}
	_ = tt.Click("Unavailable")
	tt.Frame()
	if disabled != 0 {
		t.Fatal("a disabled button reported a click")
	}
	if err := tt.Click("Search"); err != nil {
		t.Fatalf("focus field: %v", err)
	}
	tt.Type("relay")
	tt.Frame()
	if query.Peek() != "relay" {
		t.Fatalf("field value = %q, want %q", query.Peek(), "relay")
	}
	if err := tt.Click("Relay reconnect backoff"); err != nil {
		t.Fatalf("click list row: %v", err)
	}
	tt.Frame()
	if rowClick != 1 {
		t.Fatalf("list row clicks = %d, want 1", rowClick)
	}
}

func TestEmptyStateShowsItsActionAndAtMostThreeHints(t *testing.T) {
	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		theme.EmptyStateWith(theme.EmptyStateSpec{
			Icon:  "tray.full",
			Title: "No threads yet",
			Body:  "Start one from the composer.",
			Action: func() {
				theme.Button("go", theme.ButtonSpec{Variant: theme.ButtonPrimary, Label: "New thread"})
			},
			Hints: []theme.EmptyHint{
				{Keys: []string{"⌘", "N"}, Text: "hint one"},
				{Keys: []string{"⌘", "K"}, Text: "hint two"},
				{Keys: []string{"/"}, Text: "hint three"},
				{Keys: []string{"@"}, Text: "hint four"},
			},
		})
	}, 520, 480)
	for _, want := range []string{"No threads yet", "Start one from the composer.", "New thread", "hint one", "hint two", "hint three"} {
		if !tt.HasText(want) {
			t.Fatalf("empty state is missing %q; texts=%q", want, tt.Texts())
		}
	}
	if tt.HasText("hint four") {
		t.Fatal("empty state shows more than three hints")
	}
}

func TestKitchenSinkRendersInBothModes(t *testing.T) {
	st := theme.NewKitchenSinkState()
	tt := ui.NewTester(func() { theme.KitchenSink(st) }, 1440, 900)
	for _, want := range []string{"Button", "Chip", "Segmented", "Field", "EmptyState", "Type scale"} {
		if !tt.HasText(want) {
			t.Fatalf("kitchen sink is missing section %q; texts=%q", want, tt.Texts())
		}
	}
	light := tt.Image()
	assertNonEmptyRGBA(t, light)
	tt.SetDark(true)
	tt.Frame()
	dark := tt.Image()
	assertNonEmptyRGBA(t, dark)
	if light.RGBAAt(2, 2) == dark.RGBAAt(2, 2) {
		t.Fatal("kitchen sink chrome is the same in light and dark")
	}
}

func TestEnterOnlyFadesUnderReducedMotion(t *testing.T) {
	show := ui.NewSignal(false)
	var midNormal, midReduced ui.Rect
	ttNormal := ui.NewTester(func() {
		ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Show(show.Get, func() {
				ui.Box().Label("pop").Style(style.Width(60), style.Height(40), style.Background(style.Hex("#8b7cf6")), theme.Enter(theme.EnterPop))
			})
		})
	}, 120, 100)
	show.Set(true)
	ttNormal.Advance(30 * time.Millisecond)
	midNormal, _ = ttNormal.Find("pop")

	showRed := ui.NewSignal(false)
	ttReduced := ui.NewTesterWith(func() {
		ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Show(showRed.Get, func() {
				ui.Box().Label("pop").Style(style.Width(60), style.Height(40), style.Background(style.Hex("#8b7cf6")), theme.Enter(theme.EnterPop))
			})
		})
	}, 120, 100, ui.TesterOptions{ReduceMotion: true})
	showRed.Set(true)
	ttReduced.Advance(30 * time.Millisecond)
	midReduced, _ = ttReduced.Find("pop")

	// Normal EnterPop translates/scales in before settling at (0, 0, 60, 40);
	// reduced motion stays at full scale at (0, 0, 60, 40) while fading.
	if midNormal.Y <= 0 {
		t.Fatalf("EnterPop mid-entrance bounds = %+v, want positive Y offset while rising in", midNormal)
	}
	if midReduced.Y != 0 || midReduced.W != 60 || midReduced.H != 40 {
		t.Fatalf("EnterPop under reduced motion bounds = %+v, want plain fade at (0,0,60,40)", midReduced)
	}
}
