package mobile

import (
	"context"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// workScene is the sheet of the worktree and branch of a new chat.
func workScene(w, h float32, search string) func(g *mobileGallery) {
	return func(g *mobileGallery) {
		proj := &g.st.Projects[0]
		proj.DefaultBranch = "main"
		g.st.Worktrees = []protocol.Worktree{
			{ID: "wt-1", ProjectID: proj.ID, Name: "dark-mode", Branch: "glitched-nova/dark-mode", Path: "/home/ada/.glitched-nova/worktrees/" + proj.Name + "/dark-mode", Dirty: true},
			{ID: "wt-2", ProjectID: proj.ID, Name: "rate-limits", Branch: "glitched-nova/rate-limits", Path: "/home/ada/.glitched-nova/worktrees/" + proj.Name + "/rate-limits"},
		}
		g.sh.startNewThread(g.st)
		g.sh.DraftProjectID = proj.ID
		g.settle()
		p := g.sh.newThreadParams(g.st)
		g.sh.gitFolder = folderOf(g.st, p.HostID, p.ProjectID)
		g.sh.projectGit.Known = true
		g.sh.projectGit.Branches = protocol.GitBranchesResult{Current: "topic", Branches: []string{"topic", "main", "feature/a-long-name-for-a-branch", "glitched-nova/dark-mode", "glitched-nova/rate-limits"}}
		g.sh.workSearch.Set(search)
		g.sh.workSheet.Set(true)
		g.sh.touch()
		g.tt.Resize(w, h)
	}
}

// workPhone is a new chat in proj-1, which has two branches and two worktrees.
func workPhone(t *testing.T) (*gitHub, *state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	hub, st := newGitHub()
	hub.branches = protocol.GitBranchesResult{Current: "topic", Branches: []string{"topic", "main", "glitched-nova/old"}}
	gone := time.Now()
	st.Worktrees = []protocol.Worktree{
		{ID: "wt-1", ProjectID: "proj-1", Name: "fix", Branch: "glitched-nova/fix", Path: "/w/fix"},
		{ID: "wt-2", ProjectID: "proj-1", Name: "archived", Path: "/w/archived", ArchivedAt: &gone},
		{ID: "wt-3", ProjectID: "proj-2", Name: "other", Path: "/w/other"},
	}
	sh := NewShell()
	sh.startNewThread(st)
	sh.DraftProjectID = "proj-1"
	return hub, st, sh, newPhoneTester(t, st, sh)
}

func openWork(t *testing.T, tt *ui.Tester) {
	t.Helper()
	for _, a := range tt.AccessAll() {
		if strings.HasPrefix(a.Name, "Worktree and branch ") {
			press(t, tt, a.Name)
			advanceFrames(tt, time.Second)
			return
		}
	}
	t.Fatalf("no button for the worktree; texts %q", tt.Texts())
}

func hasAccess(tt *ui.Tester, name string) bool {
	return slices.ContainsFunc(tt.AccessAll(), func(a ui.AccessInfo) bool { return a.Name == name })
}

func TestPhonePicksWhereANewChatWorks(t *testing.T) {
	const (
		newOne   = "New worktree, Isolated git worktree on a new branch"
		checkout = "Current checkout, Edit directly in the project's active working tree"
	)
	for _, tc := range []struct {
		name  string
		picks []string
		note  string
		want  protocol.ThreadCreateParams // the mode, path and branch
	}{
		{"nothing", nil, "New worktree · Supervised", protocol.ThreadCreateParams{WorktreeMode: "worktree", BaseBranch: "main"}},
		{"a branch", []string{"topic, checked out"}, "New worktree from topic · Supervised", protocol.ThreadCreateParams{WorktreeMode: "worktree", BaseBranch: "topic"}},
		{"the branch of a worktree", []string{"glitched-nova/old"}, "New worktree from glitched-nova/old · Supervised", protocol.ThreadCreateParams{WorktreeMode: "worktree", BaseBranch: "glitched-nova/old"}},
		{"the checkout", []string{checkout}, "Current checkout · Supervised", protocol.ThreadCreateParams{WorktreeMode: "checkout"}},
		{"a worktree", []string{"fix, glitched-nova/fix\n/w/fix"}, "fix · Supervised", protocol.ThreadCreateParams{WorktreeMode: "existing_worktree", WorktreePath: "/w/fix"}},
		{"a branch is kept", []string{"topic, checked out", checkout, "fix, glitched-nova/fix\n/w/fix", newOne}, "New worktree from topic · Supervised", protocol.ThreadCreateParams{WorktreeMode: "worktree", BaseBranch: "topic"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub, _, sh, tt := workPhone(t)
			openWork(t, tt)
			for _, name := range tc.picks {
				press(t, tt, name)
				if !hasAccess(tt, name+", selected") {
					t.Errorf("%q isn't marked as picked", name)
				}
			}
			for _, name := range []string{"archived", "other"} {
				if tt.HasText(name) {
					t.Errorf("%q is offered", name)
				}
			}
			sh.workSheet.Set(false)
			advanceFrames(tt, time.Second)
			if !tt.HasText(tc.note) {
				t.Errorf("no %q in %q", tc.note, tt.Texts())
			}
			sendOnPhone(t, tt, sh)
			p := hub.started(t)
			if got := (protocol.ThreadCreateParams{WorktreeMode: p.WorktreeMode, WorktreePath: p.WorktreePath, BaseBranch: p.BaseBranch}); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("started %+v, want %+v", got, tc.want)
			}
		})
	}
}

// A sandbox has a clone of its own, so only its branch is a choice.
func TestPhonePicksTheBranchOfASandbox(t *testing.T) {
	_, st, sh, tt := workPhone(t)
	sh.DraftHostID = state.CloudProviderHostID(protocol.SandboxProviderBoat)
	sh.touch()
	tt.Frame()
	openWork(t, tt)
	if tt.HasText("Work in") || tt.HasText("Existing worktrees") {
		t.Errorf("a sandbox offers folders: %q", tt.Texts())
	}
	press(t, tt, "topic, checked out")
	if p := sh.newThreadParams(st); p.BaseBranch != "topic" || p.WorktreePath != "" || !tt.HasText("New sandbox from topic · Supervised") {
		t.Errorf("%+v, texts %q", p, tt.Texts())
	}
}

func TestPhoneWithoutGitHasNoNewWorktree(t *testing.T) {
	hub, st, sh, tt := workPhone(t)
	sh.pickWork(st, func(w *WorkPick) { w.Mode = "worktree" }) // before Git has answered
	hub.branches = protocol.GitBranchesResult{Current: "main"}
	openWork(t, tt)
	if tt.HasText("New worktree") || tt.HasText("Base branch") || sh.newThreadParams(st).WorktreeMode != "checkout" {
		t.Errorf("%+v, texts %q", sh.newThreadParams(st), tt.Texts())
	}
}

// What was picked is for one new chat, in one project on one machine.
func TestPhoneForgetsWhereANewChatWorks(t *testing.T) {
	pick := func(w *WorkPick) { w.Mode, w.Path = "existing_worktree", "/w/fix" }
	mode := func(st *state.AppState, sh *Shell) string { return sh.newThreadParams(st).WorktreeMode }

	t.Run("another project", func(t *testing.T) {
		_, st, sh, _ := workPhone(t)
		st.Projects = append(st.Projects, protocol.Project{ID: "proj-new", Name: "new", RootPath: "/new", DefaultBranch: "main"})
		sh.pickWork(st, pick)
		sh.DraftProjectID = "proj-new"
		if got := mode(st, sh); got != "worktree" {
			t.Errorf("the other project works in %s", got)
		}
		sh.DraftProjectID = "proj-1"
		if got := mode(st, sh); got != "existing_worktree" {
			t.Errorf("the first project works in %s", got)
		}
	})
	t.Run("another chat", func(t *testing.T) {
		_, st, sh, tt := workPhone(t)
		sh.pickWork(st, pick)
		sh.workSheet.Set(true)
		tt.Frame()
		sh.openThread(st, st.Threads[0].ID)
		advanceFrames(tt, time.Second)
		if sh.workSheet.Peek() {
			t.Error("the sheet stays over another chat")
		}
		if sh.goBack(st); mode(st, sh) != "existing_worktree" {
			t.Errorf("back at the new chat it works in %s", mode(st, sh))
		}
		sh.startNewThread(st)
		if sh.DraftProjectID = "proj-1"; mode(st, sh) != "worktree" {
			t.Errorf("the next new chat works in %s", mode(st, sh))
		}
	})
	t.Run("its access", func(t *testing.T) {
		_, st, sh, _ := workPhone(t)
		sh.DraftSettingsOf = st.Threads[0].ID // as from a link
		sh.pickWork(st, pick)
		full := protocol.PermissionFullAccess
		changeThreadSettings(st, sh, nil, protocol.ThreadUpdateParams{PermissionMode: &full})
		if got := mode(st, sh); got != "existing_worktree" {
			t.Errorf("a change of the access moved it to %s", got)
		}
	})
	t.Run("another hub", func(t *testing.T) {
		_, st, sh, tt := workPhone(t)
		sh.pickWork(st, pick)
		sh.workSheet.Set(true)
		tt.Frame()
		sh.leaveHub(st, st.ActiveHub.ID)
		if sh.DraftWork != (WorkPick{}) || sh.workSheet.Peek() {
			t.Errorf("left with %+v, open %v", sh.DraftWork, sh.workSheet.Peek())
		}
	})
}

func TestPhoneFindsABranchAmongMany(t *testing.T) {
	hub, st, sh, tt := workPhone(t)
	for i := range 100 {
		hub.branches.Branches = append(hub.branches.Branches, "topic-"+strconv.Itoa(i))
	}
	openWork(t, tt) // asks Git again
	if !tt.HasText("62 more") || tt.HasText("topic-99") {
		t.Fatalf("the list isn't cut: %q", tt.Texts())
	}
	sh.workSearch.Set(" TOPIC-99 ")
	advanceFrames(tt, time.Second)
	if tt.HasText("Work in") || tt.HasText("fix") {
		t.Errorf("the search shows more than it found: %q", tt.Texts())
	}
	press(t, tt, "topic-99")
	if got := sh.newThreadParams(st).BaseBranch; got != "topic-99" {
		t.Errorf("picked %q", got)
	}
	sh.workSearch.Set("no such branch")
	advanceFrames(tt, time.Second)
	if !tt.HasText("Nothing found") {
		t.Errorf("texts %q", tt.Texts())
	}
	// Git fails the next time: the branches stay.
	hub.err = context.DeadlineExceeded
	sh.workSheet.Set(false)
	advanceFrames(tt, time.Second)
	openWork(t, tt)
	if !tt.HasText("62 more") {
		t.Errorf("the branches are gone: %q", tt.Texts())
	}
}

// The hub's own machine has several names. A chat there is on "local", and what
// is sent names none.
func TestPhoneKeepsThePickAfterAThreadOnTheHub(t *testing.T) {
	for pick, want := range map[string]protocol.ThreadCreateParams{
		"Current checkout, Edit directly in the project's active working tree": {WorktreeMode: "checkout"},
		"fix, glitched-nova/fix\n/w/fix":                                       {WorktreeMode: "existing_worktree", WorktreePath: "/w/fix"},
		"topic, checked out":                                                   {WorktreeMode: "worktree", BaseBranch: "topic"},
	} {
		hub, st, sh, tt := workPhone(t)
		st.Threads[0].HostID, st.Threads[0].ProjectID = "local", "proj-1"
		sh.openThread(st, st.Threads[0].ID)
		advanceFrames(tt, time.Second)
		sh.startNewThread(st)
		advanceFrames(tt, time.Second)
		if sh.DraftHostID != "local" {
			t.Fatalf("the new chat is on %q", sh.DraftHostID)
		}
		openWork(t, tt)
		press(t, tt, pick)
		sh.workSheet.Set(false)
		advanceFrames(tt, time.Second)
		sendOnPhone(t, tt, sh)
		if p := hub.started(t); p.WorktreeMode != want.WorktreeMode || p.WorktreePath != want.WorktreePath || p.BaseBranch != want.BaseBranch {
			t.Errorf("%q started in %s %q from %q", pick, p.WorktreeMode, p.WorktreePath, p.BaseBranch)
		}
	}
}

func TestPhoneAsksGitOnceAtATime(t *testing.T) {
	hub, st, sh, tt := workPhone(t)
	p := sh.newThreadParams(st)
	folder := folderOf(st, p.HostID, p.ProjectID)
	ask := func() { sh.askProjectGit(st, folder) }

	n := len(hub.asked)
	hub.during = ask
	openWork(t, tt)
	if got := len(hub.asked) - n; got != 1 {
		t.Errorf("Git was asked %d times at once", got)
	}

	// The user goes to another project and back, and a branch is deleted. The
	// answer from before comes last.
	hub.during = func() {
		sh.askProjectGit(st, projectFolder{hub: folder.hub, root: "/other"})
		hub.branches = protocol.GitBranchesResult{Current: "main", Branches: []string{"main"}}
		ask()
	}
	ask()
	if got := sh.projectGit.Branches.Branches; !reflect.DeepEqual(got, []string{"main"}) || sh.gitAsked != (projectFolder{}) {
		t.Errorf("branches %q, still asking about %+v", got, sh.gitAsked)
	}

	// The phone leaves the hub before the answer.
	hub.during = func() { sh.leaveHub(st, st.ActiveHub.ID) }
	hub.branches.Branches = []string{"late"}
	ask()
	if slices.Contains(sh.projectGit.Branches.Branches, "late") || sh.gitAsked != (projectFolder{}) {
		t.Errorf("branches %q, still asking about %+v", sh.projectGit.Branches.Branches, sh.gitAsked)
	}
}

// The folder of an archived worktree can still be there.
func TestPhoneDoesNotStartInAWorktreeThatIsGone(t *testing.T) {
	hub, st, sh, tt := workPhone(t)
	openWork(t, tt)
	press(t, tt, "fix, glitched-nova/fix\n/w/fix")
	sh.workSheet.Set(false)
	advanceFrames(tt, time.Second)
	now := time.Now()
	st.Worktrees[0].ArchivedAt = &now
	st.Touch(state.DomainData)
	for range 2 { // It doesn't start elsewhere the second time either.
		sendOnPhone(t, tt, sh)
		if len(hub.created) != 0 || sh.DraftText != "Audit the diff" || len(st.Toasts) == 0 || !tt.HasText("The worktree is gone · Supervised") {
			t.Fatalf("%d threads started, draft %q, toasts %+v, texts %q", len(hub.created), sh.DraftText, st.Toasts, tt.Texts())
		}
	}
	openWork(t, tt)
	if !hasAccess(tt, "New worktree, Isolated git worktree on a new branch, selected") {
		t.Errorf("the sheet doesn't show the default: %q", tt.Texts())
	}
	sh.workSheet.Set(false)
	advanceFrames(tt, time.Second)
	tapByLabel(t, tt, "Send message")
	if p := hub.started(t); p.WorktreeMode != "worktree" || p.WorktreePath != "" {
		t.Errorf("started in %s %q", p.WorktreeMode, p.WorktreePath)
	}
}

// Someone deletes the worktree and makes another one of its name.
func TestPhoneDoesNotStartInAWorktreeThatWasReplaced(t *testing.T) {
	hub, st, sh, tt := workPhone(t)
	made := time.Date(2026, 12, 30, 6, 0, 0, 5, time.UTC)
	st.Worktrees[0].CreatedAt = made
	openWork(t, tt)
	press(t, tt, "fix, glitched-nova/fix\n/w/fix")
	sh.workSheet.Set(false)
	advanceFrames(tt, time.Second)
	if sh.worktreeGone(st, sh.newThreadParams(st)) {
		t.Fatal("the picked worktree counts as gone")
	}
	st.Worktrees[0].Branch, st.Worktrees[0].CreatedAt = "glitched-nova/other", made.Add(time.Minute)
	st.Touch(state.DomainData)
	sendOnPhone(t, tt, sh)
	if len(hub.created) != 0 || sh.DraftText != "Audit the diff" || !tt.HasText("The worktree is gone · Supervised") {
		t.Errorf("%d threads started, draft %q, texts %q", len(hub.created), sh.DraftText, tt.Texts())
	}
	sh.DraftWork.Created = 0 // as from a pick without a time
	sh.touch()
	sendOnPhone(t, tt, sh)
	if p := hub.started(t); p.WorktreePath != "/w/fix" {
		t.Errorf("started in %q", p.WorktreePath)
	}
}

// The hub has to know whether a sandbox's branch was picked: one that was must
// be on the Git remote.
func TestPhoneSendsOnlyAPickedBranchToASandbox(t *testing.T) {
	for _, pick := range []string{"", "main", "topic", "not-listed"} {
		hub, st, sh, tt := workPhone(t)
		if pick == "not-listed" { // The sheet has the project's default even so.
			st.Projects[0].DefaultBranch = pick
		}
		sh.DraftHostID = state.CloudProviderHostID(protocol.SandboxProviderBoat)
		sh.touch()
		tt.Frame()
		if pick == "not-listed" { // Shown before it is picked, too.
			if p := sh.newThreadParams(st); p.BaseBranch != pick {
				t.Errorf("the default is shown as %q", p.BaseBranch)
			}
		}
		if pick != "" {
			openWork(t, tt)
			i := slices.IndexFunc(tt.AccessAll(), func(a ui.AccessInfo) bool { return a.Name == pick || strings.HasPrefix(a.Name, pick+", ") })
			if i < 0 {
				t.Fatalf("no branch %q: %q", pick, tt.Texts())
			}
			press(t, tt, tt.AccessAll()[i].Name)
			sh.workSheet.Set(false)
			advanceFrames(tt, time.Second)
			if !slices.ContainsFunc(tt.Texts(), func(s string) bool { return strings.Contains(s, "from "+pick) }) {
				t.Errorf("%q isn't shown: %q", pick, tt.Texts())
			}
		}
		sendOnPhone(t, tt, sh)
		if p := hub.started(t); !st.IsCloudProviderHost(p.HostID) || p.BaseBranch != pick {
			t.Errorf("%q: started on %q from %q", pick, p.HostID, p.BaseBranch)
		}
	}
}

// Without a pick in the New Captain sheet, the hub finds the branch.
func TestPhoneCaptainLeavesTheBranchToTheHub(t *testing.T) {
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	st.SandboxProviders = []protocol.SandboxProviderInfo{{ID: protocol.SandboxProviderBoat, Name: "boat.dev", Credentials: protocol.SandboxCredentialStatus{Configured: true}}}
	st.Projects = []protocol.Project{{ID: "proj-1", Name: "app", RootPath: "/srv/app", DefaultBranch: "main", RepoIdentity: "https://github.com/org/app.git"}}
	sh := NewShell()
	sh.NewCaptainHostID, sh.NewCaptainProjectID = "cloud:boat", "proj-1"
	launchMobileCaptain(st, sh)
	be.mu.Lock()
	defer be.mu.Unlock()
	for _, call := range be.rpcCalls {
		if p, ok := call.Params.(protocol.LaunchStartParams); ok && p.Captain != nil {
			if p.Captain.HostID != "cloud:boat" || p.Captain.Branch != "" {
				t.Errorf("started %+v", p.Captain)
			}
			return
		}
	}
	t.Errorf("no Captain started: %q", sh.NewCaptainError)
}

// NEW-03. The target is visible while typing. The worktree picker
// identifies the checked-out branch before a base branch is chosen.
func TestPhoneFirstMessageShowsItsDestination(t *testing.T) {
	_, _, sh, tt := workPhone(t)
	typeDraft(tt, sh, "Paint the shed")
	wantTexts(t, tt, "Prod VPS · capy-swarm", "New worktree")
	openWork(t, tt)
	wantTexts(t, tt, "topic, checked out")
}
