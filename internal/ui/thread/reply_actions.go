package thread

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// renderReplyActions renders the action buttons an agent attached to a reply.
// actionsFn reads st; the row rebuilds when messages, threads or the theme change.
func renderReplyActions(st *state.AppState, key, threadID string, actionsFn func() []protocol.ReplyAction) {
	if st == nil {
		return
	}
	ui.Dynamic(func() {
		st.Track(state.DomainMessages, state.DomainThreads, state.DomainTheme)
		actions := actionsFn()
		if len(actions) == 0 {
			return
		}
		ui.Row().Key(key).Style(style.Width(style.Fill), style.Wrap(true), style.Gap(theme.Space6)).Children(func() {
			for _, a := range actions {
				replyActionButton(st, threadID, a, st.ReplyActionPhaseOf(a))
			}
		})
	})
}

func replyActionButton(st *state.AppState, threadID string, a protocol.ReplyAction, phase state.ReplyActionPhase) {
	p := theme.Current()
	actionID := a.ID
	b := theme.ButtonFrame("reply-action-"+a.ID, theme.ButtonSecondary, theme.SizeCompact, false).
		Label(a.Label).
		Tooltip(state.ReplyActionTooltip(a, phase))
	if phase == state.ReplyActionPressing {
		b.Disabled(true)
	}
	b.OnClick(func() { st.TriggerReplyAction(threadID, actionID, nil) })
	b.Children(func() {
		replyActionGlyph(p, a, phase)
		labelColor := p.Text
		if phase == state.ReplyActionPressing {
			labelColor = p.TextSecondary
		}
		theme.Label(theme.BodyStrong, a.Label, labelColor).Style(style.SingleLine(true), style.Shrink(1))
		switch {
		case phase == state.ReplyActionPressing:
			theme.Label(theme.Small, "Starting…", p.TextMuted).Style(style.SingleLine(true))
		case phase == state.ReplyActionFailed:
			theme.Label(theme.Small, "Retry", p.DangerInk).Style(style.SingleLine(true))
			theme.Icon("arrow.clockwise", 10, p.DangerInk)
		case phase.Started():
			theme.Label(theme.Small, "Open", p.TextMuted).Style(style.SingleLine(true))
			theme.Icon("arrow.up.right", 10, p.TextMuted)
		default:
			replyActionTargetTag(p, state.ReplyActionTargetLabel(a))
		}
	})
}

// replyActionGlyph draws the leading icon: the target while ready, a spinner
// while pressing, and the launched thread's live status once started.
func replyActionGlyph(p theme.Palette, a protocol.ReplyAction, phase state.ReplyActionPhase) {
	ui.Row().Style(style.Width(14), style.Height(14), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
		switch phase {
		case state.ReplyActionPressing, state.ReplyActionRunning:
			theme.Spinner(12, p.AccentInk)
		case state.ReplyActionWaiting:
			theme.Dot(p.Warning)
		case state.ReplyActionErrored:
			theme.Dot(p.Danger)
		case state.ReplyActionDone:
			theme.Icon("checkmark", 11, p.Success)
		case state.ReplyActionFailed:
			theme.Icon("exclamationmark.triangle", 12, p.DangerInk)
		default:
			icon := "arrow.up.right.square"
			if a.Target == protocol.ReplyActionTargetSubagent {
				icon = "sparkles"
			}
			theme.Icon(icon, 12, p.AccentInk)
		}
	})
}

func replyActionTargetTag(p theme.Palette, label string) {
	ui.Row().Style(style.Padding(0, 5), style.Height(16), style.Radius(theme.PillRadius), style.Background(p.Hover), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		theme.Label(theme.Caption, label, p.TextMuted).Style(style.SingleLine(true))
	})
}
