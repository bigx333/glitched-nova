package githubissues

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/githubissues/fakegithub"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/store"
)

func testClient(gh *fakegithub.Server) *Client {
	return NewClient(gh, WithAPI(gh.URL), WithClock(gh.Now))
}

func problemOf(t *testing.T, err error) *Error {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("%v (%T) isn't an *Error", err, err)
	}
	for _, secret := range []string{fakegithub.Token, "http://", "127.0.0.1", "SECRET"} {
		if strings.Contains(e.Message, secret) {
			t.Errorf("%q shows %q", e.Message, secret)
		}
	}
	return e
}

// readAll follows a cursor to the end of what there is now.
func readAll(t *testing.T, c *Client, at store.GitHubCursor) ([]int, store.GitHubCursor) {
	t.Helper()
	var got []int
	for {
		list, next, more, err := c.Issues(t.Context(), "o/r", at)
		if err != nil {
			t.Fatal(err)
		}
		for _, i := range list {
			got = append(got, i.Number)
		}
		if at = next; !more {
			return got, at
		}
	}
}

func TestPollingIsFreeWhenNothingChanges(t *testing.T) {
	t.Parallel()
	gh := fakegithub.New(t)
	c := testClient(gh)
	for range pageSize { // A full page is no reason to ask for another.
		gh.Add("eve", "one", "")
	}
	_, at := readAll(t, c, store.GitHubCursor{})
	gh.Pass(2 * readAgain)
	_, tag, changed, err := c.Repo(t.Context(), "o/r", "")
	if err != nil || !changed {
		t.Fatal(changed, err)
	}
	for range 2 { // These read the last minute again.
		_, at = readAll(t, c, at)
	}
	gh.Took()
	for range 3 {
		var got []int
		if got, at = readAll(t, c, at); len(got) != 0 {
			t.Fatalf("got %v again", got)
		}
		if _, _, changed, err := c.Repo(t.Context(), "o/r", tag); err != nil || changed {
			t.Fatal(changed, err)
		}
	}
	if asked, same := gh.Took(); len(asked) != 0 || same != 6 {
		t.Fatalf("these counted against the limit: %v, free: %d", asked, same)
	}
	gh.Change(1, func(i *fakegithub.Issue) { i.Title = "two" })
	if got, _ := readAll(t, c, at); !slices.Contains(got, 1) {
		t.Fatalf("missed a change: %v", got)
	}
}

func TestNoIssueIsMissedOverPages(t *testing.T) {
	t.Parallel()
	gh := fakegithub.New(t)
	c := testClient(gh)
	for i := range 250 {
		gh.Add("eve", fmt.Sprint(i), "")
	}
	old := gh.Now().Add(-time.Hour)
	gh.Do(func() { // All at the same second, as after an import, and one before.
		for _, i := range gh.Issues {
			i.UpdatedAt = old
		}
		gh.Issues[4].UpdatedAt = old.Add(-time.Hour)
	})
	seen := map[int]string{}
	at := store.GitHubCursor{Since: old}
	for round := range 2 {
		for page, more := 0, true; more; page++ {
			list, next, again, err := c.Issues(t.Context(), "o/r", at)
			if err != nil {
				t.Fatal(err)
			}
			for _, i := range list {
				seen[i.Number] = i.Title
			}
			if round == 0 && page < 2 { // Changes to pages that were read.
				gh.Change(1, func(i *fakegithub.Issue) { i.Title = fmt.Sprint("changed ", page) })
				gh.Change(5, func(i *fakegithub.Issue) { i.Title = "joined" })
			}
			at, more = next, again
		}
	}
	if len(seen) != 250 || seen[1] != "changed 1" || seen[5] != "joined" {
		t.Fatalf("saw %d, #1 is %q, #5 is %q", len(seen), seen[1], seen[5])
	}
}

func TestNoCommentIsMissedOverPages(t *testing.T) {
	t.Parallel()
	gh := fakegithub.New(t)
	c := testClient(gh)
	gh.Add("eve", "one", "")
	for i := range 250 {
		gh.Comment("eve", 1, fmt.Sprint(i))
	}
	seen := map[int64]bool{}
	for at, more := (store.GitHubCursor{}), true; more; {
		list, next, again, err := c.Comments(t.Context(), "o/r", at)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range list {
			seen[m.ID] = true
		}
		if at, more = next, again; more { // One that was read is deleted.
			gh.Do(func() {
				gh.Comments = slices.DeleteFunc(gh.Comments, func(m *fakegithub.Comment) bool { return m.ID == list[0].ID })
			})
		}
	}
	if len(seen) != 250 {
		t.Fatalf("saw %d of 250", len(seen))
	}
}

func TestRepoThatWasRenamed(t *testing.T) {
	t.Parallel()
	gh := fakegithub.New(t)
	c := testClient(gh)
	gh.Do(func() { gh.OldNames, gh.Name = []string{"o/r"}, "o/new" })
	r, _, _, err := c.Repo(t.Context(), "o/r", "")
	if err != nil || r.ID != 77 || r.Name != "o/new" || !r.Can.Push {
		t.Fatalf("%+v, %v", r, err)
	}
	gh.Do(func() {
		gh.Fail = func(*http.Request) (int, map[string]string, string) {
			return http.StatusMovedPermanently, map[string]string{"Location": "https://evil.example/x"}, ""
		}
	})
	if _, _, _, err := c.Repo(t.Context(), "o/r", ""); problemOf(t, err).Problem != Moved {
		t.Fatalf("followed it elsewhere: %v", err)
	}
	gh.Do(func() { gh.Fail = nil })
	// A write must not turn into something else on the way.
	title := "x"
	_, err = c.CreateIssue(t.Context(), "o/r", Edit{Title: &title})
	if e := problemOf(t, err); e.Problem != Moved || e.Unsure {
		t.Fatalf("%+v", e)
	}
}

func TestProblemsInPlainWords(t *testing.T) {
	t.Parallel()
	title := "x"
	for name, tc := range map[string]struct {
		status int
		header map[string]string
		body   string
		want   Problem
		unsure bool
	}{
		"signed out": {401, nil, `{"message":"SECRET"}`, NoLogin, false},
		"forbidden":  {403, nil, `{"message":"SECRET"}`, NoAccess, false},
		"not found":  {404, nil, `{"message":"Not Found"}`, NoAccess, false},
		"issues off": {410, nil, `{"message":"Issues are disabled for this repo"}`, IssuesOff, false},
		"deleted":    {410, nil, `{"message":"This issue was deleted"}`, Gone, false},
		"refused":    {422, nil, `{"message":"SECRET"}`, Refused, false},
		"broken":     {502, nil, `<html>SECRET`, Unreachable, true},
		"used up":    {403, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Limit": "5000", "X-RateLimit-Reset": "4102444800"}, ``, RateLimited, false},
		"too fast":   {403, nil, `{"message":"You have exceeded a secondary rate limit"}`, RateLimited, false},
		"wait":       {429, map[string]string{"Retry-After": "30"}, ``, RateLimited, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			gh := fakegithub.New(t)
			gh.Do(func() {
				gh.Fail = func(*http.Request) (int, map[string]string, string) { return tc.status, tc.header, tc.body }
			})
			_, err := testClient(gh).CreateIssue(t.Context(), "o/r", Edit{Title: &title})
			e := problemOf(t, err)
			if e.Problem != tc.want || e.Unsure != tc.unsure || e.Message == "" {
				t.Fatalf("%+v, want %s", e, tc.want)
			}
			if tc.want == RateLimited && !e.RetryAt.After(gh.Now()) {
				t.Fatalf("no time to go on: %+v", e)
			}
		})
	}
}

func TestCutOffWriteIsUnsure(t *testing.T) {
	t.Parallel()
	gh := fakegithub.New(t)
	gh.Do(func() { gh.CutOff = func(*http.Request) bool { return true } })
	title := "x"
	_, err := testClient(gh).CreateIssue(t.Context(), "o/r", Edit{Title: &title})
	if e := problemOf(t, err); e.Problem != Unreachable || !e.Unsure {
		t.Fatalf("%+v", e)
	}
	gh.Do(func() {
		if len(gh.Issues) != 1 {
			t.Errorf("GitHub has %d issues", len(gh.Issues))
		}
	})
}

func TestStopsBeforeTheLimitIsUsedUp(t *testing.T) {
	t.Parallel()
	gh := fakegithub.New(t)
	c := testClient(gh)
	gh.Do(func() { gh.Left = 400 }) // below a tenth of 5000
	if _, _, _, err := c.Repo(t.Context(), "o/r", ""); err != nil {
		t.Fatalf("the answer itself is good: %v", err)
	}
	gh.Took()
	_, _, _, err := c.Repo(t.Context(), "o/r", "")
	if e := problemOf(t, err); e.Problem != RateLimited {
		t.Fatalf("%+v", e)
	}
	if asked, _ := gh.Took(); len(asked) != 0 {
		t.Fatalf("asked nevertheless: %v", asked)
	}
	gh.Pass(time.Hour + time.Minute)
	gh.Do(func() { gh.Left = 5000 })
	if _, _, _, err := c.Repo(t.Context(), "o/r", ""); err != nil {
		t.Fatalf("after the reset: %v", err)
	}
}

func TestLogin(t *testing.T) {
	t.Parallel()
	gh := fakegithub.New(t)
	c := testClient(gh)
	gh.Do(func() { gh.Login = &git.GitHubLoginError{Message: "Not signed in.", Fix: "Sign in."} })
	_, err := c.Account(t.Context())
	if e := problemOf(t, err); e.Problem != NoLogin || e.Message != "Not signed in. Sign in." {
		t.Fatalf("%+v", e)
	}
	gh.Do(func() { gh.Login = errors.New("exec: SECRET") })
	_, err = c.Account(t.Context())
	problemOf(t, err)
	defer func() {
		_, _, _, err := c.As("me").Repo(t.Context(), "o/r", "")
		if e := problemOf(t, err); e.Problem != NoLogin {
			t.Errorf("used another account: %+v", e)
		}
	}()
	for _, name := range []string{"me", "other"} { // A new login counts at once.
		gh.Do(func() { gh.Login, gh.Account = nil, name })
		if got, err := c.Account(t.Context()); err != nil || got != name {
			t.Fatalf("%q, %v", got, err)
		}
	}
}

func TestCommentsAndLabels(t *testing.T) {
	t.Parallel()
	gh := fakegithub.New(t)
	c, ctx := testClient(gh), t.Context()
	gh.Add("eve", "one", "")
	if err := c.CreateLabel(ctx, "o/r", Label{"bug", "ff0000"}); err != nil {
		t.Fatal(err)
	}
	if err := c.CreateLabel(ctx, "o/r", Label{"Bug", "00ff00"}); err != nil {
		t.Fatalf("a label that is there: %v", err)
	}
	if e := problemOf(t, c.CreateLabel(ctx, "o/r", Label{"new", "red"})); e.Problem != Refused {
		t.Fatalf("a color that GitHub doesn't know: %+v", e)
	}
	closed, why := "closed", "not_planned"
	i, err := c.EditIssue(ctx, "o/r", 1, Edit{State: &closed, Reason: &why, Labels: []string{"bug"}})
	if err != nil || i.State != closed || i.Reason != why || len(i.Labels) != 1 || i.Labels[0].Color != "ff0000" || i.Title != "one" {
		t.Fatalf("%+v, %v", i, err)
	}
	if i, err = c.EditIssue(ctx, "o/r", 1, Edit{Labels: []string{}}); err != nil || len(i.Labels) != 0 {
		t.Fatalf("labels stay: %+v, %v", i, err)
	}
	made, err := c.CreateComment(ctx, "o/r", 1, "hello")
	if err != nil || made.Issue() != 1 || made.User.Login != "hub" {
		t.Fatalf("%+v, %v", made, err)
	}
	list, more, err := c.IssueComments(ctx, "o/r", 1, 1)
	if err != nil || more || len(list) != 1 || list[0].Body != "hello" {
		t.Fatalf("%+v, %v, %v", list, more, err)
	}
	all, _, _, err := c.Comments(ctx, "o/r", store.GitHubCursor{})
	if err != nil || len(all) != 1 || all[0].ID != made.ID {
		t.Fatalf("%+v, %v", all, err)
	}
}
