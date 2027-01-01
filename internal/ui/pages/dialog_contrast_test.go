package pages_test

import (
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/pages"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// The see-through button of a dialog takes its ink from the dialog, which can be
// lighter than a card in a custom dark theme.
func TestDialogButtonContrast(t *testing.T) {
	for name, tc := range map[string]struct {
		route  state.Route
		button string
		open   func(pg *pages.Pages, tt *ui.Tester)
	}{
		"new pull request": {state.Route{Kind: state.RoutePulls}, "Cancel", func(pg *pages.Pages, _ *ui.Tester) { pg.Pulls.NewModalOpen.Set(true) }},
		"new issue":        {state.Route{Kind: state.RouteIssues}, "Cancel", func(pg *pages.Pages, _ *ui.Tester) { pg.Issues.NewModalOpen.Set(true) }},
		"new volume":       {state.Route{Kind: state.RouteDrive}, "Cancel", func(pg *pages.Pages, _ *ui.Tester) { pg.Drive.NewVolModal.Set(true) }},
		"new file":         {state.Route{Kind: state.RouteDrive}, "Cancel", func(pg *pages.Pages, _ *ui.Tester) { pg.Drive.NewFileModal.Set(true) }},
		"boat.dev":         {state.Route{Kind: state.RouteSettings, Section: "devices"}, "Advanced", func(_ *pages.Pages, tt *ui.Tester) { _ = tt.Click("Sign in to boat.dev") }},
	} {
		t.Run(name, func(t *testing.T) {
			st := seedPagesTestStateWithBackend(newRecordingBackend())
			st.ThemeMode = "dark"
			st.ApplyThemePreset(theme.Preset{ID: "custom-dark", Appearance: "dark", AccentHex: "#FFD166", BgHex: "#707070", SurfaceHex: "#707070"})
			pg := newTestPages()
			tt := ui.NewTester(func() { shell.RootView(st, pg.RouteRenderer()) }, 1400, 1200)
			defer tt.Close()
			tt.SetDark(true)
			tt.SetPreferences(ui.Preferences{ReduceMotion: true})
			st.Navigate(tc.route)
			tt.Frame()
			tc.open(pg, tt)
			tt.Frame()
			tt.Advance(time.Second)
			const scale = 3 // Full coverage inside the label strokes.
			tt.SetScale(scale)
			r, ok := tt.Find(tc.button)
			if !ok {
				t.Fatalf("no %s; texts=%q", tc.button, tt.Texts())
			}
			img := tt.Image()
			at := func(x, y float32) style.Color {
				px := img.RGBAAt(int(x*scale), int(y*scale))
				return style.RGB(px.R, px.G, px.B)
			}
			fill := at(r.X+4, r.Center().Y)
			var ratio float64
			for y := r.Y + 4; y < r.Y+r.H-4; y += 1. / scale {
				for x := r.X + 8; x < r.X+r.W-8; x += 1. / scale {
					ratio = max(ratio, theme.ContrastRatio(at(x, y), fill))
				}
			}
			t.Logf("%.2f:1", ratio)
			if ratio < theme.ContrastText {
				t.Errorf("%s: %.2f:1, want at least %.1f:1", tc.button, ratio, theme.ContrastText)
			}
		})
	}
}
