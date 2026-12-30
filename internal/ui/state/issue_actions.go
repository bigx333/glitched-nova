package state

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
)

// IssueField is what the user changes of an issue with one tap.
type IssueField uint8

const (
	IssueStateField IssueField = iota
	IssuePriorityField
	IssueLabelsField
)

func (f IssueField) copy(to *protocol.Issue, from protocol.Issue) {
	switch f {
	case IssueStateField:
		to.StateID = from.StateID
	case IssuePriorityField:
		to.Priority = from.Priority
	case IssueLabelsField:
		to.LabelIDs = from.LabelIDs
	}
}

// olderListFor is how long after it a list that was read before a change can
// still come.
const olderListFor = time.Minute

// issueEdits are the unanswered changes of an issue. They lie on top of the
// newest value that the hub gave, in a list or as an answer.
type issueEdits struct {
	hub  protocol.Issue
	came time.Time // when hub did, by this device's clock
	want map[IssueField]protocol.Issue
}

// take notes a value from the hub, unless it is older than the one known.
func (e *issueEdits) take(iss protocol.Issue) {
	if !iss.UpdatedAt.Before(e.hub.UpdatedAt) || time.Since(e.came) > olderListFor {
		e.hub, e.came = iss, time.Now()
	}
}

func (e *issueEdits) show(iss *protocol.Issue) {
	iss.UpdatedAt = e.hub.UpdatedAt
	for _, field := range []IssueField{IssueStateField, IssuePriorityField, IssueLabelsField} {
		if want, ok := e.want[field]; ok {
			field.copy(iss, want)
		} else {
			field.copy(iss, e.hub)
		}
	}
}

// setIssueField shows a change at once and has the hub make it. It does
// nothing, and returns false, while the last change of that field is
// unanswered: the two could reach the hub in the wrong order.
func (s *AppState) setIssueField(id string, field IssueField, want protocol.Issue, method string, params any) bool {
	cur := s.FindIssue(id)
	if cur == nil || s.IssueChanging(id, field) {
		return false
	}
	if s.Backend == nil {
		field.copy(cur, want)
		s.Touch(DomainData)
		return true
	}
	e := s.issueEdits[id]
	if e == nil {
		e = &issueEdits{hub: *cur, came: time.Now(), want: make(map[IssueField]protocol.Issue)}
		if s.issueEdits == nil {
			s.issueEdits = make(map[string]*issueEdits)
		}
		s.issueEdits[id] = e
	}
	e.want[field] = want
	e.show(cur)
	s.Touch(DomainData)
	s.askIssueChange(cur.Code, method, params, func(got protocol.Issue, err error) {
		delete(e.want, field)
		if err == nil && got.ID == id {
			e.take(got)
		} else if err == nil {
			field.copy(&e.hub, want)
		}
		if cur := s.FindIssue(id); cur != nil {
			e.show(cur)
		}
	})
	return true
}

// IssueChanging reports whether the hub has yet to answer to the last change
// of a field of an issue.
func (s *AppState) IssueChanging(id string, field IssueField) bool {
	e := s.issueEdits[id]
	if e == nil {
		return false
	}
	_, ok := e.want[field]
	return ok
}

// SetIssues shows the hub's list of issues, without undoing changes that are
// newer than it.
func (s *AppState) SetIssues(issues []protocol.Issue) {
	for i := range issues {
		s.keepIssueEdits(&issues[i])
	}
	s.Issues = issues
}

func (s *AppState) keepIssueEdits(iss *protocol.Issue) {
	e := s.issueEdits[iss.ID]
	if e == nil {
		return
	}
	if len(e.want) == 0 && time.Since(e.came) > olderListFor {
		delete(s.issueEdits, iss.ID)
		return
	}
	e.take(*iss)
	e.show(iss)
}

// MoveIssue gives an issue another state. It returns false if there is nothing
// to do, or while the last move is unanswered.
func (s *AppState) MoveIssue(id, stateID string) bool {
	iss := s.FindIssue(id)
	return iss != nil && iss.StateID != stateID &&
		s.setIssueField(id, IssueStateField, protocol.Issue{StateID: stateID}, protocol.MethodIssueMove, protocol.IssueMoveParams{ID: id, StateID: stateID})
}

// SetIssuePriority gives an issue another priority. It returns false as
// MoveIssue does.
func (s *AppState) SetIssuePriority(id string, priority protocol.IssuePriority) bool {
	iss := s.FindIssue(id)
	return iss != nil && iss.Priority != priority &&
		s.setIssueField(id, IssuePriorityField, protocol.Issue{Priority: priority}, protocol.MethodIssueUpdate, protocol.IssueUpdateParams{ID: id, Priority: &priority})
}

// ToggleIssueLabel puts a label on an issue, or takes it off. The hub gets all
// labels of the issue.
func (s *AppState) ToggleIssueLabel(id, labelID string) bool {
	iss := s.FindIssue(id)
	if iss == nil {
		return false
	}
	labels := slices.DeleteFunc(append([]string{}, iss.LabelIDs...), func(x string) bool { return x == labelID })
	if len(labels) == len(iss.LabelIDs) {
		labels = append(labels, labelID)
	}
	return s.setIssueField(id, IssueLabelsField, protocol.Issue{LabelIDs: labels}, protocol.MethodIssueUpdate, protocol.IssueUpdateParams{ID: id, LabelIDs: labels})
}

// changeIssues has try change each of the issues ids that hasn't what it is
// changed to yet. It returns how many it changed, that as text (the code of
// one), and those whose last change is unanswered, which stay as they are.
func (s *AppState) changeIssues(ids []string, has func(*protocol.Issue) bool, try func(id string) bool) (n int, what string, skipped []string) {
	for _, id := range ids {
		iss := s.FindIssue(id)
		if iss == nil || has(iss) {
			continue
		}
		if !try(id) {
			skipped = append(skipped, id)
		} else if iss = s.FindIssue(id); iss != nil && has(iss) { // else the hub refused already
			n, what = n+1, cmp.Or(iss.Code, "1 issue")
		}
	}
	if n > 1 {
		what = issueCount(n)
	}
	if len(skipped) > 0 {
		s.PushToast(ToastWarning, "Not changed: "+issueCount(len(skipped)), "The last change there isn't saved yet. Try again in a moment.")
	}
	return n, what, skipped
}

func issueCount(n int) string {
	if n == 1 {
		return "1 issue"
	}
	return fmt.Sprintf("%d issues", n)
}

func (s *AppState) moveIssues(ids []string, stateID string) (n int, what string, skipped []string) {
	return s.changeIssues(ids, func(iss *protocol.Issue) bool { return iss.StateID == stateID }, func(id string) bool { return s.MoveIssue(id, stateID) })
}

// MoveIssues gives issues another state and says so. It returns those that it
// skipped.
func (s *AppState) MoveIssues(ids []string, stateID string) []string {
	n, what, skipped := s.moveIssues(ids, stateID)
	if n > 0 {
		s.PushToast(ToastInfo, "Issue moved", what+" moved to "+IssueStateName(s.IssueStates, stateID))
	}
	return skipped
}

// SetIssuesPriority gives issues another priority, as MoveIssues does a state.
func (s *AppState) SetIssuesPriority(ids []string, priority protocol.IssuePriority) []string {
	n, _, skipped := s.changeIssues(ids, func(iss *protocol.Issue) bool { return iss.Priority == priority }, func(id string) bool { return s.SetIssuePriority(id, priority) })
	if n > 0 {
		s.PushToast(ToastInfo, "Priority updated", "Updated "+issueCount(n))
	}
	return skipped
}

// ArchiveIssues moves issues to the first Canceled state, as MoveIssues does.
// It skips all if there is none: deleting them instead would lose them.
func (s *AppState) ArchiveIssues(ids []string) []string {
	states := s.OrderedIssueStates()
	i := slices.IndexFunc(states, func(ws protocol.IssueState) bool { return ws.Category == protocol.IssueCategoryCanceled })
	if i < 0 {
		s.PushToast(ToastWarning, "Nothing to archive to", "The workflow has no Canceled state. Add one in Settings > Issue states.")
		return ids
	}
	n, what, skipped := s.moveIssues(ids, states[i].ID)
	if n > 0 {
		s.PushToast(ToastInfo, "Archived issues", what+" moved to "+states[i].Name)
	}
	return skipped
}

// IssueLabelsOf returns the labels ids, without those that are not known.
func (s *AppState) IssueLabelsOf(ids []string) []protocol.IssueLabel {
	var out []protocol.IssueLabel
	for _, id := range ids {
		if i := slices.IndexFunc(s.IssueLabels, func(lb protocol.IssueLabel) bool { return lb.ID == id }); i >= 0 {
			out = append(out, s.IssueLabels[i])
		}
	}
	return out
}

// IssuePrompt is what a new thread about an issue begins with.
func IssuePrompt(iss *protocol.Issue) string { return iss.Code + ": " + iss.Title }

// FilterGoesWith clears a filter once what it filters by is gone.
func (s *AppState) FilterGoesWith(filter *ui.Signal[string], there func(string) bool) {
	ui.Watch(func() bool {
		s.Track(DomainData)
		cur := filter.Get()
		return cur != "" && !there(cur)
	}, func(gone, _ bool) {
		if gone {
			filter.Set("")
		}
	})
}
