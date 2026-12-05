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

// nowFn is the clock the limits chip and banner read; tests pin it.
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

// limitsChipCompactWidth is the composer toolbar width below which the chip
// shows only the highest usage (or just its icon).
const limitsChipCompactWidth = 640

// providerPlanLabel prefers the plan the rate-limit stream reported and
// falls back to the CLI auth probe's PlanLabel.
func providerPlanLabel(st *state.AppState, rl protocol.ProviderRateLimits, hostID, providerID string) string {
	if plan := strings.TrimSpace(rl.PlanLabel); plan != "" {
		return plan
	}
	if st == nil {
		return ""
	}
	providers := st.Providers
	if st.IsRemoteHost(hostID) {
		providers = st.HostProviders[hostID]
	}
	for _, pr := range providers {
		if pr.ID == providerID {
			return strings.TrimSpace(pr.PlanLabel)
		}
	}
	return ""
}

// renderRateLimitsChip renders the subscription-usage pill beside the
// context meter ("5h 42% · 7d 18%", or "42%" when compact) and its popover
// listing every window.
func renderRateLimitsChip(c *ui.Context, st *state.AppState, cs *composerState, threadID string, compact bool) {
	target, ok := threadLimitsTarget(st, threadID)
	if !ok {
		return
	}
	providerID, hostID := target.providerID, target.hostID
	now := nowFn()
	st.PollRateLimits(now, c.WindowActive(), false)

	p := threadPalette(c, st)
	tk := novaStyle(p)
	rl, ok := st.RateLimitsFor(hostID, providerID)
	// Countdowns, resets and the poll change what this shows without any
	// event: redraw then, never every frame.
	c.After(st.RateLimitRefreshIn(now, rl))
	text := "Limits —"
	level := 0
	rejectedWin, rejected := protocol.RateLimitWindow{}, false
	if ok {
		text = state.RateLimitChipText(rl, now)
		level = state.RateLimitMaxLevel(rl, state.RateLimitChipWindows(rl), now)
		rejectedWin, rejected = rl.RejectedWindow(now, target.modelID)
	}
	if rejected {
		text = "Limit reached"
		level = 2
	}
	fg := usage.LevelColor(p, level, tk.Muted2)
	shown := text
	if compact {
		shown = ""
		if pct, known := state.RateLimitMaxPercent(rl, state.RateLimitChipWindows(rl), now); ok && known && !rejected {
			shown = state.FormatRateLimitPercent(pct)
		}
	}

	tip := usage.ProviderName(providerID) + " usage limits"
	if ok && rl.Stale {
		tip += " · last seen " + state.FormatLastSeen(rl.UpdatedAt, now)
	}
	anchor := ui.ButtonBase(c.Key("limits-chip-"+threadID)).
		Bind(&cs.LimitsHandle).
		Height(28).
		Padding(0, 7).
		Radius(novaRadiusControl).
		AlignItems(ui.Center).
		Gap(5).
		Tooltip(tip).
		Label("Usage limits " + text)
	if shown == "" {
		anchor.Padding(0, 8)
	}
	if anchor.Hovered() {
		anchor.Background(tk.Secondary)
	}
	anchor.OnClick(func() {
		cs.ShowLimitsPop = !cs.ShowLimitsPop
	})
	anchor.Children(func() {
		theme.Icon(c, "gauge.with.dots.needle.33percent", 11, fg)
		if shown == "" {
			return
		}
		ui.Text(c, shown).
			FontSize(12).
			FontWeight(500).
			TextColor(fg).
			FontFeatures("tnum").
			SingleLine()
	})

	ui.Popover(c.Key("limits-pop-"+threadID), anchor, &cs.ShowLimitsPop, func() {
		const width = 280
		ui.Column(c).Width(width).Padding(12).Gap(10).Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
				ui.Text(c, usage.ProviderName(providerID)+" usage").FontSize(12.5).Bold().TextColor(p.Text).SingleLine()
				if plan := providerPlanLabel(st, rl, hostID, providerID); plan != "" {
					ui.Text(c, plan).FontSize(11).TextColor(p.TextMuted).SingleLine()
				}
			})
			if rejected {
				ui.Text(c, limitHitText(rejectedWin, now)).FontSize(11.5).TextColor(p.Red)
			}
			if ok && len(rl.Windows) > 0 {
				usage.WindowRows(c, "limits-pop-"+threadID, p, rl, now)
			}
			ui.Text(c, usage.StatusLine(rl, ok, now)).FontSize(10.5).TextColor(p.TextMuted)
			theme.Divider(c)
			ui.Row(c).FillWidth().Justify(ui.End).Children(func() {
				btn := ui.ButtonBase(c.Key("limits-refresh-"+threadID)).
					Height(24).
					Padding(0, 10).
					Radius(novaRadiusControl).
					AlignItems(ui.Center).
					Gap(5).
					Cursor(ui.CursorPointer).
					Label("Refresh usage limits")
				if btn.Hovered() {
					btn.Background(tk.Secondary)
				}
				btn.OnClick(func() {
					st.PollRateLimits(nowFn(), true, true)
				})
				btn.Children(func() {
					theme.Icon(c, "arrow.clockwise", 10, p.TextSecondary)
					ui.Text(c, "Refresh").FontSize(12).TextColor(p.TextSecondary).SingleLine()
				})
			})
		})
	})
}

// limitHitText describes a rejected window: "Session (5h) limit reached ·
// resets in 2 hr 13 min (3:40 PM)".
func limitHitText(w protocol.RateLimitWindow, now time.Time) string {
	label := w.Label
	if label == "" {
		label = w.ShortLabel()
	}
	msg := label + " limit reached"
	if w.ResetsAt != nil && w.ResetsAt.After(now) {
		msg += fmt.Sprintf(" · resets in %s (%s)", state.FormatDurationShort(w.ResetsAt.Sub(now)), usage.ResetTime(*w.ResetsAt, now))
	}
	return msg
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
	text := usage.ProviderName(target.providerID) + ": " + limitHitText(w, now)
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
