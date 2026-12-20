package usage

import (
	"fmt"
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
// current the values are. A remote host's account names the host.
func ProviderSummary(key string, st *state.AppState, p theme.Palette, rl protocol.ProviderRateLimits, now time.Time) {
	live := isLivePalette(p)
	title := ProviderName(rl.ProviderID) + " usage"
	if st != nil && st.IsRemoteHost(rl.HostID) {
		title += " · " + st.HostDisplayName(rl.HostID)
	}
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
		styledText(theme.BodyStrong, title, p, live, func(pal theme.Palette) s.Color { return pal.Text }, s.SingleLine(true))
		if plan := planLabel(st, rl); plan != "" {
			styledText(theme.Small, plan, p, live, func(pal theme.Palette) s.Color { return pal.TextMuted }, s.SingleLine(true))
		}
	})
	if w, rejected := rl.RejectedWindow(now, ""); rejected {
		styledText(theme.Small, LimitHitText(w, now), p, live, func(pal theme.Palette) s.Color { return pal.Tone(theme.ToneDanger).Ink })
	}
	// Follow the painted rings from outside in, then retain every other
	// window in provider order. Never sort the shared account snapshot.
	ranked := make([]protocol.RateLimitWindow, 0, len(rl.Windows))
	selected := make(map[string]bool)
	for _, ring := range ProviderRings(rl, now) {
		if w, ok := rl.Window(ring.WindowID); ok {
			ranked = append(ranked, w)
			selected[w.ID] = true
		}
	}
	for _, w := range rl.Windows {
		if !selected[w.ID] {
			ranked = append(ranked, w)
		}
	}
	rl.Windows = ranked
	WindowRows(key, p, rl, now)
	styledText(theme.Small, StatusLine(rl, true, now), p, live, func(pal theme.Palette) s.Color { return pal.TextMuted })
}

// Reporting returns every provider account with at least one usage window,
// local accounts first, then by host and provider. As in Settings → Usage,
// a remote account shows only while its host is still listed.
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
	return out
}

// Highest grades the accounts' account-wide session and weekly windows
// (state.RateLimitAccountWindows): the highest state.RateLimitLevel, 2 when one refuses
// requests, and a tooltip naming the highest usage ("Usage: Claude Code 7d
// 54%"), with the host of a remote account.
func Highest(st *state.AppState, accounts []protocol.ProviderRateLimits, now time.Time) (level int, tip string) {
	tip = "Usage limits"
	best, reached := -1.0, false
	describe := func(rl protocol.ProviderRateLimits, parts ...string) string {
		name := ProviderName(rl.ProviderID)
		if st.IsRemoteHost(rl.HostID) {
			name += " · " + st.HostDisplayName(rl.HostID)
		}
		words := []string{"Usage:", name}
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
