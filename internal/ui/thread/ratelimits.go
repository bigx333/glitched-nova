package thread

import (
	"fmt"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/usage"
)

// nowFn is the clock the limit banner and thread usage read; tests pin it.
var nowFn = time.Now

// nowTick bumps whenever a test pins nowFn via SetNowForTest so retained
// views reading nowFn() re-evaluate immediately on the next frame.
var nowTick = ui.NewSignal(0)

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
	th, ok := st.KnownThread(threadID)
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

// LimitNotice calls draw while the thread's provider refuses requests to its
// model for a usage limit, with a text that says so, and while the thread rests after
// a run that ended at one. The desktop and the phone both show it above the composer.
func LimitNotice(st *state.AppState, threadID string, draw func(n chat.LimitNotice)) {
	c := ui.Current()
	rev := ui.NewSignal(0)
	ui.Dynamic(func() {
		_ = rev.Get()
		_ = nowTick.Get()
		if st != nil {
			_ = st.Track(state.DomainData, state.DomainThreads, state.DomainTheme)
		}
		target, ok := threadLimitsTarget(st, threadID)
		if !ok {
			return
		}
		now := nowFn()
		if n, ok := chat.LimitOf(st, threadID, usage.ProviderName(target.providerID), now, usage.ResetTime); ok {
			if at := target.thread.LastRunLimit.ResetsAt; at != nil && at.After(now) {
				ui.OnCleanup(c.After(at.Sub(now), func() { rev.Set(rev.Peek() + 1) }))
			}
			draw(n)
			return
		}
		rl, ok := st.RateLimitsFor(target.hostID, target.providerID)
		if !ok {
			return
		}
		w, rejected := rl.RejectedWindow(now, target.modelID)
		if !rejected {
			return
		}
		// Drop the banner when the window resets or the rejection expires.
		if d := st.RateLimitRefreshIn(now, rl); d > 0 {
			cancel := c.After(d, func() {
				rev.Set(rev.Peek() + 1)
			})
			ui.OnCleanup(cancel)
		}
		text := usage.ProviderName(target.providerID) + ": " + usage.LimitHitText(w, now)
		if willAutoResume(st, target.thread, w, now) {
			text += " · will resume automatically"
		}
		draw(chat.LimitNotice{Text: text})
	})
}

func renderRateLimitBanner(st *state.AppState, threadID string) {
	LimitNotice(st, threadID, func(n chat.LimitNotice) {
		tone, icon := threadPalette(st).Tone(theme.ToneDanger), "exclamationmark.octagon"
		if n.Reset {
			tone, icon = threadPalette(st).Tone(theme.ToneNeutral), "arrow.clockwise"
		}
		ui.Row().Key("limit-banner-"+threadID).
			Style(s.Width(s.Fill), s.Padding(theme.Space8, theme.Space12), s.Gap(theme.Space8), s.Radius(theme.CardRadius), s.Align(s.Center), s.Background(tone.Soft)).
			Label(n.Text).
			Children(func() {
				theme.Icon(icon, theme.IconControl, tone.Solid).Style(s.NoShrink(true))
				theme.Label(theme.Body, n.Text, tone.Ink).Style(s.Grow(1), s.Shrink(1), s.MinWidth(0))
				if n.Button != "" {
					theme.Button("limit-button-"+threadID, theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: n.Button}).
						OnClick(func() { n.Press(st.RunBackend) })
				}
			})
	})
}

// willAutoResume reports whether a hub that doesn't tell of LastRunLimit will send
// "continue" to th when w resets: auto-resume is on, w has a known reset, and th is stopped on a
// failed run whose error reads as a usage limit. The hub also accepts a
// rejection reported during the run, which the UI cannot see, so this may
// stay silent on a resume that does happen but never promises one that
// won't.
func willAutoResume(st *state.AppState, th protocol.Thread, w protocol.RateLimitWindow, now time.Time) bool {
	return st.Preferences.AutoResumeAfterLimitEnabled() && w.ResetsAt != nil &&
		w.ResetsAt.Sub(now) <= protocol.LimitResumeMaxWait &&
		!th.Archived && th.ActiveRunID == "" && th.Status == protocol.ThreadStatusError &&
		protocol.IsUsageLimitError(st.ThreadErrors[th.ID])
}

// renderThreadUsageSection renders this thread's cumulative usage (tokens by
// type, estimated cost, runs) from usage.thread inside the context popover.
func renderThreadUsageSection(st *state.AppState, threadID string) {
	if st == nil || threadID == "" {
		return
	}
	c := ui.Current()
	c.Post(func() {
		st.FetchThreadUsage(threadID, nowFn())
	})
	ui.Dynamic(func() {
		_ = st.Track(state.DomainData, state.DomainTheme)
		p := threadPalette(st)
		theme.Divider()
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			theme.Label(theme.BodyStrong, "This thread", p.Text)
			if res, ok := st.ThreadUsage(threadID); ok {
				theme.Tabular(theme.Label(theme.Small, fmt.Sprintf("%d %s", len(res.Runs), pluralRuns(len(res.Runs))), p.TextMuted))
			}
		})
		res, ok := st.ThreadUsage(threadID)
		if !ok {
			msg := "Loading usage…"
			if !st.ThreadUsageLoading(threadID) {
				msg = "Usage unavailable"
			}
			theme.Label(theme.Small, msg, p.TextMuted)
			return
		}
		u := res.Usage
		row := func(label, value string) {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
				theme.Label(theme.Small, label, p.TextSecondary)
				theme.Tabular(theme.Label(theme.Small, value, p.TextMuted))
			})
		}
		ui.Column().Style(s.Width(s.Fill), s.Gap(theme.Space6)).Children(func() {
			row("Input", protocol.FormatTokens(u.InputTokens))
			row("Output", protocol.FormatTokens(u.OutputTokens))
			if u.CacheReadTokens > 0 {
				row("Cache read", protocol.FormatTokens(u.CacheReadTokens))
			}
			if u.CacheWriteTokens > 0 {
				row("Cache write", protocol.FormatTokens(u.CacheWriteTokens))
			}
			if u.ReasoningTokens > 0 {
				row("Reasoning", protocol.FormatTokens(u.ReasoningTokens))
			}
			row("Total", protocol.FormatTokens(u.TotalTokens))
			cost := "—"
			if u.EstimatedCostUSD > 0 {
				cost = fmt.Sprintf("$%.2f", u.EstimatedCostUSD)
			}
			row("Estimated cost", cost)
		})
	})
}

func pluralRuns(n int) string {
	if n == 1 {
		return "run"
	}
	return "runs"
}
