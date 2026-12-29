package state

import (
	"context"
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/theme"
)

// replyActionHost returns the index in msgs of the message that shows a:
// the message it names, else the last assistant message of its run, else -1.
// It matches the daemon's attachReplyActions.
func replyActionHost(msgs []protocol.Message, a protocol.ReplyAction) int {
	if a.MessageID != "" {
		if i := slices.IndexFunc(msgs, func(m protocol.Message) bool { return m.ID == a.MessageID }); i >= 0 {
			return i
		}
	}
	if a.RunID == "" {
		return -1
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == protocol.RoleAssistant && msgs[i].RunID == a.RunID {
			return i
		}
	}
	return -1
}

// ApplyReplyActionDelta merges one reply action snapshot into its thread's
// cache and into the message that shows it. A stale snapshot never regresses
// a started action.
func (s *AppState) ApplyReplyActionDelta(action protocol.ReplyAction) {
	tid := action.ThreadID
	if tid == "" || action.ID == "" {
		return
	}
	if s.ActiveReplyActions == nil {
		s.ActiveReplyActions = make(map[string][]protocol.ReplyAction)
	}
	incoming := []protocol.ReplyAction{action}
	s.ActiveReplyActions[tid] = protocol.MergeReplyActions(s.ActiveReplyActions[tid], incoming)
	msgs := s.ActiveMessages[tid]
	if i := replyActionHost(msgs, action); i >= 0 {
		msgs[i].Actions = protocol.MergeReplyActions(msgs[i].Actions, incoming)
	}
	s.TouchThreadMessages(tid)
}

// ReplyActionsForMessage returns the reply actions shown in the row under
// msgID: those it hosts that its text does not place inline as
// [Label](action:<id>).
func (s *AppState) ReplyActionsForMessage(threadID, msgID string) []protocol.ReplyAction {
	msgs := s.ActiveMessages[threadID]
	var out []protocol.ReplyAction
	host := -1
	for _, a := range s.ActiveReplyActions[threadID] {
		if i := replyActionHost(msgs, a); i >= 0 && msgs[i].ID == msgID && s.replyActionWorks(threadID, a) {
			out, host = append(out, a), i
		}
	}
	if host < 0 {
		return out
	}
	return withoutInline(out, msgs[host:host+1])
}

// UnattachedReplyActionsFor returns threadID's reply actions that no loaded
// message shows, below it or inline in its text, so they render at the end
// of the timeline instead.
func (s *AppState) UnattachedReplyActionsFor(threadID string) []protocol.ReplyAction {
	msgs := s.ActiveMessages[threadID]
	var out []protocol.ReplyAction
	for _, a := range s.ActiveReplyActions[threadID] {
		if replyActionHost(msgs, a) < 0 && s.replyActionWorks(threadID, a) {
			out = append(out, a)
		}
	}
	if len(out) == 0 {
		return out
	}
	return withoutInline(out, msgs)
}

// replyActionWorks reports whether a button can still do something: on a deleted
// machine, only one that opens the thread it has started.
func (s *AppState) replyActionWorks(threadID string, a protocol.ReplyAction) bool {
	th, ok := s.FindThread(threadID)
	if !ok {
		return true
	}
	_, gone := s.DeletedMachine(th.HostID)
	return !gone || a.State == protocol.ReplyActionStateStarted && a.StartedThreadID != ""
}

// withoutInline drops the actions that the text of msgs places inline.
func withoutInline(actions []protocol.ReplyAction, msgs []protocol.Message) []protocol.ReplyAction {
	var inline map[string]bool
	for _, m := range msgs {
		for _, id := range protocol.ExtractReplyActionLinkIDs(m.Text) {
			if inline == nil {
				inline = map[string]bool{}
			}
			inline[id] = true
		}
	}
	if inline == nil {
		return actions
	}
	return slices.DeleteFunc(actions, func(a protocol.ReplyAction) bool { return inline[a.ID] })
}

// ReplyAction returns the latest cached snapshot of actionID in threadID, if
// it can still do something.
func (s *AppState) ReplyAction(threadID, actionID string) (protocol.ReplyAction, bool) {
	i := slices.IndexFunc(s.ActiveReplyActions[threadID], func(a protocol.ReplyAction) bool { return a.ID == actionID })
	if i < 0 || !s.replyActionWorks(threadID, s.ActiveReplyActions[threadID][i]) {
		return protocol.ReplyAction{}, false
	}
	return s.ActiveReplyActions[threadID][i], true
}

// TriggerReplyAction handles a click on a reply action button. A started
// action opens its thread through open (OpenOrFocusThread when nil) and never
// presses again. Otherwise it presses the action once; the user stays on the
// current thread and the button flips to started when the press returns.
func (s *AppState) TriggerReplyAction(threadID, actionID string, open func(threadID string)) {
	if actionID == "" {
		return
	}
	action, _ := s.ReplyAction(threadID, actionID)
	if action.State == protocol.ReplyActionStateStarted && action.StartedThreadID != "" {
		if open == nil {
			open = s.OpenOrFocusThread
		}
		open(action.StartedThreadID)
		return
	}
	if s.PressingReplyActions[actionID] {
		return
	}
	if s.PressingReplyActions == nil {
		s.PressingReplyActions = make(map[string]bool)
	}
	s.PressingReplyActions[actionID] = true
	s.Touch(DomainMessages)

	var res *protocol.ReplyActionPressResult
	s.runAsync(30*time.Second, func(ctx context.Context) error {
		if s.Backend == nil {
			return ErrBackendUnavailable
		}
		var err error
		res, err = s.Backend.PressReplyAction(ctx, threadID, actionID)
		return err
	}, func(err error) {
		delete(s.PressingReplyActions, actionID)
		s.Touch(DomainMessages)
		if err != nil {
			label := strings.TrimSpace(action.Label)
			if label == "" {
				label = "action"
			}
			s.PushToast(ToastError, "Couldn't start "+label, err.Error())
			return
		}
		if res == nil {
			return
		}
		if res.Thread != nil {
			s.UpsertThread(*res.Thread)
		}
		if res.Action.ThreadID == "" {
			res.Action.ThreadID = threadID
		}
		s.ApplyReplyActionDelta(res.Action)
	})
}

// SubagentsForParent returns the non-archived subagents directly under
// parentThreadID, oldest first.
func (s *AppState) SubagentsForParent(parentThreadID string) []protocol.Thread {
	if parentThreadID == "" {
		return nil
	}
	var out []protocol.Thread
	for _, th := range s.Subagents {
		if th.Kind == protocol.ThreadKindSubagent && th.ParentThreadID == parentThreadID && th.ID != parentThreadID && !th.Archived {
			out = append(out, th)
		}
	}
	slices.SortStableFunc(out, func(a, b protocol.Thread) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

// ReplyActionPhase is what a reply action button shows.
type ReplyActionPhase uint8

const (
	ReplyActionReady ReplyActionPhase = iota
	ReplyActionPressing
	ReplyActionFailed
	// The started phases follow the live status of the launched thread.
	ReplyActionRunning
	ReplyActionWaiting
	ReplyActionErrored
	ReplyActionDone
)

// Started reports whether the action launched a thread a click opens.
func (p ReplyActionPhase) Started() bool { return p >= ReplyActionRunning }

// ReplyActionPhaseOf returns the phase a button for a shows now.
func (s *AppState) ReplyActionPhaseOf(a protocol.ReplyAction) ReplyActionPhase {
	if a.State == protocol.ReplyActionStateStarted && a.StartedThreadID != "" {
		th, ok := s.FindThread(a.StartedThreadID)
		switch {
		case !ok:
			return ReplyActionDone
		case th.Status == protocol.ThreadStatusError:
			return ReplyActionErrored
		case th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting || len(s.PendingRequestsFor(th.ID)) > 0:
			return ReplyActionWaiting
		case th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != "":
			return ReplyActionRunning
		}
		return ReplyActionDone
	}
	switch {
	case s.PressingReplyActions[a.ID]:
		return ReplyActionPressing
	case a.State == protocol.ReplyActionStateFailed:
		return ReplyActionFailed
	}
	return ReplyActionReady
}

// ReplyActionPill returns how a reply action button looks in phase: blue
// with a play glyph for a ready thread, violet for a ready subagent, muted
// while pressing, the target's tone with a spinner while its thread works,
// green once done, amber while it needs the user, red when it failed.
func ReplyActionPill(a protocol.ReplyAction, phase ReplyActionPhase) theme.ActionPillSpec {
	spec := theme.ActionPillSpec{Label: a.Label, Tooltip: ReplyActionTooltip(a, phase), Tone: theme.ToneInfo, Glyph: theme.ActionGlyphPlay}
	if a.Target == protocol.ReplyActionTargetSubagent {
		spec.Tone, spec.Glyph = theme.ToneAccent, theme.ActionGlyphSubagent
	}
	switch phase {
	case ReplyActionPressing:
		spec.Tone, spec.Glyph, spec.Disabled = theme.ToneNeutral, theme.ActionGlyphSpinner, true
	case ReplyActionRunning:
		spec.Glyph = theme.ActionGlyphSpinner
	case ReplyActionDone:
		spec.Tone, spec.Glyph = theme.ToneSuccess, theme.ActionGlyphCheck
	case ReplyActionWaiting:
		spec.Tone, spec.Glyph = theme.ToneWarning, theme.ActionGlyphDot
	case ReplyActionFailed, ReplyActionErrored:
		spec.Tone, spec.Glyph = theme.ToneDanger, theme.ActionGlyphAlert
	}
	return spec
}

// ReplyActionTargetLabel names what pressing a launches.
func ReplyActionTargetLabel(a protocol.ReplyAction) string {
	if a.Target == protocol.ReplyActionTargetSubagent {
		return "Subagent"
	}
	return "Thread"
}

// ReplyActionTooltip describes a button in phase for its tooltip.
func ReplyActionTooltip(a protocol.ReplyAction, phase ReplyActionPhase) string {
	switch phase {
	case ReplyActionPressing:
		return "Starting " + strings.ToLower(ReplyActionTargetLabel(a)) + "…"
	case ReplyActionFailed:
		msg := strings.TrimSpace(a.Error)
		if msg == "" {
			msg = "Couldn't start"
		}
		return msg + " · Click to retry"
	case ReplyActionRunning:
		return "Working · Click to open"
	case ReplyActionWaiting:
		return "Needs you · Click to open"
	case ReplyActionErrored:
		return "Failed · Click to open"
	case ReplyActionDone:
		return "Done · Click to open"
	}
	prompt := strings.Join(strings.Fields(a.Prompt), " ")
	if r := []rune(prompt); len(r) > 140 {
		prompt = string(r[:139]) + "…"
	}
	tip := "Start as new " + strings.ToLower(ReplyActionTargetLabel(a))
	if prompt != "" {
		tip += " · " + prompt
	}
	return tip
}
