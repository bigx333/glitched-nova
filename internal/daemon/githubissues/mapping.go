package githubissues

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// How an issue is on GitHub.
const (
	open       = "open"
	completed  = "completed"
	notPlanned = "not_planned"
)

// maxLabel is the longest name of a label on GitHub. Labels here with a longer
// one stay here.
const maxLabel = 50

// board has the states and labels here, which GitHub's are translated to.
type board struct {
	states []protocol.IssueState
	labels []protocol.IssueLabel
}

func sameLabels(a, b []string) bool {
	return len(a) == len(b) && !slices.ContainsFunc(a, func(n string) bool { return !hasLabel(b, n) })
}

func hasLabel(list []string, name string) bool {
	return slices.ContainsFunc(list, func(n string) bool { return strings.EqualFold(n, name) })
}

// mergeLabels keeps what either side added and drops what either removed.
func mergeLabels(base, here, there []string) []string {
	var out []string
	for _, side := range [][]string{there, here} {
		for _, n := range side {
			if !hasLabel(out, n) && (!hasLabel(base, n) || (hasLabel(here, n) && hasLabel(there, n))) {
				out = append(out, n)
			}
		}
	}
	return out
}

func (b *board) agreedOf(there Issue) store.GitHubAgreed {
	a := store.GitHubAgreed{Title: strings.TrimSpace(readable(there.Title)), Body: readable(there.Body), State: open}
	if there.State != open && b.closes() {
		a.State = b.closed(there.Reason != notPlanned && there.Reason != "duplicate")
	}
	for _, l := range there.Labels {
		a.Labels = append(a.Labels, l.Name)
	}
	return a
}

func (b *board) agreedHere(iss protocol.Issue) store.GitHubAgreed {
	a := store.GitHubAgreed{Title: strings.TrimSpace(readable(iss.Title)), Body: readable(iss.Description), State: open}
	if c := b.category(iss.StateID); closedState(c) && b.closes() {
		a.State = b.closed(c == protocol.IssueCategoryCompleted)
	}
	for _, id := range iss.LabelIDs {
		if n := b.label(id).Name; n != "" && utf8.RuneCountInString(n) <= maxLabel && !hasLabel(a.Labels, n) {
			a.Labels = append(a.Labels, n)
		}
	}
	return a
}

func closedState(c protocol.IssueStateCategory) bool {
	return c == protocol.IssueCategoryCompleted || c == protocol.IssueCategoryCanceled
}

// closes reports whether the board tells open issues from closed ones. The user
// can remove states. Without either kind, open and closed stay as they are.
func (b *board) closes() bool {
	isClosed := func(s protocol.IssueState) bool { return closedState(s.Category) }
	return slices.ContainsFunc(b.states, isClosed) && slices.ContainsFunc(b.states, func(s protocol.IssueState) bool { return !isClosed(s) })
}

// closed returns how an issue is closed. If the board has only one way, both
// count as that.
func (b *board) closed(done bool) string {
	has := func(c protocol.IssueStateCategory) bool {
		return slices.ContainsFunc(b.states, func(s protocol.IssueState) bool { return s.Category == c })
	}
	if done && has(protocol.IssueCategoryCompleted) || !has(protocol.IssueCategoryCanceled) {
		return completed
	}
	return notPlanned
}

func (b *board) category(stateID string) protocol.IssueStateCategory {
	for _, s := range b.states {
		if s.ID == stateID {
			return s.Category
		}
	}
	return protocol.IssueCategoryUnstarted
}

// stateFor returns the state here for one on GitHub: for an open issue the
// default one, or else the first that fits. It is now if none does.
func (b *board) stateFor(state, now string) string {
	fits := map[string][]protocol.IssueStateCategory{
		open:       {protocol.IssueCategoryUnstarted, protocol.IssueCategoryBacklog, protocol.IssueCategoryStarted},
		completed:  {protocol.IssueCategoryCompleted},
		notPlanned: {protocol.IssueCategoryCanceled},
	}[state]
	for _, s := range b.states {
		if s.IsDefault && slices.Contains(fits, s.Category) {
			return s.ID
		}
	}
	for _, c := range fits {
		for _, s := range b.states {
			if s.Category == c {
				return s.ID
			}
		}
	}
	return now
}

func (b *board) label(id string) protocol.IssueLabel {
	for _, l := range b.labels {
		if l.ID == id {
			return l
		}
	}
	return protocol.IssueLabel{}
}

// labelIDs returns the labels here for names, and those that have to be made.
func (b *board) labelIDs(there []Label, names []string) (ids []string, made []protocol.IssueLabel) {
	for _, n := range names {
		at := slices.IndexFunc(b.labels, func(l protocol.IssueLabel) bool { return strings.EqualFold(l.Name, n) })
		if at >= 0 {
			ids = append(ids, b.labels[at].ID)
			continue
		}
		l := protocol.IssueLabel{ID: "lbl_" + uuid.NewString(), Name: n}
		for _, t := range there {
			if t.Name == n && t.Color != "" {
				l.Color = "#" + t.Color
			}
		}
		ids, made = append(ids, l.ID), append(made, l)
	}
	return ids, made
}
