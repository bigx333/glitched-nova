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
	want("in an older list after a newer one", "z")

	// A refusal goes back to the newest that the hub said, not to a list that
	// came later but was read before.
	hub.fail = errors.New("no")
	st.ToggleIssueLabel("i", "a")
	st.SetIssues(older())
	want("before the refusal", "z", "a")
	(<-answers)()
	want("after the refusal", "z")
}

// What another client changed between a change and its answer stays, so that
// the next change doesn't remove it on the hub.
func TestAnswerKeepsNewerList(t *testing.T) {
	was := time.Now()
	hub := &labelHub{answer: was.Add(time.Second)}
	st := NewAppState(hub)
	st.Issues = []protocol.Issue{{ID: "i", UpdatedAt: was}}
	answers := make(chan func(), 1)
	st.asyncDispatch = func(f func()) { answers <- f }
	st.ToggleIssueLabel("i", "a")
	st.SetIssues([]protocol.Issue{{ID: "i", UpdatedAt: was.Add(2 * time.Second), LabelIDs: []string{"a", "theirs"}, Priority: protocol.IssuePriorityLow}})
	(<-answers)()
	if got := st.Issues[0]; !slices.Equal(got.LabelIDs, []string{"a", "theirs"}) || got.Priority != protocol.IssuePriorityLow {
		t.Fatalf("after the answer: %+v", got)
	}
	st.ToggleIssueLabel("i", "b")
	(<-answers)()
	if got := hub.got[1]; !slices.Equal(got, []string{"a", "theirs", "b"}) {
		t.Errorf("the hub got %q", got)
	}
}

// Issues whose last change is unanswered are skipped, returned and counted.
func TestSeveralIssuesSkipUnanswered(t *testing.T) {
	st := NewAppState(BaseBackend{})
	st.IssueStates = []protocol.IssueState{{ID: "done", Name: "Done"}, {ID: "no", Name: "Canceled", Category: protocol.IssueCategoryCanceled}}
	st.Issues = []protocol.Issue{{ID: "i"}, {ID: "j"}, {ID: "k", StateID: "no", Priority: protocol.IssuePriorityHigh}}
	st.asyncDispatch = func(func()) {} // no answer
	st.MoveIssue("i", "done")
	st.SetIssuePriority("i", protocol.IssuePriorityLow)
	// That it already looks done doesn't mean that the hub has done it.
	if skipped := st.MoveIssues([]string{"i"}, "done"); !slices.Equal(skipped, []string{"i"}) || len(st.Toasts) != 1 {
		t.Errorf("the same change again: skipped %q, toasts %+v", skipped, st.Toasts)
	}
	all := []string{"i", "j", "k"}
	for name, change := range map[string]func([]string) []string{
		"Archived issues":  st.ArchiveIssues,
		"Priority updated": func(ids []string) []string { return st.SetIssuesPriority(ids, protocol.IssuePriorityHigh) },
	} {
		st.Toasts = nil
		if skipped := change(all); !slices.Equal(skipped, []string{"i"}) {
			t.Errorf("%s: skipped %q", name, skipped)
		}
		if n := len(st.Toasts); n != 2 || st.Toasts[0].Title != "Not changed: 1 issue" || st.Toasts[1].Title != name {
			t.Errorf("%s: toasts %+v", name, st.Toasts)
		}
	}
}

// A comment that is on its way to a hub can't be sent to it again after a look
// at another one.
func TestCommentIsPostedOnceAcrossHubs(t *testing.T) {
	st := NewAppState(BaseBackend{})
	var talk IssueTalk
	show := func(hub string) {
		st.ResetForHubSwitch()
		st.ActiveHub = HubProfileView{ID: hub}
		talk = talk.OnlyDrafts()
	}
	answers := make(chan func(), 2)
	st.asyncDispatch = func(f func()) { answers <- f }
	show("A")
	talk.Drafts(st, "i").Comment.Set("Hello")
	talk.Post(st, "i")
	show("B")
	if talk.Posting(st, "i") {
		t.Error("B waits for the answer of A")
	}
	show("A")
	talk.Post(st, "i")
	if !talk.Posting(st, "i") {
		t.Fatal("back on A it isn't posting any more")
	}
	(<-answers)()
	select {
	case <-answers:
		t.Error("posted twice")
	case <-time.After(50 * time.Millisecond):
	}
	if talk.Posting(st, "i") {
		t.Error("still posting after the answer")
	}
}

// A comment that one hub took doesn't empty what is written for another one
// about the same issue.
func TestIssueDraftsAreOfOneHub(t *testing.T) {
	st := NewAppState(BaseBackend{})
	st.ActiveHub = HubProfileView{ID: "A"}
	var talk IssueTalk
	answers := make(chan func(), 1)
	st.asyncDispatch = func(f func()) { answers <- f }
	onA := talk.Drafts(st, "i").Comment
	onA.Set("Same words")
	talk.Post(st, "i")
	st.ResetForHubSwitch()
	st.ActiveHub = HubProfileView{ID: "B"}
	onB := talk.Drafts(st, "i").Comment
	if onB.Peek() != "" {
		t.Fatalf("B shows %q", onB.Peek())
	}
	onB.Set("Same words")
	(<-answers)()
	if onB.Peek() != "Same words" {
		t.Error("the answer from A emptied the draft for B")
	}
}

// A change that is on its way to a hub is still unanswered after a look at
// another hub: a second one could overtake it.
func TestUnansweredChangeOutlivesAHubSwitch(t *testing.T) {
	hub := &labelHub{answer: time.Now()}
	st := NewAppState(hub)
	answers := make(chan func(), 1)
	st.asyncDispatch = func(f func()) { answers <- f }
	show := func(id string) {
		st.ResetForHubSwitch()
		st.ActiveHub = HubProfileView{ID: id}
		st.SetIssues([]protocol.Issue{{ID: "i"}}) // Both have it.
	}
	labels := func(when string, want ...string) {
		t.Helper()
		if got := st.Issues[0].LabelIDs; !slices.Equal(got, want) {
			t.Errorf("%s the labels are %q, not %q", when, got, want)
		}
	}
	show("A")
	st.ToggleIssueLabel("i", "a")
	show("B")
	labels("on B")
	if st.IssueChanging("i", IssueLabelsField) {
		t.Error("B waits for the answer of A")
	}
	show("A")
	labels("back on A", "a")
	if st.ToggleIssueLabel("i", "b") {
		t.Fatal("a second change went out before the answer to the first")
	}
	(<-answers)()
	labels("after the answer", "a")
	if !st.ToggleIssueLabel("i", "b") {
		t.Fatal("still waiting after the answer")
	}

	// An answer that comes while another hub is on screen changes nothing there.
	show("B")
	(<-answers)()
	labels("on B after an answer from A")
	if len(st.issueEdits) != 0 {
		t.Errorf("kept %v", st.issueEdits)
	}
}

// What the hub refuses isn't taken back after a look at another hub: the same
// text may have been saved since.
func TestRefusedDescriptionAfterAHubSwitch(t *testing.T) {
	st := NewAppState(&labelHub{fail: errors.New("no")})
	answers := make(chan func(), 1)
	st.asyncDispatch = func(f func()) { answers <- f }
	show := func(hub, desc string) {
		st.ResetForHubSwitch()
		st.ActiveHub = HubProfileView{ID: hub}
		st.SetIssues([]protocol.Issue{{ID: "i", Description: desc}})
	}
	show("A", "old")
	undone := false
	st.ChangeIssue("i", func(cur *protocol.Issue) { cur.Description = "new" }, func(cur *protocol.Issue, _, was protocol.Issue) {
		undone, cur.Description = true, was.Description
	}, protocol.MethodIssueUpdate, protocol.IssueUpdateParams{ID: "i"})
	show("B", "")
	show("A", "new")
	(<-answers)()
	if undone || st.Issues[0].Description != "new" {
		t.Errorf("undone %v, the description is %q", undone, st.Issues[0].Description)
	}
}

// A relation that is on its way to a hub can't be sent to it again after a look
// at another one.
func TestRelationIsAddedOnceAcrossHubs(t *testing.T) {
	st := NewAppState(BaseBackend{})
	answers := make(chan func(), 2)
	st.asyncDispatch = func(f func()) { answers <- f }
	show := func(hub string) {
		st.ResetForHubSwitch()
		st.ActiveHub = HubProfileView{ID: hub}
	}
	show("A")
	add := func() { st.AddIssueRelation("i", "j", protocol.IssueRelationBlocks, func() {}) }
	add()
	show("B")
	if st.AddingIssueRelation("i")() {
		t.Error("B waits for the answer of A")
	}
	show("A")
	add()
	if !st.AddingIssueRelation("i")() {
		t.Fatal("back on A it isn't on its way any more")
	}
	(<-answers)()
	select {
	case <-answers:
		t.Error("sent twice")
	case <-time.After(50 * time.Millisecond):
	}
	if st.AddingIssueRelation("i")() {
		t.Error("still on its way after the answer")
	}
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
			talk.Drafts(s, "i").Comment.Set("Hello")
			talk.Post(s, "i")
		},
	} {
		hubs, s := switchingState()
		s.Issues = []protocol.Issue{{ID: "i"}}
		tap(s)
		if len(hubs.got) != 0 || len(s.issueEdits) != 0 || len(s.Toasts) != 0 {
			t.Errorf("%s: went to %q, pending %v, toasts %+v", name, hubs.got, s.issueEdits, s.Toasts)
		}
	}
}
