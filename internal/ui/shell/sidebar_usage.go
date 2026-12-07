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
	open := ui.NewSignal(false)
	tick := ui.NewSignal(uint64(0))
	var timerCancel func()
	schedule := func(wait time.Duration) {
		if timerCancel != nil {
			timerCancel()
			timerCancel = nil
		}
		if wait <= 0 {
			return
		}
		timerCancel = c.After(wait, func() {
			timerCancel = nil
			tick.Update(func(v uint64) uint64 { return v + 1 })
		})
	}
	ui.OnCleanup(func() {
		if timerCancel != nil {
			timerCancel()
			timerCancel = nil
		}
	})

	type usagePollState struct {
		open      bool
		winActive bool
		connGen   uint64
		dataGen   uint64
		tick      uint64
	}
	ui.Watch(func() usagePollState {
		return usagePollState{
			open:      open.Get(),
			winActive: c.WindowActive().Get(),
			connGen:   st.Track(state.DomainConnection),
			dataGen:   st.Track(state.DomainData),
			tick:      tick.Get(),
		}
	}, func(cur, prev usagePollState) {
		now := usageNow()
		if timerCancel != nil {
			timerCancel()
			timerCancel = nil
		}
		// Hydration loads usage. If that load failed and none has succeeded,
		// nothing else may fetch until a reconnect: retry here (polls back off
		// failures) and wake for the next attempt.
		if _, failed := st.RateLimitRetryIn(now); failed && cur.winActive {
			st.PollRateLimits(now, false, false)
			if wait, failed := st.RateLimitRetryIn(now); failed {
				schedule(wait)
				return
			}
		}
		accounts := usage.Reporting(st)
		if len(accounts) == 0 && open.Peek() {
			open.Set(false)
		}
		if cur.open && len(accounts) > 0 {
			// Hydration loads usage and streamed deltas keep it current; the
			// open popover also polls, as Settings → Usage does, and redraws for
			// its countdowns. Only trigger a poll on open, timer tick, activation,
			// or reconnect so synchronous PollRateLimits completions on DomainData
			// do not re-trigger themselves.
			if !prev.open || cur.tick != prev.tick || (cur.winActive && !prev.winActive) || cur.connGen != prev.connGen {
				st.PollRateLimits(now, cur.winActive, false)
			}
			schedule(st.RateLimitRefreshIn(now, accounts...))
		} else if wait, ok := state.RateLimitNextChange(now, accounts...); ok {
			// The icon changes by itself only when a window resets.
			schedule(max(wait, time.Second))
		}
	})

	hasAccounts := ui.NewMemo(func() bool {
		st.Track(state.DomainData)
		return len(usage.Reporting(st)) > 0
	})
	pal := watchPalette(st)
	ui.Show(hasAccounts.Get, func() {
		// The open flag stays false until clicked and collapses when the button unmounts.
		hovered := ui.NewSignal(false)
		btn, baseFG := sidebarFooterButtonBase("sb-usage-btn", false, 24)
		btn.Style(s.Background(func() s.Color {
			p := pal.Get()
			if open.Get() {
				return p.SurfaceActive
			}
			if hovered.Get() {
				return p.SurfaceHover
			}
			return s.Transparent
		}))
		btn.Label("Usage limits").
			Tooltip(func() string {
				st.Track(state.DomainData)
				_ = tick.Get()
				accounts := usage.Reporting(st)
				_, tip := usage.Highest(st, accounts, usageNow())
				return tip
			}).
			OnHover(func(in bool) { hovered.Set(in) }).
			OnClick(func() { open.Update(func(v bool) bool { return !v }) }).
			Children(func() {
				ui.Dynamic(func() {
					st.Track(state.DomainData, state.DomainTheme)
					_ = tick.Get()
					p := theme.Current()
					accounts := usage.Reporting(st)
					level, _ := usage.Highest(st, accounts, usageNow())
					fg := baseFG
					if open.Get() || hovered.Get() {
						fg = p.Text
					}
					theme.Icon("gauge.with.dots.needle.33percent", 14, usage.LevelColor(p, level, fg))
				})
			})

		ui.PopoverBase(btn, open, func(panel ui.Element) {
			panel.Key("sb-usage-pop").Style(
				s.Width(280),
				s.MaxHeight(func() s.Length {
					_ = open.Get()
					maxH := float32(sidebarUsagePopMaxHeight)
					if b := btn.Bounds(); b.H > 0 {
						maxH = max(b.Y-sidebarUsagePopGap-sidebarUsagePopTop, sidebarUsagePopMinHeight)
					}
					return s.Px(maxH)
				}),
				s.Padding(theme.Space12),
				s.Gap(10),
				theme.Enter(theme.EnterPop),
			)
			theme.PopoverSurface(panel, theme.Palette{})
			panel.Children(func() {
				ui.ScrollView().Key("sb-usage-list").Style(s.Width(s.Fill), s.Shrink(1), s.MinHeight(0), s.Gap(10)).Children(func() {
					ui.Dynamic(func() {
						if !open.Get() {
							return
						}
						st.Track(state.DomainData, state.DomainTheme)
						_ = tick.Get()
						p := theme.Current()
						now := usageNow()
						accounts := usage.Reporting(st)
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
				})
				theme.Divider()
				ui.Dynamic(func() {
					st.Track(state.DomainTheme)
					p := theme.Current()
					ui.Row().Style(s.Width(s.Fill), s.NoShrink(true), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
						sidebarUsagePopButton(p, "sb-usage-settings", "gearshape", "Usage settings", "Usage settings", func() {
							open.Set(false)
							st.Navigate(state.Route{Kind: state.RouteSettings, Section: "usage"})
						})
						sidebarUsagePopButton(p, "sb-usage-refresh", "arrow.clockwise", "Refresh", "Refresh usage limits", func() {
							st.PollRateLimits(usageNow(), true, true)
						})
					})
				})
			})
		}, ui.Placement{Side: ui.SideTop, Align: s.Start, Offset: sidebarUsagePopGap})
	})
}

func sidebarUsagePopButton(p theme.Palette, key, icon, text, label string, onClick func()) {
	hovered := ui.NewSignal(false)
	btn := theme.ButtonFrame(key, theme.ButtonGhost, theme.SizeCompact, false).Label(label).
		OnHover(func(in bool) { hovered.Set(in) })
	btn.OnClick(onClick)
	btn.Children(func() {
		ui.Dynamic(func() {
			fg := p.TextSecondary
			if hovered.Get() {
				fg = p.Text
			}
			theme.Icon(icon, 12, fg)
		})
		ui.Text(text).Style(s.SingleLine(true))
	})
}
