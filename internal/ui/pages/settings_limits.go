package pages

import (
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/usage"
)

// providerPlan is the plan shown beside the account in Settings → Providers:
// the CLI auth probe's PlanLabel, else the plan the rate-limit stream reported.
func providerPlan(st *state.AppState, prov protocol.ProviderInfo) string {
	if plan := strings.TrimSpace(prov.PlanLabel); plan != "" {
		return plan
	}
	if rl, ok := st.RateLimitsFor(prov.HostID, prov.ID); ok {
		return strings.TrimSpace(rl.PlanLabel)
	}
	return ""
}

type limitsCard struct {
	plan   string
	limits protocol.ProviderRateLimits
}

// subscriptionLimitCards lists the accounts of the usage icons and, besides,
// Claude and Codex if they are installed here but not signed in.
func subscriptionLimitCards(st *state.AppState) []limitsCard {
	var cards []limitsCard
	listed := make(map[string]bool)
	add := func(rl protocol.ProviderRateLimits, plan string) {
		listed[rl.ProviderID] = listed[rl.ProviderID] || !st.IsRemoteHost(rl.HostID)
		cards = append(cards, limitsCard{limits: rl, plan: plan})
	}
	plans := make(map[string]string)
	for _, prov := range st.Providers {
		if !st.IsRemoteHost(prov.HostID) {
			plans[prov.ID] = providerPlan(st, prov)
		}
	}
	for _, rl := range usage.Reporting(st) {
		plan := rl.PlanLabel
		if plan == "" && rl.PoolAccountID == "" && !st.IsRemoteHost(rl.HostID) {
			plan = plans[rl.ProviderID]
		}
		add(rl, plan)
	}
	for _, prov := range st.Providers {
		if usage.SupportsLimits(prov.ID) && prov.Available && !st.IsRemoteHost(prov.HostID) && !listed[prov.ID] {
			add(protocol.ProviderRateLimits{ProviderID: prov.ID, HostID: "local"}, plans[prov.ID])
		}
	}
	return cards
}

// renderSubscriptionLimits renders a card per provider account with a bar
// per usage window (Settings → Usage & cost).
func renderSubscriptionLimits(st *state.AppState, _ time.Time) {
	c := ui.Current()
	pal := pagePalette(st)
	rev := ui.NewSignal(0)
	ui.Dynamic(func() {
		_ = rev.Get()
		if st != nil {
			_ = st.Track(state.DomainData, state.DomainTheme)
		}
		p := pal.Get()
		now := time.Now()
		cards := subscriptionLimitCards(st)
		if len(cards) == 0 {
			return
		}
		shown := make([]protocol.ProviderRateLimits, 0, len(cards))
		for _, card := range cards {
			shown = append(shown, card.limits)
		}
		// Redraw for countdowns, resets and the next poll, never every frame.
		if d := st.RateLimitRefreshIn(now, shown...); d > 0 {
			cancel := c.After(d, func() {
				rev.Set(rev.Peek() + 1)
			})
			ui.OnCleanup(cancel)
		}
		setGroupTitle("Subscription limits", func() {
			setAction("usage-limits-refresh", theme.ButtonGhost, "arrow.clockwise", "Refresh", func() {
				st.PollRateLimits(time.Now(), true, true)
				rev.Set(rev.Peek() + 1)
			})
		})
		ui.Row().Key("usage-limits-card").Style(s.Width(s.Fill), s.Gap(theme.Space12), s.Wrap(true), s.Align(s.Start)).Children(func() {
			for _, card := range cards {
				rl, plan := card.limits, card.plan
				key := "usage-limits-" + state.UsageKey(rl)
				setSurface(ui.Column().Key(key)).
					Style(s.Grow(1), s.Basis(260), s.Padding(theme.Space16), s.Gap(theme.Space12)).
					Children(func() {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(theme.Space8)).Children(func() {
							name := usage.AccountName(st, rl)
							theme.Label(theme.BodyStrong, name, s.Color{}).Style(s.SingleLine(true))
							if plan != "" {
								theme.NeutralChip(plan)
							}
						})
						if len(rl.Windows) > 0 {
							usage.WindowRows(key, p, rl, now)
						}
						theme.Label(theme.Small, usage.StatusLine(rl, true, now), p.TextMuted)
					})
			}
		})
	})
}
