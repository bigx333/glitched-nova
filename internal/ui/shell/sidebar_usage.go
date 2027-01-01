package shell

import (
	"slices"
	"strconv"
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
	return st.Sidebar.NavPosition == state.NavBottom || len(usage.Reporting(st)) > sidebarUsageInlineMax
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
	openKey := ui.NewSignal("")
	tick := usage.KeepCurrent(st, func() time.Time { return usageNow() }, func() bool { return openKey.Get() != "" })
	ui.Watch(func() uint64 { return st.Track(state.DomainData) }, func(_, _ uint64) {
		if key := openKey.Peek(); key != "" {
			if _, ok := sidebarUsageAccount(usage.Reporting(st), key); !ok {
				openKey.Set("")
			}
		}
	})

	accountKeys := ui.NewMemoFunc(func() []string {
		st.Track(state.DomainData)
		accounts := usage.Reporting(st)
		keys := make([]string, len(accounts))
		for i, rl := range accounts {
			keys[i] = state.UsageKey(rl)
		}
		return keys
	}, slices.Equal)
	pal := watchPalette(st)
	icons := func() {
		ui.For(accountKeys.Get, func(k string) string { return k }, func(accKey string) {
			renderSidebarUsageIcon(st, accKey, openKey, tick, pal)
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
		if state.UsageKey(rl) == key {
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
		accounts := usage.Reporting(st)
		rl, ok := sidebarUsageAccount(accounts, accKey)
		if !ok {
			return
		}
		usage.PaintProviderRingIcon(pt, r, rl.ProviderID, usage.ProviderRings(rl, usageNow()), pal.Peek(), open.Peek() || hovered.Peek())
		if n := usage.AccountNumber(accounts, rl); n > 0 {
			usage.PaintBadge(pt, r, strconv.Itoa(n), pal.Peek())
		}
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
				theme.SurfaceRow(theme.Roles.Popover).Style(s.Width(s.Fill), s.NoShrink(true), s.Justify(s.SpaceBetween)).Children(func() {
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
			fg := theme.OnPopover(theme.Roles.TextSecondary)
			if hovered.Get() {
				fg = theme.OnPopover(theme.Roles.Text)
			}
			theme.Icon(icon, 12, fg(p))
		})
		ui.Text(text).Style(s.SingleLine(true))
	})
}
