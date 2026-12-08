package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/visual"
)

const visualArtifactColumns = `id, thread_id, run_id, turn_item_id, kind, version, title,
	description, width, height, content_type, bytes, sha256, storage_path, ui_state_json,
	created_at, updated_at`

// VisualRecord holds persisted metadata and on-disk blob path for one visual artifact.
type VisualRecord struct {
	ID          string
	ThreadID    string
	RunID       string
	TurnItemID  string
	Kind        protocol.VisualKind
	Version     int
	Title       string
	Description string
	Width       int
	Height      int
	ContentType string
	Bytes       int
	SHA256      string
	StoragePath string
	UIStateJSON string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// ToProtocol converts r into its wire protocol.VisualArtifact representation.
func (r VisualRecord) ToProtocol() protocol.VisualArtifact {
	return protocol.VisualArtifact{
		ID:          r.ID,
		ThreadID:    r.ThreadID,
		RunID:       r.RunID,
		TurnItemID:  r.TurnItemID,
		Kind:        r.Kind,
		Version:     r.Version,
		Title:       r.Title,
		Description: r.Description,
		Width:       r.Width,
		Height:      r.Height,
		ContentType: r.ContentType,
		Bytes:       r.Bytes,
		SHA256:      r.SHA256,
		UIStateJSON: r.UIStateJSON,
		CreatedAt:   r.CreatedAt,
		UpdatedAt:   r.UpdatedAt,
	}
}

func validateVisualUIStateJSON(raw string) (string, error) {
	if len(raw) > visual.MaxUIStateBytes {
		return "", fmt.Errorf("%w: ui_state_json exceeds limit of %d bytes", ErrInvalidInput, visual.MaxUIStateBytes)
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil || obj == nil {
		return "", fmt.Errorf("%w: ui_state_json must be a valid JSON object", ErrInvalidInput)
	}
	return trimmed, nil
}

// UpsertVisualArtifact inserts a new visual artifact (version 1) or updates an
// existing one in place (incrementing version, preserving created_at and
// ui_state_json when incoming ui_state_json is empty). Updating an ID owned by
// another thread returns ErrConflict.
func (s *Store) UpsertVisualArtifact(ctx context.Context, rec VisualRecord) (*VisualRecord, error) {
	rec.ID = strings.TrimSpace(rec.ID)
	rec.ThreadID = strings.TrimSpace(rec.ThreadID)
	rec.Title = strings.TrimSpace(rec.Title)
	if rec.ID == "" {
		return nil, fmt.Errorf("%w: visual id is required", ErrInvalidInput)
	}
	if rec.ThreadID == "" {
		return nil, fmt.Errorf("%w: visual thread_id is required", ErrInvalidInput)
	}
	if !rec.Kind.Valid() {
		return nil, fmt.Errorf("%w: invalid visual kind %q", ErrInvalidInput, rec.Kind)
	}
	if rec.Title == "" {
		rec.Title = "Visual"
	}
	uiState, err := validateVisualUIStateJSON(rec.UIStateJSON)
	if err != nil {
		return nil, err
	}
	rec.UIStateJSON = uiState

	var out VisualRecord
	err = s.WithWriteLock(ctx, func(w *sqlite.DB) error {
		rows, err := w.Query(ctx, `SELECT `+visualArtifactColumns+` FROM visual_artifacts WHERE id = ?`, rec.ID)
		if err != nil {
			return err
		}

		now := nowUTC()
		if len(rows.Values) > 0 {
			existing := scanVisualRecord(rows.Values[0])
			if existing.ThreadID != rec.ThreadID {
				return fmt.Errorf("%w: visual artifact %q belongs to another thread", ErrConflict, rec.ID)
			}
			rec.Version = existing.Version + 1
			rec.CreatedAt = existing.CreatedAt
			rec.UpdatedAt = now
			if rec.UIStateJSON == "" {
				rec.UIStateJSON = existing.UIStateJSON
			}
			if _, err := w.Execute(ctx, `UPDATE visual_artifacts SET
				run_id = ?, turn_item_id = ?, kind = ?, version = ?, title = ?, description = ?,
				width = ?, height = ?, content_type = ?, bytes = ?, sha256 = ?, storage_path = ?,
				ui_state_json = ?, updated_at = ?
				WHERE id = ?`,
				rec.RunID, rec.TurnItemID, string(rec.Kind), rec.Version, rec.Title, rec.Description,
				rec.Width, rec.Height, rec.ContentType, rec.Bytes, rec.SHA256, rec.StoragePath,
				rec.UIStateJSON, timeToInt64(rec.UpdatedAt), rec.ID,
			); err != nil {
				return err
			}
			out = rec
			return nil
		}

		rec.Version = 1
		if rec.CreatedAt.IsZero() {
			rec.CreatedAt = now
		}
		rec.UpdatedAt = now
		if _, err := w.Execute(ctx, `INSERT INTO visual_artifacts (`+visualArtifactColumns+`)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			rec.ID, rec.ThreadID, rec.RunID, rec.TurnItemID, string(rec.Kind), rec.Version,
			rec.Title, rec.Description, rec.Width, rec.Height, rec.ContentType, rec.Bytes,
			rec.SHA256, rec.StoragePath, rec.UIStateJSON, timeToInt64(rec.CreatedAt),
			timeToInt64(rec.UpdatedAt),
		); err != nil {
			return err
		}
		out = rec
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// GetVisualArtifact returns one visual artifact by ID, or ErrNotFound.
func (s *Store) GetVisualArtifact(ctx context.Context, id string) (*VisualRecord, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, ErrNotFound
	}
	rows, err := s.readQuery(ctx, `SELECT `+visualArtifactColumns+` FROM visual_artifacts WHERE id = ?`, id)
	if err != nil {
		return nil, err
	}
	if len(rows.Values) == 0 {
		return nil, ErrNotFound
	}
	rec := scanVisualRecord(rows.Values[0])
	return &rec, nil
}

// ListVisualArtifacts returns all visual artifacts for threadID ordered by
// created_at ASC, id ASC.
func (s *Store) ListVisualArtifacts(ctx context.Context, threadID string) ([]VisualRecord, error) {
	rows, err := s.readQuery(ctx, `SELECT `+visualArtifactColumns+` FROM visual_artifacts
		WHERE thread_id = ? ORDER BY created_at ASC, id ASC`, strings.TrimSpace(threadID))
	if err != nil {
		return nil, err
	}
	out := make([]VisualRecord, 0, len(rows.Values))
	for _, row := range rows.Values {
		out = append(out, scanVisualRecord(row))
	}
	return out, nil
}

// UpdateVisualUIState validates and persists interactive UI state JSON for a visual.
func (s *Store) UpdateVisualUIState(ctx context.Context, id, uiStateJSON string) (time.Time, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return time.Time{}, fmt.Errorf("%w: visual id is required", ErrInvalidInput)
	}
	normalized, err := validateVisualUIStateJSON(uiStateJSON)
	if err != nil {
		return time.Time{}, err
	}

	var updatedAt time.Time
	err = s.WithWriteLock(ctx, func(w *sqlite.DB) error {
		now := nowUTC()
		res, err := w.Execute(ctx, `UPDATE visual_artifacts SET ui_state_json = ?, updated_at = ? WHERE id = ?`,
			normalized, timeToInt64(now), id)
		if err != nil {
			return err
		}
		if res.Changes == 0 {
			return ErrNotFound
		}
		updatedAt = now
		return nil
	})
	if err != nil {
		return time.Time{}, err
	}
	return updatedAt, nil
}

func scanVisualRecord(row []any) VisualRecord {
	return VisualRecord{
		ID:          asString(row[0]),
		ThreadID:    asString(row[1]),
		RunID:       asString(row[2]),
		TurnItemID:  asString(row[3]),
		Kind:        protocol.VisualKind(asString(row[4])),
		Version:     asInt(row[5]),
		Title:       asString(row[6]),
		Description: asString(row[7]),
		Width:       asInt(row[8]),
		Height:      asInt(row[9]),
		ContentType: asString(row[10]),
		Bytes:       asInt(row[11]),
		SHA256:      asString(row[12]),
		StoragePath: asString(row[13]),
		UIStateJSON: asString(row[14]),
		CreatedAt:   asTime(row[15]),
		UpdatedAt:   asTime(row[16]),
	}
}
