package state

import (
	"cmp"
	"slices"
	"strings"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/theme"
)

// ModelGroup is a provider and its models.
type ModelGroup struct {
	ProviderID    string
	ProviderName  string
	DefaultModel  string
	Available     bool
	Authenticated bool
	Models        []protocol.ModelInfo
}

func (s *AppState) ModelGroups() []ModelGroup {
	byProv := make(map[string]*ModelGroup)
	order := make([]string, 0, 4)

	ensureGroup := func(id, name, defModel string, avail, auth bool) *ModelGroup {
		labName := theme.LabName(id)
		if labName == "" {
			labName = name
		}
		if g, ok := byProv[id]; ok {
			if labName != "" {
				g.ProviderName = labName
			}
			if defModel != "" && g.DefaultModel == "" {
				g.DefaultModel = defModel
			}
			return g
		}
		g := &ModelGroup{
			ProviderID:    id,
			ProviderName:  labName,
			DefaultModel:  defModel,
			Available:     avail,
			Authenticated: auth,
		}
		byProv[id] = g
		order = append(order, id)
		return g
	}

	if s != nil {
		for _, pr := range s.Providers {
			g := ensureGroup(pr.ID, pr.Name, pr.DefaultModel, pr.Available, pr.Authenticated)
			for _, m := range pr.Models {
				if m.ID != "" && m.Enabled {
					g.Models = append(g.Models, m)
				}
			}
		}
		for _, m := range s.Models {
			if m.ID == "" || !m.Enabled {
				continue
			}
			provID := m.ProviderID
			if provID == "" {
				provID = "claude"
			}
			g := ensureGroup(provID, "", "", true, true)
			if !slices.ContainsFunc(g.Models, func(x protocol.ModelInfo) bool { return x.ID == m.ID }) {
				g.Models = append(g.Models, m)
			}
		}
	}

	out := make([]ModelGroup, 0, len(order))
	for _, id := range order {
		out = append(out, *byProv[id])
	}
	return out
}

// FavoritesFirst returns models as a picker lists them: the favorites of each
// provider before its others. Only a list to choose from is sorted: without a
// default, a provider's first model is run.
func (s *AppState) FavoritesFirst(models []protocol.ModelInfo) []protocol.ModelInfo {
	place := map[string]int{}
	for i, m := range models {
		if _, ok := place[m.ProviderID]; !ok {
			place[m.ProviderID] = i
		}
	}
	rank := func(m protocol.ModelInfo) int {
		// The settings change s.Models; a provider's own list follows later.
		i := slices.IndexFunc(s.Models, func(x protocol.ModelInfo) bool {
			return x.ID == m.ID && x.ProviderID == m.ProviderID && x.HostID == m.HostID
		})
		if i >= 0 {
			m = s.Models[i]
		}
		if m.Favorite {
			return 0
		}
		return 1
	}
	out := slices.Clone(models)
	slices.SortStableFunc(out, func(a, b protocol.ModelInfo) int {
		return cmp.Or(cmp.Compare(place[a.ProviderID], place[b.ProviderID]), cmp.Compare(rank(a), rank(b)))
	})
	return out
}

func IsDefaultModel(g ModelGroup, m protocol.ModelInfo) bool {
	if g.DefaultModel != "" {
		return m.ID == g.DefaultModel
	}
	return slices.Contains(m.Tags, "default")
}

func (s *AppState) DefaultModel(preferredProvID string) (provID, modelID string) {
	groups := s.ModelGroups()
	pickFrom := func(g ModelGroup) (string, string, bool) {
		if len(g.Models) == 0 {
			return "", "", false
		}
		if g.DefaultModel != "" && slices.ContainsFunc(g.Models, func(m protocol.ModelInfo) bool { return m.ID == g.DefaultModel }) {
			return g.ProviderID, g.DefaultModel, true
		}
		for _, m := range g.Models {
			if slices.Contains(m.Tags, "default") {
				return g.ProviderID, m.ID, true
			}
		}
		return g.ProviderID, g.Models[0].ID, true
	}
	if preferredProvID != "" {
		for _, g := range groups {
			if g.ProviderID == preferredProvID {
				if p, m, ok := pickFrom(g); ok {
					return p, m
				}
			}
		}
	}
	for _, g := range groups {
		if g.Available && g.Authenticated {
			if p, m, ok := pickFrom(g); ok {
				return p, m
			}
		}
	}
	for _, g := range groups {
		if p, m, ok := pickFrom(g); ok {
			return p, m
		}
	}
	for _, g := range groups {
		if g.Available && g.Authenticated {
			return g.ProviderID, ""
		}
	}
	return "", ""
}

func (s *AppState) ProviderName(provID string) string {
	for _, g := range s.ModelGroups() {
		if g.ProviderID == provID {
			return g.ProviderName
		}
	}
	if provID == "" {
		if s != nil && s.ProvidersLoading {
			return "Loading…"
		}
		return "Select provider"
	}
	return provID
}

func (s *AppState) ModelLabel(providerID, modelID string) string {
	trimmed := strings.TrimSpace(modelID)
	groups := s.ModelGroups()
	if trimmed != "" && !strings.EqualFold(trimmed, "default") && !strings.EqualFold(trimmed, "cli default") {
		for _, g := range groups {
			if providerID != "" && g.ProviderID != providerID {
				continue
			}
			for _, m := range g.Models {
				if m.ID == trimmed {
					return nonEmpty(m.Name, m.ID)
				}
			}
		}
		for _, g := range groups {
			for _, m := range g.Models {
				if m.ID == trimmed {
					return nonEmpty(m.Name, m.ID)
				}
			}
		}
		return trimmed
	}
	if providerID != "" {
		return s.ProviderName(providerID) + " Default"
	}
	if p, m := s.DefaultModel(""); m != "" {
		return s.ModelLabel(p, m)
	}
	if s != nil && s.ProvidersLoading {
		return "Loading models…"
	}
	return "Select model"
}

// OwnModel is modelID, or "" when it clearly belongs to another provider
// than provID, so that provID's default is used.
func (s *AppState) OwnModel(provID, modelID string) string {
	if !protocol.IsOtherProvidersModel(provID, modelID) {
		return modelID
	}
	for _, g := range s.ModelGroups() {
		if g.ProviderID == provID && slices.ContainsFunc(g.Models, func(m protocol.ModelInfo) bool { return m.ID == modelID }) {
			return modelID
		}
	}
	return ""
}

func (s *AppState) ModelSelection(provID, modelID string) (string, string) {
	modelID = s.OwnModel(provID, modelID)
	switch {
	case provID != "" && modelID != "":
		return provID, modelID
	case provID == "" && modelID != "":
		for _, g := range s.ModelGroups() {
			if slices.ContainsFunc(g.Models, func(m protocol.ModelInfo) bool { return m.ID == modelID }) {
				return g.ProviderID, modelID
			}
		}
		rp, _ := s.DefaultModel("")
		return rp, modelID
	case provID != "":
		if rp, rm := s.DefaultModel(provID); rp == provID {
			return provID, rm
		}
		return provID, ""
	default:
		return s.DefaultModel("")
	}
}

func (s *AppState) ModelControlLabel(provID, modelID string) string {
	modelLabel := s.ModelLabel(provID, modelID)
	if provID == "" || modelID == "" {
		return modelLabel
	}
	provName := s.ProviderName(provID)
	if provName != "" && !strings.HasPrefix(strings.ToLower(modelLabel), strings.ToLower(provName)) {
		return provName + " · " + modelLabel
	}
	return modelLabel
}

// nonEmpty is v without the space around it, or fallback if nothing is left.
func nonEmpty(v, fallback string) string {
	if v := strings.TrimSpace(v); v != "" {
		return v
	}
	return fallback
}
