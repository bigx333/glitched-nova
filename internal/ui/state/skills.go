package state

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"glitched-nova/internal/protocol"
)

func (s *AppState) SkillByID(id string) (protocol.Skill, bool) {
	for _, sk := range s.Skills {
		if sk.ID == id {
			return sk, true
		}
	}
	return protocol.Skill{}, false
}

// SkillScopeLabel returns the capitalized display label for a skill scope.
func SkillScopeLabel(scope string) string {
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "global":
		return "Global"
	case "drive":
		return "Drive"
	case "catalog":
		return "Catalog"
	case "project", "":
		return "Project"
	default:
		name := strings.TrimSpace(scope)
		return strings.ToUpper(name[:1]) + name[1:]
	}
}

func IsSkillRef(raw string) bool {
	q := strings.TrimSpace(raw)
	if q == "" || strings.ContainsAny(q, " \t\n\r") {
		return false
	}
	lower := strings.ToLower(q)
	if strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "skills.sh/") {
		return true
	}
	parts := strings.Split(q, "/")
	return len(parts) >= 2 && parts[0] != "" && parts[1] != ""
}

func (s *AppState) projectForScope(scope string) string {
	if strings.EqualFold(strings.TrimSpace(scope), "project") && len(s.Projects) > 0 {
		return s.Projects[0].ID
	}
	return ""
}

func (s *AppState) SearchSkills(query string) {
	if s.Backend == nil {
		return
	}
	q := strings.TrimSpace(query)
	if s.SkillSearchLoading && s.SkillRegistryQuery == q {
		return
	}
	s.SkillSearchLoading = true
	s.SkillRegistryQuery = q
	s.Touch(DomainData)
	var res *protocol.SkillSearchResult
	s.runAsync(issueTimeout, func(ctx context.Context) error {
		var err error
		res, err = s.Backend.SkillSearch(ctx, protocol.SkillSearchParams{
			Query: q,
			Limit: 24,
		})
		return err
	}, func(err error) {
		if s.SkillRegistryQuery != q {
			return // Other words are looked for by now.
		}
		s.SkillSearchLoading = false
		if err != nil {
			s.Touch(DomainData)
			s.PushToast(ToastError, "skills.sh search failed", err.Error())
			return
		}
		if res != nil {
			s.SkillRegistryResults = res.Skills
		} else {
			s.SkillRegistryResults = nil
		}
		s.Touch(DomainData)
	})
}

func (s *AppState) InstallSkill(item protocol.SkillRegistryItem, scope, busyKey string) {
	if s.Backend == nil {
		return
	}
	if s.SkillInstallBusy == nil {
		s.SkillInstallBusy = make(map[string]bool)
	}
	if s.SkillInstallBusy[busyKey] {
		return
	}
	sc := nonEmpty(scope, "global")
	s.SkillInstallBusy[busyKey] = true
	s.Touch(DomainData)
	params := protocol.SkillInstallParams{
		Source:    item.Source,
		SkillID:   nonEmpty(item.SkillID, item.Name),
		SourceURL: item.URL,
		Scope:     sc,
		ProjectID: s.projectForScope(sc),
	}
	var instRes *protocol.SkillInstallResult
	var listRes protocol.SkillListResult
	var listOK bool
	s.runAsync(issueTimeout, func(ctx context.Context) error {
		var err error
		instRes, err = s.Backend.SkillInstall(ctx, params)
		if err != nil {
			return err
		}
		if lr, lerr := s.Backend.ListSkills(ctx, protocol.SkillListParams{}); lerr == nil {
			listRes = lr
			listOK = true
		}
		return nil
	}, func(err error) {
		delete(s.SkillInstallBusy, busyKey)
		if err != nil {
			s.Touch(DomainData)
			s.PushToast(ToastError, "Install skill failed", err.Error())
			return
		}
		if listOK && len(listRes.Skills) > 0 {
			s.Skills = listRes.Skills
		} else if instRes != nil && instRes.Skill.ID != "" {
			s.upsertSkill(instRes.Skill)
		}
		for i := range s.SkillRegistryResults {
			if s.SkillRegistryResults[i].ID == item.ID && s.SkillRegistryResults[i].SkillID == item.SkillID {
				s.SkillRegistryResults[i].Installed = true
				s.SkillRegistryResults[i].InstalledScope = sc
			}
		}
		s.Touch(DomainData)
		s.PushToast(ToastSuccess, "Skill installed", fmt.Sprintf("%s (%s)", nonEmpty(item.Name, item.SkillID), SkillScopeLabel(sc)))
	})
}

func (s *AppState) InstallSkillFrom(rawInput, scope string) {
	if s.Backend == nil {
		return
	}
	raw := strings.TrimSpace(rawInput)
	if !IsSkillRef(raw) {
		s.PushToast(ToastWarning, "Enter a repo or URL", "Paste owner/repo or a https://skills.sh/... URL to install directly.")
		return
	}
	if s.SkillInstallBusy == nil {
		s.SkillInstallBusy = make(map[string]bool)
	}
	if s.SkillInstallBusy["__direct__"] {
		return
	}
	sc := nonEmpty(scope, "global")
	params := protocol.SkillInstallParams{
		Scope:     sc,
		ProjectID: s.projectForScope(sc),
	}
	lower := strings.ToLower(raw)
	switch {
	case strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "http://"):
		params.SourceURL = raw
	case strings.HasPrefix(lower, "skills.sh/"):
		params.SourceURL = "https://" + raw
	default:
		params.Source = raw
	}
	s.SkillInstallBusy["__direct__"] = true
	s.Touch(DomainData)
	var instRes *protocol.SkillInstallResult
	var listRes protocol.SkillListResult
	var listOK bool
	s.runAsync(issueTimeout, func(ctx context.Context) error {
		var err error
		instRes, err = s.Backend.SkillInstall(ctx, params)
		if err != nil {
			return err
		}
		if lr, lerr := s.Backend.ListSkills(ctx, protocol.SkillListParams{}); lerr == nil {
			listRes = lr
			listOK = true
		}
		return nil
	}, func(err error) {
		delete(s.SkillInstallBusy, "__direct__")
		if err != nil {
			s.Touch(DomainData)
			s.PushToast(ToastError, "Install skill failed", err.Error())
			return
		}
		if listOK && len(listRes.Skills) > 0 {
			s.Skills = listRes.Skills
		} else if instRes != nil && instRes.Skill.ID != "" {
			s.upsertSkill(instRes.Skill)
		}
		s.Touch(DomainData)
		installedName := raw
		if instRes != nil && instRes.Skill.Name != "" {
			installedName = instRes.Skill.Name
		}
		s.PushToast(ToastSuccess, "Skill installed", fmt.Sprintf("%s (%s)", installedName, SkillScopeLabel(sc)))
	})
}

func (s *AppState) CheckSkillUpdates() {
	if s.Backend == nil || s.SkillUpdateCheckLoading {
		return
	}
	s.SkillUpdateCheckLoading = true
	s.Touch(DomainData)
	var res *protocol.SkillCheckUpdatesResult
	s.runAsync(issueTimeout, func(ctx context.Context) error {
		var err error
		res, err = s.Backend.SkillCheckUpdates(ctx, protocol.SkillCheckUpdatesParams{})
		return err
	}, func(err error) {
		s.SkillUpdateCheckLoading = false
		if err != nil {
			s.Touch(DomainData)
			s.PushToast(ToastError, "Check skill updates failed", err.Error())
			return
		}
		if res != nil {
			s.SkillUpdates = res.Updates
		} else {
			s.SkillUpdates = nil
		}
		s.Touch(DomainData)
		outdated := OutdatedSkills(s.SkillUpdates)
		if len(outdated) == 0 {
			s.PushToast(ToastSuccess, "Skills up to date", "All installed skills are current.")
		} else {
			s.PushToast(ToastInfo, "Skill updates available", fmt.Sprintf("%d skill(s) can be updated", len(outdated)))
		}
	})
}

// SkillUpdateKey names the update of one skill among those under way.
func SkillUpdateKey(u protocol.SkillUpdateInfo, sk protocol.Skill) string {
	return nonEmpty(u.Scope, sk.Scope) + ":" + nonEmpty(u.Name, sk.Name)
}

// UpdateSkills updates the named skills, under busyKey while it
// takes.
func (s *AppState) UpdateSkills(names []string, scope, projectID, busyKey string) {
	if s.Backend == nil || len(names) == 0 {
		return
	}
	if s.SkillUpdateBusy == nil {
		s.SkillUpdateBusy = make(map[string]bool)
	}
	if s.SkillUpdateBusy[busyKey] {
		return
	}
	s.SkillUpdateBusy[busyKey] = true
	s.Touch(DomainData)
	var res *protocol.SkillUpdateResult
	var listRes protocol.SkillListResult
	var listOK bool
	s.runAsync(issueTimeout, func(ctx context.Context) error {
		var err error
		res, err = s.Backend.SkillUpdate(ctx, protocol.SkillUpdateParams{
			Names:     names,
			Scope:     scope,
			ProjectID: projectID,
		})
		if err != nil {
			return err
		}
		if lr, lerr := s.Backend.ListSkills(ctx, protocol.SkillListParams{}); lerr == nil {
			listRes = lr
			listOK = true
		}
		return nil
	}, func(err error) {
		delete(s.SkillUpdateBusy, busyKey)
		if err != nil {
			s.Touch(DomainData)
			s.PushToast(ToastError, "Skill update failed", err.Error())
			return
		}
		if listOK && len(listRes.Skills) > 0 {
			s.Skills = listRes.Skills
		}
		updatedSet := make(map[string]bool, len(names))
		done := names // The daemon may say nothing at all.
		if res != nil && len(res.Updated)+len(res.UpToDate)+len(res.Errors) > 0 {
			done = slices.Concat(res.Updated, res.UpToDate)
		}
		for _, n := range done {
			updatedSet[strings.ToLower(strings.TrimSpace(n))] = true
		}
		for i := range s.SkillUpdates {
			if !sameSkillScope(s.SkillUpdates[i].Scope, scope) {
				continue
			}
			if updatedSet[strings.ToLower(strings.TrimSpace(s.SkillUpdates[i].Name))] ||
				updatedSet[strings.ToLower(strings.TrimSpace(s.SkillUpdates[i].SkillID))] {
				s.SkillUpdates[i].UpdateAvailable = false
			}
		}
		s.Touch(DomainData)
		if res != nil && len(res.Errors) > 0 {
			s.PushToast(ToastWarning, "Skill update completed with errors", strings.Join(res.Errors, "; "))
			return
		}
		count := len(updatedSet)
		s.PushToast(ToastSuccess, "Skills updated", fmt.Sprintf("Updated %d skill(s)", count))
	})
}

func (s *AppState) upsertSkill(sk protocol.Skill) {
	for i := range s.Skills {
		if s.Skills[i].ID == sk.ID {
			s.Skills[i] = sk
			return
		}
	}
	s.Skills = append(s.Skills, sk)
}

func SkillInstalled(skills []protocol.Skill, item protocol.SkillRegistryItem) bool {
	for _, sk := range skills {
		if (item.SkillID != "" && (strings.EqualFold(sk.ID, item.SkillID) || strings.EqualFold(sk.Name, item.SkillID))) ||
			(item.Name != "" && strings.EqualFold(sk.Name, item.Name)) {
			return true
		}
	}
	return false
}

// sameSkillScope compares two scopes. One that isn't known fits any.
func sameSkillScope(a, b string) bool {
	return a == "" || b == "" || strings.EqualFold(a, b)
}

func FindSkillUpdate(updates []protocol.SkillUpdateInfo, sk protocol.Skill) (protocol.SkillUpdateInfo, bool) {
	for _, u := range updates {
		if !u.UpdateAvailable || !sameSkillScope(u.Scope, sk.Scope) {
			continue
		}
		if (u.Name != "" && strings.EqualFold(u.Name, sk.Name)) ||
			(u.SkillID != "" && (strings.EqualFold(u.SkillID, sk.ID) || strings.EqualFold(u.SkillID, sk.Name))) {
			return u, true
		}
	}
	return protocol.SkillUpdateInfo{}, false
}

func OutdatedSkills(updates []protocol.SkillUpdateInfo) []string {
	var out []string
	seen := make(map[string]bool)
	for _, u := range updates {
		if !u.UpdateAvailable {
			continue
		}
		name := nonEmpty(u.Name, u.SkillID)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// ToggleSkill switches a skill on or off, and back if the hub refuses.
func (s *AppState) ToggleSkill(id string) {
	find := func() *protocol.Skill {
		if i := slices.IndexFunc(s.Skills, func(x protocol.Skill) bool { return x.ID == id }); i >= 0 {
			return &s.Skills[i]
		}
		return nil
	}
	sk := find()
	if sk == nil {
		return
	}
	next := !sk.Enabled
	sk.Enabled = next
	s.Touch(DomainData)
	s.runAsync(issueTimeout, func(ctx context.Context) error {
		return s.Backend.Call(ctx, protocol.MethodSkillToggle, protocol.SkillToggleParams{ID: id, Enabled: next}, nil)
	}, func(err error) {
		if err == nil {
			return
		}
		if sk := find(); sk != nil {
			Back(&sk.Enabled, next, !next)
			s.Touch(DomainData)
		}
		s.PushToast(ToastError, "Skill not changed", err.Error())
	})
}

// SetSkillScope moves a skill to another scope.
func (s *AppState) SetSkillScope(id, scope string) {
	for idx := range s.Skills {
		if s.Skills[idx].ID == id {
			s.Skills[idx].Scope = scope
			break
		}
	}
	s.Touch(DomainData)
	cur, _ := s.SkillByID(id)
	params := protocol.SkillSaveParams{
		ID:          cur.ID,
		Name:        cur.Name,
		Description: cur.Description,
		Scope:       scope,
		ProjectID:   cur.ProjectID,
		Globs:       cur.Globs,
		AlwaysApply: cur.AlwaysApply,
		Content:     cur.Content,
	}
	var saved protocol.Skill
	s.runAsync(issueTimeout, func(ctx context.Context) error {
		return s.Backend.Call(ctx, protocol.MethodSkillSave, params, &saved)
	}, func(err error) {
		if err != nil {
			s.PushToast(ToastError, "Update skill scope failed", err.Error())
			return
		}
		for idx := range s.Skills {
			if s.Skills[idx].ID == id {
				if saved.ID != "" {
					s.Skills[idx] = saved
				} else {
					s.Skills[idx].Scope = scope
				}
				break
			}
		}
		s.Touch(DomainData)
		s.PushToast(ToastSuccess, "Skill scope updated", SkillScopeLabel(scope))
	})
}
