// Package usage renders subscription usage (rate-limit windows) shared by
// the sidebar footer usage popover and Settings → Usage & cost.
package usage

import (
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// ProviderName is the display name of a provider driver.
func ProviderName(id string) string {
	switch id {
	case "claude":
		return "Claude Code"
	case "codex":
		return "Codex"
	case "":
		return "Provider"
	}
	return strings.ToUpper(id[:1]) + id[1:]
}

// SupportsLimits reports whether the provider reports subscription limits.
func SupportsLimits(providerID string) bool {
	return providerID == "claude" || providerID == "codex"
}

// LevelColor maps a state.RateLimitLevel to a colour: normal below the
// warning threshold, amber above it, and danger near the limit.
func LevelColor(p theme.Palette, level int, normal s.Color) s.Color {
	switch level {
	case 2:
		return p.Tone(theme.ToneDanger).Solid
	case 1:
		return p.Tone(theme.ToneWarning).Solid
	}
	return normal
}

// StatusLine describes how current rl is: "Updated 2 min ago", "Last seen
// 3 hr ago", "No usage seen yet", or why it isn't known and what to do.
func StatusLine(rl protocol.ProviderRateLimits, ok bool, now time.Time) string {
	switch {
	case !ok || rl.UpdatedAt == nil:
		if ok && rl.Unavailable != "" {
			return rl.Unavailable
		}
		return "No usage seen yet. It appears after the next turn."
	case rl.Unavailable != "":
		return "Last seen " + state.FormatLastSeen(rl.UpdatedAt, now) + ". " + rl.Unavailable
	case rl.Stale:
		return "Last seen " + state.FormatLastSeen(rl.UpdatedAt, now) + " — waiting for a turn or refresh"
	}
	return "Updated " + state.FormatLastSeen(rl.UpdatedAt, now)
}

// Allow one missed poll and time for the next answer. Measure from the last
// good reading so repeated failures can't extend the grace period.
func graceLeft(rl protocol.ProviderRateLimits, now time.Time) time.Duration {
	if rl.UpdatedAt == nil || rl.Stale {
		return 0
	}
	const grace = 2*state.RateLimitPollInterval + state.RateLimitRetryInterval
	return rl.UpdatedAt.Add(grace).Sub(now)
}

func windowPercent(rl protocol.ProviderRateLimits, w protocol.RateLimitWindow, now time.Time) (float64, bool) {
	if rl.Unavailable != "" && graceLeft(rl, now) <= 0 {
		return 0, false
	}
	return state.RateLimitWindowPercent(rl, w, now)
}

// WindowRows renders each window as a label and value, a thin usage bar,
// and its reset time. Unknown or stale percentages render as "—" with an
// empty bar, never 0%.
func WindowRows(key string, p theme.Palette, rl protocol.ProviderRateLimits, now time.Time) {
	live := isLivePalette(p)
	for _, w := range rl.Windows {
		pct, known := windowPercent(rl, w, now)
		level := 0
		if known {
			level = state.RateLimitLevel(pct)
		}
		valueText := "—"
		if known {
			valueText = state.FormatRateLimitPercent(pct)
		}
		rejected := rl.WindowRejected(w, now)
		if rejected {
			valueText = "Limit reached"
		}
		fable := isFableWindow(w)
		fillColor := func(pal theme.Palette) s.Color {
			if rejected {
				return pal.Tone(theme.ToneDanger).Solid
			}
			return LevelColor(pal, level, pal.Tone(theme.ToneSuccess).Solid)
		}
		valColor := func(pal theme.Palette) s.Color {
			if rejected || level == 2 {
				return pal.Tone(theme.ToneDanger).Ink
			}
			if level == 1 {
				return pal.Tone(theme.ToneWarning).Ink
			}
			if known {
				return pal.Text
			}
			return pal.TextMuted
		}
		ui.Column().Key(key+"-w-"+w.ID).Style(s.Width(s.Fill), s.Gap(theme.Space6)).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(theme.Space8)).Children(func() {
				if fable {
					ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space6), s.Shrink(1), s.MinWidth(0)).Children(func() {
						ui.Box().Style(s.Width(6), s.Height(6), s.Radius(theme.PillRadius), bgAttr(p, live, func(pal theme.Palette) s.Color { return pal.Complete }), s.NoShrink(true))
						styledText(theme.Small, w.Label, p, live, func(pal theme.Palette) s.Color { return pal.TextSecondary }, s.SingleLine(true))
					})
				} else {
					styledText(theme.Small, w.Label, p, live, func(pal theme.Palette) s.Color { return pal.TextSecondary }, s.SingleLine(true))
				}
				theme.Tabular(styledText(theme.SmallStrong, valueText, p, live, valColor, s.SingleLine(true)))
			})
			bar := float32(0)
			if known {
				bar = float32(pct)
				if bar > 0 && bar < 2 {
					bar = 2
				}
			}
			if rejected {
				bar = 100
			}
			ui.Row().Style(s.Width(s.Fill), s.Height(4), s.Radius(theme.PillRadius), bgAttr(p, live, func(pal theme.Palette) s.Color { return pal.Hover }), s.Overflow(s.Clip)).Children(func() {
				if bar > 0 {
					ui.Box().Style(s.Width(s.Percent(min(bar, 100))), s.Height(s.Fill), s.Radius(theme.PillRadius), bgAttr(p, live, fillColor))
				}
			})
			if reset := state.FormatResetsIn(w.ResetsAt, now); reset != "" {
				theme.Tabular(styledText(theme.Small, reset+resetClock(w.ResetsAt, now), p, live, func(pal theme.Palette) s.Color { return pal.TextFaint }, s.SingleLine(true)))
			}
		})
	}
}

func isLivePalette(p theme.Palette) bool {
	return p == (theme.Palette{}) || p == ui.Untrack(theme.Current)
}

func styledText(ts theme.TextStyle, text string, p theme.Palette, live bool, color func(theme.Palette) s.Color, extra ...s.Attr) ui.Element {
	var colAttr s.Attr
	if live {
		colAttr = s.TextColor(func() s.Color { return color(theme.Current()) })
	} else {
		colAttr = s.TextColor(color(p))
	}
	attrs := make([]s.Attr, 0, 2+len(extra))
	attrs = append(attrs, ts.StyleAttr(), colAttr)
	attrs = append(attrs, extra...)
	return ui.Text(text).Style(attrs...)
}

func bgAttr(p theme.Palette, live bool, color func(theme.Palette) s.Color) s.Attr {
	if live {
		return s.Background(func() s.Color { return color(theme.Current()) })
	}
	return s.Background(color(p))
}

// resetClock appends the local reset time to a "Resets in" line.
func resetClock(at *time.Time, now time.Time) string {
	if at == nil || !at.After(now) {
		return ""
	}
	return " · " + ResetTime(*at, now)
}

// ResetTime renders a reset moment for its distance from now: "3:40 PM"
// within a day, "Mon 9:00 AM" within six days, and "Mon, Dec 14 9:00 AM"
// further out, where a weekday alone would be ambiguous.
func ResetTime(at, now time.Time) string {
	local := at.Local()
	switch d := at.Sub(now); {
	case d < 24*time.Hour:
		return local.Format("3:04 PM")
	case d <= 6*24*time.Hour:
		return local.Format("Mon 3:04 PM")
	}
	return local.Format("Mon, Jan 2 3:04 PM")
}
