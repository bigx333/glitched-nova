package mobile

import (
	"github.com/egoist/mygo"
	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// renderMobileReplyActions renders the action buttons an agent attached to a
// reply. A first tap launches the action; a tap on a started one opens it.
func renderMobileReplyActions(st *state.AppState, s *Shell, key, threadID string, actionsFn func() []protocol.ReplyAction) {
	if st == nil {
		return
	}
	ui.Dynamic(func() {
		_ = st.Track(state.DomainMessages, state.DomainThreads, state.DomainTheme)
		actions := actionsFn()
		if len(actions) == 0 {
			return
		}
		ui.Row().Key(key).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Wrap(true), mygostyle.Gap(8)).Children(func() {
			for _, a := range actions {
				mobileReplyActionButton(st, s, threadID, a, st.ReplyActionPhaseOf(a))
			}
		})
	})
}

func mobileReplyActionButton(st *state.AppState, s *Shell, threadID string, a protocol.ReplyAction, phase state.ReplyActionPhase) {
	p := theme.Current()
	spec := ButtonSpec{Variant: ButtonTonal, Tone: theme.ToneAccent, Compact: true, Label: a.Label, Disabled: phase == state.ReplyActionPressing}
	switch {
	case phase == state.ReplyActionFailed:
		spec.Tone = theme.ToneDanger
	case phase.Started():
		spec.Variant = ButtonSecondary
	}
	actionID := a.ID
	b := button("m-reply-action-"+a.ID, spec, false, func(ink mygostyle.Color) {
		switch phase {
		case state.ReplyActionPressing, state.ReplyActionRunning:
			theme.Spinner(14, p.AccentInk)
		case state.ReplyActionWaiting:
			theme.Dot(p.Warning)
		case state.ReplyActionErrored:
			theme.Dot(p.Danger)
		case state.ReplyActionDone:
			icon("checkmark", nil, 14, p.Success)
		case state.ReplyActionFailed:
			icon("exclamationmark.triangle", nil, 14, ink)
		default:
			name := "arrow.up.right.square"
			if a.Target == protocol.ReplyActionTargetSubagent {
				name = "sparkles"
			}
			icon(name, nil, 14, ink)
		}
		ui.Text(a.Label).Style(mygostyle.SingleLine(true), mygostyle.Shrink(1))
		switch {
		case phase == state.ReplyActionFailed:
			Label(Caption, "Retry", ink)
		case phase.Started():
			icon("arrow.up.right", nil, 12, p.TextMuted)
		case phase == state.ReplyActionReady:
			Label(Caption, state.ReplyActionTargetLabel(a), p.TextMuted)
		}
	})
	b.Tooltip(state.ReplyActionTooltip(a, phase))
	var open func(string)
	if s != nil {
		open = func(id string) { s.openThread(st, id) }
	}
	b.OnClick(func() {
		mygo.Haptics.Selection()
		st.TriggerReplyAction(threadID, actionID, open)
	})
}
