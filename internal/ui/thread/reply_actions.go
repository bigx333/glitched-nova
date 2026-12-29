package thread

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// renderReplyActions renders the action buttons an agent attached to a reply
// and did not place inline in its text. actionsFn reads st; the row rebuilds
// when messages, threads or the theme change.
func renderReplyActions(st *state.AppState, key, threadID string, actionsFn func() []protocol.ReplyAction) {
	if st == nil {
		return
	}
	ui.Dynamic(func() {
		st.Track(state.DomainThreads, state.DomainTheme)
		st.TrackThreadMessages(threadID)
		actions := actionsFn()
		if len(actions) == 0 {
			return
		}
		ui.Row().Key(key).Style(style.Width(style.Fill), style.Wrap(true), style.Gap(theme.Space6)).Children(func() {
			for _, a := range actions {
				replyActionPill(st, threadID, a)
			}
		})
	})
}

// replyActionPill renders one reply action as a pill colored by its target
// and phase. A click launches it, retries it, or opens what it started.
func replyActionPill(st *state.AppState, threadID string, a protocol.ReplyAction) {
	actionID := a.ID
	theme.ActionPill("reply-action-"+a.ID, state.ReplyActionPill(a, st.ReplyActionPhaseOf(a))).
		OnClick(func() { st.TriggerReplyAction(threadID, actionID, nil) })
}

// inlineReplyActions is markdown.Options.InlineLink for threadID's chat: an
// [Label](action:<id>) link renders as its reply action's pill, or as plain
// text when threadID has no such action.
func inlineReplyActions(st *state.AppState, threadID string) func(dest, text string) (func(), bool) {
	return func(dest, text string) (func(), bool) {
		actionID, ok := protocol.ParseReplyActionLink(dest)
		if !ok || st == nil {
			return nil, ok
		}
		return func() {
			ui.Dynamic(func() {
				st.Track(state.DomainThreads, state.DomainTheme)
				st.TrackThreadMessages(threadID)
				if a, found := st.ReplyAction(threadID, actionID); found {
					replyActionPill(st, threadID, a)
					return
				}
				ui.Text(text)
			})
		}, true
	}
}
