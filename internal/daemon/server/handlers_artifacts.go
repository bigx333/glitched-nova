package server

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

func (s *Server) lockPRBody(key string) func() {
	s.prBodyMu.Lock()
	if s.prBodyLocks == nil {
		s.prBodyLocks = make(map[string]*sync.Mutex)
	}
	mu := s.prBodyLocks[key]
	if mu == nil {
		mu = &sync.Mutex{}
		s.prBodyLocks[key] = mu
	}
	s.prBodyMu.Unlock()
	mu.Lock()
	return mu.Unlock
}

func (s *Server) rememberRemoteArtifact(artifactID, hostID string) {
	if artifactID == "" || !s.isRemoteHost(hostID) {
		return
	}
	s.remoteIndexMu.Lock()
	if s.remoteArtifacts == nil {
		s.remoteArtifacts = make(map[string]string)
	}
	s.remoteArtifacts[artifactID] = hostID
	s.remoteIndexMu.Unlock()
}

func (s *Server) resolveArtifactHost(ctx context.Context, artifactID string) string {
	artifactID = strings.TrimSpace(artifactID)
	if artifactID == "" {
		return ""
	}
	hostID := s.knownRoute(ctx, s.remoteArtifacts, artifactID)
	if s.isRemoteHost(hostID) {
		return hostID
	}
	return ""
}

func (s *Server) artifactThread(ctx context.Context, id string) (protocol.Thread, error) {
	th, err := s.store.GetThread(ctx, id)
	if err != nil {
		return th, err
	}
	if s.isRemoteHost(th.HostID) {
		return th, store.ErrInvalidInput
	}
	if th.WorktreePath == "" && th.ProjectID != "" {
		proj, err := s.store.GetProject(ctx, th.ProjectID)
		if err != nil {
			return th, err
		}
		th.WorktreePath = proj.RootPath
	}
	return th, nil
}

func (s *Server) collectRunArtifacts(threadID, _ string, _ protocol.RunStatus, _ string) {
	s.goCleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_, _ = s.ScanThreadArtifacts(ctx, threadID)
	})
}

func (s *Server) ScanThreadArtifacts(ctx context.Context, threadID string) (protocol.ArtifactListResult, error) {
	th, err := s.artifactThread(ctx, threadID)
	if err != nil {
		return protocol.ArtifactListResult{}, err
	}
	return s.engine.ScanThreadArtifacts(ctx, th)
}

func (s *Server) artifactHint(ctx context.Context, a protocol.ThreadArtifact, op protocol.HintOp) {
	s.engine.EmitHint(ctx, protocol.TableThreadArtifacts, op, a.ID, protocol.HintScopes{ThreadID: a.ThreadID, ProjectID: a.ProjectID})
}

func (s *Server) handleArtifactRPC(ctx context.Context, req protocol.Request) (any, error) {
	switch req.Method {
	case protocol.MethodArtifactList:
		p, err := decodeParams[protocol.ArtifactListParams](req.Params)
		if err != nil {
			return nil, err
		}
		targetHost := ""
		if p.ThreadID != "" {
			targetHost = s.resolveThreadHost(ctx, p.ThreadID)
		} else if p.ProjectID != "" {
			targetHost = s.resolveProjectHost(ctx, p.ProjectID)
		}
		if targetHost != "" {
			var remote protocol.ArtifactListResult
			if err := s.proxyTypedRPC(ctx, targetHost, req.Method, p, &remote); err != nil {
				return nil, err
			}
			for _, a := range remote.Artifacts {
				s.rememberRemoteArtifact(a.ID, targetHost)
			}
			return remote, nil
		}
		list, err := s.store.ListThreadArtifacts(ctx, p)
		return protocol.ArtifactListResult{Artifacts: list}, err
	case protocol.MethodArtifactGet:
		p, err := decodeParams[protocol.ArtifactGetParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveArtifactHost(ctx, p.ID); hostID != "" {
			var remote protocol.ArtifactGetResult
			if err := s.proxyTypedRPC(ctx, hostID, req.Method, p, &remote); err != nil {
				return nil, err
			}
			return remote, nil
		}
		a, err := s.store.GetThreadArtifact(ctx, p.ID)
		if errors.Is(err, store.ErrNotFound) {
			for _, h := range s.onlineRemoteHosts(ctx) {
				var remote protocol.ArtifactGetResult
				if perr := s.proxyTypedRPC(ctx, h.ID, req.Method, p, &remote); perr == nil {
					s.rememberRemoteArtifact(remote.Artifact.ID, h.ID)
					return remote, nil
				}
			}
		}
		return protocol.ArtifactGetResult{Artifact: a}, err
	case protocol.MethodArtifactScan:
		p, err := decodeParams[protocol.ArtifactScanParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
			var remote protocol.ArtifactListResult
			if err := s.proxyTypedRPC(ctx, hostID, req.Method, p, &remote); err != nil {
				return nil, err
			}
			for _, a := range remote.Artifacts {
				s.rememberRemoteArtifact(a.ID, hostID)
			}
			return remote, nil
		}
		res, err := s.ScanThreadArtifacts(ctx, p.ThreadID)
		if err != nil {
			return nil, err
		}
		res.Artifacts, err = s.store.ListThreadArtifacts(ctx, protocol.ArtifactListParams{ThreadID: p.ThreadID})
		return res, err
	case protocol.MethodArtifactSave:
		p, err := decodeParams[protocol.ArtifactSaveParams](req.Params)
		if err != nil {
			return nil, err
		}
		if p.PublicURL != "" && !git.PublicArtifactURL(p.PublicURL) {
			return nil, fmt.Errorf("%w: expected a public asset URL", store.ErrInvalidInput)
		}
		if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
			var remote protocol.ArtifactGetResult
			if err := s.proxyTypedRPC(ctx, hostID, req.Method, p, &remote); err != nil {
				return nil, err
			}
			s.rememberRemoteArtifact(remote.Artifact.ID, hostID)
			return remote, nil
		}
		th, err := s.artifactThread(ctx, p.ThreadID)
		if err != nil {
			return nil, err
		}
		if p.Path != "" && s.fs != nil {
			relPath := p.Path
			if filepath.IsAbs(relPath) && th.WorktreePath != "" {
				if r, rerr := filepath.Rel(th.WorktreePath, relPath); rerr == nil {
					relPath = r
				}
			}
			if _, rerr := s.fs.ResolvePath(th.WorktreePath, relPath, false); rerr != nil {
				return nil, fmt.Errorf("%w: %v", store.ErrInvalidInput, rerr)
			}
		}
		a, op, err := s.store.SaveThreadArtifact(ctx, th, p)
		if err == nil && op != "" {
			s.artifactHint(ctx, a, op)
		}
		return protocol.ArtifactGetResult{Artifact: a}, err
	case protocol.MethodArtifactDelete:
		p, err := decodeParams[protocol.ArtifactDeleteParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveArtifactHost(ctx, p.ID); hostID != "" {
			var remote protocol.OKResult
			if err := s.proxyTypedRPC(ctx, hostID, req.Method, p, &remote); err != nil {
				return nil, err
			}
			s.remoteIndexMu.Lock()
			delete(s.remoteArtifacts, p.ID)
			s.remoteIndexMu.Unlock()
			return remote, nil
		}
		a, err := s.store.DeleteThreadArtifact(ctx, p.ID)
		if errors.Is(err, store.ErrNotFound) {
			for _, h := range s.onlineRemoteHosts(ctx) {
				var found protocol.ArtifactGetResult
				if gerr := s.proxyTypedRPC(ctx, h.ID, protocol.MethodArtifactGet, protocol.ArtifactGetParams{ID: p.ID}, &found); gerr == nil && found.Artifact.ID != "" {
					var remote protocol.OKResult
					if perr := s.proxyTypedRPC(ctx, h.ID, req.Method, p, &remote); perr != nil {
						return nil, perr
					}
					return remote, nil
				}
			}
		}
		if err == nil {
			s.artifactHint(ctx, a, protocol.HintDelete)
		}
		return protocol.OKResult{OK: err == nil}, err
	case protocol.MethodArtifactAttachPR:
		p, err := decodeParams[protocol.ArtifactAttachPRParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
			var remote protocol.ArtifactListResult
			if err := s.proxyTypedRPC(ctx, hostID, req.Method, p, &remote); err != nil {
				return nil, err
			}
			for _, a := range remote.Artifacts {
				s.rememberRemoteArtifact(a.ID, hostID)
			}
			return remote, nil
		}
		if len(p.ArtifactIDs) == 0 && p.PRNumber > 0 {
			// An agent can finish recording and attach during the same turn.
			if _, err := s.ScanThreadArtifacts(ctx, p.ThreadID); err != nil {
				return nil, err
			}
		}
		return s.attachArtifacts(ctx, p)
	}
	return nil, store.ErrNotFound
}

func (s *Server) attachArtifacts(ctx context.Context, p protocol.ArtifactAttachPRParams) (protocol.ArtifactListResult, error) {
	var res protocol.ArtifactListResult
	th, err := s.artifactThread(ctx, p.ThreadID)
	if err != nil {
		return res, err
	}
	if p.PRNumber <= 0 {
		return res, store.ErrInvalidInput
	}
	// Require a canonical PR URL so attachments are bound to one repository and
	// never create orphaned number-only rows hidden by the strict PR URL filter.
	if p.UpdateBody {
		if th.WorktreePath == "" || s.pulls == nil {
			return res, store.ErrInvalidInput
		}
		pre, err := s.pulls.Detail(ctx, th.WorktreePath, p.PRNumber)
		if err != nil {
			return res, err
		}
		if pre.Number != p.PRNumber || pre.URL == "" || (p.PRURL != "" && p.PRURL != pre.URL) {
			return res, fmt.Errorf("%w: PR does not match workspace", store.ErrInvalidInput)
		}
		p.PRURL = pre.URL
		unlock := s.lockPRBody(pre.URL)
		defer unlock()
	} else if p.PRURL == "" {
		if th.WorktreePath == "" || s.pulls == nil {
			return res, fmt.Errorf("%w: prUrl is required when PR cannot be resolved from workspace", store.ErrInvalidInput)
		}
		pre, err := s.pulls.Detail(ctx, th.WorktreePath, p.PRNumber)
		if err != nil {
			return res, fmt.Errorf("resolve canonical PR URL: %w", err)
		}
		if pre.Number != p.PRNumber || pre.URL == "" {
			return res, fmt.Errorf("%w: PR does not match workspace", store.ErrInvalidInput)
		}
		p.PRURL = pre.URL
	}
	res.Artifacts, err = s.store.AttachThreadArtifacts(ctx, p)
	if err != nil {
		return res, err
	}
	for _, a := range res.Artifacts {
		s.artifactHint(ctx, a, protocol.HintUpdate)
	}
	if p.UpdateBody {
		// Fetch fresh PR body + combined artifacts across ALL threads/projects
		// linked to this exact canonical PR URL under the per-PR body lock.
		pr, err := s.pulls.Detail(ctx, th.WorktreePath, p.PRNumber)
		if err != nil {
			return res, fmt.Errorf("artifacts linked, PR detail fetch failed: %w", err)
		}
		if pr.Number != p.PRNumber || pr.URL != p.PRURL {
			return res, fmt.Errorf("%w: PR changed during attach", store.ErrInvalidInput)
		}
		linked, err := s.store.ListThreadArtifacts(ctx, protocol.ArtifactListParams{PRNumber: p.PRNumber, PRURL: p.PRURL})
		if err != nil {
			return res, err
		}
		if err := s.pulls.UpdateArtifacts(ctx, th.WorktreePath, pr, linked); err != nil {
			return res, fmt.Errorf("artifacts linked, PR description update failed: %w", err)
		}
		s.engine.EmitHint(ctx, protocol.TablePullRequests, protocol.HintUpdate, pr.ID, protocol.HintScopes{ThreadID: th.ID, PullID: pr.ID})
	}
	return res, nil
}

func (s *Server) createPRWithArtifacts(ctx context.Context, p protocol.PRCreateParams) (protocol.PullRequest, error) {
	if p.ThreadID == "" {
		return s.pulls.Create(ctx, p)
	}
	th, err := s.artifactThread(ctx, p.ThreadID)
	if err != nil {
		return protocol.PullRequest{}, err
	}
	if p.RepoPath == "" {
		p.RepoPath = th.WorktreePath
	}
	if th.WorktreePath != "" {
		if _, err = s.engine.ScanThreadArtifacts(ctx, th); err != nil {
			return protocol.PullRequest{}, err
		}
	}
	all, err := s.store.ListThreadArtifacts(ctx, protocol.ArtifactListParams{ThreadID: p.ThreadID})
	if err != nil {
		return protocol.PullRequest{}, err
	}
	var selected []protocol.ThreadArtifact
	var ids []string
	for _, a := range all {
		if a.PRNumber == 0 {
			selected = append(selected, a)
			ids = append(ids, a.ID)
		}
	}
	if len(selected) > 0 {
		p.Body = git.FormatPRArtifactsSection(p.Body, selected)
	}
	pr, err := s.pulls.Create(ctx, p)
	if err != nil {
		return pr, err
	}
	pr.LinkedThreadID = th.ID
	pr.ProjectID = th.ProjectID
	if len(ids) > 0 && pr.Number > 0 {
		// Link exactly the set used for the body, even if a capture arrives
		// during gh pr create. Finish linking even if the client disconnects.
		linkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_, err = s.attachArtifacts(linkCtx, protocol.ArtifactAttachPRParams{ThreadID: th.ID, PRNumber: pr.Number, PRURL: pr.URL, ArtifactIDs: ids})
		if err != nil {
			return pr, fmt.Errorf("PR created at %s, linking artifacts failed: %w", pr.URL, err)
		}
	}
	return pr, nil
}

func (s *Server) handleArtifactDownload(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	who, ok := s.authenticateBearer(r)
	if !ok {
		who, ok = s.validateToken(r.Context(), r.URL.Query().Get("token"))
	}
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if who.scope != protocol.ScopeFull {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	threadID := r.PathValue("threadId")
	digest := r.PathValue("sha256")
	if hostID := s.resolveThreadHost(r.Context(), threadID); hostID != "" {
		if s.hosts == nil {
			http.Error(w, "remote host unavailable", http.StatusBadGateway)
			return
		}
		peer, err := s.hosts.NoWakePeerClient(r.Context(), hostID)
		if err != nil || peer == nil {
			http.Error(w, "remote host unavailable", http.StatusBadGateway)
			return
		}
		if err := peer.ProxyArtifactHTTP(r.Context(), w, r, threadID, digest); err != nil {
			http.Error(w, "remote artifact unavailable", http.StatusBadGateway)
		}
		return
	}
	a, f, err := s.store.OpenThreadArtifact(r.Context(), threadID, digest)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			http.NotFound(w, r)
		} else {
			http.Error(w, "artifact unavailable", http.StatusInternalServerError)
		}
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", a.ContentType)
	disposition := mime.FormatMediaType("inline", map[string]string{"filename": a.FileName})
	if strconv.CanBackquote(a.FileName) && strconv.QuoteToASCII(a.FileName) == strconv.Quote(a.FileName) {
		disposition = "inline; filename=" + strconv.Quote(a.FileName)
	}
	w.Header().Set("Content-Disposition", disposition)
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	http.ServeContent(w, r, a.FileName, a.CreatedAt, f)
}
