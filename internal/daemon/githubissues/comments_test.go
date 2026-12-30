package githubissues

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/githubissues/fakegithub"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

func (r *rig) comment(issueID, author, body string) {
	r.Helper()
	if _, err := r.st.AddIssueComment(r.Context(), protocol.IssueAddCommentParams{IssueID: issueID, Author: author, Body: body}); err != nil {
		r.Fatal(err)
	}
}

// said returns the comments on an issue here, as "author: text".
func (r *rig) said(issueID string) (out []string) {
	r.Helper()
	for _, c := range r.notes(issueID) {
		out = append(out, c.Author+": "+c.Body)
	}
	return out
}

func (r *rig) commentsThere() (out []fakegithub.Comment) {
	r.gh.Do(func() {
		for _, c := range r.gh.Comments {
			out = append(out, *c)
		}
	})
	return out
}

func TestCommentsGoBothWays(t *testing.T) {
	r := newRig(t, false)
	iss := r.add("one", "")
	r.comment(iss.ID, "Captain *Red*", "Ask @bob")
	r.quiet()
	there := r.commentsThere()
	if len(there) != 1 || !strings.HasPrefix(there[0].Body, "**Captain Red** via Nova: <!-- nova-by -->\n\nAsk @\u200bbob\n\n<!-- nova-sync:") {
		t.Fatalf("on GitHub: %+v", there)
	}
	r.gh.Comment("eve", 1, "Hi @ann")
	r.gh.Comment("hub", 1, "typed on GitHub")
	r.quiet()
	want := []string{"Captain *Red*: Ask @bob", "eve (GitHub): Hi @ann", "hub (GitHub): typed on GitHub"}
	if got := r.said(iss.ID); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("here: %q", got)
	}
	// Edits there come in without what the hub added.
	r.gh.Do(func() {
		for _, c := range r.gh.Comments[:2] {
			c.Body = strings.Replace(c.Body, "@", "both @", 1)
			c.UpdatedAt = time.Now().Add(time.Minute)
		}
	})
	r.quiet()
	want[0], want[1] = "Captain *Red*: Ask both @bob", "eve (GitHub): Hi both @ann"
	if got := r.said(iss.ID); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("here after the edit: %q", got)
	}
	// Deleted there, it stays here and isn't sent again.
	r.gh.Do(func() { r.gh.Comments = nil })
	r.quiet()
	if len(r.said(iss.ID)) != 3 || len(r.commentsThere()) != 0 {
		t.Fatalf("%d here, %d there", len(r.said(iss.ID)), len(r.commentsThere()))
	}
}

func TestCommentsOnIssuesThatDontSync(t *testing.T) {
	r := newRig(t, false)
	_ = r.st.StopGitHubSync(t.Context(), r.project)
	old := r.add("old", "")
	r.gh.Add("eve", "old", "")
	r.gh.Do(func() { r.gh.Issues[0].CreatedAt = time.Now().Add(-time.Hour) })
	r.start(false)
	r.comment(old.ID, "me", "private")
	r.gh.Comment("eve", 1, "theirs")
	r.quiet()
	if len(r.commentsThere()) != 1 || len(r.said(old.ID)) != 1 || len(r.issues()) != 1 {
		t.Fatalf("there %+v, here %q", r.commentsThere(), r.said(old.ID))
	}
}

func TestOlderCommentsOfAnExistingIssue(t *testing.T) {
	r := newRig(t, true)
	r.gh.Add("eve", "one", "")
	for i := range 130 {
		r.gh.Comment("eve", 1, fmt.Sprint(i))
	}
	r.gh.Do(func() { // Long before the sync was turned on.
		for _, c := range r.gh.Comments {
			c.CreatedAt, c.UpdatedAt = c.CreatedAt.Add(-time.Hour), c.UpdatedAt.Add(-time.Hour)
		}
	})
	g := r.state()
	g.Progress.Comments.Since = g.StartedAt
	if err := r.st.SaveGitHubProgress(t.Context(), g); err != nil {
		t.Fatal(err)
	}
	r.quiet()
	got := r.said(r.issues()[0].ID)
	if len(got) != 130 || got[0] != "eve (GitHub): 0" {
		t.Fatalf("%d comments, the first is %q", len(got), got[:1])
	}
}

func TestCommentWithoutAnAnswerIsFound(t *testing.T) {
	r := newRig(t, false)
	iss := r.add("one", "")
	r.quiet()
	r.comment(iss.ID, "", "once")
	r.gh.Do(func() { r.gh.CutOff = func(q *http.Request) bool { return strings.HasSuffix(q.URL.Path, "/comments") } })
	r.sync()
	r.gh.Do(func() {
		r.gh.CutOff = nil
		_, r.gh.Comments[0].Body, _ = strings.Cut(r.gh.Comments[0].Body, "\n") // Somebody removes the author.
	})
	r.quiet()
	if len(r.commentsThere()) != 1 || len(r.said(iss.ID)) != 1 {
		t.Fatalf("%d there, here %q", len(r.commentsThere()), r.said(iss.ID))
	}
	if l, err := r.st.GitHubCommentLinks(t.Context(), 77, iss.ID); err != nil || len(l) != 1 || l[0].GitHubID == 0 {
		t.Fatalf("%+v, %v", l, err)
	}
}

// The changes on GitHub can lack a comment, or it may have lost its marker. It
// isn't sent twice.
func TestCommentWithoutAnAnswerIsNotSentTwice(t *testing.T) {
	for _, edited := range []bool{false, true} {
		t.Run(fmt.Sprint("edited ", edited), func(t *testing.T) {
			r := newRig(t, false)
			iss := r.add("one", "")
			r.comment(iss.ID, "", "before")
			r.quiet() // From now on pull asks for changes only.
			r.comment(iss.ID, "", "once")
			r.gh.Do(func() { r.gh.CutOff = func(q *http.Request) bool { return strings.HasSuffix(q.URL.Path, "/comments") } })
			r.sync()
			r.gh.Do(func() {
				r.gh.CutOff = nil
				c := r.gh.Comments[1]
				c.CreatedAt, c.UpdatedAt = c.CreatedAt.Add(-listedBy), time.Time{} // Pull doesn't see it.
				if edited {
					c.Body = "other text"
				}
			})
			list, err := r.st.GitHubCommentsToSend(t.Context(), 77)
			if err != nil || len(list) != 1 {
				t.Fatalf("%+v, %v", list, err)
			}
			l := list[0].Link
			l.TriedAt = l.TriedAt.Add(-listedBy)
			if err := r.st.SaveGitHubCommentLink(t.Context(), *l); err != nil {
				t.Fatal(err)
			}
			r.quiet()
			links, err := r.st.GitHubCommentLinks(t.Context(), 77, iss.ID)
			i := slices.IndexFunc(links, func(k store.GitHubCommentLink) bool { return k.Marker == l.Marker })
			if err != nil || len(r.commentsThere()) != 2 || i < 0 {
				t.Fatalf("%d there, links %+v, %v", len(r.commentsThere()), links, err)
			}
			if l := links[i]; edited != strings.Contains(l.Problem, "“once”") || edited != (l.GitHubID == 0) || edited != l.OnlyHere {
				t.Fatalf("link: %+v", l)
			}
		})
	}
}

// If pull sees such a comment without its marker, it isn't here twice either.
func TestCommentWithoutAnAnswerIsNotHereTwice(t *testing.T) {
	r := newRig(t, false)
	iss := r.add("one", "")
	r.quiet()
	r.comment(iss.ID, "", "once")
	r.gh.Do(func() { r.gh.CutOff = func(q *http.Request) bool { return strings.HasSuffix(q.URL.Path, "/comments") } })
	r.sync()
	r.gh.Do(func() {
		r.gh.CutOff = nil
		r.gh.Comments[0].Body = "other text"
	})
	r.sync()
	r.gh.Comment("eve", 1, "hers")
	r.sync()
	if got := r.said(iss.ID); len(got) != 2 || len(r.commentsThere()) != 2 {
		t.Fatalf("here %q, %d there", got, len(r.commentsThere()))
	}
}

func TestLostTextIsNotPublished(t *testing.T) {
	r := newRig(t, false)
	iss := r.add("one", "text")
	r.quiet()
	r.update(protocol.IssueUpdateParams{ID: iss.ID, Description: ptr("mine")})
	r.gh.Change(1, func(i *fakegithub.Issue) { i.Body = "theirs" })
	r.quiet()
	if len(r.said(iss.ID)) != 1 || len(r.commentsThere()) != 0 {
		t.Fatalf("here %q, there %+v", r.said(iss.ID), r.commentsThere())
	}
}

func TestSignature(t *testing.T) {
	t.Parallel()
	for _, author := range []string{"", "local", "Ann", "agent", "@bob **x**\n# y", "Zoë O'Neil-2"} {
		for _, body := range []string{"text", "**Ann** via Nova:\n\nquoted", "Via Nova:", "```\n@x\n```", "    code"} {
			sent := signed(author, body, testMarker)
			if got := unsigned(sent); got != body {
				t.Errorf("%q by %q came back as %q", body, author, got)
			}
			if first, _, _ := strings.Cut(sent, "\n"); strings.ContainsAny(first, "@#") {
				t.Errorf("the author's name does something: %q", first)
			}
		}
	}
}

func TestCommentsFromAnotherRepositoryStayHere(t *testing.T) {
	r := newRig(t, false)
	iss := r.add("mine", "")
	for i, marker := range []string{"", testMarker, testMarker} { // Others may have edited ours there.
		l := store.GitHubCommentLink{CommentID: fmt.Sprint("icm_", i), IssueID: iss.ID, RepoID: 5, GitHubID: int64(i + 9), Author: "eve", Marker: marker, Agreed: "theirs"}
		if i == 2 { // It has no answer yet.
			l.GitHubID, l.TriedAt = 0, time.Now()
		}
		if err := r.st.ApplyGitHubComment(t.Context(), l, "eve (GitHub)", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	r.comment(iss.ID, "", "ours")
	r.quiet()
	if there := r.commentsThere(); len(there) != 1 || unsigned(there[0].Body) != "ours" {
		t.Fatalf("on GitHub: %+v", there)
	}
}

// What GitHub surely didn't take isn't there.
func TestDefiniteFailureOfAComment(t *testing.T) {
	r := newRig(t, false)
	iss := r.add("mine", "")
	r.quiet()
	r.comment(iss.ID, "", "ours")
	r.gh.Do(func() {
		r.gh.Fail = func(q *http.Request) (int, map[string]string, string) {
			if q.Method == http.MethodPost {
				return http.StatusTooManyRequests, map[string]string{"Retry-After": "600"}, ""
			}
			return 0, nil, ""
		}
	})
	r.sync()
	list, err := r.st.GitHubCommentsToSend(t.Context(), r.link(iss.ID).RepoID)
	if err != nil || len(list) != 1 || list[0].Link == nil || !list[0].Link.TriedAt.IsZero() {
		t.Fatalf("to send: %+v, %v", list, err)
	}
}

func TestSignatureUnderAnEdit(t *testing.T) {
	t.Parallel()
	// Who removes the name there leaves a line of the text that looks like one.
	_, text, _ := strings.Cut(signed("Ann", "text\n\nVia Nova:\n\nquoted", testMarker), "\n\n")
	if got := unsigned(text); got != "text\n\nVia Nova:\n\nquoted" {
		t.Fatalf("%q", got)
	}
	if got := unsigned("On its line " + signed("Ann", "text", testMarker)); got != "On its line \n\ntext" {
		t.Fatalf("%q", got)
	}
	if got := unsigned("Added above\n\n" + signed("Ann", "text\n\nVia Nova:\n\nquoted", testMarker)); got != "Added above\n\ntext\n\nVia Nova:\n\nquoted" {
		t.Fatalf("%q", got)
	}
}
