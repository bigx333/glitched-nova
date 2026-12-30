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

// Status names how a pull request stands with its Autopilot.
func Status(a protocol.PRAutopilot) (string, theme.Tone) {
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

// Of returns the Autopilot of thread id as it stands for pr, and whether its
// controls are off for now. It is called in a DomainData binding, and has the
// Autopilot read if it isn't known yet.
func Of(st *state.AppState, id string, pr protocol.PullRequest) (a protocol.PRAutopilot, disabled bool) {
	ap := st.PRAutopilot(id)
	if !ap.Loaded {
		ui.Current().Post(func() { st.LoadPRAutopilot(id, ap) })
	}
	a = ap.Value
	other := a.PRNumber != 0 && (a.PRNumber != pr.Number || !strings.EqualFold(a.RepoFullName, pr.RepoFullName))
	disabled = !ap.Loaded || ap.Busy || other && a.Enabled
	if other {
		a = protocol.PRAutopilot{}
	}
	return a, disabled
}

// Has says that pr can have an Autopilot: one that thread id works on.
func Has(id string, pr protocol.PullRequest) bool {
	return id != "" && pr.Number > 0 && pr.RepoFullName != ""
}

// Set turns the Autopilot of thread id on or off for pr, or its Auto-Review.
func Set(st *state.AppState, id string, pr protocol.PullRequest, review, on bool) {
	params := protocol.PRAutopilotSetParams{ThreadID: id, RepoFullName: pr.RepoFullName, PRNumber: pr.Number}
	if review {
		params.AutoReviewEnabled = &on
	} else {
		params.Enabled = &on
	}
	st.ConfigurePRAutopilot(params)
}

// The names and hints of the controls.
const (
	AutopilotLabel = "Autopilot"
	AutopilotHint  = "Automatically fix, commit and push changes to this PR branch"
	ReviewLabel    = "Auto-Review"
	ReviewHint     = "While Autopilot is on, review each head in isolation and post a GitHub comment"
)

// Render is called in the owner's DomainData binding. Keep the PR link and
// its controls as siblings so a toggle cannot also open the PR.
func Render(st *state.AppState, key, id string, pr protocol.PullRequest) {
	if !Has(id, pr) {
		return
	}
	a, disabled := Of(st, id, pr)
	toggle := func(label, suffix, hint string, on bool, review bool) {
		icon := "circle"
		if on {
			icon = "checkmark.circle.fill"
		}
		theme.Button(key+suffix, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: icon, Label: label,
			Tooltip: hint, Active: on, Disabled: disabled}).OnClick(func() {
			Set(st, id, pr, review, !on)
		})
	}
	ui.Row().Key(key).Style(s.Width(s.Fill), s.Wrap(true), s.Gap(theme.Space4), s.Align(s.Center), s.NoShrink(true)).Children(func() {
		toggle(AutopilotLabel, "-toggle", AutopilotHint, a.Enabled, false)
		toggle(ReviewLabel, "-review", ReviewHint, a.AutoReviewEnabled, true)
		if a.Enabled || a.NeedsUser {
			label, tone := Status(a)
			theme.TonalChip(tone, label).Key(key + "-status")
		}
		theme.Button(key+"-recheck", theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "arrow.clockwise", Tooltip: "Recheck pull request", Disabled: disabled || !a.Enabled}).OnClick(func() { st.RecheckPRAutopilot(id) })
	})
	if (a.Enabled || a.NeedsUser) && a.LastError != "" {
		theme.Small.Apply(ui.Text(a.LastError)).Style(s.Width(s.Fill), s.TextColor(s.Palette.Text))
	}
}
