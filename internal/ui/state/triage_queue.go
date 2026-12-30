package state

import (
	"cmp"
	"slices"
	"time"

	"glitched-nova/internal/protocol"
)

// ActivityCategory partitions normal (non-Captain) threads in Sidebar Activity mode.
type ActivityCategory int

const (
	ActivityInbox ActivityCategory = iota
	ActivityWorking
	ActivitySnoozed
	ActivitySettled
)

// ClassifyActivityThread assigns th to one of the Activity categories. An
// expired snooze returns th to the open flow. A zero now means time.Now.
func (s *AppState) ClassifyActivityThread(th protocol.Thread, now time.Time) ActivityCategory {
	if now.IsZero() {
		now = time.Now()
	}
	if Snoozed(th, now) {
		return ActivitySnoozed
	}
	switch th.Disposition {
	case protocol.DispositionSettled:
		return ActivitySettled
	case "":
		if th.Settled {
			return ActivitySettled
		}
	}
	if th.AtWork() ||
		th.Status == protocol.ThreadStatusWaiting ||
		th.NeedsAttention ||
		(s != nil && len(s.PendingRequestsFor(th.ID)) > 0) {
		return ActivityWorking
	}
	return ActivityInbox
}

// AttentionThreads returns the non-archived threads, Captains included, that
// need the user: Captains first, then the rest, each by UpdatedAt descending
// and then ID ascending. A request is in it once: a crew thread whose requests
// its Captain's chat shows is left out, and the Captain stands for it. Without
// such a Captain it is in, even if only Subagents or a crew roster has it.
func (s *AppState) AttentionThreads() []protocol.Thread {
	if s == nil {
		return nil
	}
	captainIDs := make(map[string]bool, len(s.Captains))
	for _, capThread := range s.Captains {
		captainIDs[capThread.ID] = true
	}
	isCaptain := func(th protocol.Thread) bool {
		return th.Kind == protocol.ThreadKindCaptain || captainIDs[th.ID]
	}

	seen := make(map[string]bool, len(s.Threads)+len(s.Captains))
	var out []protocol.Thread
	for _, th := range slices.Concat(s.Threads, s.Captains) {
		if th.ID == "" || th.Archived || seen[th.ID] {
			continue
		}
		seen[th.ID] = true
		if len(s.PendingRequestsFor(th.ID)) > 0 && s.requestCaptain(th.ID) != "" {
			continue
		}
		if s.NeedsYou(th) {
			out = append(out, th)
		}
	}
	for id := range s.ActiveRequests {
		if seen[id] || len(s.PendingRequestsFor(id)) == 0 || s.requestCaptain(id) != "" {
			continue
		}
		if th, ok := s.CrewThread(id); ok && !th.Archived {
			out = append(out, th)
		}
	}
	slices.SortFunc(out, func(a, b protocol.Thread) int {
		if aCap, bCap := isCaptain(a), isCaptain(b); aCap != bCap {
			if aCap {
				return -1
			}
			return 1
		}
		if c := b.UpdatedAt.Compare(a.UpdatedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out
}

// InboxThreads returns the sidebar's Inbox threads in sidebar order.
func (s *AppState) InboxThreads(now time.Time) []protocol.Thread {
	if s == nil {
		return nil
	}
	raw := make([]protocol.Thread, 0, len(s.Threads))
	for _, th := range s.Threads {
		if th.ID == "" || th.Archived || th.Kind == protocol.ThreadKindCaptain || IsPendingLaunchID(th.ID) {
			continue
		}
		raw = append(raw, th)
	}
	var out []protocol.Thread
	for _, th := range ApplySidebarThreadOrder(raw, s.Preferences.SidebarThreadOrder) {
		if s.ClassifyActivityThread(th, now) == ActivityInbox {
			out = append(out, th)
		}
	}
	return out
}

// TriageQueue returns the threads the user still has to act on: those
// waiting for a decision first, then the Inbox.
func (s *AppState) TriageQueue(now time.Time) []protocol.Thread {
	queue := s.AttentionThreads()
	seen := make(map[string]bool, len(queue))
	for _, th := range queue {
		seen[th.ID] = true
	}
	for _, th := range s.InboxThreads(now) {
		if !seen[th.ID] {
			seen[th.ID] = true
			queue = append(queue, th)
		}
	}
	return queue
}

// NextTriageThreadID returns the triage thread after currentThreadID, wrapping
// around, or the queue's first thread when currentThreadID is not in it. It
// never returns currentThreadID; "" means nothing else is left.
func (s *AppState) NextTriageThreadID(currentThreadID string, now time.Time) string {
	queue := s.TriageQueue(now)
	start := 0
	if i := slices.IndexFunc(queue, func(th protocol.Thread) bool { return th.ID == currentThreadID }); i >= 0 && currentThreadID != "" {
		start = i + 1
	}
	for k := range queue {
		if id := queue[(start+k)%len(queue)].ID; id != currentThreadID {
			return id
		}
	}
	return ""
}

// RequestComposerFocus asks threadID's chat view to focus its composer once.
func (s *AppState) RequestComposerFocus(threadID string) {
	if s == nil {
		return
	}
	s.pendingComposerFocusThreadID = threadID
	s.Touch(DomainNav)
}

// ConsumeComposerFocus reports whether threadID's composer focus was
// requested, and clears the request.
func (s *AppState) ConsumeComposerFocus(threadID string) bool {
	if s == nil || threadID == "" || s.pendingComposerFocusThreadID != threadID {
		return false
	}
	s.pendingComposerFocusThreadID = ""
	return true
}

// AdvanceToNextTriageThread opens nextID. Its composer takes the focus only
// when no takeover card waits there, so the card's hotkeys work at once.
func (s *AppState) AdvanceToNextTriageThread(nextID string) bool {
	if s == nil || nextID == "" {
		return false
	}
	if _, ok := s.FindThread(nextID); !ok {
		return false
	}
	if len(s.RequestsShownIn(nextID)) == 0 {
		s.RequestComposerFocus(nextID)
	}
	s.OpenOrFocusThread(nextID)
	return true
}
