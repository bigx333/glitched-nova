package shell

import (
	"slices"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/usage"
)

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

const (
	sidebarUsageIconSize  = 28
	sidebarUsageInlineMax = 4
)

func sidebarUsageUsesStrip(st *state.AppState) bool {
	return st.Sidebar.NavPosition != state.NavTop || len(usage.Reporting(st)) > sidebarUsageInlineMax
}

func renderSidebarUsageStrip(st *state.AppState) {
	renderSidebarUsage(st, func(icons func()) {
		theme.Divider()
		ui.Row().Key("sb-usage-strip").
			Style(s.Width(s.Fill), s.Padding(4, 2, 4, 2), s.Gap(4), s.Align(s.Center), s.Wrap(true), s.NoShrink(true)).
			Children(icons)
	})
}

func renderSidebarUsageFooterRow(st *state.AppState) {
	renderSidebarUsage(st, func(icons func()) {
		ui.Row().Key("sb-usage-icons").Style(s.Align(s.Center), s.Gap(2), s.NoShrink(true)).Children(icons)
	})
}

func renderSidebarUsage(st *state.AppState, wrap func(icons func())) {
	c := ui.Current()
	openKey := ui.NewSignal("")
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
			open:      openKey.Get() != "",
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
		if key := openKey.Peek(); key != "" {
			if _, ok := sidebarUsageAccount(accounts, key); !ok {
				openKey.Set("")
			}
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
			schedule(max(wait, time.Second))
		}
	})

	accountKeys := ui.NewMemoFunc(func() []string {
		st.Track(state.DomainData)
		accounts := usage.Reporting(st)
		keys := make([]string, len(accounts))
		for i, rl := range accounts {
			keys[i] = state.RateLimitKey(rl.HostID, rl.ProviderID)
		}
		return keys
	}, slices.Equal)
	pal := watchPalette(st)
	icons := func() {
		ui.For(accountKeys.Get, func(k string) string { return k }, func(accKey string) {
			ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space4), s.NoShrink(true)).Children(func() {
				renderSidebarUsageIcon(st, accKey, openKey, tick, pal)
				ui.Show(func() bool {
					st.Track(state.DomainSidebar)
					return st.Sidebar.NavPosition == state.NavDock && len(accountKeys.Get()) <= 3
				}, func() {
					theme.Tabular(theme.Caption.Apply(ui.Text(func() string {
						st.Track(state.DomainData)
						_ = tick.Get()
						rl, ok := sidebarUsageAccount(usage.Reporting(st), accKey)
						if ok {
							if rings := usage.ProviderRings(rl, usageNow()); len(rings) > 0 {
								ring := rings[0]
								if ring.State == usage.RingRejected {
									return "0%"
								}
								if ring.Known {
									return state.FormatRateLimitPercent(100 - ring.Used)
								}
							}
						}
						return "—"
					}))).Style(s.TextColor(func() s.Color { return pal.Get().TextSecondary }), s.SingleLine(true))
				})
			})
		})
	}
	ui.Show(func() bool { return len(accountKeys.Get()) > 0 }, func() {
		wrap(icons)
	})
}

func syncPopoverOpen(openKey *ui.Signal[string], accKey string) *ui.Signal[bool] {
	open := ui.NewSignal(false)
	ui.Watch(func() bool { return openKey.Get() == accKey }, func(v, _ bool) { open.Set(v) })
	ui.Watch(open.Get, func(v, _ bool) {
		if !v && openKey.Peek() == accKey {
			openKey.Set("")
		}
	})
	return open
}

func sidebarUsageAccount(accounts []protocol.ProviderRateLimits, key string) (protocol.ProviderRateLimits, bool) {
	for _, rl := range accounts {
		if state.RateLimitKey(rl.HostID, rl.ProviderID) == key {
			return rl, true
		}
	}
	return protocol.ProviderRateLimits{}, false
}

func renderSidebarUsageIcon(st *state.AppState, accKey string, openKey *ui.Signal[string], tick *ui.Signal[uint64], pal *ui.Signal[theme.Palette]) {
	account := func() (protocol.ProviderRateLimits, bool) {
		return sidebarUsageAccount(usage.Reporting(st), accKey)
	}
	open := syncPopoverOpen(openKey, accKey)
	hovered := ui.NewSignal(false)

	btn := ui.ButtonBase().Key("sb-usage-btn-"+accKey).Style(
		s.Width(sidebarUsageIconSize),
		s.Height(sidebarUsageIconSize),
		s.Radius(theme.PillRadius),
		s.Cursor(s.CursorPointer),
		s.NoShrink(true),
		theme.HoverFade,
		s.Background(func() s.Color {
			p := pal.Get()
			if open.Get() {
				return p.SurfaceActive
			}
			if hovered.Get() {
				return p.SurfaceHover
			}
			return s.Transparent
		}),
	)
	ui.Effect(func() {
		st.Track(state.DomainData)
		_ = tick.Get()
		_ = pal.Get()
		_ = open.Get()
		_ = hovered.Get()
		btn.Repaint()
	})
	btn.Draw(func(pt *ui.Painter, r ui.Rect) {
		rl, ok := account()
		if !ok {
			return
		}
		usage.PaintProviderRingIcon(pt, r, rl.ProviderID, usage.ProviderRings(rl, usageNow()), pal.Peek(), open.Peek() || hovered.Peek())
	})
	btn.Label(func() string {
		st.Track(state.DomainData)
		rl, ok := account()
		if !ok {
			return "Usage limits"
		}
		return usage.ProviderAccessibleLabel(st, rl)
	}).
		Tooltip(func() string {
			st.Track(state.DomainData)
			_ = tick.Get()
			rl, ok := account()
			if !ok {
				return "Usage limits"
			}
			return usage.ProviderTooltip(st, rl, usageNow())
		}).
		OnHover(func(in bool) { hovered.Set(in) }).
		OnClick(func() {
			if openKey.Peek() == accKey {
				openKey.Set("")
			} else {
				openKey.Set(accKey)
			}
		})

	ui.PopoverBase(btn, open, func(panel ui.Element) {
		panel.Key("sb-usage-pop-"+accKey).Style(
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
			ui.ScrollView().Key("sb-usage-list-"+accKey).Style(s.Width(s.Fill), s.Shrink(1), s.MinHeight(0), s.Gap(10)).Children(func() {
				ui.Dynamic(func() {
					if !open.Get() {
						return
					}
					st.Track(state.DomainData, state.DomainTheme)
					_ = tick.Get()
					rl, ok := account()
					if !ok {
						return
					}
					p := theme.Current()
					key := "sb-usage-" + accKey
					ui.Column().Key(key).Style(s.Width(s.Fill), s.Gap(10), s.NoShrink(true)).Children(func() {
						usage.ProviderSummary(key, st, p, rl, usageNow())
					})
				})
			})
			theme.Divider()
			ui.Dynamic(func() {
				st.Track(state.DomainTheme)
				p := theme.Current()
				ui.Row().Style(s.Width(s.Fill), s.NoShrink(true), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
					sidebarUsagePopButton(p, "sb-usage-settings-"+accKey, "gearshape", "Usage settings", "Usage settings", func() {
						openKey.Set("")
						st.Navigate(state.Route{Kind: state.RouteSettings, Section: "usage"})
					})
					sidebarUsagePopButton(p, "sb-usage-refresh-"+accKey, "arrow.clockwise", "Refresh", "Refresh usage limits", func() {
						st.PollRateLimits(usageNow(), true, true)
					})
				})
			})
		})
	}, ui.Placement{Side: ui.SideTop, Align: s.Start, Offset: sidebarUsagePopGap})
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
