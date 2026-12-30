package state

import (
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

type issueFieldOf struct {
	id    string
	field IssueField
}

// issueChange is a change of one field of an issue. It stays until a list of
// the hub has it: one that was read before shows the old value.
type issueChange struct {
	want, was protocol.Issue // only the field counts
	made      time.Time      // when the hub made it, or zero while it is unanswered
}

// setIssueField shows a change at once and has the hub make it. It does
// nothing, and returns false, while the last change of that field is
// unanswered: the two could reach the hub in the wrong order.
func (s *AppState) setIssueField(id string, field IssueField, want protocol.Issue, method string, params any) bool {
	cur, key := s.FindIssue(id), issueFieldOf{id, field}
	if cur == nil || s.IssueChanging(id, field) {
		return false
	}
	ch := &issueChange{want: want, was: *cur}
	field.copy(cur, want)
	cur.UpdatedAt = time.Now()
	if s.Backend != nil {
		if s.issueChanges == nil {
			s.issueChanges = make(map[issueFieldOf]*issueChange)
		}
		s.issueChanges[key] = ch
	}
	s.Touch(DomainData)
	s.askIssueChange(ch.was.Code, method, params, func(got protocol.Issue, err error) {
		delete(s.issueChanges, key)
		now := ch.want
		if err != nil {
			now = ch.was
		} else if got.ID == id {
			now = got
			ch.want, ch.made = got, got.UpdatedAt
			if !ch.made.IsZero() {
				s.issueChanges[key] = ch
			}
		}
		if cur := s.FindIssue(id); cur != nil {
			field.copy(cur, now)
		}
	})
	return true
}

// IssueChanging reports whether the hub has yet to answer to the last change
// of a field of an issue.
func (s *AppState) IssueChanging(id string, field IssueField) bool {
	ch := s.issueChanges[issueFieldOf{id, field}]
	return ch != nil && ch.made.IsZero()
}

// SetIssues shows the hub's list of issues, with the changes that are not in it
// yet.
func (s *AppState) SetIssues(issues []protocol.Issue) {
	for i := range issues {
		s.keepIssueChanges(&issues[i])
	}
	s.Issues = issues
}

func (s *AppState) keepIssueChanges(iss *protocol.Issue) {
	for _, field := range []IssueField{IssueStateField, IssuePriorityField, IssueLabelsField} {
		key := issueFieldOf{iss.ID, field}
		ch := s.issueChanges[key]
		switch {
		case ch == nil:
		case !ch.made.IsZero() && !iss.UpdatedAt.Before(ch.made):
			delete(s.issueChanges, key)
		default:
			ch.was = *iss
			field.copy(iss, ch.want)
		}
	}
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
