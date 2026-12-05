package thread

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/usage"
)

// nowFn is the clock the limit banner and thread usage read; tests pin it.
var nowFn = time.Now

// limitsTarget is the provider account and model a thread's usage limits
// apply to.
type limitsTarget struct {
	thread                      protocol.Thread
	providerID, hostID, modelID string
}

func threadLimitsTarget(st *state.AppState, threadID string) (limitsTarget, bool) {
	if st == nil || threadID == "" {
		return limitsTarget{}, false
	}
	th, ok := st.FindThread(threadID)
	if !ok || th == nil {
		return limitsTarget{}, false
	}
	t := limitsTarget{
		thread:     *th,
		providerID: strings.TrimSpace(th.ProviderID),
		hostID:     strings.TrimSpace(th.HostID),
		modelID:    strings.TrimSpace(th.ModelID),
	}
	return t, usage.SupportsLimits(t.providerID)
}

// renderRateLimitBanner renders an inline banner above the composer while the
// thread's provider refuses requests to its model for a usage limit.
func renderRateLimitBanner(c *ui.Context, st *state.AppState, threadID string) {
	target, ok := threadLimitsTarget(st, threadID)
	if !ok {
		return
	}
	rl, ok := st.RateLimitsFor(target.hostID, target.providerID)
	if !ok {
		return
	}
	now := nowFn()
	w, rejected := rl.RejectedWindow(now, target.modelID)
	if !rejected {
		return
	}
	// Drop the banner when the window resets or the rejection expires.
	c.After(st.RateLimitRefreshIn(now, rl))
	p := threadPalette(c, st)
	text := usage.ProviderName(target.providerID) + ": " + usage.LimitHitText(w, now)
	if willAutoResume(st, target.thread, w) {
		text += " · will resume automatically"
	}
	ui.Row(c.Key("limit-banner-"+threadID)).
		FillWidth().
		Padding(8, 12).
		Gap(8).
		Radius(10).
		AlignItems(ui.Center).
		Background(p.Red.Alpha(0.10)).
		Border(1, p.Red.Alpha(0.35)).
		Label(text).
		Children(func() {
			theme.Icon(c, "exclamationmark.octagon", 13, p.Red)
			ui.Text(c, text).FontSize(12).TextColor(p.Text).Grow(1)
		})
}

// willAutoResume reports whether the hub will send "continue" to th when w
// resets: auto-resume is on, w has a known reset, and th is stopped on a
// failed run whose error reads as a usage limit. The hub also accepts a
// rejection reported during the run, which the UI cannot see, so this may
// stay silent on a resume that does happen but never promises one that
// won't (see the server's limitResumeTarget).
func willAutoResume(st *state.AppState, th protocol.Thread, w protocol.RateLimitWindow) bool {
	return st.Preferences.AutoResumeAfterLimitEnabled() && w.ResetsAt != nil &&
		!th.Archived && th.ActiveRunID == "" && th.Status == protocol.ThreadStatusError &&
		protocol.IsUsageLimitError(st.ThreadErrors[th.ID])
}

// renderThreadUsageSection renders this thread's cumulative usage (tokens by
// type, estimated cost, runs) from usage.thread inside the context popover.
func renderThreadUsageSection(c *ui.Context, st *state.AppState, threadID string) {
	if st == nil || threadID == "" {
		return
	}
	st.FetchThreadUsage(threadID, nowFn())
	p := threadPalette(c, st)
	theme.Divider(c)
	ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
		ui.Text(c, "This thread").FontSize(12).Bold().TextColor(p.Text)
		if res, ok := st.ThreadUsage(threadID); ok {
			ui.Text(c, fmt.Sprintf("%d %s", len(res.Runs), pluralRuns(len(res.Runs)))).FontSize(11).TextColor(p.TextMuted)
		}
	})
	res, ok := st.ThreadUsage(threadID)
	if !ok {
		msg := "Loading usage…"
		if !st.ThreadUsageLoading(threadID) {
			msg = "Usage unavailable"
		}
		ui.Text(c, msg).FontSize(11).TextColor(p.TextMuted)
		return
	}
	u := res.Usage
	row := func(label, value string) {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			ui.Text(c, label).FontSize(11.5).TextColor(p.TextSecondary)
			ui.Text(c, value).FontSize(11.5).TextColor(p.TextMuted).FontFeatures("tnum")
		})
	}
	row("Input", formatCompactTokens(u.InputTokens))
	row("Output", formatCompactTokens(u.OutputTokens))
	if u.CacheReadTokens > 0 || u.CacheWriteTokens > 0 {
		row("Cache read", formatCompactTokens(u.CacheReadTokens))
		row("Cache write", formatCompactTokens(u.CacheWriteTokens))
	}
	if u.ReasoningTokens > 0 {
		row("Reasoning", formatCompactTokens(u.ReasoningTokens))
	}
	row("Total", formatCompactTokens(u.TotalTokens))
	cost := "—"
	if u.EstimatedCostUSD > 0 {
		cost = fmt.Sprintf("$%.2f", u.EstimatedCostUSD)
	}
	row("Estimated cost", cost)
}

func pluralRuns(n int) string {
	if n == 1 {
		return "run"
	}
	return "runs"
}
