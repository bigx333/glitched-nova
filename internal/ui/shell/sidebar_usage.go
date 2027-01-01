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

const sidebarUsageIconSize = 28

// renderSidebarUsageStrip shows the usage icons in a row of their own, above a
// footer that has the page icons.
func renderSidebarUsageStrip(st *state.AppState) {
	renderSidebarUsage(st, func(icons func()) {
		theme.Divider()
		ui.Row().Key("sb-usage-strip").
			Style(s.Width(s.Fill), s.Padding(4, 2, 4, 2), s.Gap(4), s.Align(s.Center), s.Wrap(true), s.NoShrink(true)).
			Children(icons)
	})
}

// renderSidebarUsageFooterRow shows the usage icons in the footer.
func renderSidebarUsageFooterRow(st *state.AppState) {
	renderSidebarUsage(st, func(icons func()) {
		ui.Row().Key("sb-usage-icons").Style(s.Align(s.Center), s.Gap(2), s.NoShrink(true)).Children(icons)
	})
}

// renderSidebarUsage shows one icon per provider, whose popover has the details
// of each of its accounts.
func renderSidebarUsage(st *state.AppState, wrap func(icons func())) {
	openKey := ui.NewSignal("")
	tick := usage.KeepCurrent(st, func() time.Time { return usageNow() }, func() bool { return openKey.Get() != "" })
	ui.Watch(func() uint64 { return st.Track(state.DomainData) }, func(_, _ uint64) {
		if key := openKey.Peek(); key != "" {
			if len(sidebarUsageAccounts(st, key)) == 0 {
				openKey.Set("")
			}
		}
	})

	providers := ui.NewMemoFunc(func() []string {
		st.Track(state.DomainData)
		var ids []string
		for _, accounts := range usage.ByProvider(usage.Reporting(st)) {
			ids = append(ids, accounts[0].ProviderID)
		}
		return ids
	}, slices.Equal)
	pal := watchPalette(st)
	icons := func() {
		ui.For(providers.Get, func(id string) string { return id }, func(providerID string) {
			renderSidebarUsageIcon(st, providerID, openKey, tick, pal)
		})
	}
	ui.Show(func() bool { return len(providers.Get()) > 0 }, func() {
		wrap(icons)
	})
}

func syncPopoverOpen(openKey *ui.Signal[string], key string) *ui.Signal[bool] {
	open := ui.NewSignal(false)
	ui.Watch(func() bool { return openKey.Get() == key }, func(v, _ bool) { open.Set(v) })
	ui.Watch(open.Get, func(v, _ bool) {
		if !v && openKey.Peek() == key {
			openKey.Set("")
		}
	})
	return open
}

func sidebarUsageAccounts(st *state.AppState, providerID string) []protocol.ProviderRateLimits {
	return slices.DeleteFunc(usage.Reporting(st), func(rl protocol.ProviderRateLimits) bool { return rl.ProviderID != providerID })
}

func renderSidebarUsageIcon(st *state.AppState, providerID string, openKey *ui.Signal[string], tick *ui.Signal[uint64], pal *ui.Signal[theme.Palette]) {
	open := syncPopoverOpen(openKey, providerID)
	hovered := ui.NewSignal(false)

	btn := ui.ButtonBase().Key("sb-usage-btn-"+providerID).Style(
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
		rings := usage.SharedRings(sidebarUsageAccounts(st, providerID), usageNow())
		usage.PaintProviderRingIcon(pt, r, providerID, rings, pal.Peek(), open.Peek() || hovered.Peek())
	})
	btn.Label(func() string {
		st.Track(state.DomainData)
		accounts := sidebarUsageAccounts(st, providerID)
		if len(accounts) == 0 {
			return "Usage limits"
		}
		return usage.SharedAccessibleLabel(st, accounts)
	}).
		Tooltip(func() string {
			st.Track(state.DomainData)
			_ = tick.Get()
			accounts := sidebarUsageAccounts(st, providerID)
			if len(accounts) == 0 {
				return "Usage limits"
			}
			return usage.SharedTooltip(st, accounts, usageNow())
		}).
		OnHover(func(in bool) { hovered.Set(in) }).
		OnClick(func() {
			if openKey.Peek() == providerID {
				openKey.Set("")
			} else {
				openKey.Set(providerID)
			}
		})

	ui.PopoverBase(btn, open, func(panel ui.Element) {
		panel.Key("sb-usage-pop-"+providerID).Style(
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
			ui.ScrollView().Key("sb-usage-list-"+providerID).Style(s.Width(s.Fill), s.Shrink(1), s.MinHeight(0), s.Gap(10)).Children(func() {
				ui.Dynamic(func() {
					if !open.Get() {
						return
					}
					st.Track(state.DomainData, state.DomainTheme)
					_ = tick.Get()
					p := theme.Current()
					for i, rl := range sidebarUsageAccounts(st, providerID) {
						if i > 0 {
							theme.Divider()
						}
						key := "sb-usage-" + state.UsageKey(rl)
						ui.Column().Key(key).Style(s.Width(s.Fill), s.Gap(10), s.NoShrink(true)).Children(func() {
							usage.ProviderSummary(key, st, p, rl, usageNow())
						})
					}
				})
			})
			theme.Divider()
			ui.Dynamic(func() {
				st.Track(state.DomainTheme)
				p := theme.Current()
				theme.SurfaceRow(theme.Roles.Popover).Style(s.Width(s.Fill), s.NoShrink(true), s.Justify(s.SpaceBetween)).Children(func() {
					sidebarUsagePopButton(p, "sb-usage-settings-"+providerID, "gearshape", "Usage settings", "Usage settings", func() {
						openKey.Set("")
						st.Navigate(state.Route{Kind: state.RouteSettings, Section: "usage"})
					})
					sidebarUsagePopButton(p, "sb-usage-refresh-"+providerID, "arrow.clockwise", "Refresh", "Refresh usage limits", func() {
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
