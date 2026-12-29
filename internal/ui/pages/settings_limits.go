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
	// limits is the account's latest usage; seen is false before any.
	limits protocol.ProviderRateLimits
	seen   bool
}

// subscriptionLimitCards lists the local Claude/Codex providers (whether or
// not usage was seen yet) plus any provider account a remote host reported.
// An account that several hosts use has one card.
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
	var reported []protocol.ProviderRateLimits
	for _, card := range cards {
		if rl, ok := st.RateLimitsFor(card.hostID, card.providerID); ok {
			reported = append(reported, rl)
		}
	}
	latest := make(map[string]protocol.ProviderRateLimits)
	for _, rl := range usage.OnePerAccount(reported) {
		latest[state.RateLimitKey(rl.HostID, rl.ProviderID)] = rl
	}
	out := cards[:0]
	for _, card := range cards {
		if _, ok := st.RateLimitsFor(card.hostID, card.providerID); ok {
			if card.limits, card.seen = latest[state.RateLimitKey(card.hostID, card.providerID)]; !card.seen {
				continue // Shown on the card of another host.
			}
		}
		out = append(out, card)
	}
	return out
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
			if card.seen {
				shown = append(shown, card.limits)
			}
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
				key := "usage-limits-" + state.RateLimitKey(card.hostID, card.providerID)
				rl, ok := card.limits, card.seen
				plan := card.plan
				if plan == "" && ok {
					plan = rl.PlanLabel
				}
				theme.CardSurface(ui.Column().Key(key), p).
					Style(s.Grow(1), s.Basis(260), s.Padding(theme.Space16), s.Gap(theme.Space12)).
					Children(func() {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(theme.Space8)).Children(func() {
							name := usage.AccountName(st, protocol.ProviderRateLimits{ProviderID: card.providerID, HostID: card.hostID})
							theme.Label(theme.BodyStrong, name, s.Color{}).Style(s.SingleLine(true))
							if plan != "" {
								theme.NeutralChip(plan)
							}
						})
						if ok && len(rl.Windows) > 0 {
							usage.WindowRows(key, p, rl, now)
						}
						theme.Label(theme.Small, usage.StatusLine(rl, ok, now), p.TextMuted)
					})
			}
		})
	})
}
