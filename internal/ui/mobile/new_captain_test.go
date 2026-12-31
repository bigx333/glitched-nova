package mobile

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// captainScene is the New Captain sheet for a sandbox that is there, or the
// sheet of its worktree and branch.
func captainScene(w float32, work bool) func(g *mobileGallery) {
	return func(g *mobileGallery) {
		g.tt.Resize(w, 844)
		for i := range g.st.Hosts {
			g.st.Hosts[i].Enabled = true
		}
		g.st.Projects = append(g.st.Projects, protocol.Project{ID: "proj-boat", HostID: "host-gal-boat", Name: "on-the-boat", RootPath: "/workspace/app", DefaultBranch: "main"})
		g.st.Worktrees = append(g.st.Worktrees, protocol.Worktree{ID: "wt-boat", HostID: "host-gal-boat", ProjectID: "proj-boat", Name: "dark-mode", Branch: "glitched-nova/dark-mode", Path: "/workspace/.worktrees/dark-mode"})
		g.st.SetHostProviders("host-gal-boat", []protocol.ProviderInfo{{ID: "claude", Available: true, Authenticated: true, Models: []protocol.ModelInfo{
			{ID: "opus", ProviderID: "claude", Name: "Claude Opus 4.6", Enabled: true, SupportsEffort: true, Speeds: []protocol.ModelSpeed{protocol.ModelSpeedFast, protocol.ModelSpeedUltrafast}},
			{ID: "haiku", ProviderID: "claude", Name: "Claude Haiku 4.5", Enabled: true, SupportsEffort: true},
		}}})
		g.sh.ActiveTab = TabAgents
		g.settle()
		openMobileNewCaptainSheet(g.st, g.sh)
		selectMobileCaptainHost(g.st, g.sh, "host-gal-boat")
		if work {
			g.sh.openWorkSheet(g.st)
		}
		g.settle()
		g.sh.captainGit.gitFolder = folderOf(g.st, "host-gal-boat", "proj-boat")
		g.sh.captainGit.projectGit.Known = true
		g.sh.captainGit.projectGit.Branches = protocol.GitBranchesResult{Current: "topic", Branches: []string{"topic", "main"}}
		g.sh.touch()
	}
}

// captainPhone shows the New Captain sheet. "box" is a sandbox with a project
// and a worktree, and a new cloud sandbox can clone proj-1.
func captainPhone(t *testing.T) (*gitHub, *state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	hub, st := newGitHub()
	hub.branches = protocol.GitBranchesResult{Current: "topic", Branches: []string{"topic", "main"}}
	st.Hosts = append(st.Hosts, protocol.Host{ID: "box", Name: "box", Kind: protocol.HostKindSandbox, Status: protocol.HostStatusOnline, Enabled: true})
	st.Sandboxes = append(st.Sandboxes, protocol.SandboxInstance{ID: "box", HostID: "box", ProviderID: protocol.SandboxProviderDocker, State: "running"})
	st.SandboxProviders = []protocol.SandboxProviderInfo{{ID: protocol.SandboxProviderBoat, Name: "boat.dev", Credentials: protocol.SandboxCredentialStatus{Configured: true}}}
	st.Projects[0].RepoIdentity = "https://github.com/acme/app.git"
	st.Projects = append(st.Projects, protocol.Project{ID: "in-box", HostID: "box", Name: "in-box", RootPath: "/w/app", DefaultBranch: "main"})
	st.Worktrees = []protocol.Worktree{{ID: "wt-1", HostID: "box", ProjectID: "in-box", Name: "fix", Branch: "glitched-nova/fix", Path: "/w/fix"}}
	sh := NewShell()
	sh.ActiveTab = TabAgents
	tt := newPhoneTester(t, st, sh)
	tt.Resize(390, 2400) // all of the sheet
	openMobileNewCaptainSheet(st, sh)
	advanceFrames(tt, time.Second)
	return hub, st, sh, tt
}

func launchedCaptain(t *testing.T, hub *gitHub, tt *ui.Tester) protocol.CaptainCreateParams {
	t.Helper()
	press(t, tt, "Launch Captain")
	advanceFrames(tt, time.Second)
	hub.mu.Lock()
	defer hub.mu.Unlock()
	for _, c := range hub.rpcCalls {
		if p, ok := c.Params.(protocol.LaunchStartParams); ok && p.Captain != nil {
			return *p.Captain
		}
	}
	t.Fatalf("nothing was launched; texts=%q", tt.Texts())
	return protocol.CaptainCreateParams{}
}

func TestNewCaptainSettings(t *testing.T) {
	const cloud = "Worktree and branch, New sandbox"
	const box = "Worktree and branch, New worktree"
	for _, tc := range []struct {
		name string
		tap  []string
		want protocol.CaptainCreateParams
	}{
		{"as it opens", nil, protocol.CaptainCreateParams{HostID: "cloud:boat", WorktreeMode: "worktree", Effort: "medium", Speed: protocol.ModelSpeedStandard}},
		{"effort, speed and branch", []string{"High", "Fast", cloud, "topic, checked out"},
			protocol.CaptainCreateParams{HostID: "cloud:boat", WorktreeMode: "worktree", Branch: "topic", Effort: "high", Speed: "fast"}},
		{"a sandbox", []string{"Host box"}, protocol.CaptainCreateParams{HostID: "box", WorktreeMode: "worktree", Branch: "main"}},
		{"its checkout", []string{"Host box", box, "Current checkout, Edit directly in the project's active working tree"},
			protocol.CaptainCreateParams{HostID: "box", WorktreeMode: "checkout"}},
		{"its worktree", []string{"Host box", box, "fix, glitched-nova/fix\n/w/fix"},
			protocol.CaptainCreateParams{HostID: "box", WorktreeMode: "existing_worktree", WorktreePath: "/w/fix"}},
		{"a pick counts for its machine only", []string{cloud, "topic, checked out", "Close", "Host box"},
			protocol.CaptainCreateParams{HostID: "box", WorktreeMode: "worktree", Branch: "main"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub, _, sh, tt := captainPhone(t)
			for _, label := range tc.tap {
				if label == "Close" {
					sh.workSheet.Set(false)
				} else {
					press(t, tt, label)
				}
				advanceFrames(tt, time.Second)
			}
			sh.workSheet.Set(false)
			advanceFrames(tt, time.Second)
			got := launchedCaptain(t, hub, tt)
			if got.HostID != tc.want.HostID || got.WorktreeMode != tc.want.WorktreeMode || got.WorktreePath != tc.want.WorktreePath || got.Branch != tc.want.Branch {
				t.Errorf("works in %+v, want %+v", got, tc.want)
			}
			if tc.want.Effort != "" && (got.Effort != tc.want.Effort || got.Speed != tc.want.Speed) {
				t.Errorf("effort %q, speed %q", got.Effort, got.Speed)
			}
			if got.PermissionMode != protocol.PermissionFullAccess {
				t.Errorf("access %q", got.PermissionMode)
			}
			if sh.DraftWork != (WorkPick{}) || sh.DraftEffort != "" || sh.DraftSpeed != "" {
				t.Errorf("the new chat was changed: %+v", sh.picks())
			}
		})
	}
}

// Git can't make a worktree in a folder without a repository.
func TestNewCaptainWithoutRepository(t *testing.T) {
	hub, _, _, tt := captainPhone(t)
	hub.branches = protocol.GitBranchesResult{Current: "main"}
	press(t, tt, "Host box")
	advanceFrames(tt, time.Second)
	if got := launchedCaptain(t, hub, tt); got.WorktreeMode != "checkout" {
		t.Errorf("works in a %q", got.WorktreeMode)
	}
}

// A Captain doesn't start elsewhere unseen when its worktree goes.
func TestNewCaptainWorktreeGone(t *testing.T) {
	_, st, sh, tt := captainPhone(t)
	press(t, tt, "Host box")
	advanceFrames(tt, time.Second)
	sh.newCaptainWork(st).edit(st, func(w *WorkPick) { w.Mode, w.Path = "existing_worktree", "/w/fix" })
	st.Worktrees = nil
	st.Touch(state.DomainThreads, state.DomainData)
	advanceFrames(tt, time.Second)
	if !tt.HasText("The worktree is gone") {
		t.Errorf("texts=%q", tt.Texts())
	}
	if a, ok := tt.AccessByRole(ui.RoleButton, "Launch Captain"); !ok || !a.Disabled {
		t.Errorf("Launch Captain is there: %v, and can be pressed", ok)
	}
	press(t, tt, "Worktree and branch, The worktree is gone")
	advanceFrames(tt, time.Second)
	if p := sh.newCaptainParams(st); p.WorktreeMode != "worktree" {
		t.Errorf("then it works in a %q", p.WorktreeMode)
	}
}

// The sheet launches what it shows: another model may lack the effort and speed.
func TestNewCaptainFitsItsModel(t *testing.T) {
	hub, st, sh, tt := captainPhone(t)
	press(t, tt, "Fast")
	sh.NewCaptainEffort = "none-such"
	advanceFrames(tt, time.Second)
	press(t, tt, "Model X, "+mobileModelRowSubtitle(st, "", protocol.ModelInfo{ID: "x", ProviderID: "codex"}))
	advanceFrames(tt, time.Second)
	if got := launchedCaptain(t, hub, tt); got.ModelID != "x" || got.Effort != protocol.EffortMedium || got.Speed != protocol.ModelSpeedStandard {
		t.Errorf("launched %q with effort %q and speed %q", got.ModelID, got.Effort, got.Speed)
	}
}
