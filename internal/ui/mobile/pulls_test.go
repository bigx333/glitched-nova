package mobile

import (
	"context"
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
	fail     error
}

func (h *phonePullHub) ListPulls(context.Context, protocol.PRListParams) (protocol.PRListResult, error) {
	return protocol.PRListResult{Pulls: h.pulls}, h.fail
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
				case protocol.MethodPRChecks:
					return copyJSON(protocol.PRChecksResult{Checks: pr.Checks}, result)
				case protocol.MethodPRComments:
					return copyJSON(protocol.PRCommentsResult{Comments: h.comments}, result)
				}
			}
		}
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

func pullsPhone(t *testing.T) (*phonePullHub, *state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	now := time.Now()
	hub := &phonePullHub{mockMobileBackend: be, pulls: phonePulls(now, "acme/capy-swarm"), comments: phonePullComments(now)}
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
	wantTexts(t, tt, "#45", "CI checks")
	back(tt)
	wantTexts(t, tt, "Second try")
	sh.openThread(st, "th-1")
	advanceFrames(tt, 300*time.Millisecond)
	sh.MarkdownOpts.OnLink("nova://pulls")
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "Pull requests", "Second try")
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
