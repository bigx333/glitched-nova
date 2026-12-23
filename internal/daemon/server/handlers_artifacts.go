package server

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"os"
	"strconv"
	"time"

	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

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
		list, err := s.store.ListThreadArtifacts(ctx, p)
		return protocol.ArtifactListResult{Artifacts: list}, err
	case protocol.MethodArtifactGet:
		p, err := decodeParams[protocol.ArtifactGetParams](req.Params)
		if err != nil {
			return nil, err
		}
		a, err := s.store.GetThreadArtifact(ctx, p.ID)
		return protocol.ArtifactGetResult{Artifact: a}, err
	case protocol.MethodArtifactScan:
		p, err := decodeParams[protocol.ArtifactScanParams](req.Params)
		if err != nil {
			return nil, err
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
		th, err := s.artifactThread(ctx, p.ThreadID)
		if err != nil {
			return nil, err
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
		a, err := s.store.DeleteThreadArtifact(ctx, p.ID)
		if err == nil {
			s.artifactHint(ctx, a, protocol.HintDelete)
		}
		return protocol.OKResult{OK: err == nil}, err
	case protocol.MethodArtifactAttachPR:
		p, err := decodeParams[protocol.ArtifactAttachPRParams](req.Params)
		if err != nil {
			return nil, err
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
	var pr protocol.PullRequest
	if p.UpdateBody {
		if th.WorktreePath == "" {
			return res, store.ErrInvalidInput
		}
		pr, err = s.pulls.Detail(ctx, th.WorktreePath, p.PRNumber)
		if err != nil {
			return res, err
		}
		if pr.Number != p.PRNumber || p.PRURL != "" && p.PRURL != pr.URL {
			return res, fmt.Errorf("%w: PR does not match workspace", store.ErrInvalidInput)
		}
		p.PRURL = pr.URL
	}
	res.Artifacts, err = s.store.AttachThreadArtifacts(ctx, p)
	if err != nil {
		return res, err
	}
	for _, a := range res.Artifacts {
		s.artifactHint(ctx, a, protocol.HintUpdate)
	}
	if p.UpdateBody {
		// Preserve public links contributed by other threads on this PR.
		linked := res.Artifacts
		if th.ProjectID != "" {
			linked, err = s.store.ListThreadArtifacts(ctx, protocol.ArtifactListParams{ProjectID: th.ProjectID, PRNumber: p.PRNumber, PRURL: p.PRURL})
			if err != nil {
				return res, err
			}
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
	scope, ok := s.authenticateBearer(r)
	if !ok {
		scope, ok = s.validateToken(r.Context(), r.URL.Query().Get("token"))
	}
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if scope != protocol.ScopeFull {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	a, f, err := s.store.OpenThreadArtifact(r.Context(), r.PathValue("threadId"), r.PathValue("sha256"))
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
