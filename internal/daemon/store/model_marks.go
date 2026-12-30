package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"

	"glitched-nova/internal/protocol"
)

const modelMarksKey = "models.marks"

var modelMarksMu sync.Mutex

// ModelMarks returns the models that the user marked as a favorite or hid, or
// took such a mark from. They can be of a provider or model that is gone.
func (s *Store) ModelMarks(ctx context.Context) ([]protocol.ProviderSetModelFlagsParams, error) {
	raw, err := s.GetSettingRaw(ctx, modelMarksKey)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var marks []protocol.ProviderSetModelFlagsParams
	return marks, json.Unmarshal(raw, &marks)
}

// MarkModel saves the marks that are set in p, and leaves the other as it was.
func (s *Store) MarkModel(ctx context.Context, p protocol.ProviderSetModelFlagsParams) error {
	modelMarksMu.Lock()
	defer modelMarksMu.Unlock()
	marks, err := s.ModelMarks(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(marks, func(m protocol.ProviderSetModelFlagsParams) bool {
		return m.ProviderID == p.ProviderID && m.ModelID == p.ModelID
	})
	if i < 0 {
		marks = append(marks, p)
	} else {
		if p.Enabled != nil {
			marks[i].Enabled = p.Enabled
		}
		if p.Favorite != nil {
			marks[i].Favorite = p.Favorite
		}
	}
	raw, err := json.Marshal(marks)
	if err != nil {
		return err
	}
	return s.SetSettingRaw(ctx, modelMarksKey, raw)
}
