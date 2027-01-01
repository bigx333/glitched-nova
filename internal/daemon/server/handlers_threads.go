package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/orchestrator"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/runtime/workspace"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// --- 2. project.* ---

func (s *Server) handleProjectRPC(ctx context.Context, req protocol.Request) (any, error) {
	switch req.Method {
	case protocol.MethodProjectList:
		p, err := decodeParams[protocol.ProjectListParams](req.Params)
		if err != nil {
			return nil, err
		}
		if s.isRemoteHost(p.HostID) {
			hostID := p.HostID
			p.HostID = hosts.LocalHostIDAlias
			var remote protocol.ProjectListResult
			if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodProjectList, p, &remote); err != nil {
				return nil, err
			}
			s.recordOldCopies(ctx, hostID, remote.Projects)
			for i := range remote.Projects {
				remote.Projects[i].HostID = hostID
				s.rememberRemoteProject(remote.Projects[i].ID, hostID)
			}
			return remote, nil
		}
		var answered []string
		var elsewhere []protocol.Project
		if strings.TrimSpace(p.HostID) == "" {
			answered = []string{}
			for _, h := range s.onlineRemoteHosts(ctx) {
				var remote protocol.ProjectListResult
				rp := p
				rp.HostID = hosts.LocalHostIDAlias
				if perr := s.proxyTypedRPC(ctx, h.ID, protocol.MethodProjectList, rp, &remote); perr == nil {
					answered = append(answered, h.ID)
					s.recordOldCopies(ctx, h.ID, remote.Projects)
					for i := range remote.Projects {
						remote.Projects[i].HostID = h.ID
						s.rememberRemoteProject(remote.Projects[i].ID, h.ID)
					}
					if !p.IncludeArchived {
						s.keepSandboxProjects(ctx, h, remote.Projects)
					}
					elsewhere = append(elsewhere, remote.Projects...)
				}
			}
		}
		// Read after the copies are recorded, so that it has them all as places.
		all, err := s.store.ListProjects(ctx, true)
		if err != nil {
			return nil, err
		}
		elsewhere = ownProjects(all, elsewhere)
		projects := []protocol.Project{}
		for _, proj := range all {
			if proj.ArchivedAt == nil || p.IncludeArchived {
				proj.HostID = cmp.Or(proj.HostID, hosts.LocalHostIDAlias)
				projects = append(projects, proj)
			}
		}
		return protocol.ProjectListResult{Projects: append(projects, elsewhere...), Answered: answered}, nil

	case protocol.MethodProjectGet:
		p, err := decodeParams[protocol.IDParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveProjectHost(ctx, p.ID); hostID != "" {
			var remote protocol.Project
			if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodProjectGet, p, &remote); err != nil {
				return nil, err
			}
			remote.HostID = hostID
			s.rememberRemoteProject(remote.ID, hostID)
			return remote, nil
		}
		return s.store.GetProject(ctx, p.ID)

	case protocol.MethodProjectCreate:
		p, err := decodeParams[protocol.ProjectCreateParams](req.Params)
		if err != nil {
			return nil, err
		}
		if s.isRemoteHost(p.HostID) {
			hostID := p.HostID
			p.HostID = ""
			var remote protocol.Project
			if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodProjectCreate, p, &remote); err != nil {
				return nil, err
			}
			remote.HostID = hostID
			s.rememberRemoteProject(remote.ID, hostID)
			return remote, nil
		}
		defer s.engine.UseFolders()()
		if strings.TrimSpace(p.RootPath) != "" {
			homePath, _ := os.UserHomeDir()
			p.RootPath = expandHomePath(p.RootPath, homePath)
		}
		if p.RootPath = strings.TrimSpace(p.RootPath); p.RootPath != "" {
			if err := s.unusedFolder(ctx, p.RootPath); err != nil {
				return nil, err
			}
			if !p.InitGit {
				if err := s.openableFolder(ctx, p.RootPath); err != nil {
					return nil, err
				}
			}
		}
		if p.InitGit && p.RootPath != "" {
			if err := os.MkdirAll(p.RootPath, 0o755); err != nil {
				return nil, protocol.NewRPCError(protocol.ErrCodeFSError, fmt.Sprintf("create project folder %s: %v", p.RootPath, err), false)
			}
			if _, statErr := os.Stat(filepath.Join(p.RootPath, ".git")); os.IsNotExist(statErr) && s.git != nil {
				if _, _, initErr := s.git.Run(ctx, p.RootPath, git.PriorityInteractive, nil, "init", "-b", "main"); initErr != nil {
					if _, _, fallbackErr := s.git.Run(ctx, p.RootPath, git.PriorityInteractive, nil, "init"); fallbackErr != nil {
						return nil, fallbackErr
					}
				}
			}
		}
		if p.DefaultBranch == "" && p.RootPath != "" && s.git != nil {
			if info, cerr := s.git.CheckoutIdentity(ctx, p.RootPath); cerr == nil && info.DefaultBranch != "" {
				p.DefaultBranch = info.DefaultBranch
			}
		}
		proj, err := s.store.CreateProject(ctx, p)
		if err != nil {
			return nil, err
		}
		if proj.RootPath != "" && s.git != nil {
			if info, cerr := s.git.CheckoutIdentity(ctx, proj.RootPath); cerr == nil {
				if info.RepoIdentity != "" {
					_ = s.store.TouchProject(ctx, proj.ID, info.RepoIdentity)
					proj.RepoIdentity = info.RepoIdentity
				}
				if info.RemoteURL != "" || info.RepoFullName != "" || strings.TrimSpace(p.RepoURL) != "" {
					remoteURL := firstNonEmpty(info.RemoteURL, strings.TrimSpace(p.RepoURL))
					repoFullName := info.RepoFullName
					if repoFullName == "" && remoteURL != "" {
						if full, ok := git.NormalizeGitHubShorthand(remoteURL); ok {
							repoFullName = full
						}
					}
					saved, rerr := s.store.UpsertProjectRepo(ctx, protocol.ProjectRepo{
						ProjectID:    proj.ID,
						Name:         proj.Name,
						RepoFullName: repoFullName,
						LocalPath:    proj.RootPath,
						RemoteURL:    remoteURL,
						BaseBranch:   firstNonEmpty(info.DefaultBranch, info.Branch, proj.DefaultBranch),
						Mode:         "worktree",
					})
					if rerr == nil {
						proj.Repos = append(proj.Repos, saved)
					}
				}
			}
		}
		if repoURL := strings.TrimSpace(p.RepoURL); repoURL != "" && proj.RepoIdentity == "" {
			_ = s.store.TouchProject(ctx, proj.ID, repoURL)
			proj.RepoIdentity = protocol.WithoutLogin(repoURL)
		}
		s.engine.EmitHint(ctx, protocol.TableProjects, protocol.HintInsert, proj.ID, protocol.HintScopes{ProjectID: proj.ID})
		return proj, nil

	case protocol.MethodProjectUpdate:
		p, err := decodeParams[protocol.ProjectUpdateParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveProjectHost(ctx, p.ID); hostID != "" {
			var remote protocol.Project
			if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodProjectUpdate, p, &remote); err != nil {
				return nil, err
			}
			remote.HostID = hostID
			return remote, nil
		}
		proj, err := s.store.UpdateProject(ctx, p)
		if err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableProjects, protocol.HintUpdate, proj.ID, protocol.HintScopes{ProjectID: proj.ID})
		return proj, nil

	case protocol.MethodProjectSetFolder:
		p, err := decodeParams[protocol.ProjectSetFolderParams](req.Params)
		if err != nil {
			return nil, err
		}
		if copies, err := s.store.ProjectCopiesNamed(ctx, p.ID); err != nil {
			return nil, err
		} else if len(copies) > 0 {
			return nil, folderRefused("Nova made this copy of the project, so its folder can't be changed.")
		}
		if hostID := s.resolveProjectHost(ctx, p.ID); hostID != "" {
			var remote protocol.Project
			if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodProjectSetFolder, p, &remote); err != nil {
				return nil, err
			}
			remote.HostID = hostID
			return remote, nil
		}
		return s.setProjectFolder(ctx, p)

	case protocol.MethodProjectDelete:
		p, err := decodeParams[protocol.IDParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveProjectHost(ctx, p.ID); hostID != "" {
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodProjectDelete, p)
		}
		if err := s.issueSync.Archive(ctx, p.ID); err != nil {
			return nil, err
		}
		// It is gone now, also for a client that has left.
		s.engine.EmitHint(context.WithoutCancel(ctx), protocol.TableProjects, protocol.HintDelete, p.ID, protocol.HintScopes{ProjectID: p.ID})
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodProjectRestore:
		p, err := decodeParams[protocol.IDParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveProjectHost(ctx, p.ID); hostID != "" {
			var remote protocol.Project
			if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodProjectRestore, p, &remote); err != nil {
				return nil, err
			}
			remote.HostID = hostID
			return remote, nil
		}
		defer s.engine.UseFolders()()
		proj, err := s.store.RestoreProject(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableProjects, protocol.HintUpdate, proj.ID, protocol.HintScopes{ProjectID: proj.ID})
		return proj, nil

	case protocol.MethodProjectFindCheckout:
		p, err := decodeParams[protocol.ProjectFindCheckoutsParams](req.Params)
		if err != nil {
			return nil, err
		}
		if s.isRemoteHost(p.HostID) {
			hostID := p.HostID
			p.HostID = ""
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodProjectFindCheckout, p)
		}
		homePath, _ := os.UserHomeDir()
		if len(p.SearchRoots) == 0 {
			p.SearchRoots = s.defaultProjectQuickRoots(ctx, homePath)
			if p.MaxDepth <= 0 {
				p.MaxDepth = 3
			}
		} else {
			expanded := make([]string, 0, len(p.SearchRoots))
			for _, root := range p.SearchRoots {
				if r := expandHomePath(root, homePath); r != "" {
					expanded = append(expanded, r)
				}
			}
			p.SearchRoots = expanded
		}
		checkouts, err := s.worktrees.FindCheckouts(ctx, p.SearchRoots, p.RepoFilter, p.MaxDepth)
		if err != nil {
			return nil, err
		}
		return protocol.ProjectFindCheckoutsResult{Checkouts: checkouts}, nil

	case protocol.MethodProjectClone:
		p, err := decodeParams[protocol.ProjectCloneParams](req.Params)
		if err != nil {
			return nil, err
		}
		if create := p.CreateProject; create != nil {
			p.CreateProject = nil
			res, err := s.cloneAndCreateProject(ctx, p, *create)
			if rpc := (*protocol.RPCError)(nil); errors.As(err, &rpc) && rpc.Code == protocol.ErrCodeGitError {
				err = cloneFailure(err)
			}
			return res, err
		}
		launchID := strings.TrimSpace(p.LaunchID)
		remoteURL := git.NormalizeCloneURL(p.RemoteURL)
		p.RemoteURL = remoteURL
		if s.isRemoteHost(p.HostID) {
			hostID := p.HostID
			p.HostID = ""
			p.LaunchID = ""
			urlSecrets := git.URLSecrets(remoteURL)
			if launchID != "" {
				s.emitSetupProgress(launchID, "clone_repo", "Cloning repository", fmt.Sprintf("Cloning %s…", git.RedactURL(remoteURL)), "running", "")
			}
			res, perr := s.hosts.ProxyRPC(ctx, hostID, protocol.MethodProjectClone, p)
			if perr != nil {
				perr = scrubbedRPCError(s.asUnreached(hostID, perr), urlSecrets...)
				if launchID != "" {
					s.emitSetupProgress(launchID, "clone_repo", "Cloning repository", "", "error", perr.Error())
				}
				return nil, perr
			}
			if launchID != "" {
				s.emitSetupProgress(launchID, "clone_repo", "Cloning repository", "Repository cloned", "done", "")
			}
			return res, nil
		}
		if remoteURL == "" {
			return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "remoteUrl is required", false)
		}
		p.Branch = strings.TrimSpace(p.Branch)
		for name, val := range map[string]string{"remoteUrl": remoteURL, "branch": p.Branch} {
			if strings.HasPrefix(val, "-") {
				return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, name+" must not start with '-'", false)
			}
		}
		homePath, _ := os.UserHomeDir()
		target := expandHomePath(p.TargetDir, homePath)
		if target == "" {
			prefs, _ := s.store.GetPreferences(ctx)
			base := firstNonEmpty(
				expandHomePath(p.BaseDir, homePath),
				expandHomePath(prefs.CloneFolder, homePath),
				filepath.Join(s.cfg.DataDir, workspace.ClonesDirName),
			)
			target = filepath.Join(base, firstNonEmpty(protocol.RepoName(remoteURL), "repo"))
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return nil, protocol.NewRPCError(protocol.ErrCodeFSError, fmt.Sprintf("create destination parent %s: %v", filepath.Dir(target), err), false)
		}
		if fi, statErr := os.Stat(target); statErr == nil {
			nonEmpty := !fi.IsDir()
			if fi.IsDir() {
				if entries, readErr := os.ReadDir(target); readErr == nil && len(entries) > 0 {
					nonEmpty = true
				}
			}
			if nonEmpty {
				return nil, protocol.NewRPCError(
					protocol.ErrCodeAlreadyExists,
					fmt.Sprintf("destination folder %s already exists — choose another folder or link it directly", target),
					false,
				)
			}
		}
		args := []string{"clone"}
		if p.Branch != "" {
			args = append(args, "--branch", p.Branch)
		}
		args = append(args, "--", remoteURL, target)
		urlSecrets := git.URLSecrets(remoteURL)
		s.emitSetupProgress(launchID, "clone_repo", "Cloning repository", fmt.Sprintf("Cloning %s…", git.RedactURL(remoteURL)), "running", "")
		_, targetErr := os.Lstat(target)
		_, _, err = s.git.Run(git.Asked(ctx), "", git.PriorityInteractive, nil, args...)
		if err == nil && p.NoTag && p.Branch != "" {
			// Git takes a tag for --branch too, and then checks out no branch.
			if _, headErr := s.git.RunText(ctx, target, git.PriorityInteractive, nil, "symbolic-ref", "HEAD"); headErr != nil {
				err = fmt.Errorf("remote branch %s not found: %w", p.Branch, headErr)
			}
		}
		if err != nil {
			// A clone that was cut short leaves a folder that would be in the
			// way of the next one.
			if os.IsNotExist(targetErr) {
				_ = os.RemoveAll(target)
			}
			rpcErr := scrubbedRPCError(err, urlSecrets...)
			s.emitSetupProgress(launchID, "clone_repo", "Cloning repository", "", "error", rpcErr.Message)
			return nil, rpcErr
		}
		checkout, _ := s.git.CheckoutIdentity(ctx, target)
		s.emitSetupProgress(launchID, "clone_repo", "Cloning repository", "Repository cloned", "done", "")
		return protocol.ProjectCloneResult{Path: target, Checkout: checkout}, nil

	case protocol.MethodProjectSearchGitHub:
		p, err := decodeParams[protocol.ProjectSearchGitHubParams](req.Params)
		if err != nil {
			return nil, err
		}
		var search bool
		if p.Query, search = git.GitHubSearchText(p.Query); !search {
			p.Query = ""
			var res protocol.ProjectSearchGitHubResult // How gh is there, but no repository.
			err := s.callLocal(ctx, req.Method, p, &res)
			res.Repos = []protocol.GitHubRepo{}
			return res, err
		}
		if s.isRemoteHost(p.HostID) {
			hostID := p.HostID
			rp := p
			rp.HostID = ""
			var remote protocol.ProjectSearchGitHubResult
			if perr := s.proxyTypedRPC(ctx, hostID, protocol.MethodProjectSearchGitHub, rp, &remote); perr == nil && remote.GHAvailable && remote.GHAuthenticated {
				return remote, nil
			}
		}
		if s.pulls == nil {
			return protocol.ProjectSearchGitHubResult{
				Repos:       []protocol.GitHubRepo{},
				GHAvailable: false,
				Error:       "GitHub CLI (gh) is not installed. Install gh or paste a Git URL.",
			}, nil
		}
		return s.pulls.SearchGitHubRepos(ctx, p.Query, p.Limit)

	case protocol.MethodProjectBrowseDirs:
		p, err := decodeParams[protocol.ProjectBrowseDirsParams](req.Params)
		if err != nil {
			return nil, err
		}
		if s.isRemoteHost(p.HostID) {
			hostID := p.HostID
			p.HostID = ""
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodProjectBrowseDirs, p)
		}
		homePath, _ := os.UserHomeDir()
		dir := expandHomePath(p.Path, homePath)
		if dir == "" {
			dir = homePath
			if dir == "" {
				dir = "/"
			}
		}
		if !filepath.IsAbs(dir) {
			if abs, aerr := filepath.Abs(dir); aerr == nil {
				dir = abs
			}
		}
		dir = filepath.Clean(dir)

		dirEntries, readErr := os.ReadDir(dir)
		if readErr != nil {
			if os.IsNotExist(readErr) {
				return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, fmt.Sprintf("directory not found: %s", dir), false)
			}
			return nil, protocol.NewRPCError(protocol.ErrCodeFSError, fmt.Sprintf("read directory %s: %v", dir, readErr), false)
		}
		entries := make([]protocol.ProjectDirEntry, 0, len(dirEntries))
		for _, de := range dirEntries {
			name := de.Name()
			if !p.ShowHidden && strings.HasPrefix(name, ".") {
				continue
			}
			entryPath := filepath.Join(dir, name)
			isDir := de.IsDir()
			if !isDir && de.Type()&os.ModeSymlink != 0 {
				if fi, serr := os.Stat(entryPath); serr == nil && fi.IsDir() {
					isDir = true
				}
			}
			if !isDir {
				continue
			}
			_, gitErr := os.Stat(filepath.Join(entryPath, ".git"))
			entries = append(entries, protocol.ProjectDirEntry{
				Name:      name,
				Path:      entryPath,
				IsGitRepo: gitErr == nil,
			})
		}
		sort.Slice(entries, func(i, j int) bool {
			li := strings.ToLower(entries[i].Name)
			lj := strings.ToLower(entries[j].Name)
			if li != lj {
				return li < lj
			}
			return entries[i].Name < entries[j].Name
		})
		parentPath := ""
		if parent := filepath.Dir(dir); parent != dir {
			parentPath = parent
		}
		return protocol.ProjectBrowseDirsResult{
			Path:       dir,
			ParentPath: parentPath,
			HomePath:   homePath,
			QuickRoots: s.defaultProjectQuickRoots(ctx, homePath),
			Entries:    entries,
		}, nil

	case protocol.MethodProjectInspectDir:
		p, err := decodeParams[protocol.ProjectInspectDirParams](req.Params)
		if err != nil {
			return nil, err
		}
		if s.isRemoteHost(p.HostID) {
			hostID := p.HostID
			p.HostID = ""
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodProjectInspectDir, p)
		}
		homePath, _ := os.UserHomeDir()
		dir := expandHomePath(p.Path, homePath)
		if dir == "" {
			return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "path is required", false)
		}
		if !filepath.IsAbs(dir) {
			if abs, aerr := filepath.Abs(dir); aerr == nil {
				dir = abs
			}
		}
		dir = filepath.Clean(dir)
		res := protocol.ProjectInspectDirResult{
			Path:          dir,
			SuggestedName: filepath.Base(dir),
		}
		fi, statErr := os.Stat(dir)
		if statErr == nil {
			res.Exists = true
			res.IsDir = fi.IsDir()
		}
		if res.IsDir {
			if _, gitErr := os.Stat(filepath.Join(dir, ".git")); gitErr == nil {
				res.IsGitRepo = true
				if s.git != nil {
					if ident, cerr := s.git.CheckoutIdentity(ctx, dir); cerr == nil {
						res.RepoFullName = ident.RepoFullName
						res.RemoteURL = ident.RemoteURL
						res.Branch = ident.Branch
						res.DefaultBranch = ident.DefaultBranch
						res.CutOffWorktrees = git.CutOffWorktrees(ident.CommonGitDir)
					}
				}
			}
			res.DetectedStack = detectProjectStack(dir)
			res.SuggestedInstallScript, res.SuggestedRunScript, res.SuggestedSetupNote = detectProjectSetup(dir)
		}
		return res, nil

	case protocol.MethodProjectSetupGet:
		p, err := decodeParams[protocol.IDParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveProjectHost(ctx, p.ID); hostID != "" {
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodProjectSetupGet, p)
		}
		return s.store.GetProjectSetup(ctx, p.ID)

	case protocol.MethodProjectSetupUpdate:
		p, err := decodeParams[protocol.ProjectSetupUpdateParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveProjectHost(ctx, p.ProjectID); hostID != "" {
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodProjectSetupUpdate, p)
		}
		setup, err := s.store.UpsertProjectSetup(ctx, p)
		if err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableProjectSetups, protocol.HintUpdate, p.ProjectID, protocol.HintScopes{ProjectID: p.ProjectID})
		return setup, nil

	case protocol.MethodProjectSetupRun:
		p, err := decodeParams[protocol.ProjectSetupRunParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveProjectHost(ctx, p.ProjectID); hostID != "" {
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodProjectSetupRun, p)
		}
		setup, err := s.store.GetProjectSetup(ctx, p.ProjectID)
		if err != nil {
			return nil, err
		}
		cwd := p.WorktreePath
		if cwd == "" {
			if proj, perr := s.store.GetProject(ctx, p.ProjectID); perr == nil {
				cwd = proj.RootPath
			}
		}
		// An app that lost its connection doesn't know that its run goes on.
		folder, err := filepath.Abs(cwd)
		if err != nil {
			return nil, err
		}
		if real, err := filepath.EvalSymlinks(folder); err == nil {
			folder = real
		}
		if _, busy := s.setupRuns.LoadOrStore(folder, true); busy {
			return nil, protocol.NewRPCError(protocol.ErrCodeConflict, "setup is already running in this folder", false)
		}
		defer s.setupRuns.Delete(folder)
		now := time.Now().UTC()
		_ = s.store.UpdateProjectSetupRunStatus(ctx, p.ProjectID, "running", "", now)

		var logBuf strings.Builder
		status := "succeeded"
		runCmd := func(name, command, dir string, timeoutSec int) error {
			if strings.TrimSpace(command) == "" {
				return nil
			}
			runCtx := ctx
			var cancel context.CancelFunc
			if timeoutSec > 0 {
				runCtx, cancel = context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
				defer cancel()
			}
			cmd := exec.CommandContext(runCtx, "/bin/sh", "-c", command)
			cmd.Env = scrubbedProcessEnv(os.Environ())
			if dir != "" {
				cmd.Dir = dir
			}
			out, cerr := cmd.CombinedOutput()
			if name != "" {
				fmt.Fprintf(&logBuf, "=== %s ===\n", name)
			}
			logBuf.Write(out)
			if len(out) > 0 && out[len(out)-1] != '\n' {
				logBuf.WriteByte('\n')
			}
			return cerr
		}

		if err := runCmd("install", setup.InstallScript, cwd, 300); err != nil {
			status = "failed"
			fmt.Fprintf(&logBuf, "error: %v\n", err)
		}
		if status == "succeeded" {
			for _, hook := range setup.Hooks {
				hdir := cwd
				if hook.Cwd != "" {
					if filepath.IsAbs(hook.Cwd) {
						hdir = hook.Cwd
					} else if cwd != "" {
						hdir = filepath.Join(cwd, hook.Cwd)
					}
				}
				if err := runCmd(hook.Name, hook.Command, hdir, hook.Timeout); err != nil {
					status = "failed"
					fmt.Fprintf(&logBuf, "error: %v\n", err)
					break
				}
			}
		}

		doneAt := time.Now().UTC()
		ctx = context.WithoutCancel(ctx) // A run that was canceled has ended too.
		_ = s.store.UpdateProjectSetupRunStatus(ctx, p.ProjectID, status, logBuf.String(), doneAt)
		s.engine.EmitHint(ctx, protocol.TableProjectSetups, protocol.HintUpdate, p.ProjectID, protocol.HintScopes{ProjectID: p.ProjectID})
		return s.store.GetProjectSetup(ctx, p.ProjectID)

	case protocol.MethodProjectEnvList:
		p, err := decodeParams[protocol.ProjectEnvListParams](req.Params)
		if err != nil {
			return nil, err
		}
		vars, err := s.store.ListEnvVars(ctx, p)
		if err != nil {
			return nil, err
		}
		return protocol.ProjectEnvListResult{Vars: vars}, nil

	case protocol.MethodProjectEnvSet:
		p, err := decodeParams[protocol.ProjectEnvSetParams](req.Params)
		if err != nil {
			return nil, err
		}
		ev, err := s.store.SetEnvVar(ctx, p)
		if err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableEnvVars, protocol.HintUpdate, ev.ID, protocol.HintScopes{ProjectID: p.ScopeID})
		return ev, nil

	case protocol.MethodProjectEnvDelete:
		p, err := decodeParams[protocol.ProjectEnvDeleteParams](req.Params)
		if err != nil {
			return nil, err
		}
		if err := s.store.DeleteEnvVar(ctx, p); err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableEnvVars, protocol.HintDelete, p.Key, protocol.HintScopes{ProjectID: p.ScopeID})
		return protocol.OKResult{OK: true}, nil
	}
	return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, req.Method, false)
}

func expandHomePath(raw, home string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if s == "~" {
		if home != "" {
			return filepath.Clean(home)
		}
		return s
	}
	if strings.HasPrefix(s, "~/") || strings.HasPrefix(s, "~\\") {
		if home != "" {
			return filepath.Clean(filepath.Join(home, s[2:]))
		}
	}
	return filepath.Clean(s)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func (s *Server) defaultProjectQuickRoots(ctx context.Context, homePath string) []string {
	candidates := make([]string, 0, 9)
	if s.store != nil {
		if prefs, err := s.store.GetPreferences(ctx); err == nil && strings.TrimSpace(prefs.CloneFolder) != "" {
			candidates = append(candidates, expandHomePath(prefs.CloneFolder, homePath))
		}
	}
	if homePath != "" {
		for _, rel := range []string{"Projects", "Code", "Developer", "dev", "src", "workspace", "repos"} {
			candidates = append(candidates, filepath.Join(homePath, rel))
		}
	}
	candidates = append(candidates, "/srv/repos")

	seen := make(map[string]struct{}, len(candidates))
	roots := make([]string, 0, len(candidates))
	for _, c := range candidates {
		if c == "" {
			continue
		}
		clean := filepath.Clean(c)
		if _, dup := seen[clean]; dup {
			continue
		}
		fi, err := os.Stat(clean)
		if err != nil || !fi.IsDir() {
			continue
		}
		seen[clean] = struct{}{}
		roots = append(roots, clean)
	}
	return roots
}

func detectProjectStack(dir string) []string {
	checks := []struct {
		label string
		files []string
	}{
		{"Go", []string{"go.mod"}},
		{"Node.js", []string{"package.json"}},
		{"Rust", []string{"Cargo.toml"}},
		{"Python", []string{"uv.lock", "pyproject.toml", "requirements.txt"}},
		{"Swift", []string{"Package.swift"}},
		{"Docker", []string{"Dockerfile"}},
		{"Ruby", []string{"Gemfile"}},
		{"Java", []string{"pom.xml", "build.gradle", "build.gradle.kts"}},
	}
	var stack []string
	for _, check := range checks {
		for _, name := range check.files {
			if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
				stack = append(stack, check.label)
				break
			}
		}
	}
	return stack
}

type detectedInstallStep struct {
	install string
	note    string
	label   string
}

func detectProjectSetup(dir string) (installScript, runScript, note string) {
	hasFile := func(name string) bool {
		fi, err := os.Stat(filepath.Join(dir, name))
		return err == nil && !fi.IsDir()
	}

	var steps []detectedInstallStep
	var nodePM string
	switch {
	case hasFile("pnpm-lock.yaml"):
		nodePM = "pnpm"
		steps = append(steps, detectedInstallStep{
			install: "pnpm install --frozen-lockfile || pnpm install",
			note:    "Detected pnpm",
			label:   "pnpm",
		})
	case hasFile("yarn.lock"):
		nodePM = "yarn"
		steps = append(steps, detectedInstallStep{
			install: "yarn install",
			note:    "Detected Yarn",
			label:   "Yarn",
		})
	case hasFile("bun.lock") || hasFile("bun.lockb"):
		nodePM = "bun"
		steps = append(steps, detectedInstallStep{
			install: "bun install",
			note:    "Detected Bun",
			label:   "Bun",
		})
	case hasFile("package-lock.json"):
		nodePM = "npm"
		steps = append(steps, detectedInstallStep{
			install: "npm ci || npm install",
			note:    "Detected npm",
			label:   "npm",
		})
	case hasFile("package.json"):
		nodePM = "npm"
		steps = append(steps, detectedInstallStep{
			install: "npm install",
			note:    "Detected Node.js",
			label:   "Node.js",
		})
	}

	hasGo := hasFile("go.mod")
	if hasGo {
		steps = append(steps, detectedInstallStep{
			install: "go mod download",
			note:    "Detected Go module",
			label:   "Go",
		})
	}

	hasRust := hasFile("Cargo.toml")
	if hasRust {
		steps = append(steps, detectedInstallStep{
			install: "cargo fetch",
			note:    "Detected Cargo / Rust",
			label:   "Rust",
		})
	}

	switch {
	case hasFile("uv.lock"):
		steps = append(steps, detectedInstallStep{
			install: "uv sync",
			note:    "Detected uv / Python",
			label:   "uv / Python",
		})
	case hasFile("pyproject.toml"):
		steps = append(steps, detectedInstallStep{
			install: "pip install -e .",
			note:    "Detected Python project",
			label:   "Python",
		})
	case hasFile("requirements.txt"):
		steps = append(steps, detectedInstallStep{
			install: "pip install -r requirements.txt",
			note:    "Detected Python requirements",
			label:   "Python",
		})
	}

	if hasFile("Gemfile") {
		steps = append(steps, detectedInstallStep{
			install: "bundle install",
			note:    "Detected Ruby Bundler",
			label:   "Ruby",
		})
	}

	if len(steps) == 1 {
		installScript = steps[0].install
		note = steps[0].note
	} else if len(steps) > 1 {
		cmds := make([]string, 0, len(steps))
		labels := make([]string, 0, len(steps))
		for _, step := range steps {
			cmd := step.install
			if strings.Contains(cmd, "||") {
				cmd = "(" + cmd + ")"
			}
			cmds = append(cmds, cmd)
			labels = append(labels, step.label)
		}
		installScript = strings.Join(cmds, " && ")
		note = "Detected " + strings.Join(labels, " + ")
	}

	if hasFile(".env.example") && !hasFile(".env") && !hasFile(".env.local") {
		if note != "" {
			note += " · Tip: .env.example found"
		} else {
			note = "Tip: .env.example found"
		}
	}

	if hasFile("package.json") {
		pm := nodePM
		if pm == "" {
			pm = "npm"
		}
		scripts := readPackageJSONScripts(filepath.Join(dir, "package.json"))
		switch {
		case strings.TrimSpace(scripts["dev"]) != "":
			runScript = pm + " run dev"
		case strings.TrimSpace(scripts["start"]) != "":
			runScript = pm + " run start"
		case strings.TrimSpace(scripts["test"]) != "":
			runScript = pm + " test"
		}
	}
	if runScript == "" {
		switch {
		case hasGo:
			runScript = "go test ./..."
		case hasRust:
			runScript = "cargo test"
		}
	}

	return installScript, runScript, note
}

func readPackageJSONScripts(path string) map[string]string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	const maxPackageJSONBytes = 32 * 1024
	data, err := io.ReadAll(io.LimitReader(f, maxPackageJSONBytes+1))
	if err != nil || len(data) == 0 || len(data) > maxPackageJSONBytes {
		return nil
	}
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal(data, &pkg); err != nil {
		return nil
	}
	return pkg.Scripts
}

// --- 3. worktree.* ---

func (s *Server) handleWorktreeRPC(ctx context.Context, req protocol.Request) (any, error) {
	switch req.Method {
	case protocol.MethodWorktreeList:
		p, err := decodeParams[protocol.WorktreeListParams](req.Params)
		if err != nil {
			return nil, err
		}
		targetHost := ""
		if s.isRemoteHost(p.HostID) {
			targetHost = p.HostID
		} else if strings.TrimSpace(p.HostID) == "" && p.ProjectID != "" {
			targetHost = s.resolveProjectHost(ctx, p.ProjectID)
		}
		if targetHost != "" {
			rp := p
			rp.HostID = hosts.LocalHostIDAlias
			var remote protocol.WorktreeListResult
			if err := s.proxyTypedRPC(ctx, targetHost, protocol.MethodWorktreeList, rp, &remote); err != nil {
				return nil, err
			}
			for i := range remote.Worktrees {
				remote.Worktrees[i].HostID = targetHost
			}
			return remote, nil
		}
		wts, err := s.store.ListWorktrees(ctx, p)
		if err != nil {
			return nil, err
		}
		for i := range wts {
			if wts[i].HostID == "" {
				wts[i].HostID = hosts.LocalHostIDAlias
			}
		}
		if strings.TrimSpace(p.HostID) == "" && p.ProjectID == "" {
			for _, h := range s.onlineRemoteHosts(ctx) {
				rp := p
				rp.HostID = hosts.LocalHostIDAlias
				var remote protocol.WorktreeListResult
				if perr := s.proxyTypedRPC(ctx, h.ID, protocol.MethodWorktreeList, rp, &remote); perr == nil {
					for i := range remote.Worktrees {
						remote.Worktrees[i].HostID = h.ID
					}
					wts = append(wts, remote.Worktrees...)
				}
			}
		}
		return protocol.WorktreeListResult{Worktrees: wts}, nil

	case protocol.MethodWorktreeEnsure:
		p, err := decodeParams[protocol.WorktreeEnsureParams](req.Params)
		if err != nil {
			return nil, err
		}
		targetHost := ""
		if s.isRemoteHost(p.HostID) {
			targetHost = p.HostID
		} else if p.ProjectID != "" {
			targetHost = s.resolveProjectHost(ctx, p.ProjectID)
		}
		if targetHost == "" && p.ThreadID != "" {
			targetHost = s.resolveThreadHost(ctx, p.ThreadID)
		}
		if targetHost != "" {
			rp := p
			rp.HostID = ""
			var remote protocol.Worktree
			if err := s.proxyTypedRPC(ctx, targetHost, protocol.MethodWorktreeEnsure, rp, &remote); err != nil {
				return nil, err
			}
			remote.HostID = targetHost
			return remote, nil
		}
		defer s.engine.UseFolders()()
		proj, err := s.store.GetProject(ctx, p.ProjectID)
		if err != nil {
			return nil, err
		}
		baseBranch := p.BaseBranch
		if baseBranch == "" {
			baseBranch = proj.DefaultBranch
		}
		wt, err := s.worktrees.Ensure(ctx, git.EnsureWorktreeParams{
			RepoPath:   proj.RootPath,
			ProjectID:  proj.ID,
			ThreadID:   p.ThreadID,
			Name:       p.Name,
			Branch:     p.Branch,
			BaseBranch: baseBranch,
		})
		if err != nil {
			return nil, err
		}
		saved, err := s.store.UpsertWorktree(ctx, wt)
		if err != nil {
			return nil, err
		}
		if p.ThreadID != "" {
			_ = s.store.UpdateThreadWorktree(ctx, p.ThreadID, saved.Path, "worktree", saved.Branch)
		}
		s.engine.EmitHint(ctx, protocol.TableWorktrees, protocol.HintInsert, saved.ID, protocol.HintScopes{
			ProjectID: saved.ProjectID,
			ThreadID:  saved.ThreadID,
		})
		return saved, nil

	case protocol.MethodWorktreeArchive:
		p, err := decodeParams[protocol.IDParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveWorktreeHost(ctx, p.ID); hostID != "" {
			var remote protocol.Worktree
			if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodWorktreeArchive, p, &remote); err != nil {
				return nil, err
			}
			remote.HostID = hostID
			return remote, nil
		}
		wt, err := s.store.GetWorktree(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		if err := s.worktrees.Archive(ctx, wt.Path); err != nil {
			return nil, err
		}
		archived, err := s.store.ArchiveWorktree(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableWorktrees, protocol.HintUpdate, archived.ID, protocol.HintScopes{ProjectID: archived.ProjectID})
		return archived, nil

	case protocol.MethodWorktreeRestore:
		p, err := decodeParams[protocol.IDParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveWorktreeHost(ctx, p.ID); hostID != "" {
			var remote protocol.Worktree
			if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodWorktreeRestore, p, &remote); err != nil {
				return nil, err
			}
			remote.HostID = hostID
			return remote, nil
		}
		wt, err := s.store.GetWorktree(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		if err := s.worktrees.Restore(ctx, wt.Path); err != nil {
			return nil, err
		}
		restored, err := s.store.RestoreWorktree(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableWorktrees, protocol.HintUpdate, restored.ID, protocol.HintScopes{ProjectID: restored.ProjectID})
		return restored, nil

	case protocol.MethodWorktreeInstallRift:
		p, err := decodeParams[protocol.WorktreeInstallRiftParams](req.Params)
		if err != nil {
			return nil, err
		}
		if s.isRemoteHost(p.HostID) {
			rp := p
			rp.HostID = ""
			var remote protocol.WorktreeInstallRiftResult
			if err := s.proxyTypedRPC(ctx, p.HostID, protocol.MethodWorktreeInstallRift, rp, &remote); err != nil {
				return nil, err
			}
			return remote, nil
		}
		return s.worktrees.InstallRift(ctx)

	case protocol.MethodWorktreeDeletePreview:
		p, err := decodeParams[protocol.IDParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveWorktreeHost(ctx, p.ID); hostID != "" {
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodWorktreeDeletePreview, p)
		}
		wt, err := s.store.GetWorktree(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		return s.worktrees.WorkLoss(ctx, wt.RepoPath, wt.Path)

	case protocol.MethodWorktreeDelete:
		p, err := decodeParams[protocol.WorktreeDeleteParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveWorktreeHost(ctx, p.ID); hostID != "" {
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodWorktreeDelete, p)
		}
		wt, err := s.store.GetWorktree(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		if wt.RepoPath != "" && wt.Path != "" {
			if err := s.worktrees.Delete(ctx, wt.RepoPath, wt.Path, git.DeleteOptions{Agreed: p.Agreed, Force: p.Force, DeleteBranch: p.DeleteBranch}); err != nil {
				return nil, err
			}
		}
		if err := s.store.DeleteWorktree(ctx, p.ID); err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableWorktrees, protocol.HintDelete, p.ID, protocol.HintScopes{ProjectID: wt.ProjectID})
		return protocol.OKResult{OK: true}, nil
	}
	return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, req.Method, false)
}

// --- 4. thread.* ---

// moveLimit ends a move that a machine keeps waiting. The apps wait 5 minutes.
const moveLimit = 10 * time.Minute

func (s *Server) handleThreadRPC(ctx context.Context, req protocol.Request) (any, error) {
	if out, kept, err := s.handleKeptThreadRPC(ctx, req); kept {
		return out, err
	}
	switch req.Method {
	case protocol.MethodThreadList:
		p, err := decodeParams[protocol.ThreadListParams](req.Params)
		if err != nil {
			return nil, err
		}
		targetHost := ""
		if s.isRemoteHost(p.HostID) {
			targetHost = p.HostID
		} else if strings.TrimSpace(p.HostID) == "" && p.ProjectID != "" {
			if candidate := s.resolveProjectHost(ctx, p.ProjectID); candidate != "" && !s.isHostStoppedSandbox(ctx, candidate) {
				targetHost = candidate
			}
		}
		page := p
		if p.CaptainID != "" {
			p.Limit, p.Offset = 0, 0 // Who is crew is only known below.
		}
		byRecord, err := s.crewByRecord(ctx, p.CaptainID)
		if err != nil {
			return nil, err
		}
		if targetHost != "" {
			_, gone := s.deletedMachine(targetHost)
			if h, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: targetHost}); gone || (err == nil && hosts.NeedsWake(h)) {
				// Host-scoped sidebar refreshes must be as passive as the
				// aggregated list, including while a send is waking this VM.
				var res protocol.ThreadListResult
				for _, th := range byRecord(s.cachedThreadsForStoppedSandboxes(ctx)) {
					if th.HostID != targetHost || !matchesThreadListParams(th, p) {
						continue
					}
					res.Total++
					if res.Total > page.Offset && (page.Limit <= 0 || len(res.Threads) < page.Limit) {
						res.Threads = append(res.Threads, th)
					}
				}
				return res, nil
			}
			rp := p
			rp.HostID = hosts.LocalHostIDAlias
			remote := s.askedForThreads(targetHost, rp)
			if err := s.proxyTypedRPC(ctx, targetHost, protocol.MethodThreadList, rp, &remote.ThreadListResult); err != nil {
				return nil, err
			}
			for i := range remote.Threads {
				remote.Threads[i].HostID = targetHost
			}
			s.dropDeleted(ctx, &remote)
			s.ownThreads(ctx, &remote, nil)
			listed := len(remote.Threads)
			remote.Threads = byRecord(remote.Threads)
			remote.Total -= listed - len(remote.Threads)
			s.scheduleRemoteHistoryWarm(targetHost, remote.Threads)
			if p.CaptainID != "" {
				remote.Threads = threadPage(remote.Threads, page)
			}
			return remote.ThreadListResult, nil
		}
		res, err := s.store.ListThreads(ctx, p)
		if err != nil {
			return nil, err
		}
		for i := range res.Threads {
			if res.Threads[i].HostID == "" {
				res.Threads[i].HostID = hosts.LocalHostIDAlias
			}
		}
		s.hydrateThreadsAttention(ctx, res.Threads)
		if strings.TrimSpace(p.HostID) == "" {
			seen := make(map[string]struct{}, len(res.Threads))
			for _, th := range res.Threads {
				if th.ID != "" {
					seen[th.ID] = struct{}{}
				}
			}
			lists, asleep := s.threadsElsewhere(ctx, p)
			for _, remote := range lists {
				listed := len(remote.Threads)
				remote.Threads = byRecord(remote.Threads)
				remote.Total -= listed - len(remote.Threads)
				for i := range remote.Threads {
					if _, duplicate := seen[remote.Threads[i].ID]; duplicate {
						remote.Total--
						continue
					}
					seen[remote.Threads[i].ID] = struct{}{}
					res.Threads = append(res.Threads, remote.Threads[i])
				}
				if !remote.remembered {
					s.scheduleRemoteHistoryWarm(remote.hostID, remote.Threads)
				}
				res.Total += remote.Total
			}
			for _, th := range byRecord(asleep) {
				if th.ID == "" {
					continue
				}
				if _, exists := seen[th.ID]; exists {
					continue
				}
				if !matchesThreadListParams(th, p) {
					continue
				}
				seen[th.ID] = struct{}{}
				res.Threads = append(res.Threads, th)
				res.Total++
			}
			slices.SortStableFunc(res.Threads, listedBefore)
		}
		if p.CaptainID != "" {
			res.Threads = threadPage(res.Threads, page)
		} else if page.Limit > 0 && len(res.Threads) > page.Limit {
			res.Threads = res.Threads[:page.Limit]
		}
		return res, nil

	case protocol.MethodThreadGet:
		p, err := decodeParams[protocol.IDParams](req.Params)
		if err != nil {
			return nil, err
		}
		if th, ok := s.unstartedCrew(ctx, p.ID); ok {
			return th, nil
		}
		if hostID := s.resolveThreadHost(ctx, p.ID); hostID != "" {
			var remote protocol.Thread
			if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodThreadGet, p, &remote); err != nil {
				if shouldFallbackToRemoteHistoryCache(err) {
					if rep, ok, rerr := s.store.GetRemoteThreadReplica(ctx, p.ID); rerr == nil && ok {
						reps := []protocol.Thread{rep}
						s.noteAnswers(ctx, reps)
						return reps[0], nil
					}
				}
				return nil, err
			}
			if remote.Subagent != nil {
				if local, err := s.store.GetSubagentState(ctx, p.ID); err == nil {
					remote.Subagent.ReportAt = local.ReportAt
				}
			}
			if s.takeRemoteThread(&remote, hostID) {
				_ = s.store.UpsertRemoteThreadReplicaMeta(ctx, hostID, remote)
			}
			return remote, nil
		}
		th, err := s.store.GetThread(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		s.hydrateThreadAttention(ctx, &th)
		return th, nil

	case protocol.MethodThreadCreate:
		p, err := decodeParams[protocol.ThreadCreateParams](req.Params)
		if err != nil {
			return nil, err
		}
		p.StartedBy = startedBy(ctx, p.StartedBy)
		firstID, unlockCommand, err := s.engine.CreatedThread(ctx, req.CommandID, req.Method)
		if err != nil {
			return nil, err
		}
		defer unlockCommand()
		if firstID != "" {
			return s.threadAnywhere(ctx, firstID)
		}
		isAgent := rpcScopeFromContext(ctx) == protocol.ScopeAgent
		parentWorktreePath := ""
		if isAgent {
			ceiling := protocol.PermissionSupervised
			if parentID := strings.TrimSpace(firstString(p.ParentThreadID, p.CaptainID)); parentID != "" {
				up, _ := targetIn(ctx, parentID) // What was checked.
				if up.Thread.ID == "" {
					return nil, forbidden("parent thread %q not found", parentID)
				}
				if up.HostID == "" {
					parentWorktreePath = up.Thread.WorktreePath
				}
				if !isUnsetMode(up.Thread.PermissionMode) {
					ceiling = up.Thread.PermissionMode
				}
			}
			if strings.TrimSpace(string(p.PermissionMode)) == "" {
				p.PermissionMode = ceiling
			}
			normMode, cerr := enforceServerPermissionCeiling(ceiling, p.PermissionMode)
			if cerr != nil {
				return nil, cerr
			}
			p.PermissionMode, p.AccessBeforePlan = normMode, ""
		}
		if p.Kind == protocol.ThreadKindSubagent && p.CaptainID == "" && p.ParentThreadID != "" {
			parent, err := s.store.GetThread(ctx, p.ParentThreadID)
			if up, _ := targetIn(ctx, p.ParentThreadID); err == nil && parent.CaptainID == "" && (!isAgent || up.Here) {
				p.WorktreePath = strings.TrimSpace(p.WorktreePath)
				if p.WorktreePath != "" {
					if s.isRemoteHost(p.HostID) {
						if isAgent {
							return nil, protocol.NewRPCError(protocol.ErrCodeForbidden, "agent cannot set arbitrary worktreePath on remote host", false)
						}
						p.WorktreePath = ""
					} else if isAgent {
						canonPath, verr := s.validateAgentWorktreePath(ctx, p.WorktreePath, parentWorktreePath)
						if verr != nil {
							return nil, verr
						}
						p.WorktreePath = canonPath
					} else {
						wtPath, verr := validateExistingWorktreeDir(p.WorktreePath)
						if verr != nil {
							return nil, verr
						}
						p.WorktreePath = wtPath
					}
				}
				th, err := s.createManagedSubagent(ctx, p)
				if err != nil {
					return nil, err
				}
				return th, s.engine.RecordCommand(ctx, req.CommandID, req.Method, th.ID)
			}
		}
		targetHost := ""
		if s.isRemoteHost(p.HostID) {
			targetHost = p.HostID
		} else if strings.TrimSpace(p.HostID) == "" && strings.TrimSpace(p.ProjectID) != "" {
			targetHost = s.resolveProjectHost(ctx, p.ProjectID)
		}
		if targetHost == "" && strings.TrimSpace(p.HostID) == "" && strings.TrimSpace(p.CaptainID) != "" {
			targetHost = s.resolveThreadHost(ctx, p.CaptainID)
		}
		if p.Kind == protocol.ThreadKindCaptain {
			done, err := s.placeCaptain(ctx, targetHost, "")
			defer done()
			if err != nil {
				return nil, err
			}
		}
		if targetHost != "" {
			if isAgent && strings.TrimSpace(p.WorktreePath) != "" {
				return nil, protocol.NewRPCError(protocol.ErrCodeForbidden, "agent cannot set arbitrary worktreePath on remote host", false)
			}
			if captain, cerr := s.captain(ctx, p.CaptainID); cerr == nil && captain.Kind == protocol.ThreadKindCaptain {
				if targetHost != p.HostID && targetHost != captain.HostID {
					return nil, refuse(protocol.ErrCodeInvalidRequest, "The project of this crew thread isn't on the hub, so name the machine to start it on: pass host_id (hostId in the API) with an ID from host_list.")
				}
				if err := s.mayHostCrew(ctx, targetHost, captain); err != nil {
					return nil, err
				}
				p.HostID = targetHost
				th, err := s.createCrewElsewhere(ctx, protocol.LaunchStartParams{ID: p.LaunchID, Title: p.Title, Thread: &p,
					Crew: newLaunchCrew(ctx, captain.ID, firstString(p.ParentThreadID, captain.ID))})
				if err != nil {
					return nil, err
				}
				return th, s.engine.RecordCommand(ctx, req.CommandID, req.Method, th.ID)
			}
			if err := linkOn(ctx, targetHost, p.ParentThreadID, p.CaptainID); err != nil {
				return nil, err
			}
			rp := p
			rp.HostID = ""
			if rp.AttachmentIDs, err = s.forwardAttachments(ctx, targetHost, "", req.Method, p.AttachmentIDs); err != nil {
				return nil, err
			}
			// An older novad starts no turn for a first message of attachments
			// only, so that one is sent on its own.
			var firstMessage []string
			if strings.TrimSpace(rp.InitialPrompt) == "" {
				firstMessage, rp.AttachmentIDs = rp.AttachmentIDs, nil
			}
			var remote protocol.Thread
			create := func(id string) (string, error) {
				rp.ID = id
				err := s.proxyTypedRPC(ctx, targetHost, protocol.MethodThreadCreate, hosts.AtSend(func(ctx context.Context) (_ any, err error) {
					asked := p.PermissionMode
					if p.Kind == protocol.ThreadKindCaptain && isUnsetMode(asked) {
						asked = protocol.PermissionFullAccess
					}
					rp.PermissionMode, err = s.accessToSend(ctx, asked, rp.ID)
					return rp, err
				}), &remote)
				return remote.ID, err
			}
			// One that was looked up is only what that machine says.
			if p.Kind == protocol.ThreadKindCaptain && targetHost == p.HostID {
				err = s.makeCaptain(ctx, targetHost, p.Title, p.PermissionMode, create)
			} else {
				_, err = create("")
			}
			if err != nil {
				return nil, err
			}
			s.takeRemoteThread(&remote, targetHost)
			if len(firstMessage) > 0 {
				if err := s.proxyTypedRPC(ctx, targetHost, protocol.MethodMessageSend, protocol.MessageSendParams{ThreadID: remote.ID, AttachmentIDs: firstMessage, StartedBy: p.StartedBy}, nil); err != nil {
					// Trying again makes the thread anew, so don't leave this one.
					dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
					defer cancel()
					if derr := s.proxyTypedRPC(dctx, targetHost, protocol.MethodThreadDelete, protocol.IDParams{ID: remote.ID}, nil); derr == nil {
						s.forgetRemoteThread(targetHost, remote.ID)
					}
					return nil, fmt.Errorf("send the first message: %w", err)
				}
			}
			if err := s.engine.RecordCommand(ctx, req.CommandID, req.Method, remote.ID); err != nil {
				return nil, err
			}
			s.noteSandboxUse(ctx, targetHost)
			return remote, nil
		}
		if err := linkOn(ctx, "", p.ParentThreadID); err != nil {
			return nil, err
		}
		if err := linkOn(ctx, "", p.CaptainID); err != nil {
			// The agent's own can be, and is linked by its record alone.
			elsewhere, _ := s.store.CrewCaptain(ctx, agentThreadFromContext(ctx))
			if elsewhere.CaptainID != strings.TrimSpace(p.CaptainID) {
				return nil, err
			}
			p.CaptainID, elsewhere.ParentThreadID = "", ""
			ctx = context.WithValue(ctx, newCrewContextKey{}, newCrewThread{id: "thr_" + uuid.NewString(), captain: elsewhere})
		}
		if err := s.refuseCrewHere(ctx, p.CaptainID); err != nil {
			return nil, err
		}
		if err := s.engine.CheckThreadModel(ctx, p.ProviderID, p.ModelID); err != nil {
			return nil, err
		}
		p.ProjectID = strings.TrimSpace(p.ProjectID)
		p.WorktreeMode = strings.TrimSpace(p.WorktreeMode)
		p.WorktreePath = strings.TrimSpace(p.WorktreePath)
		p.BaseBranch = strings.TrimSpace(p.BaseBranch)
		if isAgent && p.WorktreePath != "" {
			canonPath, verr := s.validateAgentWorktreePath(ctx, p.WorktreePath, parentWorktreePath)
			if verr != nil {
				return nil, verr
			}
			p.WorktreePath = canonPath
		}

		// Resolve worktree or scratch path without swallowing failures.
		defer s.engine.UseFolders()()
		var createdWT *protocol.Worktree
		switch {
		case p.WorktreeMode == "existing_worktree" || (p.WorktreeMode == "worktree" && p.WorktreePath != ""):
			wtPath, verr := validateExistingWorktreeDir(p.WorktreePath)
			if verr != nil {
				return nil, verr
			}
			p.WorktreePath = wtPath
			if p.ProjectID != "" {
				if _, perr := s.store.GetProject(ctx, p.ProjectID); perr != nil {
					return nil, perr
				}
			}
			if detected := s.detectBranch(ctx, wtPath); detected != "" {
				p.BaseBranch = detected
			}

		case p.WorktreePath != "":
			if p.ProjectID != "" {
				if _, perr := s.store.GetProject(ctx, p.ProjectID); perr != nil {
					return nil, perr
				}
			}
			if p.BaseBranch == "" {
				p.BaseBranch = s.detectBranch(ctx, p.WorktreePath)
			}

		case p.ProjectID != "":
			proj, perr := s.store.GetProject(ctx, p.ProjectID)
			if perr != nil {
				return nil, perr
			}
			if strings.TrimSpace(proj.RootPath) == "" {
				return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, fmt.Sprintf("project %q has no rootPath configured", proj.Name), false)
			}
			if p.WorktreeMode == "" {
				p.WorktreeMode = s.separateFolder(ctx, p.ProjectID)
			}
			switch p.WorktreeMode {
			case "worktree":
				if s.worktrees == nil {
					s.emitSetupProgress(p.LaunchID, "create_worktree", "Creating git worktree", "", "error", "worktree manager unavailable")
					return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, "worktree manager unavailable", false)
				}
				branch := firstString(p.BaseBranch, proj.DefaultBranch)
				wtDetail := "Preparing worktree…"
				if branch != "" {
					wtDetail = fmt.Sprintf("Branch %s…", branch)
				}
				s.emitSetupProgress(p.LaunchID, "create_worktree", "Creating git worktree", wtDetail, "running", "")
				name, isNew := worktreeName(ctx, p)
				var wt protocol.Worktree
				var remote string
				var werr error
				if p.Pull != nil {
					proj.RootPath, remote, werr = s.folderOfPull(ctx, proj, p.Pull.Repo)
				}
				if werr == nil {
					wt, werr = s.worktrees.Ensure(ctx, git.EnsureWorktreeParams{
						RepoPath:   proj.RootPath,
						ProjectID:  proj.ID,
						Name:       name,
						New:        isNew,
						Pull:       p.Pull,
						PullRemote: remote,
						BaseBranch: branch,
						NoRift:     p.WorktreeName != "", // A thread moved here brings its own changes.
					})
				}
				if werr != nil {
					s.emitSetupProgress(p.LaunchID, "create_worktree", "Creating git worktree", "", "error", werr.Error())
					return nil, protocol.NewRPCError(protocol.ErrCodeGitError, fmt.Sprintf("failed to create worktree: %v", werr), false)
				}
				s.emitSetupProgress(p.LaunchID, "create_worktree", "Creating git worktree", "Worktree ready", "done", "")
				p.WorktreePath = wt.Path
				p.BaseBranch = wt.Branch
				createdWT = &wt
			case "scratch":
				if s.worktrees == nil {
					return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, "worktree manager unavailable", false)
				}
				scratchDir, serr := s.worktrees.EnsureScratch("")
				if serr != nil {
					return nil, protocol.NewRPCError(protocol.ErrCodeFSError, fmt.Sprintf("failed to create scratch directory: %v", serr), false)
				}
				p.WorktreePath = scratchDir
			default:
				p.WorktreePath = proj.RootPath
				p.BaseBranch = firstString(s.detectBranch(ctx, proj.RootPath), p.BaseBranch, proj.DefaultBranch)
			}

		default:
			if p.WorktreeMode == "worktree" {
				return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "projectId or worktreePath is required for worktree mode", false)
			}
			if isAgent && p.WorktreeMode != "" && p.WorktreeMode != "scratch" {
				return nil, protocol.NewRPCError(protocol.ErrCodeForbidden, fmt.Sprintf("agent cannot create projectless thread with worktreeMode %q", p.WorktreeMode), false)
			}
			if p.WorktreeMode == "" {
				p.WorktreeMode = "scratch"
			}
			if p.WorktreeMode == "scratch" {
				if s.worktrees == nil {
					return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, "worktree manager unavailable", false)
				}
				scratchDir, serr := s.worktrees.EnsureScratch("")
				if serr != nil {
					return nil, protocol.NewRPCError(protocol.ErrCodeFSError, fmt.Sprintf("failed to create scratch directory: %v", serr), false)
				}
				p.WorktreePath = scratchDir
			}
		}

		threadStepLabel := "Starting thread"
		if p.Kind == protocol.ThreadKindCaptain {
			threadStepLabel = "Starting Captain"
		}
		s.emitSetupProgress(p.LaunchID, "create_thread", threadStepLabel, "Creating thread…", "running", "")
		th, err := s.insertThread(ctx, p)
		if err != nil {
			s.emitSetupProgress(p.LaunchID, "create_thread", threadStepLabel, "", "error", err.Error())
			return nil, err
		}
		if err := s.engine.RecordCommand(ctx, req.CommandID, req.Method, th.ID); err != nil {
			return nil, err
		}
		if createdWT != nil {
			createdWT.ThreadID = th.ID
			savedWT, werr := s.store.UpsertWorktree(ctx, *createdWT)
			if werr != nil {
				s.emitSetupProgress(p.LaunchID, "create_thread", threadStepLabel, "", "error", werr.Error())
				return nil, werr
			}
			_ = s.store.UpdateThreadWorktree(ctx, th.ID, savedWT.Path, "worktree", savedWT.Branch)
			th.WorktreePath = savedWT.Path
			th.WorktreeMode = "worktree"
			th.Branch = savedWT.Branch
			s.engine.EmitHint(ctx, protocol.TableWorktrees, protocol.HintInsert, savedWT.ID, protocol.HintScopes{
				ProjectID: savedWT.ProjectID,
				ThreadID:  th.ID,
			})
		}
		if th.WorktreePath != "" {
			_, _ = s.engine.ScanThreadArtifacts(ctx, th)
		}

		s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintInsert, th.ID, protocol.HintScopes{
			ProjectID:    th.ProjectID,
			ThreadID:     th.ID,
			RootThreadID: th.ParentThreadID,
		})

		if strings.TrimSpace(p.InitialPrompt) != "" || len(p.AttachmentIDs) > 0 {
			_, _ = s.engine.SendMessage(ctx, orchestrator.PromptCommandID(req.CommandID), protocol.MessageSendParams{
				ThreadID:       th.ID,
				Text:           p.InitialPrompt,
				AttachmentIDs:  p.AttachmentIDs,
				PermissionMode: th.PermissionMode,
				StartedBy:      p.StartedBy,
			})
			if fresh, ferr := s.store.GetThread(ctx, th.ID); ferr == nil {
				th = fresh
			}
		}
		s.emitSetupProgress(p.LaunchID, "create_thread", threadStepLabel, "Thread ready", "done", "")
		return th, nil

	case protocol.MethodThreadUpdate:
		p, err := decodeParams[protocol.ThreadUpdateParams](req.Params)
		if err != nil {
			return nil, err
		}
		if len(p.TodoChange) > 0 { // Without an error, those apps send the whole list instead.
			return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "An agent's to-dos can only be changed by the agent. Update the app.", false)
		}
		isAgent := rpcScopeFromContext(ctx) == protocol.ScopeAgent
		if isAgent {
			p.LeavePlan, p.PlanEntry = nil, nil // An agent names what it wants, to be checked.
		} else if p.LeavePlan != nil && p.PermissionMode == nil {
			ask := protocol.PermissionSupervised
			p.PermissionMode = &ask
		}
		chosen := time.Now()
		s.reachedForTest("access chosen")
		if p.PermissionMode != nil {
			// An agent's change is checked against the mode it replaces, and the hub
			// records what a Captain's machine has, so they go one at a time.
			defer s.accessLocks.Lock(p.ID)()
			if noCancel := context.WithoutCancel(ctx); !isAgent && s.resolveThreadHost(noCancel, p.ID) != "" {
				// Whatever becomes of it, an older answer to a plan doesn't replace it.
				if err := s.store.BeginAccessChoice(noCancel, p.ID, chosen); err != nil {
					return nil, err
				}
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		if hostID := s.resolveThreadHost(ctx, p.ID); hostID != "" {
			if p.LeavePlan != nil {
				if _, err := s.store.RemoteCaptain(ctx, p.ID); !errors.Is(err, store.ErrNotFound) {
					p.LeavePlan = nil // The hub has to know what the Captain has afterwards.
				}
			}
			if isAgent && (p.PermissionMode != nil || (p.WorktreePath != nil && strings.TrimSpace(*p.WorktreePath) != "")) {
				if _, cerr := s.hosts.Connect(ctx, hostID); cerr != nil {
					return nil, cerr
				}
				var cur protocol.Thread
				if gerr := s.proxyTypedRPC(ctx, hostID, protocol.MethodThreadGet, protocol.IDParams{ID: p.ID}, &cur); gerr != nil {
					return nil, protocol.NewRPCError(protocol.ErrCodeForbidden, "cannot verify remote thread ceiling", false)
				}
				if p.PermissionMode != nil {
					if strings.TrimSpace(string(*p.PermissionMode)) == "" {
						return nil, protocol.NewRPCError(protocol.ErrCodeForbidden, "agent cannot clear thread permissionMode", false)
					}
					normMode, cerr := enforceServerPermissionCeiling(s.remoteCeiling(ctx, p.ID, cur.PermissionMode), *p.PermissionMode)
					if cerr != nil {
						return nil, cerr
					}
					p.PermissionMode, p.KeepLowerAccess = &normMode, true
				}
				if p.WorktreePath != nil && strings.TrimSpace(*p.WorktreePath) != "" && strings.TrimSpace(*p.WorktreePath) != strings.TrimSpace(cur.WorktreePath) {
					return nil, protocol.NewRPCError(protocol.ErrCodeForbidden, "agent cannot set arbitrary worktreePath on remote host", false)
				}
			}
			var remote protocol.Thread
			if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodThreadUpdate, hosts.AtSend(func(ctx context.Context) (any, error) {
				if p.PermissionMode != nil {
					mode, err := hosts.AccessOf(ctx, protocol.Thread{PermissionMode: *p.PermissionMode}, s.store.GetPreferences)
					if err != nil {
						return nil, err
					}
					p.PermissionMode = &mode
				}
				return p, nil
			}), &remote); err != nil {
				return nil, err
			}
			if p.PermissionMode != nil && !isAgent {
				// Its machine has the change now, so record it even if the caller has gone.
				if err := s.store.SetRemoteCaptainMode(context.WithoutCancel(ctx), p.ID, *p.PermissionMode); err != nil {
					return nil, err
				}
				mode := *p.PermissionMode
				if p.LeavePlan != nil {
					mode = ""
				}
				if err := s.store.FinishAccessChoice(context.WithoutCancel(ctx), p.ID, chosen, mode); err != nil {
					return nil, err
				}
			}
			remote.HostID = hostID
			return remote, nil
		}

		workspaceChangeRequested := p.ProjectID != nil || p.WorktreeMode != nil || p.WorktreePath != nil || p.Branch != nil || p.BaseBranch != nil
		var (
			existing  protocol.Thread
			createdWT *protocol.Worktree
		)
		if workspaceChangeRequested || (isAgent && p.PermissionMode != nil) {
			existing, err = s.store.GetThread(ctx, p.ID)
			if err != nil {
				return nil, err
			}
		}
		if existing.Subagent != nil && workspaceChangeRequested {
			return nil, protocol.NewRPCError(protocol.ErrCodeForbidden, "managed subagent placement is fixed", false)
		}
		if isAgent && p.PermissionMode != nil {
			if strings.TrimSpace(string(*p.PermissionMode)) == "" {
				return nil, protocol.NewRPCError(protocol.ErrCodeForbidden, "agent cannot clear thread permissionMode", false)
			}
			normMode, cerr := enforceServerPermissionCeiling(s.effectivePermissionMode(ctx, existing), *p.PermissionMode)
			if cerr != nil {
				return nil, cerr
			}
			p.PermissionMode, p.KeepLowerAccess = &normMode, true
		}
		if workspaceChangeRequested {
			targetProjectID := existing.ProjectID
			projectChanged := false
			if p.ProjectID != nil {
				targetProjectID = strings.TrimSpace(*p.ProjectID)
				p.ProjectID = &targetProjectID
				projectChanged = targetProjectID != existing.ProjectID
			}

			targetMode := existing.WorktreeMode
			modeChanged := false
			if p.WorktreeMode != nil {
				targetMode = strings.TrimSpace(*p.WorktreeMode)
				p.WorktreeMode = &targetMode
				modeChanged = targetMode != existing.WorktreeMode
			}

			if existing.Kind == protocol.ThreadKindCaptain {
				if (p.ProjectID != nil && targetProjectID == "") || (p.WorktreeMode != nil && targetMode == "scratch") {
					return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "Captains must remain attached to a project", false)
				}
			}

			explicitPath := ""
			hasExplicitPath := false
			if p.WorktreePath != nil {
				explicitPath = strings.TrimSpace(*p.WorktreePath)
				hasExplicitPath = explicitPath != ""
			}
			if isAgent && hasExplicitPath && explicitPath != strings.TrimSpace(existing.WorktreePath) {
				canonPath, verr := s.validateAgentWorktreePath(ctx, explicitPath, existing.WorktreePath)
				if verr != nil {
					return nil, verr
				}
				explicitPath = canonPath
				p.WorktreePath = &explicitPath
			}

			baseBranch := ""
			if p.BaseBranch != nil {
				baseBranch = strings.TrimSpace(*p.BaseBranch)
			}

			explicitBranch := ""
			if p.Branch != nil {
				explicitBranch = strings.TrimSpace(*p.Branch)
			}

			titleForWT := existing.Title
			if p.Title != nil && strings.TrimSpace(*p.Title) != "" {
				titleForWT = strings.TrimSpace(*p.Title)
			}

			defer s.engine.UseFolders()()
			switch {
			case hasExplicitPath || targetMode == "existing_worktree":
				wtPath, verr := validateExistingWorktreeDir(explicitPath)
				if verr != nil {
					return nil, verr
				}
				if targetProjectID != "" {
					if _, perr := s.store.GetProject(ctx, targetProjectID); perr != nil {
						return nil, perr
					}
				}
				p.WorktreePath = &wtPath
				if p.WorktreeMode == nil && (existing.WorktreeMode == "" || existing.WorktreeMode == "scratch") {
					mode := "existing_worktree"
					p.WorktreeMode = &mode
				}
				if explicitBranch == "" {
					br := firstString(s.detectBranch(ctx, wtPath), baseBranch)
					p.Branch = &br
				}

			case (p.ProjectID != nil && targetProjectID == "") || (targetMode == "scratch" && (modeChanged || projectChanged || existing.WorktreePath == "")):
				if s.worktrees == nil {
					return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, "worktree manager unavailable", false)
				}
				scratchDir := existing.WorktreePath
				if existing.WorktreeMode != "scratch" || strings.TrimSpace(scratchDir) == "" || projectChanged {
					var serr error
					scratchDir, serr = s.worktrees.EnsureScratch(existing.ID)
					if serr != nil {
						return nil, protocol.NewRPCError(protocol.ErrCodeFSError, fmt.Sprintf("failed to create scratch directory: %v", serr), false)
					}
				}
				mode := "scratch"
				p.WorktreeMode = &mode
				p.WorktreePath = &scratchDir
				if p.Branch == nil {
					empty := ""
					p.Branch = &empty
				}

			case targetProjectID != "" && (projectChanged || modeChanged || p.BaseBranch != nil || (targetMode == "worktree" && existing.WorktreePath == "")):
				proj, perr := s.store.GetProject(ctx, targetProjectID)
				if perr != nil {
					return nil, perr
				}
				if strings.TrimSpace(proj.RootPath) == "" {
					return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, fmt.Sprintf("project %q has no rootPath configured", proj.Name), false)
				}
				if targetMode == "" || (projectChanged && p.WorktreeMode == nil && targetMode == "scratch") {
					targetMode = "checkout"
					p.WorktreeMode = &targetMode
				}
				switch targetMode {
				case "worktree":
					if s.worktrees == nil {
						return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, "worktree manager unavailable", false)
					}
					all, lerr := s.store.ListWorktrees(ctx, protocol.WorktreeListParams{ProjectID: proj.ID, IncludeArchived: true})
					if lerr != nil {
						return nil, lerr
					}
					own := slices.IndexFunc(all, func(w protocol.Worktree) bool {
						return w.ThreadID == existing.ID && (projectChanged || modeChanged) || w.Path == existing.WorktreePath && !projectChanged && !modeChanged
					})
					if own >= 0 {
						titleForWT, proj.RootPath = filepath.Base(all[own].Path), all[own].RepoPath
					}
					wt, werr := s.worktrees.Ensure(ctx, git.EnsureWorktreeParams{
						RepoPath:   proj.RootPath,
						ProjectID:  proj.ID,
						ThreadID:   existing.ID,
						Name:       titleForWT,
						New:        own < 0,
						Branch:     explicitBranch,
						BaseBranch: firstString(baseBranch, proj.DefaultBranch),
					})
					if werr != nil {
						return nil, protocol.NewRPCError(protocol.ErrCodeGitError, fmt.Sprintf("failed to create worktree: %v", werr), false)
					}
					wtPath := wt.Path
					wtBranch := wt.Branch
					wtMode := "worktree"
					p.WorktreePath = &wtPath
					p.WorktreeMode = &wtMode
					p.Branch = &wtBranch
					createdWT = &wt
				default:
					wtPath := proj.RootPath
					p.WorktreePath = &wtPath
					if p.Branch == nil {
						br := firstString(s.detectBranch(ctx, proj.RootPath), proj.DefaultBranch)
						p.Branch = &br
					}
				}

			case targetProjectID == "" && targetMode == "worktree":
				return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "projectId or worktreePath is required for worktree mode", false)
			}
		}

		th, err := s.engine.SaveThreadSettings(ctx, p)
		if err != nil {
			return nil, err
		}
		if createdWT != nil {
			createdWT.ThreadID = th.ID
			savedWT, werr := s.store.UpsertWorktree(ctx, *createdWT)
			if werr != nil {
				return nil, werr
			}
			s.engine.EmitHint(ctx, protocol.TableWorktrees, protocol.HintInsert, savedWT.ID, protocol.HintScopes{
				ProjectID: savedWT.ProjectID,
				ThreadID:  th.ID,
			})
		}
		if workspaceChangeRequested && existing.WorktreePath != th.WorktreePath {
			if th.WorktreePath != "" {
				_, _ = s.engine.ScanThreadArtifacts(ctx, th)
			}
			if !existing.AtWork() && existing.Status != protocol.ThreadStatusWaiting {
				_ = s.engine.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: th.ID, Teardown: true})
			}
		}
		s.engine.NotifyThreadChanged(th.ID)
		s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, th.ID, protocol.HintScopes{
			ProjectID: th.ProjectID,
			ThreadID:  th.ID,
		})
		return th, nil

	case protocol.MethodThreadDeletePreview:
		p, err := decodeParams[protocol.ThreadDeletePreviewParams](req.Params)
		if err != nil {
			return nil, err
		}
		return s.deletionPreview(ctx, p.IDs)

	case protocol.MethodThreadDelete:
		p, err := decodeParams[protocol.ThreadDeleteParams](req.Params)
		if err != nil {
			return nil, err
		}
		_, hostID, ended := s.endStart(ctx, p.ID)
		if ended {
			return protocol.OKResult{OK: true}, nil
		}
		var res any = protocol.OKResult{OK: true}
		if hostID != "" {
			res, err = s.deleteRemoteThread(ctx, hostID, p)
		} else {
			err = s.deleteThreadHere(ctx, p)
		}
		if err != nil {
			return nil, err
		}
		s.launches.dismissCrew(p.ID, false) // The failed start of it, if any.
		return res, nil

	case protocol.MethodThreadArchive:
		p, err := decodeParams[protocol.ThreadToggleParams](req.Params)
		if err != nil {
			return nil, err
		}
		hostID := ""
		if !p.Value {
			hostID = s.resolveThreadHost(ctx, p.ID)
		} else if starting, at, ended := s.endStart(ctx, p.ID); ended {
			starting.Archived = true
			return starting, nil
		} else {
			hostID = at
		}
		if hostID != "" {
			var remote protocol.Thread
			if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodThreadArchive, p, &remote); err != nil {
				return nil, err
			}
			s.takeRemoteThread(&remote, hostID)
			if link, err := s.store.CrewLink(ctx, p.ID); err == nil {
				if err := s.store.DescribeCrewLink(ctx, p.ID, link.Title, p.Value); err != nil {
					return nil, err
				}
			}
			if shadow, err := s.store.GetThread(ctx, p.ID); err == nil && shadow.Subagent != nil && shadow.HostID == hostID {
				if _, err := s.store.SetThreadArchived(ctx, p.ID, p.Value); err != nil {
					return nil, err
				}
				s.engine.ReleaseSubagentAncestors(ctx, shadow.ParentThreadID, shadow.ActiveRunID)
			}
			if p.Value {
				s.maybeStopIdleEphemeralSandbox(ctx, hostID)
			}
			return remote, nil
		}
		if p.Value {
			target, err := s.store.GetThread(ctx, p.ID)
			if err != nil {
				return nil, err
			}
			if p.IfLastMessage != nil { // Before anything else ends.
				if err := s.engine.ArchiveIfLast(ctx, p.ID, *p.IfLastMessage, false); err != nil {
					return nil, err
				}
			}
			if err := s.cleanupSubagents(ctx, target, nil); err != nil {
				if p.IfLastMessage == nil {
					return nil, err
				}
				slog.Warn("subagents of an archived thread go on", "thread", p.ID, "err", err)
			}
		}
		var th protocol.Thread
		if p.Value && p.IfLastMessage != nil {
			th, err = s.store.GetThread(ctx, p.ID) // Somebody may have brought it back since.
		} else {
			th, err = s.engine.SetArchived(ctx, p.ID, p.Value)
		}
		if err != nil {
			return nil, err
		}
		if p.Value {
			if th.Subagent != nil {
				s.engine.ReleaseSubagentAncestors(ctx, th.ParentThreadID, th.ActiveRunID)
			}
			s.engine.ClearPromptSuggestion(th.ID)
		}
		s.engine.NotifyThreadChanged(th.ID)
		s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, th.ID, protocol.HintScopes{ProjectID: th.ProjectID, ThreadID: th.ID})
		return th, nil

	case protocol.MethodThreadPin:
		p, err := decodeParams[protocol.ThreadToggleParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ID); hostID != "" {
			var remote protocol.Thread
			if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodThreadPin, p, &remote); err != nil {
				return nil, err
			}
			remote.HostID = hostID
			return remote, nil
		}
		th, err := s.store.SetThreadPinned(ctx, p.ID, p.Value)
		if err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, th.ID, protocol.HintScopes{ProjectID: th.ProjectID, ThreadID: th.ID})
		return th, nil

	case protocol.MethodThreadSettle:
		p, err := decodeParams[protocol.ThreadToggleParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ID); hostID != "" {
			var remote protocol.Thread
			if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodThreadSettle, p, &remote); err != nil {
				return nil, err
			}
			remote.HostID = hostID
			return remote, nil
		}
		th, err := s.store.SetThreadSettled(ctx, p.ID, p.Value)
		if err != nil {
			return nil, err
		}
		s.engine.NotifyThreadChanged(th.ID)
		s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, th.ID, protocol.HintScopes{ProjectID: th.ProjectID, ThreadID: th.ID})
		return th, nil

	case protocol.MethodThreadMarkRead:
		p, err := decodeParams[protocol.ThreadMarkReadParams](req.Params)
		if err != nil {
			return nil, err
		}
		return s.markThreadRead(ctx, p)

	case protocol.MethodThreadFork:
		p, err := decodeParams[protocol.ThreadForkParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
			var remote protocol.Thread
			if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodThreadFork, p, &remote); err != nil {
				return nil, err
			}
			s.takeRemoteThread(&remote, hostID)
			return remote, nil
		}
		if from, err := s.store.GetThread(ctx, p.ThreadID); err == nil {
			if err := s.refuseCrewHere(ctx, from.CaptainID); err != nil {
				return nil, err
			}
		}
		return s.engine.ForkThread(ctx, req.CommandID, p)

	case protocol.MethodThreadCreateSide:
		p, err := decodeParams[protocol.ThreadCreateSideParams](req.Params)
		if err != nil {
			return nil, err
		}
		firstID, unlockCommand, err := s.engine.CreatedThread(ctx, req.CommandID, req.Method)
		if err != nil {
			return nil, err
		}
		defer unlockCommand()
		if firstID != "" {
			return s.threadAnywhere(ctx, firstID)
		}
		if hostID := s.resolveThreadHost(ctx, p.ParentThreadID); hostID != "" {
			var remote protocol.Thread
			if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodThreadCreateSide, p, &remote); err != nil {
				return nil, err
			}
			s.takeRemoteThread(&remote, hostID)
			if err := s.engine.RecordCommand(ctx, req.CommandID, req.Method, remote.ID); err != nil {
				return nil, err
			}
			return remote, nil
		}
		defer s.engine.UseFolders()()
		parent, err := s.store.GetThread(ctx, p.ParentThreadID)
		if err != nil {
			return nil, err
		}
		if err := s.refuseCrewHere(ctx, parent.CaptainID); err != nil {
			return nil, err
		}
		side, err := s.store.CreateThread(ctx, protocol.ThreadCreateParams{
			Kind:           protocol.ThreadKindSideThread,
			ProjectID:      parent.ProjectID,
			ParentThreadID: parent.ID,
			CaptainID:      parent.CaptainID,
			Title:          p.Title,
			ProviderID:     parent.ProviderID,
			ModelID:        parent.ModelID,
			Effort:         parent.Effort,
			PermissionMode: parent.PermissionMode,
			WorktreePath:   parent.WorktreePath,
			WorktreeMode:   parent.WorktreeMode,
		})
		if err != nil {
			return nil, err
		}
		if err := s.engine.RecordCommand(ctx, req.CommandID, req.Method, side.ID); err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintInsert, side.ID, protocol.HintScopes{
			ProjectID:    side.ProjectID,
			ThreadID:     side.ID,
			RootThreadID: parent.ID,
		})
		if strings.TrimSpace(p.InitialPrompt) != "" {
			_, _ = s.engine.SendMessage(ctx, orchestrator.PromptCommandID(req.CommandID), protocol.MessageSendParams{
				ThreadID:  side.ID,
				Text:      p.InitialPrompt,
				StartedBy: startedBy(ctx, ""),
			})
		}
		return side, nil

	case protocol.MethodThreadChildren:
		p, err := decodeParams[protocol.IDParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ID); hostID != "" {
			var remote protocol.ThreadChildrenResult
			if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodThreadChildren, p, &remote); err != nil {
				if shouldFallbackToRemoteHistoryCache(err) {
					if children, cerr := s.store.ListRemoteThreadChildrenReplica(ctx, p.ID); cerr == nil {
						if _, ok, rerr := s.store.GetRemoteThreadReplica(ctx, p.ID); rerr == nil && (ok || len(children) > 0) {
							return protocol.ThreadChildrenResult{Children: children}, nil
						}
					}
				}
				return nil, err
			}
			for i := range remote.Children {
				if s.takeRemoteThread(&remote.Children[i], hostID) {
					_ = s.store.UpsertRemoteThreadReplicaMeta(ctx, hostID, remote.Children[i])
				}
			}
			return remote, nil
		}
		children, err := s.store.ListThreadChildren(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		s.hydrateThreadsAttention(ctx, children)
		return protocol.ThreadChildrenResult{Children: children}, nil

	case protocol.MethodThreadStop:
		p, err := decodeParams[protocol.ThreadStopParams](req.Params)
		if err != nil {
			return nil, err
		}
		_, hostID, ended := s.endStart(ctx, p.ThreadID)
		if ended {
			return protocol.OKResult{OK: true}, nil
		}
		if hostID != "" {
			return s.hosts.ProxyCommand(ctx, hostID, protocol.MethodThreadStop, req.CommandID, p)
		}
		if err := s.engine.StopThread(ctx, req.CommandID, p); err != nil {
			return nil, err
		}
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodThreadStopBackground:
		p, err := decodeParams[protocol.ThreadStopBackgroundParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
			return s.hosts.ProxyRPC(ctx, hostID, req.Method, p)
		}
		if err := s.engine.StopBackground(ctx, p); err != nil {
			return nil, err
		}
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodThreadAtLimitReset:
		p, err := decodeParams[protocol.ThreadAtLimitResetParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
			return s.hosts.ProxyRPC(ctx, hostID, req.Method, p)
		}
		if err := s.engine.ChooseAtLimitReset(ctx, p); err != nil {
			return nil, err
		}
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodThreadCompact:
		p, err := decodeParams[protocol.ThreadCompactParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
			res, err := s.hosts.ProxyRPC(ctx, hostID, protocol.MethodThreadCompact, p)
			if err == nil {
				_ = s.store.ClearRemoteThreadHistoryMessages(ctx, hostID, p.ThreadID)
				s.scheduleRemoteHistorySync(hostID, p.ThreadID)
			}
			return res, err
		}
		if err := s.engine.CompactThread(ctx, req.CommandID, p); err != nil {
			return nil, err
		}
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodThreadRegenerateTitle:
		p, err := decodeParams[protocol.IDParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ID); hostID != "" {
			var remote protocol.Thread
			if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodThreadRegenerateTitle, p, &remote); err != nil {
				return nil, err
			}
			remote.HostID = hostID
			return remote, nil
		}
		return s.engine.RegenerateTitle(ctx, p.ID)

	case protocol.MethodThreadRollbackUnasked:
		return nil, errors.New("nothing was rolled back: this version of Nova can't show first which files change. Update Nova on this device")

	case protocol.MethodThreadRollback:
		p, err := decodeParams[protocol.ThreadRollbackParams](req.Params)
		if err != nil {
			return nil, err
		}
		if p.State == "" {
			return nil, fmt.Errorf("%w: a rollback needs the state of its preview", store.ErrInvalidInput)
		}
		if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
			res, err := s.hosts.ProxyRPC(ctx, hostID, protocol.MethodThreadRollback, p)
			if err == nil {
				_ = s.store.ClearRemoteThreadHistoryMessages(ctx, hostID, p.ThreadID)
				s.scheduleRemoteHistorySync(hostID, p.ThreadID)
			}
			return res, err
		}
		undo, err := s.engine.RollbackThread(ctx, req.CommandID, p)
		if err != nil {
			return nil, err
		}
		return protocol.ThreadRollbackResult{OK: true, Undo: undo}, nil

	case protocol.MethodThreadRollbackPreview:
		p, err := decodeParams[protocol.ThreadRollbackParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodThreadRollbackPreview, p)
		}
		return s.engine.PreviewRollback(ctx, p)

	case protocol.MethodThreadRollbackState:
		p, err := decodeParams[protocol.IDParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ID); hostID != "" {
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodThreadRollbackState, p)
		}
		undo, err := s.engine.RollbackState(ctx, p.ID)
		return protocol.ThreadRollbackStateResult{Undo: undo}, err

	case protocol.MethodThreadRollbackUndo:
		p, err := decodeParams[protocol.ThreadRollbackUndoParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
			res, err := s.hosts.ProxyRPC(ctx, hostID, protocol.MethodThreadRollbackUndo, p)
			if err == nil {
				s.scheduleRemoteHistorySync(hostID, p.ThreadID)
			}
			return res, err
		}
		return protocol.OKResult{OK: true}, s.engine.UndoRollback(ctx, req.CommandID, p)

	case protocol.MethodThreadReadToolOutput:
		p, err := decodeParams[protocol.ThreadReadToolOutputParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodThreadReadToolOutput, p)
		}
		if j := s.store.Journal(); j != nil {
			if p.ItemID != "" {
				return j.ReadItemToolOutput(p.ThreadID, p.ItemID, p.Offset, p.Limit)
			}
			return j.ReadToolOutput(p.ThreadID, p.Offset, p.Limit)
		}
		return protocol.ThreadReadToolOutputResult{EOF: true}, nil

	case protocol.MethodThreadReadToolInput:
		p, err := decodeParams[protocol.ThreadReadToolInputParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodThreadReadToolInput, p)
		}
		input, err := s.store.ToolInput(ctx, p.ThreadID, p.ItemID)
		return protocol.ThreadReadToolInputResult{Input: input}, err

	case protocol.MethodThreadContextPreview:
		p, err := decodeParams[protocol.IDParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ID); hostID != "" {
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodThreadContextPreview, p)
		}
		return s.engine.BuildContextPreview(ctx, p.ID)

	case protocol.MethodThreadMoveHost:
		p, err := decodeParams[protocol.ThreadMoveHostParams](req.Params)
		if err != nil {
			return nil, err
		}
		if s.hosts == nil {
			return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, "host manager unavailable", false)
		}
		p.ThreadID, p.TargetHostID = strings.TrimSpace(p.ThreadID), strings.TrimSpace(p.TargetHostID)
		// One move at a time, or each of them makes a thread that goes on.
		if to, taken := s.moves.LoadOrStore(p.ThreadID, s.hostLabel(ctx, p.TargetHostID)); taken {
			return nil, protocol.NewRPCError(protocol.ErrCodeConflict, fmt.Sprintf("This thread is already being moved to %s.", to), false)
		}
		defer s.moves.Delete(p.ThreadID)
		ctx, cancel := context.WithTimeout(ctx, moveLimit)
		defer cancel()
		captain, cerr := s.captain(ctx, p.ThreadID)
		isCaptain := cerr == nil && captain.Kind == protocol.ThreadKindCaptain
		done, noCaptain := s.placeCaptain(ctx, p.TargetHostID, "") // Its machine may still say that it is one.
		defer done()
		p.NoCaptain = noCaptain
		if isCaptain && p.NoCaptain != nil {
			return nil, p.NoCaptain
		}
		leave, err := s.enterSandbox(ctx, p.TargetHostID, req.Method)
		if err != nil {
			return nil, err
		}
		defer leave()
		p.SourceHostID = s.resolveThreadHost(ctx, p.ThreadID)
		owner, err := s.threadOnRecord(ctx, p.ThreadID)
		if err != nil {
			return nil, err
		}
		p.SourceRunsIt = owner != ""
		var res protocol.ThreadMoveHostResult
		move := func(id string) (string, error) {
			p.CaptainID = id
			var err error
			res, err = hosts.MoveThreadToHost(ctx, s.store, s.git, s.hosts, s.engine, p)
			return res.TargetThread.ID, err
		}
		if isCaptain {
			mode, merr := hosts.AccessOf(ctx, captain, s.store.GetPreferences)
			if merr != nil {
				return nil, merr
			}
			p.CaptainAccess = func(ctx context.Context) (protocol.PermissionMode, error) {
				now, err := s.captain(ctx, p.ThreadID)
				if err != nil {
					return "", err
				}
				return hosts.AccessOf(ctx, now, s.store.GetPreferences)
			}
			if s.isRemoteHost(captain.HostID) {
				p.SourceHostID = captain.HostID
			}
			err = s.makeCaptain(ctx, p.TargetHostID, captain.Title, mode, move)
		} else {
			_, err = move("")
		}
		if err != nil && res.TargetThread.ID == "" {
			return nil, err
		}
		if s.isRemoteHost(res.TargetHostID) && res.TargetThread.ID != "" {
			res.TargetThread.HostID = res.TargetHostID
			s.rememberRemoteThreadInfo(res.TargetThread, res.TargetHostID)
		}
		s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintInsert, res.TargetThread.ID, protocol.HintScopes{
			HostID:    res.TargetHostID,
			ProjectID: res.TargetThread.ProjectID,
			ThreadID:  res.TargetThread.ID,
		})
		if err != nil {
			return nil, err // The new thread is there without the conversation.
		}
		if p.ArchiveSource && res.SourceThreadID != "" {
			s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, res.SourceThreadID, protocol.HintScopes{
				HostID:   res.SourceHostID,
				ThreadID: res.SourceThreadID,
			})
		}
		return res, nil

	case protocol.MethodThreadNotify:
		p, err := decodeNotify(req.Params)
		if err != nil {
			return nil, err
		}
		if p.ThreadID = strings.TrimSpace(p.ThreadID); p.ThreadID == "" {
			return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "threadId is required", false)
		}
		p.Delivery = strings.ToLower(strings.TrimSpace(p.Delivery))
		// Before its route: crew on the hub may have their Captain on a VM.
		if res, ok, err := s.notifyElsewhere(ctx, p); ok {
			return res, err
		} else if t, ok := targetIn(ctx, p.ThreadID); ok && !t.Found {
			return nil, fmt.Errorf("%w: thread %s", store.ErrNotFound, t.ID)
		}
		if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
			if rpcScopeFromContext(ctx) == protocol.ScopeAgent {
				if !p.NoWake {
					awake, err := s.wakeCrewVM(ctx, hostID)
					if err != nil {
						return nil, err
					}
					defer awake()
				}
				own := agentThreadFromContext(ctx)
				if own == "" { // Nobody to check again later, or to tell.
					return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodThreadNotify, p)
				}
				p.FromThreadID = own
			}
			return s.notifyOrKeep(ctx, hostID, req.CommandID, p)
		}
		if own := agentThreadFromContext(ctx); own != "" {
			p.FromThreadID = own
		}
		res, err := s.engine.DeliverAgentNotification(ctx, orchestrator.AgentNotificationParams{
			CommandID:      req.CommandID,
			TargetThreadID: p.ThreadID,
			FromThreadID:   p.FromThreadID,
			FromTitle:      p.FromTitle,
			State:          p.State,
			Status:         p.Status,
			Summary:        p.Summary,
			Delivery:       p.Delivery,
		})
		if err != nil {
			return nil, err
		}
		return protocol.ThreadNotifyResult{
			Item:   res.Item,
			Result: res.Result,
		}, nil

	case protocol.MethodCrewNews:
		p, err := decodeParams[protocol.CrewNewsParams](req.Params)
		own := agentThreadFromContext(ctx)
		if err != nil || own == "" {
			return protocol.CrewNewsResult{}, err // Whoever else reads a chat marks nothing.
		}
		news, err := s.engine.CrewNews(ctx, own, p)
		return protocol.CrewNewsResult{News: news}, err

	case protocol.MethodThreadPromptSuggestion:
		p, err := decodeParams[protocol.IDParams](req.Params)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(p.ID) == "" {
			return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "id is required", false)
		}
		if hostID := s.resolveThreadHost(ctx, p.ID); hostID != "" {
			var remote protocol.ThreadPromptSuggestionResult
			if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodThreadPromptSuggestion, p, &remote); err != nil {
				return nil, err
			}
			return remote, nil
		}
		return protocol.ThreadPromptSuggestionResult{
			Suggestion: s.engine.GetPromptSuggestion(p.ID),
		}, nil
	}
	return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, req.Method, false)
}

// --- 5. message.* ---

func (s *Server) handleMessageRPC(ctx context.Context, req protocol.Request) (any, error) {
	if out, waits, err := s.handleWaitingMessageRPC(ctx, req); waits {
		return out, err
	}
	res, err := s.handleThreadMessageRPC(ctx, req)
	switch r := res.(type) {
	case protocol.MessageListResult:
		p, _ := decodeParams[protocol.MessageListParams](req.Params)
		if p.BeforeItems != nil {
			return r, err
		}
		r.Queue = s.withWaiting(ctx, p.ThreadID, r.Queue)
		r.Requests = s.engine.WithPlanAccess(s.withAnswers(ctx, r.Requests, "")...)
		return r, err
	case protocol.MessageQueueListResult:
		p, _ := decodeParams[protocol.IDParams](req.Params)
		r.Items = s.withWaiting(ctx, p.ID, r.Items)
		return r, err
	}
	return res, err
}

func (s *Server) handleThreadMessageRPC(ctx context.Context, req protocol.Request) (any, error) {
	if out, kept, err := s.handleKeptThreadRPC(ctx, req); kept {
		return out, err
	}
	switch req.Method {
	case protocol.MethodMessageList:
		p, err := decodeParams[protocol.MessageListParams](req.Params)
		if err != nil {
			return nil, err
		}
		if c := p.BeforeItems; c != nil {
			p.BeforeID, p.Limit, p.SinceSeq, p.PageTurnItems = c.BeforeID, c.Limit, 0, true
		}
		p.AllTurnItems = !p.ItemsByPage
		hostID := s.resolveThreadHost(ctx, p.ThreadID)
		if hostID == "" {
			if _, gerr := s.store.GetThread(ctx, p.ThreadID); gerr != nil {
				if cachedHostID, ok, _ := s.store.LookupRemoteThreadHistoryCacheHost(ctx, p.ThreadID); ok {
					hostID = cachedHostID
				}
			}
		}
		if hostID != "" {
			fresh := p.SinceSeq == 0
			p.SinceSeq = s.sinceForWaiting(ctx, p)
			if p.CacheOnly {
				// The app asks only for the copy while the connection is down.
				if p.Opened && s.hosts.ConnectedPeerClient(hostID) == nil && s.runsOnBoat(ctx, hostID) != nil {
					s.repairByUse(hostID)
				}
				cached, ok, cerr := s.store.GetRemoteThreadHistoryCache(ctx, p)
				if cerr != nil {
					return nil, cerr
				}
				if !ok {
					return protocol.MessageListResult{Messages: []protocol.Message{}, Cached: true}, nil
				}
				return cached, nil
			}
			remoteParams := p
			remoteParams.CacheOnly = false
			if p.Opened {
				ctx = context.WithValue(ctx, openedChatKey{}, true)
			}
			var remote protocol.MessageListResult
			if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodMessageList, remoteParams, &remote); err != nil {
				waits := s.hasWaiting(ctx, p.ThreadID)
				if shouldFallbackToRemoteHistoryCache(err) || waits {
					cached, ok, cerr := s.store.GetRemoteThreadHistoryCache(ctx, p)
					if cerr == nil && ok {
						return cached, nil
					}
					if cerr == nil && waits && fresh {
						// Neither the hub nor the app has the chat, only what waits for it.
						return protocol.MessageListResult{Messages: []protocol.Message{}, Cached: true}, nil
					}
				}
				return nil, err
			}
			if p.BeforeItems != nil {
				if remote.Messages != nil {
					// An older machine only understands BeforeID. If messages
					// arrived, walk back to the original end of the window.
					for end := p.BeforeItems.ThroughID; end != "" && len(remote.Messages) > 0; {
						i := slices.IndexFunc(remote.Messages, func(m protocol.Message) bool { return m.ID == end })
						if i == len(remote.Messages)-1 || i < 0 && !remote.HasMore {
							break
						}
						before := remote.Messages[i+1].ID // first message if the entire page is newer
						if before == remoteParams.BeforeID || before == "" {
							break
						}
						remoteParams.BeforeID = before
						remote = protocol.MessageListResult{}
						if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodMessageList, remoteParams, &remote); err != nil {
							return nil, err
						}
					}
					err = s.store.PagePeerItems(ctx, &remote, p)
				}
				return remote, err
			}
			for _, r := range remote.Requests {
				s.rememberRemoteRequest(r.ID, hostID)
			}
			// The replica must remain complete for older apps. Only its
			// background sync writes it when a reply has gaps.
			if len(remote.Earlier) > 0 {
				s.scheduleRemoteHistorySync(hostID, p.ThreadID)
				return remote, nil
			}
			if short := p.BeforeID == "" && p.Limit > 0 && p.Limit < remoteHistoryCacheDefaultLimit; short && remote.HasMore {
				// It would leave a gap in the copy more often than a whole page.
				s.scheduleRemoteHistorySync(hostID, p.ThreadID)
			} else if owner, _ := s.threadOnRecord(ctx, p.ThreadID); owner == hostID && (!remote.Unchanged || s.store.GetRemoteThreadReplicaHighSeq(ctx, p.ThreadID) > 0) {
				_ = s.store.UpsertRemoteThreadHistoryCache(ctx, hostID, remoteParams, remote)
			} else {
				s.scheduleRemoteHistorySync(hostID, p.ThreadID)
			}
			if p.PageTurnItems {
				err = s.store.PagePeerItems(ctx, &remote, p)
			}
			return remote, err
		}
		res, err := s.store.ListMessages(ctx, p)
		if err != nil {
			return nil, err
		}
		s.engine.MarkSteerPending(p.ThreadID, res.Messages)
		return res, nil

	case protocol.MethodMessageSend:
		p, err := decodeMessage(req.Params)
		if err != nil {
			return nil, err
		}
		p.ThreadID = strings.TrimSpace(p.ThreadID) // Before any lookup, as each finds it by the exact ID.
		isAgent := rpcScopeFromContext(ctx) == protocol.ScopeAgent
		p.StartedBy = startedBy(ctx, p.StartedBy)
		if th, ok := s.unstartedCrew(ctx, p.ThreadID); ok {
			if th.LastError != "" {
				return nil, refuse(protocol.ErrCodePrecondition, "%s", th.LastError)
			}
			return nil, protocol.NewRPCError(protocol.ErrCodeConflict, "This crew thread is still starting. Send the message once it runs.", true)
		}
		if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
			if !isAgent {
				return s.sendOrKeep(ctx, hostID, req.CommandID, p, nil)
			}
			awake, err := s.wakeCrewVM(ctx, hostID)
			if err != nil {
				return nil, err
			}
			defer awake()
			if agentThreadFromContext(ctx) != "" {
				return s.messageOrKeep(ctx, hostID, req.CommandID, p)
			}
			ctx, err := s.prepareMessageHost(ctx, hostID)
			if err != nil {
				return nil, err
			}
			p.CommandID = req.CommandID
			return s.sendToHostForAgent(ctx, hostID, p, false, nil)
		}
		if isAgent {
			th, terr := s.store.GetThread(ctx, p.ThreadID)
			if terr != nil {
				return nil, terr
			}
			if strings.TrimSpace(string(p.PermissionMode)) != "" {
				normMode, cerr := enforceServerPermissionCeiling(s.effectivePermissionMode(ctx, th), p.PermissionMode)
				if cerr != nil {
					return nil, cerr
				}
				p.PermissionMode = normMode
			}
		}
		return s.engine.SendMessage(ctx, req.CommandID, p)

	case protocol.MethodMessageSteer:
		p, err := decodeMessage(req.Params)
		if err != nil {
			return nil, err
		}
		p.StartedBy = startedBy(ctx, p.StartedBy)
		if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
			p.Delivery = "steer"
			return s.sendOrKeep(ctx, hostID, req.CommandID, p, nil)
		}
		return s.engine.SteerMessage(ctx, req.CommandID, p)

	case protocol.MethodMessageEdit:
		p, err := decodeParams[protocol.MessageEditParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
			ctx, err := s.prepareMessageHost(ctx, hostID)
			if err != nil {
				return nil, err
			}
			return s.proxyRemoteThreadRPC(ctx, p.ThreadID, hostID, protocol.MethodMessageEdit, p, true)
		}
		return s.engine.EditMessage(ctx, cmp.Or(p.CommandID, req.CommandID), p)

	case protocol.MethodMessageRetry:
		p, err := decodeParams[protocol.MessageRetryParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
			ctx, err := s.prepareMessageHost(ctx, hostID)
			if err != nil {
				return nil, err
			}
			return s.proxyRemoteThreadRPC(ctx, p.ThreadID, hostID, protocol.MethodMessageRetry, p, true)
		}
		return s.engine.RetryMessage(ctx, req.CommandID, p)

	case protocol.MethodMessageSwitchVer:
		p, err := decodeParams[protocol.MessageSwitchVersionParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodMessageSwitchVer, p)
		}
		return s.engine.SwitchMessageVersion(ctx, p)

	case protocol.MethodMessageQueueList:
		p, err := decodeParams[protocol.IDParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ID); hostID != "" {
			return s.remoteQueue(ctx, hostID, p)
		}
		items, err := s.store.ListQueuedMessages(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		return protocol.MessageQueueListResult{Items: items}, nil

	case protocol.MethodMessageQueueCancel:
		p, err := decodeParams[protocol.MessageQueueItemParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodMessageQueueCancel, p)
		}
		if err := s.engine.QueueCancel(ctx, req.CommandID, p.ThreadID, p.ItemID); err != nil {
			return nil, err
		}
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodMessageQueueNow:
		p, err := decodeParams[protocol.MessageQueueItemParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
			ctx, err := s.prepareMessageHost(ctx, hostID)
			if err != nil {
				return nil, err
			}
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodMessageQueueNow, p)
		}
		return s.engine.QueueSendNow(ctx, req.CommandID, p.ThreadID, p.ItemID)

	case protocol.MethodMessageQueueEdit:
		p, err := decodeParams[protocol.MessageQueueEditParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
			ctx, err := s.prepareMessageHost(ctx, hostID)
			if err != nil {
				return nil, err
			}
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodMessageQueueEdit, p)
		}
		return s.engine.QueueEdit(ctx, p)

	case protocol.MethodMessageInterruptSteer:
		p, err := decodeParams[protocol.MessageInterruptSteerParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodMessageInterruptSteer, p)
		}
		return s.engine.InterruptSteer(ctx, p.ThreadID, p.MessageID)
	}
	return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, req.Method, false)
}

// --- 6. request.* ---

func (s *Server) handleRequestRPC(ctx context.Context, req protocol.Request) (any, error) {
	switch req.Method {
	case protocol.MethodRequestList:
		p, err := decodeParams[protocol.RequestListParams](req.Params)
		if err != nil {
			return nil, err
		}
		if p.ThreadID != "" {
			if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
				remote, err := s.remoteCards(ctx, hostID, p)
				if err != nil {
					return nil, err
				}
				for _, r := range remote.Requests {
					s.rememberRemoteRequest(r.ID, hostID)
				}
				return remote, nil
			}
		}
		reqs, err := s.store.ListRuntimeRequests(ctx, p)
		if err != nil {
			return nil, err
		}
		s.engine.WithPlanAccess(reqs...)
		var failed []string
		if p.ThreadID == "" && s.hosts != nil {
			hosts, _ := s.hosts.ListHosts(ctx, protocol.HostListParams{})
			for _, h := range hosts {
				if h.IsLocal || !h.Enabled {
					continue
				}
				var remote protocol.RequestListResult
				if h.Status != protocol.HostStatusOnline || s.askCards(ctx, h.ID, p, &remote) != nil {
					failed = append(failed, h.ID)
					continue
				}
				for _, r := range remote.Requests {
					s.rememberRemoteRequest(r.ID, h.ID)
				}
				reqs = append(reqs, remote.Requests...)
			}
		}
		return protocol.RequestListResult{Requests: reqs, FailedHostIDs: failed}, nil

	case protocol.MethodRequestGet:
		p, err := decodeParams[protocol.IDParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveRequestHost(ctx, p.ID); hostID != "" {
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodRequestGet, p)
		}
		card, err := s.store.GetRuntimeRequest(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		return s.engine.WithPlanAccess(card)[0], nil

	case protocol.MethodRequestCreate:
		p, err := decodeParams[protocol.RequestCreateParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
			var remote protocol.RuntimeRequest
			if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodRequestCreate, p, &remote); err != nil {
				return nil, err
			}
			s.rememberRemoteRequest(remote.ID, hostID)
			return remote, nil
		}
		return s.engine.CreateRuntimeRequest(ctx, p)

	case protocol.MethodRequestResolve:
		given := time.Now()
		p, err := decodeParams[protocol.RequestResolveParams](req.Params)
		if err != nil {
			return nil, err
		}
		hostID, there, err := s.answerHost(ctx, p)
		if err != nil {
			return nil, err
		}
		p.HostID = "" // that machine's own name for itself is another
		if hostID != "" {
			p.ThreadID = cmp.Or(p.ThreadID, there.ThreadID)
			return s.sendOrKeep(ctx, hostID, cmp.Or(req.CommandID, uuid.NewString()), protocol.MessageSendParams{ThreadID: p.ThreadID}, &userAnswer{p, given})
		}
		resolved, answered, err := s.engine.AnswerRequest(ctx, req.CommandID, p)
		if err != nil {
			return nil, err
		}
		if !answered {
			// The thread has the first answer already.
			return protocol.RequestResolveResult{RuntimeRequest: resolved, AlreadyAnswered: true}, nil
		}

		// Ensure thread attention clears cleanly when no pending requests remain.
		remaining, rerr := s.store.ListRuntimeRequests(ctx, protocol.RequestListParams{
			ThreadID: resolved.ThreadID,
			Status:   protocol.RequestStatusPending,
		})
		if rerr == nil && len(remaining) == 0 {
			if th, terr := s.store.GetThread(ctx, resolved.ThreadID); terr == nil && th.NeedsAttention {
				nextStatus := s.engine.RestingStatus(resolved.ThreadID)
				if th.ActiveRunID != "" || s.engine.HasActiveRun(resolved.ThreadID) {
					nextStatus = protocol.ThreadStatusWorking
				}
				_ = s.store.UpdateThreadRuntimeState(ctx, resolved.ThreadID, nextStatus, th.ActiveRunID, false)
				s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, resolved.ThreadID, protocol.HintScopes{
					ProjectID: th.ProjectID,
					ThreadID:  resolved.ThreadID,
				})
			}
		}

		return protocol.RequestResolveResult{RuntimeRequest: resolved, Answered: true}, nil

	case protocol.MethodRequestDismiss:
		p, err := decodeParams[protocol.IDParams](req.Params)
		if err != nil {
			return nil, err
		}
		hostID, _, err := s.onlyHostWithRequest(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		if hostID != "" {
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodRequestDismiss, p)
		}
		return s.engine.DismissRequest(ctx, req.CommandID, p.ID)

	case protocol.MethodRequestCollect:
		p, err := decodeParams[protocol.RequestCollectParams](req.Params)
		if err != nil {
			return nil, err
		}
		// Of the agents, only the one that asked may take the answer. It runs
		// on the machine that has the card.
		card, err := s.store.GetRuntimeRequest(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		if rpcScopeFromContext(ctx) == protocol.ScopeAgent && card.ThreadID != agentThreadFromContext(ctx) {
			return nil, forbidden("only the agent that posted this card can collect its answer")
		}
		return s.engine.CollectRequest(ctx, p)
	}
	return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, req.Method, false)
}

// --- 7. folder.* ---

func (s *Server) handleFolderRPC(ctx context.Context, req protocol.Request) (any, error) {
	switch req.Method {
	case protocol.MethodFolderList:
		folders, err := s.store.ListFolders(ctx)
		if err != nil {
			return nil, err
		}
		return protocol.FolderListResult{Folders: folders}, nil

	case protocol.MethodFolderCreate:
		p, err := decodeParams[protocol.FolderCreateParams](req.Params)
		if err != nil {
			return nil, err
		}
		f, err := s.store.CreateFolder(ctx, p)
		if err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableFolders, protocol.HintInsert, f.ID, protocol.HintScopes{FolderID: f.ID})
		return f, nil

	case protocol.MethodFolderUpdate:
		p, err := decodeParams[protocol.FolderUpdateParams](req.Params)
		if err != nil {
			return nil, err
		}
		f, err := s.store.UpdateFolder(ctx, p)
		if err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableFolders, protocol.HintUpdate, f.ID, protocol.HintScopes{FolderID: f.ID})
		return f, nil

	case protocol.MethodFolderDelete:
		p, err := decodeParams[protocol.IDParams](req.Params)
		if err != nil {
			return nil, err
		}
		if err := s.store.DeleteFolder(ctx, p.ID); err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableFolders, protocol.HintDelete, p.ID, protocol.HintScopes{FolderID: p.ID})
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodFolderReorder:
		p, err := decodeParams[protocol.FolderReorderParams](req.Params)
		if err != nil {
			return nil, err
		}
		if err := s.store.ReorderFolders(ctx, p.FolderIDs); err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableFolders, protocol.HintUpdate, "", protocol.HintScopes{})
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodFolderAssign:
		p, err := decodeParams[protocol.FolderThreadParams](req.Params)
		if err != nil {
			return nil, err
		}
		if err := s.store.AssignThreadToFolder(ctx, p); err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableFolderItems, protocol.HintInsert, p.ThreadID, protocol.HintScopes{FolderID: p.FolderID, ThreadID: p.ThreadID})
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodFolderUnassign:
		p, err := decodeParams[protocol.FolderThreadParams](req.Params)
		if err != nil {
			return nil, err
		}
		if err := s.store.UnassignThreadFromFolder(ctx, p.FolderID, p.ThreadID); err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableFolderItems, protocol.HintDelete, p.ThreadID, protocol.HintScopes{FolderID: p.FolderID, ThreadID: p.ThreadID})
		return protocol.OKResult{OK: true}, nil
	}
	return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, req.Method, false)
}

// --- 8. tag.* ---

func (s *Server) handleTagRPC(ctx context.Context, req protocol.Request) (any, error) {
	switch req.Method {
	case protocol.MethodTagList:
		tags, err := s.store.ListTags(ctx)
		if err != nil {
			return nil, err
		}
		return protocol.TagListResult{Tags: tags}, nil

	case protocol.MethodTagCreate:
		p, err := decodeParams[protocol.TagCreateParams](req.Params)
		if err != nil {
			return nil, err
		}
		tag, err := s.store.CreateTag(ctx, p)
		if err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableTags, protocol.HintInsert, tag.ID, protocol.HintScopes{TagID: tag.ID})
		return tag, nil

	case protocol.MethodTagUpdate:
		p, err := decodeParams[protocol.TagUpdateParams](req.Params)
		if err != nil {
			return nil, err
		}
		tag, err := s.store.UpdateTag(ctx, p)
		if err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableTags, protocol.HintUpdate, tag.ID, protocol.HintScopes{TagID: tag.ID})
		return tag, nil

	case protocol.MethodTagDelete:
		p, err := decodeParams[protocol.IDParams](req.Params)
		if err != nil {
			return nil, err
		}
		if err := s.store.DeleteTag(ctx, p.ID); err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableTags, protocol.HintDelete, p.ID, protocol.HintScopes{TagID: p.ID})
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodTagAssign:
		p, err := decodeParams[protocol.TagThreadParams](req.Params)
		if err != nil {
			return nil, err
		}
		if err := s.store.AssignTagToThread(ctx, p.TagID, p.ThreadID); err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableThreadTags, protocol.HintInsert, p.ThreadID, protocol.HintScopes{TagID: p.TagID, ThreadID: p.ThreadID})
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodTagUnassign:
		p, err := decodeParams[protocol.TagThreadParams](req.Params)
		if err != nil {
			return nil, err
		}
		if err := s.store.UnassignTagFromThread(ctx, p.TagID, p.ThreadID); err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableThreadTags, protocol.HintDelete, p.ThreadID, protocol.HintScopes{TagID: p.TagID, ThreadID: p.ThreadID})
		return protocol.OKResult{OK: true}, nil
	}
	return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, req.Method, false)
}

func (s *Server) deleteThreadHere(ctx context.Context, p protocol.ThreadDeleteParams) error {
	ctx, below, release, err := s.holdForDeletion(ctx, p.ID)
	if err != nil {
		return err
	}
	defer release()
	var th protocol.Thread
	err = s.engine.DeleteThreadRecord(ctx, p.ID, func() error {
		if err := s.checkDeletion(ctx, p, below); err != nil {
			return err
		}
		// From here on it goes, all of it: no half if the caller's connection ends.
		ctx = context.WithoutCancel(ctx)
		th, err = s.store.GetThread(ctx, p.ID)
		if err != nil {
			return err
		}
		s.untrackNewbornCaptain(p.ID)
		if th.Kind == protocol.ThreadKindCaptain {
			s.releaseCrew(ctx, p.ID)
		}
		_ = s.engine.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: p.ID, Teardown: true})
		if err := s.cleanupSubagents(ctx, th, &p); err != nil {
			return err
		}
		s.engine.ClearPromptSuggestion(p.ID)
		s.engine.CleanupThreadMCPConfig(p.ID)
		s.engine.DeleteThreadSecrets(p.ID)
		s.engine.WithdrawAsksAbout(ctx, p.ID)
		return nil
	})
	if err != nil {
		return err
	}
	if th.Subagent != nil {
		s.engine.ReleaseSubagentAncestors(ctx, th.ParentThreadID, th.ActiveRunID)
	}
	s.cleanupThreadVisualFiles(p.ID)
	_ = s.store.DeleteThreadArtifactBlobs(p.ID)
	s.engine.NotifyThreadChanged(p.ID)
	s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintDelete, p.ID, protocol.HintScopes{
		ProjectID: th.ProjectID,
		ThreadID:  p.ID,
	})
	return nil
}

// --- 9. captain.* ---

func threadPage(threads []protocol.Thread, p protocol.ThreadListParams) []protocol.Thread {
	threads = threads[min(max(p.Offset, 0), len(threads)):]
	if p.Limit > 0 {
		threads = threads[:min(p.Limit, len(threads))]
	}
	return threads
}

func matchesThreadListParams(th protocol.Thread, p protocol.ThreadListParams) bool {
	if !p.IncludeArchived && th.Archived {
		return false
	}
	if !p.IncludeSubagent && p.Kind == "" && th.Kind == protocol.ThreadKindSubagent {
		return false
	}
	if p.ProjectID != "" && th.ProjectID != p.ProjectID {
		return false
	}
	if p.FolderID != "" && th.FolderID != p.FolderID {
		return false
	}
	if p.CaptainID != "" && th.CaptainID != p.CaptainID {
		return false
	}
	if p.Kind != "" && th.Kind != p.Kind {
		return false
	}
	if p.Status != "" && th.Status != p.Status {
		return false
	}
	if p.TagID != "" {
		foundTag := false
		for _, t := range th.Tags {
			if t == p.TagID {
				foundTag = true
				break
			}
		}
		if !foundTag {
			return false
		}
	}
	if q := strings.ToLower(strings.TrimSpace(p.Query)); q != "" {
		if !strings.Contains(strings.ToLower(th.Title), q) &&
			!strings.Contains(strings.ToLower(th.Code), q) {
			return false
		}
	}
	return true
}

func (s *Server) handleCaptainRPC(ctx context.Context, req protocol.Request) (any, error) {
	switch req.Method {
	case protocol.MethodCaptainList:
		captains, err := s.store.ListCaptains(ctx)
		if err != nil {
			return nil, err
		}
		seen := make(map[string]struct{}, len(captains))
		for i := range captains {
			if captains[i].HostID == "" {
				captains[i].HostID = hosts.LocalHostIDAlias
			}
			if captains[i].ID != "" {
				seen[captains[i].ID] = struct{}{}
			}
		}
		s.hydrateThreadsAttention(ctx, captains)
		lists, asleep := s.threadsElsewhere(ctx, protocol.ThreadListParams{Kind: protocol.ThreadKindCaptain})
		for _, remote := range lists {
			for _, th := range remote.Threads {
				if _, exists := seen[th.ID]; exists && th.ID != "" {
					continue
				}
				seen[th.ID] = struct{}{}
				captains = append(captains, th)
			}
		}
		for _, th := range asleep {
			if th.ID == "" || th.Archived || th.Kind != protocol.ThreadKindCaptain {
				continue
			}
			if _, exists := seen[th.ID]; exists {
				continue
			}
			seen[th.ID] = struct{}{}
			captains = append(captains, th)
		}
		return protocol.CaptainListResult{Captains: captains, Unrecorded: s.unrecordedCaptains(ctx, captains)}, nil

	case protocol.MethodCaptainCreate:
		p, err := decodeParams[protocol.CaptainCreateParams](req.Params)
		if err != nil {
			return nil, err
		}
		firstID, unlockCommand, err := s.engine.CreatedThread(ctx, req.CommandID, req.Method)
		if err != nil {
			return nil, err
		}
		defer unlockCommand()
		if firstID != "" {
			return s.threadAnywhere(ctx, firstID)
		}
		isAgent := rpcScopeFromContext(ctx) == protocol.ScopeAgent
		if !isAgent && isUnsetMode(p.PermissionMode) {
			p.PermissionMode = protocol.PermissionFullAccess
		}
		p.ProjectID = strings.TrimSpace(p.ProjectID)
		p.WorktreeMode = strings.TrimSpace(p.WorktreeMode)
		p.WorktreePath = strings.TrimSpace(p.WorktreePath)
		p.Branch = strings.TrimSpace(p.Branch)
		if p.ProjectID == "" {
			return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "a project is required to create a Captain", false)
		}
		if p.WorktreeMode == "scratch" {
			return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "scratch workspace is not allowed for a Captain", false)
		}

		if isAgent && strings.TrimSpace(string(p.PermissionMode)) != "" {
			// No hub lets it give more than it has, so don't ask one first.
			if _, err := enforceServerPermissionCeiling(s.agentCeiling(ctx), p.PermissionMode); err != nil {
				return nil, err
			}
		}
		targetHost := ""
		if s.isRemoteHost(p.HostID) {
			targetHost = p.HostID
		} else if strings.TrimSpace(p.HostID) == "" && p.ProjectID != "" {
			targetHost = s.resolveProjectHost(ctx, p.ProjectID)
		}
		ctx = context.WithValue(ctx, captainAskID{}, uuid.NewString())
		done, err := s.placeCaptain(ctx, targetHost, "")
		defer done()
		if err != nil {
			return nil, err
		}
		if isAgent {
			p.ID = ""
			ceiling := s.agentCeiling(ctx)
			if s.onManagedSandbox() {
				if p.ID, ceiling, err = s.askForCaptain(ctx, p); err != nil {
					return nil, err
				}
			}
			if strings.TrimSpace(string(p.PermissionMode)) == "" {
				p.PermissionMode = ceiling
			} else {
				normMode, cerr := enforceServerPermissionCeiling(ceiling, p.PermissionMode)
				if cerr != nil {
					return nil, cerr
				}
				p.PermissionMode = normMode
			}
		}
		if targetHost != "" {
			if isAgent && p.WorktreePath != "" {
				return nil, protocol.NewRPCError(protocol.ErrCodeForbidden, "agent cannot set arbitrary worktreePath on remote host", false)
			}
			rp := p
			rp.HostID = ""
			var remote protocol.Thread
			create := func(id string) (string, error) {
				rp.ID = id
				err := s.proxyTypedRPC(ctx, targetHost, protocol.MethodCaptainCreate, hosts.AtSend(func(ctx context.Context) (_ any, err error) {
					rp.PermissionMode, err = s.accessToSend(ctx, p.PermissionMode, rp.ID)
					return rp, err
				}), &remote)
				return remote.ID, err
			}
			if targetHost == p.HostID {
				err = s.makeCaptain(ctx, targetHost, p.Title, p.PermissionMode, create)
			} else {
				_, err = create("") // Looked up, which is only what that machine says.
			}
			if err != nil {
				return nil, err
			}
			if remote.Kind == "" {
				remote.Kind = protocol.ThreadKindCaptain
			}
			s.takeRemoteThread(&remote, targetHost)
			if err := s.engine.RecordCommand(ctx, req.CommandID, req.Method, remote.ID); err != nil {
				return nil, err
			}
			return remote, nil
		}
		if err := s.engine.CheckThreadModel(ctx, p.ProviderID, p.ModelID); err != nil {
			return nil, err
		}
		if isAgent && p.WorktreePath != "" {
			canonPath, verr := s.validateAgentWorktreePath(ctx, p.WorktreePath, "")
			if verr != nil {
				return nil, verr
			}
			p.WorktreePath = canonPath
		}

		defer s.engine.UseFolders()()
		var (
			createdWT   *protocol.Worktree
			projectName string
		)
		switch {
		case p.WorktreeMode == "existing_worktree" || (p.WorktreeMode == "worktree" && p.WorktreePath != ""):
			wtPath, verr := validateExistingWorktreeDir(p.WorktreePath)
			if verr != nil {
				return nil, verr
			}
			p.WorktreePath = wtPath
			proj, perr := s.store.GetProject(ctx, p.ProjectID)
			if perr != nil {
				return nil, perr
			}
			projectName = proj.Name
			if detected := s.detectBranch(ctx, wtPath); detected != "" {
				p.Branch = detected
			}

		case p.WorktreePath != "":
			proj, perr := s.store.GetProject(ctx, p.ProjectID)
			if perr != nil {
				return nil, perr
			}
			projectName = proj.Name
			if p.Branch == "" {
				p.Branch = s.detectBranch(ctx, p.WorktreePath)
			}

		default:
			proj, perr := s.store.GetProject(ctx, p.ProjectID)
			if perr != nil {
				return nil, perr
			}
			projectName = proj.Name
			if strings.TrimSpace(proj.RootPath) == "" {
				return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, fmt.Sprintf("project %q has no rootPath configured", proj.Name), false)
			}
			if p.WorktreeMode == "" {
				p.WorktreeMode = s.separateFolder(ctx, p.ProjectID)
			}
			switch p.WorktreeMode {
			case "worktree":
				if s.worktrees == nil {
					s.emitSetupProgress(p.LaunchID, "create_worktree", "Creating git worktree", "", "error", "worktree manager unavailable")
					return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, "worktree manager unavailable", false)
				}
				branch := firstString(p.Branch, proj.DefaultBranch)
				wtDetail := "Preparing worktree…"
				if branch != "" {
					wtDetail = fmt.Sprintf("Branch %s…", branch)
				}
				s.emitSetupProgress(p.LaunchID, "create_worktree", "Creating git worktree", wtDetail, "running", "")
				wt, werr := s.worktrees.Ensure(ctx, git.EnsureWorktreeParams{
					RepoPath:   proj.RootPath,
					ProjectID:  proj.ID,
					Name:       firstString(p.Title, proj.Name+"-captain"),
					New:        true,
					BaseBranch: branch,
				})
				if werr != nil {
					s.emitSetupProgress(p.LaunchID, "create_worktree", "Creating git worktree", "", "error", werr.Error())
					return nil, protocol.NewRPCError(protocol.ErrCodeGitError, fmt.Sprintf("failed to create worktree: %v", werr), false)
				}
				s.emitSetupProgress(p.LaunchID, "create_worktree", "Creating git worktree", "Worktree ready", "done", "")
				p.WorktreePath = wt.Path
				p.Branch = wt.Branch
				createdWT = &wt
			default:
				p.WorktreePath = proj.RootPath
				p.Branch = firstString(s.detectBranch(ctx, proj.RootPath), p.Branch, proj.DefaultBranch)
			}
		}

		s.emitSetupProgress(p.LaunchID, "create_thread", "Starting Captain", "Creating Captain…", "running", "")
		c, err := s.store.CreateCaptain(ctx, p)
		if err != nil {
			s.emitSetupProgress(p.LaunchID, "create_thread", "Starting Captain", "", "error", err.Error())
			return nil, err
		}
		if err := s.engine.RecordCommand(ctx, req.CommandID, req.Method, c.ID); err != nil {
			return nil, err
		}
		if createdWT != nil {
			createdWT.ThreadID = c.ID
			savedWT, werr := s.store.UpsertWorktree(ctx, *createdWT)
			if werr != nil {
				s.emitSetupProgress(p.LaunchID, "create_thread", "Starting Captain", "", "error", werr.Error())
				return nil, werr
			}
			_ = s.store.UpdateThreadWorktree(ctx, c.ID, savedWT.Path, "worktree", savedWT.Branch)
			c.WorktreePath = savedWT.Path
			c.WorktreeMode = "worktree"
			c.Branch = savedWT.Branch
			s.engine.EmitHint(ctx, protocol.TableWorktrees, protocol.HintInsert, savedWT.ID, protocol.HintScopes{
				ProjectID: savedWT.ProjectID,
				ThreadID:  c.ID,
			})
		}
		driveVol, _ := s.ensureCaptainDriveVolume(ctx, c)
		s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintInsert, c.ID, protocol.HintScopes{ProjectID: c.ProjectID, ThreadID: c.ID})
		s.emitSetupProgress(p.LaunchID, "create_thread", "Starting Captain", "Captain ready", "done", "")

		if p.AutoStart && s.engine != nil && !s.shutting.Load() {
			captain := c
			bootstrapPrompt := captainBootstrapPrompt(captain, projectName, driveVol.ID)
			s.goCleanup(func() {
				if s.shutting.Load() {
					return
				}
				s.trackNewbornCaptain(captain)
				startCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				_, sendErr := s.engine.SendMessage(startCtx, "", protocol.MessageSendParams{
					ThreadID:       captain.ID,
					Text:           bootstrapPrompt,
					PermissionMode: captain.PermissionMode,
					StartedBy:      protocol.RunByItself,
				})
				if sendErr != nil {
					if watched, ok := s.popNewbornCaptain(captain.ID); ok {
						s.cleanupFailedNewbornCaptain(watched, sendErr.Error())
					}
				}
			})
		}
		return c, nil

	case protocol.MethodCaptainUpdate:
		p, err := decodeParams[protocol.CaptainUpdateParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ID); hostID != "" {
			var remote protocol.Thread
			if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodCaptainUpdate, p, &remote); err != nil {
				return nil, err
			}
			if remote.Kind == "" {
				remote.Kind = protocol.ThreadKindCaptain
			}
			s.takeRemoteThread(&remote, hostID)
			return remote, nil
		}
		c, err := s.store.UpdateCaptain(ctx, p)
		if err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, c.ID, protocol.HintScopes{ProjectID: c.ProjectID, ThreadID: c.ID})
		return c, nil

	case protocol.MethodCaptainPromoteThread:
		p, err := decodeParams[protocol.CaptainPromoteThreadParams](req.Params)
		if err != nil {
			return nil, err
		}
		p.ThreadID = strings.TrimSpace(p.ThreadID)
		existing, gerr := s.store.GetThread(ctx, p.ThreadID)
		if known := s.resolveThreadHost(ctx, p.ThreadID); gerr != nil && (s.isRemoteHost(known) || s.isRemoteHost(p.HostID)) {
			return s.promoteElsewhere(ctx, known, p)
		}
		if s.isRemoteHost(p.HostID) {
			return nil, refuse(protocol.ErrCodeConflict, "This thread is on %s, but also on %s. The hub can't tell whose it is, so it can't become a Captain.", s.machineName(ctx, p.HostID), s.machineName(ctx, ""))
		}
		if known, err := s.store.RemoteCaptain(ctx, p.ThreadID); err == nil {
			return nil, refuse(protocol.ErrCodeConflict, "This thread is already a Captain on %s. The hub only has a copy of it, which can't become one too.", s.machineName(ctx, known.HostID))
		} else if !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		if gerr == nil && strings.TrimSpace(existing.ProjectID) == "" {
			return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "a project is required to promote a thread to a Captain", false)
		}
		if err := s.mayStartCaptain(ctx, "", p.ThreadID); err != nil {
			if existing.Kind == protocol.ThreadKindCaptain {
				return existing, nil // Already one, from before.
			}
			return nil, err
		}
		c, err := s.store.PromoteThreadToCaptain(ctx, p)
		if err != nil {
			return nil, err
		}
		_, _ = s.ensureCaptainDriveVolume(ctx, c)
		s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, c.ID, protocol.HintScopes{ProjectID: c.ProjectID, ThreadID: c.ID})
		return c, nil

	case protocol.MethodCaptainDemote:
		p, err := decodeParams[protocol.IDParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ID); hostID != "" {
			var remote protocol.Thread
			if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodCaptainDemote, p, &remote); err != nil {
				return nil, err
			}
			s.forgetCaptain(ctx, p.ID)
			if remote.Kind == "" {
				remote.Kind = protocol.ThreadKindThread
			}
			s.takeRemoteThread(&remote, hostID)
			return remote, nil
		}
		c, err := s.store.DemoteCaptain(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		s.releaseCrew(ctx, p.ID)
		s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, c.ID, protocol.HintScopes{ProjectID: c.ProjectID, ThreadID: c.ID})
		return c, nil

	case protocol.MethodCaptainCrewList:
		p, err := decodeParams[protocol.IDParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ID); hostID != "" {
			var remote protocol.ThreadListResult
			_, kerr := s.store.RemoteCaptain(ctx, p.ID)
			// The hub knows the crew elsewhere, also while the Captain's VM sleeps.
			if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodCaptainCrewList, p, &remote); err != nil && kerr != nil {
				return nil, err
			}
			for i := range remote.Threads {
				s.takeRemoteThread(&remote.Threads[i], hostID)
				remote.Threads[i].CrewPlace = &protocol.CrewPlace{HostID: hostID, Machine: s.machineName(ctx, hostID), VM: s.isSandboxHost(ctx, hostID), SharedWith: []string{"the Captain"}}
			}
			if kerr == nil {
				crew, err := s.listCrew(ctx, p.ID)
				if err != nil {
					return nil, err
				}
				remote.Threads = append(remote.Threads, crew...)
				remote.Total = len(remote.Threads)
			}
			return remote, nil
		}
		crew, err := s.listCrew(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		return protocol.ThreadListResult{Threads: crew, Total: len(crew)}, nil

	case protocol.MethodCaptainCrewStart:
		return s.handleCrewStart(ctx, req)

	case protocol.MethodCaptainCrewAdd:
		p, err := decodeParams[protocol.CaptainCrewParams](req.Params)
		if err != nil {
			return nil, err
		}
		var from []string // An agent takes no thread out of another crew.
		if rpcScopeFromContext(ctx) == protocol.ScopeAgent {
			from = []string{"", p.CaptainID}
		}
		hostID := s.resolveThreadHost(ctx, p.CaptainID)
		threadHost := s.resolveThreadHost(ctx, p.ThreadID)
		if err := s.refuseDisputed(ctx, req, false); err != nil {
			return nil, err // Before another hub adds a copy of its own.
		}
		if threadHost != "" && (hostID == "" || s.managesSandbox(ctx, hostID)) {
			if err := s.joinCrewElsewhere(ctx, p.CaptainID, p.ThreadID, threadHost, from != nil); err != nil {
				return nil, err
			}
			return protocol.OKResult{OK: true}, nil
		}
		if hostID == "" {
			hostID = s.resolveThreadHost(ctx, p.ThreadID)
		}
		if hostID != "" {
			if from != nil {
				// Both are on a machine that keeps its own Captains. On any other, a
				// thread with this ID would be a copy, which nobody checked.
				if s.remoteID(hostID) != s.remoteID(threadHost) {
					return nil, refuse(protocol.ErrCodePrecondition, "thread %q isn't on the machine of its new Captain, so it can't be added from here", p.ThreadID)
				}
				err := s.callCrewHost(ctx, threadHost, methodCrewPeer, joinCrewRequest(p.ThreadID, store.CrewCaptain{CaptainID: p.CaptainID}, from), nil)
				return protocol.OKResult{OK: err == nil}, err
			}
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodCaptainCrewAdd, p)
		}
		if err := s.refuseCrewHere(ctx, p.CaptainID); err != nil {
			return nil, err
		}
		if err := s.store.AddCaptainCrew(ctx, p.CaptainID, p.ThreadID, from...); err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, p.ThreadID, protocol.HintScopes{ThreadID: p.ThreadID, RootThreadID: p.CaptainID})
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodCaptainCrewRemove:
		p, err := decodeParams[protocol.CaptainCrewParams](req.Params)
		if err != nil {
			return nil, err
		}
		if link, err := s.store.LastCrewLink(ctx, p.ThreadID); err == nil && link.CaptainID == p.CaptainID {
			if err := s.leaveCrewElsewhere(ctx, link); err != nil {
				return nil, err
			}
			return protocol.OKResult{OK: true}, nil
		}
		hostID := s.resolveThreadHost(ctx, p.CaptainID)
		if hostID == "" {
			hostID = s.resolveThreadHost(ctx, p.ThreadID)
		}
		if hostID != "" {
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodCaptainCrewRemove, p)
		}
		if err := s.store.RemoveCaptainCrew(ctx, p.CaptainID, p.ThreadID); err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, p.ThreadID, protocol.HintScopes{ThreadID: p.ThreadID, RootThreadID: p.CaptainID})
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodCaptainCrewMove:
		p, err := decodeParams[protocol.CaptainCrewMoveParams](req.Params)
		if err != nil {
			return nil, err
		}
		if link, err := s.store.LastCrewLink(ctx, p.ThreadID); err == nil {
			if p.FromCaptainID != "" && p.FromCaptainID != link.CaptainID {
				return nil, store.ErrNotFound
			}
			if err := s.joinCrewElsewhere(ctx, p.ToCaptainID, p.ThreadID, link.HostID, false); err != nil {
				return nil, err
			}
			return protocol.OKResult{OK: true}, nil
		}
		hostID := cmp.Or(s.resolveThreadHost(ctx, p.FromCaptainID), s.resolveThreadHost(ctx, p.ToCaptainID), s.resolveThreadHost(ctx, p.ThreadID))
		if err := s.refuseDisputed(ctx, req, false); err != nil {
			return nil, err
		}
		if hostID != "" {
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodCaptainCrewMove, p)
		}
		if err := s.refuseCrewHere(ctx, p.ToCaptainID); err != nil {
			return nil, err
		}
		if err := s.store.MoveCaptainCrew(ctx, p); err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, p.ThreadID, protocol.HintScopes{ThreadID: p.ThreadID, RootThreadID: p.ToCaptainID})
		return protocol.OKResult{OK: true}, nil
	}
	return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, req.Method, false)
}

func collectDescendantThreadIDs(threads []protocol.Thread, rootID string) []string {
	if rootID == "" || len(threads) == 0 {
		return nil
	}
	seen := map[string]struct{}{rootID: {}}
	var out []string
	changed := true
	for changed {
		changed = false
		for _, th := range threads {
			if th.ID == "" {
				continue
			}
			if _, ok := seen[th.ID]; ok {
				continue
			}
			_, capMatch := seen[th.CaptainID]
			_, parentMatch := seen[th.ParentThreadID]
			if capMatch || parentMatch {
				seen[th.ID] = struct{}{}
				out = append(out, th.ID)
				changed = true
			}
		}
	}
	return out
}

func (s *Server) detectBranch(ctx context.Context, dir string) string {
	if s.git == nil || strings.TrimSpace(dir) == "" {
		return ""
	}
	if st, err := s.git.Status(ctx, dir); err == nil && strings.TrimSpace(st.Branch) != "" {
		return strings.TrimSpace(st.Branch)
	}
	if br, err := s.git.Branches(ctx, dir); err == nil && strings.TrimSpace(br.Current) != "" {
		return strings.TrimSpace(br.Current)
	}
	return ""
}

func validateExistingWorktreeDir(wtPath string) (string, error) {
	wtPath = strings.TrimSpace(wtPath)
	if wtPath == "" {
		return "", protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "worktreePath is required", false)
	}
	info, err := os.Stat(wtPath)
	if err != nil || !info.IsDir() {
		return "", protocol.NewRPCError(protocol.ErrCodeInvalidRequest, fmt.Sprintf("worktree path does not exist or is not a directory: %s", wtPath), false)
	}
	return filepath.Clean(wtPath), nil
}

// decodeMessage reads a message to send or steer. It refuses an unknown access.
func decodeMessage(params json.RawMessage) (protocol.MessageSendParams, error) {
	p, err := decodeParams[protocol.MessageSendParams](params)
	if err != nil {
		return p, err
	}
	_, mode, known := serverPermissionModeRank(p.PermissionMode)
	if !known {
		return p, fmt.Errorf("%w: invalid permissionMode %q", store.ErrInvalidInput, p.PermissionMode)
	}
	if isUnsetMode(p.PermissionMode) {
		mode = ""
	}
	p.PermissionMode = mode
	return p, nil
}

func serverPermissionModeRank(mode protocol.PermissionMode) (int, protocol.PermissionMode, bool) {
	switch strings.ToLower(strings.TrimSpace(string(mode))) {
	case string(protocol.PermissionPlan):
		return 0, protocol.PermissionPlan, true
	case "", string(protocol.PermissionSupervised), "ask":
		return 1, protocol.PermissionSupervised, true
	case string(protocol.PermissionAutoEdit):
		return 2, protocol.PermissionAutoEdit, true
	case string(protocol.PermissionFullAccess):
		return 3, protocol.PermissionFullAccess, true
	default:
		return 0, mode, false
	}
}

func enforceServerPermissionCeiling(ceiling, requested protocol.PermissionMode) (protocol.PermissionMode, error) {
	ceilingRank, normCeiling, ceilingOK := serverPermissionModeRank(ceiling)
	if !ceilingOK {
		return "", protocol.NewRPCError(protocol.ErrCodeForbidden, fmt.Sprintf("unrecognized permission ceiling %q", ceiling), false)
	}
	reqRank, normReq, reqOK := serverPermissionModeRank(requested)
	if !reqOK {
		return "", protocol.NewRPCError(protocol.ErrCodeForbidden, fmt.Sprintf("invalid permissionMode %q", requested), false)
	}
	if reqRank > ceilingRank {
		return "", protocol.NewRPCError(protocol.ErrCodeForbidden, fmt.Sprintf("permissionMode %q exceeds ceiling %q", normReq, normCeiling), false)
	}
	return normReq, nil
}

func canonicalWorkspacePath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("empty path")
	}
	resolved, err := filepath.EvalSymlinks(trimmed)
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(resolved)
	if err != nil {
		return "", err
	}
	return filepath.Clean(abs), nil
}

func normalizeServerPathForCompare(p string) string {
	p = filepath.Clean(p)
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		return strings.ToLower(p)
	}
	return p
}

func isPathWithin(target, base string) bool {
	if target == "" || base == "" {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(base), filepath.Clean(target))
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func isPathWithinCaseFolded(target, base string) bool {
	if target == "" || base == "" {
		return false
	}
	return isPathWithin(normalizeServerPathForCompare(target), normalizeServerPathForCompare(base))
}

func isAllowedDataDirWorkspace(dataDir, target string) bool {
	rel, err := filepath.Rel(normalizeServerPathForCompare(dataDir), normalizeServerPathForCompare(target))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) >= 2 && parts[0] == "scratch" && parts[1] != "" {
		return true
	}
	if len(parts) >= 3 && parts[0] == "worktrees" && parts[1] != "" && parts[2] != "" {
		return true
	}
	return false
}

func (s *Server) validateAgentWorktreePath(ctx context.Context, rawPath, parentWorktreePath string) (string, error) {
	target, err := canonicalWorkspacePath(rawPath)
	if err != nil || strings.TrimSpace(target) != target {
		return "", protocol.NewRPCError(protocol.ErrCodeForbidden, fmt.Sprintf("worktreePath %q is not an allowed workspace", rawPath), false)
	}
	if dataDirRaw := strings.TrimSpace(s.cfg.DataDir); dataDirRaw != "" {
		dataDir, derr := canonicalWorkspacePath(dataDirRaw)
		if derr != nil {
			dataDir, derr = filepath.Abs(filepath.Clean(dataDirRaw))
		}
		if derr == nil && isPathWithinCaseFolded(target, dataDir) && !isAllowedDataDirWorkspace(dataDir, target) {
			return "", protocol.NewRPCError(protocol.ErrCodeForbidden, "worktreePath inside daemon data directory is forbidden", false)
		}
	}
	if strings.TrimSpace(parentWorktreePath) != "" {
		if canonParent, perr := canonicalWorkspacePath(parentWorktreePath); perr == nil && isPathWithin(target, canonParent) {
			return target, nil
		}
	}
	if s.store != nil {
		if projects, perr := s.store.ListProjects(ctx, false); perr == nil {
			for _, proj := range projects {
				if canonRoot, rerr := canonicalWorkspacePath(proj.RootPath); rerr == nil && isPathWithin(target, canonRoot) {
					return target, nil
				}
			}
		}
	}
	return "", protocol.NewRPCError(protocol.ErrCodeForbidden, fmt.Sprintf("worktreePath %q is outside registered project and parent workspaces", rawPath), false)
}

func firstString(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func (s *Server) hydrateThreadAttention(ctx context.Context, th *protocol.Thread) {
	if th == nil || s.store == nil || strings.TrimSpace(th.ID) == "" {
		return
	}
	reqs, err := s.store.ListRuntimeRequests(ctx, protocol.RequestListParams{
		ThreadID: th.ID,
		Status:   protocol.RequestStatusPending,
	})
	if err != nil {
		return
	}
	if len(reqs) > 0 {
		th.NeedsAttention = true
		th.AttentionReason = strings.TrimSpace(firstString(reqs[0].Title, reqs[0].Description))
		return
	}
	th.AttentionReason = ""
}

func (s *Server) hydrateThreadsAttention(ctx context.Context, threads []protocol.Thread) {
	if len(threads) == 0 || s.store == nil {
		return
	}
	reqs, err := s.store.ListRuntimeRequests(ctx, protocol.RequestListParams{
		Status: protocol.RequestStatusPending,
	})
	if err != nil {
		return
	}
	reasonByThread := make(map[string]string, len(reqs))
	for _, r := range reqs {
		if _, exists := reasonByThread[r.ThreadID]; exists {
			continue
		}
		reasonByThread[r.ThreadID] = strings.TrimSpace(firstString(r.Title, r.Description))
	}
	for i := range threads {
		if reason, ok := reasonByThread[threads[i].ID]; ok {
			threads[i].NeedsAttention = true
			threads[i].AttentionReason = reason
		} else {
			threads[i].AttentionReason = ""
		}
	}
}

func (s *Server) ensureCaptainDriveVolume(ctx context.Context, captain protocol.Thread) (protocol.DriveVolume, error) {
	if s.drive == nil || strings.TrimSpace(captain.ID) == "" {
		return protocol.DriveVolume{}, nil
	}
	vols, err := s.drive.ListVolumes(ctx, protocol.DriveScopeCaptain, captain.ID)
	if err != nil {
		return protocol.DriveVolume{}, err
	}
	if len(vols) > 0 {
		return vols[0], nil
	}
	name := firstString(strings.TrimSpace(captain.Title), "Captain") + " Drive"
	vol, err := s.drive.CreateVolume(ctx, protocol.DriveScopeCaptain, captain.ID, name)
	if err != nil {
		return protocol.DriveVolume{}, err
	}
	if s.engine != nil {
		s.engine.EmitHint(ctx, protocol.TableDriveVolumes, protocol.HintInsert, vol.ID, protocol.HintScopes{VolumeID: vol.ID})
	}
	return vol, nil
}

func captainBootstrapPrompt(c protocol.Thread, projectName string, driveVolumeID string) string {
	var b strings.Builder
	b.WriteString("You have been launched as a Nova Captain")
	if strings.TrimSpace(projectName) != "" {
		b.WriteString(" for project `" + strings.TrimSpace(projectName) + "`")
	}
	if strings.TrimSpace(c.Branch) != "" {
		b.WriteString(" on branch `" + strings.TrimSpace(c.Branch) + "`")
	}
	b.WriteString(".\n\n")
	b.WriteString("Follow your built-in Captain orchestration instructions:\n")
	b.WriteString("1. Briefly inspect the workspace and project layout (or note if running in a scratch workspace).\n")
	if volID := strings.TrimSpace(driveVolumeID); volID != "" {
		b.WriteString("2. Check your Captain Drive documents (`NOTES.md`, `AGENTS.md`, `CREW.md`) in Drive volume `" + volID + "` via `drive_*` and initialize them if needed.\n")
	} else {
		b.WriteString("2. Check your Captain Drive documents (`NOTES.md`, `AGENTS.md`, `CREW.md`) and initialize them if needed.\n")
	}
	b.WriteString("3. Introduce yourself concisely and confirm you are ready to coordinate crew threads, issues, and tasks.")
	return b.String()
}

func (s *Server) trackNewbornCaptain(c protocol.Thread) {
	if strings.TrimSpace(c.ID) == "" {
		return
	}
	s.newbornCaptainsMu.Lock()
	s.newbornCaptains[c.ID] = newbornCaptainWatch{
		id:        c.ID,
		title:     c.Title,
		projectID: c.ProjectID,
	}
	s.newbornCaptainsMu.Unlock()
}

func (s *Server) untrackNewbornCaptain(id string) {
	if strings.TrimSpace(id) == "" {
		return
	}
	s.newbornCaptainsMu.Lock()
	delete(s.newbornCaptains, id)
	s.newbornCaptainsMu.Unlock()
}

func (s *Server) popNewbornCaptain(id string) (newbornCaptainWatch, bool) {
	if strings.TrimSpace(id) == "" {
		return newbornCaptainWatch{}, false
	}
	s.newbornCaptainsMu.Lock()
	w, ok := s.newbornCaptains[id]
	if ok {
		delete(s.newbornCaptains, id)
	}
	s.newbornCaptainsMu.Unlock()
	return w, ok
}

func (s *Server) handleEngineThreadRunEnd(threadID, _ string, status protocol.RunStatus, errMsg string) {
	watched, ok := s.popNewbornCaptain(threadID)
	if !ok {
		return
	}
	if status != protocol.RunStatusFailed || s.shutting.Load() {
		return
	}
	s.goCleanup(func() {
		s.cleanupFailedNewbornCaptain(watched, errMsg)
	})
}

func (s *Server) cleanupFailedNewbornCaptain(watched newbornCaptainWatch, errMsg string) {
	if s.shutting.Load() || s.store == nil || s.engine == nil || strings.TrimSpace(watched.id) == "" {
		return
	}
	cleanCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	th, err := s.store.GetThread(cleanCtx, watched.id)
	if err != nil || th.Kind != protocol.ThreadKindCaptain {
		return
	}
	if th.CaptainMeta != nil && len(th.CaptainMeta.CrewIDs) > 0 {
		return
	}
	if crewRes, cerr := s.store.ListThreads(cleanCtx, protocol.ThreadListParams{
		CaptainID:       watched.id,
		IncludeArchived: true,
	}); cerr == nil && len(crewRes.Threads) > 0 {
		return
	}
	if runs, rerr := s.store.ListRuns(cleanCtx, watched.id); rerr == nil {
		if len(runs) > 1 {
			return
		}
		for _, r := range runs {
			if r.Status == protocol.RunStatusCompleted {
				return
			}
		}
	}
	if msgs, merr := s.store.ListMessages(cleanCtx, protocol.MessageListParams{
		ThreadID: watched.id,
		Limit:    20,
	}); merr == nil {
		userMsgs := 0
		for _, m := range msgs.Messages {
			if m.Role == protocol.RoleUser {
				userMsgs++
			}
		}
		if userMsgs > 1 {
			return
		}
	}
	if queued, qerr := s.store.ListQueuedMessages(cleanCtx, watched.id); qerr == nil && len(queued) > 0 {
		return
	}

	title := strings.TrimSpace(th.Title)
	if title == "" {
		title = strings.TrimSpace(watched.title)
	}
	if title == "" {
		title = "Captain"
	}
	body := strings.TrimSpace(errMsg)
	if body == "" {
		body = strings.TrimSpace(th.LastError)
	}
	if body == "" {
		body = "Initial startup run failed."
	}

	if notif, nerr := s.store.CreateNotification(cleanCtx, protocol.NotificationItem{
		Kind:     "error",
		Title:    fmt.Sprintf("Captain %q failed to start", title),
		Body:     body,
		ThreadID: watched.id,
	}); nerr == nil {
		s.engine.Hub().PublishDelta(protocol.DeltaEvent{
			Kind:      protocol.DeltaNotification,
			ThreadID:  watched.id,
			Timestamp: notif.CreatedAt,
			Notification: &protocol.NotificationDelta{
				Notification: notif,
			},
		})
		s.engine.EmitHint(cleanCtx, protocol.TableNotifications, protocol.HintInsert, notif.ID, protocol.HintScopes{
			ProjectID: th.ProjectID,
			ThreadID:  watched.id,
		})
	}

	cleanCtx, below, release, herr := s.holdForDeletion(cleanCtx, watched.id)
	if herr != nil {
		return
	}
	defer release()
	if derr := s.engine.DeleteThreadRecord(cleanCtx, watched.id, func() error {
		if err := s.checkDeletion(cleanCtx, protocol.ThreadDeleteParams{ID: watched.id}, below); err != nil {
			return err
		}
		cleanCtx = context.WithoutCancel(cleanCtx)
		_ = s.engine.StopThread(cleanCtx, "", protocol.ThreadStopParams{ThreadID: watched.id, Teardown: true})
		if err := s.cleanupSubagents(cleanCtx, th, &protocol.ThreadDeleteParams{}); err != nil {
			return err
		}
		s.engine.CleanupThreadMCPConfig(watched.id)
		s.engine.DeleteThreadSecrets(watched.id)
		s.engine.WithdrawAsksAbout(cleanCtx, watched.id)
		return nil
	}); derr != nil {
		return
	}
	s.engine.NotifyThreadChanged(watched.id)
	s.engine.EmitHintEvent(cleanCtx, protocol.HintEvent{
		Table:        protocol.TableThreads,
		Op:           protocol.HintDelete,
		EntityID:     watched.id,
		Scopes:       protocol.HintScopes{ProjectID: th.ProjectID, ThreadID: watched.id},
		NeverStarted: true,
	})
}

func scrubbedProcessEnv(base []string) []string {
	env := make([]string, 0, len(base))
	for _, entry := range base {
		k, _, ok := strings.Cut(entry, "=")
		if !ok || k == "" || k == "NOVA_REMOTE_TOKEN" || k == "NOVA_HUB_TOKEN" {
			continue
		}
		env = append(env, entry)
	}
	return env
}

// listedBefore orders threads of several machines as each lists its own: a
// thread moves up with a message, not when it is renamed or read.
func listedBefore(a, b protocol.Thread) int {
	if a.Pinned != b.Pinned {
		if a.Pinned {
			return -1
		}
		return 1
	}
	active := func(t protocol.Thread) time.Time {
		if t.LastMessageAt != nil {
			return *t.LastMessageAt
		}
		return t.UpdatedAt
	}
	return cmp.Or(active(b).Compare(active(a)), b.CreatedAt.Compare(a.CreatedAt), cmp.Compare(a.ID, b.ID))
}
