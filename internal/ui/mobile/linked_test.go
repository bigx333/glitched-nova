package mobile

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// linkedPhone is a phone in a chat whose branch has an open and a merged pull
// request, and an issue.
func linkedPhone(t *testing.T) (*phonePullHub, *state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	hub, st, sh, tt := pullsPhone(t)
	hub.pulls[1].HeadBranch, hub.pulls[1].ProjectID = "mine", "proj-1"
	hub.pulls[3].LinkedThreadID = "th-1"
	hub.pulls[4].LinkedThreadID = "crew-1"
	st.Pulls = hub.pulls
	st.UpdateThreadCopies("th-1", func(th *protocol.Thread) { th.Branch, th.ProjectID = "mine", "proj-1" })
	st.Issues, st.IssueStates = phoneIssues(), phoneIssueStates()
	st.Issues[0].LinkedThreadIDs = []string{"th-1"}
	messagesLoaded(st, sh, "th-1")
	sh.openThread(st, "th-1")
	st.Notify()
	advanceFrames(tt, 300*time.Millisecond)
	return hub, st, sh, tt
}

func TestPhoneThreadLeadsToItsPullRequestsAndIssues(t *testing.T) {
	_, st, sh, tt := linkedPhone(t)
	press(t, tt, "Thread menu")
	pressRow(t, tt, "Pull requests & issues")
	wantTexts(t, tt, "Linked pull requests", "Paste an image", "Linked issues", st.Issues[0].Title)
	wantNoTexts(t, tt, "Second try", st.Issues[1].Title, "Say why a sandbox could not start")
	press(t, tt, "Show 1 merged/closed")
	wantTexts(t, tt, "Say why a sandbox could not start", "Hide merged/closed")

	press(t, tt, "Paste an image")
	wantTexts(t, tt, "#42", "Squash & Merge")
	back(tt)
	press(t, tt, st.Issues[0].Title)
	if got := sh.issues.open.Peek(); got != st.Issues[0].ID {
		t.Fatalf("the issue opened %q", got)
	}
	back(tt)
	wantTexts(t, tt, "Linked issues")
	back(tt)
	if sh.ActiveThreadID != "th-1" {
		t.Error("back doesn't lead to the chat")
	}

	st.Pulls, st.Issues = nil, nil
	sh.openPage(linkedPage, "th-1")
	st.Touch(state.DomainData)
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "No issues linked to this thread.")
}

func TestPhoneMovesAThreadToAFolder(t *testing.T) {
	be, st, _, tt := menuPhone(t)
	th := func() protocol.Thread { got, _ := chatThread(st, "th-1"); return *got }
	if strings.Contains(menuKeys(threadMenuRows(st, NewShell(), th())), "folder") {
		t.Error("a hub without folders offers them")
	}
	st.Folders = []protocol.Folder{{ID: "f1", Name: "Release"}, {ID: "f2", Name: "Later"}}
	holdByLabel(t, tt, "Deploy mobile shell")
	pressRow(t, tt, "Move to Folder")
	press(t, tt, "Release")
	if got := th().FolderID; got != "f1" {
		t.Fatalf("the thread is in %q", got)
	}
	holdByLabel(t, tt, "Deploy mobile shell")
	pressRow(t, tt, "Move to Folder")
	press(t, tt, "Unfiled")
	if got := th().FolderID; got != "" {
		t.Fatalf("the thread is still in %q", got)
	}
	be.mu.Lock()
	defer be.mu.Unlock()
	var asked []any
	for _, c := range be.rpcCalls {
		if c.Method == protocol.MethodFolderAssign || c.Method == protocol.MethodFolderUnassign {
			asked = append(asked, c.Method, c.Params)
		}
	}
	p := protocol.FolderThreadParams{FolderID: "f1", ThreadID: "th-1"}
	if want := []any{protocol.MethodFolderAssign, p, protocol.MethodFolderUnassign, p}; !slices.Equal(asked, want) {
		t.Errorf("the hub was asked %v, want %v", asked, want)
	}
}

func TestPhoneCountsOpenWork(t *testing.T) {
	_, st, sh, tt := pullsPhone(t)
	st.Issues, st.IssueStates = phoneIssues(), phoneIssueStates()
	st.Touch(state.DomainData)
	sh.openTab(TabMore)
	advanceFrames(tt, 300*time.Millisecond)
	if _, ok := tt.Find("Pull requests, 3 open"); !ok {
		t.Errorf("no count of open pull requests; texts=%q", tt.Texts())
	}
	st.Pulls = st.Pulls[1:]
	st.Touch(state.DomainData)
	advanceFrames(tt, 100*time.Millisecond)
	if _, ok := tt.Find("Pull requests, 2 open"); !ok {
		t.Errorf("the count stays; texts=%q", tt.Texts())
	}
	if got := tabBadgeCount(st, TabIssues); got == "" || got == "0" {
		t.Errorf("the Issues tab shows %q", got)
	}
	for i := range 200 {
		st.Issues = append(st.Issues, protocol.Issue{ID: string(rune('A' + i)), StateID: "todo"})
	}
	if got := tabBadgeCount(st, TabIssues); got != "99+" {
		t.Errorf("many issues show as %q", got)
	}
}

func TestPhonePullRowsShowLabelsAndLines(t *testing.T) {
	_, _, _, tt := pullsPhone(t)
	wantTexts(t, tt, "+412", "−96", "phone, performance")
}

func TestPhoneRowsShowASandboxAsleep(t *testing.T) {
	_, st, _, tt := menuPhone(t)
	st.UpdateThreadCopies("th-1", func(th *protocol.Thread) { th.HostID = "host-boat-1" })
	st.Touch(state.DomainThreads)
	advanceFrames(tt, 200*time.Millisecond)
	wantTexts(t, tt, "Cloud · boat-worker")
	st.Sandboxes = slices.Clone(st.Sandboxes)
	st.Sandboxes[0].State = "stopped"
	st.Touch(state.DomainData)
	advanceFrames(tt, 200*time.Millisecond)
	wantTexts(t, tt, "Sleeping · boat-worker")
}

type pullFilesHub struct {
	*phonePullHub
	asked []protocol.ArtifactListParams
}

func (h *pullFilesHub) Call(ctx context.Context, method string, params, result any) error {
	if p, ok := params.(protocol.ArtifactListParams); ok {
		h.mu.Lock()
		h.asked = append(h.asked, p)
		h.mu.Unlock()
		return copyJSON(protocol.ArtifactListResult{Artifacts: []protocol.ThreadArtifact{{ID: "a1", ThreadID: "th-1", FileName: "light.png", Kind: protocol.ArtifactScreenshot, SizeBytes: 2048}}}, result)
	}
	return h.phonePullHub.Call(ctx, method, params, result)
}

func TestPhonePullShowsItsArtifacts(t *testing.T) {
	be, st, sh, tt := pullsPhone(t)
	hub := &pullFilesHub{phonePullHub: be}
	st.Backend = hub
	be.pulls[1].LinkedThreadID = "th-1"
	st.Pulls = be.pulls
	sh.openPage(pullsPage, be.pulls[1].ID)
	advanceFrames(tt, 500*time.Millisecond)
	st.Touch(state.DomainData)
	advanceFrames(tt, 500*time.Millisecond)
	wantTexts(t, tt, "Artifacts", "light.png")
	if _, ok := tt.Find("Delete light.png"); ok {
		t.Error("a pull request offers to delete a thread's file")
	}
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if len(hub.asked) != 1 || hub.asked[0].PRNumber != 42 || hub.asked[0].ThreadID == "" && hub.asked[0].ProjectID == "" {
		t.Errorf("the hub was asked %+v", hub.asked)
	}
}
