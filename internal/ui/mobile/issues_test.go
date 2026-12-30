package mobile

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// phoneIssueHub keeps issues and their comments, as the hub does.
type phoneIssueHub struct {
	*mockMobileBackend
	issues   []protocol.Issue
	comments map[string][]protocol.IssueComment
	updates  []protocol.IssueUpdateParams
	fail     error
	keep     string // an issue it doesn't delete

	related   []protocol.IssueRelationAddParams
	unrelated []string
	onList    func() // Runs before the list is answered.
	onCreate  func() // The same for a new issue.
	onMove    func() // The same for another state.
}

func (h *phoneIssueHub) Call(ctx context.Context, method string, params, result any) error {
	if h.fail != nil && strings.HasPrefix(method, "issue.") {
		return h.fail
	}
	find := func(id string) *protocol.Issue {
		return &h.issues[slices.IndexFunc(h.issues, func(iss protocol.Issue) bool { return iss.ID == id })]
	}
	switch p := params.(type) {
	case protocol.IssueListParams:
		if h.onList != nil {
			h.onList()
		}
		return copyJSON(protocol.IssueListResult{Issues: h.issues, States: phoneIssueStates()}, result)
	case protocol.IssueMoveParams:
		if do := h.onMove; do != nil {
			h.onMove = nil
			do()
		}
		find(p.ID).StateID = p.StateID
		return nil
	case protocol.IssueUpdateParams:
		h.updates = append(h.updates, p)
		iss := find(p.ID)
		if p.Title != nil {
			iss.Title = *p.Title
		}
		if p.Description != nil {
			iss.Description = *p.Description
		}
		if p.Priority != nil {
			iss.Priority = *p.Priority
		}
		if p.LabelIDs != nil {
			iss.LabelIDs = p.LabelIDs
		}
		return copyJSON(*iss, result)
	case protocol.IssueCreateParams:
		if h.onCreate != nil {
			h.onCreate()
		}
		iss := protocol.Issue{
			ID: "new", Code: "CAP-99", Title: p.Title, Description: p.Description,
			StateID: nonEmpty(p.StateID, "todo"), Priority: p.Priority, ProjectID: p.ProjectID, Assignee: p.Assignee,
		}
		h.issues = append(h.issues, iss)
		return copyJSON(iss, result)
	case protocol.IssueAddCommentParams:
		cm := protocol.IssueComment{ID: fmt.Sprint("c", len(h.comments[p.IssueID])+1), IssueID: p.IssueID, Author: p.Author, Body: p.Body, CreatedAt: time.Now()}
		h.comments[p.IssueID] = append(h.comments[p.IssueID], cm)
		return copyJSON(cm, result)
	}
	if p, ok := params.(protocol.IssueRelationAddParams); ok {
		h.related = append(h.related, p)
		return copyJSON(protocol.IssueRelation{ID: "new-rel", IssueID: p.IssueID, TargetIssueID: p.TargetIssueID, Kind: p.Kind}, result)
	}
	if method == protocol.MethodIssueRelationDelete {
		h.unrelated = append(h.unrelated, params.(protocol.IDParams).ID)
		return nil
	}
	if method == protocol.MethodIssueDelete {
		id := params.(protocol.IDParams).ID
		if id == h.keep {
			return errors.New("it is locked")
		}
		h.issues = slices.DeleteFunc(h.issues, func(iss protocol.Issue) bool { return iss.ID == id })
		return nil
	}
	if method == protocol.MethodIssueComments {
		return copyJSON(protocol.IssueCommentsResult{Comments: h.comments[params.(protocol.IDParams).ID]}, result)
	}
	return h.mockMobileBackend.Call(ctx, method, params, result)
}

func phoneIssueStates() []protocol.IssueState {
	return []protocol.IssueState{
		{ID: "done", Name: "Done", Category: protocol.IssueCategoryCompleted, Position: 3},
		{ID: "doing", Name: "In progress", Category: protocol.IssueCategoryStarted, Position: 2},
		{ID: "todo", Name: "Todo", Category: protocol.IssueCategoryUnstarted, Position: 1, IsDefault: true},
	}
}

func phoneIssues() []protocol.Issue {
	return []protocol.Issue{
		{ID: "i1", Code: "CAP-1", Title: "Show the issues on the phone", Description: "The phone has no **Issues** page.", StateID: "doing", Priority: protocol.IssuePriorityHigh, ProjectID: "p1", LinkedThreadIDs: []string{"th-1", "th-gone"}, LinkedPRURLs: []string{"https://github.com/acme/nova/pull/12"}},
		{ID: "i2", Code: "CAP-2", Title: "Keep the draft of a comment", StateID: "todo", ProjectID: "p2"},
		{ID: "i3", Code: "CAP-3", Title: "Old and finished", StateID: "done", ProjectID: "p1"},
	}
}

// issuePhone is a narrow phone on the Issues tab.
func issuePhone(t *testing.T) (*phoneIssueHub, *state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	hub := &phoneIssueHub{mockMobileBackend: &mockMobileBackend{}, issues: phoneIssues(), comments: map[string][]protocol.IssueComment{
		"i1": {{ID: "c1", IssueID: "i1", Author: "agent", Body: "Looking into it."}},
	}}
	st := seededAppState(hub.mockMobileBackend, &mockMobileHubs{})
	st.Backend = hub
	st.Projects = []protocol.Project{{ID: "p1", Name: "Nova"}, {ID: "p2", Name: "Site"}, {ID: "p3", Name: "Unused"}}
	st.Issues, st.IssueStates = phoneIssues(), phoneIssueStates()
	sh := NewShell()
	sh.ActiveTab = TabIssues
	tt := newPhoneTester(t, st, sh)
	tt.Resize(320, 640)
	advanceFrames(tt, 100*time.Millisecond)
	return hub, st, sh, tt
}

func wantTexts(t *testing.T, tt *ui.Tester, want ...string) {
	t.Helper()
	for _, w := range want {
		if !tt.HasText(w) {
			t.Errorf("no %q; texts=%q", w, tt.Texts())
		}
	}
}

func wantNoTexts(t *testing.T, tt *ui.Tester, not ...string) {
	t.Helper()
	for _, w := range not {
		if tt.HasText(w) {
			t.Errorf("shows %q; texts=%q", w, tt.Texts())
		}
	}
}

const phoneIssueRow = "CAP-1 Show the issues on the phone, In progress, High priority"

func TestPhoneIssuesList(t *testing.T) {
	_, st, sh, tt := issuePhone(t)
	wantTexts(t, tt, "Todo", "In progress", "Done", "CAP-1 · High · Nova", "Show the issues on the phone", "CAP-2 · Site")
	wantNoTexts(t, tt, "Old and finished") // Closed issues wait for a tap.
	tapByLabel(t, tt, "Show done, 1")
	wantTexts(t, tt, "Old and finished")

	if _, ok := tt.Find("Show Unused"); ok {
		t.Error("the filter has a project without issues")
	}
	tapByLabel(t, tt, "Show Site")
	wantTexts(t, tt, "Keep the draft of a comment", "CAP-2")
	wantNoTexts(t, tt, "Show the issues on the phone", "Old and finished")

	sh.issues.search.Set("phone")
	tt.Frame()
	wantTexts(t, tt, "No issues match")
	tapByLabel(t, tt, "Show all issues")
	wantTexts(t, tt, "Show the issues on the phone", "Keep the draft of a comment")

	// It is live.
	st.Issues = append([]protocol.Issue{{ID: "i4", Code: "CAP-4", Title: "Filed by an agent", StateID: "todo"}}, st.Issues...)
	st.Issues[1].StateID = "todo"
	st.Touch(state.DomainData)
	tt.Frame()
	wantTexts(t, tt, "Filed by an agent")
	wantNoTexts(t, tt, "In progress")
}

// A list asked for by hand never undoes a live update that came meanwhile.
func TestPhoneIssuesRefresh(t *testing.T) {
	hub, st, sh, _ := issuePhone(t)
	hub.issues[0].Title = "Read anew"
	refreshIssues(st, sh.issues)
	if got := st.Issues[0].Title; got != "Read anew" {
		t.Fatalf("title = %q after a refresh", got)
	}

	// Each list has its own age: what came live stays, the rest is shown.
	for _, live := range []string{"issues", "states", "labels"} {
		hub.issues[0].Title = "Old"
		hub.onList = nil
		refreshIssues(st, sh.issues)
		st.IssueStates = phoneIssueStates()
		st.IssueStates[0].Name = "Stale"
		st.IssueLabels = []protocol.IssueLabel{{ID: "l0", Name: "Stale"}}
		hub.issues[0].Title = "Answer"
		hub.onList = func() {
			switch live {
			case "issues":
				issues := slices.Clone(st.Issues)
				issues[0].Title = "Live"
				st.SetIssues(issues)
			case "states":
				states := slices.Clone(st.IssueStates)
				states[0].Name = "Live"
				st.SetIssueStates(states)
			case "labels":
				st.SetIssueLabels([]protocol.IssueLabel{{ID: "l1", Name: "Live"}})
			}
		}
		refreshIssues(st, sh.issues)
		title, stateName, labels := "Answer", phoneIssueStates()[0].Name, 0
		switch live {
		case "issues":
			title = "Live"
		case "states":
			stateName = "Live"
		case "labels":
			labels = 1
		}
		if st.Issues[0].Title != title || st.IssueStates[0].Name != stateName || len(st.IssueLabels) != labels {
			t.Errorf("%s came live: title %q, state %q, labels %v", live, st.Issues[0].Title, st.IssueStates[0].Name, st.IssueLabels)
		}
	}
}

func TestPhoneIssuesStates(t *testing.T) {
	_, st, _, tt := issuePhone(t)
	set := func(issues []protocol.Issue, states []protocol.IssueState, conn state.ConnectionStatus) {
		st.Issues, st.IssueStates, st.Connection = issues, states, conn
		st.Touch(state.DomainData, state.DomainConnection)
		tt.Frame()
	}
	set(nil, nil, state.ConnConnected)
	wantTexts(t, tt, "Loading issues…")
	set(nil, nil, state.ConnDisconnected)
	wantTexts(t, tt, "Not connected to the hub")
	set(nil, phoneIssueStates(), state.ConnConnected) // the states came, the issues didn't
	wantTexts(t, tt, "Loading issues…")
	st.SetIssues(nil)
	set(nil, phoneIssueStates(), state.ConnConnected)
	wantTexts(t, tt, "No issues yet")
	set(phoneIssues(), phoneIssueStates(), state.ConnReconnecting)
	wantTexts(t, tt, "Not connected to the hub. This list may be out of date.", "Show the issues on the phone")

	var many []protocol.Issue
	for i := range 90 {
		many = append(many, protocol.Issue{ID: fmt.Sprint("m", i), Code: fmt.Sprint("CAP-", i), Title: fmt.Sprintf("Issue %02d", i), StateID: "todo"})
	}
	set(many, phoneIssueStates(), state.ConnConnected)
	wantTexts(t, tt, "Issue 29", "60 left")
	wantNoTexts(t, tt, "Issue 30")
}

func TestPhoneIssueScreen(t *testing.T) {
	hub, st, sh, tt := issuePhone(t)
	tapByLabel(t, tt, phoneIssueRow)
	advanceFrames(tt, 100*time.Millisecond)
	wantTexts(t, tt, "CAP-1", "High", "Nova", "nova#12", "agent", "th-gone")

	tapByLabel(t, tt, "State: In progress")
	advanceFrames(tt, 600*time.Millisecond)
	tapByLabel(t, tt, "Done")
	advanceFrames(tt, 600*time.Millisecond)
	if hub.issues[0].StateID != "done" || st.Issues[0].StateID != "done" {
		t.Errorf("the hub has %q, the app %q", hub.issues[0].StateID, st.Issues[0].StateID)
	}

	hub.fail = errors.New("the hub is read-only")
	st.MoveIssue("i1", "todo")
	tt.Frame()
	if st.Issues[0].StateID != "done" {
		t.Errorf("a refused change stays: %q", st.Issues[0].StateID)
	}
	wantTexts(t, tt, "the hub is read-only")

	// A comment that is refused stays written.
	draft := sh.issues.talk.Drafts(st, "i1").Comment
	draft.Set("Done now.")
	tt.Frame()
	tapByLabel(t, tt, "Send comment")
	if draft.Peek() != "Done now." {
		t.Errorf("the draft is %q", draft.Peek())
	}
	hub.fail = nil
	tapByLabel(t, tt, "Send comment")
	advanceFrames(tt, 100*time.Millisecond)
	if got := hub.comments["i1"]; len(got) != 2 || got[1].Body != "Done now." || draft.Peek() != "" {
		t.Errorf("the hub has %+v, the draft is %q", got, draft.Peek())
	}

	// Comments of others come as the hub tells of them.
	hub.comments["i1"] = append(hub.comments["i1"], protocol.IssueComment{ID: "c9", Author: "Sol", Body: "Thanks"})
	st.ApplyHint(protocol.HintEvent{Seq: 5, Table: protocol.TableIssueComments})
	advanceFrames(tt, 100*time.Millisecond)
	wantTexts(t, tt, "Sol")

	// A thread opens from the issue, and Back leads to the issue and the list.
	sh.openThread(st, "th-1")
	tt.Frame()
	wantNoTexts(t, tt, "nova#12")
	tapByLabel(t, tt, "Back")
	wantTexts(t, tt, "nova#12")
	tapByLabel(t, tt, "Back")
	if sh.ActiveTab != TabIssues {
		t.Errorf("Back led to tab %d", sh.ActiveTab)
	}
	wantTexts(t, tt, "Keep the draft of a comment")

	sh.issues.open.Set("i1")
	st.SetIssues(st.Issues[1:])
	st.Touch(state.DomainData)
	tt.Frame()
	wantTexts(t, tt, "This issue is gone")
}

func TestPhoneIssueForm(t *testing.T) {
	hub, st, sh, tt := issuePhone(t)
	is := sh.issues
	open := func(label string) *issueForm {
		t.Helper()
		tapByLabel(t, tt, label)
		advanceFrames(tt, 600*time.Millisecond)
		return is.forms[is.formFor.Peek()]
	}
	f := open("New issue")
	wantTexts(t, tt, "Priority High")
	tapByLabel(t, tt, "Create issue") // off: it has no title
	if len(hub.issues) != 3 {
		t.Fatal("made an issue without a title")
	}
	f.title.Set("Broken on the phone")
	f.desc.Set("Steps:\n1. Open it")
	f.project.Set("gone") // as with its machine disabled meanwhile
	tt.Frame()
	tapByLabel(t, tt, "Create issue")
	if len(hub.issues) != 3 || !is.formSheet.Peek() {
		t.Fatal("made an issue for a project that is gone")
	}
	tapByLabel(t, tt, "Project Site")
	f.priority.Set(protocol.IssuePriorityUrgent)
	f.assignee.Set(" Release Captain ")
	tt.Frame()
	hub.fail = errors.New("no room")
	tapByLabel(t, tt, "Create issue")
	wantTexts(t, tt, "Not saved. no room")
	hub.fail = nil
	tapByLabel(t, tt, "Create issue")
	advanceFrames(tt, 600*time.Millisecond)
	if got := st.Issues[0]; got.Title != "Broken on the phone" || got.ProjectID != "p2" || got.Assignee != "Release Captain" || got.Priority != protocol.IssuePriorityUrgent || got.Description != "Steps:\n1. Open it" {
		t.Errorf("made %+v", got)
	}
	if is.open.Peek() != "new" || is.formSheet.Peek() || len(is.forms) != 0 {
		t.Errorf("open %q, form %v, %d forms", is.open.Peek(), is.formSheet.Peek(), len(is.forms))
	}

	// What is half written stays, and only that is sent.
	is.open.Set("i1")
	tt.Frame()
	f = open("Edit issue")
	wantNoTexts(t, tt, "Priority High") // It has a sheet of its own, which changes it one at a time.
	f.desc.Set("Better words.")
	is.formSheet.Set(false)
	advanceFrames(tt, 600*time.Millisecond)
	st.FindIssue("i1").Description = "An agent wrote this."
	st.Touch(state.DomainData)
	f = open("Edit issue")
	if f.desc.Peek() != "Better words." {
		t.Fatalf("the draft is %q", f.desc.Peek())
	}
	wantTexts(t, tt, "This issue changed while you were editing. Saving replaces what is newer.")
	tapByLabel(t, tt, "Save issue")
	advanceFrames(tt, 600*time.Millisecond)
	if len(hub.updates) != 1 || hub.updates[0].Title != nil || hub.updates[0].Priority != nil || *hub.updates[0].Description != "Better words." {
		t.Errorf("sent %+v", hub.updates)
	}
	if got := st.FindIssue("i1").Description; got != "Better words." {
		t.Errorf("shows %q", got)
	}
}

// Another hub has other issues: nothing of the last one stays open.
func TestPhoneIssuesOfAnotherHub(t *testing.T) {
	_, st, sh, tt := issuePhone(t)
	is := sh.issues
	is.open.Set("i1")
	is.project.Set("p1")
	is.filters.state.Set("todo")
	is.filters.label.Set("bug")
	advanceFrames(tt, 100*time.Millisecond)
	sh.OpenMachines() // where one changes the hub
	tt.Frame()
	is.formSheet.Set(true)
	st.ResetForHubSwitch()
	st.Touch(state.DomainData)
	tt.Frame()
	if is.filters.on() != 0 {
		t.Error("the last hub's filters stay")
	}
	if is.open.Peek() != "" || is.project.Peek() != "" || is.formSheet.Peek() || len(is.talk.Comments) != 0 {
		t.Errorf("open %q, project %q, form %v, comments %v", is.open.Peek(), is.project.Peek(), is.formSheet.Peek(), is.talk.Comments)
	}
	for _, v := range sh.trail {
		if v.issue != "" {
			t.Errorf("back leads to issue %q of the last hub", v.issue)
		}
	}
}

// An answer from one hub leaves alone what is written for another one.
func TestPhoneIssueFormsAreOfOneHub(t *testing.T) {
	hub, st, sh, tt := issuePhone(t)
	is := sh.issues
	st.ActiveHub = state.HubProfileView{ID: "A"}
	open := func(title string) *issueForm {
		openIssueForm(st, is, "")
		f := is.forms[is.formFor.Peek()]
		if f.title.Peek() != "" {
			t.Errorf("the form for %s has %q", title, f.title.Peek())
		}
		f.title.Set(title)
		return f
	}
	open("For A")
	var onB *issueForm
	hub.onCreate = func() {
		st.ResetForHubSwitch()
		st.ActiveHub = state.HubProfileView{ID: "B"}
		st.Touch(state.DomainData)
		tt.Frame()
		onB = open("For B")
	}
	key := is.formFor.Peek()
	saveIssueForm(st, is, key, is.forms[key])
	if onB == nil || is.forms[is.formFor.Peek()] != onB || !is.formSheet.Peek() || is.open.Peek() != "" || is.forms[key] != nil {
		t.Errorf("sheet %v, open %q, forms %v", is.formSheet.Peek(), is.open.Peek(), is.forms)
	}
}

func phoneIssueLabels() []protocol.IssueLabel {
	return []protocol.IssueLabel{{ID: "bug", Name: "Bug", Color: "#e5484d"}, {ID: "ui", Name: "Interface", Color: "#3e63dd"}}
}

func TestPhoneIssueFilters(t *testing.T) {
	_, st, sh, tt := issuePhone(t)
	st.IssueLabels = phoneIssueLabels()
	st.Issues[1].LabelIDs = []string{"ui", "gone"}
	st.Touch(state.DomainData)
	tt.Frame()
	wantTexts(t, tt, "CAP-2 · Site · Interface")
	const first, second, third = "Show the issues on the phone", "Keep the draft of a comment", "Old and finished"
	pick := func(open, chip string) {
		t.Helper()
		tapByLabel(t, tt, open)
		advanceFrames(tt, 600*time.Millisecond)
		tapByLabel(t, tt, chip)
		sh.issues.filters.open.Set(false)
		advanceFrames(tt, 600*time.Millisecond)
	}
	pick("Filter issues", "Priority High")
	wantTexts(t, tt, first)
	wantNoTexts(t, tt, second)
	pick("Filter issues, 1 on", "Label Interface")
	wantTexts(t, tt, "No issues match")
	tapByLabel(t, tt, "Show all issues")
	wantTexts(t, tt, first, second)
	pick("Filter issues", "State Done") // A closed state shows its issues at once.
	wantTexts(t, tt, third)
	wantNoTexts(t, tt, first, second)
	pick("Filter issues, 1 on", "Clear filters")
	wantTexts(t, tt, first, second)

	// A label that is deleted filters nothing.
	pick("Filter issues", "Label Interface")
	wantNoTexts(t, tt, first)
	st.IssueLabels = st.IssueLabels[:1]
	st.Touch(state.DomainData)
	tt.Frame()
	wantTexts(t, tt, first, second)
}

func TestPhoneIssuePriorityAndLabels(t *testing.T) {
	hub, st, sh, tt := issuePhone(t)
	st.IssueLabels = phoneIssueLabels()
	st.Issues[0].UpdatedAt = tt.Now().Add(-3 * time.Hour)
	hub.issues[0].UpdatedAt = st.Issues[0].UpdatedAt
	sh.issues.open.Set("i1")
	advanceFrames(tt, 100*time.Millisecond)
	wantTexts(t, tt, "Updated 3h ago")
	tapByLabel(t, tt, "Priority: High")
	advanceFrames(tt, 600*time.Millisecond)
	tapByLabel(t, tt, "Low")
	advanceFrames(tt, 600*time.Millisecond)
	if got := hub.issues[0].Priority; got != protocol.IssuePriorityLow {
		t.Errorf("the hub has priority %v", got)
	}
	tapByLabel(t, tt, "Labels: None")
	advanceFrames(tt, 600*time.Millisecond)
	tapByLabel(t, tt, "Bug")
	tapByLabel(t, tt, "Interface") // The sheet stays open for several.
	tapByLabel(t, tt, "Bug")
	if got := hub.issues[0].LabelIDs; !slices.Equal(got, []string{"ui"}) {
		t.Errorf("the hub has labels %q", got)
	}
	hub.fail = errors.New("the hub is read-only")
	tapByLabel(t, tt, "Interface")
	if got := st.Issues[0].LabelIDs; !slices.Equal(got, []string{"ui"}) {
		t.Errorf("a refused change stays: %q", got)
	}
}

// A thread from an issue begins as any new thread does, with the issue as its
// text. Back leads to the issue.
func TestPhoneIssueStartsThread(t *testing.T) {
	_, st, sh, tt := issuePhone(t)
	sh.startNewThread(st)
	tt.Frame()
	want := sh.newThreadParams(st)
	sh.DraftText = "Also run the tests of CAP-1: Show the issues on the phone"
	sh.touch()
	tt.Frame()
	sh.goBack(st)
	sh.openTab(TabIssues)
	sh.issues.open.Set("i1")
	advanceFrames(tt, 100*time.Millisecond)
	const text = "CAP-1: Show the issues on the phone\n\nAlso run the tests of CAP-1: Show the issues on the phone"
	for range 2 { // The second time it is there already.
		tapByLabel(t, tt, "Start thread")
		advanceFrames(tt, 100*time.Millisecond)
		if !sh.ComposingNew || sh.DraftText != text {
			t.Fatalf("composing %v, draft %q", sh.ComposingNew, sh.DraftText)
		}
		if got := sh.newThreadParams(st); !reflect.DeepEqual(got, want) {
			t.Errorf("starts with %+v, a new thread with %+v", got, want)
		}
		sh.goBack(st)
		advanceFrames(tt, 100*time.Millisecond)
		if got := sh.issues.open.Peek(); got != "i1" {
			t.Fatalf("Back led to issue %q", got)
		}
	}
}

// The new thread is for the issue's project, on a machine that has it.
func TestPhoneIssueStartsThreadInItsProject(t *testing.T) {
	_, st, sh, tt := issuePhone(t)
	st.Hosts = append(st.Hosts, protocol.Host{ID: "box", Name: "workshop", Kind: protocol.HostKindMachine, Enabled: true})
	st.Projects = []protocol.Project{{ID: "p2", Name: "Site", RootPath: "/site"}, {ID: "p1", Name: "Nova", RootPath: "/nova"}}
	for _, host := range []string{"", "box"} {
		st.Projects[1].HostID = host
		sh.DraftHostID, sh.DraftProjectID = "", "p2"
		sh.issues.open.Set("i1")
		sh.touch()
		advanceFrames(tt, 100*time.Millisecond)
		tapByLabel(t, tt, "Start thread")
		if got := sh.newThreadParams(st); got.HostID != host || got.ProjectID != "p1" {
			t.Errorf("starts on %q in project %q, want %q and p1", got.HostID, got.ProjectID, host)
		}
		sh.goBack(st)
		advanceFrames(tt, 100*time.Millisecond)
	}
}

func TestPhoneIssuesSelected(t *testing.T) {
	hub, st, sh, tt := issuePhone(t)
	p := sh.issues.picking
	const second = "CAP-2 Keep the draft of a comment, Todo, None priority"
	change := func(rows ...string) {
		t.Helper()
		for _, r := range rows {
			tapByLabel(t, tt, r)
			advanceFrames(tt, 600*time.Millisecond)
		}
	}
	before := findRect(t, tt, phoneIssueRow)
	change("Select issues")
	if after := findRect(t, tt, phoneIssueRow); after != before {
		t.Errorf("the list moves from %v to %v", before, after)
	}
	change(phoneIssueRow)
	wantTexts(t, tt, "1 selected")
	if sh.issues.open.Peek() != "" {
		t.Fatal("a tap opened the issue")
	}
	if _, ok := tt.Find("New issue"); ok {
		t.Error("the New issue button covers the selection's bar")
	}
	change("Select all shown", "Change selected issues", "Set priority", "Urgent")
	if a, b, c := hub.issues[0].Priority, hub.issues[1].Priority, hub.issues[2].Priority; a != protocol.IssuePriorityUrgent || b != a || c == a {
		t.Errorf("priorities %v %v, and %v of an issue that isn't shown", a, b, c)
	}
	if p.on.Peek() {
		t.Error("still selecting")
	}

	// One that a filter hides stays as it is.
	st.Issues[1].Priority = protocol.IssuePriorityNone
	st.Touch(state.DomainData)
	tt.Frame()
	change("Select issues", phoneIssueRow[:len(phoneIssueRow)-len("High priority")]+"Urgent priority", second)
	sh.issues.search.Set("draft")
	tt.Frame()
	wantTexts(t, tt, "1 selected")
	change("Change selected issues", "Set status", "In progress")
	if hub.issues[1].StateID != "doing" || lastToastBody(st) != "CAP-2 moved to In progress" {
		t.Errorf("state %q, toast %q", hub.issues[1].StateID, lastToastBody(st))
	}
	sh.issues.search.Set("")
	tt.Frame()

	// One whose last change is unanswered is skipped and stays selected.
	hub.onMove = func() {
		tt.Frame()
		change("Select issues", "Select all shown", "Change selected issues", "Set status", "In progress")
	}
	st.MoveIssue("i1", "todo")
	if hub.issues[0].StateID != "todo" || !p.on.Peek() || !slices.Equal(p.ids.Peek(), []string{"i1"}) {
		t.Errorf("state %q, selecting %v %q", hub.issues[0].StateID, p.on.Peek(), p.ids.Peek())
	}
	change("Stop selecting")

	// Without a Canceled state nothing is archived, and the selection stays.
	change("Select issues", "Select all shown", "Change selected issues", "Archive")
	if !p.on.Peek() || !strings.Contains(lastToastBody(st), "no Canceled state") {
		t.Fatalf("selecting %v, toast %q", p.on.Peek(), lastToastBody(st))
	}
	hub.keep = "i1"
	change("Change selected issues", "Delete")
	if len(hub.issues) != 3 {
		t.Fatal("deleted without asking")
	}
	change("Delete")
	if len(hub.issues) != 2 || len(st.Issues) != 2 || st.FindIssue("i1") == nil || p.on.Peek() {
		t.Errorf("the hub has %d, the app %d, selecting %v", len(hub.issues), len(st.Issues), p.on.Peek())
	}
	if got := st.Toasts[len(st.Toasts)-1]; got.Title != "Not deleted: 1 of 2 issues" || got.Body != "it is locked" {
		t.Errorf("toast %+v", got)
	}

	// One that a change takes out of the filtered list while the question is
	// open isn't deleted.
	st.Issues, hub.issues, hub.keep = phoneIssues(), phoneIssues(), ""
	sh.issues.filters.state.Set("todo")
	st.Touch(state.DomainData)
	tt.Frame()
	sh.issues.picking.start("i2")
	tt.Frame()
	change("Change selected issues", "Delete")
	st.FindIssue("i2").StateID = "doing"
	st.Touch(state.DomainData)
	tt.Frame()
	change("Delete")
	if len(hub.issues) != 3 || st.Toasts[len(st.Toasts)-1].Title != "Not deleted: 1 issue" {
		t.Errorf("the hub has %d, toast %+v", len(hub.issues), st.Toasts[len(st.Toasts)-1])
	}

	sh.issues.picking.start("i1")
	st.ResetForHubSwitch()
	st.Touch(state.DomainData)
	tt.Frame()
	if p.on.Peek() || len(p.ids.Peek()) != 0 {
		t.Error("the last hub's issues stay selected")
	}
}

func lastToastBody(st *state.AppState) string {
	if len(st.Toasts) == 0 {
		return ""
	}
	return st.Toasts[len(st.Toasts)-1].Body
}

// A new issue that is saved late doesn't take the user from the issue that they
// opened since, and the sheet for a relation keeps to the issue it is for.
func TestLateNewIssueLeavesTheScreen(t *testing.T) {
	hub, st, sh, tt := issuePhone(t)
	is := sh.issues
	openIssueForm(st, is, "")
	key := is.formFor.Peek()
	is.forms[key].title.Set("Late")
	hub.onCreate = func() {
		is.formSheet.Set(false)
		is.open.Set("i1")
		is.relate.from.Set("i1")
		is.relate.open.Set(true)
		advanceFrames(tt, 600*time.Millisecond)
	}
	saveIssueForm(st, is, key, is.forms[key])
	advanceFrames(tt, 600*time.Millisecond)
	if st.FindIssue("new") == nil || is.open.Peek() != "i1" || !is.relate.open.Peek() {
		t.Fatalf("made %v, on %q, sheet %v", st.FindIssue("new") != nil, is.open.Peek(), is.relate.open.Peek())
	}
	tapByLabel(t, tt, "Keep the draft of a comment, CAP-2 · Todo")
	if len(hub.related) != 1 || hub.related[0].IssueID != "i1" {
		t.Errorf("related %+v", hub.related)
	}

	// The sheet goes with its issue.
	is.relate.open.Set(true)
	tt.Frame()
	is.open.Set("i2")
	tt.Frame()
	if is.relate.open.Peek() {
		t.Error("the sheet for i1 is open on i2")
	}
}

func TestPhoneIssueRelations(t *testing.T) {
	hub, st, sh, tt := issuePhone(t)
	st.Issues[0].Relations = []protocol.IssueRelation{
		{ID: "r1", IssueID: "i1", TargetIssueID: "i3", TargetCode: "CAP-3", TargetTitle: "Old and finished", Kind: protocol.IssueRelationBlockedBy},
	}
	tap := func(labels ...string) {
		t.Helper()
		for _, l := range labels {
			tapByLabel(t, tt, l)
			advanceFrames(tt, 600*time.Millisecond)
		}
	}
	tt.Resize(320, 1400) // The relations are below the comments.
	sh.issues.open.Set("i1")
	advanceFrames(tt, 100*time.Millisecond)
	wantTexts(t, tt, "Relations", "Blocked by · CAP-3")
	tap("Add relation", "Kind Blocks")
	if len(issueTargets(st, "i1", "")) != 2 {
		t.Error("the issue itself is offered, or another is missing")
	}
	sh.issues.relate.query.Set("draft")
	tt.Frame()
	tap("Keep the draft of a comment, CAP-2 · Todo")
	want := protocol.IssueRelationAddParams{IssueID: "i1", TargetIssueID: "i2", Kind: protocol.IssueRelationBlocks}
	if len(hub.related) != 1 || hub.related[0] != want || sh.issues.relate.open.Peek() {
		t.Fatalf("asked for %+v, sheet %v", hub.related, sh.issues.relate.open.Peek())
	}
	wantTexts(t, tt, "Blocks · CAP-2")

	hub.fail = errors.New("the hub is read-only")
	tap("Remove relation to CAP-3")
	wantTexts(t, tt, "Blocked by · CAP-3", "the hub is read-only")
	hub.fail = nil
	tap("Remove relation to CAP-3")
	wantNoTexts(t, tt, "Blocked by · CAP-3")
	if !slices.Equal(hub.unrelated, []string{"r1"}) {
		t.Errorf("removed %q", hub.unrelated)
	}

	// A relation leads to the other issue, and Back to this one.
	tap("Keep the draft of a comment, Blocks · CAP-2")
	if got := sh.issues.open.Peek(); got != "i2" {
		t.Fatalf("opened %q", got)
	}
	tap("Back")
	if got := sh.issues.open.Peek(); got != "i1" {
		t.Errorf("Back led to %q", got)
	}
}

// A list that failed says so, and can be read again from there.
func TestPhoneIssuesThatCouldNotBeRead(t *testing.T) {
	hub, st, _, tt := issuePhone(t)
	st.Issues = nil
	st.IssuesFailed(errors.New("the database is locked"))
	hub.fail = protocol.NewRPCError(protocol.ErrCodeNotFound, `unknown RPC method "issue.list"`, false)
	st.Touch(state.DomainData)
	tt.Frame()
	wantTexts(t, tt, "Couldn't load the issues", "the database is locked")
	wantNoTexts(t, tt, "Loading issues…", "No issues yet")
	tapByLabel(t, tt, "Try again")
	tt.Frame()
	const old = "The Nova on the hub is too old to list issues. Update it, then try again."
	wantTexts(t, tt, "Couldn't load the issues", old)
	if len(st.Toasts) != 0 {
		t.Errorf("toasts besides the page: %+v", st.Toasts)
	}

	hub.fail = nil
	// An answer from before an issue was filed doesn't take it away: the list,
	// which is still to come, is read again.
	filed := protocol.Issue{ID: "filed", Title: "Filed meanwhile", StateID: "todo"}
	hub.onList = func() {
		st.ShowIssue(filed)
		hub.onList = func() {
			if st.FindIssue(filed.ID) == nil {
				t.Error("the older answer took the new issue away")
			}
			hub.issues = append(hub.issues, filed)
		}
	}
	tapByLabel(t, tt, "Try again")
	tt.Frame()
	wantTexts(t, tt, phoneIssues()[0].Title, filed.Title)
	if !st.IssuesListed() {
		t.Error("no list after the second read")
	}

	hub.onList, hub.fail = nil, errors.New("the database is locked")
	refreshIssues(st, newIssuesUI())
	tt.Frame()
	wantTexts(t, tt, phoneIssues()[0].Title, "Issues not refreshed")
}

// A refresh whose answer comes after another was shown changes nothing, also if
// that one was empty.
func TestPhoneLateRefreshBringsNoIssueBack(t *testing.T) {
	hub, st, sh, _ := issuePhone(t)
	st.SetIssues(nil)
	late := hub.issues
	hub.onList = func() { // while the first waits for its answer
		hub.onList, hub.issues = nil, nil
		refreshIssues(st, sh.issues)
		hub.issues = late
	}
	refreshIssues(st, sh.issues)
	if len(st.Issues) != 0 {
		t.Errorf("a late answer brought %d issues back", len(st.Issues))
	}
}

// A hub where something changes during every read is asked twice, not forever.
func TestPhoneIssuesOfABusyHubEndTheRefresh(t *testing.T) {
	hub, st, _, tt := issuePhone(t)
	st.Issues, st.DirtyTables = nil, map[string]int64{}
	reads, ended := 0, 0
	hub.onList = func() {
		if reads++; reads < 10 {
			st.DirtyTables[protocol.TableIssues]++
		}
	}
	readIssues(st, func() { ended++ })
	tt.Frame()
	if reads != 2 || ended != 1 {
		t.Errorf("%d reads, ended %d times", reads, ended)
	}
	wantTexts(t, tt, "Couldn't load the issues", "Try again")
}
