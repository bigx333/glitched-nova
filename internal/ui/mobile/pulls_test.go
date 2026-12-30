package mobile

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/pulls"
	"glitched-nova/internal/ui/state"
)

// phonePullHub keeps pull requests and what is done with them, as the hub does.
type phonePullHub struct {
	*mockMobileBackend
	pulls    []protocol.PullRequest
	comments []protocol.PullComment
	files    []protocol.PullDiffFile
	diffs    int   // how often it was asked for them
	done     []any // the changes it was asked for
	fail     error
}

func (h *phonePullHub) ListPulls(context.Context, protocol.PRListParams) (protocol.PRListResult, error) {
	return protocol.PRListResult{Pulls: h.pulls}, h.fail
}

func (h *phonePullHub) CreateThread(ctx context.Context, p protocol.ThreadCreateParams) (protocol.Thread, error) {
	if h.fail != nil {
		return protocol.Thread{}, h.fail
	}
	return h.mockMobileBackend.CreateThread(ctx, p)
}

func (h *phonePullHub) Call(ctx context.Context, method string, params, result any) error {
	if h.fail != nil && strings.HasPrefix(method, "pr.") {
		return h.fail
	}
	switch p := params.(type) {
	case protocol.PRGetParams:
		for _, pr := range h.pulls {
			if pr.Number == p.Number {
				switch method {
				case protocol.MethodPRGet:
					return copyJSON(pr, result)
				case protocol.MethodPRDiff:
					h.diffs++
					return copyJSON(protocol.PRDiffResult{Files: h.files}, result)
				case protocol.MethodPRChecks:
					return copyJSON(protocol.PRChecksResult{Checks: pr.Checks}, result)
				case protocol.MethodPRComments:
					return copyJSON(protocol.PRCommentsResult{Comments: h.comments}, result)
				}
			}
		}
	case protocol.PRCreateParams:
		h.done = append(h.done, p)
		made := protocol.PullRequest{ID: "acme/capy-swarm#50", Number: 50, Title: p.Title, RepoFullName: "acme/capy-swarm", State: protocol.PullStateOpen}
		h.pulls = append(h.pulls, made)
		return copyJSON(made, result)
	case protocol.PRMergeParams, protocol.PRActionParams, protocol.PRCommentParams, protocol.PRReviewParams, protocol.PRMarkViewedParams:
		h.done = append(h.done, p)
		return nil
	}
	return h.mockMobileBackend.Call(ctx, method, params, result)
}

func phonePulls(now time.Time, repo string) []protocol.PullRequest {
	checks := []protocol.PullCheck{
		{Name: "test (ubuntu-latest, race detector, every package)", Status: "completed", Conclusion: "success"},
		{Name: "lint", Status: "completed", Conclusion: "failure"},
		{Name: "android", Status: "in_progress"},
	}
	pr := func(n int, title, branch string, s protocol.PullState) protocol.PullRequest {
		return protocol.PullRequest{
			ID: fmt.Sprintf("%s#%d", repo, n), Number: n, Title: title, RepoFullName: repo, HeadBranch: branch, BaseBranch: "main",
			Author: "bigx333", State: s, Draft: s == protocol.PullStateDraft, Additions: 412, Deletions: 96, ChangedFiles: 14, UpdatedAt: now.Add(-time.Duration(n) * time.Minute),
		}
	}
	first := pr(41, "Keep the scroll position of the thread list while a Captain's crew is running on many machines", "phone-keep-the-scroll-position-of-the-thread-list", protocol.PullStateOpen)
	first.Checks, first.Mergeable, first.ReviewDecision = checks, "MERGEABLE", "REVIEW_REQUIRED"
	first.Reviewers, first.Labels = []string{"octocat", "release-captain"}, []string{"phone", "performance"}
	first.Body = "The list is measured **twice** per frame.\n\n- Measure it once\n- Keep the place when a row grows\n\n`go test ./internal/ui/mobile` passes."
	first.Reviews = []protocol.PullReview{{ID: "r1", Author: "octocat", State: "CHANGES_REQUESTED", Body: "Please cover the light theme as well."}}
	return []protocol.PullRequest{
		first,
		pr(42, "Paste an image", "paste", protocol.PullStateOpen),
		pr(43, "Rename a project", "rename", protocol.PullStateDraft),
		pr(44, "Say why a sandbox could not start", "why", protocol.PullStateMerged),
		pr(45, "Second try", "second", protocol.PullStateClosed),
	}
}

func phonePullComments(now time.Time) []protocol.PullComment {
	return []protocol.PullComment{
		{ID: "c1", Author: "octocat", Body: "Does it also hold **after a rotation**?", Path: "internal/ui/mobile/inbox_with_a_long_name_for_a_file.go", Line: 214, CreatedAt: now.Add(-3 * time.Hour)},
		{ID: "c2", Author: "bigx333", Body: "Yes, see the test.", CreatedAt: now.Add(-4 * time.Minute)},
	}
}

func phonePullFiles() []protocol.PullDiffFile {
	file := func(path string, add, del int, patch string) protocol.PullDiffFile {
		return protocol.PullDiffFile{DiffFile: protocol.DiffFile{Path: path, Status: "modified", Additions: add, Deletions: del, Patch: patch}}
	}
	out := []protocol.PullDiffFile{
		file("internal/ui/mobile/inbox_with_a_long_name_for_a_file.go", 3, 1, "@@ -210,5 +210,7 @@ func (s *Shell) renderInbox(st *state.AppState) {\n \trows := s.rows(st)\n-\tui.ScrollView().Children(func() {\n+\t// The list keeps its place while a Captain's crew is running on many machines.\n+\tscroll := s.screenScroll(st)\n+\tui.List(rows.Get, key, row).TrackScroll(scroll).Children(func() {\n \t\trenderRows(rows)\n \t})\n }\n"),
		file("README.md", 1, 0, "@@ -1 +1,2 @@\n # Nova\n+On a phone, too.\n"),
		file("logo.png", 0, 0, "diff --git a/logo.png b/logo.png\nBinary files a/logo.png and b/logo.png differ\n"),
	}
	out[1].Viewed, out[2].Binary = true, true
	return out
}

func pullsPhone(t *testing.T) (*phonePullHub, *state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	now := time.Now()
	hub := &phonePullHub{mockMobileBackend: be, pulls: phonePulls(now, "acme/capy-swarm"), comments: phonePullComments(now), files: phonePullFiles()}
	st.Backend = hub
	sh := NewShell()
	sh.MachinesFetched, sh.HubsFetched = true, true
	tt := newPhoneTester(st, sh)
	sh.openPage(pullsPage, "")
	advanceFrames(tt, 300*time.Millisecond)
	return hub, st, sh, tt
}

func TestPhonePullsListAndFilters(t *testing.T) {
	_, st, sh, tt := pullsPhone(t)
	wantTexts(t, tt, "Pull requests", "Paste an image", "1 failed")
	wantNoTexts(t, tt, "Rename a project", "Say why a sandbox could not start")
	press(t, tt, "Draft")
	wantTexts(t, tt, "Rename a project")
	wantNoTexts(t, tt, "Paste an image")
	press(t, tt, "All")
	wantTexts(t, tt, "Closed", "Second try")
	perHub(sh, newPullsUI).Search.Set("paste")
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "Paste an image")
	wantNoTexts(t, tt, "Second try")
	perHub(sh, newPullsUI).Search.Set("zebra")
	advanceFrames(tt, 300*time.Millisecond)
	press(t, tt, "Show all pull requests")
	wantTexts(t, tt, "Second try")

	// Back from one leads to the list, as does a link in a chat.
	press(t, tt, "Second try")
	wantTexts(t, tt, "#45", "Reopen PR")
	back(tt)
	wantTexts(t, tt, "Second try")
	sh.openThread(st, "th-1")
	advanceFrames(tt, 300*time.Millisecond)
	sh.MarkdownOpts.OnLink("nova://pulls")
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "Pull requests", "Second try")
}

// showInPull scrolls a pull request's screen to label.
func showInPull(t *testing.T, tt *ui.Tester, sh *Shell, label string) {
	t.Helper()
	sh.scroll.ScrollTo(0, 0)
	advanceFrames(tt, 200*time.Millisecond)
	for range 20 {
		if r, ok := tt.Find(label); ok && r.Y > 110 && r.Y+r.H < 640 {
			return
		}
		sh.scroll.ScrollTo(0, sh.scroll.Y()+150)
		advanceFrames(tt, 200*time.Millisecond)
	}
	t.Fatalf("no %q; texts=%q", label, tt.Texts())
}

// The hub is asked for what the desktop asks it for, and a merge or a close
// only after a yes.
func TestPhonePullActions(t *testing.T) {
	hub, st, sh, tt := pullsPhone(t)
	id := "acme/capy-swarm#41"
	sh.openPage(pullsPage, id)
	advanceFrames(tt, 300*time.Millisecond)
	repo := st.Projects[0].RootPath
	show := func(label string) { t.Helper(); showInPull(t, tt, sh, label) }
	last := func(want any) {
		t.Helper()
		if n := len(hub.done); n == 0 || hub.done[n-1] != want {
			t.Fatalf("the hub was asked for %+v, not %+v", hub.done, want)
		}
	}

	show("Write a review")
	press(t, tt, "Write a review")
	press(t, tt, "Request changes")
	perHub(sh, newPullsUI).Drafts(id).Review.Set("Not yet")
	tt.Frame()
	press(t, tt, "Submit review")
	last(protocol.PRReviewParams{RepoPath: repo, Number: 41, Event: "REQUEST_CHANGES", Body: "Not yet"})

	show("Write a review")
	press(t, tt, "Write a review")
	perHub(sh, newPullsUI).Drafts(id).Review.Set("Looks fine")
	tt.Frame()
	press(t, tt, "Submit review")
	last(protocol.PRReviewParams{RepoPath: repo, Number: 41, Event: "COMMENT", Body: "Looks fine"})

	// What the hub refuses stays written.
	hub.fail = errors.New("no network")
	perHub(sh, newPullsUI).Drafts(id).Comment.Set("Nice")
	tt.Frame()
	press(t, tt, "Send comment")
	if got := perHub(sh, newPullsUI).Drafts(id).Comment.Peek(); got != "Nice" || !tt.HasText("Comment failed") {
		t.Fatalf("the comment is %q; texts=%q", got, tt.Texts())
	}
	hub.fail = nil
	press(t, tt, "Send comment")
	last(protocol.PRCommentParams{RepoPath: repo, Number: 41, Body: "Nice"})

	n := len(hub.done)
	for _, no := range []string{"Close PR", "Squash & Merge"} {
		show(no)
		press(t, tt, no)
		press(t, tt, "Cancel")
	}
	if len(hub.done) != n {
		t.Fatalf("the hub was asked without a yes: %+v", hub.done[n:])
	}
	show("Squash & Merge")
	tapByLabel(t, tt, "Squash & Merge")
	advanceFrames(tt, time.Second)
	wantTexts(t, tt, "Squash and merge?")
	old := st.Modal.OnConfirm
	press(t, tt, "Merge")
	last(protocol.PRMergeParams{RepoPath: repo, Number: 41, Method: "squash"})
	if pr := pulls.Find(st, id); pr.State != protocol.PullStateMerged {
		t.Fatalf("it is %q", pr.State)
	}

	// A yes for one hub's pull request isn't one for another hub's.
	n = len(hub.done)
	projects, list := st.Projects, st.Pulls
	st.ResetForHubSwitch()
	st.Projects, st.Pulls = projects, list
	st.Connection = state.ConnConnected
	old()
	advanceFrames(tt, time.Second)
	if len(hub.done) != n {
		t.Fatalf("another hub was asked for %+v", hub.done[n:])
	}
}

// A long list of checks and comments is not built whole.
func TestPhonePullBuildsWhatShows(t *testing.T) {
	hub, st, sh, tt := pullsPhone(t)
	id := hub.pulls[0].ID
	hub.pulls[0].Checks = nil
	for i := range 500 {
		hub.pulls[0].Checks = append(hub.pulls[0].Checks, protocol.PullCheck{Name: fmt.Sprint("check ", i), Status: "completed", Conclusion: "success"})
		hub.pulls = append(hub.pulls, protocol.PullRequest{ID: fmt.Sprint("more", i), Number: 100 + i, Title: fmt.Sprint("More ", i), RepoFullName: "acme/capy-swarm", State: protocol.PullStateOpen})
	}
	built := func(prefix string) (n int) {
		for _, s := range tt.Texts() {
			if strings.HasPrefix(s, prefix) {
				n++
			}
		}
		return n
	}
	pulls.Refresh(st, tt.Now())
	advanceFrames(tt, 300*time.Millisecond)
	if n := built("More "); n == 0 || n > 40 {
		t.Errorf("%d rows of the list are built", n)
	}
	sh.openPage(pullsPage, id)
	advanceFrames(tt, 300*time.Millisecond)
	sh.scroll.ScrollTo(0, 2000)
	advanceFrames(tt, 300*time.Millisecond)
	if n := built("check "); n == 0 || n > 60 {
		t.Errorf("%d checks are built", n)
	}
}

func TestPhonePullsOfAnotherHub(t *testing.T) {
	hub, st, sh, tt := pullsPhone(t)
	sh.openPage(pullsPage, hub.pulls[0].ID)
	advanceFrames(tt, 300*time.Millisecond)
	perHub(sh, newPullsUI).Drafts("x").Comment.Set("half written")
	was := perHub(sh, newPullsUI)
	hub.pulls = nil
	st.ResetForHubSwitch()
	st.Connection = state.ConnConnected
	st.Notify()
	advanceFrames(tt, 300*time.Millisecond)
	if perHub(sh, newPullsUI) == was || len(perHub(sh, newPullsUI).Comments) != 0 {
		t.Error("another hub has the comments of the last one")
	}
	if got := perHub(sh, newPullsUI).Drafts("x").Comment.Peek(); got != "half written" {
		t.Errorf("the draft is %q", got)
	}
	if sh.Page != (PageRef{Key: pullsPage}) {
		t.Errorf("still open: %+v", sh.Page)
	}
	sh.openPage(pullsPage, "gone") // as from a link
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "This pull request isn't here")
}

func TestPhonePullFiles(t *testing.T) {
	hub, st, sh, tt := pullsPhone(t)
	id := hub.pulls[0].ID
	repo := st.Projects[0].RootPath
	long := hub.files[0].Path
	hub.fail = errors.New("no network")
	sh.openPage(pullsPage, pullPlace(id, pullFiles))
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "Couldn't load the changes", "no network")
	hub.fail = nil
	press(t, tt, "Refresh")
	wantTexts(t, tt, "Changed files", "README.md", "logo.png", "+3")

	press(t, tt, "Mark "+long+" as viewed")
	if want := (protocol.PRMarkViewedParams{PullID: id, Path: long, Viewed: true}); len(hub.done) != 1 || hub.done[0] != want {
		t.Fatalf("the hub was asked for %+v", hub.done)
	}
	if _, ok := tt.Find("Mark " + long + " as not viewed"); !ok {
		t.Error("the row doesn't show the mark")
	}

	// A file's comment is its own, and outlives a look at another file.
	press(t, tt, long+", 3 added, 1 deleted")
	wantTexts(t, tt, long)
	key := pulls.FileDraft(id, long)
	perHub(sh, newPullsUI).Drafts(key).Comment.Set("Why not both?")
	back(tt)
	press(t, tt, "README.md, 1 added, 0 deleted")
	if got := perHub(sh, newPullsUI).Drafts(pulls.FileDraft(id, "README.md")).Comment.Peek(); got != "" {
		t.Errorf("README.md has the draft %q", got)
	}
	back(tt)
	press(t, tt, long+", 3 added, 1 deleted")
	press(t, tt, "Send comment")
	if want := (protocol.PRCommentParams{RepoPath: repo, Number: 41, Body: "Why not both?", Path: long}); hub.done[len(hub.done)-1] != want {
		t.Fatalf("the hub was asked for %+v", hub.done)
	}
	if got := perHub(sh, newPullsUI).Drafts(key).Comment.Peek(); got != "" {
		t.Errorf("the sent comment is still there: %q", got)
	}
	if hub.diffs != 1 {
		t.Errorf("the diff was asked for %d times", hub.diffs)
	}
	back(tt)
	press(t, tt, "logo.png, 0 added, 0 deleted")
	wantTexts(t, tt, "No text to show")
}

func TestPhonePullGuideAndChat(t *testing.T) {
	hub, _, sh, tt := pullsPhone(t)
	id := hub.pulls[0].ID
	sh.openPage(pullsPage, pullPlace(id, pullGuide))
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "Guide", "Walkthrough Guide for #41")

	sh.openPage(pullsPage, id)
	advanceFrames(tt, 300*time.Millisecond)
	showInPull(t, tt, sh, "Chat with Nova")
	press(t, tt, "Chat with Nova")
	perHub(sh, newPullsUI).Drafts(id).Chat.Set("Is it safe?")
	tt.Frame()
	hub.fail = errors.New("no network")
	press(t, tt, "Open in Thread")
	wantTexts(t, tt, "Failed to start thread")
	if got := perHub(sh, newPullsUI).Drafts(id).Chat.Peek(); got != "Is it safe?" || perHub(sh, newPullsUI).chat.Peek() {
		t.Fatalf("the prompt is %q, the sheet %v", got, perHub(sh, newPullsUI).chat.Peek())
	}
	hub.fail = nil
	showInPull(t, tt, sh, "Chat with Nova")
	press(t, tt, "Chat with Nova")
	press(t, tt, "Open in Thread")
	if sh.ActiveThreadID == "" || perHub(sh, newPullsUI).chat.Peek() {
		t.Fatalf("thread %q, sheet %v; texts=%q", sh.ActiveThreadID, perHub(sh, newPullsUI).chat.Peek(), tt.Texts())
	}
}

// A project whose folder is gone is named, but it is no error.
func TestPhonePullsOfAMissingFolder(t *testing.T) {
	hub, st, sh, tt := pullsPhone(t)
	// As a hub before PRListResult.MissingFolder says it.
	hub.fail = protocol.NewRPCError(protocol.ErrCodeNotFound, "git config --list --show-scope -z (exit -1): chdir /srv/shop: no such file or directory", false)
	pulls.Refresh(st, time.Now())
	advanceFrames(tt, 300*time.Millisecond)
	want := "Not listed, as the project's folder is missing: " + st.Projects[0].Name
	if got := pulls.ListStateOf(st); got.Problem != "" || !strings.HasPrefix(got.Missing, want) {
		t.Fatalf("the lists are %+v", got)
	}
	if tt.HasText("Some pull requests were not refreshed") || !strings.Contains(strings.Join(tt.Texts(), "\n"), want) {
		t.Fatalf("texts=%q", tt.Texts())
	}
	if len(st.Pulls) > 0 {
		t.Fatalf("%d of its pull requests stay", len(st.Pulls))
	}
	perHub(sh, newPullsUI).Filter.Set(pulls.FilterAll)
	advanceFrames(tt, 300*time.Millisecond)
	if !tt.HasText("No pull requests") || !strings.Contains(strings.Join(tt.Texts(), "\n"), want) {
		t.Fatalf("the empty list doesn't say why; texts=%q", tt.Texts())
	}
}

// A review is written in Markdown, as a comment is.
func TestPhoneReviewIsMarkdown(t *testing.T) {
	hub, st, sh, tt := pullsPhone(t)
	hub.pulls[0].Reviews[0].Body = "Please cover the **light** theme, see [the site](https://example.com) and [Merge it](action:a1)."
	hub.pulls[0].Mergeable = "CONFLICTING"
	sh.LastThreadID = "th-1"
	st.ActiveReplyActions["th-1"] = []protocol.ReplyAction{{ID: "a1", ThreadID: "th-1", Label: "Merge the other one", Prompt: "Merge", State: "ready"}}
	st.Pulls = append([]protocol.PullRequest(nil), hub.pulls...)
	st.Touch(state.DomainData)
	sh.openPage(pullsPage, "acme/capy-swarm#41")
	advanceFrames(tt, 300*time.Millisecond)
	showInPull(t, tt, sh, "With main")
	showInPull(t, tt, sh, "octocat")
	if tt.HasText("Merge the other one") || !strings.Contains(strings.Join(tt.Texts(), "\n"), "Merge it") {
		t.Fatalf("a review has a chat's action; texts=%q", tt.Texts())
	}
	if texts := strings.Join(tt.Texts(), "\n"); strings.Contains(texts, "**light**") || !strings.Contains(texts, "light") {
		t.Fatalf("texts=%q", tt.Texts())
	}
}

func TestPhoneNewPull(t *testing.T) {
	hub, st, sh, tt := pullsPhone(t)
	st.Projects = append(st.Projects, protocol.Project{ID: "elsewhere", Name: "elsewhere"})
	st.Projects[0].DefaultBranch = "trunk"
	st.Touch(state.DomainData)
	press(t, tt, "New pull request")
	wantTexts(t, tt, "New pull request", "capy-swarm", "Create PR")
	wantNoTexts(t, tt, "elsewhere") // It has no folder.
	// The choice follows the projects.
	projects := st.Projects
	st.Projects = nil
	st.Touch(state.DomainData)
	advanceFrames(tt, 300*time.Millisecond)
	if got := perHub(sh, newPullsUI).NewProject.Peek(); got != "" {
		t.Errorf("without projects, %q is chosen", got)
	}
	st.Projects = projects
	st.Touch(state.DomainData)
	advanceFrames(tt, 300*time.Millisecond)
	press(t, tt, "Create PR")
	if len(hub.done) != 0 {
		t.Fatalf("one without a title was asked for: %+v", hub.done)
	}
	perHub(sh, newPullsUI).NewTitle.Set("Work offline")
	tt.Frame()
	hub.fail = errors.New("no commits")
	press(t, tt, "Create PR")
	wantTexts(t, tt, "Create PR failed")
	if got := perHub(sh, newPullsUI).NewTitle.Peek(); got != "Work offline" || sh.Page.ID != pullPlace("", pullNew) {
		t.Fatalf("the title is %q on %+v", got, sh.Page)
	}
	hub.fail = nil
	press(t, tt, "Create PR")
	want := protocol.PRCreateParams{RepoPath: st.Projects[0].RootPath, Title: "Work offline", HeadBranch: "HEAD", BaseBranch: "trunk"}
	if got := hub.done[len(hub.done)-1]; got != want {
		t.Fatalf("the hub was asked for %+v", got)
	}
	wantTexts(t, tt, "#50", "Work offline")
	back(tt)
	wantTexts(t, tt, "Pull requests", "Paste an image")
}
