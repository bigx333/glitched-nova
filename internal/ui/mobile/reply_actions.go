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
// reply and did not place inline in its text. A first tap launches the
// action; a tap on a started one opens it.
func renderMobileReplyActions(st *state.AppState, s *Shell, key, threadID string, actionsFn func() []protocol.ReplyAction) {
	if st == nil {
		return
	}
	ui.Dynamic(func() {
		_ = st.Track(state.DomainThreads, state.DomainTheme)
		_ = st.TrackThreadMessages(threadID)
		actions := actionsFn()
		if len(actions) == 0 {
			return
		}
		ui.Row().Key(key).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Wrap(true), mygostyle.Gap(8)).Children(func() {
			for _, a := range actions {
				mobileReplyActionPill(st, s, threadID, a)
			}
		})
	})
}

// mobileReplyActionPill renders one reply action as a pill colored by its
// target and phase.
func mobileReplyActionPill(st *state.AppState, s *Shell, threadID string, a protocol.ReplyAction) {
	var open func(string)
	if s != nil {
		open = func(id string) { s.openThread(st, id) }
	}
	actionID := a.ID
	theme.ActionPill("m-reply-action-"+a.ID, state.ReplyActionPill(a, st.ReplyActionPhaseOf(a))).
		OnClick(func() {
			mygo.Haptics.Selection()
			st.TriggerReplyAction(threadID, actionID, open)
		})
}

// inlineReplyActions is markdown.Options.InlineLink for the open chat: an
// [Label](action:<id>) link renders as its reply action's pill, or as plain
// text when the thread open as the link is made has no such action.
func (s *Shell) inlineReplyActions(st *state.AppState) func(dest, text string) (func(), bool) {
	return func(dest, text string) (func(), bool) {
		actionID, ok := protocol.ParseReplyActionLink(dest)
		if !ok {
			return nil, false
		}
		threadID := s.ActiveThreadID
		if threadID == "" {
			threadID = s.chatTabThreadID(st)
		}
		return func() {
			ui.Dynamic(func() {
				_ = st.Track(state.DomainThreads, state.DomainTheme)
				_ = st.TrackThreadMessages(threadID)
				if a, found := st.ReplyAction(threadID, actionID); found {
					mobileReplyActionPill(st, s, threadID, a)
					return
				}
				ui.Text(text)
			})
		}, true
	}
}
