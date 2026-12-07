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
func renderSubscriptionLimits(st *state.AppState, now time.Time) {
	c := ui.Current()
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
	// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
	c.After(st.RateLimitRefreshIn(now, shown...))
	pal := theme.Current()
	setGroupTitle("Subscription limits", func() {
		setAction("usage-limits-refresh", theme.ButtonGhost, "arrow.clockwise", "Refresh", func() {
			st.PollRateLimits(time.Now(), true, true)
		})
	})
	ui.Row().Key("usage-limits-card").Style(s.Width(s.Fill), s.Gap(theme.Space12), s.Wrap(true), s.Align(s.Start)).Children(func() {
		// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		for _, card := range cards {
			key := "usage-limits-" + state.RateLimitKey(card.hostID, card.providerID)
			rl, ok := st.RateLimitsFor(card.hostID, card.providerID)
			plan := card.plan
			if plan == "" && ok {
				plan = rl.PlanLabel
			}
			theme.CardSurface(ui.Column().Key(key), pal).
				Grow(1).
				Basis(260).
				Padding(theme.Space16).
				Gap(theme.Space12).
				Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(theme.Space8)).Children(func() {
						name := usage.ProviderName(card.providerID)
						if st.IsRemoteHost(card.hostID) {
							name += " · " + st.HostDisplayName(card.hostID)
						}
						theme.Label(theme.BodyStrong, name, s.Color{}).SingleLine()
						if plan != "" {
							theme.NeutralChip(plan)
						}
					})
					if ok && len(rl.Windows) > 0 {
						usage.WindowRows(key, pal, rl, now)
					}
					theme.Label(theme.Small, usage.StatusLine(rl, ok, now), pal.TextMuted)
				})
		}
	})
}
