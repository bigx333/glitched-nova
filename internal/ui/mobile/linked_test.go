package mobile

import (
	"context"
	"errors"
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

// A Captain moves to a project or a folder as on the desktop, but not to no
// project.
func TestPhoneCaptainsMove(t *testing.T) {
	be, st, _, _ := menuPhone(t)
	st.Folders = []protocol.Folder{{ID: "f1", Name: "Release"}}
	captain := st.Captains[0]
	rows := func() []threadMenuRow {
		th, _ := chatThread(st, captain.ID)
		return threadMenuRows(st, NewShell(), *th)
	}
	entry := func(key string) *threadMenuPage {
		t.Helper()
		all := rows()
		i := slices.IndexFunc(all, func(r threadMenuRow) bool { return r.key == key })
		if i < 0 {
			t.Fatalf("no %s in %q", key, menuKeys(all))
		}
		return all[i].more()
	}
	if got := menuKeys(entry("project").rows); got != "project-proj-1" {
		t.Errorf("a Captain can go to %q", got)
	}
	entry("project").rows[0].more().rows[0].do()
	if len(be.updated) != 1 || be.updated[0].ID != captain.ID || *be.updated[0].ProjectID != "proj-1" {
		t.Errorf("sent %+v", be.updated)
	}
	entry("folder").rows[0].do()
	if th, _ := chatThread(st, captain.ID); th.FolderID != "f1" {
		t.Errorf("the Captain is in %q", th.FolderID)
	}
	st.Projects = nil
	if strings.Contains(menuKeys(rows()), "project") {
		t.Error("a Captain is offered projects that there are none of")
	}
}

type crewHub struct {
	*phonePullHub
	asked       []string
	childrenErr error
}

func (h *crewHub) Call(ctx context.Context, method string, params, result any) error {
	h.mu.Lock()
	h.asked = append(h.asked, method)
	fail := h.childrenErr
	h.mu.Unlock()
	switch method {
	case protocol.MethodThreadChildren:
		if fail != nil {
			return fail
		}
		return copyJSON(protocol.ThreadChildrenResult{Children: []protocol.Thread{{ID: "kid", Title: "Subagent"}}}, result)
	case protocol.MethodCaptainCrewList:
		return copyJSON(protocol.ThreadListResult{Threads: []protocol.Thread{{ID: "far", Title: "Far crew"}}}, result)
	}
	return h.phonePullHub.Call(ctx, method, params, result)
}

func (h *crewHub) times(method string) (n int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, m := range h.asked {
		if m == method {
			n++
		}
	}
	return n
}

// Crew that is in neither the cache nor a roster is read from the hub.
func TestPhoneCaptainSeesPullRequestsOfAllItsCrew(t *testing.T) {
	be, st, sh, tt := pullsPhone(t)
	be.pulls[0].LinkedThreadID, be.pulls[1].LinkedThreadID = "kid", "far"
	st.Pulls, st.CaptainRosters = be.pulls, nil
	hub := &crewHub{phonePullHub: be}
	st.Backend = hub
	captain := st.Captains[0].ID
	open := func(id string) {
		sh.openPage(pullsPage, "")
		advanceFrames(tt, 300*time.Millisecond)
		sh.openPage(linkedPage, id)
		advanceFrames(tt, 500*time.Millisecond)
	}
	open(captain)
	wantTexts(t, tt, be.pulls[0].Title, be.pulls[1].Title)
	st.Touch(state.DomainThreads)
	st.Touch(state.DomainData)
	advanceFrames(tt, 300*time.Millisecond)
	if n := hub.times(protocol.MethodThreadChildren); n != 1 {
		t.Errorf("the children were read %d times", n)
	}

	st.CaptainRosters = map[string][]protocol.Thread{captain: {{ID: "far"}}}
	hub.mu.Lock()
	hub.childrenErr = errNoCrew
	hub.mu.Unlock()
	open(captain)
	wantTexts(t, tt, be.pulls[1].Title, "Couldn't load the whole crew, so some pull requests may be missing.")
	if n := hub.times(protocol.MethodCaptainCrewList); n != 1 {
		t.Errorf("the crew was read %d times, though its roster is known", n)
	}

	before := hub.times(protocol.MethodThreadChildren)
	open("th-1")
	if hub.times(protocol.MethodThreadChildren) != before {
		t.Error("a thread that is no Captain asks for crew")
	}
	st.Connection = state.ConnReconnecting
	st.Touch(state.DomainConnection)
	open(captain)
	if hub.times(protocol.MethodThreadChildren) != before {
		t.Error("asked without a connection")
	}
	hub.mu.Lock()
	hub.childrenErr = nil
	hub.mu.Unlock()
	st.Connection = state.ConnConnected
	st.Touch(state.DomainConnection)
	advanceFrames(tt, 500*time.Millisecond)
	wantTexts(t, tt, be.pulls[0].Title)
}

var errNoCrew = errors.New("the machine is off")
