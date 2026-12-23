// Package prcontrols shares native pull request actions across pages and panes.
package prcontrols

import (
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

func status(a protocol.PRAutopilot) (string, theme.Tone) {
	switch {
	case a.ReadinessStatus == protocol.PRReviewFailed:
		return "Review failed", theme.ToneDanger
	case a.NeedsUser:
		return "Needs you", theme.ToneWarning
	case a.ReadinessStatus == protocol.PRDone:
		return "Done", theme.ToneSuccess
	case a.ReadinessStatus == protocol.PRClosed:
		return "Closed", theme.ToneNeutral
	case a.ReviewStatus == protocol.ReviewRunning && a.AutoReviewEnabled:
		return "Reviewing", theme.ToneAccent
	case a.ReadinessReason == protocol.PRChecks:
		return "CI running", theme.ToneInfo
	case a.ReadinessReason == protocol.PRCI:
		return "CI failing", theme.ToneDanger
	case a.ReadinessReason == protocol.PRConflict:
		return "Conflicts", theme.ToneDanger
	case a.ReadinessReason == protocol.PRReview && a.ReadinessStatus == protocol.PRNeedsFix:
		return "Review open", theme.ToneWarning
	case a.ReadinessReason == protocol.PRReview:
		return "Reviewing", theme.ToneAccent
	default:
		return "Watching", theme.ToneInfo
	}
}

// Render is called in the owner's DomainData binding. Keep the PR link and
// its controls as siblings so a toggle cannot also open the PR.
func Render(st *state.AppState, key, id string, pr protocol.PullRequest) {
	if id == "" || pr.Number <= 0 || pr.RepoFullName == "" {
		return
	}
	ap := st.PRAutopilot(id)
	if !ap.Loaded {
		ui.Current().Post(func() { st.LoadPRAutopilot(id, ap) })
	}
	a := ap.Value
	other := a.PRNumber != 0 && (a.PRNumber != pr.Number || !strings.EqualFold(a.RepoFullName, pr.RepoFullName))
	disabled := !ap.Loaded || ap.Busy || other && a.Enabled
	if other {
		a = protocol.PRAutopilot{}
	}
	toggle := func(label, suffix, hint string, on bool, review bool) {
		icon := "circle"
		if on {
			icon = "checkmark.circle.fill"
		}
		theme.Button(key+suffix, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: icon, Label: label,
			Tooltip: hint, Active: on, Disabled: disabled}).OnClick(func() {
			next := !on
			params := protocol.PRAutopilotSetParams{ThreadID: id, RepoFullName: pr.RepoFullName, PRNumber: pr.Number}
			if review {
				params.AutoReviewEnabled = &next
			} else {
				params.Enabled = &next
			}
			st.ConfigurePRAutopilot(params)
		})
	}
	ui.Row().Key(key).Style(s.Width(s.Fill), s.Wrap(true), s.Gap(theme.Space4), s.Align(s.Center), s.NoShrink(true)).Children(func() {
		toggle("Autopilot", "-toggle", "Automatically fix, commit and push changes to this PR branch", a.Enabled, false)
		toggle("Auto-Review", "-review", "While Autopilot is on, review each head in isolation and post a GitHub comment", a.AutoReviewEnabled, true)
		if a.Enabled || a.NeedsUser {
			label, tone := status(a)
			theme.TonalChip(tone, label).Key(key + "-status")
		}
		theme.Button(key+"-recheck", theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "arrow.clockwise", Tooltip: "Recheck pull request", Disabled: disabled || !a.Enabled}).OnClick(func() { st.RecheckPRAutopilot(id) })
	})
	if (a.Enabled || a.NeedsUser) && a.LastError != "" {
		theme.Small.Apply(ui.Text(a.LastError)).Style(s.Width(s.Fill), s.TextColor(s.Palette.Text))
	}
}
