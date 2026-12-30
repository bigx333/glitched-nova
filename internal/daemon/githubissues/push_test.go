package githubissues

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/githubissues/fakegithub"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

func (r *rig) add(title, body string, labels ...string) protocol.Issue {
	r.Helper()
	iss, err := r.st.CreateIssue(r.Context(), protocol.IssueCreateParams{ProjectID: r.project, Title: title, Description: body, LabelIDs: labels})
	if err != nil {
		r.Fatal(err)
	}
	return iss
}

func (r *rig) notes(issueID string) []protocol.IssueComment {
	r.Helper()
	list, err := r.st.ListIssueComments(r.Context(), issueID)
	if err != nil {
		r.Fatal(err)
	}
	return list
}

func (r *rig) onGitHub() []fakegithub.Issue {
	var out []fakegithub.Issue
	r.gh.Do(func() {
		for _, i := range r.gh.Issues {
			out = append(out, *i)
		}
	})
	return out
}

func TestOnlyNewIssuesSync(t *testing.T) {
	r := newRig(t, false)
	if err := r.st.StopGitHubSync(t.Context(), r.project); err != nil {
		t.Fatal(err)
	}
	r.add("old here", "")
	r.gh.Add("eve", "old there", "")
	r.gh.Do(func() { r.gh.Issues[0].CreatedAt = time.Now().Add(-time.Hour) })
	r.sync() // It is off.
	if asked, same := r.gh.Took(); len(asked)+same != 0 {
		t.Fatalf("asked GitHub while off: %v", asked)
	}
	r.start(false)
	made := r.add("new here", "Ask @bob, not `@bob`")
	r.gh.Add("eve", "new there", "Hi @ann", "Bug")
	r.gh.Do(func() {
		r.gh.Issues = append(r.gh.Issues, &fakegithub.Issue{Number: 3, Title: "a pull", State: "open", CreatedAt: r.gh.Issues[1].CreatedAt, UpdatedAt: r.gh.Issues[1].UpdatedAt, Pull: map[string]string{}})
	})
	r.gh.Change(1, func(i *fakegithub.Issue) { i.Title = "old there, changed" })
	r.quiet()

	there := r.onGitHub()
	if len(there) != 4 || there[3].Title != "new here" || !strings.HasPrefix(there[3].Body, "Ask @\u200bbob, not `@\u200bbob`\n") {
		t.Fatalf("on GitHub: %+v", there)
	}
	here := r.issues()
	if len(here) != 3 || here[2].Title != "new there" || here[2].Description != "Hi @ann" || len(here[2].LabelIDs) != 1 || here[2].CaptainID != "" {
		t.Fatalf("here: %+v", here)
	}
	if l := r.link(here[2].ID); l.Number != 2 || l.Author != "eve" || l.URL == "" {
		t.Fatalf("link: %+v", l)
	}
	if l := r.link(made.ID); l.Number != 4 {
		t.Fatalf("link: %+v", l)
	}
}

func TestExistingIssuesThatAreOpen(t *testing.T) {
	r := newRig(t, false)
	_ = r.st.StopGitHubSync(t.Context(), r.project)
	r.add("open", "")
	done, archived := r.add("done", ""), r.add("archived", "")
	r.update(protocol.IssueUpdateParams{ID: done.ID, StateID: ptr("state_done")})
	if _, err := r.st.ArchiveIssue(t.Context(), archived.ID, true); err != nil {
		t.Fatal(err)
	}
	r.gh.Add("eve", "theirs", "")
	r.gh.Add("eve", "their old", "")
	r.gh.Do(func() {
		for _, i := range r.gh.Issues {
			i.CreatedAt = i.CreatedAt.Add(-time.Hour)
		}
		r.gh.Issues[1].State = "closed"
	})
	r.start(true)
	r.quiet()
	if there := r.onGitHub(); len(there) != 3 || there[2].Title != "open" {
		t.Fatalf("on GitHub: %+v", there)
	}
	if here := r.issues(); len(here) != 4 || here[3].Title != "theirs" {
		t.Fatalf("here: %+v", here)
	}
}

func TestFieldsGoBothWays(t *testing.T) {
	r := newRig(t, false)
	label, err := r.st.UpsertIssueLabel(t.Context(), protocol.IssueLabel{Name: "ui", Color: "#112233"})
	if err != nil {
		t.Fatal(err)
	}
	iss := r.add("one", "text @bob", label.ID)
	r.quiet()
	there := r.onGitHub()[0]
	if len(there.Labels) != 1 || there.Labels[0] != (fakegithub.Label{Name: "ui", Color: "112233"}) {
		t.Fatalf("labels: %+v", there.Labels)
	}

	// Between two open states nothing is written.
	r.gh.Took()
	r.update(protocol.IssueUpdateParams{ID: iss.ID, StateID: ptr("state_in_progress"), Priority: ptr(protocol.IssuePriorityHigh)})
	r.sync()
	if asked, _ := r.gh.Took(); slices.ContainsFunc(asked, func(a string) bool { return !strings.HasPrefix(a, "GET") }) {
		t.Fatalf("GitHub was told of a state it doesn't have: %v", asked)
	}
	for state, want := range map[string][2]string{"state_canceled": {"closed", "not_planned"}, "state_done": {"closed", "completed"}, "state_backlog": {"open", ""}} {
		r.update(protocol.IssueUpdateParams{ID: iss.ID, StateID: &state})
		r.quiet()
		if i := r.onGitHub()[0]; i.State != want[0] || i.Reason != want[1] {
			t.Errorf("%s became %s %s", state, i.State, i.Reason)
		}
	}
	r.update(protocol.IssueUpdateParams{ID: iss.ID, StateID: ptr("state_in_review")})
	r.quiet()
	for _, step := range []struct{ state, reason, want string }{
		{"closed", "completed", "state_done"}, {"closed", "duplicate", "state_canceled"}, {"open", "reopened", "state_todo"},
	} {
		r.gh.Change(1, func(i *fakegithub.Issue) { i.State, i.Reason = step.state, step.reason })
		r.quiet()
		if got := r.issues()[0].StateID; got != step.want {
			t.Errorf("%s %s became %s", step.state, step.reason, got)
		}
	}

	// Title, text and labels from there, also in a text that Nova sent.
	r.gh.Change(1, func(i *fakegithub.Issue) {
		i.Title, i.Body = "two", strings.Replace(i.Body, "text", "their text for @eve and", 1)
		i.Labels = []fakegithub.Label{{Name: "UI", Color: "112233"}, {Name: "bug", Color: "ff0000"}}
	})
	r.quiet()
	got := r.issues()[0]
	if got.Title != "two" || got.Description != "their text for @eve and @bob" || len(got.LabelIDs) != 2 || got.Priority != protocol.IssuePriorityHigh {
		t.Fatalf("here: %+v", got)
	}
	r.update(protocol.IssueUpdateParams{ID: iss.ID, Title: ptr("three"), Description: ptr(""), LabelIDs: []string{}})
	r.quiet()
	if i := r.onGitHub()[0]; i.Title != "three" || readable(i.Body) != "" || len(i.Labels) != 0 {
		t.Fatalf("on GitHub: %+v", i)
	}
}

func TestBothSidesChanged(t *testing.T) {
	r := newRig(t, false)
	iss := r.add("title", "text")
	r.quiet()
	// Different fields: both stay.
	r.update(protocol.IssueUpdateParams{ID: iss.ID, Title: ptr("title from here")})
	r.gh.Change(1, func(i *fakegithub.Issue) { i.Body = "text from there" })
	r.quiet()
	if h, g := r.issues()[0], r.onGitHub()[0]; h.Title != g.Title || h.Title != "title from here" || h.Description != "text from there" || readable(g.Body) != "text from there" {
		t.Fatalf("here %q %q, there %q %q", h.Title, h.Description, g.Title, g.Body)
	}
	// The same field: GitHub's stays, and the other text is kept here only.
	r.update(protocol.IssueUpdateParams{ID: iss.ID, Description: ptr("mine, long and dear")})
	r.gh.Change(1, func(i *fakegithub.Issue) { i.Body = "theirs" })
	r.quiet()
	if h, g := r.issues()[0], r.onGitHub()[0]; h.Description != "theirs" || g.Body != "theirs" || g.Comments != 0 {
		t.Fatalf("here %q, there %q, %d comments there", h.Description, g.Body, g.Comments)
	}
	comments, err := r.st.ListIssueComments(t.Context(), iss.ID)
	if err != nil || len(comments) != 1 || !strings.Contains(comments[0].Body, "mine, long and dear") {
		t.Fatalf("the lost text: %+v, %v", comments, err)
	}
	if l, _ := r.st.GitHubCommentLinks(t.Context(), 77, iss.ID); len(l) != 1 || !l[0].OnlyHere {
		t.Fatalf("it could go out: %+v", l)
	}
	// The same change on both sides is no conflict.
	r.update(protocol.IssueUpdateParams{ID: iss.ID, Title: ptr("same")})
	r.gh.Change(1, func(i *fakegithub.Issue) { i.Title = "same" })
	r.quiet()
	if comments, _ := r.st.ListIssueComments(t.Context(), iss.ID); len(comments) != 1 {
		t.Fatalf("comments: %+v", comments)
	}
}

func TestCreateWithoutAnAnswerIsFound(t *testing.T) {
	r := newRig(t, false)
	iss := r.add("one", "text")
	r.gh.Do(func() { r.gh.CutOff = func(q *http.Request) bool { return strings.HasSuffix(q.URL.Path, "/issues") } })
	r.sync()
	if g := r.state(); g.Progress.Problem == "" || len(r.onGitHub()) != 1 {
		t.Fatalf("%+v, %d on GitHub", g.Progress, len(r.onGitHub()))
	}
	// A stranger who copies the marker doesn't take its place.
	r.gh.Add("eve", "fake", r.onGitHub()[0].Body)
	r.gh.Do(func() { r.gh.CutOff = nil })
	r.quiet()
	if there := r.onGitHub(); len(there) != 2 || r.link(iss.ID).Number != 1 || len(r.issues()) != 2 {
		t.Fatalf("%d on GitHub, %d here, link %+v", len(there), len(r.issues()), r.link(iss.ID))
	}
	if g := r.state(); g.Progress.Problem != "" {
		t.Fatalf("still a problem: %q", g.Progress.Problem)
	}

	// One that never got there is made again, but not before GitHub would list it.
	two := r.add("two", "")
	r.gh.Do(func() {
		r.gh.Fail = func(q *http.Request) (int, map[string]string, string) {
			if q.Method == http.MethodPost {
				return http.StatusBadGateway, nil, ""
			}
			return 0, nil, ""
		}
	})
	r.sync()
	r.gh.Do(func() { r.gh.Fail = nil })
	r.sync()
	if n := len(r.onGitHub()); n != 2 {
		t.Fatalf("tried again at once, %d on GitHub", n)
	}
	l := r.link(two.ID)
	l.TriedAt = l.TriedAt.Add(-listedBy)
	if err := r.st.SaveGitHubIssueLink(t.Context(), l); err != nil {
		t.Fatal(err)
	}
	r.quiet()
	if n := len(r.onGitHub()); n != 3 || r.link(two.ID).Number != 3 {
		t.Fatalf("%d on GitHub", n)
	}
}

// An issue that GitHub made without an answer may have lost its marker before
// anybody looked. It isn't made twice.
func TestCreateWithoutAnAnswerOrMarker(t *testing.T) {
	r := newRig(t, false)
	iss := r.add("one", "text")
	r.gh.Do(func() { r.gh.CutOff = func(q *http.Request) bool { return strings.HasSuffix(q.URL.Path, "/issues") } })
	r.sync()
	r.gh.Change(1, func(i *fakegithub.Issue) { i.Body = "other text" })
	r.gh.Do(func() { r.gh.CutOff = nil })
	r.sync()
	now := r.y.gh.now
	r.y.gh.now = func() time.Time { return now().Add(2 * listedBy) }
	r.quiet()
	r.update(protocol.IssueUpdateParams{ID: iss.ID, Title: ptr("changed")})
	r.quiet()
	r.gh.Change(1, func(i *fakegithub.Issue) { i.Title = "changed later" })
	r.quiet()
	if n, here := len(r.onGitHub()), len(r.issues()); n != 1 || here != 1 {
		t.Fatalf("%d on GitHub, %d here", n, here)
	}
	if l := r.link(iss.ID); l.Problem == "" {
		t.Fatalf("it doesn't say why: %+v", l)
	}
	if there, err := r.st.GitHubIssuesElsewhere(t.Context(), 5); err != nil || !there[iss.ID] {
		t.Fatalf("it could go to another repository: %v, %v", there, err)
	}
}

// One with the marker counts, also if the same login made a newer one by hand.
func TestCreateIsFoundBehindANewerIssue(t *testing.T) {
	r := newRig(t, false)
	iss := r.add("one", "text")
	r.gh.Do(func() { r.gh.CutOff = func(q *http.Request) bool { return strings.HasSuffix(q.URL.Path, "/issues") } })
	r.sync()
	r.gh.Add("hub", "by hand", "")
	l := r.link(iss.ID)
	r.gh.Do(func() {
		r.gh.CutOff = nil
		for _, i := range r.gh.Issues { // Pull doesn't see them.
			i.CreatedAt, i.UpdatedAt = i.CreatedAt.Add(-listedBy), time.Time{}
		}
	})
	l.TriedAt = l.TriedAt.Add(-listedBy)
	if err := r.st.SaveGitHubIssueLink(t.Context(), l); err != nil {
		t.Fatal(err)
	}
	g := r.state()
	g.Progress.Issues.Since = time.Now().Add(-time.Hour)
	if err := r.st.SaveGitHubProgress(t.Context(), g); err != nil {
		t.Fatal(err)
	}
	r.sync()
	if n := len(r.onGitHub()); n != 2 || r.link(iss.ID).Number != 1 {
		t.Fatalf("%d on GitHub, link %+v", n, r.link(iss.ID))
	}
}

func TestDeletingAndArchivingStayOnOneSide(t *testing.T) {
	r := newRig(t, false)
	gone, archived, stays := r.add("deleted here", ""), r.add("archived here", ""), r.add("deleted there", "text")
	r.quiet()
	if err := r.st.DeleteIssue(t.Context(), gone.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.ArchiveIssue(t.Context(), archived.ID, true); err != nil {
		t.Fatal(err)
	}
	r.gh.Change(1, func(i *fakegithub.Issue) { i.Title = "changed" })
	r.gh.Change(3, func(i *fakegithub.Issue) { i.State = "deleted" })
	r.gh.Do(func() { // GitHub doesn't list it any more.
		r.gh.Issues[2].UpdatedAt = time.Time{}
	})
	r.update(protocol.IssueUpdateParams{ID: stays.ID, Title: ptr("still here")})
	r.quiet()
	there := r.onGitHub()
	if len(there) != 3 || there[0].State != "open" || there[1].State != "open" {
		t.Fatalf("on GitHub: %+v", there)
	}
	here := r.issues()
	if len(here) != 2 || here[1].Title != "still here" {
		t.Fatalf("here: %+v", here)
	}
	if l := r.link(stays.ID); !l.Gone || l.Problem == "" {
		t.Fatalf("link: %+v", l)
	}
}

func TestPublicIsNoticedDuringALongExport(t *testing.T) {
	r := newRig(t, false)
	for i := range 3 * batch {
		r.add(fmt.Sprint(i), "")
	}
	r.y.SyncAll(t.Context())
	n := len(r.onGitHub())
	r.gh.Do(func() { r.gh.Private = false })
	r.sync()
	if got := len(r.onGitHub()); n == 0 || n > batch || got != n {
		t.Fatalf("%d went out before, %d after", n, got)
	}
}

func TestStopEndsARunThatWrites(t *testing.T) {
	r := newRig(t, false)
	r.add("one", "")
	r.add("two", "")
	writing, stopped := make(chan struct{}), make(chan struct{})
	r.y.hooks.Sleep = func(ctx context.Context, _ time.Duration) {
		if len(r.onGitHub()) == 1 {
			close(writing)
			<-ctx.Done()
		}
	}
	go func() { r.y.SyncAll(context.WithoutCancel(t.Context())); close(stopped) }()
	<-writing
	if err := r.y.Stop(t.Context(), r.project); err != nil {
		t.Fatal(err)
	}
	<-stopped
	r.sync()
	if n := len(r.onGitHub()); n != 1 || r.state().Enabled {
		t.Fatalf("%d on GitHub, %+v", n, r.state())
	}
	// Turned on again, the one that went out is known.
	r.y.hooks.Sleep = func(context.Context, time.Duration) {}
	r.start(true)
	links, err := r.st.GitHubIssueLinks(t.Context(), 77)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range links {
		if l.Number == 0 {
			l.TriedAt = l.TriedAt.Add(-listedBy)
			if err := r.st.SaveGitHubIssueLink(t.Context(), l); err != nil {
				t.Fatal(err)
			}
		}
	}
	r.quiet()
	if n := len(r.onGitHub()); n != 2 || len(r.issues()) != 2 {
		t.Fatalf("%d on GitHub, %d here", n, len(r.issues()))
	}
}

func TestIssueThatGitHubRefuses(t *testing.T) {
	r := newRig(t, false)
	one := r.add(strings.Repeat("x", 300), "")
	r.add("two", "")
	r.quiet()
	if g := r.state(); g.Progress.Problem != "" || len(r.onGitHub()) != 1 || r.link(one.ID).Problem == "" {
		t.Fatalf("%+v, link %+v", g, r.link(one.ID))
	}
	time.Sleep(time.Millisecond)
	r.update(protocol.IssueUpdateParams{ID: one.ID, Title: ptr("short")})
	r.quiet()
	if len(r.onGitHub()) != 2 || r.link(one.ID).Problem != "" {
		t.Fatalf("link %+v", r.link(one.ID))
	}
}

// A change that GitHub made without its answer getting here isn't one of theirs.
func TestChangeWithoutAnAnswer(t *testing.T) {
	r := newRig(t, false)
	iss := r.add("one", "text")
	r.quiet()
	r.gh.Do(func() { r.gh.CutOff = func(q *http.Request) bool { return q.Method == http.MethodPatch } })
	r.update(protocol.IssueUpdateParams{ID: iss.ID, Title: ptr("two"), Description: ptr("second")})
	r.sync()
	r.gh.Do(func() { r.gh.CutOff = nil })
	r.update(protocol.IssueUpdateParams{ID: iss.ID, Description: ptr("third")})
	r.quiet()
	h, g := r.issues()[0], r.onGitHub()[0]
	if h.Title != "two" || h.Description != "third" || g.Title != "two" || readable(g.Body) != "third" || len(r.notes(iss.ID)) != 0 {
		t.Fatalf("here %q %q, there %q %q, comments %+v", h.Title, h.Description, g.Title, g.Body, r.notes(iss.ID))
	}
}

func TestStopWaitsForAnAnswer(t *testing.T) {
	r := newRig(t, false)
	iss := r.add("one", "")
	asked, answer := make(chan struct{}), make(chan struct{})
	r.gh.Do(func() {
		r.gh.CutOff = func(*http.Request) bool {
			close(asked)
			<-answer
			return false
		}
	})
	go r.y.SyncAll(context.WithoutCancel(t.Context()))
	<-asked
	go func() {
		for r.state().Enabled {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(20 * time.Millisecond) // Stop cancels the run now.
		close(answer)
	}()
	if err := r.y.Stop(t.Context(), r.project); err != nil {
		t.Fatal(err)
	}
	if l := r.link(iss.ID); l.Number != 1 {
		t.Fatalf("the answer is lost: %+v", l)
	}
}

// What is changed, archived or deleted during the wait goes out as it is then.
func TestChangesDuringTheWait(t *testing.T) {
	r := newRig(t, false)
	secret, archived, deleted := r.add("secret", ""), r.add("archived", ""), r.add("deleted", "")
	first := true
	r.y.hooks.Sleep = func(ctx context.Context, _ time.Duration) {
		if !first {
			return
		}
		first = false
		time.Sleep(time.Millisecond)
		r.update(protocol.IssueUpdateParams{ID: secret.ID, Title: ptr("clean")})
		_, err := r.st.ArchiveIssue(ctx, archived.ID, true)
		if err := errors.Join(err, r.st.DeleteIssue(ctx, deleted.ID)); err != nil {
			t.Error(err)
		}
	}
	r.quiet()
	if there := r.onGitHub(); len(there) != 1 || there[0].Title != "clean" {
		t.Fatalf("on GitHub: %+v", there)
	}
}

// What GitHub surely didn't make can still go to another repository.
func TestDefiniteFailureLeavesNothingBehind(t *testing.T) {
	r := newRig(t, true)
	iss := r.add("one", "")
	r.gh.Do(func() {
		r.gh.Fail = func(q *http.Request) (int, map[string]string, string) {
			if q.Method == http.MethodPost {
				return http.StatusTooManyRequests, map[string]string{"Retry-After": "600"}, ""
			}
			return 0, nil, ""
		}
	})
	r.sync()
	if l := r.link(iss.ID); l.Marker == "" || !l.TriedAt.IsZero() {
		t.Fatalf("link: %+v", l)
	}
	if there, err := r.st.GitHubIssuesElsewhere(t.Context(), 5); err != nil || len(there) != 0 {
		t.Fatalf("it counts as published: %v, %v", there, err)
	}
}

func TestRefusedChangeIsNotTakenForAnAnswer(t *testing.T) {
	r := newRig(t, false)
	iss := r.add("one", "")
	r.quiet()
	r.gh.Do(func() {
		r.gh.Fail = func(q *http.Request) (int, map[string]string, string) {
			if q.Method == http.MethodPatch {
				return http.StatusUnprocessableEntity, nil, ""
			}
			return 0, nil, ""
		}
	})
	r.update(protocol.IssueUpdateParams{ID: iss.ID, Title: ptr("two")})
	r.sync()
	if l := r.link(iss.ID); l.Agreed.Trying != nil || l.Problem == "" {
		t.Fatalf("link: %+v", l)
	}
	r.gh.Do(func() { r.gh.Fail = nil })
	r.gh.Change(1, func(i *fakegithub.Issue) { i.Title = "two" }) // somebody else
	r.update(protocol.IssueUpdateParams{ID: iss.ID, Title: ptr("three")})
	r.quiet()
	if h, g := r.issues()[0], r.onGitHub()[0]; h.Title != "two" || g.Title != "two" || len(r.notes(iss.ID)) != 1 {
		t.Fatalf("here %q, there %q", h.Title, g.Title)
	}
}

func TestLabelsWithoutAnAnswer(t *testing.T) {
	r := newRig(t, false)
	ready, err := r.st.UpsertIssueLabel(t.Context(), protocol.IssueLabel{Name: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	iss := r.add("one", "")
	r.quiet()
	r.gh.Do(func() { r.gh.CutOff = func(q *http.Request) bool { return q.Method == http.MethodPatch } })
	r.update(protocol.IssueUpdateParams{ID: iss.ID, LabelIDs: []string{ready.ID}})
	r.sync()
	r.gh.Do(func() { r.gh.CutOff = nil })
	r.update(protocol.IssueUpdateParams{ID: iss.ID, LabelIDs: []string{}})
	r.gh.Change(1, func(i *fakegithub.Issue) { i.Labels = append(i.Labels, fakegithub.Label{Name: "urgent"}) })
	r.quiet()
	h, g := r.issues()[0], r.onGitHub()[0]
	if len(h.LabelIDs) != 1 || h.LabelIDs[0] == ready.ID || len(g.Labels) != 1 || g.Labels[0].Name != "urgent" {
		t.Fatalf("here %q, there %+v", h.LabelIDs, g.Labels)
	}
}

// A change here right after GitHub's came in must not go out as it was before.
func TestChangeWhileGitHubsComesIn(t *testing.T) {
	r := newRig(t, false)
	iss := r.add("one", "")
	r.quiet()
	r.update(protocol.IssueUpdateParams{ID: iss.ID, Description: ptr("secret")})
	// Somebody cleans it between the sync's write and its next look.
	db, err := sqlite.Open(t.Context(), r.st.DBPath(), sqlite.OpenOptions{BusyTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Execute(t.Context(), `CREATE TRIGGER clean AFTER UPDATE ON issues WHEN NEW.title = 'two' AND NEW.description = 'secret'
		BEGIN UPDATE issues SET description = 'clean', updated_at = NEW.updated_at + 1 WHERE id = NEW.id; END`); err != nil {
		t.Fatal(err)
	}
	r.gh.Do(func() {
		r.gh.Fail = func(q *http.Request) (int, map[string]string, string) {
			if q.Method == http.MethodGet && strings.HasSuffix(q.URL.Path, "/issues/1") {
				r.gh.Issues[0].Title = "two" // since the poll
			}
			return 0, nil, ""
		}
		r.gh.CutOff = func(q *http.Request) bool {
			if strings.Contains(r.gh.Issues[0].Body, "secret") {
				t.Error("the old text went out")
			}
			return false
		}
	})
	r.quiet()
	if g := r.onGitHub()[0]; g.Title != "two" || readable(g.Body) != "clean" {
		t.Fatalf("on GitHub: %+v", g)
	}
}

func TestPublicIsNoticedBeforeTheFirstWrite(t *testing.T) {
	r := newRig(t, false)
	r.sync()
	r.add("one", "")
	r.y.hooks.Sleep = func(context.Context, time.Duration) { r.gh.Do(func() { r.gh.Private = false }) }
	r.sync()
	if g := r.state(); len(r.onGitHub()) != 0 || g.Enabled || g.Progress.Problem == "" {
		t.Fatalf("%d on GitHub, %+v", len(r.onGitHub()), g)
	}
}

// Deleting a label doesn't change when the issue was updated.
func TestLabelDeletedDuringTheWait(t *testing.T) {
	r := newRig(t, false)
	label, err := r.st.UpsertIssueLabel(t.Context(), protocol.IssueLabel{Name: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	r.add("one", "", label.ID)
	r.y.hooks.Sleep = func(ctx context.Context, _ time.Duration) { _ = r.st.DeleteIssueLabel(ctx, label.ID) }
	r.quiet()
	if there := r.onGitHub(); len(there) != 1 || len(there[0].Labels) != 0 || len(r.gh.Labels) != 0 {
		t.Fatalf("on GitHub: %+v", there)
	}
}

// Turned on again for new issues only, one that was tried before doesn't go out.
func TestUnansweredFromBeforeStaysHere(t *testing.T) {
	r := newRig(t, false)
	iss := r.add("one", "")
	l := store.GitHubIssueLink{IssueID: iss.ID, RepoID: 77, Marker: testMarker, Author: "hub", TriedAt: time.Now().Add(-time.Hour)}
	if err := r.st.SaveGitHubIssueLink(t.Context(), l); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Millisecond)
	r.start(false)
	r.quiet()
	if n := len(r.onGitHub()); n != 0 {
		t.Fatalf("%d on GitHub", n)
	}
}

// The hub's login can change between a try and the next look.
func TestUnansweredByAnotherAccountIsFound(t *testing.T) {
	r := newRig(t, false)
	iss := r.add("one", "")
	r.gh.Do(func() { r.gh.CutOff = func(*http.Request) bool { return true } })
	r.sync()
	r.gh.Do(func() { r.gh.CutOff, r.gh.Account = nil, "other" })
	r.sync()
	g := r.state()
	g.Account = "other"
	if err := r.st.StartGitHubSync(t.Context(), g); err != nil {
		t.Fatal(err)
	}
	r.quiet()
	if len(r.onGitHub()) != 1 || len(r.issues()) != 1 || r.link(iss.ID).Number != 1 {
		t.Fatalf("%d there, %d here", len(r.onGitHub()), len(r.issues()))
	}
}

func TestIssuesFromAnotherRepositoryStayHere(t *testing.T) {
	r := newRig(t, true)
	for i, marker := range []string{"", testMarker, testMarker} { // Others may have edited ours there.
		l := store.GitHubIssueLink{IssueID: r.add("theirs", "").ID, RepoID: 5, Number: i + 3, Author: "eve", Marker: marker}
		if i == 2 { // It has no answer yet.
			l.Number, l.TriedAt = 0, time.Now()
		}
		if err := r.st.SaveGitHubIssueLink(t.Context(), l); err != nil {
			t.Fatal(err)
		}
	}
	r.quiet()
	if n := len(r.onGitHub()); n != 0 {
		t.Fatalf("%d on GitHub", n)
	}
}

func TestIssueShowsWhatItIsOnGitHub(t *testing.T) {
	r := newRig(t, false)
	r.add("here", "")
	r.gh.Add("eve", "there", "")
	r.quiet()
	r.add(strings.Repeat("x", 300), "")
	r.sync()
	list := r.issues()
	mine, theirs, refused := list[0].GitHub, list[1].GitHub, list[2].GitHub
	if mine.Label() != "#2" || mine.Author != "" || mine.URL != "https://github.com/o/r/issues/2" || mine.Problem != "" {
		t.Errorf("made here: %+v", mine)
	}
	if theirs.Label() != "#1" || theirs.Author != "eve" {
		t.Errorf("made there: %+v", theirs)
	}
	if refused.Label() != "" || refused.Problem == "" {
		t.Errorf("refused: %+v", refused)
	}
}
