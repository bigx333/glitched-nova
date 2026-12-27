package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"

	"glitched-nova/internal/protocol"
)

// SkillMark says that a skill found on disk is off. It is no skill of the
// database: there is nothing to read or delete but the user's own file.
type SkillMark struct {
	Scope     string `json:"scope"`
	ProjectID string `json:"projectId,omitempty"`
	Name      string `json:"name"`
	Path      string `json:"path"`
}

// Marks reports whether m is about sk, or about its copy in a work tree.
func (m SkillMark) Marks(sk protocol.Skill) bool {
	return m.Scope == sk.Scope && m.ProjectID == sk.ProjectID && strings.EqualFold(strings.TrimSpace(m.Name), strings.TrimSpace(sk.Name))
}

const skillMarksKey = "skills.off"

var skillMarksMu sync.Mutex

// SkillMarks returns the skills on disk that are off.
func (s *Store) SkillMarks(ctx context.Context) ([]SkillMark, error) {
	raw, err := s.GetSettingRaw(ctx, skillMarksKey)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var marks []SkillMark
	return marks, json.Unmarshal(raw, &marks)
}

// MarkSkill turns a skill found on disk on or off.
func (s *Store) MarkSkill(ctx context.Context, sk protocol.Skill, enabled bool) error {
	skillMarksMu.Lock()
	defer skillMarksMu.Unlock()
	marks, err := s.SkillMarks(ctx)
	if err != nil {
		return err
	}
	marks = slices.DeleteFunc(marks, func(m SkillMark) bool { return m.Marks(sk) })
	if !enabled {
		marks = append(marks, SkillMark{Scope: sk.Scope, ProjectID: sk.ProjectID, Name: sk.Name, Path: sk.SourcePath})
	}
	raw, err := json.Marshal(marks)
	if err != nil {
		return err
	}
	return s.SetSettingRaw(ctx, skillMarksKey, raw)
}

// SkillOff reports whether a skill found on disk is off.
func SkillOff(marks []SkillMark, sk protocol.Skill) bool {
	return slices.ContainsFunc(marks, func(m SkillMark) bool { return m.Marks(sk) })
}
