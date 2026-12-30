package state

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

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

// issueEdits are the unanswered changes of an issue. They lie on top of the
// newest value that the hub gave, in a list or as an answer. That stays when
// they are answered, as a list that was read before can still come. After a
// switch to another hub only the unanswered ones are kept, for the way back.
type issueEdits struct {
	hub  protocol.Issue
	want map[IssueField]protocol.Issue
}

// take notes a value from the hub, unless it is older than the one known. The
// hub makes UpdatedAt later with every change.
func (e *issueEdits) take(iss protocol.Issue) {
	if !iss.UpdatedAt.Before(e.hub.UpdatedAt) {
		e.hub = iss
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
	key := issueOnHub{s.ActiveHub.ID, id}
	e := s.issueEdits[key]
	if e == nil {
		e = &issueEdits{hub: *cur, want: make(map[IssueField]protocol.Issue)}
		if s.issueEdits == nil {
			s.issueEdits = make(map[issueOnHub]*issueEdits)
		}
		s.issueEdits[key] = e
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
		if key.hub != s.ActiveHub.ID {
			if len(e.want) == 0 {
				delete(s.issueEdits, key)
			}
		} else if cur := s.FindIssue(id); cur != nil {
			e.show(cur)
		}
	})
	return true
}

// IssueChanging reports whether the hub has yet to answer to the last change
// of a field of an issue.
func (s *AppState) IssueChanging(id string, field IssueField) bool {
	e := s.issueEdits[issueOnHub{s.ActiveHub.ID, id}]
	if e == nil {
		return false
	}
	_, ok := e.want[field]
	return ok
}

func (s *AppState) keepUnansweredIssueEdits() {
	maps.DeleteFunc(s.issueEdits, func(_ issueOnHub, e *issueEdits) bool { return len(e.want) == 0 })
}

// SetIssues shows the hub's list of issues, without undoing changes that are
// newer than it.
func (s *AppState) SetIssues(issues []protocol.Issue) {
	for i := range issues {
		s.keepIssueEdits(&issues[i])
	}
	s.Issues, s.issuesListed, s.issuesProblem = issues, true, ""
	s.issuesApplied.Issues++
}

// SetIssueStates shows the hub's list of issue states.
func (s *AppState) SetIssueStates(states []protocol.IssueState) {
	s.IssueStates = states
	s.issuesApplied.States++
}

// SetIssueLabels shows the hub's list of issue labels.
func (s *AppState) SetIssueLabels(labels []protocol.IssueLabel) {
	s.IssueLabels = labels
	s.issuesApplied.Labels++
}

// IssuesApplied counts the hub's answers shown so far, empty ones too. A read
// that began at a lower count is older than what is shown.
type IssuesApplied struct{ Issues, States, Labels uint64 }

func (s *AppState) IssuesApplied() IssuesApplied { return s.issuesApplied }

// IssuesListed says that the hub has sent its list of issues, which may be
// empty. The issue states come on their own.
func (s *AppState) IssuesListed() bool { return s.issuesListed }

// IssuesProblem says why the last read of the issues, or of their states,
// failed. It is "" while the first one is still to come.
func (s *AppState) IssuesProblem() string { return s.issuesProblem }

// IssuesMissing is what a page says instead of issues that aren't there.
type IssuesMissing struct {
	Title, Body string
	Failed      bool // Body is why, and trying again may help.
	Loading     bool
}

// WhyNoIssues says why the hub's issues aren't there. Ask it only while
// IssuesListed is false or their states are missing.
func (s *AppState) WhyNoIssues() IssuesMissing {
	_ = s.Track(DomainData, DomainConnection)
	switch {
	case s.Connection != ConnConnected:
		return IssuesMissing{Title: "Not connected to the hub", Body: "The issues appear once the app reaches the hub again."}
	case s.issuesProblem != "":
		return IssuesMissing{Title: "Couldn't load the issues", Body: s.issuesProblem, Failed: true}
	}
	return IssuesMissing{Title: "Loading issues…", Loading: true}
}

// IssuesAsked notes that the issues are read (again).
func (s *AppState) IssuesAsked() {
	if s.issuesProblem != "" {
		s.issuesProblem = ""
		s.Touch(DomainData)
	}
}

// ShowIssueList shows the hub's answer about its issues. It also has their
// states and labels, for when reading those failed.
func (s *AppState) ShowIssueList(res *protocol.IssueListResult) {
	s.SetIssues(res.Issues)
	if len(s.IssueStates) == 0 {
		s.SetIssueStates(res.States)
		s.SetIssueLabels(res.Labels)
	}
}

// IssuesFailed notes that a read of the issues failed.
func (s *AppState) IssuesFailed(err error) {
	if s.issuesProblem = err.Error(); protocol.UnknownMethod(err) {
		s.issuesProblem = "The Nova on the hub is too old to list issues. Update it, then try again."
	}
}

func (s *AppState) keepIssueEdits(iss *protocol.Issue) {
	if e := s.issueEdits[issueOnHub{s.ActiveHub.ID, iss.ID}]; e != nil {
		e.take(*iss)
		e.show(iss)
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

// changeIssues has try change a field of each of the issues ids that hasn't what
// it is changed to yet. It returns how many it changed, that as text (the code of
// one), and those whose last change is unanswered, which stay as they are.
func (s *AppState) changeIssues(ids []string, field IssueField, has func(*protocol.Issue) bool, try func(id string) bool) (n int, what string, skipped []string) {
	for _, id := range ids {
		iss := s.FindIssue(id)
		if iss == nil {
			continue
		}
		if s.IssueChanging(id, field) { // It can still be refused.
			skipped = append(skipped, id)
		} else if has(iss) || !try(id) {
			continue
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
	return s.changeIssues(ids, IssueStateField, func(iss *protocol.Issue) bool { return iss.StateID == stateID }, func(id string) bool { return s.MoveIssue(id, stateID) })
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
	n, _, skipped := s.changeIssues(ids, IssuePriorityField, func(iss *protocol.Issue) bool { return iss.Priority == priority }, func(id string) bool { return s.SetIssuePriority(id, priority) })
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

// AskDeleteIssues deletes the selected issues once the user agrees, and then
// runs agreed. One that isn't selected any more by then stays, as after a
// change that takes it out of the filtered list. So do those that the hub
// doesn't delete.
func (s *AppState) AskDeleteIssues(selected func() []string, agreed func()) {
	ids := slices.Clone(selected())
	if len(ids) == 0 || s.Backend == nil {
		return
	}
	epoch := s.HubEpoch()
	hub, run := s.OnHub(s.runAsync)
	s.Modal = &ModalState{
		Kind:         "confirm",
		Title:        "Delete " + issueCount(len(ids)) + "?",
		Body:         "This removes the selected issues permanently.",
		ConfirmLabel: "Delete",
		Danger:       true,
		OnConfirm: func() {
			if epoch != s.HubEpoch() {
				return
			}
			asked, still := len(ids), selected()
			ids = slices.DeleteFunc(ids, func(id string) bool { return !slices.Contains(still, id) })
			agreed()
			if left := asked - len(ids); left > 0 {
				s.PushToast(ToastWarning, "Not deleted: "+issueCount(left), "Changed in the meantime and no longer in the list you selected from.")
			}
			if len(ids) == 0 {
				return
			}
			var gone []string
			run(time.Minute, func(ctx context.Context) (problem error) {
				for _, id := range ids {
					if err := hub.Call(ctx, protocol.MethodIssueDelete, protocol.IDParams{ID: id}, nil); err != nil {
						problem = err
					} else {
						gone = append(gone, id)
					}
				}
				return problem
			}, func(err error) {
				s.Issues = slices.DeleteFunc(slices.Clone(s.Issues), func(iss protocol.Issue) bool { return slices.Contains(gone, iss.ID) })
				s.issuesApplied.Issues++
				s.Touch(DomainData)
				if err != nil {
					s.PushToast(ToastError, fmt.Sprintf("Not deleted: %d of %s", len(ids)-len(gone), issueCount(len(ids))), err.Error())
					return
				}
				s.PushToast(ToastInfo, "Deleted issues", "Removed "+issueCount(len(gone)))
			})
		},
	}
	s.Touch(DomainModal)
}
