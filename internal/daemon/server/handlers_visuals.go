package server

import (
	"context"
	cryptorand "crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"glitched-nova/internal/daemon/runtime/workspace"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/visual"
)

const maxVisualIDLen = 96

func (s *Server) handleVisualRPC(ctx context.Context, req protocol.Request) (any, error) {
	switch req.Method {
	case protocol.MethodVisualPublish:
		return s.handleVisualPublish(ctx, req)
	case protocol.MethodVisualGet:
		return s.handleVisualGet(ctx, req)
	case protocol.MethodVisualList:
		return s.handleVisualList(ctx, req)
	case protocol.MethodVisualUpdateState:
		return s.handleVisualUpdateState(ctx, req)
	default:
		return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, req.Method, false)
	}
}

func (s *Server) handleVisualPublish(ctx context.Context, req protocol.Request) (any, error) {
	p, err := decodeParams[protocol.VisualPublishParams](req.Params)
	if err != nil {
		return nil, err
	}

	threadID := strings.TrimSpace(p.ThreadID)
	if threadID == "" {
		return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "threadId is required", false)
	}
	if _, err := s.store.GetThread(ctx, threadID); err != nil {
		return nil, err
	}

	if !visual.ValidKind(visual.Kind(p.Kind)) {
		return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, fmt.Sprintf("invalid visual kind %q", p.Kind), false)
	}

	rawB64 := strings.TrimSpace(p.ContentBase64)
	if rawB64 == "" {
		return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "contentBase64 is required", false)
	}
	rawBytes, err := base64.StdEncoding.DecodeString(rawB64)
	if err != nil {
		return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, fmt.Sprintf("invalid contentBase64: %v", err), false)
	}

	title := strings.TrimSpace(p.Title)
	if title == "" {
		title = "Visual"
	}

	if err := validateVisualUIStateParam(p.UIStateJSON); err != nil {
		return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, err.Error(), false)
	}

	width := p.Width
	height := p.Height
	var contentType, ext string
	switch p.Kind {
	case protocol.VisualKindHTML:
		if len(strings.TrimSpace(string(rawBytes))) == 0 {
			return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "html content is empty", false)
		}
		if len(rawBytes) > visual.MaxHTMLBytes {
			return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, fmt.Sprintf("html content size %d exceeds limit of %d bytes", len(rawBytes), visual.MaxHTMLBytes), false)
		}
		contentType = "text/html; charset=utf-8"
		ext = ".html"

	case protocol.VisualKindWidget:
		if _, err := visual.ValidateWidgetRaw(rawBytes); err != nil {
			return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, err.Error(), false)
		}
		contentType = "application/json; charset=utf-8"
		ext = ".json"

	case protocol.VisualKindImage:
		meta, err := visual.ValidateImageBytes(rawBytes)
		if err != nil {
			return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, err.Error(), false)
		}
		width = meta.Width
		height = meta.Height
		contentType = meta.MIMEType
		ext = meta.Ext
	}

	id := strings.TrimSpace(p.ID)
	if id == "" {
		id = generateVisualID(p.Kind, title)
	} else if !isSafeVisualID(id) {
		return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, fmt.Sprintf("invalid visual id %q", id), false)
	}

	safeThreadID := sanitizeVisualSegment(threadID)
	if safeThreadID == "" {
		return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "invalid threadId", false)
	}

	sum := sha256.Sum256(rawBytes)
	digest := hex.EncodeToString(sum[:])

	s.visualMu.Lock()
	defer s.visualMu.Unlock()

	var existing *store.VisualRecord
	nextVersion := 1
	if rec, err := s.store.GetVisualArtifact(ctx, id); err == nil {
		if rec.ThreadID != threadID {
			return nil, protocol.NewRPCError(protocol.ErrCodeConflict, fmt.Sprintf("visual %q belongs to another thread", id), false)
		}
		existing = rec
		nextVersion = rec.Version + 1
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}

	visualDir := filepath.Join(s.visualsRootDir(), safeThreadID)
	if err := os.MkdirAll(visualDir, 0o700); err != nil {
		return nil, fmt.Errorf("create visuals dir: %w", err)
	}
	targetPath := filepath.Join(visualDir, fmt.Sprintf("%s.v%d%s", id, nextVersion, ext))
	if err := writeVisualFileAtomic(targetPath, rawBytes); err != nil {
		return nil, fmt.Errorf("write visual blob: %w", err)
	}

	saved, err := s.store.UpsertVisualArtifact(ctx, store.VisualRecord{
		ID:          id,
		ThreadID:    threadID,
		RunID:       strings.TrimSpace(p.RunID),
		TurnItemID:  strings.TrimSpace(p.TurnItemID),
		Kind:        p.Kind,
		Title:       title,
		Description: strings.TrimSpace(p.Description),
		Width:       width,
		Height:      height,
		ContentType: contentType,
		Bytes:       len(rawBytes),
		SHA256:      digest,
		StoragePath: targetPath,
		UIStateJSON: strings.TrimSpace(p.UIStateJSON),
	})
	if err != nil {
		_ = os.Remove(targetPath)
		return nil, err
	}

	if existing != nil && existing.StoragePath != "" && existing.StoragePath != targetPath {
		_ = os.Remove(existing.StoragePath)
	}

	artifact := s.visualRecordToProtocol(*saved)
	hintOp := protocol.HintInsert
	if artifact.Version > 1 {
		hintOp = protocol.HintUpdate
	}
	s.engine.EmitHint(ctx, protocol.TableVisualArtifacts, hintOp, artifact.ID, protocol.HintScopes{
		ThreadID: artifact.ThreadID,
		RunID:    artifact.RunID,
	})

	return protocol.VisualPublishResult{Artifact: artifact}, nil
}

func (s *Server) handleVisualGet(ctx context.Context, req protocol.Request) (any, error) {
	p, err := decodeParams[protocol.VisualGetParams](req.Params)
	if err != nil {
		return nil, err
	}
	id := strings.TrimSpace(p.ID)
	if id == "" {
		return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "id is required", false)
	}

	rec, err := s.store.GetVisualArtifact(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		p.ID = id
		return s.remoteVisualGet(ctx, p)
	}
	if err != nil {
		return nil, err
	}

	res := protocol.VisualGetResult{
		Artifact: s.visualRecordToProtocol(*rec),
	}
	if p.IncludeContent {
		data, err := s.readVisualBlob(rec.StoragePath)
		if err != nil {
			return nil, err
		}
		res.ContentBase64 = base64.StdEncoding.EncodeToString(data)
	}
	return res, nil
}

func (s *Server) handleVisualList(ctx context.Context, req protocol.Request) (any, error) {
	p, err := decodeParams[protocol.VisualListParams](req.Params)
	if err != nil {
		return nil, err
	}
	threadID := strings.TrimSpace(p.ThreadID)
	if threadID == "" {
		return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "threadId is required", false)
	}

	if hostID := s.visualThreadHost(ctx, threadID); hostID != "" {
		return s.remoteVisualList(ctx, hostID, threadID)
	}

	recs, err := s.store.ListVisualArtifacts(ctx, threadID)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.VisualArtifact, 0, len(recs))
	for _, rec := range recs {
		out = append(out, s.visualRecordToProtocol(rec))
	}
	// The thread may have been on a machine that no longer exists.
	out, err = s.withCopiedVisuals(ctx, threadID, out)
	return protocol.VisualListResult{Visuals: out}, err
}

func (s *Server) handleVisualUpdateState(ctx context.Context, req protocol.Request) (any, error) {
	p, err := decodeParams[protocol.VisualUpdateStateParams](req.Params)
	if err != nil {
		return nil, err
	}
	id := strings.TrimSpace(p.ID)
	if id == "" {
		return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "id is required", false)
	}

	rec, err := s.store.GetVisualArtifact(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		p.ID = id
		return s.remoteVisualUpdateState(ctx, p)
	}
	if err != nil {
		return nil, err
	}

	updatedAt, err := s.store.UpdateVisualUIState(ctx, id, p.UIStateJSON)
	if err != nil {
		return nil, err
	}

	s.engine.EmitHint(ctx, protocol.TableVisualArtifacts, protocol.HintUpdate, id, protocol.HintScopes{
		ThreadID: rec.ThreadID,
	})
	return protocol.VisualUpdateStateResult{
		OK:        true,
		UpdatedAt: updatedAt,
	}, nil
}

func (s *Server) handleVisualDownload(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	who, ok := s.authenticateBearer(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if who.scope != protocol.ScopeFull {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		http.Error(w, "missing visual id", http.StatusBadRequest)
		return
	}

	var (
		hasVersion bool
		reqVer     int
	)
	if r.URL.Query().Has("v") {
		parsed, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("v")))
		if err != nil || parsed <= 0 {
			http.Error(w, "invalid visual version", http.StatusBadRequest)
			return
		}
		hasVersion = true
		reqVer = parsed
	}

	rec, err := s.store.GetVisualArtifact(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.serveRemoteVisual(w, r, id, reqVer)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if hasVersion && reqVer != rec.Version {
		http.Error(w, "visual version not found", http.StatusNotFound)
		return
	}

	data, err := s.readVisualBlob(rec.StoragePath)
	if err != nil {
		switch {
		case errors.Is(err, os.ErrNotExist):
			http.Error(w, "visual blob not found", http.StatusNotFound)
		case errors.Is(err, workspace.ErrPathEscape):
			http.Error(w, "forbidden visual path", http.StatusForbidden)
		default:
			http.Error(w, "read visual blob: "+err.Error(), http.StatusInternalServerError)
		}
		return
	}

	writeVisual(w, rec.Kind, strings.TrimSpace(rec.ContentType), rec.SHA256, hasVersion, data)
}

// writeVisual answers a download with a visual's content, sandboxed for its kind.
func writeVisual(w http.ResponseWriter, kind protocol.VisualKind, ct, digest string, hasVersion bool, data []byte) {
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if hasVersion {
		w.Header().Set("Cache-Control", "private, max-age=3600, immutable")
	} else {
		w.Header().Set("Cache-Control", "private, no-cache")
		if digest != "" {
			w.Header().Set("ETag", fmt.Sprintf("\"%s\"", digest))
		}
	}
	if kind == protocol.VisualKindHTML {
		w.Header().Set("Content-Security-Policy", visual.CSPHeader(false))
	} else {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
}

func (s *Server) visualsRootDir() string {
	return filepath.Join(s.cfg.DataDir, "visuals")
}

func (s *Server) cleanupThreadVisualFiles(threadID string) {
	safeThreadID := sanitizeVisualSegment(threadID)
	if s.cfg.DataDir == "" || safeThreadID == "" {
		return
	}
	_ = os.RemoveAll(filepath.Join(s.visualsRootDir(), safeThreadID))
}

func (s *Server) visualRecordToProtocol(rec store.VisualRecord) protocol.VisualArtifact {
	art := rec.ToProtocol()
	art.APIURL = fmt.Sprintf("/api/visuals/%s?v=%d", url.PathEscape(art.ID), art.Version)
	if rec.StoragePath != "" {
		absPath, err := filepath.Abs(rec.StoragePath)
		if err != nil {
			absPath = rec.StoragePath
		}
		art.FileURL = "file://" + filepath.ToSlash(absPath)
	}
	return art
}

func (s *Server) readVisualBlob(storagePath string) ([]byte, error) {
	if strings.TrimSpace(storagePath) == "" {
		return nil, os.ErrNotExist
	}
	baseDir, err := filepath.Abs(s.visualsRootDir())
	if err != nil {
		return nil, err
	}
	realBase, err := filepath.EvalSymlinks(baseDir)
	if err != nil {
		realBase = filepath.Clean(baseDir)
	}

	realTarget, err := filepath.EvalSymlinks(storagePath)
	if err != nil {
		return nil, err
	}
	realTarget = filepath.Clean(realTarget)

	rel, err := filepath.Rel(realBase, realTarget)
	if err != nil || rel == "." || rel == ".." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("%w: visual path %q escapes visuals root", workspace.ErrPathEscape, storagePath)
	}

	f, err := os.Open(realTarget)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: visual path is not a regular file", workspace.ErrPathEscape)
	}
	const maxRead = visual.MaxImageBytes + 1
	data, err := io.ReadAll(io.LimitReader(f, maxRead))
	if err != nil {
		return nil, err
	}
	if len(data) > visual.MaxImageBytes {
		return nil, fmt.Errorf("visual blob exceeds maximum readable size")
	}
	return data, nil
}

func writeVisualFileAtomic(targetPath string, data []byte) error {
	dir := filepath.Dir(targetPath)
	tmp, err := os.CreateTemp(dir, ".vis-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, targetPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func validateVisualUIStateParam(raw string) error {
	if len(raw) > visual.MaxUIStateBytes {
		return fmt.Errorf("uiStateJson exceeds limit of %d bytes", visual.MaxUIStateBytes)
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil || obj == nil {
		return fmt.Errorf("uiStateJson must be a valid JSON object")
	}
	return nil
}

func isSafeVisualID(id string) bool {
	if len(id) == 0 || len(id) > maxVisualIDLen {
		return false
	}
	for _, r := range id {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func sanitizeVisualSegment(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	for _, r := range trimmed {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return strings.Trim(b.String(), "_")
}

func generateVisualID(kind protocol.VisualKind, title string) string {
	slug := slugifyVisualTitle(title, 32)
	var buf [4]byte
	if _, err := cryptorand.Read(buf[:]); err != nil {
		return fmt.Sprintf("vis_%s_%s_00000000", kind, slug)
	}
	return fmt.Sprintf("vis_%s_%s_%s", kind, slug, hex.EncodeToString(buf[:]))
}

func slugifyVisualTitle(title string, maxLen int) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(title)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if r <= unicode.MaxASCII {
				b.WriteRune(r)
				prevDash = false
			}
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
		if maxLen > 0 && b.Len() >= maxLen {
			break
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		return "visual"
	}
	return slug
}
