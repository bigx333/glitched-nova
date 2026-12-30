package mobile

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/usage"
)

var usageNow = time.Now

const (
	usageRingSize float32 = 28
	// usageBarRest is what the rest of the Agents tab's nav bar can take up.
	usageBarRest float32 = 290
)

// renderUsageButton shows the desktop sidebar's usage rings, one per account,
// in the nav bar. A tap opens the details of all accounts.
func renderUsageButton(st *state.AppState) {
	c := ui.Current()
	open := ui.NewSignal(false)
	tick := usage.KeepCurrent(st, usageNow, open.Get)
	accounts := func() []protocol.ProviderRateLimits {
		st.Track(state.DomainData, state.DomainConnection)
		_ = tick.Get()
		return usage.Reporting(st)
	}
	btn := ui.Row().Key("mobile-usage-btn").
		Style(style.MinHeight(HitMin), style.MinWidth(HitMin), style.Padding(0, 4), style.Gap(2), style.Align(style.Center), style.Justify(style.Center), style.Radius(RadiusChip)).
		Role(ui.RoleButton).
		Label("Usage limits").
		Description(func() string {
			var lines []string
			for _, rl := range accounts() {
				lines = append(lines, usage.ProviderTooltip(st, rl, usageNow()))
			}
			return strings.Join(lines, "\n")
		}).
		OnClick(func() {
			mygo.Haptics.Selection()
			open.Set(true)
		})
	PressFill(btn, theme.Palette{}).Children(func() {
		ui.Dynamic(func() {
			shown, more := usageInBar(st, accounts(), c.Size().Get().Width)
			for _, rl := range shown {
				ui.Box().Style(style.Width(usageRingSize), style.Height(usageRingSize), style.NoShrink(true)).Draw(func(pt *ui.Painter, r ui.Rect) {
					usage.PaintProviderRingIcon(pt, r, rl.ProviderID, usage.ProviderRings(rl, usageNow()), theme.Current(), false)
				})
			}
			switch {
			case more > 0:
				Label(Meta, fmt.Sprintf("+%d", more), theme.Current().TextSecondary).Style(style.SingleLine(true))
			case len(shown) == 0 && st.RateLimitsLoading():
				theme.Spinner(16, theme.Current().TextSecondary)
			case len(shown) == 0:
				theme.Icon("clock", IconNav, theme.Current().TextSecondary)
			}
		})
	})
	renderUsageSheet(st, open, accounts)
}

// usageInBar picks the accounts whose rings fit in a nav bar of this width, those
// closest to a limit if not all do, and counts the others.
func usageInBar(st *state.AppState, all []protocol.ProviderRateLimits, width float32) (shown []protocol.ProviderRateLimits, more int) {
	fit := max(int((width-usageBarRest)/(usageRingSize+2)), 1)
	if len(all) <= fit {
		return all, 0
	}
	level := func(rl protocol.ProviderRateLimits) int {
		l, _ := usage.Highest(st, []protocol.ProviderRateLimits{rl}, usageNow())
		return l
	}
	slices.SortStableFunc(all, func(a, b protocol.ProviderRateLimits) int { return cmp.Compare(level(b), level(a)) })
	if fit == 1 { // No room for a count.
		return all[:1], 0
	}
	return all[:fit-1], len(all) - fit + 1
}

func renderUsageSheet(st *state.AppState, open *ui.Signal[bool], accounts func() []protocol.ProviderRateLimits) {
	Sheet(open, SheetSpec{Detents: []float32{0.78}, Title: "Usage limits"}, func() {
		ui.ScrollView().Key("mobile-usage-scroll").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(0, ScreenMargin, 24, ScreenMargin), style.Gap(12)).Children(func() {
				ui.Dynamic(func() {
					if !open.Get() {
						return
					}
					all := accounts()
					st.Track(state.DomainTheme)
					online, loading := st.Connection == "" || st.Connection == state.ConnConnected, st.RateLimitsLoading()
					switch {
					case len(all) > 0 && !online:
						Notice(theme.ToneWarning, "The hub can't be reached. These numbers may be old.")
					case len(all) > 0 && st.RateLimitsFailed():
						Notice(theme.ToneWarning, "The last refresh failed.")
					case len(all) > 0:
					case !online:
						EmptyState(theme.EmptyStateSpec{Icon: "clock", Title: "The hub can't be reached", Body: "Usage limits appear when the phone is connected again."})
					case loading:
						EmptyState(theme.EmptyStateSpec{Icon: "clock", Title: "Loading usage limits…"})
					case st.RateLimitsFetchedAt().IsZero():
						EmptyState(theme.EmptyStateSpec{Icon: "clock", Title: "Couldn't load usage limits", Body: "The hub didn't answer or doesn't report them."})
					default:
						EmptyState(theme.EmptyStateSpec{Icon: "clock", Title: "No usage limits yet", Body: "Limits of Claude Code and Codex accounts appear here after their next turn."})
					}
					for _, rl := range all {
						key := "mobile-usage-" + state.RateLimitKey(rl.HostID, rl.ProviderID)
						Group(func() {
							ui.Column().Key(key).Style(style.Width(style.Fill), style.Padding(14, ScreenMargin), style.Gap(10)).Children(func() {
								usage.ProviderSummary(key, st, theme.Current(), rl, usageNow())
							})
						})
					}
					Button("mobile-usage-refresh", ButtonSpec{Variant: ButtonTonal, Icon: "arrow.clockwise", Label: "Refresh", AccessLabel: "Refresh usage limits", Loading: loading, Disabled: loading || !online}).
						OnClick(func() { st.PollRateLimits(usageNow(), true, true) })
				})
			})
		})
	})
}
