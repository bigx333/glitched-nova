package mobile

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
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

const usageRingSize, usageRingGap, usageBtnPad float32 = 28, 2, 4

// usageReported reports whether an account says how much of its limits is used.
func usageReported(st *state.AppState) bool {
	_ = st.Track(state.DomainData, state.DomainConnection)
	return slices.ContainsFunc(usage.Reporting(st), func(rl protocol.ProviderRateLimits) bool { return len(rl.Windows) > 0 })
}

// renderUsageButton shows the desktop sidebar's usage rings, one per account,
// in the nav bar, where room is how wide it can be. A tap opens the details of
// all accounts.
func renderUsageButton(st *state.AppState, s *Shell, room func() float32) {
	open := ui.NewSignal(false)
	tick := usage.KeepCurrent(st, usageNow, open.Get)
	accounts := func() []protocol.ProviderRateLimits {
		st.Track(state.DomainData, state.DomainConnection)
		_ = tick.Get()
		return usage.Reporting(st)
	}
	btn := ui.Row().Key("mobile-usage-btn").
		Style(style.MinHeight(HitMin), style.MinWidth(HitMin), style.Padding(0, usageBtnPad), style.Gap(usageRingGap), style.Align(style.Center), style.Justify(style.Center), style.Radius(RadiusChip)).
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
			all := accounts()
			shown, more, fits := usageInBar(slices.Clone(all), room())
			for i, rl := range shown {
				ui.Box().Style(style.Width(usageRingSize), style.Height(usageRingSize), style.NoShrink(true)).Draw(func(pt *ui.Painter, r ui.Rect) {
					usage.PaintProviderRingIcon(pt, r, rl.ProviderID, usage.ProviderRings(rl, usageNow()), theme.Current(), false)
					if n := usage.AccountNumber(all, rl); more > 0 && !fits && i == len(shown)-1 {
						usage.PaintBadge(pt, r, moreAccounts(more), theme.Current())
					} else if n > 0 {
						usage.PaintBadge(pt, r, strconv.Itoa(n), theme.Current())
					}
				})
			}
			switch {
			case more > 0 && fits:
				Label(Meta, moreAccounts(more), theme.Roles.TextSecondary).Style(style.SingleLine(true))
			case len(shown) == 0 && st.RateLimitsLoading():
				theme.Spinner(16, theme.Current().TextSecondary)
			case len(shown) == 0:
				theme.Icon("clock", IconNav, theme.Roles.TextSecondary)
			}
		})
	})
	renderUsageSheet(st, s, open, accounts)
}

func moreAccounts(n int) string { return fmt.Sprintf("+%d", n) }

// usageInBar picks the accounts whose rings fit in room, those closest to a
// limit if not all do, and counts the others. One ring always shows; fits is
// false if the count has no room beside it.
func usageInBar(all []protocol.ProviderRateLimits, room float32) (shown []protocol.ProviderRateLimits, more int, fits bool) {
	fit := max(int((room-2*usageBtnPad+usageRingGap)/(usageRingSize+usageRingGap)), 1)
	if len(all) <= fit {
		return all, 0, true
	}
	now := usageNow()
	used := func(rl protocol.ProviderRateLimits) (most float64) {
		for _, ring := range usage.ProviderRings(rl, now) {
			if ring.State == usage.RingRejected {
				return math.MaxFloat64
			}
			most = max(most, ring.Used)
		}
		return most
	}
	slices.SortStableFunc(all, func(a, b protocol.ProviderRateLimits) int { return cmp.Compare(used(b), used(a)) })
	for n := fit; n > 0; n-- {
		label := navTextWidth(Meta, moreAccounts(len(all)-n))
		if 2*usageBtnPad+float32(n)*(usageRingSize+usageRingGap)+label <= room {
			return all[:n], len(all) - n, true
		}
	}
	return all[:1], len(all) - 1, false
}

func renderUsageSheet(st *state.AppState, s *Shell, open *ui.Signal[bool], accounts func() []protocol.ProviderRateLimits) {
	Sheet(s, open, SheetSpec{Detents: []float32{0.78}, Title: "Usage limits"}, func() {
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
						key := "mobile-usage-" + state.UsageKey(rl)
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
