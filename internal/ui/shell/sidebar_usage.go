package shell

import (
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/usage"
)

// usageNow is the clock the footer usage button reads; tests pin it.
var usageNow = time.Now

// renderSidebarUsageButton renders the footer's usage limits button, coloured
// by the highest usage across providers, and its popover listing every
// provider. It renders nothing while no provider reports limits.
func renderSidebarUsageButton(c *ui.Context, st *state.AppState) {
	now := usageNow()
	// Hydration loads usage and streamed deltas keep it current; the open
	// popover also polls, like the composer chip.
	if st.Sidebar.ShowUsagePop {
		st.PollRateLimits(now, c.WindowActive(), false)
	}
	accounts := usage.Reporting(st)
	if len(accounts) == 0 {
		st.Sidebar.ShowUsagePop = false
		return
	}
	// Resets and countdowns change what this shows without any event.
	c.After(st.RateLimitRefreshIn(now, accounts...))

	p := theme.Current(c)
	level, tip := usage.Highest(accounts, now)
	btn := ui.ButtonBase(c.Key("sb-usage-btn")).
		Size(24, 28).
		Radius(theme.ControlRadius).
		AlignItems(ui.Center).
		Justify(ui.Center).
		Cursor(ui.CursorPointer).
		Shrink(0).
		Tooltip(tip).
		Label(tip)
	switch {
	case st.Sidebar.ShowUsagePop:
		btn.Background(p.SurfaceActive)
	case btn.Pressed():
		btn.Background(p.SurfacePressed)
	case btn.Hovered():
		btn.Background(p.SurfaceHover).Transition(theme.HoverFade)
	default:
		btn.Background(ui.Transparent).Transition(theme.HoverFade)
	}
	normal := p.TextMuted
	if st.Sidebar.ShowUsagePop || btn.Hovered() {
		normal = p.Text
	}
	btn.OnClick(func() { st.Sidebar.ShowUsagePop = !st.Sidebar.ShowUsagePop })
	btn.Children(func() {
		theme.Icon(c, "gauge.with.dots.needle.33percent", 14, usage.LevelColor(p, level, normal))
	})

	ui.PopoverBase(c.Key("sb-usage-pop"), btn, &st.Sidebar.ShowUsagePop, func(panel ui.Element) {
		panel.
			AttachTo(btn, ui.AnchorTopStart, ui.AnchorBottomStart).
			Margin(0, 0, 6, 0).
			Width(280).
			Radius(theme.PanelRadius).
			Shadow(0, 12, 32, 0, ui.RGBA(0, 0, 0, 0.24)).
			Padding(12).
			Gap(10)
		theme.Frosted(c, panel, p)
		panel.Children(func() {
			for i, rl := range accounts {
				if i > 0 {
					theme.Divider(c)
				}
				key := "sb-usage-" + state.RateLimitKey(rl.HostID, rl.ProviderID)
				ui.Column(c.Key(key)).FillWidth().Gap(10).Children(func() {
					usage.ProviderSummary(c, key, st, p, rl.HostID, rl.ProviderID, "", rl, true, now)
				})
			}
			theme.Divider(c)
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
				sidebarUsagePopButton(c, p, "sb-usage-settings", "gearshape", "Usage settings", func() {
					st.Sidebar.ShowUsagePop = false
					st.Navigate(state.Route{Kind: state.RouteSettings, Section: "usage"})
				})
				sidebarUsagePopButton(c, p, "sb-usage-refresh", "arrow.clockwise", "Refresh", func() {
					st.PollRateLimits(usageNow(), true, true)
				})
			})
		})
	})
}

func sidebarUsagePopButton(c *ui.Context, p theme.Palette, key, icon, label string, onClick func()) {
	btn := ui.ButtonBase(c.Key(key)).
		Height(24).
		Padding(0, 8).
		Radius(theme.ControlRadius).
		AlignItems(ui.Center).
		Gap(5).
		Cursor(ui.CursorPointer).
		Label(label)
	if btn.Hovered() {
		btn.Background(p.SurfaceHover)
	}
	btn.OnClick(onClick)
	btn.Children(func() {
		theme.Icon(c, icon, 10, p.TextSecondary)
		ui.Text(c, label).FontSize(12).TextColor(p.TextSecondary).SingleLine()
	})
}
