package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

const artifactColumns = `id,thread_id,project_id,kind,file_name,content_type,size_bytes,duration_seconds,
	sha256,storage_path,source_path,pr_number,pr_url,public_url,status,error,created_at,updated_at`

func scanArtifact(row []any) protocol.ThreadArtifact {
	a := protocol.ThreadArtifact{
		ID: asString(row[0]), ThreadID: asString(row[1]), ProjectID: asString(row[2]),
		Kind: protocol.ArtifactKind(asString(row[3])), FileName: asString(row[4]), ContentType: asString(row[5]),
		SizeBytes: asInt64(row[6]), DurationSeconds: asFloat64(row[7]), SHA256: asString(row[8]),
		SourcePath: asString(row[10]), PRNumber: asInt(row[11]), PRURL: asString(row[12]),
		PublicURL: asString(row[13]), Status: protocol.ArtifactStatus(asString(row[14])), Error: asString(row[15]),
		CreatedAt: asTime(row[16]), UpdatedAt: asTime(row[17]),
	}
	a.APIURL = "/api/artifacts/" + url.PathEscape(a.ThreadID) + "/" + a.SHA256
	return a
}

func (s *Store) GetThreadArtifact(ctx context.Context, id string) (protocol.ThreadArtifact, error) {
	return s.findArtifact(ctx, "id = ?", id)
}

func (s *Store) findArtifact(ctx context.Context, where string, args ...any) (protocol.ThreadArtifact, error) {
	rows, err := s.readQuery(ctx, "SELECT "+artifactColumns+" FROM thread_artifacts WHERE "+where, args...)
	if err != nil {
		return protocol.ThreadArtifact{}, err
	}
	if len(rows.Values) == 0 {
		return protocol.ThreadArtifact{}, ErrNotFound
	}
	return scanArtifact(rows.Values[0]), nil
}

func (s *Store) ListThreadArtifacts(ctx context.Context, p protocol.ArtifactListParams) ([]protocol.ThreadArtifact, error) {
	if p.PRNumber < 0 || (p.ThreadID == "" && p.PRURL == "" && (p.ProjectID == "" || p.PRNumber == 0)) {
		return nil, fmt.Errorf("%w: threadId, prUrl, or projectId and prNumber required", ErrInvalidInput)
	}
	q := "SELECT " + artifactColumns + " FROM thread_artifacts WHERE 1"
	var args []any
	if p.ThreadID != "" {
		q += " AND thread_id=?"
		args = append(args, p.ThreadID)
	}
	if p.ProjectID != "" {
		q += " AND project_id=?"
		args = append(args, p.ProjectID)
	}
	if p.PRNumber > 0 {
		q += " AND pr_number=?"
		args = append(args, p.PRNumber)
	}
	// A project may have several repositories with the same PR number.
	// Require an exact canonical PR URL match when supplied so number-only
	// attachments cannot bleed into another repository's PR description.
	if p.PRURL != "" {
		q += " AND pr_url=?"
		args = append(args, p.PRURL)
	}
	if p.Kind != "" {
		if p.Kind != protocol.ArtifactScreenshot && p.Kind != protocol.ArtifactRecording && p.Kind != protocol.ArtifactFile {
			return nil, ErrInvalidInput
		}
		q += " AND kind=?"
		args = append(args, string(p.Kind))
	}
	rows, err := s.readQuery(ctx, q+" ORDER BY created_at DESC,id", args...)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.ThreadArtifact, 0, len(rows.Values))
	for _, row := range rows.Values {
		out = append(out, scanArtifact(row))
	}
	return out, nil
}

// Blob names are derived from trusted metadata, never from an HTTP path or
// an absolute storage_path copied from another daemon.
func artifactBlobName(a protocol.ThreadArtifact) string {
	return a.SHA256 + strings.ToLower(filepath.Ext(a.FileName))
}

func (s *Store) OpenThreadArtifact(ctx context.Context, threadID, digest string) (protocol.ThreadArtifact, *os.File, error) {
	a, err := s.findArtifact(ctx, "thread_id=? AND sha256=?", threadID, digest)
	if err != nil {
		return a, nil, err
	}
	root, err := os.OpenRoot(s.dataDir)
	if err != nil {
		return a, nil, err
	}
	defer root.Close()
	dir, err := root.OpenRoot(filepath.Join("artifacts", artifactSegment(threadID)))
	if err != nil {
		return a, nil, err
	}
	defer dir.Close()
	name := artifactBlobName(a)
	info, err := dir.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() != a.SizeBytes {
		return a, nil, ErrNotFound
	}
	f, err := dir.Open(name)
	return a, f, err
}

// SaveThreadArtifact snapshots an explicit workspace path or base64 payload.
// A subsequent explicit save may associate an uploaded URL with a scan.
func (s *Store) SaveThreadArtifact(ctx context.Context, th protocol.Thread, p protocol.ArtifactSaveParams) (protocol.ThreadArtifact, protocol.HintOp, error) {
	a, data, err := explicitArtifact(th.WorktreePath, s.dataDir, p)
	if err != nil {
		return a, "", err
	}
	return s.persistArtifact(ctx, th, a, data, false)
}

func (s *Store) persistArtifact(ctx context.Context, th protocol.Thread, a protocol.ThreadArtifact, data []byte, automatic bool) (protocol.ThreadArtifact, protocol.HintOp, error) {
	if err := validateArtifact(&a, data); err != nil {
		return a, "", err
	}
	a.ThreadID, a.ProjectID = th.ID, th.ProjectID
	// Serialize blob writes with deletion, without blocking the DB writer on
	// large recordings. Validation and hashing happen outside the lock.
	s.artifactMu.Lock()
	defer s.artifactMu.Unlock()
	existing, err := s.findArtifact(ctx, "thread_id=? AND sha256=?", th.ID, a.SHA256)
	if err == nil {
		if (a.PublicURL == "" || a.PublicURL == existing.PublicURL) && (a.DurationSeconds == 0 || a.DurationSeconds == existing.DurationSeconds) {
			return existing, "", nil
		}
		if a.PublicURL != "" {
			existing.PublicURL = a.PublicURL
			existing.Status = protocol.ArtifactUploaded
		}
		if a.DurationSeconds != 0 {
			existing.DurationSeconds = a.DurationSeconds
		}
		_, err = s.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE thread_artifacts SET public_url=?,status=?,duration_seconds=?,updated_at=? WHERE id=?`,
			Args: []any{existing.PublicURL, string(existing.Status), existing.DurationSeconds, timeToInt64(nowUTC()), existing.ID}}})
		if err != nil {
			return a, "", err
		}
		saved, err := s.GetThreadArtifact(ctx, existing.ID)
		return saved, protocol.HintUpdate, err
	}
	if !errors.Is(err, ErrNotFound) {
		return a, "", err
	}
	if automatic {
		rows, err := s.readQuery(ctx, "SELECT 1 FROM dismissed_artifacts WHERE thread_id=? AND sha256=?", th.ID, a.SHA256)
		if err != nil || len(rows.Values) > 0 {
			return a, "", err
		}
	}
	dir, err := openArtifactDir(s.dataDir, "artifacts", artifactSegment(th.ID))
	if err != nil {
		return a, "", err
	}
	defer dir.Close()
	name := artifactBlobName(a)
	if err := writeArtifactAtomic(dir, name, data); err != nil {
		return a, "", err
	}
	if a.Kind == protocol.ArtifactRecording && a.DurationSeconds == 0 {
		a.DurationSeconds = recordingDuration(data, a.ContentType)
	}
	a.ID = "art_" + uuid.NewString()
	a.Status = protocol.ArtifactReady
	if a.PublicURL != "" {
		a.Status = protocol.ArtifactUploaded
	}
	now := timeToInt64(nowUTC())
	_, err = s.WriteTx(ctx, []sqlite.Statement{
		{SQL: "INSERT INTO thread_artifacts (" + artifactColumns + ") VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)",
			Args: []any{a.ID, th.ID, th.ProjectID, string(a.Kind), a.FileName, a.ContentType, a.SizeBytes, a.DurationSeconds,
				a.SHA256, filepath.Join(dir.Name(), name), a.SourcePath, 0, "", a.PublicURL, string(a.Status), "", now, now}},
		{SQL: "DELETE FROM dismissed_artifacts WHERE thread_id=? AND sha256=?", Args: []any{th.ID, a.SHA256}},
	})
	if err != nil {
		_ = dir.Remove(name)
		return a, "", err
	}
	saved, err := s.GetThreadArtifact(ctx, a.ID)
	return saved, protocol.HintInsert, err
}

// ScanThreadArtifacts returns just the new captures. An incomplete recording
// or malformed image does not prevent the rest of a directory from importing.
func (s *Store) ScanThreadArtifacts(ctx context.Context, th protocol.Thread) (protocol.ArtifactListResult, error) {
	var res protocol.ArtifactListResult
	dir, err := OpenWorkspaceArtifacts(th.WorktreePath, th.ID)
	if err != nil {
		return res, err
	}
	defer dir.Close()
	err = fs.WalkDir(dir.FS(), ".", func(path string, d fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		kind, limit := artifactType(path)
		if kind == protocol.ArtifactFile {
			return nil
		}
		data, err := readArtifactFile(dir, filepath.FromSlash(path), limit)
		if err == nil {
			a := protocol.ThreadArtifact{FileName: d.Name(), SourcePath: filepath.ToSlash(filepath.Join(ArtifactDirectory(th.ID), path))}
			saved, op, saveErr := s.persistArtifact(ctx, th, a, data, true)
			if saveErr == nil {
				if op != "" {
					res.Artifacts = append(res.Artifacts, saved)
				}
				return nil
			}
			if !errors.Is(saveErr, ErrInvalidInput) {
				return saveErr
			}
			err = saveErr
		}
		res.Skipped = append(res.Skipped, fmt.Sprintf("%s: %v", path, err))
		return nil
	})
	return res, err
}

func (s *Store) DeleteThreadArtifact(ctx context.Context, id string) (protocol.ThreadArtifact, error) {
	s.artifactMu.Lock()
	defer s.artifactMu.Unlock()
	a, err := s.GetThreadArtifact(ctx, id)
	if err != nil {
		return a, err
	}
	_, err = s.WriteTx(ctx, []sqlite.Statement{
		{SQL: "INSERT OR IGNORE INTO dismissed_artifacts(thread_id,sha256) VALUES (?,?)", Args: []any{a.ThreadID, a.SHA256}},
		{SQL: "DELETE FROM thread_artifacts WHERE id=?", Args: []any{id}},
	})
	if err != nil {
		return a, err
	}
	// The unique (thread_id, sha256) index gives this blob a single owner.
	root, err := os.OpenRoot(s.dataDir)
	if err != nil {
		return a, err
	}
	defer root.Close()
	err = root.Remove(filepath.Join("artifacts", artifactSegment(a.ThreadID), artifactBlobName(a)))
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	return a, err
}

func (s *Store) DeleteThreadArtifactBlobs(threadID string) error {
	if threadID == "" {
		return ErrInvalidInput
	}
	s.artifactMu.Lock()
	defer s.artifactMu.Unlock()
	root, err := os.OpenRoot(s.dataDir)
	if err != nil {
		return err
	}
	defer root.Close()
	return root.RemoveAll(filepath.Join("artifacts", artifactSegment(threadID)))
}

// AttachThreadArtifacts validates every requested ID before changing any links.
func (s *Store) AttachThreadArtifacts(ctx context.Context, p protocol.ArtifactAttachPRParams) ([]protocol.ThreadArtifact, error) {
	if p.ThreadID == "" || p.PRNumber <= 0 {
		return nil, ErrInvalidInput
	}
	s.artifactMu.Lock()
	defer s.artifactMu.Unlock()
	all, err := s.ListThreadArtifacts(ctx, protocol.ArtifactListParams{ThreadID: p.ThreadID})
	if err != nil {
		return nil, err
	}
	want := make(map[string]bool)
	for _, id := range p.ArtifactIDs {
		want[id] = true
	}
	var stmts []sqlite.Statement
	now := timeToInt64(nowUTC())
	for _, a := range all {
		if len(p.ArtifactIDs) > 0 && !want[a.ID] {
			continue
		}
		delete(want, a.ID)
		prURL := p.PRURL
		if prURL == "" && a.PRNumber == p.PRNumber {
			prURL = a.PRURL
		}
		if a.PRNumber == p.PRNumber && a.PRURL == prURL {
			continue
		}
		stmts = append(stmts, sqlite.Statement{SQL: "UPDATE thread_artifacts SET pr_number=?,pr_url=?,updated_at=? WHERE id=?",
			Args: []any{p.PRNumber, prURL, now, a.ID}})
	}
	if len(want) > 0 {
		return nil, ErrNotFound
	}
	if len(stmts) > 0 {
		if _, err := s.WriteTx(ctx, stmts); err != nil {
			return nil, err
		}
	}
	return s.ListThreadArtifacts(ctx, protocol.ArtifactListParams{ThreadID: p.ThreadID, PRNumber: p.PRNumber, PRURL: p.PRURL})
}
