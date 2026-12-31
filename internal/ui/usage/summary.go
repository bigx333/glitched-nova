package usage

import (
	"cmp"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// planLabel prefers the plan the rate-limit stream reported and falls back
// to the CLI auth probe's PlanLabel.
func planLabel(st *state.AppState, rl protocol.ProviderRateLimits) string {
	if plan := strings.TrimSpace(rl.PlanLabel); plan != "" {
		return plan
	}
	if st == nil || rl.PoolAccountID != "" {
		return ""
	}
	providers := st.Providers
	if st.IsRemoteHost(rl.HostID) {
		providers = st.HostProviders[rl.HostID]
	}
	for _, pr := range providers {
		if pr.ID == rl.ProviderID {
			return strings.TrimSpace(pr.PlanLabel)
		}
	}
	return ""
}

// LimitHitText describes a rejected window: "Session (5h) limit reached ·
// resets in 2 hr 13 min (3:40 PM)".
func LimitHitText(w protocol.RateLimitWindow, now time.Time) string {
	label := w.Label
	if label == "" {
		label = w.ShortLabel()
	}
	msg := label + " limit reached"
	if w.ResetsAt != nil && w.ResetsAt.After(now) {
		msg += fmt.Sprintf(" · resets in %s (%s)", state.FormatDurationShort(w.ResetsAt.Sub(now)), ResetTime(*w.ResetsAt, now))
	}
	return msg
}

// ProviderSummary renders one provider account's usage: its name and plan,
// the account-wide window refusing requests if any, a bar per window and how
// current the values are. An account on another machine names it.
func ProviderSummary(key string, st *state.AppState, p theme.Palette, rl protocol.ProviderRateLimits, now time.Time) {
	live := isLivePalette(p)
	title := ProviderName(rl.ProviderID) + " usage"
	if rl.PoolAccountID == "" {
		title += onMachine(st, rl.HostID)
	}
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
		styledText(theme.BodyStrong, title, p, live, func(pal theme.Palette) s.Color { return pal.Text }, s.Shrink(1), s.MinWidth(0))
		if plan := planLabel(st, rl); plan != "" {
			styledText(theme.Small, plan, p, live, func(pal theme.Palette) s.Color { return pal.TextMuted }, s.SingleLine(true), s.NoShrink(true))
		}
	})
	if line := accountLine(st, rl); line != "" {
		styledText(theme.Small, line, p, live, func(pal theme.Palette) s.Color { return pal.TextSecondary })
	}
	if w, rejected := rl.RejectedWindow(now, ""); rejected {
		styledText(theme.Small, LimitHitText(w, now), p, live, func(pal theme.Palette) s.Color { return pal.Tone(theme.ToneDanger).Ink })
	}
	WindowRows(key, p, rl, now)
	styledText(theme.Small, StatusLine(rl, true, now), p, live, func(pal theme.Palette) s.Color { return pal.TextMuted })
}

// accountLine tells accounts of one provider apart, by the number on their icons
// and their name: "Account 2 · dev@example.com".
func accountLine(st *state.AppState, rl protocol.ProviderRateLimits) string {
	var parts []string
	if n := AccountNumber(Reporting(st), rl); n > 0 {
		parts = append(parts, fmt.Sprintf("Account %d", n))
	}
	if rl.PoolAccountID != "" {
		parts = append(parts, poolAccountName(rl))
	}
	return strings.Join(parts, " · ")
}

// AccountNumber is the place of rl among the accounts of its provider, from 1,
// or 0 if it is the only one.
func AccountNumber(accounts []protocol.ProviderRateLimits, rl protocol.ProviderRateLimits) int {
	number, count := 0, 0
	for _, other := range accounts {
		if other.ProviderID != rl.ProviderID {
			continue
		}
		count++
		if state.UsageKey(other) == state.UsageKey(rl) {
			number = count
		}
	}
	if count < 2 {
		return 0
	}
	return number
}

// Reporting returns every provider account that Nova uses, local accounts
// first, then by host and provider. One whose usage isn't known has no windows
// and mostly says why. As in Settings → Usage, a remote account shows only
// while its host is still listed. An account that several hosts use is listed
// once, see OnePerAccount.
func Reporting(st *state.AppState) []protocol.ProviderRateLimits {
	if st == nil {
		return nil
	}
	var out []protocol.ProviderRateLimits
	for _, rl := range st.RateLimits {
		if !SupportsLimits(rl.ProviderID) || len(rl.Windows) == 0 && rl.Unavailable == "" && rl.PoolAccountID == "" {
			continue
		}
		if rl.HostID == "local" && rl.PoolAccountID == "" && !rl.Pooled && signedOut(st, rl.ProviderID) {
			continue
		}
		if rl.HostID != "local" {
			if _, listed := st.HostByID(rl.HostID); !listed || !st.IsRemoteHost(rl.HostID) {
				continue
			}
		}
		out = append(out, rl)
	}
	out = withSignedIn(st, notInPool(out))
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.HostID == "local") != (b.HostID == "local") {
			return a.HostID == "local"
		}
		if a.HostID != b.HostID {
			return a.HostID < b.HostID
		}
		if a.ProviderID != b.ProviderID {
			return a.ProviderID < b.ProviderID
		}
		// The CLI's own login, which has no number, comes after the pool's.
		if (a.PoolAccountID == "") != (b.PoolAccountID == "") {
			return a.PoolAccountID != ""
		}
		if a.AccountNumber != b.AccountNumber {
			return a.AccountNumber < b.AccountNumber
		}
		return state.UsageKey(a) < state.UsageKey(b)
	})
	return OnePerAccount(out)
}

// notInPool leaves out reports that would show an account of the pool a second
// time: those of a session that the pool served, and those of a CLI's own login
// as long as it isn't known whether that is one of the pool's accounts. A report
// that names an account of the pool stays, to be merged with it.
func notInPool(list []protocol.ProviderRateLimits) []protocol.ProviderRateLimits {
	pooled, unknown := map[string]bool{}, map[string]bool{}
	for _, rl := range list {
		if rl.PoolAccountID != "" {
			pooled[rl.ProviderID] = true
			pooled[rl.ProviderID+"|"+rl.AccountKey] = true
			unknown[rl.ProviderID] = unknown[rl.ProviderID] || rl.AccountKey == ""
		}
	}
	return slices.DeleteFunc(list, func(rl protocol.ProviderRateLimits) bool {
		switch {
		case rl.PoolAccountID != "" || rl.AccountKey != "" && pooled[rl.ProviderID+"|"+rl.AccountKey]:
			return false
		case rl.Pooled:
			// Without accounts in the hub's pool, the hub itself uses another's.
			return pooled[rl.ProviderID] || rl.HostID != "local"
		}
		return pooled[rl.ProviderID] && (rl.AccountKey == "" || unknown[rl.ProviderID])
	})
}

func signedOut(st *state.AppState, providerID string) bool {
	return slices.ContainsFunc(st.Providers, func(pr protocol.ProviderInfo) bool {
		return pr.ID == providerID && pr.SignedOut && !st.IsRemoteHost(pr.HostID)
	})
}

// withSignedIn adds the providers that the hub is signed in to but has said
// nothing about.
func withSignedIn(st *state.AppState, list []protocol.ProviderRateLimits) []protocol.ProviderRateLimits {
	if st.RateLimitsLoading() && st.RateLimitsFetchedAt().IsZero() {
		return list
	}
	for _, pr := range st.Providers {
		if !SupportsLimits(pr.ID) || !pr.Available || !pr.Authenticated || st.IsRemoteHost(pr.HostID) ||
			slices.ContainsFunc(list, func(rl protocol.ProviderRateLimits) bool { return rl.HostID == "local" && rl.ProviderID == pr.ID }) {
			continue
		}
		rl := protocol.ProviderRateLimits{ProviderID: pr.ID, HostID: "local"}
		if pr.SignedOut || pr.AccountLabel == "Account Pool" {
			rl.Unavailable = "Nova uses an account pool here, whose usage the hub doesn't tell. See Settings → Account pool on the machine that has the pool, or update Nova on the hub."
		}
		list = append(list, rl)
	}
	return list
}

// OnePerAccount merges the entries of hosts that use the same provider
// account. The first keeps its place and host, and takes the usage of the one
// updated last. Entries whose account is unknown are never merged.
func OnePerAccount(list []protocol.ProviderRateLimits) []protocol.ProviderRateLimits {
	var accounts [][]protocol.ProviderRateLimits
	at := make(map[string]int)
	for _, rl := range list {
		key := rl.ProviderID + "|" + rl.AccountKey
		if i, seen := at[key]; seen && rl.AccountKey != "" {
			accounts[i] = append(accounts[i], rl)
			continue
		}
		at[key] = len(accounts)
		accounts = append(accounts, []protocol.ProviderRateLimits{rl})
	}
	var out []protocol.ProviderRateLimits
	for _, reports := range accounts {
		first := reports[0]
		rl := latestUsage(reports)
		rl.HostID, rl.Pooled = first.HostID, first.Pooled
		rl.PoolAccountID, rl.AccountNumber, rl.AccountName = first.PoolAccountID, first.AccountNumber, first.AccountName
		out = append(out, rl)
	}
	return out
}

// latestUsage merges reports of one account, which it sorts. A report can lack
// windows (a Claude turn names one), so the newest takes those from the next
// newest that has them, unless they had reset by then.
func latestUsage(reports []protocol.ProviderRateLimits) protocol.ProviderRateLimits {
	updated := func(rl protocol.ProviderRateLimits) time.Time {
		if rl.UpdatedAt == nil {
			return time.Time{}
		}
		return *rl.UpdatedAt
	}
	slices.SortStableFunc(reports, func(a, b protocol.ProviderRateLimits) int { return updated(b).Compare(updated(a)) })
	latest := reports[0]
	latest.Windows = slices.Clone(latest.Windows)
	for _, older := range reports[1:] {
		if latest.PlanLabel == "" {
			latest.PlanLabel = older.PlanLabel
		}
		for _, w := range older.Windows {
			if _, has := latest.Window(w.ID); !has && w.ResetsAt != nil && w.ResetsAt.After(updated(latest)) {
				latest.Windows = append(latest.Windows, w)
			}
		}
	}
	if len(latest.Windows) > len(reports[0].Windows) {
		// Shortest first and a model's own after the shared one, as reported.
		slices.SortStableFunc(latest.Windows, func(x, y protocol.RateLimitWindow) int {
			return cmp.Or(cmp.Compare(x.WindowDurationMins, y.WindowDurationMins), cmp.Compare(x.Scope, y.Scope))
		})
	}
	return latest
}

// Highest grades the accounts' account-wide session and weekly windows
// (state.RateLimitAccountWindows): the highest state.RateLimitLevel, 2 when one refuses
// requests, and a tooltip naming the highest usage ("Usage: Claude Code 7d
// 54%"), with the host of a remote account.
func Highest(st *state.AppState, accounts []protocol.ProviderRateLimits, now time.Time) (level int, tip string) {
	tip = "Usage limits"
	best, reached := -1.0, false
	describe := func(rl protocol.ProviderRateLimits, parts ...string) string {
		words := []string{"Usage:", AccountName(st, rl)}
		for _, part := range parts {
			if part != "" {
				words = append(words, part)
			}
		}
		return strings.Join(words, " ")
	}
	for _, rl := range accounts {
		if w, rejected := rl.RejectedWindow(now, ""); rejected {
			if !reached {
				tip = describe(rl, w.ShortLabel(), "limit reached")
			}
			level, reached = 2, true
			continue
		}
		for _, w := range state.RateLimitAccountWindows(rl) {
			pct, known := state.RateLimitWindowPercent(rl, w, now)
			if !known {
				continue
			}
			level = max(level, state.RateLimitLevel(pct))
			if pct > best && !reached {
				best = pct
				tip = describe(rl, w.ShortLabel(), state.FormatRateLimitPercent(pct))
			}
		}
	}
	return level, tip
}
