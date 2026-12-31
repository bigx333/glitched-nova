package server

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/orchestrator"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/runtime/workspace"
	"glitched-nova/internal/daemon/runtime/pty"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// --- 12. terminal.* ---

func (s *Server) handleTerminalRPC(ctx context.Context, req protocol.Request) (any, error) {
	switch req.Method {
	case protocol.MethodTerminalList:
		p, err := decodeParams[protocol.TerminalListParams](req.Params)
		if err != nil {
			return nil, err
		}
		targetHost := ""
		if s.isRemoteHost(p.HostID) {
			targetHost = p.HostID
		} else if strings.TrimSpace(p.HostID) == "" && p.ThreadID != "" {
			targetHost = s.resolveThreadHost(ctx, p.ThreadID)
		}
		if targetHost != "" {
			rp := p
			rp.HostID = hosts.LocalHostIDAlias
			var remote protocol.TerminalListResult
			if err := s.proxyTypedRPC(ctx, targetHost, protocol.MethodTerminalList, rp, &remote); err != nil {
				return nil, err
			}
			for i := range remote.Sessions {
				remote.Sessions[i].HostID = targetHost
				s.rememberRemoteTerminal(remote.Sessions[i].ID, targetHost)
			}
			return remote, nil
		}
		sessions := s.pty.List(p.ThreadID)
		for i := range sessions {
			if sessions[i].HostID == "" {
				sessions[i].HostID = hosts.LocalHostIDAlias
			}
		}
		if strings.TrimSpace(p.HostID) == "" && p.ThreadID == "" {
			for _, h := range s.onlineRemoteHosts(ctx) {
				rp := p
				rp.HostID = hosts.LocalHostIDAlias
				var remote protocol.TerminalListResult
				if perr := s.proxyTypedRPC(ctx, h.ID, protocol.MethodTerminalList, rp, &remote); perr == nil {
					for i := range remote.Sessions {
						remote.Sessions[i].HostID = h.ID
						s.rememberRemoteTerminal(remote.Sessions[i].ID, h.ID)
					}
					sessions = append(sessions, remote.Sessions...)
				}
			}
		}
		return protocol.TerminalListResult{Sessions: sessions}, nil

	case protocol.MethodTerminalCreate:
		p, err := decodeParams[protocol.TerminalCreateParams](req.Params)
		if err != nil {
			return nil, err
		}
		targetHost := ""
		if s.isRemoteHost(p.HostID) {
			targetHost = p.HostID
		} else if strings.TrimSpace(p.HostID) == "" && p.ThreadID != "" {
			targetHost = s.resolveThreadHost(ctx, p.ThreadID)
		}
		if targetHost != "" {
			rp := p
			rp.HostID = ""
			var remote protocol.TerminalSession
			if err := s.proxyTypedRPC(ctx, targetHost, protocol.MethodTerminalCreate, rp, &remote); err != nil {
				return nil, err
			}
			remote.HostID = targetHost
			s.rememberRemoteTerminal(remote.ID, targetHost)
			return remote, nil
		}
		cwd := strings.TrimSpace(p.Cwd)
		if cwd == "" && p.ThreadID != "" {
			if th, err := s.store.GetThread(ctx, p.ThreadID); err == nil {
				cwd = th.WorktreePath
			}
		}
		sess, err := s.pty.Create(ctx, pty.CreateParams{
			ThreadID: p.ThreadID,
			Title:    p.Title,
			Cwd:      cwd,
			Shell:    p.Shell,
			Cols:     p.Cols,
			Rows:     p.Rows,
			Env:      p.Env,
		})
		if err != nil {
			return nil, err
		}
		if sess.HostID == "" {
			sess.HostID = hosts.LocalHostIDAlias
		}
		return sess, nil

	case protocol.MethodTerminalWrite:
		p, err := decodeParams[protocol.TerminalWriteParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveTerminalHost(ctx, p.TerminalID); hostID != "" {
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodTerminalWrite, p)
		}
		raw, err := base64.StdEncoding.DecodeString(p.DataBase64)
		if err != nil {
			return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, fmt.Sprintf("invalid base64 data: %v", err), false)
		}
		if p.ClientID != "" && p.InputSeq > 0 {
			err = s.pty.WriteFromClient(p.TerminalID, p.ClientID, p.InputSeq, raw)
		} else {
			err = s.pty.Write(p.TerminalID, raw)
		}
		if err != nil {
			return nil, err
		}
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodTerminalResize:
		p, err := decodeParams[protocol.TerminalResizeParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveTerminalHost(ctx, p.TerminalID); hostID != "" {
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodTerminalResize, p)
		}
		viewerID := p.ClientID
		if viewerID == "" {
			viewerID = "default"
		}
		if err := s.pty.Resize(p.TerminalID, viewerID, p.Cols, p.Rows); err != nil {
			return nil, err
		}
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodTerminalClose:
		p, err := decodeParams[protocol.IDParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveTerminalHost(ctx, p.ID); hostID != "" {
			res, perr := s.hosts.ProxyRPC(ctx, hostID, protocol.MethodTerminalClose, p)
			if errors.Is(perr, hosts.ErrNotSent) {
				// Stopping a Docker container already killed its shells.
				h, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: hostID})
				if err == nil && h.Sandbox != nil && h.Sandbox.ProviderID == protocol.SandboxProviderDocker && hosts.NeedsWake(h) {
					s.forgetRemoteTerminal(p.ID)
					return protocol.OKResult{OK: true}, nil
				}
			}
			if perr == nil {
				s.forgetRemoteTerminal(p.ID)
			}
			return res, perr
		}
		if err := s.pty.Kill(p.ID); err != nil {
			return nil, err
		}
		return protocol.OKResult{OK: true}, nil
	}
	return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, req.Method, false)
}

// --- 13. git.* ---

// resolveWorktreePath returns the folder that a git request is about. As for file
// requests, it can't be a private one of the data folder.
func (s *Server) resolveWorktreePath(ctx context.Context, explicitPath, threadID string) (string, error) {
	dir, err := s.findWorktreePath(ctx, explicitPath, threadID)
	if err != nil {
		return "", err
	}
	return dir, s.checkGitDir(dir)
}

// checkGitDir refuses a private folder of the data folder: git would look up from
// there for a repository. Other trouble with dir is for git to tell.
func (s *Server) checkGitDir(dir string) error {
	if _, err := s.fs.ResolvePath(dir, "", false); errors.Is(err, workspace.ErrForbiddenPath) {
		return err
	}
	return nil
}

func (s *Server) findWorktreePath(ctx context.Context, explicitPath, threadID string) (string, error) {
	if strings.TrimSpace(explicitPath) != "" {
		return explicitPath, nil
	}
	if strings.TrimSpace(threadID) != "" {
		th, err := s.store.GetThread(ctx, threadID)
		if err != nil {
			return "", err
		}
		if dir := s.threadFolder(ctx, th); dir != "" {
			return dir, nil
		}
	}
	return "", protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "worktreePath or threadId with worktree is required", false)
}

// threadFolder is the folder that a thread works in, or "" without one.
func (s *Server) threadFolder(ctx context.Context, th protocol.Thread) string {
	if th.WorktreePath != "" {
		return th.WorktreePath
	}
	if th.ProjectID != "" {
		if proj, err := s.store.GetProject(ctx, th.ProjectID); err == nil {
			return proj.RootPath
		}
	}
	return ""
}

// recordBranch notes the branch in status on a thread, unless the thread has
// moved to another checkout since.
func (s *Server) recordBranch(ctx context.Context, threadID string, status protocol.GitStatus) {
	th, err := s.store.GetThread(ctx, threadID)
	if err != nil {
		return
	}
	if dir := s.threadFolder(ctx, th); dir != "" && s.git.InCheckout(ctx, dir, status.WorktreePath) {
		_ = s.store.UpdateThreadBranch(ctx, th, status.Branch)
	}
}

// clientRevs checks the two revisions of a diff that a client asks for.
func (s *Server) clientRevs(ctx context.Context, dir string, snapshots []string, clean map[string]string, from, to string) (string, string, error) {
	check, err := s.git.ClientRevs(ctx, dir, snapshots, clean)
	if err != nil {
		return "", "", err
	}
	if from, err = check(from); err != nil {
		return "", "", err
	}
	to, err = check(to)
	return from, to, err
}

func (s *Server) resolveGitTargetHost(ctx context.Context, explicitHostID, threadID string) string {
	if s.isRemoteHost(explicitHostID) {
		return explicitHostID
	}
	if strings.TrimSpace(explicitHostID) == "" && strings.TrimSpace(threadID) != "" {
		return s.resolveThreadHost(ctx, threadID)
	}
	return ""
}

func (s *Server) handleGitRPC(ctx context.Context, req protocol.Request) (any, error) {
	switch req.Method {
	case protocol.MethodGitStatus:
		p, err := decodeParams[protocol.GitStatusParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveGitTargetHost(ctx, p.HostID, p.ThreadID); hostID != "" {
			if rpcScopeFromContext(ctx) == protocol.ScopeAgent {
				return nil, errAgentElsewhere
			}
			p.HostID = ""
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodGitStatus, p)
		}
		dir, err := s.resolveWorktreePath(ctx, p.WorktreePath, p.ThreadID)
		if err != nil {
			return nil, err
		}
		if rpcScopeFromContext(ctx) == protocol.ScopeAgent {
			if p.ThreadID != "" && p.ThreadID != agentThreadFromContext(ctx) {
				return nil, errAgentElsewhere
			}
			if dir, err = s.agentGitDir(ctx, dir); err != nil {
				return nil, err
			}
		}
		return s.git.Status(ctx, dir)

	case protocol.MethodGitBranches:
		p, err := decodeParams[protocol.GitStatusParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveGitTargetHost(ctx, p.HostID, p.ThreadID); hostID != "" {
			p.HostID = ""
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodGitBranches, p)
		}
		dir, err := s.resolveWorktreePath(ctx, p.WorktreePath, p.ThreadID)
		if err != nil {
			return nil, err
		}
		return s.git.Branches(ctx, dir)

	case protocol.MethodGitCheckout:
		p, err := decodeParams[protocol.GitCheckoutParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveGitTargetHost(ctx, p.HostID, p.ThreadID); hostID != "" {
			p.HostID = ""
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodGitCheckout, p)
		}
		dir, err := s.resolveWorktreePath(ctx, p.WorktreePath, p.ThreadID)
		if err != nil {
			return nil, err
		}
		if err := s.git.Checkout(git.Asked(ctx), dir, p.Branch, p.Create); err != nil {
			return nil, s.gitRefused(ctx, err)
		}
		status, err := s.git.Status(ctx, dir)
		if err != nil {
			return nil, err
		}
		if p.ThreadID != "" {
			s.recordBranch(ctx, p.ThreadID, status)
		}
		s.emitGitChange(p.ThreadID, dir, status, "invocation")
		return status, nil

	case protocol.MethodGitDiff:
		p, err := decodeParams[protocol.GitDiffParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveGitTargetHost(ctx, p.HostID, p.ThreadID); hostID != "" {
			if rpcScopeFromContext(ctx) == protocol.ScopeAgent {
				return nil, errAgentElsewhere
			}
			p.HostID = ""
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodGitDiff, p)
		}
		dir, err := s.resolveWorktreePath(ctx, p.WorktreePath, p.ThreadID)
		if err != nil {
			return nil, err
		}
		if rpcScopeFromContext(ctx) == protocol.ScopeAgent {
			if p.ThreadID != "" && p.ThreadID != agentThreadFromContext(ctx) {
				return nil, errAgentElsewhere
			}
			if dir, err = s.agentGitDir(ctx, dir); err != nil {
				return nil, err
			}
		}
		if p.Recount {
			s.uncommitted.recount(dir)
			return protocol.GitDiffResult{Scope: protocol.DiffScopeUncommitted}, nil
		}
		scope := p.Scope
		if scope == "" {
			scope = protocol.DiffScopeUncommitted
		}
		switch scope {
		case protocol.DiffScopeTurn:
			fromSHA := p.FromSHA
			toSHA := p.ToSHA
			var objDirs, snapshots []string
			clean := map[string]string{}
			if p.ThreadID != "" {
				cps, _ := s.store.ListCheckpoints(ctx, p.ThreadID)
				seen := make(map[string]bool)
				for _, cp := range cps {
					if !s.git.SnapshotUsable(ctx, dir, cp.StorePath, cp.TreeSHA) {
						continue
					}
					if cp.StorePath == "" {
						clean[cp.TreeSHA] = cp.BaseSHA
					} else {
						snapshots = append(snapshots, cp.TreeSHA)
					}
					if cp.StorePath != "" && !seen[cp.StorePath] {
						seen[cp.StorePath] = true
						objDirs = append(objDirs, cp.StorePath)
					}
				}
				if fromSHA == "" || toSHA == "" {
					if tds, err := s.store.ListTurnDiffs(ctx, p.ThreadID); err == nil && len(tds) > 0 {
						last := tds[len(tds)-1]
						if fromSHA == "" {
							fromSHA = last.FromSHA
						}
						if toSHA == "" {
							toSHA = last.ToSHA
						}
					}
				}
			}
			if fromSHA != "" && toSHA != "" {
				from, to, err := s.clientRevs(ctx, dir, snapshots, clean, fromSHA, toSHA)
				if err != nil {
					return nil, err
				}
				bundle, err := s.snapshots.DiffTrees(ctx, dir, objDirs, from, to, p.Path)
				if err != nil {
					return nil, err
				}
				bundle.Diff.FromSHA, bundle.Diff.ToSHA = fromSHA, toSHA
				bundle.Diff.Scope = protocol.DiffScopeTurn
				return bundle.Diff, nil
			}
			res, err := s.git.DiffUncommitted(ctx, dir, p.Path)
			if err != nil {
				return nil, err
			}
			res.Scope = protocol.DiffScopeTurn
			return res, nil

		case protocol.DiffScopePRPreview:
			fromSHA := p.FromSHA
			toSHA := p.ToSHA
			if toSHA == "" {
				toSHA, _ = s.git.ResolveRev(ctx, dir, "HEAD")
			}
			if fromSHA == "" {
				if info, cerr := s.git.CheckoutIdentity(ctx, dir); cerr == nil && info.DefaultBranch != "" {
					if mb, merr := s.git.MergeBase(ctx, dir, info.DefaultBranch, "HEAD"); merr == nil {
						fromSHA = mb
					}
				}
			}
			if fromSHA != "" && toSHA != "" {
				from, to, err := s.clientRevs(ctx, dir, nil, nil, fromSHA, toSHA)
				if err != nil {
					return nil, err
				}
				bundle, err := s.snapshots.DiffTrees(ctx, dir, nil, from, to, p.Path)
				if err != nil {
					return nil, err
				}
				bundle.Diff.FromSHA, bundle.Diff.ToSHA = fromSHA, toSHA
				bundle.Diff.Scope = protocol.DiffScopePRPreview
				return bundle.Diff, nil
			}
			res, err := s.git.DiffUncommitted(ctx, dir, p.Path)
			if err != nil {
				return nil, err
			}
			res.Scope = protocol.DiffScopePRPreview
			return res, nil

		default:
			res, err := s.git.DiffUncommitted(ctx, dir, p.Path)
			if err == nil && p.Path == "" {
				s.compareUncommitted(ctx, dir, res.DiffStat)
			}
			return res, err
		}

	case protocol.MethodGitTurns:
		p, err := decodeParams[protocol.IDParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ID); hostID != "" {
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodGitTurns, p)
		}
		turns, err := s.store.ListTurnDiffs(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		dir, _ := s.findWorktreePath(ctx, "", p.ID)
		stores := map[string]string{}
		if cps, err := s.store.ListCheckpoints(ctx, p.ID); err == nil {
			for _, cp := range cps {
				stores[cp.ID] = cp.StorePath
			}
		}
		for i, t := range turns { // Old ones may name files of the data folder.
			turns[i].ChangedPaths = s.git.ChangedPaths(ctx, dir, stores[t.CheckpointID], t.ChangedPaths)
		}
		return protocol.GitTurnsResult{Turns: turns}, nil

	case protocol.MethodGitCheckpoints:
		p, err := decodeParams[protocol.IDParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ID); hostID != "" {
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodGitCheckpoints, p)
		}
		cps, err := s.store.ListCheckpoints(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		return protocol.GitCheckpointsResult{Checkpoints: cps}, nil

	case protocol.MethodGitCommit, protocol.MethodGitCommitFiles:
		p, err := decodeParams[protocol.GitCommitParams](req.Params)
		if err != nil {
			return nil, err
		}
		if prefs, perr := s.store.GetPreferences(ctx); perr == nil {
			p.Sign = p.Sign || prefs.GitSign
			p.AuthorName, p.AuthorEmail = cmp.Or(p.AuthorName, prefs.UserName), cmp.Or(p.AuthorEmail, prefs.UserEmail)
		}
		if hostID := s.resolveGitTargetHost(ctx, p.HostID, p.ThreadID); hostID != "" {
			p.HostID = ""
			raw, err := s.hosts.ProxyRPC(ctx, hostID, req.Method, p)
			if err != nil {
				return nil, err
			}
			var res protocol.GitCommitResult
			if encoded, merr := json.Marshal(raw); merr == nil {
				_ = json.Unmarshal(encoded, &res)
			}
			res.Unsigned = p.Sign && !res.Signed
			return res, nil
		}
		dir, err := s.resolveWorktreePath(ctx, p.WorktreePath, p.ThreadID)
		if err != nil {
			return nil, err
		}
		how := git.CommitOptions{Paths: p.Paths, By: git.Person{Name: p.AuthorName, Email: p.AuthorEmail}, Sign: p.Sign}
		var sha string
		if req.Method == protocol.MethodGitCommitFiles {
			sha, err = s.git.CommitFiles(git.Asked(ctx), dir, p.Message, p.Paths, p.Deleted, how)
		} else {
			sha, err = s.git.CommitWith(git.Asked(ctx), dir, p.Message, how)
		}
		if err != nil {
			return nil, s.gitRefused(ctx, err)
		}
		if status, serr := s.git.Status(ctx, dir); serr == nil {
			s.emitGitChange(p.ThreadID, dir, status, "invocation")
		}
		return protocol.GitCommitResult{SHA: sha, Signed: p.Sign}, nil

	case protocol.MethodGitRevert:
		p, err := decodeParams[protocol.GitRevertParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveGitTargetHost(ctx, p.HostID, p.ThreadID); hostID != "" {
			p.HostID = ""
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodGitRevert, p)
		}
		dir, err := s.resolveWorktreePath(ctx, p.WorktreePath, p.ThreadID)
		if err != nil {
			return nil, err
		}
		var (
			res       protocol.GitRevertResult
			top, path = "", p.Path
		)
		if p.Undo != "" {
			top, path, err = s.reverts.Undo(ctx, p.Undo)
		} else {
			top, res.Undo, res.StillStaged, err = s.reverts.Revert(ctx, dir, p.Path, p.PatchSHA, p.Change)
		}
		if err != nil {
			return nil, err
		}
		s.watchHub.Notify(top, path)
		s.search.Invalidate(top)
		// The folder as the thread has it: git may know it by another name.
		if status, serr := s.git.Status(ctx, dir); serr == nil {
			s.emitGitChange(p.ThreadID, dir, status, "invocation")
		}
		return res, nil

	case protocol.MethodGitPush:
		p, err := decodeParams[protocol.GitPushParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveGitTargetHost(ctx, p.HostID, p.ThreadID); hostID != "" {
			p.HostID = ""
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodGitPush, p)
		}
		dir, err := s.resolveWorktreePath(ctx, p.WorktreePath, p.ThreadID)
		if err != nil {
			return nil, err
		}
		if err := s.git.Push(git.Asked(ctx), dir, p.Remote, p.Branch, p.SetUpstream); err != nil {
			return nil, s.gitRefused(ctx, err)
		}
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodGitLog:
		p, err := decodeParams[protocol.GitLogParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveGitTargetHost(ctx, p.HostID, p.ThreadID); hostID != "" {
			p.HostID = ""
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodGitLog, p)
		}
		dir, err := s.resolveWorktreePath(ctx, p.WorktreePath, p.ThreadID)
		if err != nil {
			return nil, err
		}
		commits, err := s.git.Log(ctx, dir, p.Limit)
		if err != nil {
			return nil, err
		}
		return protocol.GitLogResult{Commits: commits}, nil
	}
	return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, req.Method, false)
}

func (s *Server) emitGitChange(threadID, worktreePath string, status protocol.GitStatus, cause string) {
	dirty := make([]string, 0, len(status.Staged)+len(status.Modified)+len(status.Untracked))
	dirty = append(dirty, status.Staged...)
	dirty = append(dirty, status.Modified...)
	dirty = append(dirty, status.Untracked...)
	s.uncommitted.recount(worktreePath)
	s.engine.Hub().PublishDelta(protocol.DeltaEvent{
		Kind:      protocol.DeltaGitChange,
		ThreadID:  threadID,
		Timestamp: time.Now().UTC(),
		GitChange: &protocol.GitChangeDelta{
			WorktreePath: worktreePath,
			Branch:       status.Branch,
			HeadSHA:      status.HeadSHA,
			Cause:        cause,
			DirtyPaths:   dirty,
		},
	})
}

// --- 14. fs.* ---

func (s *Server) handleFSRPC(ctx context.Context, req protocol.Request) (any, error) {
	switch req.Method {
	case protocol.MethodFSList:
		p, err := decodeParams[protocol.FSListParams](req.Params)
		if err != nil {
			return nil, err
		}
		if s.isRemoteHost(p.HostID) {
			hostID := p.HostID
			p.HostID = ""
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodFSList, p)
		}
		entries, err := s.fs.ListEntries(ctx, p.RootPath, p.RelPath, p.Depth)
		if err != nil {
			return nil, err
		}
		return protocol.FSListResult{Entries: entries}, nil

	case protocol.MethodFSRead:
		p, err := decodeParams[protocol.FSReadParams](req.Params)
		if err != nil {
			return nil, err
		}
		if s.isRemoteHost(p.HostID) {
			hostID := p.HostID
			p.HostID = ""
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodFSRead, p)
		}
		return s.fs.ReadFile(ctx, p.RootPath, p.RelPath, p.MaxBytes)

	case protocol.MethodFSWrite:
		p, err := decodeParams[protocol.FSWriteParams](req.Params)
		if err != nil {
			return nil, err
		}
		if s.isRemoteHost(p.HostID) {
			hostID := p.HostID
			p.HostID = ""
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodFSWrite, p)
		}
		write := s.fs.WriteFile
		if p.CreateOnly {
			write = func(ctx context.Context, root, rel, content, _ string) (protocol.FSWriteResult, error) {
				return s.fs.CreateFile(ctx, root, rel, content)
			}
		}
		res, err := write(ctx, p.RootPath, p.RelPath, p.Content, p.ExpectedSHA)
		if err != nil {
			return nil, err
		}
		s.watchHub.Notify(p.RootPath, p.RelPath)
		s.search.Invalidate(p.RootPath)
		s.uncommitted.recount(p.RootPath)
		return res, nil

	case protocol.MethodFSDelete:
		p, err := decodeParams[protocol.FSPathParams](req.Params)
		if err != nil {
			return nil, err
		}
		if s.isRemoteHost(p.HostID) {
			hostID := p.HostID
			p.HostID = ""
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodFSDelete, p)
		}
		if err := s.fs.DeleteFile(ctx, p.RootPath, p.RelPath); err != nil {
			return nil, err
		}
		s.watchHub.Notify(p.RootPath, p.RelPath)
		s.search.Invalidate(p.RootPath)
		s.uncommitted.recount(p.RootPath)
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodFSMkdir:
		p, err := decodeParams[protocol.FSPathParams](req.Params)
		if err != nil {
			return nil, err
		}
		if s.isRemoteHost(p.HostID) {
			hostID := p.HostID
			p.HostID = ""
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodFSMkdir, p)
		}
		if err := s.fs.Mkdir(ctx, p.RootPath, p.RelPath); err != nil {
			return nil, err
		}
		s.watchHub.Notify(p.RootPath, p.RelPath)
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodFSRename:
		p, err := decodeParams[protocol.FSRenameParams](req.Params)
		if err != nil {
			return nil, err
		}
		if s.isRemoteHost(p.HostID) {
			hostID := p.HostID
			p.HostID = ""
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodFSRename, p)
		}
		if err := s.fs.Rename(ctx, p.RootPath, p.FromPath, p.ToPath); err != nil {
			return nil, err
		}
		s.watchHub.Notify(p.RootPath, p.FromPath, p.ToPath)
		s.search.Invalidate(p.RootPath)
		s.uncommitted.recount(p.RootPath)
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodFSStat:
		p, err := decodeParams[protocol.FSPathParams](req.Params)
		if err != nil {
			return nil, err
		}
		if s.isRemoteHost(p.HostID) {
			hostID := p.HostID
			p.HostID = ""
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodFSStat, p)
		}
		return s.fs.Stat(ctx, p.RootPath, p.RelPath)
	}
	return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, req.Method, false)
}

// --- 15. search.* ---

func (s *Server) handleSearchRPC(ctx context.Context, req protocol.Request) (any, error) {
	switch req.Method {
	case protocol.MethodSearchFiles:
		p, err := decodeParams[protocol.SearchFilesParams](req.Params)
		if err != nil {
			return nil, err
		}
		if rpcScopeFromContext(ctx) == protocol.ScopeAgent {
			if s.isRemoteHost(p.HostID) {
				return nil, errAgentElsewhere
			}
			if p.RootPath, err = s.agentPath(ctx, p.RootPath); err != nil {
				return nil, err
			}
		}
		if s.isRemoteHost(p.HostID) {
			hostID := p.HostID
			p.HostID = ""
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodSearchFiles, p)
		}
		return s.search.SearchFiles(ctx, p)

	case protocol.MethodSearchContent:
		p, err := decodeParams[protocol.SearchContentParams](req.Params)
		if err != nil {
			return nil, err
		}
		if rpcScopeFromContext(ctx) == protocol.ScopeAgent {
			if s.isRemoteHost(p.HostID) {
				return nil, errAgentElsewhere
			}
			if p.RootPath, err = s.agentPath(ctx, p.RootPath); err != nil {
				return nil, err
			}
		}
		if s.isRemoteHost(p.HostID) {
			hostID := p.HostID
			p.HostID = ""
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodSearchContent, p)
		}
		return s.search.SearchContent(ctx, p)

	case protocol.MethodSearchGlobal:
		p, err := decodeParams[protocol.SearchGlobalParams](req.Params)
		if err != nil {
			return nil, err
		}
		if s.isRemoteHost(p.HostID) {
			hostID := p.HostID
			rp := p
			rp.HostID = ""
			res, perr := s.hosts.ProxyRPC(ctx, hostID, protocol.MethodSearchGlobal, rp)
			if perr != nil && (shouldFallbackToRemoteHistoryCache(perr) || s.errIfMachineDeleted(hostID) != nil) {
				threads, terr := s.store.SearchRemoteThreadsReplicaForHost(ctx, hostID, p.Query, protocol.ThreadKindThread, p.Limit)
				captains, cerr := s.store.SearchRemoteThreadsReplicaForHost(ctx, hostID, p.Query, protocol.ThreadKindCaptain, p.Limit)
				if terr == nil && cerr == nil {
					return protocol.SearchGlobalResult{
						Threads:  threads,
						Captains: captains,
					}, nil
				}
			}
			return res, perr
		}
		return s.store.SearchGlobal(ctx, p)
	}
	return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, req.Method, false)
}

// --- 16. ports.* ---

func (s *Server) handlePortsRPC(ctx context.Context, req protocol.Request) (any, error) {
	switch req.Method {
	case protocol.MethodPortsList:
		p, err := decodeParams[protocol.PortsListParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveGitTargetHost(ctx, p.HostID, p.ThreadID); hostID != "" {
			if p.HostID != "" {
				p.HostID = hosts.LocalHostIDAlias // its own ports, wherever it thinks that the thread is
			}
			var remote protocol.PortsListResult
			if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodPortsList, p, &remote); err != nil {
				return nil, err
			}
			for i := range remote.Ports {
				remote.Ports[i].HostID = hostID
			}
			return remote, nil
		}
		wt := p.WorktreePath
		if wt == "" && p.ThreadID != "" {
			if th, terr := s.store.GetThread(ctx, p.ThreadID); terr == nil {
				wt = th.WorktreePath
			}
		}
		pids := s.pty.ActivePIDs(p.ThreadID)
		ports, err := s.ports.List(ctx, wt, pids)
		if err != nil {
			return nil, err
		}
		for i := range ports {
			if ports[i].HostID == "" {
				ports[i].HostID = hosts.LocalHostIDAlias
			}
		}
		return protocol.PortsListResult{Ports: ports}, nil

	case protocol.MethodPortsProbe:
		p, err := decodeParams[protocol.PortsProbeParams](req.Params)
		if err != nil {
			return nil, err
		}
		if s.isRemoteHost(p.HostID) {
			hostID := p.HostID
			p.HostID = ""
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodPortsProbe, p)
		}
		return s.ports.Probe(ctx, p.Port)
	}
	return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, req.Method, false)
}

// --- 17. pr.* ---

func (s *Server) handlePRRPC(ctx context.Context, req protocol.Request) (any, error) {
	switch req.Method {
	case protocol.MethodPRList:
		p, err := decodeParams[protocol.PRListParams](req.Params)
		if err != nil {
			return nil, err
		}
		// Follow pr.pushCreate to the thread's machine before interpreting
		// its path. The same path on the hub can be a different repository.
		if p.ThreadID != "" {
			if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
				return s.hosts.ProxyRPC(ctx, hostID, req.Method, p)
			}
			if p.RepoPath, err = s.resolveWorktreePath(ctx, p.RepoPath, p.ThreadID); err != nil {
				return nil, err
			}
		}
		if p.RepoPath == "" && p.ProjectID != "" {
			// Without the project's path gh would run in the daemon's own
			// directory and list some other repository, or none.
			proj, perr := s.store.GetProject(ctx, p.ProjectID)
			switch {
			case errors.Is(perr, store.ErrNotFound):
				return nil, perr
			case perr != nil:
				return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, "load project: "+perr.Error(), true)
			}
			p.RepoPath = proj.RootPath
			if strings.TrimSpace(p.RepoPath) == "" {
				return nil, git.ErrGHNoGitHubRepo
			}
		}
		pulls, err := s.pulls.List(ctx, p)
		if err != nil {
			return nil, err
		}
		s.linkPullsToThreads(ctx, p, pulls)
		return protocol.PRListResult{Pulls: pulls}, nil

	case protocol.MethodPRGet:
		p, err := decodeParams[protocol.PRGetParams](req.Params)
		if err != nil {
			return nil, err
		}
		return s.pulls.Detail(ctx, p.RepoPath, p.Number)

	case protocol.MethodPRDiff:
		p, err := decodeParams[protocol.PRGetParams](req.Params)
		if err != nil {
			return nil, err
		}
		files, err := s.pulls.Diff(ctx, p.RepoPath, p.Number)
		if err != nil {
			return nil, err
		}
		pullID := fmt.Sprintf("%s#%d", p.RepoFull, p.Number)
		s.prViewedMu.Lock()
		viewed := s.prViewed[pullID]
		for i := range files {
			if viewed[files[i].Path] {
				files[i].Viewed = true
			}
		}
		s.prViewedMu.Unlock()
		return protocol.PRDiffResult{Files: files}, nil

	case protocol.MethodPRChecks:
		p, err := decodeParams[protocol.PRGetParams](req.Params)
		if err != nil {
			return nil, err
		}
		checks, err := s.pulls.Checks(ctx, p.RepoPath, p.Number)
		if err != nil {
			return nil, err
		}
		return protocol.PRChecksResult{Checks: checks}, nil

	case protocol.MethodPRComments:
		p, err := decodeParams[protocol.PRGetParams](req.Params)
		if err != nil {
			return nil, err
		}
		comments, err := s.pulls.Comments(ctx, p.RepoPath, p.Number)
		if err != nil {
			return nil, err
		}
		return protocol.PRCommentsResult{Comments: comments}, nil

	case protocol.MethodPRCreate, protocol.MethodPRPushCreate:
		p, err := decodeParams[protocol.PRCreateParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ThreadID); p.ThreadID != "" && hostID != "" {
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodPRPushCreate, p)
		}
		var res protocol.PRCreateResult
		if res.Pushed, res.Uncommitted, err = s.pushForPR(ctx, &p); err != nil {
			return nil, err
		}
		if res.PullRequest, err = s.createPRWithArtifacts(ctx, p); err != nil {
			if res.Pushed != "" && res.Number == 0 {
				err = withLead(fmt.Sprintf("pushed %s, but no pull request was created: ", res.Pushed), err)
			}
			return nil, err
		}
		pr := res.PullRequest
		s.engine.EmitHint(ctx, protocol.TablePullRequests, protocol.HintInsert, pr.ID, protocol.HintScopes{PullID: pr.ID, ThreadID: p.ThreadID})
		return res, nil

	case protocol.MethodPRDraft:
		p, err := decodeParams[protocol.PullDraftParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveGitTargetHost(ctx, p.HostID, p.ThreadID); hostID != "" {
			p.HostID = ""
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodPRDraft, p)
		}
		dir, err := s.resolveWorktreePath(ctx, p.WorktreePath, p.ThreadID)
		if err != nil {
			return nil, err
		}
		return s.git.PullDraft(ctx, dir, p.HeadBranch, p.BaseBranch)

	case protocol.MethodPRComment:
		p, err := decodeParams[protocol.PRCommentParams](req.Params)
		if err != nil {
			return nil, err
		}
		if err := s.pulls.Comment(ctx, p); err != nil {
			return nil, err
		}
		now := time.Now().UTC()
		return protocol.PullComment{
			ID:        uuid.NewString(),
			Body:      p.Body,
			Path:      p.Path,
			Line:      p.Line,
			Side:      p.Side,
			CreatedAt: now,
			UpdatedAt: now,
		}, nil

	case protocol.MethodPRReview:
		p, err := decodeParams[protocol.PRReviewParams](req.Params)
		if err != nil {
			return nil, err
		}
		if err := s.pulls.Review(ctx, p); err != nil {
			return nil, err
		}
		return protocol.PullReview{
			ID:          uuid.NewString(),
			State:       p.Event,
			Body:        p.Body,
			SubmittedAt: time.Now().UTC(),
		}, nil

	case protocol.MethodPRMerge, protocol.MethodPRMergeSeen:
		p, err := decodeParams[protocol.PRMergeParams](req.Params)
		if err != nil {
			return nil, err
		}
		if req.Method == protocol.MethodPRMergeSeen && (p.URL == "" || p.BaseBranch == "") {
			return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "Nothing was merged: the app didn't say which pull request you saw, and its base.", false)
		}
		if err := s.pulls.Merge(ctx, p); err != nil {
			return nil, err
		}
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodPRAction:
		p, err := decodeParams[protocol.PRActionParams](req.Params)
		if err != nil {
			return nil, err
		}
		switch strings.ToLower(p.Action) {
		case "close":
			if err := s.pulls.Close(ctx, p.RepoPath, p.Number); err != nil {
				return nil, err
			}
		case "reopen":
			if err := s.pulls.Reopen(ctx, p.RepoPath, p.Number); err != nil {
				return nil, err
			}
		case "ready":
			if err := s.pulls.SetDraft(ctx, p.RepoPath, p.Number, false); err != nil {
				return nil, err
			}
		case "draft":
			if err := s.pulls.SetDraft(ctx, p.RepoPath, p.Number, true); err != nil {
				return nil, err
			}
		case "refresh":
			// Just fetch fresh detail below.
		default:
			return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, fmt.Sprintf("unknown pr action %q", p.Action), false)
		}
		return s.pulls.Detail(ctx, p.RepoPath, p.Number)

	case protocol.MethodPRMarkViewed:
		p, err := decodeParams[protocol.PRMarkViewedParams](req.Params)
		if err != nil {
			return nil, err
		}
		s.prViewedMu.Lock()
		if s.prViewed[p.PullID] == nil {
			s.prViewed[p.PullID] = make(map[string]bool)
		}
		s.prViewed[p.PullID][p.Path] = p.Viewed
		s.prViewedMu.Unlock()
		return protocol.OKResult{OK: true}, nil
	}
	return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, req.Method, false)
}

// --- 26. subscribe.* & terminal.attach (Streaming Dispatch) ---

func (s *Server) dispatchStream(ctx context.Context, req protocol.Request, emit func(any) error) error {
	switch req.Method {
	case protocol.MethodTerminalAttach:
		return s.streamTerminalAttach(ctx, req, emit)
	case protocol.MethodSubscribeEvents:
		return s.streamSubscribeEvents(ctx, req, emit)
	case protocol.MethodSubscribeThread:
		return s.streamSubscribeThread(ctx, req, emit)
	case protocol.MethodSubscribeCommandOutput:
		return s.streamSubscribeCommandOutput(ctx, req, emit)
	case protocol.MethodSubscribeGit:
		return s.streamSubscribeGit(ctx, req, emit)
	case protocol.MethodSubscribeFS:
		return s.streamSubscribeFS(ctx, req, emit)
	default:
		return protocol.NewRPCError(protocol.ErrCodeNotFound, fmt.Sprintf("unknown stream method %q", req.Method), false)
	}
}

func (s *Server) streamTerminalAttach(ctx context.Context, req protocol.Request, emit func(any) error) error {
	p, err := decodeParams[protocol.TerminalAttachParams](req.Params)
	if err != nil {
		return err
	}
	if hostID := s.resolveTerminalHost(ctx, p.TerminalID); hostID != "" {
		return s.proxyRemoteStream(ctx, hostID, protocol.MethodTerminalAttach, p, false, emit)
	}
	viewerID := strings.TrimSpace(p.ClientID)
	if viewerID == "" {
		viewerID = fmt.Sprintf("ws-%d-%s", req.ID, uuid.NewString()[:8])
	}
	sub, err := s.pty.Subscribe(p.TerminalID, viewerID, p.AfterSeq, p.Cols, p.Rows)
	if err != nil {
		return err
	}
	defer sub.Close()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev, ok := <-sub.Events():
			if !ok {
				return nil
			}
			// A viewer that takes nothing more isn't sent it.
			err := emit(lateItem{ev, func() (any, bool) {
				sent := sub.Send(ev)
				return sent, sent.Shown != ev.Shown
			}})
			if err != nil {
				return err
			}
			if ev.Kind == protocol.TerminalEventExit {
				return nil
			}
		}
	}
}

// decideThreadResume implements T3 Code's replay-vs-snapshot resume decision:
// replays persisted events when count <= 128 AND total bytes <= 1 MiB,
// otherwise signals a bounded snapshot refresh.
func (s *Server) decideThreadResume(
	ctx context.Context,
	threadID string,
	afterSeq int64,
	filter orchestrator.EventFilter,
) (highWater int64, replay []protocol.RealtimeEvent, err error) {
	highWater, err = s.store.EventSink().HighWaterSeq(ctx)
	if err != nil {
		return 0, nil, err
	}
	if afterSeq <= 0 || afterSeq >= highWater {
		return highWater, nil, nil
	}

	stored, truncated, err := s.store.EventSink().ListEventsAfter(ctx, threadID, afterSeq, ResumeMaxEvents, ResumeMaxBytes)
	if err != nil {
		return highWater, nil, err
	}
	if truncated {
		// Exceeded 128 events or 1 MiB budget: emit a bounded snapshot hint at highWater.
		table := protocol.TableThreads
		if threadID == "" {
			table = protocol.TableProjects
		}
		return highWater, []protocol.RealtimeEvent{
			{
				Type: protocol.RealtimeHint,
				Hint: &protocol.HintEvent{
					Seq:       highWater,
					Table:     table,
					Op:        protocol.HintUpdate,
					EntityID:  threadID,
					Scopes:    protocol.HintScopes{ThreadID: threadID},
					Timestamp: time.Now().UTC(),
				},
			},
		}, nil
	}

	out := make([]protocol.RealtimeEvent, 0, len(stored))
	for _, se := range stored {
		if ev, ok := orchestrator.StoredEventToRealtime(se); ok && filter.Matches(ev) {
			out = append(out, ev)
		}
	}
	return highWater, out, nil
}

func (s *Server) streamSubscribeEvents(ctx context.Context, req protocol.Request, emit func(any) error) error {
	p, err := decodeParams[protocol.SubscribeEventsParams](req.Params)
	if err != nil {
		return err
	}
	filter := orchestrator.EventFilter{
		HostID:    p.HostID,
		ProjectID: p.ProjectID,
		ForHub:    p.ForHub,
	}
	if len(p.Tables) > 0 {
		filter.Tables = make(map[string]bool, len(p.Tables))
		for _, t := range p.Tables {
			filter.Tables[t] = true
		}
		filter.HintsOnly = true
	}

	sub, err := s.engine.Hub().SubscribeBeforeSnapshot(ctx, filter, func(lctx context.Context) (int64, []protocol.RealtimeEvent, error) {
		highWater, replay, err := s.decideThreadResume(lctx, "", p.AfterSeq, filter)
		// Only now: events up to highWater are skipped, so a read let in before
		// it is known could miss one committed in between.
		noteSubscribed(lctx)
		return highWater, replay, err
	})
	if err != nil {
		return err
	}
	defer sub.Close()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev, ok := <-sub.Events():
			if !ok {
				return sub.Err()
			}
			if err := emit(ev); err != nil {
				return err
			}
		}
	}
}

func (s *Server) streamSubscribeThread(ctx context.Context, req protocol.Request, emit func(any) error) error {
	p, err := decodeParams[protocol.SubscribeThreadParams](req.Params)
	if err != nil {
		return err
	}
	if strings.TrimSpace(p.ThreadID) == "" {
		return protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "threadId is required", false)
	}
	if _, err := s.store.GetThread(ctx, p.ThreadID); err != nil {
		// Finding a thread on another host can take long: don't hold up the
		// client's other requests for it.
		noteSubscribed(ctx)
	}
	if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
		noteSubscribed(ctx)
		return s.proxyRemoteStream(ctx, hostID, protocol.MethodSubscribeThread, p, true, emit)
	}
	filter := orchestrator.EventFilter{
		ThreadID: p.ThreadID,
	}

	sub, err := s.engine.Hub().SubscribeBeforeSnapshot(ctx, filter, func(lctx context.Context) (int64, []protocol.RealtimeEvent, error) {
		highWater, replay, err := s.decideThreadResume(lctx, p.ThreadID, p.AfterSeq, filter)
		noteSubscribed(lctx) // Only now, as in streamSubscribeEvents.
		return highWater, replay, err
	})
	if err != nil {
		return err
	}
	defer sub.Close()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev, ok := <-sub.Events():
			if !ok {
				return sub.Err()
			}
			if err := emit(ev); err != nil {
				return err
			}
		}
	}
}

func (s *Server) streamSubscribeCommandOutput(ctx context.Context, req protocol.Request, emit func(any) error) error {
	p, err := decodeParams[protocol.SubscribeCommandOutputParams](req.Params)
	if err != nil {
		return err
	}
	if strings.TrimSpace(p.ThreadID) == "" || strings.TrimSpace(p.ItemID) == "" {
		return protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "threadId and itemId are required", false)
	}
	if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
		return s.proxyRemoteStream(ctx, hostID, protocol.MethodSubscribeCommandOutput, p, false, emit)
	}
	sub := s.engine.CommandOutputHub().Subscribe(p.ThreadID, p.ItemID)
	defer sub.Close()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case frame, ok := <-sub.Events():
			if !ok {
				return nil
			}
			if err := emit(frame); err != nil {
				return err
			}
			if frame.Finished {
				return nil
			}
		}
	}
}

func (s *Server) streamSubscribeFS(ctx context.Context, req protocol.Request, emit func(any) error) error {
	p, err := decodeParams[protocol.SubscribeFSParams](req.Params)
	if err != nil {
		return err
	}
	if strings.TrimSpace(p.RootPath) == "" {
		return protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "rootPath is required", false)
	}
	if s.isRemoteHost(p.HostID) {
		hostID := p.HostID
		p.HostID = ""
		noteSubscribed(ctx) // Reaching another host can take long.
		return s.proxyRemoteStream(ctx, hostID, protocol.MethodSubscribeFS, p, true, emit)
	}
	// The names of changed files are held to the same guard as the files.
	root, err := s.fs.ResolvePath(p.RootPath, "", false)
	if err != nil {
		return err
	}
	watchSub, err := s.watchHub.Subscribe(root)
	if err != nil {
		return err
	}
	defer watchSub.Close()
	// What the client writes next is reported from here on. Don't hold it up
	// or the events for the scan, which can take long.
	noteSubscribed(ctx)
	go watchSub.Scan()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case fsEv, ok := <-watchSub.Events():
			if !ok {
				return nil
			}
			evCopy := fsEv
			delta := protocol.DeltaEvent{
				Kind:      protocol.DeltaFSChange,
				Timestamp: time.Now().UTC(),
				FSChange:  &evCopy,
			}
			s.engine.Hub().PublishDelta(delta)
			if err := emit(protocol.RealtimeEvent{
				Type:  protocol.RealtimeDelta,
				Delta: &delta,
			}); err != nil {
				return err
			}
		}
	}
}

func (s *Server) streamSubscribeGit(ctx context.Context, req protocol.Request, emit func(any) error) error {
	p, err := decodeParams[protocol.SubscribeGitParams](req.Params)
	if err != nil {
		return err
	}
	if strings.TrimSpace(p.WorktreePath) == "" {
		return protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "worktreePath is required", false)
	}
	if s.isRemoteHost(p.HostID) {
		hostID := p.HostID
		p.HostID = ""
		return s.proxyRemoteStream(ctx, hostID, protocol.MethodSubscribeGit, p, true, emit)
	}

	if err := s.checkGitDir(p.WorktreePath); err != nil {
		return err
	}
	watchSub, err := s.watchHub.Watch(p.WorktreePath)
	if err != nil {
		return err
	}
	defer watchSub.Close()

	// Also listen for explicit / turn git_change events from EventPubSub.
	gitSub := s.engine.Hub().Subscribe(orchestrator.EventFilter{
		DeltasOnly: true,
		Kinds:      map[protocol.DeltaKind]bool{protocol.DeltaGitChange: true},
	})
	defer gitSub.Close()

	overflow := false // not reported yet
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()

		case fsEv, ok := <-watchSub.Events():
			if !ok {
				return nil
			}
			overflow = overflow || fsEv.Overflow
			status, serr := s.git.Status(ctx, p.WorktreePath)
			if serr != nil {
				if errors.Is(serr, context.Canceled) {
					return serr
				}
				// Even if not a git repo or transient error, skip emitting broken status.
				continue
			}
			stat := status.DiffStat
			dirty := fsEv.Paths
			if len(dirty) == 0 {
				dirty = append(dirty, status.Modified...)
				dirty = append(dirty, status.Untracked...)
			}
			delta := protocol.DeltaEvent{
				Kind:      protocol.DeltaGitChange,
				Timestamp: time.Now().UTC(),
				GitChange: &protocol.GitChangeDelta{
					WorktreePath: p.WorktreePath,
					Branch:       status.Branch,
					HeadSHA:      status.HeadSHA,
					Cause:        "watch",
					DiffStat:     &stat,
					DirtyPaths:   dirty,
					Overflow:     overflow,
				},
			}
			overflow = false
			if err := emit(protocol.RealtimeEvent{
				Type:  protocol.RealtimeDelta,
				Delta: &delta,
			}); err != nil {
				return err
			}

		case rtEv, ok := <-gitSub.Events():
			if !ok {
				return gitSub.Err()
			}
			if rtEv.Delta != nil && rtEv.Delta.GitChange != nil && rtEv.Delta.GitChange.WorktreePath == p.WorktreePath {
				if err := emit(rtEv); err != nil {
					return err
				}
			}
		}
	}
}

// linkPullsToThreads sets LinkedThreadID on pulls owned by one of the
// project's local threads, so clients don't have to guess from branch names.
func (s *Server) linkPullsToThreads(ctx context.Context, p protocol.PRListParams, pulls []protocol.PullRequest) {
	if len(pulls) == 0 || p.RepoPath == "" {
		return
	}
	var proj protocol.Project
	var err error
	if p.ProjectID != "" {
		proj, err = s.store.GetProject(ctx, p.ProjectID)
	} else {
		proj, err = s.store.GetProjectByRootPath(ctx, p.RepoPath)
	}
	if err != nil {
		return
	}
	if strings.TrimSpace(proj.HostID) != "" && s.isRemoteHost(proj.HostID) {
		return
	}
	for i := range pulls {
		pulls[i].ProjectID = proj.ID
	}
	res, err := s.store.ListThreads(ctx, protocol.ThreadListParams{
		HostID:          string(protocol.HostKindLocal),
		ProjectID:       proj.ID,
		IncludeSubagent: true,
	})
	if err != nil {
		return
	}
	cands := make([]git.PullLinkCandidate, 0, len(res.Threads))
	for _, th := range res.Threads {
		c := git.PullLinkCandidate{ThreadID: th.ID, ParentThreadID: th.ParentThreadID, Branch: th.Branch}
		// A shared checkout's HEAD can't be attributed to one thread. Threads
		// inheriting a parent's worktree are resolved by the linker.
		if th.WorktreeMode == "worktree" {
			c.WorktreePath = th.WorktreePath
		}
		if c.Branch != "" || c.WorktreePath != "" {
			cands = append(cands, c)
		}
	}
	s.git.LinkPullsToThreads(ctx, p.RepoPath, proj.DefaultBranch, pulls, cands)
}
