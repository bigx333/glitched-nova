package state

import (
	"slices"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
)

// SetIssuePriority gives an issue another priority.
func (s *AppState) SetIssuePriority(id string, priority protocol.IssuePriority) {
	s.ChangeIssue(id, func(cur *protocol.Issue) {
		cur.Priority, cur.UpdatedAt = priority, time.Now()
	}, func(cur *protocol.Issue, tried, was protocol.Issue) {
		Back(&cur.Priority, tried.Priority, was.Priority)
	}, protocol.MethodIssueUpdate, protocol.IssueUpdateParams{ID: id, Priority: &priority})
}

// ToggleIssueLabel puts a label on an issue, or takes it off. The hub gets all
// labels of the issue, so it does nothing while the last change is unanswered.
func (s *AppState) ToggleIssueLabel(id, labelID string) {
	iss := s.FindIssue(id)
	if iss == nil || s.issueLabeling[id] {
		return
	}
	had := slices.Contains(iss.LabelIDs, labelID)
	with := func(labels []string, on bool) []string {
		out := slices.DeleteFunc(append([]string{}, labels...), func(x string) bool { return x == labelID })
		if on {
			out = append(out, labelID)
		}
		return out
	}
	labels := with(iss.LabelIDs, !had)
	if s.Backend != nil {
		if s.issueLabeling == nil {
			s.issueLabeling = make(map[string]bool)
		}
		s.issueLabeling[id] = true
	}
	s.changeIssue(id, func(cur *protocol.Issue) {
		cur.LabelIDs = labels
	}, func(cur *protocol.Issue, _, _ protocol.Issue) {
		cur.LabelIDs = with(cur.LabelIDs, had)
	}, protocol.MethodIssueUpdate, protocol.IssueUpdateParams{ID: id, LabelIDs: labels}, func() {
		delete(s.issueLabeling, id)
		s.Touch(DomainData)
	})
}

// IssueLabeling reports whether the hub has yet to answer to a
// ToggleIssueLabel.
func (s *AppState) IssueLabeling(id string) bool { return s.issueLabeling[id] }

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
