package accountpool

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
)

// limitsRefreshIntervalMS is how old an account's usage may be when somebody
// looks at it. Usage requests that come too often get refused.
const limitsRefreshIntervalMS = int64(60 * 1000)

// usageProblem is why an account's usage isn't known, in words for the user,
// and when to ask again if not at the next chance.
type usageProblem struct {
	text    string
	since   int64
	retryAt int64
}

const signInAgain = "Sign in to it again in Settings → Account pool."

func loginProblem(adapter providerAdapter, err error) usageProblem {
	var transient *transientRefreshError
	if errors.As(err, &transient) {
		return unreachableUsage(adapter)
	}
	return usageProblem{text: adapter.upstreamName() + " no longer accepts this account's login. " + signInAgain}
}

func unreachableUsage(adapter providerAdapter) usageProblem {
	return usageProblem{text: "The hub couldn't reach " + adapter.upstreamName() + " to ask for the usage. It tries again every few minutes; Refresh tries now."}
}

// refusedUsage explains an answer without usage that Nova can read.
func refusedUsage(adapter providerAdapter, status int, nowMS int64) usageProblem {
	name := adapter.upstreamName()
	switch {
	case status == 0:
		return usageProblem{text: "Nova doesn't know which " + name + " account this is, so it can't ask for the usage. " + signInAgain}
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return usageProblem{text: fmt.Sprintf("%s refused to show this account's usage (HTTP %d). %s", name, status, signInAgain)}
	case status == http.StatusTooManyRequests:
		// Not longer than the regular check waits, so that this isn't skipped.
		return usageProblem{
			text:    name + " was asked for the usage too often. Nova asks again in a few minutes.",
			retryAt: nowMS + usageRefreshIntervalMS - limitsRefreshIntervalMS,
		}
	case status/100 == 2:
		return usageProblem{text: name + "'s answer has no usage that this version of Nova understands. Update Nova on the hub if this stays."}
	}
	return usageProblem{text: fmt.Sprintf("%s couldn't show the usage (HTTP %d). Nova asks again every few minutes; Refresh asks now.", name, status)}
}

func (h *Hub) noteUsageProblem(id string, p usageProblem) {
	h.mu.Lock()
	before := h.usageProblems[id]
	if p == (usageProblem{}) {
		delete(h.usageProblems, id)
	} else {
		p.since = before.since
		if before.text == "" {
			p.since = h.now()
		}
		h.usageProblems[id] = p
	}
	h.mu.Unlock()
	if before.text != p.text {
		h.onUsage()
		h.onChange() // pool.status shows the failure even when routing is off.
	}
}

func (h *Hub) noteOrganization(id, organization string) {
	if organization == "" {
		return
	}
	h.mu.Lock()
	changed := h.organizations[id] != organization
	h.organizations[id] = organization
	h.mu.Unlock()
	if changed {
		h.onUsage()
	}
}

// servesOwn reports whether sessions of provider use this daemon's own pool
// accounts, not a parent's or the login of the CLI.
func (s *Service) servesOwn(ctx context.Context, provider protocol.PoolProvider) bool {
	enabled, err := s.store.IsPoolProviderRoutingEnabled(ctx, provider)
	return err == nil && enabled && s.parentFor(ctx, provider) == nil
}

// UsesParent reports whether the sessions of a provider use the account pool of
// another daemon.
func (s *Service) UsesParent(ctx context.Context, providerID string) bool {
	provider := protocol.PoolProvider(providerID)
	return s.parentFor(ctx, provider) != nil && s.CanServe(ctx, provider)
}

// RefreshLimits asks for the usage of the accounts that UsageLimits lists,
// unless it did so just before. An empty providerID is for all providers.
func (s *Service) RefreshLimits(ctx context.Context, providerID string) {
	serves := map[protocol.PoolProvider]bool{}
	for _, p := range []protocol.PoolProvider{protocol.PoolProviderClaude, protocol.PoolProviderCodex} {
		serves[p] = (providerID == "" || providerID == string(p)) && s.servesOwn(ctx, p)
	}
	s.hub.refreshUsageOf(ctx, limitsRefreshIntervalMS, func(a protocol.PoolAccount) bool { return serves[a.Provider] })
}

// UsageLimits returns the usage of each account of the pool that is on and
// that sessions can use. One whose usage isn't known says why. An app that
// keeps one entry per provider keeps the last, so the account that was used
// last comes last, after those whose usage isn't known.
func (s *Service) UsageLimits(ctx context.Context, providerID string) ([]protocol.ProviderRateLimits, error) {
	accounts, err := s.hub.listAccounts(ctx)
	if err != nil {
		return nil, err
	}
	quotas, err := s.store.ListPoolQuotas(ctx)
	if err != nil {
		return nil, err
	}
	type entry struct {
		limits   protocol.ProviderRateLimits
		known    int
		lastUsed int64
	}
	var entries []entry
	number := map[protocol.PoolProvider]int{}
	serves := map[protocol.PoolProvider]bool{}
	for _, a := range accounts {
		if !a.Enabled || providerID != "" && providerID != string(a.Provider) {
			continue
		}
		if _, asked := serves[a.Provider]; !asked {
			serves[a.Provider] = s.servesOwn(ctx, a.Provider)
		}
		if !serves[a.Provider] {
			continue
		}
		number[a.Provider]++
		e := entry{limits: s.usageLimits(a, quotas[a.ID])}
		e.limits.AccountNumber = number[a.Provider]
		if len(e.limits.Windows) > 0 {
			e.known = 1
		}
		if a.LastUsedAt != nil {
			e.lastUsed = *a.LastUsedAt
		}
		entries = append(entries, e)
	}
	slices.SortStableFunc(entries, func(a, b entry) int {
		return cmp.Or(cmp.Compare(a.known, b.known), cmp.Compare(a.lastUsed, b.lastUsed))
	})
	out := make([]protocol.ProviderRateLimits, len(entries))
	for i, e := range entries {
		out[i] = e.limits
	}
	return out, nil
}

func (s *Service) usageLimits(a protocol.PoolAccount, q protocol.PoolQuota) protocol.ProviderRateLimits {
	s.hub.mu.Lock()
	organization, problem := s.hub.organizations[a.ID], s.hub.usageProblems[a.ID]
	s.hub.mu.Unlock()
	rl := protocol.ProviderRateLimits{
		ProviderID: string(a.Provider), PoolAccountID: a.ID, AccountKey: knownAccountKey(a, organization),
		AccountName: orStr(strings.TrimSpace(a.Email), strings.TrimSpace(a.Label)),
		PlanLabel:   planLabel(a), Windows: limitWindows(a.Provider, q),
	}
	if q.ObservedAt != nil && len(rl.Windows) > 0 {
		at := time.UnixMilli(*q.ObservedAt).UTC()
		rl.UpdatedAt = &at
	}
	if problem.text != "" {
		since := time.UnixMilli(problem.since).UTC()
		rl.UnavailableSince = &since
	}
	apiKey := a.Kind == protocol.PoolAccountKindAPIKey
	_, err := s.secrets.ReadAccount(a.ID)
	switch {
	case apiKey && (err != nil || q.Error != ""):
		rl.Unavailable = "This API key doesn't work any more. Add a new one in Settings → Account pool."
	case err != nil:
		rl.Unavailable = "The hub has no login for this account any more. " + signInAgain
	case q.Error != "":
		rl.Unavailable = loginProblem(s.hub.adapters[a.Provider], errors.New(q.Error)).text
	case problem.text != "":
		rl.Unavailable = problem.text
	case apiKey && len(rl.Windows) == 0:
		rl.Unavailable = "This is an API key. It is billed by use and has no subscription limits."
	}
	return rl
}

func planLabel(a protocol.PoolAccount) string {
	if a.Kind == protocol.PoolAccountKindAPIKey {
		return "API key"
	}
	brand := map[protocol.PoolProvider]string{protocol.PoolProviderClaude: "Claude", protocol.PoolProviderCodex: "ChatGPT"}[a.Provider]
	tier := strings.ToLower(a.SubscriptionType + " " + a.RateLimitTier)
	for _, name := range []string{"Max", "Pro", "Plus", "Team", "Enterprise"} {
		if strings.Contains(tier, strings.ToLower(name)) {
			return brand + " " + name
		}
	}
	return ""
}

// limitWindows has the IDs and labels that the CLIs' own reports get, so that
// two reports of one account can be merged.
func limitWindows(provider protocol.PoolProvider, q protocol.PoolQuota) []protocol.RateLimitWindow {
	var out []protocol.RateLimitWindow
	add := func(w protocol.RateLimitWindow, used *float64, resetAt *int64, status string) {
		if used == nil && resetAt == nil && status == "" {
			return
		}
		if used != nil {
			w.UsedPercent = f64(min(max(*used*100, 0), 100))
		}
		if resetAt != nil {
			at := time.UnixMilli(*resetAt).UTC()
			w.ResetsAt = &at
		}
		w.Status = strings.ToLower(status)
		out = append(out, w)
	}
	if provider == protocol.PoolProviderCodex {
		for _, l := range q.LimitWindows {
			mins := 5 * 60
			if l.Slot == protocol.PoolSlotSecondary {
				mins = weeklyWindowMin
			}
			if l.WindowMinutes != nil && *l.WindowMinutes > 0 {
				mins = *l.WindowMinutes
			}
			add(protocol.CodexRateLimitWindow(string(l.Slot), mins), l.Utilization, l.ResetAt, l.Status)
		}
		return out
	}
	window := func(id string, kind protocol.RateLimitWindowKind, scope string, mins int) protocol.RateLimitWindow {
		return protocol.RateLimitWindow{ID: id, Kind: kind, Label: protocol.RateLimitWindowLabel(kind, scope), Scope: scope, WindowDurationMins: mins}
	}
	add(window("five_hour", protocol.RateLimitSession, "", 5*60), q.FiveHourUtilization, q.FiveHourResetAt, q.FiveHourStatus)
	add(window("seven_day", protocol.RateLimitWeekly, "", weeklyWindowMin), q.SevenDayUtilization, q.SevenDayResetAt, q.SevenDayStatus)
	for _, f := range []struct {
		family protocol.PoolModelFamily
		scope  string
	}{{protocol.PoolFamilyFable, "Fable"}, {protocol.PoolFamilyHaiku, "Haiku"}, {protocol.PoolFamilyOpus, "Opus"}, {protocol.PoolFamilySonnet, "Sonnet"}} {
		if w := q.FamilyWeekly.Get(f.family); w != nil {
			add(window("seven_day_"+string(f.family), protocol.RateLimitWeekly, f.scope, weeklyWindowMin), w.Utilization, w.ResetAt, w.Status)
		}
	}
	return out
}
