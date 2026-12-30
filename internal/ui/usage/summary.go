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
	if st == nil {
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
	title := ProviderName(rl.ProviderID) + " usage" + onMachine(st, rl.HostID)
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
		styledText(theme.BodyStrong, title, p, live, func(pal theme.Palette) s.Color { return pal.Text }, s.Shrink(1), s.MinWidth(0))
		if plan := planLabel(st, rl); plan != "" {
			styledText(theme.Small, plan, p, live, func(pal theme.Palette) s.Color { return pal.TextMuted }, s.SingleLine(true), s.NoShrink(true))
		}
	})
	if w, rejected := rl.RejectedWindow(now, ""); rejected {
		styledText(theme.Small, LimitHitText(w, now), p, live, func(pal theme.Palette) s.Color { return pal.Tone(theme.ToneDanger).Ink })
	}
	WindowRows(key, p, rl, now)
	styledText(theme.Small, StatusLine(rl, true, now), p, live, func(pal theme.Palette) s.Color { return pal.TextMuted })
}

// Reporting returns every provider account with at least one usage window,
// local accounts first, then by host and provider. As in Settings → Usage,
// a remote account shows only while its host is still listed. An account that
// several hosts use is listed once, see OnePerAccount.
func Reporting(st *state.AppState) []protocol.ProviderRateLimits {
	if st == nil {
		return nil
	}
	var out []protocol.ProviderRateLimits
	for _, rl := range st.RateLimits {
		if !SupportsLimits(rl.ProviderID) || len(rl.Windows) == 0 {
			continue
		}
		if rl.HostID != "local" {
			if _, listed := st.HostByID(rl.HostID); !listed || !st.IsRemoteHost(rl.HostID) {
				continue
			}
		}
		out = append(out, rl)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.HostID == "local") != (b.HostID == "local") {
			return a.HostID == "local"
		}
		if a.HostID != b.HostID {
			return a.HostID < b.HostID
		}
		return a.ProviderID < b.ProviderID
	})
	return OnePerAccount(out)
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
		hostID := reports[0].HostID
		rl := latestUsage(reports)
		rl.HostID = hostID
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
