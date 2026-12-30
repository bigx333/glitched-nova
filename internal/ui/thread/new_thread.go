package thread

import (
	"cmp"
	"context"
	"strings"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// ProjectGit is what git.branches says of a project's folder. The zero value
// means that it hasn't been asked.
type ProjectGit struct {
	Branches protocol.GitBranchesResult
	Known    bool
	// OneFolder is set when Git can't make a worktree: the folder has no
	// repository, or one without a commit.
	OneFolder bool
}

// LookUpProjectGit asks the machine of a project about its folder.
func LookUpProjectGit(ctx context.Context, backend state.Backend, hostID, root string) ProjectGit {
	var g ProjectGit
	err := backend.Call(ctx, protocol.MethodGitBranches, protocol.GitStatusParams{HostID: hostID, WorktreePath: root}, &g.Branches)
	if err != nil {
		text := strings.ToLower(err.Error())
		// Since 2.56, git says the second of a .git file that leads nowhere.
		g.OneFolder = strings.Contains(text, "not a git repository") || strings.Contains(text, "gitfile does not point to a valid repository")
		return g
	}
	g.Known = true
	g.OneFolder = g.Branches.Current != "" && len(g.Branches.Branches) == 0
	return g
}

// NewThreadParams completes p, which has what was picked for a new thread. The
// model, effort and access that weren't picked are those of the preferences. A
// project's work goes to a new worktree, and other work to a scratch folder.
// The desktop and the phone both start their threads with this.
func NewThreadParams(st *state.AppState, p protocol.ThreadCreateParams, git ProjectGit) protocol.ThreadCreateParams {
	def := computeComposerDefaults(composerDefaultsSnapshot{HostID: p.HostID}, st, "")
	if p.ProviderID == "" && p.ModelID == "" {
		p.ProviderID, p.ModelID = def.ProviderID, def.ModelID
	}
	p.Kind = cmp.Or(p.Kind, protocol.ThreadKindThread)
	p.Effort = cmp.Or(p.Effort, def.Effort)
	p.PermissionMode = cmp.Or(p.PermissionMode, def.PermissionMode)

	if p.ProjectID == "" {
		p.WorktreeMode, p.WorktreePath, p.BaseBranch = "scratch", "", ""
		return p
	}
	if p.WorktreeMode == "" || p.WorktreeMode == "scratch" {
		p.WorktreeMode = def.RunOn
	}
	cloud := st.IsCloudProviderHost(p.HostID)
	if git.OneFolder && !cloud && p.WorktreeMode == "worktree" {
		p.WorktreeMode = "checkout"
	}
	// The hub looks for a sandbox's branch on the Git remote, not in this list.
	if cloud && p.BaseBranch == "" || !cloud && p.WorktreeMode == "worktree" {
		for _, proj := range st.ProjectsForHost(p.HostID) {
			// Without a branch, the hub finds the default one itself.
			if proj.ID == p.ProjectID && (git.Known || proj.DefaultBranch != "") {
				p.BaseBranch = newWorktreeBase(st, proj.DefaultBranch, p.BaseBranch, git.Branches, git.Known)
			}
		}
	}
	return p
}
