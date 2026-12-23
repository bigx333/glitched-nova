package store

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"strings"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

type driveSnapshotEntry struct {
	Path      string `json:"path"`
	IsDir     bool   `json:"isDir"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256,omitempty"`
	MimeType  string `json:"mimeType,omitempty"`
	Content64 string `json:"content64,omitempty"`
}

// --- Drive Volumes ---

// ListDriveVolumes lists local versioned drive volumes optionally filtered by scope/scopeId.
func (s *Store) ListDriveVolumes(ctx context.Context, p protocol.DriveVolumeListParams) ([]protocol.DriveVolume, error) {
	var where []string
	var args []any
	if p.Scope != "" {
		where = append(where, "scope = ?")
		args = append(args, string(p.Scope))
	}
	if p.ScopeID != "" {
		where = append(where, "scope_id = ?")
		args = append(args, p.ScopeID)
	}
	query := `SELECT id, scope, scope_id, name, current_version, file_count, total_bytes, created_at, updated_at FROM drive_volumes`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY updated_at DESC, name ASC"

	rows, err := s.readQuery(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.DriveVolume, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, scanDriveVolume(r))
	}
	return out, nil
}

// GetDriveVolume returns a DriveVolume by ID.
func (s *Store) GetDriveVolume(ctx context.Context, id string) (protocol.DriveVolume, error) {
	rows, err := s.readQuery(ctx, `SELECT id, scope, scope_id, name, current_version, file_count, total_bytes, created_at, updated_at
		FROM drive_volumes WHERE id = ?`, id)
	if err != nil {
		return protocol.DriveVolume{}, err
	}
	if len(rows.Values) == 0 {
		return protocol.DriveVolume{}, ErrNotFound
	}
	return scanDriveVolume(rows.Values[0]), nil
}

// CreateDriveVolume creates a new local versioned drive volume.
func (s *Store) CreateDriveVolume(ctx context.Context, p protocol.DriveVolumeCreateParams) (protocol.DriveVolume, error) {
	name := strings.TrimSpace(p.Name)
	if p.Scope == "" || name == "" {
		return protocol.DriveVolume{}, fmt.Errorf("%w: drive volume scope and name are required", ErrInvalidInput)
	}
	now := nowUTC()
	nowNS := timeToInt64(now)
	vol := protocol.DriveVolume{
		ID:        "vol_" + uuid.NewString(),
		Scope:     p.Scope,
		ScopeID:   p.ScopeID,
		Name:      name,
		CreatedAt: now,
		UpdatedAt: now,
	}
	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL: `INSERT INTO drive_volumes (id, scope, scope_id, name, current_version, file_count, total_bytes, created_at, updated_at)
			      VALUES (?, ?, ?, ?, 0, 0, 0, ?, ?)`,
			Args: []any{vol.ID, string(vol.Scope), vol.ScopeID, vol.Name, nowNS, nowNS},
		},
	})
	return vol, err
}

// DeleteDriveVolume removes a drive volume and all entries/versions.
func (s *Store) DeleteDriveVolume(ctx context.Context, id string) error {
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `DELETE FROM drive_volumes WHERE id = ?`, Args: []any{id}},
	})
	if err != nil {
		return err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return ErrNotFound
	}
	return nil
}

// --- Drive Entries & Versions ---

func normalizeDrivePath(raw string) (string, error) {
	cleaned := strings.TrimSpace(raw)
	cleaned = strings.TrimPrefix(cleaned, "/")
	if strings.ContainsRune(cleaned, 0) || strings.Contains("/"+cleaned+"/", "/../") {
		return "", fmt.Errorf("%w: invalid drive path %q", ErrInvalidInput, raw)
	}
	cleaned = path.Clean(cleaned)
	if cleaned == "." || cleaned == "" || strings.HasPrefix(cleaned, "..") {
		return "", fmt.Errorf("%w: invalid drive path %q", ErrInvalidInput, raw)
	}
	return cleaned, nil
}

// ListDriveEntries lists files/directories in a volume matching an optional path prefix.
func (s *Store) ListDriveEntries(ctx context.Context, p protocol.DriveTreeParams) ([]protocol.DriveEntry, error) {
	if p.VolumeID == "" {
		return nil, fmt.Errorf("%w: volumeId is required", ErrInvalidInput)
	}
	var rows sqlite.Rows
	var err error
	prefix := strings.TrimPrefix(strings.TrimSpace(p.Prefix), "/")
	if prefix != "" {
		like := escapeLike(prefix)
		// Match exact prefix or children under prefix/
		like = strings.TrimPrefix(like, "%")
		rows, err = s.readQuery(ctx, `SELECT volume_id, path, is_dir, size, sha256, mime_type, updated_at
			FROM drive_entries WHERE volume_id = ? AND path LIKE ? ESCAPE '\' ORDER BY path ASC`, p.VolumeID, like)
	} else {
		rows, err = s.readQuery(ctx, `SELECT volume_id, path, is_dir, size, sha256, mime_type, updated_at
			FROM drive_entries WHERE volume_id = ? ORDER BY path ASC`, p.VolumeID)
	}
	if err != nil {
		return nil, err
	}
	out := make([]protocol.DriveEntry, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, protocol.DriveEntry{
			VolumeID:  asString(r[0]),
			Path:      asString(r[1]),
			IsDir:     asBool(r[2]),
			Size:      asInt64(r[3]),
			SHA256:    asString(r[4]),
			MimeType:  asString(r[5]),
			UpdatedAt: asTime(r[6]),
		})
	}
	return out, nil
}

// PutDriveEntry writes a file or directory into a DriveVolume and commits a new
// immutable DriveVersion snapshot atomically.
func (s *Store) PutDriveEntry(ctx context.Context, volumeID, rawPath string, content []byte, mimeType, message string, isDir bool) (protocol.DriveVersion, error) {
	return s.PutDriveEntryIf(ctx, volumeID, rawPath, content, mimeType, message, isDir, nil)
}

func (s *Store) PutDriveEntryIf(ctx context.Context, volumeID, rawPath string, content []byte, mimeType, message string, isDir bool, condition *DriveCondition) (protocol.DriveVersion, error) {
	normPath, err := normalizeDrivePath(rawPath)
	if err != nil {
		return protocol.DriveVersion{}, err
	}
	now := nowUTC()
	nowNS := timeToInt64(now)

	var sumHex string
	var size int64
	if !isDir {
		sum := sha256.Sum256(content)
		sumHex = hex.EncodeToString(sum[:])
		size = int64(len(content))
	}

	var ver protocol.DriveVersion
	err = s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		volRows, err := writer.Query(ctx, `SELECT current_version FROM drive_volumes WHERE id = ?`, volumeID)
		if err != nil {
			return err
		}
		if len(volRows.Values) == 0 {
			return ErrNotFound
		}
		if err := condition.checkEntry(ctx, writer, volumeID, normPath, size); err != nil {
			return err
		}
		nextVer := asInt(volRows.Values[0][0]) + 1

		// Build full snapshot including existing entries + new/updated entry.
		existing, err := loadDriveSnapshotConn(ctx, writer, volumeID)
		if err != nil {
			return err
		}
		updated := make([]driveSnapshotEntry, 0, len(existing)+1)
		replaced := false
		newEntry := driveSnapshotEntry{
			Path:      normPath,
			IsDir:     isDir,
			Size:      size,
			SHA256:    sumHex,
			MimeType:  mimeType,
			Content64: base64.StdEncoding.EncodeToString(content),
		}
		for _, e := range existing {
			if e.Path == normPath {
				updated = append(updated, newEntry)
				replaced = true
			} else {
				updated = append(updated, e)
			}
		}
		if !replaced {
			updated = append(updated, newEntry)
		}

		fileCount, totalBytes := countDriveSnapshot(updated)
		snapRaw, err := json.Marshal(updated)
		if err != nil {
			return err
		}

		ver = protocol.DriveVersion{
			ID:        "dver_" + uuid.NewString(),
			VolumeID:  volumeID,
			Version:   nextVer,
			Message:   message,
			FileCount: fileCount,
			CreatedAt: now,
		}

		_, err = writer.Transaction(ctx, []sqlite.Statement{
			{
				SQL: `INSERT INTO drive_entries (volume_id, path, is_dir, size, sha256, mime_type, content, updated_at)
				      VALUES (?, ?, ?, ?, ?, ?, ?, ?)
				      ON CONFLICT(volume_id, path) DO UPDATE SET
				        is_dir = excluded.is_dir,
				        size = excluded.size,
				        sha256 = excluded.sha256,
				        mime_type = excluded.mime_type,
				        content = excluded.content,
				        updated_at = excluded.updated_at`,
				Args: []any{volumeID, normPath, boolToInt(isDir), size, sumHex, mimeType, content, nowNS},
			},
			{
				SQL: `INSERT INTO drive_versions (id, volume_id, version, message, file_count, snapshot_json, created_at)
				      VALUES (?, ?, ?, ?, ?, ?, ?)`,
				Args: []any{ver.ID, volumeID, ver.Version, ver.Message, ver.FileCount, string(snapRaw), nowNS},
			},
			{
				SQL:  `UPDATE drive_volumes SET current_version = ?, file_count = ?, total_bytes = ?, updated_at = ? WHERE id = ?`,
				Args: []any{ver.Version, fileCount, totalBytes, nowNS, volumeID},
			},
		})
		return err
	})
	return ver, err
}

// ReadDriveContent reads file bytes and metadata from a volume (version == 0 reads latest).
func (s *Store) ReadDriveContent(ctx context.Context, volumeID, rawPath string, version int) ([]byte, protocol.DriveEntry, error) {
	normPath, err := normalizeDrivePath(rawPath)
	if err != nil {
		return nil, protocol.DriveEntry{}, err
	}

	if version <= 0 {
		rows, err := s.readQuery(ctx, `SELECT volume_id, path, is_dir, size, sha256, mime_type, content, updated_at
			FROM drive_entries WHERE volume_id = ? AND path = ?`, volumeID, normPath)
		if err != nil {
			return nil, protocol.DriveEntry{}, err
		}
		if len(rows.Values) == 0 {
			return nil, protocol.DriveEntry{}, ErrNotFound
		}
		r := rows.Values[0]
		entry := protocol.DriveEntry{
			VolumeID:  asString(r[0]),
			Path:      asString(r[1]),
			IsDir:     asBool(r[2]),
			Size:      asInt64(r[3]),
			SHA256:    asString(r[4]),
			MimeType:  asString(r[5]),
			UpdatedAt: asTime(r[7]),
		}
		return asBytes(r[6]), entry, nil
	}

	rows, err := s.readQuery(ctx, `SELECT snapshot_json, created_at FROM drive_versions WHERE volume_id = ? AND version = ?`, volumeID, version)
	if err != nil {
		return nil, protocol.DriveEntry{}, err
	}
	if len(rows.Values) == 0 {
		return nil, protocol.DriveEntry{}, ErrNotFound
	}
	var snap []driveSnapshotEntry
	if err := json.Unmarshal([]byte(asString(rows.Values[0][0])), &snap); err != nil {
		return nil, protocol.DriveEntry{}, err
	}
	createdAt := asTime(rows.Values[0][1])
	for _, e := range snap {
		if e.Path == normPath {
			data, err := base64.StdEncoding.DecodeString(e.Content64)
			if err != nil {
				return nil, protocol.DriveEntry{}, err
			}
			return data, protocol.DriveEntry{
				VolumeID:  volumeID,
				Path:      e.Path,
				IsDir:     e.IsDir,
				Size:      e.Size,
				SHA256:    e.SHA256,
				MimeType:  e.MimeType,
				UpdatedAt: createdAt,
			}, nil
		}
	}
	return nil, protocol.DriveEntry{}, ErrNotFound
}

// DeleteDriveEntry deletes a path from a volume and records a new version snapshot.
func (s *Store) DeleteDriveEntry(ctx context.Context, volumeID, rawPath, message string) (protocol.DriveVersion, error) {
	return s.DeleteDriveEntryIf(ctx, volumeID, rawPath, message, nil)
}

func (s *Store) DeleteDriveEntryIf(ctx context.Context, volumeID, rawPath, message string, condition *DriveCondition) (protocol.DriveVersion, error) {
	normPath, err := normalizeDrivePath(rawPath)
	if err != nil {
		return protocol.DriveVersion{}, err
	}
	now := nowUTC()
	nowNS := timeToInt64(now)

	var ver protocol.DriveVersion
	err = s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		volRows, err := writer.Query(ctx, `SELECT current_version FROM drive_volumes WHERE id = ?`, volumeID)
		if err != nil {
			return err
		}
		if len(volRows.Values) == 0 {
			return ErrNotFound
		}
		nextVer := asInt(volRows.Values[0][0]) + 1

		existing, err := loadDriveSnapshotConn(ctx, writer, volumeID)
		if err != nil {
			return err
		}
		remaining := make([]driveSnapshotEntry, 0, len(existing))
		found := false
		for _, e := range existing {
			if e.Path == normPath {
				found = true
				continue
			}
			remaining = append(remaining, e)
		}
		if !found {
			return ErrNotFound
		}
		if err := condition.checkEntry(ctx, writer, volumeID, normPath, 0); err != nil {
			return err
		}

		fileCount, totalBytes := countDriveSnapshot(remaining)
		snapRaw, err := json.Marshal(remaining)
		if err != nil {
			return err
		}
		ver = protocol.DriveVersion{
			ID:        "dver_" + uuid.NewString(),
			VolumeID:  volumeID,
			Version:   nextVer,
			Message:   message,
			FileCount: fileCount,
			CreatedAt: now,
		}
		_, err = writer.Transaction(ctx, []sqlite.Statement{
			{SQL: `DELETE FROM drive_entries WHERE volume_id = ? AND path = ?`, Args: []any{volumeID, normPath}},
			{
				SQL:  `INSERT INTO drive_versions (id, volume_id, version, message, file_count, snapshot_json, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
				Args: []any{ver.ID, volumeID, ver.Version, ver.Message, ver.FileCount, string(snapRaw), nowNS},
			},
			{
				SQL:  `UPDATE drive_volumes SET current_version = ?, file_count = ?, total_bytes = ?, updated_at = ? WHERE id = ?`,
				Args: []any{ver.Version, fileCount, totalBytes, nowNS, volumeID},
			},
		})
		return err
	})
	return ver, err
}

// ListDriveVersions lists point-in-time snapshots of a volume ordered newest first.
func (s *Store) ListDriveVersions(ctx context.Context, volumeID string) ([]protocol.DriveVersion, error) {
	rows, err := s.readQuery(ctx, `SELECT id, volume_id, version, message, file_count, created_at
		FROM drive_versions WHERE volume_id = ? ORDER BY version DESC`, volumeID)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.DriveVersion, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, protocol.DriveVersion{
			ID:        asString(r[0]),
			VolumeID:  asString(r[1]),
			Version:   asInt(r[2]),
			Message:   asString(r[3]),
			FileCount: asInt(r[4]),
			CreatedAt: asTime(r[5]),
		})
	}
	return out, nil
}

// RestoreDriveVersion restores a volume's live drive_entries to a historical
// version snapshot and commits a new version recording the restore.
func (s *Store) RestoreDriveVersion(ctx context.Context, volumeID string, version int) (protocol.DriveVolume, error) {
	now := nowUTC()
	nowNS := timeToInt64(now)

	err := s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		volRows, err := writer.Query(ctx, `SELECT current_version FROM drive_volumes WHERE id = ?`, volumeID)
		if err != nil {
			return err
		}
		if len(volRows.Values) == 0 {
			return ErrNotFound
		}
		nextVer := asInt(volRows.Values[0][0]) + 1

		// As with manifest-backed volumes, version zero is the empty tree.
		snapJSON := "[]"
		if version != 0 {
			verRows, err := writer.Query(ctx, `SELECT snapshot_json FROM drive_versions WHERE volume_id = ? AND version = ?`, volumeID, version)
			if err != nil {
				return err
			}
			if len(verRows.Values) == 0 {
				return ErrNotFound
			}
			snapJSON = asString(verRows.Values[0][0])
		}
		var snap []driveSnapshotEntry
		if err := json.Unmarshal([]byte(snapJSON), &snap); err != nil {
			return err
		}
		fileCount, totalBytes := countDriveSnapshot(snap)

		stmts := []sqlite.Statement{
			{SQL: `DELETE FROM drive_entries WHERE volume_id = ?`, Args: []any{volumeID}},
		}
		for _, e := range snap {
			data, err := base64.StdEncoding.DecodeString(e.Content64)
			if err != nil {
				return err
			}
			stmts = append(stmts, sqlite.Statement{
				SQL: `INSERT INTO drive_entries (volume_id, path, is_dir, size, sha256, mime_type, content, updated_at)
				      VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
				Args: []any{volumeID, e.Path, boolToInt(e.IsDir), e.Size, e.SHA256, e.MimeType, data, nowNS},
			})
		}
		stmts = append(stmts,
			sqlite.Statement{
				SQL:  `INSERT INTO drive_versions (id, volume_id, version, message, file_count, snapshot_json, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
				Args: []any{"dver_" + uuid.NewString(), volumeID, nextVer, fmt.Sprintf("Restored version %d", version), fileCount, snapJSON, nowNS},
			},
			sqlite.Statement{
				SQL:  `UPDATE drive_volumes SET current_version = ?, file_count = ?, total_bytes = ?, updated_at = ? WHERE id = ?`,
				Args: []any{nextVer, fileCount, totalBytes, nowNS, volumeID},
			},
		)

		_, err = writer.Transaction(ctx, stmts)
		return err
	})
	if err != nil {
		return protocol.DriveVolume{}, err
	}
	return s.GetDriveVolume(ctx, volumeID)
}

func loadDriveSnapshotConn(ctx context.Context, db *sqlite.DB, volumeID string) ([]driveSnapshotEntry, error) {
	rows, err := db.Query(ctx, `SELECT path, is_dir, size, sha256, mime_type, content
		FROM drive_entries WHERE volume_id = ? ORDER BY path ASC`, volumeID)
	if err != nil {
		return nil, err
	}
	out := make([]driveSnapshotEntry, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, driveSnapshotEntry{
			Path:      asString(r[0]),
			IsDir:     asBool(r[1]),
			Size:      asInt64(r[2]),
			SHA256:    asString(r[3]),
			MimeType:  asString(r[4]),
			Content64: base64.StdEncoding.EncodeToString(asBytes(r[5])),
		})
	}
	return out, nil
}

func countDriveSnapshot(entries []driveSnapshotEntry) (int, int64) {
	count := 0
	var total int64
	for _, e := range entries {
		if !e.IsDir {
			count++
			total += e.Size
		}
	}
	return count, total
}

func scanDriveVolume(r []any) protocol.DriveVolume {
	return protocol.DriveVolume{
		ID:             asString(r[0]),
		Scope:          protocol.DriveVolumeScope(asString(r[1])),
		ScopeID:        asString(r[2]),
		Name:           asString(r[3]),
		CurrentVersion: asInt(r[4]),
		FileCount:      asInt(r[5]),
		TotalBytes:     asInt64(r[6]),
		CreatedAt:      asTime(r[7]),
		UpdatedAt:      asTime(r[8]),
	}
}

// --- Attachments ---

// CreateAttachment persists metadata for a local uploaded attachment.
func (s *Store) CreateAttachment(ctx context.Context, att protocol.Attachment) (protocol.Attachment, error) {
	if strings.TrimSpace(att.Filename) == "" {
		return protocol.Attachment{}, fmt.Errorf("%w: attachment filename is required", ErrInvalidInput)
	}
	if att.ID == "" {
		att.ID = "att_" + uuid.NewString()
	}
	if att.CreatedAt.IsZero() {
		att.CreatedAt = nowUTC()
	}
	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL: `INSERT INTO attachments (id, thread_id, filename, mime_type, size, sha256, local_path, url, width, height, created_at)
			      VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			Args: []any{att.ID, att.ThreadID, att.Filename, att.MimeType, att.Size, att.SHA256, att.LocalPath, att.URL, att.Width, att.Height, timeToInt64(att.CreatedAt)},
		},
	})
	return att, err
}

// GetAttachment fetches an attachment by ID.
func (s *Store) GetAttachment(ctx context.Context, id string) (protocol.Attachment, error) {
	rows, err := s.readQuery(ctx, `SELECT id, thread_id, filename, mime_type, size, sha256, local_path, url, width, height, created_at
		FROM attachments WHERE id = ?`, id)
	if err != nil {
		return protocol.Attachment{}, err
	}
	if len(rows.Values) == 0 {
		return protocol.Attachment{}, ErrNotFound
	}
	return scanAttachment(rows.Values[0]), nil
}

// ListAttachments lists attachments associated with threadID.
func (s *Store) ListAttachments(ctx context.Context, threadID string) ([]protocol.Attachment, error) {
	rows, err := s.readQuery(ctx, `SELECT id, thread_id, filename, mime_type, size, sha256, local_path, url, width, height, created_at
		FROM attachments WHERE thread_id = ? ORDER BY created_at ASC`, threadID)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.Attachment, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, scanAttachment(r))
	}
	return out, nil
}

// DeleteAttachment removes an attachment record by ID.
func (s *Store) DeleteAttachment(ctx context.Context, id string) error {
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `DELETE FROM attachments WHERE id = ?`, Args: []any{id}},
	})
	if err != nil {
		return err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return ErrNotFound
	}
	return nil
}

func scanAttachment(r []any) protocol.Attachment {
	return protocol.Attachment{
		ID:        asString(r[0]),
		ThreadID:  asString(r[1]),
		Filename:  asString(r[2]),
		MimeType:  asString(r[3]),
		Size:      asInt64(r[4]),
		SHA256:    asString(r[5]),
		LocalPath: asString(r[6]),
		URL:       asString(r[7]),
		Width:     asInt(r[8]),
		Height:    asInt(r[9]),
		CreatedAt: asTime(r[10]),
	}
}

// --- Memory Topics ---

// ListMemoryTopics lists inspectable memory topics filtered by scope, project, query, and forgotten flag.
func (s *Store) ListMemoryTopics(ctx context.Context, p protocol.MemoryListParams) ([]protocol.MemoryTopic, error) {
	var where []string
	var args []any
	if p.Scope != "" {
		where = append(where, "scope = ?")
		args = append(args, string(p.Scope))
	}
	if p.ProjectID != "" {
		where = append(where, "project_id = ?")
		args = append(args, p.ProjectID)
	}
	if !p.IncludeForgotten {
		where = append(where, "forgotten = 0")
	}
	if q := strings.TrimSpace(p.Query); q != "" {
		like := escapeLike(q)
		where = append(where, `(title LIKE ? ESCAPE '\' OR description LIKE ? ESCAPE '\' OR body LIKE ? ESCAPE '\' OR file LIKE ? ESCAPE '\')`)
		args = append(args, like, like, like, like)
	}
	query := `SELECT id, scope, project_id, file, title, description, body, source_thread_id, forgotten, forgotten_at, created_at, updated_at FROM memory_topics`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY updated_at DESC, title ASC"

	rows, err := s.readQuery(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.MemoryTopic, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, scanMemoryTopic(r))
	}
	return out, nil
}

// GetMemoryTopic retrieves a memory topic by ID.
func (s *Store) GetMemoryTopic(ctx context.Context, id string) (protocol.MemoryTopic, error) {
	rows, err := s.readQuery(ctx, `SELECT id, scope, project_id, file, title, description, body, source_thread_id, forgotten, forgotten_at, created_at, updated_at
		FROM memory_topics WHERE id = ?`, id)
	if err != nil {
		return protocol.MemoryTopic{}, err
	}
	if len(rows.Values) == 0 {
		return protocol.MemoryTopic{}, ErrNotFound
	}
	return scanMemoryTopic(rows.Values[0]), nil
}

// SaveMemoryTopic creates or updates a memory topic.
func (s *Store) SaveMemoryTopic(ctx context.Context, p protocol.MemorySaveParams) (protocol.MemoryTopic, error) {
	if p.Scope == "" || strings.TrimSpace(p.Title) == "" {
		return protocol.MemoryTopic{}, fmt.Errorf("%w: memory scope and title are required", ErrInvalidInput)
	}
	now := nowUTC()
	nowNS := timeToInt64(now)
	id := p.ID
	if id == "" {
		id = "mem_" + uuid.NewString()
	}
	file := strings.TrimSpace(p.File)
	if file == "" {
		file = id + ".md"
	}

	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL: `INSERT INTO memory_topics
			      (id, scope, project_id, file, title, description, body, source_thread_id, forgotten, forgotten_at, created_at, updated_at)
			      VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, NULL, ?, ?)
			      ON CONFLICT(id) DO UPDATE SET
			        scope = excluded.scope,
			        project_id = excluded.project_id,
			        file = excluded.file,
			        title = excluded.title,
			        description = excluded.description,
			        body = excluded.body,
			        source_thread_id = excluded.source_thread_id,
			        updated_at = excluded.updated_at`,
			Args: []any{id, string(p.Scope), nullString(p.ProjectID), file, strings.TrimSpace(p.Title), p.Description, p.Body, p.SourceThreadID, nowNS, nowNS},
		},
	})
	if err != nil {
		return protocol.MemoryTopic{}, err
	}
	return s.GetMemoryTopic(ctx, id)
}

// ForgetMemoryTopic soft-forgets a memory topic.
func (s *Store) ForgetMemoryTopic(ctx context.Context, id string) (protocol.MemoryTopic, error) {
	nowNS := timeToInt64(nowUTC())
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `UPDATE memory_topics SET forgotten = 1, forgotten_at = ?, updated_at = ? WHERE id = ?`, Args: []any{nowNS, nowNS, id}},
	})
	if err != nil {
		return protocol.MemoryTopic{}, err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return protocol.MemoryTopic{}, ErrNotFound
	}
	return s.GetMemoryTopic(ctx, id)
}

// RestoreMemoryTopic un-forgets a memory topic.
func (s *Store) RestoreMemoryTopic(ctx context.Context, id string) (protocol.MemoryTopic, error) {
	nowNS := timeToInt64(nowUTC())
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `UPDATE memory_topics SET forgotten = 0, forgotten_at = NULL, updated_at = ? WHERE id = ?`, Args: []any{nowNS, id}},
	})
	if err != nil {
		return protocol.MemoryTopic{}, err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return protocol.MemoryTopic{}, ErrNotFound
	}
	return s.GetMemoryTopic(ctx, id)
}

// DeleteMemoryTopic permanently removes a memory topic.
func (s *Store) DeleteMemoryTopic(ctx context.Context, id string) error {
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `DELETE FROM memory_topics WHERE id = ?`, Args: []any{id}},
	})
	if err != nil {
		return err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return ErrNotFound
	}
	return nil
}

func scanMemoryTopic(r []any) protocol.MemoryTopic {
	return protocol.MemoryTopic{
		ID:             asString(r[0]),
		Scope:          protocol.MemoryScope(asString(r[1])),
		ProjectID:      asString(r[2]),
		File:           asString(r[3]),
		Title:          asString(r[4]),
		Description:    asString(r[5]),
		Body:           asString(r[6]),
		SourceThreadID: asString(r[7]),
		Forgotten:      asBool(r[8]),
		ForgottenAt:    asTimePtr(r[9]),
		CreatedAt:      asTime(r[10]),
		UpdatedAt:      asTime(r[11]),
	}
}
