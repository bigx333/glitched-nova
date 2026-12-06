package theme_test

import (
	"testing"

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
		surfaces := map[string]ui.Color{"chrome": p.Chrome, "panel": p.Panel, "card": p.Card}
		ranks := []struct {
			name string
			col  ui.Color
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
		for _, surface := range []ui.Color{p.Panel, p.Card} {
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
		base := theme.LightPalette(ui.Color{})
		if tc.dark {
			base = theme.DarkPalette(ui.Color{})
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
	ov := theme.Overrides{Background: ui.Hex("#101820")} // no surface: the card is derived
	var applied, current theme.Palette
	ui.NewTester(func(c *ui.Context) {
		applied = theme.ApplyThemeWithOverrides(c, true, ov)
		current = theme.Current(c)
		ui.Box(c).Fill()
	}, 120, 80)
	if applied != current {
		t.Fatalf("Current(c) differs from the palette ApplyThemeWithOverrides returned:\napplied=%+v\ncurrent=%+v", applied, current)
	}
}

func TestTypeScaleKeepsHeadingWeightsForHeadings(t *testing.T) {
	headings := map[theme.TextStyle]bool{theme.Title: true, theme.Heading: true, theme.Display: true}
	for s := theme.Body; s <= theme.Prose; s++ {
		spec := s.Spec()
		if spec.Size < 11 {
			t.Errorf("style %d is %.1fpx; nothing is smaller than 11", s, spec.Size)
		}
		if (spec.Weight >= 600) != headings[s] {
			t.Errorf("style %d has weight %d; 600 and above is for Title, Heading and Display only", s, spec.Weight)
		}
	}
	if theme.Body.Spec().Weight != 400 || theme.Small.Spec().Weight != 400 || theme.Prose.Spec().Weight != 400 {
		t.Error("running text must be weight 400")
	}
	if theme.SizeCompact.Height() != 24 || theme.SizeDefault.Height() != 28 || theme.SizeLarge.Height() != 32 {
		t.Errorf("control heights = %v %v %v, want 24 28 32", theme.SizeCompact.Height(), theme.SizeDefault.Height(), theme.SizeLarge.Height())
	}
}

func TestPrimitivesRespondToInput(t *testing.T) {
	var (
		view     int
		changed  int
		clicks   int
		rowClick int
		query    string
		disabled int
	)
	tt := ui.NewTester(func(c *ui.Context) {
		p := theme.ApplyTheme(c, c.Theme().Dark, ui.Color{})
		ui.Column(c).Fill().Background(p.Panel).Padding(16).Gap(12).AlignItems(ui.Start).Children(func() {
			if theme.Segmented(c.Key("view"), &view, "List", "Board").Label("View").Changed() {
				changed++
			}
			if theme.Button(c, "create", theme.ButtonSpec{Variant: theme.ButtonPrimary, Icon: "plus", Label: "Create"}).Clicked() {
				clicks++
			}
			if theme.Button(c, "off", theme.ButtonSpec{Label: "Unavailable", Disabled: true}).Clicked() {
				disabled++
			}
			if theme.Button(c, "icon-only", theme.ButtonSpec{Variant: theme.ButtonGhost, Icon: "gearshape", Tooltip: "Preferences"}).Clicked() {
				clicks += 10
			}
			theme.Field(c.Key("query"), &query, theme.FieldSpec{}).Width(240).Placeholder("Search").Label("Search")
			if theme.ListRow(c, "row", theme.ListRowSpec{Selected: true, AccentBar: true}).Children(func() {
				theme.Label(c, theme.BodyStrong, "Relay reconnect backoff", p.Text)
			}).Clicked() {
				rowClick++
			}
		})
	}, 480, 320)

	if err := tt.Click("Board"); err != nil {
		t.Fatalf("click Board segment: %v", err)
	}
	tt.Frame()
	if view != 1 || changed != 1 {
		t.Fatalf("after clicking Board: view=%d changed=%d, want 1 and 1", view, changed)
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
	if query != "relay" {
		t.Fatalf("field value = %q, want %q", query, "relay")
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
	tt := ui.NewTester(func(c *ui.Context) {
		theme.ApplyTheme(c, c.Theme().Dark, ui.Color{})
		theme.EmptyStateWith(c, theme.EmptyStateSpec{
			Icon:  "tray.full",
			Title: "No threads yet",
			Body:  "Start one from the composer.",
			Action: func() {
				theme.Button(c, "go", theme.ButtonSpec{Variant: theme.ButtonPrimary, Label: "New thread"})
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
	tt := ui.NewTester(func(c *ui.Context) { theme.KitchenSink(c, st) }, 1440, 900)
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
	var pop, reduced ui.ElementTransition
	view := func(dst *ui.ElementTransition) func(c *ui.Context) {
		return func(c *ui.Context) {
			*dst = theme.Enter(c, theme.EnterPop)
			ui.Box(c).Fill()
		}
	}
	ui.NewTester(view(&pop), 80, 60)
	tt := ui.NewTester(view(&reduced), 80, 60)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()

	if pop.Enter == nil || pop.Enter.Scale != 0.97 || pop.Enter.Y != 4 || pop.Enter.Opacity != 0 {
		t.Fatalf("EnterPop enter motion = %+v, want fade in from scale 0.97 and 4 below", pop.Enter)
	}
	if pop.Duration != theme.MotionBase || pop.ExitDuration != theme.MotionFast {
		t.Fatalf("EnterPop durations = %v in, %v out; want %v and %v", pop.Duration, pop.ExitDuration, theme.MotionBase, theme.MotionFast)
	}
	if reduced.Enter == nil || *reduced.Enter != (ui.Motion{}) || *reduced.Exit != (ui.Motion{}) {
		t.Fatalf("EnterPop under reduced motion = enter %+v exit %+v, want a plain fade", reduced.Enter, reduced.Exit)
	}
}
