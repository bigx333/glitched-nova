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
// 3 hr ago", "No usage seen yet", or the unavailable reason.
func StatusLine(rl protocol.ProviderRateLimits, ok bool, now time.Time) string {
	switch {
	case !ok || rl.UpdatedAt == nil:
		if ok && rl.Unavailable != "" {
			return "Unavailable: " + rl.Unavailable
		}
		return "No usage seen yet. It appears after the next turn."
	case rl.Stale:
		return "Last seen " + state.FormatLastSeen(rl.UpdatedAt, now) + " — waiting for a turn or refresh"
	case rl.Unavailable != "":
		return "Refresh failed (" + rl.Unavailable + "). Last seen " + state.FormatLastSeen(rl.UpdatedAt, now)
	}
	return "Updated " + state.FormatLastSeen(rl.UpdatedAt, now)
}

// WindowRows renders each window as a label and value, a thin usage bar,
// and its reset time. Unknown or stale percentages render as "—" with an
// empty bar, never 0%.
func WindowRows(key string, p theme.Palette, rl protocol.ProviderRateLimits, now time.Time) {
	for _, w := range rl.Windows {
		pct, known := state.RateLimitWindowPercent(rl, w, now)
		level := 0
		if known {
			level = state.RateLimitLevel(pct)
		}
		fill := LevelColor(p, level, p.Accent)
		valueText := "—"
		valCol := p.TextMuted
		if known {
			valueText = state.FormatRateLimitPercent(pct)
			valCol = p.Text
		}
		rejected := rl.WindowRejected(w, now)
		if rejected {
			valueText = "Limit reached"
			fill = p.Tone(theme.ToneDanger).Solid
			valCol = p.Tone(theme.ToneDanger).Ink
		} else if level == 1 {
			valCol = p.Tone(theme.ToneWarning).Ink
		} else if level == 2 {
			valCol = p.Tone(theme.ToneDanger).Ink
		}
		ui.Column().Key(key+"-w-"+w.ID).Style(s.Width(s.Fill), s.Gap(theme.Space6)).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(theme.Space8)).Children(func() {
				theme.Label(theme.Small, w.Label, p.TextSecondary).SingleLine()
				theme.Tabular(theme.Label(theme.SmallStrong, valueText, valCol)).SingleLine()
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
			// TODO(mygo 1.0): .Background(p.Hover) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Row().Style(s.Width(s.Fill), s.Height(4), s.Radius(theme.PillRadius), s.Background(p.Hover), s.Overflow(s.Clip)).Children(func() {
				if bar > 0 {
					// TODO(mygo 1.0): .Background(fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Box().Style(s.Width(s.Percent(min(bar, 100))), s.Height(s.Fill), s.Radius(theme.PillRadius), s.Background(fill))
				}
			})
			if reset := state.FormatResetsIn(w.ResetsAt, now); reset != "" {
				theme.Tabular(theme.Label(theme.Small, reset+resetClock(w.ResetsAt, now), p.TextFaint)).SingleLine()
			}
		})
	}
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
