package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"glitched-nova/internal/protocol"
)

const modelMarksKey = "models.marks"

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
	if err := json.Unmarshal(raw, &marks); err != nil {
		return nil, err // It can have read some of them.
	}
	return marks, nil
}

// MarkModel saves the marks that are set in p, leaves the other as it was, and
// returns the marks of all models.
// Calls must not overlap; the provider registry makes them one at a time.
func (s *Store) MarkModel(ctx context.Context, p protocol.ProviderSetModelFlagsParams) ([]protocol.ProviderSetModelFlagsParams, error) {
	marks, err := s.ModelMarks(ctx)
	if err != nil {
		return nil, err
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
		return nil, err
	}
	return marks, s.SetSettingRaw(ctx, modelMarksKey, raw)
}
