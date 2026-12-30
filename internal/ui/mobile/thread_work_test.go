package mobile

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// threadWorkScene is a chat in a worktree, with the sheet that switches its
// branch if open.
func threadWorkScene(w, h float32, open bool) func(g *mobileGallery) {
	return func(g *mobileGallery) {
		workScene(w, h, "")(g)
		g.sh.workSheet.Set(false)
		proj := g.st.Projects[0]
		g.st.UpdateThreadCopies(galChat, func(th *protocol.Thread) {
			th.ProjectID, th.WorktreeMode, th.WorktreePath, th.Branch = proj.ID, "worktree", g.st.Worktrees[0].Path, g.st.Worktrees[0].Branch
		})
		g.sh.openThread(g.st, galChat)
		g.settle()
		if !open {
			return
		}
		at, _ := threadWorkOf(g.st, galChat)
		u := perHub(g.sh, newThreadWorkUI)
		git := threadGit{folder: at.folder}
		git.Known, git.fresh = true, true
		git.Branches = protocol.GitBranchesResult{Current: "glitched-nova/dark-mode", Branches: []string{"glitched-nova/dark-mode", "main", "feature/a-long-name-for-a-branch"}}
		u.git.Set(&git)
		u.thread = galChat
		u.sheet.Set(true)
		g.settle()
	}
}

type workHub struct {
	*gitHub
	checkedOut []protocol.GitCheckoutParams
	refuses    error
	worktrees  []protocol.Worktree
}

func (b *workHub) Call(ctx context.Context, method string, params, result any) error {
	if method == protocol.MethodGitCheckout {
		b.checkedOut = append(b.checkedOut, params.(protocol.GitCheckoutParams))
		return b.refuses
	}
	if method == protocol.MethodWorktreeList {
		return copyJSON(protocol.WorktreeListResult{Worktrees: b.worktrees}, result)
	}
	return b.gitHub.Call(ctx, method, params, result)
}

// threadWorkPhone shows th-1, which works in the checkout of proj-1 on main.
func threadWorkPhone(t *testing.T) (*workHub, *state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	git, st, sh, tt := workPhone(t)
	hub := &workHub{gitHub: git, worktrees: st.Worktrees}
	st.Backend = hub
	hub.branches.Current = "main"
	messagesLoaded(st, sh, "th-1")
	st.UpdateThreadCopies("th-1", func(th *protocol.Thread) {
		th.ProjectID, th.WorktreeMode, th.WorktreePath, th.Branch = "proj-1", "checkout", "", "main"
	})
	sh.openThread(st, "th-1")
	advanceFrames(tt, time.Second)
	return hub, st, sh, tt
}

func TestPhoneSwitchesTheBranchOfAThread(t *testing.T) {
	hub, st, sh, tt := threadWorkPhone(t)
	if !tt.HasText("Current checkout · main") {
		t.Fatalf("the chat doesn't say where it works: %q", tt.Texts())
	}
	openWork(t, tt)
	if !hasAccess(tt, "main, default, selected") {
		t.Errorf("the branch isn't marked: %q", tt.Texts())
	}
	press(t, tt, "topic")
	want := protocol.GitCheckoutParams{WorktreePath: "/srv/repos/capy-swarm", ThreadID: "th-1", Branch: "topic"}
	if !slices.Equal(hub.checkedOut, []protocol.GitCheckoutParams{want}) || !tt.HasText("Current checkout · topic") || sh.anySheetOpen() {
		t.Fatalf("checked out %+v, texts %q", hub.checkedOut, tt.Texts())
	}

	hub.branches.Current = "topic"
	hub.refuses = errors.New("local changes would be overwritten")
	openWork(t, tt)
	press(t, tt, "glitched-nova/old")
	if th, _ := st.FindThread("th-1"); th.Branch != "topic" || !hasToast(st, "Could not switch to glitched-nova/old") {
		t.Errorf("shows %q, toasts %+v", th.Branch, st.Toasts)
	}
}

func TestPhoneMovesAThreadToAWorktree(t *testing.T) {
	hub, st, _, tt := threadWorkPhone(t)
	openWork(t, tt)
	press(t, tt, "Current checkout, Edit directly in the project's active working tree, selected")
	if len(hub.updated) != 0 {
		t.Fatalf("moved to where it is: %+v", hub.updated)
	}
	openWork(t, tt)
	if tt.HasText("archived") || tt.HasText("other") {
		t.Errorf("offers a worktree that it can't use: %q", tt.Texts())
	}
	press(t, tt, "fix, glitched-nova/fix\n/w/fix")
	if len(hub.updated) != 1 {
		t.Fatalf("sent %+v", hub.updated)
	}
	if p := hub.updated[0]; *p.ProjectID != "proj-1" || *p.WorktreeMode != "existing_worktree" || *p.WorktreePath != "/w/fix" || *p.BaseBranch != "glitched-nova/fix" {
		t.Errorf("sent %+v", p)
	}
	if !tt.HasText("fix · glitched-nova/fix") {
		t.Errorf("the chat doesn't say where it works: %q", tt.Texts())
	}

	// In a worktree of its own there is no other new one to have.
	st.UpdateThreadCopies("th-1", func(th *protocol.Thread) { th.WorktreeMode = "worktree" })
	advanceFrames(tt, time.Second)
	openWork(t, tt)
	if tt.HasText("New worktree") || !hasAccess(tt, "fix, glitched-nova/fix\n/w/fix, selected") {
		t.Errorf("texts %q", tt.Texts())
	}
}

func TestPhoneThreadWorkFollowsTheThread(t *testing.T) {
	hub, st, sh, tt := threadWorkPhone(t)
	openWork(t, tt)
	hub.branches = protocol.GitBranchesResult{Current: "there", Branches: []string{"there"}}
	st.UpdateThreadCopies("th-1", func(th *protocol.Thread) {
		th.WorktreeMode, th.WorktreePath, th.Branch = "existing_worktree", "/w/fix", "there"
	})
	advanceFrames(tt, time.Second)
	if last := hub.asked[len(hub.asked)-1]; last.WorktreePath != "/w/fix" || tt.HasText("topic") || !hasAccess(tt, "there, selected") {
		t.Errorf("asked about %+v, texts %q", last, tt.Texts())
	}

	// The hub keeps a managed subagent in its folder.
	st.UpdateThreadCopies("th-1", func(th *protocol.Thread) { th.Subagent = &protocol.SubagentSummary{} })
	advanceFrames(tt, time.Second)
	if tt.HasText("Work in") || tt.HasText("Existing worktrees") || !tt.HasText("there") {
		t.Errorf("texts %q", tt.Texts())
	}

	sh.startNewThread(st)
	advanceFrames(tt, time.Second)
	if sh.anySheetOpen() {
		t.Error("the sheet outlived its chat")
	}
}

func TestPhoneSaysWhyThereAreNoBranches(t *testing.T) {
	hub, st, _, tt := threadWorkPhone(t)
	hub.err = errors.New("fatal: not a git repository")
	openWork(t, tt)
	if !tt.HasText("The folder has no Git repository, or one without a commit.") || tt.HasText("New worktree") {
		t.Errorf("texts %q", tt.Texts())
	}
	st.UpdateThreadCopies("th-1", func(th *protocol.Thread) { th.ProjectID, th.WorktreeMode, th.Branch = "", "scratch", "" })
	advanceFrames(tt, time.Second)
	if hasAccess(tt, "Worktree and branch ") || tt.HasText("Work in") {
		t.Errorf("a scratch chat has nothing to switch: %q", tt.Texts())
	}
}

// Only the answer to the last question counts.
func TestPhoneThreadWorkAsksGitAgain(t *testing.T) {
	hub, st, sh, tt := threadWorkPhone(t)
	u := perHub(sh, newThreadWorkUI)
	folder := projectFolder{"hub-vps-1", "", "/srv/repos/capy-swarm"}
	hub.during = func() {
		hub.branches = protocol.GitBranchesResult{Current: "newer", Branches: []string{"newer"}}
		u.ask(st, folder)
	}
	hub.branches = protocol.GitBranchesResult{Current: "older", Branches: []string{"older"}}
	u.ask(st, folder)
	advanceFrames(tt, time.Second)
	if got := u.git.Peek(); got.asking || got.Branches.Current != "newer" {
		t.Errorf("Git says %+v", got)
	}
}

func TestPhoneThreadWorkWakesWithItsMachine(t *testing.T) {
	hub, st, _, tt := threadWorkPhone(t)
	st.Threads[0].HostID, st.Threads[0].WorktreePath = "host-boat-1", "/w/far"
	st.Sandboxes[0].State = "stopped"
	st.Touch(state.DomainThreads, state.DomainData)
	advanceFrames(tt, time.Second)
	hub.asked = nil
	openWork(t, tt)
	if len(hub.asked) != 0 || !tt.HasText("The machine is asleep, so its branches can't be listed.") {
		t.Fatalf("asked %+v, texts %q", hub.asked, tt.Texts())
	}
	st.Sandboxes[0].State = "running"
	st.Touch(state.DomainData)
	advanceFrames(tt, time.Second)
	if len(hub.asked) != 1 || hub.asked[0].HostID != "host-boat-1" || !hasAccess(tt, "main, default, selected") {
		t.Errorf("asked %+v, texts %q", hub.asked, tt.Texts())
	}
}

func TestThreadMenuMovesToAWorktreeOfAnotherProject(t *testing.T) {
	hub, st, sh, tt := threadWorkPhone(t)
	st.Projects = append(st.Projects, protocol.Project{ID: "proj-2", Name: "second", RootPath: "/srv/second"})
	sh.openThreadMenu(st, "th-1")
	advanceFrames(tt, time.Second)
	pressRow(t, tt, "Move to Project")
	press(t, tt, "second")
	press(t, tt, "other, /w/other")
	if len(hub.updated) != 1 || *hub.updated[0].ProjectID != "proj-2" || *hub.updated[0].WorktreePath != "/w/other" || *hub.updated[0].WorktreeMode != "existing_worktree" {
		t.Errorf("sent %+v", hub.updated)
	}
}

// If Git can't be asked again, the branch of the thread counts, not the last
// answer.
func TestPhoneThreadWorkMarksNoOldBranch(t *testing.T) {
	hub, st, _, tt := threadWorkPhone(t)
	openWork(t, tt)
	hub.err = errors.New("timed out")
	st.UpdateThreadCopies("th-1", func(th *protocol.Thread) { th.Branch = "topic" })
	advanceFrames(tt, time.Second)
	if !hasAccess(tt, "topic, selected") || !hasAccess(tt, "main, default") {
		t.Errorf("texts %q", tt.Texts())
	}
}
