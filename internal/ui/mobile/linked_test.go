package mobile

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo"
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

	st.Pulls = nil
	st.SetIssues(nil)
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
	more  []protocol.ThreadArtifact
}

func (h *pullFilesHub) Call(ctx context.Context, method string, params, result any) error {
	if p, ok := params.(protocol.ArtifactListParams); ok {
		h.mu.Lock()
		h.asked = append(h.asked, p)
		all := append([]protocol.ThreadArtifact{{ID: "a1", ThreadID: "th-1", FileName: "light.png", Kind: protocol.ArtifactScreenshot, SizeBytes: 2048}}, h.more...)
		h.mu.Unlock()
		return copyJSON(protocol.ArtifactListResult{Artifacts: all}, result)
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
	shows(t, tt, "light.png")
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

// A pull request's page is built again for much that happens. Its artifact
// filter keeps the type and the place it was scrolled to.
func TestPhonePullKeepsItsArtifactFilter(t *testing.T) {
	be, st, sh, tt := pullsPhone(t)
	tt.Resize(320, 1600)
	hub := &pullFilesHub{phonePullHub: be}
	for _, name := range []string{"b.md", "c.txt", "d.go", "e.zip", "f"} {
		hub.more = append(hub.more, protocol.ThreadArtifact{ID: name, ThreadID: "th-1", FileName: name, Kind: protocol.ArtifactFile, SizeBytes: 1})
	}
	st.Backend = hub
	be.pulls[1].LinkedThreadID = "th-1"
	st.Pulls = be.pulls
	sh.openPage(pullsPage, be.pulls[1].ID)
	advanceFrames(tt, 500*time.Millisecond)
	shows(t, tt, "Other artifacts, 1")
	first, _ := tt.Find("Media artifacts, 1")
	tt.Scroll(ui.Point{X: 160, Y: first.Y + first.H/2}, 1000, 0)
	advanceFrames(tt, time.Second)
	press(t, tt, "Other artifacts, 1")
	hub.mu.Lock()
	hub.more = append(hub.more, protocol.ThreadArtifact{ID: "g", ThreadID: "th-1", FileName: "g", Kind: protocol.ArtifactFile, SizeBytes: 1})
	hub.mu.Unlock()
	st.ApplyHint(protocol.HintEvent{Table: protocol.TableThreadArtifacts, Scopes: protocol.HintScopes{ThreadID: "th-1"}})
	shows(t, tt, "Other artifacts, 2")
	advanceFrames(tt, time.Second)
	if r, _ := tt.Find("Other artifacts, 2"); r.X < 0 || r.X+r.W > 320.5 {
		t.Errorf("the filter went back: Other is at %+v", r)
	}
	wantNoTexts(t, tt, "light.png")
	wantTexts(t, tt, "f", "g", "Artifacts")
}

// Each load can ask for several projects. Only its first call signals the test.
type linkedPullGate struct {
	once           sync.Once
	asked, release chan struct{}
}

func newLinkedPullGate(t *testing.T) *linkedPullGate {
	g := &linkedPullGate{asked: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(func() { close(g.release) })
	return g
}

func (g *linkedPullGate) waitForList(t *testing.T) {
	t.Helper()
	select {
	case <-g.asked:
	case <-time.After(2 * time.Second):
		t.Fatal("the phone didn't ask for the pull requests")
	}
}

// linkedHub answers with lists of pull requests and issues, or fails.
type linkedHub struct {
	*phonePullHub
	gate   *linkedPullGate
	issues []protocol.Issue
}

func (h *linkedHub) ListPulls(ctx context.Context, p protocol.PRListParams) (protocol.PRListResult, error) {
	h.mu.Lock()
	gate := h.gate
	h.mu.Unlock()
	if gate != nil {
		gate.once.Do(func() { close(gate.asked) })
		select {
		case <-gate.release:
		case <-ctx.Done():
			return protocol.PRListResult{}, ctx.Err()
		}
	}
	return h.phonePullHub.ListPulls(ctx, p)
}

func (h *linkedHub) Call(ctx context.Context, method string, params, result any) error {
	if method == protocol.MethodIssueList {
		return copyJSON(protocol.IssueListResult{Issues: h.issues, States: phoneIssueStates()}, result)
	}
	return h.phonePullHub.Call(ctx, method, params, result)
}

func noCrew() bool { return false }

// The page tells what isn't there from what it doesn't know.
func TestPhoneLinkedPageSaysWhatItLacks(t *testing.T) {
	be, st, sh, tt := pullsPhone(t)
	first := newLinkedPullGate(t)
	hub := &linkedHub{phonePullHub: be, gate: first, issues: phoneIssues()}
	be.pulls[1].LinkedThreadID = "th-1"
	st.Backend = hub
	st.Pulls, st.Issues, st.IssueStates = nil, nil, phoneIssueStates() // the states came, the issues didn't
	*st.ProjectPullsSync("proj-1") = state.ProjectPullsSync{}
	const none, noIssue = "No pull requests linked to this thread.", "No issues linked to this thread."
	st.AttachWindow(&mygo.Window{}) // load in the background, where it stays
	sh.openPage(linkedPage, "th-1")
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "Loading pull requests…", "Loading issues…")
	wantNoTexts(t, tt, none, noIssue)
	first.waitForList(t)
	hub.mu.Lock()
	hub.gate = nil
	hub.mu.Unlock()
	st.IssuesFailed(errors.New("the database is locked"))
	st.Touch(state.DomainData)
	advanceFrames(tt, 200*time.Millisecond)
	wantTexts(t, tt, "Couldn't load the issues. Pull down to try again.\nthe database is locked")
	st.AttachWindow(nil) // from here on, answers apply at once
	*st.ProjectPullsSync("proj-1") = state.ProjectPullsSync{}
	st.Touch(state.DomainData)
	advanceFrames(tt, 500*time.Millisecond)
	wantTexts(t, tt, "Paste an image")

	// Pulling down brings the issues too.
	refreshing, reading := ui.NewSignal(true), ui.NewSignal(false)
	refreshLinked(st, tt.Now(), refreshing, reading, noCrew)
	if refreshing.Peek() || reading.Peek() {
		t.Error("still refreshing after both answers")
	}
	advanceFrames(tt, 500*time.Millisecond)
	wantTexts(t, tt, phoneIssues()[0].Title)

	st.Connection = state.ConnReconnecting
	st.Touch(state.DomainConnection)
	advanceFrames(tt, 200*time.Millisecond)
	wantTexts(t, tt, "Paste an image", "Not connected to the hub. This list may be out of date.")
	st.Pulls = nil
	st.Touch(state.DomainData)
	advanceFrames(tt, 200*time.Millisecond)
	wantNoTexts(t, tt, none, noIssue)
	st.Connection = state.ConnConnected
	st.Pulls = be.pulls
	st.ProjectPullsSync("proj-1").Err = errors.New("gh is signed out")
	st.Touch(state.DomainConnection)
	st.Touch(state.DomainData)
	advanceFrames(tt, 200*time.Millisecond)
	wantTexts(t, tt, "Paste an image", "Some lists couldn't be loaded. capy-swarm: gh is signed out")
	st.Pulls = nil
	st.ProjectPullsSync("proj-1").Err = errors.New(protocol.RepoFolderMissing)
	st.Touch(state.DomainData)
	advanceFrames(tt, 200*time.Millisecond)
	wantTexts(t, tt, "The folder of capy-swarm is missing on the hub's machine.", "None in the lists that could be loaded.")

	// Nothing is linked, and reading again says so too.
	*st.ProjectPullsSync("proj-1") = state.ProjectPullsSync{FetchedAt: tt.Now()}
	st.Touch(state.DomainData)
	advanceFrames(tt, 200*time.Millisecond)
	wantTexts(t, tt, none)
	second := newLinkedPullGate(t)
	hub.mu.Lock()
	hub.gate = second
	hub.mu.Unlock()
	st.AttachWindow(&mygo.Window{})
	refreshLinked(st, tt.Now(), refreshing, reading, noCrew)
	advanceFrames(tt, 200*time.Millisecond)
	second.waitForList(t)
	wantTexts(t, tt, "Loading pull requests…")
	wantNoTexts(t, tt, none)
}

// What was merged on GitHub meanwhile shows when the page opens again.
func TestPhoneLinkedPageListsAgainAfterAWhile(t *testing.T) {
	hub, st, sh, tt := linkedPhone(t)
	open := func() {
		sh.openPage(pullsPage, "")
		advanceFrames(tt, 200*time.Millisecond)
		sh.openPage(linkedPage, "th-1")
		advanceFrames(tt, 500*time.Millisecond)
	}
	open()
	merged := slices.Clone(hub.pulls)
	merged[1].State = protocol.PullStateMerged
	hub.pulls = merged
	open()
	wantTexts(t, tt, "Show 1 merged/closed")
	st.ProjectPullsSync("proj-1").FetchedAt = st.ProjectPullsSync("proj-1").FetchedAt.Add(-state.PullsRefreshInterval)
	open()
	wantTexts(t, tt, "Show 2 merged/closed")
}

func TestPhonePullAsksForArtifactsOfItsProjectOnceKnown(t *testing.T) {
	be, st, sh, tt := pullsPhone(t)
	hub := &pullFilesHub{phonePullHub: be}
	st.Backend = hub
	pr := be.pulls[1]
	pr.LinkedThreadID, pr.ProjectID = "th-1", ""
	st.Pulls = []protocol.PullRequest{pr}
	sh.openPage(pullsPage, pr.ID)
	// The hub answers in its own time, which frames don't wait for.
	shows(t, tt, "light.png")
	pr.ProjectID = "proj-1"
	st.Pulls = []protocol.PullRequest{pr}
	st.Touch(state.DomainData)
	advanceFrames(tt, 300*time.Millisecond) // The files of before are gone.
	shows(t, tt, "light.png")
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if n := len(hub.asked); n != 2 || hub.asked[0].ThreadID != "th-1" || hub.asked[1].ProjectID != "proj-1" {
		t.Errorf("asked %+v", hub.asked)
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
	// Machines that didn't answer may have some: the menu can ask again.
	st.Hosts = []protocol.Host{{ID: "attic", Name: "Attic", Kind: protocol.HostKindMachine, Enabled: true}}
	st.ShowProjects(st.StartProjectRead(), protocol.ProjectListResult{Answered: []string{"other"}})
	if got := menuKeys(entry("project").rows); got != "unanswered" {
		t.Errorf("without an answer a Captain is offered %q", got)
	}
}

type crewHub struct {
	*phonePullHub
	asked       []string
	childrenErr error
	children    []protocol.Thread // else the one named kid
	onChildren  func()            // runs once, before the children are answered
}

func (h *crewHub) Call(ctx context.Context, method string, params, result any) error {
	h.mu.Lock()
	h.asked = append(h.asked, method)
	fail, children := h.childrenErr, h.children
	h.mu.Unlock()
	switch method {
	case protocol.MethodThreadChildren:
		if fail != nil {
			return fail
		}
		if children == nil {
			children = []protocol.Thread{{ID: "kid", Title: "Subagent"}}
		}
		if do := h.onChildren; do != nil {
			h.onChildren = nil
			do()
		}
		return copyJSON(protocol.ThreadChildrenResult{Children: children}, result)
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
	host := st.Captains[0].HostID
	st.UpdateThreadCopies(captain, func(th *protocol.Thread) { th.HostID = "host-boat-1" })
	st.Sandboxes = slices.Clone(st.Sandboxes)
	st.Sandboxes[0].State = "stopped"
	open(captain)
	if hub.times(protocol.MethodThreadChildren) != before {
		t.Error("woke a machine that sleeps")
	}
	st.Hosts = append(slices.Clone(st.Hosts), protocol.Host{
		ID: "h-docker", Kind: protocol.HostKindSandbox, Status: protocol.HostStatusStopped,
		Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderDocker, SandboxState: "stopped"},
	})
	st.UpdateThreadCopies(captain, func(th *protocol.Thread) { th.HostID = "h-docker" })
	open(captain)
	if hub.times(protocol.MethodThreadChildren) != before {
		t.Error("woke a Docker sandbox that sleeps")
	}
	st.Connection = state.ConnReconnecting // first, or the open page asks the machine that is awake again
	st.Touch(state.DomainConnection)
	st.UpdateThreadCopies(captain, func(th *protocol.Thread) { th.HostID = host })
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

// On a short phone the notices scroll with the rows.
func TestPhoneLinkedNoticesLeaveRoomForTheRows(t *testing.T) {
	be, st, sh, tt := pullsPhone(t)
	be.pulls[1].LinkedThreadID = "th-1"
	st.Pulls = be.pulls
	be.failFor = map[string]error{}
	for i := range 6 {
		id := fmt.Sprint("p", i)
		st.Projects = append(st.Projects, protocol.Project{ID: id, Name: id, RootPath: "/srv/" + id})
		be.failFor[id] = errors.New(strings.Repeat("gh could not reach GitHub from the hub's machine. ", 4))
	}
	tt.Resize(320, 480)
	sh.openPage(linkedPage, "th-1")
	advanceFrames(tt, 500*time.Millisecond)
	tt.Scroll(ui.Point{X: 160, Y: 300}, 0, 100000)
	advanceFrames(tt, 500*time.Millisecond)
	press(t, tt, "Paste an image")
	wantTexts(t, tt, "#42")
}

// The Issues tab doesn't take the states of issues for a list of them.
func TestPhoneIssuesTabWaitsForTheIssues(t *testing.T) {
	_, st, sh, tt := pullsPhone(t)
	st.IssueStates = phoneIssueStates()
	sh.openTab(TabIssues)
	st.Touch(state.DomainData)
	advanceFrames(tt, 200*time.Millisecond)
	wantTexts(t, tt, "Loading issues…")
	wantNoTexts(t, tt, "No issues yet")
	st.SetIssues(nil)
	st.Touch(state.DomainData)
	advanceFrames(tt, 200*time.Millisecond)
	wantTexts(t, tt, "No issues yet")
}

// Crew that switches its branch shows the new one's pull request, also when no
// list has the crew any more.
func TestPhoneLinkedFollowsTheBranchOfCrew(t *testing.T) {
	be, st, sh, tt := pullsPhone(t)
	be.pulls[0].LinkedThreadID, be.pulls[0].HeadBranch = "", "moved"
	st.Pulls, st.CaptainRosters = be.pulls, nil
	st.Backend = &crewHub{phonePullHub: be}
	sh.openPage(linkedPage, st.Captains[0].ID)
	advanceFrames(tt, 500*time.Millisecond)
	wantNoTexts(t, tt, be.pulls[0].Title)
	threads := st.Threads
	// A single answer is ahead of the list.
	st.ShowThreads(append(slices.Clone(threads), protocol.Thread{ID: "kid", Branch: "old"}))
	st.NoteCrewRead("th-1", state.CrewRead{Children: []protocol.Thread{{ID: "kid", Branch: "moved", UpdatedAt: time.Now()}}})
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, be.pulls[0].Title)
	st.NoteCrewRead("th-1", state.CrewRead{Children: []protocol.Thread{{ID: "kid", UpdatedAt: time.Now()}}})
	advanceFrames(tt, 300*time.Millisecond)
	wantNoTexts(t, tt, be.pulls[0].Title)
	st.ShowThreads(append(slices.Clone(threads), protocol.Thread{ID: "kid", Branch: "moved", UpdatedAt: time.Now()}))
	st.ShowThreads(threads)
	st.Touch(state.DomainThreads)
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, be.pulls[0].Title)
	st.RemoveThread("kid")
	st.Touch(state.DomainThreads)
	advanceFrames(tt, 300*time.Millisecond)
	wantNoTexts(t, tt, be.pulls[0].Title)
}

// A read belongs to the machine that the Captain was on, and to the page.
func TestPhoneCrewReadEndsWithItsPlace(t *testing.T) {
	be, st, _, _ := pullsPhone(t)
	st.CaptainRosters = nil
	hub := &crewHub{phonePullHub: be}
	st.Backend = hub
	captain := st.Captains[0].ID
	var crew *ui.Signal[linkedCrew]
	var again func() bool
	open := ui.NewSignal(true)
	tt := ui.NewTester(func() {
		ui.Show(open.Get, func() { crew, again = readLinkedCrew(st, captain) })
	}, 100, 100)
	t.Cleanup(tt.Close)
	tt.Frame()
	if n := len(crew.Peek().read.Children); n != 1 {
		t.Fatalf("%d children at first", n)
	}

	lists := hub.times(protocol.MethodCaptainCrewList)
	hub.children = []protocol.Thread{{ID: "old"}}
	hub.onChildren = func() {
		hub.children = []protocol.Thread{{ID: "new"}}
		st.UpdateThreadCopies(captain, func(th *protocol.Thread) { th.HostID = "elsewhere" })
		st.Touch(state.DomainThreads)
		tt.Frame()
	}
	again()
	if got := crew.Peek(); got.asking || len(got.read.Children) != 1 || got.read.Children[0].ID != "new" {
		t.Errorf("after a move: %+v", got)
	}
	if n := hub.times(protocol.MethodCaptainCrewList) - lists; n != 1 {
		t.Errorf("the crew was listed %d times, want only on the new machine", n)
	}

	// What the last machine said doesn't stay when the new one doesn't answer.
	hub.childrenErr = errNoCrew
	st.UpdateThreadCopies(captain, func(th *protocol.Thread) { th.HostID = "third" })
	st.Touch(state.DomainThreads)
	tt.Frame()
	if got := crew.Peek(); len(got.read.Children) != 0 || got.read.ChildrenErr == nil {
		t.Errorf("after a move to a machine that doesn't answer: %+v", got)
	}
	hub.childrenErr = nil

	lists = hub.times(protocol.MethodCaptainCrewList)
	hub.onChildren = func() {
		open.Set(false)
		tt.Frame()
	}
	again()
	if hub.times(protocol.MethodCaptainCrewList) != lists {
		t.Error("read on after the page was closed")
	}
}

// The spinner of a pull stays while only the crew is still to come.
func TestPhonePullWaitsForTheCrew(t *testing.T) {
	_, st, _, tt := linkedPhone(t)
	refreshing, reading := ui.NewSignal(true), ui.NewSignal(false)
	refreshLinked(st, tt.Now(), refreshing, reading, func() bool { return true })
	if !refreshing.Peek() {
		t.Error("the spinner is gone before the crew came")
	}
}
