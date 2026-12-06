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

type sidebarUsagePopKey struct{}

const (
	// sidebarUsagePopGap is the space between the popover and the button,
	// and sidebarUsagePopTop the space the popover leaves above it.
	sidebarUsagePopGap = 6
	sidebarUsagePopTop = 8
	// sidebarUsagePopMaxHeight caps the popover before the button was laid
	// out once.
	sidebarUsagePopMaxHeight = 520
	// sidebarUsagePopMinHeight keeps the popover usable in a very short
	// window, where the space above the button is smaller.
	sidebarUsagePopMinHeight = 120
)

// renderSidebarUsageButton renders the footer's usage limits button, coloured
// by the highest usage across providers, and its popover listing every
// provider. It renders nothing while no provider reports limits.
func renderSidebarUsageButton(c *ui.Context, st *state.AppState) {
	now := usageNow()
	// Hydration loads usage. If that load failed and none has succeeded,
	// nothing else may fetch until a reconnect: retry here (polls back off
	// failures) and wake for the next attempt.
	if _, failed := st.RateLimitRetryIn(now); failed && c.WindowActive() {
		st.PollRateLimits(now, false, false)
		if wait, failed := st.RateLimitRetryIn(now); failed {
			c.After(wait)
		}
	}
	accounts := usage.Reporting(st)
	if len(accounts) == 0 {
		return
	}

	p := theme.Current(c)
	level, tip := usage.Highest(st, accounts, now)
	// The open flag lives on the button, so the popover closes whenever the
	// footer stops rendering it.
	btn, fg := sidebarFooterButtonBase(c, "sb-usage-btn", false, 24)
	open := ui.Local(btn, sidebarUsagePopKey{}, func() bool { return false })
	if *open {
		btn.Background(p.SurfaceActive)
		fg = p.Text
		// Hydration loads usage and streamed deltas keep it current; the
		// open popover also polls, as Settings → Usage does, and redraws for
		// its countdowns.
		st.PollRateLimits(now, c.WindowActive(), false)
		c.After(st.RateLimitRefreshIn(now, accounts...))
	} else if wait, ok := state.RateLimitNextChange(now, accounts...); ok {
		// The icon changes by itself only when a window resets.
		c.After(max(wait, time.Second))
	}
	btn.Label("Usage limits").Tooltip(tip).Expanded(*open)
	btn.OnClick(func() { *open = !*open })
	btn.Children(func() {
		theme.Icon(c, "gauge.with.dots.needle.33percent", 14, usage.LevelColor(p, level, fg))
	})

	maxH := float32(sidebarUsagePopMaxHeight)
	if b := btn.Bounds(); b.H > 0 {
		maxH = max(b.Y-sidebarUsagePopGap-sidebarUsagePopTop, sidebarUsagePopMinHeight)
	}
	ui.PopoverBase(c.Key("sb-usage-pop"), btn, open, func(panel ui.Element) {
		panel.
			AttachTo(btn, ui.AnchorTopStart, ui.AnchorBottomStart).
			Margin(0, 0, sidebarUsagePopGap, 0).
			Width(280).
			MaxHeight(maxH).
			Radius(theme.PanelRadius).
			Shadow(0, 12, 32, 0, ui.RGBA(0, 0, 0, 0.24)).
			Padding(12).
			Gap(10)
		theme.Frosted(c, panel, p)
		panel.Children(func() {
			ui.Scroll(c.Key("sb-usage-list")).FillWidth().Shrink(1).MinHeight(0).Gap(10).Children(func() {
				for i, rl := range accounts {
					if i > 0 {
						theme.Divider(c)
					}
					key := "sb-usage-" + state.RateLimitKey(rl.HostID, rl.ProviderID)
					ui.Column(c.Key(key)).FillWidth().Gap(10).Shrink(0).Children(func() {
						usage.ProviderSummary(c, key, st, p, rl, now)
					})
				}
			})
			theme.Divider(c)
			ui.Row(c).FillWidth().Shrink(0).AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
				sidebarUsagePopButton(c, p, "sb-usage-settings", "gearshape", "Usage settings", "Usage settings", func() {
					*open = false
					st.Navigate(state.Route{Kind: state.RouteSettings, Section: "usage"})
				})
				sidebarUsagePopButton(c, p, "sb-usage-refresh", "arrow.clockwise", "Refresh", "Refresh usage limits", func() {
					st.PollRateLimits(usageNow(), true, true)
				})
			})
		})
	})
}

func sidebarUsagePopButton(c *ui.Context, p theme.Palette, key, icon, text, label string, onClick func()) {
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
		ui.Text(c, text).FontSize(12).TextColor(p.TextSecondary).SingleLine()
	})
}
