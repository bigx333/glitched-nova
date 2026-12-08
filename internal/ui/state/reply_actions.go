package state

import (
	"context"
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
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
	s.Touch(DomainMessages)
}

// ReplyActionsForMessage returns the reply actions shown under msgID.
func (s *AppState) ReplyActionsForMessage(threadID, msgID string) []protocol.ReplyAction {
	msgs := s.ActiveMessages[threadID]
	var out []protocol.ReplyAction
	for _, a := range s.ActiveReplyActions[threadID] {
		if i := replyActionHost(msgs, a); i >= 0 && msgs[i].ID == msgID {
			out = append(out, a)
		}
	}
	return out
}

// UnattachedReplyActionsFor returns threadID's reply actions that no loaded
// message shows, so they render at the end of the timeline instead.
func (s *AppState) UnattachedReplyActionsFor(threadID string) []protocol.ReplyAction {
	msgs := s.ActiveMessages[threadID]
	var out []protocol.ReplyAction
	for _, a := range s.ActiveReplyActions[threadID] {
		if replyActionHost(msgs, a) < 0 {
			out = append(out, a)
		}
	}
	return out
}

// ReplyAction returns the latest cached snapshot of actionID in threadID.
func (s *AppState) ReplyAction(threadID, actionID string) (protocol.ReplyAction, bool) {
	i := slices.IndexFunc(s.ActiveReplyActions[threadID], func(a protocol.ReplyAction) bool { return a.ID == actionID })
	if i < 0 {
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
