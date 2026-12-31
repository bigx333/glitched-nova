package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"glitched-nova/internal/daemon/githubissues"
	"glitched-nova/internal/daemon/orchestrator"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

func folderRefused(format string, args ...any) error {
	return protocol.NewRPCError(protocol.ErrCodePrecondition, fmt.Sprintf(format, args...), false)
}

// setProjectFolder has a project of this machine use the folder that its own was
// moved to, or refuses and changes nothing. What lies outside the database comes
// first and can be done again, so another try repairs one that was cut off.
func (s *Server) setProjectFolder(ctx context.Context, p protocol.ProjectSetFolderParams) (protocol.Project, error) {
	none := protocol.Project{}
	proj, err := s.store.GetProject(ctx, p.ID)
	if err != nil {
		return none, err
	}
	if proj.RootPath == "" {
		return none, folderRefused("%s has no folder on %s.", proj.Name, s.machineName(ctx, ""))
	}
	home, _ := os.UserHomeDir()
	to := expandHomePath(p.RootPath, home)
	if !filepath.IsAbs(to) {
		return none, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "Choose a folder by its full path.", false)
	}
	to = filepath.Clean(to)
	if fi, err := os.Stat(to); err != nil {
		return none, folderRefused("%s can't be opened on %s: %v", to, s.machineName(ctx, ""), errors.Unwrap(err))
	} else if !fi.IsDir() {
		return none, folderRefused("%s isn't a folder.", to)
	}
	freed, err := s.freeFolder(ctx, proj.ID, to)
	if err != nil {
		return none, err
	}
	ident, err := s.git.CheckoutIdentity(ctx, to)
	isRepo := err == nil
	if err != nil && !git.IsNotRepo(err) {
		return none, folderRefused("Git can't read %s: %v", to, err)
	}
	same := git.SameFolder(proj.RootPath, to)
	if !same {
		if err := s.sameRepository(ctx, proj, to, ident, isRepo); err != nil {
			return none, err
		}
	}

	// Halfway is worse than late.
	ctx = context.WithoutCancel(ctx)
	err = s.engine.ChangeProjectFolder(proj.ID, func() error {
		threads, err := s.store.ThreadsOfFolder(ctx, proj.ID)
		if err != nil {
			return err
		}
		threads = slices.DeleteFunc(threads, func(t protocol.Thread) bool { return t.ActiveRunID == "" && !s.engine.Working(t.ID) })
		if len(threads) > 0 {
			return folderRefused("The folder can't be changed while an agent works in the project. Stop or wait for %s.", threadNames(threads))
		}
		change := store.ProjectFolder{ID: proj.ID, Was: proj.RootPath, Is: to, Freed: freed}
		inFolder := newMove(proj.RootPath, to, same)
		change.Move = inFolder.of
		if isRepo {
			if err := s.moveWorktrees(ctx, &change, inFolder, ident); err != nil {
				return err
			}
		}
		return s.store.SetProjectFolder(ctx, change)
	})
	if errors.Is(err, orchestrator.ErrFolderInUse) {
		return none, folderRefused("Nova is just making a thread or a worktree in the project. Try again when that is done.")
	}
	if err != nil {
		return none, err
	}
	s.search.Invalidate(proj.RootPath)
	of := protocol.HintScopes{ProjectID: proj.ID}
	s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, "", of)
	s.engine.EmitHint(ctx, protocol.TableWorktrees, protocol.HintUpdate, "", of)
	s.engine.EmitHint(ctx, protocol.TableProjects, protocol.HintUpdate, proj.ID, of)
	return s.store.GetProject(ctx, proj.ID)
}

// freeFolder refuses a folder that another project has. It returns the removed
// projects that can give it up, as nothing of theirs is left.
func (s *Server) freeFolder(ctx context.Context, projectID, to string) (freed []string, err error) {
	all, err := s.store.ListProjects(ctx, true)
	if err != nil {
		return nil, err
	}
	for _, other := range all {
		if other.ID == projectID || s.isRemoteHost(other.HostID) || !git.SameFolder(other.RootPath, to) {
			continue
		}
		if other.ArchivedAt == nil {
			return nil, folderRefused("The project %s already uses %s.", other.Name, to)
		}
		threads, issues, err := s.store.ProjectHolds(ctx, other.ID)
		if err != nil {
			return nil, err
		}
		if threads+issues > 0 {
			return nil, folderRefused("%s still belongs to %s, a project that was removed but has threads or issues (%d and %d).", to, other.Name, threads, issues)
		}
		freed = append(freed, other.ID)
	}
	return freed, nil
}

// sameRepository refuses a folder that has another repository than the project,
// if the project's is known.
func (s *Server) sameRepository(ctx context.Context, proj protocol.Project, to string, ident protocol.CheckoutInfo, isRepo bool) error {
	remote := remoteKey(proj)
	root, hasRoot := strings.CutPrefix(proj.RepoIdentity, "root:")
	if remote != "" || hasRoot {
		if !isRepo {
			return folderRefused("%s isn't a Git repository, and the project %s is.", to, proj.Name)
		}
		there := remoteKey(protocol.Project{Repos: []protocol.ProjectRepo{{RemoteURL: ident.RemoteURL}}})
		if (!hasRoot || ident.RepoIdentity != "root:"+root) && (remote == "" || there != remote) {
			return folderRefused("%s has another repository than the project %s.", to, proj.Name)
		}
	}
	sync, err := s.store.GitHubSync(ctx, proj.ID)
	if errors.Is(err, store.ErrNotFound) || err == nil && !sync.Enabled {
		return nil
	}
	if err != nil {
		return err
	}
	name := ""
	if isRepo {
		origin, err := s.originOf(ctx, to)
		if err != nil {
			return folderRefused("Git can't read %s: %v", to, err)
		}
		name = plainGitHubRepo(origin)
	}
	if name == "" {
		return folderRefused("The project's issues sync with %s on GitHub, and %s has no remote called origin there.", sync.RepoName, to)
	}
	is, now, err := s.issueSync.SyncsWith(ctx, sync, name)
	if known := (*githubissues.Error)(nil); errors.As(err, &known) {
		return folderRefused("Nova can't tell if %s is the repository on GitHub that the project's issues sync with. %s", name, known.Message)
	}
	if err != nil {
		return err
	}
	if !is {
		return folderRefused("The project's issues sync with %s on GitHub, and %s belongs to %s.", sync.RepoName, to, now)
	}
	return nil
}

// moveWorktrees links Nova's worktrees of the project to the repository at its
// new place, if the one at the old place is gone or the same. It adds to change
// what is to be stored of them.
func (s *Server) moveWorktrees(ctx context.Context, change *store.ProjectFolder, inFolder folderMove, ident protocol.CheckoutInfo) error {
	all, err := s.store.ListWorktrees(ctx, protocol.WorktreeListParams{ProjectID: change.ID, IncludeArchived: true})
	if err != nil {
		return err
	}
	// The project can be a folder in the repository.
	repo := inFolder
	repo.to = ident.Path
	below, err := filepath.Rel(ident.Path, git.RealPathOfGone(change.Is))
	if err != nil {
		return err
	}
	repo.from = nil
	for _, was := range inFolder.from {
		if below == "." {
			repo.from = append(repo.from, was)
		} else if top, ok := strings.CutSuffix(was, string(filepath.Separator)+below); ok {
			repo.from = append(repo.from, top)
		}
	}
	places := map[string]string{} // of worktrees by where they were
	var moved []git.MovedWorktree
	for _, wt := range all {
		was := wt
		places[wt.Path] = wt.Path
		if _, err := os.Stat(filepath.Join(wt.RepoPath, ".git")); repo.of(wt.RepoPath) != ident.Path || err == nil && !git.SameFolder(wt.RepoPath, ident.Path) {
			continue // Its repository is still there, or was another.
		}
		wt.RepoPath = ident.Path
		// Git names it without links.
		if to := repo.of(wt.Path); to != wt.Path {
			wt.Path = git.RealPathOfGone(to)
		}
		places[was.Path] = wt.Path
		moved = append(moved, git.MovedWorktree{Was: was.Path, Is: wt.Path})
		if wt.Path != was.Path || wt.RepoPath != was.RepoPath {
			change.Worktrees = append(change.Worktrees, wt)
		}
	}
	change.Move = func(path string) string {
		if to, ok := places[path]; ok {
			return to
		}
		return inFolder.of(path)
	}
	return git.FollowRepo(ident.CommonGitDir, moved)
}

// folderMove tells where the paths in a folder are after it moved.
type folderMove struct {
	from []string // the names that the old folder had
	to   string
	same bool // The old name still leads to the folder.
}

func newMove(from, to string, same bool) folderMove {
	m := folderMove{from: []string{filepath.Clean(from)}, to: to, same: same}
	if real := git.RealPathOfGone(from); real != m.from[0] {
		m.from = append(m.from, real)
	}
	return m
}

func (m folderMove) of(path string) string {
	for at := filepath.Clean(path); ; at = filepath.Dir(at) {
		if slices.ContainsFunc(m.from, func(from string) bool { return samePath(from, at) }) || m.same && git.SameFolder(at, m.to) {
			below, err := filepath.Rel(at, filepath.Clean(path))
			if err != nil {
				return path
			}
			return filepath.Join(m.to, below)
		}
		if at == filepath.Dir(at) {
			return path
		}
	}
}

// samePath compares names. On a Mac, case doesn't tell folders apart.
func samePath(a, b string) bool {
	return a == b || runtime.GOOS == "darwin" && strings.EqualFold(a, b)
}

func threadNames(threads []protocol.Thread) string {
	const most = 3
	var names []string
	for _, t := range threads[:min(len(threads), most)] {
		names = append(names, fmt.Sprintf("%q", firstString(t.Title, t.Code, t.ID)))
	}
	if more := len(threads) - most; more > 0 {
		return fmt.Sprintf("%s and %d more", strings.Join(names, ", "), more)
	}
	return strings.Join(names, ", ")
}
