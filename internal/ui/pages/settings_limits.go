package pages

import (
	"strings"
	"time"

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
	hostID     string
	providerID string
	plan       string
}

// subscriptionLimitCards lists the local Claude/Codex providers (whether or
// not usage was seen yet) plus any provider account a remote host reported.
func subscriptionLimitCards(st *state.AppState) []limitsCard {
	var cards []limitsCard
	seen := make(map[string]bool)
	for _, prov := range st.Providers {
		if !usage.SupportsLimits(prov.ID) || !prov.Available {
			continue
		}
		key := state.RateLimitKey(prov.HostID, prov.ID)
		if seen[key] {
			continue
		}
		seen[key] = true
		cards = append(cards, limitsCard{hostID: prov.HostID, providerID: prov.ID, plan: providerPlan(st, prov)})
	}
	for _, rl := range st.RateLimitsForHost("local") {
		if key := state.RateLimitKey("", rl.ProviderID); !seen[key] {
			seen[key] = true
			cards = append(cards, limitsCard{providerID: rl.ProviderID, plan: rl.PlanLabel})
		}
	}
	for _, h := range st.Hosts {
		if !st.IsRemoteHost(h.ID) {
			continue
		}
		for _, rl := range st.RateLimitsForHost(h.ID) {
			if key := state.RateLimitKey(h.ID, rl.ProviderID); !seen[key] {
				seen[key] = true
				cards = append(cards, limitsCard{hostID: h.ID, providerID: rl.ProviderID, plan: rl.PlanLabel})
			}
		}
	}
	return cards
}

// renderSubscriptionLimits renders a card per provider account with a bar
// per usage window (Settings → Usage & cost).
func renderSubscriptionLimits(c *ui.Context, st *state.AppState, now time.Time) {
	cards := subscriptionLimitCards(st)
	if len(cards) == 0 {
		return
	}
	shown := make([]protocol.ProviderRateLimits, 0, len(cards))
	for _, card := range cards {
		if rl, ok := st.RateLimitsFor(card.hostID, card.providerID); ok {
			shown = append(shown, rl)
		}
	}
	// Redraw for countdowns, resets and the next poll, never every frame.
	c.After(st.RateLimitRefreshIn(now, shown...))
	pal := theme.Current(c)
	cardBox(c, "usage-limits-card").Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			ui.Text(c, "Subscription limits").FontSize(13.5).Bold().TextColor(pal.Text)
			subtleActionButton(c, "usage-limits-refresh", "arrow.clockwise", "Refresh", false, func() {
				st.PollRateLimits(time.Now(), true, true)
			})
		})
		ui.Row(c).FillWidth().Gap(12).Wrap().Children(func() {
			for _, card := range cards {
				key := "usage-limits-" + state.RateLimitKey(card.hostID, card.providerID)
				rl, ok := st.RateLimitsFor(card.hostID, card.providerID)
				plan := card.plan
				if plan == "" && ok {
					plan = rl.PlanLabel
				}
				ui.Column(c.Key(key)).
					Grow(1).
					Basis(260).
					Padding(12).
					Radius(10).
					Background(pal.Surface).
					Border(1, pal.BorderSubtle).
					Gap(10).
					Children(func() {
						ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
							name := usage.ProviderName(card.providerID)
							if st.IsRemoteHost(card.hostID) {
								name += " · " + st.HostDisplayName(card.hostID)
							}
							ui.Text(c, name).FontSize(12.5).Bold().TextColor(pal.Text).SingleLine()
							if plan != "" {
								theme.Badge(c, plan, pal.Accent, pal.AccentSoft)
							}
						})
						if ok && len(rl.Windows) > 0 {
							usage.WindowRows(c, key, pal, rl, now)
						}
						ui.Text(c, usage.StatusLine(rl, ok, now)).FontSize(10.5).TextColor(pal.TextMuted)
					})
			}
		})
	})
}
