package shell

import (
	"time"

	s "github.com/egoist/mygo/style"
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
func renderSidebarUsageButton(st *state.AppState) {
	c := ui.Current()
	now := usageNow()
	// Hydration loads usage. If that load failed and none has succeeded,
	// nothing else may fetch until a reconnect: retry here (polls back off
	// failures) and wake for the next attempt.
	// TODO(mygo 1.0): c.WindowActive() returns a ui.Reader[bool] in 1.0: read it with Get in a binding to follow it
	if _, failed := st.RateLimitRetryIn(now); failed && c.WindowActive() {
		st.PollRateLimits(now, false, false)
		if wait, failed := st.RateLimitRetryIn(now); failed {
			// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
			c.After(wait)
		}
	}
	accounts := usage.Reporting(st)
	if len(accounts) == 0 {
		return
	}

	p := theme.Current()
	level, tip := usage.Highest(st, accounts, now)
	// The open flag lives on the button, so the popover closes whenever the
	// footer stops rendering it.
	btn, fg := sidebarFooterButtonBase("sb-usage-btn", false, 24)
	// TODO(mygo 1.0): ui.Local is gone: make the state in the component with ui.NewSignal, and clean up with ui.OnCleanup
	open := ui.Local(btn, sidebarUsagePopKey{}, func() bool { return false })
	if *open {
		btn.Background(p.SurfaceActive)
		fg = p.Text
		// Hydration loads usage and streamed deltas keep it current; the
		// open popover also polls, as Settings → Usage does, and redraws for
		// its countdowns.
		// TODO(mygo 1.0): c.WindowActive() returns a ui.Reader[bool] in 1.0: read it with Get in a binding to follow it
		st.PollRateLimits(now, c.WindowActive(), false)
		// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
		c.After(st.RateLimitRefreshIn(now, accounts...))
	} else if wait, ok := state.RateLimitNextChange(now, accounts...); ok {
		// The icon changes by itself only when a window resets.
		// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
		c.After(max(wait, time.Second))
	}
	btn.Label("Usage limits").Tooltip(tip).Expanded(*open)
	btn.OnClick(func() { *open = !*open })
	btn.Children(func() {
		theme.Icon("gauge.with.dots.needle.33percent", 14, usage.LevelColor(p, level, fg))
	})

	maxH := float32(sidebarUsagePopMaxHeight)
	if b := btn.Bounds(); b.H > 0 {
		maxH = max(b.Y-sidebarUsagePopGap-sidebarUsagePopTop, sidebarUsagePopMinHeight)
	}
	ui.PopoverBase(btn, open, func(panel ui.Element) {
		panel.
			AttachTo(btn, s.AnchorTopStart, s.AnchorBottomStart).
			Margin(0, 0, sidebarUsagePopGap, 0).
			Width(280).
			MaxHeight(maxH).
			Padding(theme.Space12).
			Gap(10).
			Transition(theme.Enter(theme.EnterPop))
		theme.PopoverSurface(panel, p)
		panel.Children(func() {
			ui.ScrollView().Key("sb-usage-list").Style(s.Width(s.Fill), s.Shrink(1), s.MinHeight(0), s.Gap(10)).Children(func() {
				// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				for i, rl := range accounts {
					if i > 0 {
						theme.Divider()
					}
					key := "sb-usage-" + state.RateLimitKey(rl.HostID, rl.ProviderID)
					ui.Column().Key(key).Style(s.Width(s.Fill), s.Gap(10), s.NoShrink(true)).Children(func() {
						usage.ProviderSummary(key, st, p, rl, now)
					})
				}
			})
			theme.Divider()
			ui.Row().Style(s.Width(s.Fill), s.NoShrink(true), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
				sidebarUsagePopButton(p, "sb-usage-settings", "gearshape", "Usage settings", "Usage settings", func() {
					*open = false
					st.Navigate(state.Route{Kind: state.RouteSettings, Section: "usage"})
				})
				sidebarUsagePopButton(p, "sb-usage-refresh", "arrow.clockwise", "Refresh", "Refresh usage limits", func() {
					st.PollRateLimits(usageNow(), true, true)
				})
			})
		})
	}).Key("sb-usage-pop")

}

func sidebarUsagePopButton(p theme.Palette, key, icon, text, label string, onClick func()) {
	btn := theme.ButtonFrame(key, theme.ButtonGhost, theme.SizeCompact, false).Label(label)
	btn.OnClick(onClick)
	fg := p.TextSecondary
	if btn.Hovered() {
		fg = p.Text
	}
	btn.Children(func() {
		theme.Icon(icon, 12, fg)
		ui.Text(text).Style(s.SingleLine(true))
	})
}
