package state

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

type labelHub struct {
	BaseBackend
	got    [][]string
	answer time.Time // when it says that it made the change
	fail   error
}

func (h *labelHub) Call(_ context.Context, _ string, params, result any) error {
	p := params.(protocol.IssueUpdateParams)
	h.got = append(h.got, p.LabelIDs)
	*result.(*protocol.Issue) = protocol.Issue{ID: p.ID, LabelIDs: p.LabelIDs, UpdatedAt: h.answer}
	return h.fail
}

// The hub gets the whole list of labels, so a second change waits for the first
// one: the two could reach it in the wrong order.
func TestLabelsChangeOneAtATime(t *testing.T) {
	hub := &labelHub{}
	st := NewAppState(hub)
	st.Issues = []protocol.Issue{{ID: "i"}}
	answers := make(chan func(), 1)
	st.asyncDispatch = func(f func()) { answers <- f }
	st.ToggleIssueLabel("i", "a")
	st.ToggleIssueLabel("i", "b")
	if got := st.Issues[0].LabelIDs; !st.IssueChanging("i", IssueLabelsField) || !slices.Equal(got, []string{"a"}) {
		t.Fatalf("labeling %v, labels %q", st.IssueChanging("i", IssueLabelsField), got)
	}
	(<-answers)()
	st.ToggleIssueLabel("i", "b")
	(<-answers)()
	if !slices.EqualFunc(hub.got, [][]string{{"a"}, {"a", "b"}}, slices.Equal) {
		t.Errorf("the hub got %q", hub.got)
	}
}

// A list that was read before a change of labels shows neither before nor after
// the answer what the change replaced, so that the next one builds on it.
func TestOlderListKeepsTheChange(t *testing.T) {
	was := time.Now()
	hub := &labelHub{answer: was.Add(time.Second)}
	st := NewAppState(hub)
	older := func() []protocol.Issue {
		return []protocol.Issue{{ID: "i", Title: "Read before", UpdatedAt: was, LabelIDs: []string{"x"}}}
	}
	st.Issues = older()
	answers := make(chan func(), 1)
	st.asyncDispatch = func(f func()) { answers <- f }
	want := func(when string, labels ...string) {
		t.Helper()
		if got := st.Issues[0].LabelIDs; !slices.Equal(got, labels) {
			t.Fatalf("%s the labels are %q, not %q", when, got, labels)
		}
	}
	st.ToggleIssueLabel("i", "a")
	st.SetIssues(older())
	want("before the answer", "x", "a")
	(<-answers)()
	st.SetIssues(older())
	want("after the answer", "x", "a")
	st.ToggleIssueLabel("i", "b")
	(<-answers)()
	want("after a second change", "x", "a", "b")

	// What the hub says after it is newer, whoever changed it.
	st.SetIssues([]protocol.Issue{{ID: "i", UpdatedAt: hub.answer.Add(time.Second), LabelIDs: []string{"z"}}})
	want("in a newer list", "z")
	st.SetIssues(older())
	want("once no change is left", "x")

	// A refusal goes back to what the last list had.
	hub.fail = errors.New("no")
	st.ToggleIssueLabel("i", "a")
	st.SetIssues([]protocol.Issue{{ID: "i", LabelIDs: []string{"y"}}})
	want("before the refusal", "x", "a")
	(<-answers)()
	want("after the refusal", "y")
}

// A tap is for the hub on screen, also when the app has another one before the
// call is made.
func TestIssueChangesGoToTheHubOnScreen(t *testing.T) {
	var talk IssueTalk
	for name, tap := range map[string]func(*AppState){
		"state":       func(s *AppState) { s.MoveIssue("i", "done") },
		"priority":    func(s *AppState) { s.SetIssuePriority("i", protocol.IssuePriorityHigh) },
		"labels":      func(s *AppState) { s.ToggleIssueLabel("i", "a") },
		"description": func(s *AppState) { s.ChangeIssue("i", func(*protocol.Issue) {}, nil, protocol.MethodIssueUpdate, nil) },
		"comment": func(s *AppState) {
			talk.Drafts("i").Comment.Set("Hello")
			talk.Post(s, "i")
		},
	} {
		hubs, s := switchingState()
		s.Issues = []protocol.Issue{{ID: "i"}}
		tap(s)
		if len(hubs.got) != 0 || len(s.issueChanges) != 0 || len(s.Toasts) != 0 {
			t.Errorf("%s: went to %q, pending %v, toasts %+v", name, hubs.got, s.issueChanges, s.Toasts)
		}
	}
}
