package store

import (
	"context"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"
)

// RemoteVisualRecord is the hub's own copy of a visual that a thread on
// another host published. It outlives that host, and goes with its thread.
type RemoteVisualRecord struct {
	VisualRecord
	HostID string
}

// SaveRemoteVisual inserts or replaces the copy of a visual, with the version
// and times its host gave it. It returns ErrNotFound if the thread was deleted.
func (s *Store) SaveRemoteVisual(ctx context.Context, rec RemoteVisualRecord) error {
	if rec.ID == "" || rec.ThreadID == "" || rec.HostID == "" || rec.StoragePath == "" || !rec.Kind.Valid() {
		return ErrInvalidInput
	}
	uiState, err := validateVisualUIStateJSON(rec.UIStateJSON)
	if err != nil {
		return err
	}
	return s.WithWriteLock(ctx, func(w *sqlite.DB) error {
		if _, deleted := s.deletedRemote[rec.ThreadID]; deleted {
			return ErrNotFound
		}
		_, err := w.Execute(ctx, `INSERT OR REPLACE INTO remote_visuals_replica (`+visualArtifactColumns+`, host_id)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			rec.ID, rec.ThreadID, rec.RunID, rec.TurnItemID, string(rec.Kind), rec.Version,
			rec.Title, rec.Description, rec.Width, rec.Height, rec.ContentType, rec.Bytes,
			rec.SHA256, rec.StoragePath, uiState, timeToInt64(rec.CreatedAt),
			timeToInt64(rec.UpdatedAt), rec.HostID,
		)
		return err
	})
}

// GetRemoteVisual returns the copy of a visual, or ErrNotFound. Of copies from
// several threads under one ID it returns the last updated.
func (s *Store) GetRemoteVisual(ctx context.Context, id string) (*RemoteVisualRecord, error) {
	recs, err := s.remoteVisuals(ctx, `id = ? ORDER BY updated_at DESC LIMIT 1`, strings.TrimSpace(id))
	if err != nil {
		return nil, err
	}
	if len(recs) == 0 {
		return nil, ErrNotFound
	}
	return &recs[0], nil
}

// ListRemoteVisuals returns the copies of a thread's visuals, oldest first.
func (s *Store) ListRemoteVisuals(ctx context.Context, threadID string) ([]RemoteVisualRecord, error) {
	return s.remoteVisuals(ctx, `thread_id = ? ORDER BY created_at ASC, id ASC`, strings.TrimSpace(threadID))
}

func (s *Store) remoteVisuals(ctx context.Context, where, arg string) ([]RemoteVisualRecord, error) {
	rows, err := s.readQuery(ctx, `SELECT `+visualArtifactColumns+`, host_id FROM remote_visuals_replica WHERE `+where, arg)
	if err != nil {
		return nil, err
	}
	out := make([]RemoteVisualRecord, 0, len(rows.Values))
	for _, row := range rows.Values {
		out = append(out, RemoteVisualRecord{VisualRecord: scanVisualRecord(row), HostID: asString(row[len(row)-1])})
	}
	return out, nil
}

// UpdateRemoteVisualUIState saves a widget's state in its copy, for a visual
// whose host no longer exists.
func (s *Store) UpdateRemoteVisualUIState(ctx context.Context, threadID, id, uiStateJSON string) (time.Time, error) {
	uiState, err := validateVisualUIStateJSON(uiStateJSON)
	if err != nil {
		return time.Time{}, err
	}
	now := nowUTC()
	err = s.WithWriteLock(ctx, func(w *sqlite.DB) error {
		res, err := w.Execute(ctx, `UPDATE remote_visuals_replica SET ui_state_json = ?, updated_at = ? WHERE thread_id = ? AND id = ?`,
			uiState, timeToInt64(now), threadID, id)
		if err == nil && res.Changes == 0 {
			return ErrNotFound
		}
		return err
	})
	return now, err
}
