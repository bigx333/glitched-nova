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
	s.askHub(func(ctx context.Context, hub Backend) error {
		var err error
		res, err = hub.SkillSearch(ctx, protocol.SkillSearchParams{
			Query: q,
			Limit: 24,
		})
		return err
	}, func(err error) {
		if s.SkillRegistryQuery != q {
			return // Other words are looked for by now.
		}
		s.SkillSearchLoading = false
		if s.skillSearchAgain {
			s.skillSearchAgain = false
			s.SearchSkills(q)
			return
		}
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
	s.askHub(func(ctx context.Context, hub Backend) error {
		var err error
		instRes, err = hub.SkillInstall(ctx, params)
		if err != nil {
			return err
		}
		if lr, lerr := hub.ListSkills(ctx, protocol.SkillListParams{}); lerr == nil {
			listRes = lr
		}
		return nil
	}, func(err error) {
		delete(s.SkillInstallBusy, busyKey)
		if err != nil {
			s.Touch(DomainData)
			s.PushToast(ToastError, "Install skill failed", err.Error())
			return
		}
		s.installed(instRes, listRes.Skills)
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
	s.askHub(func(ctx context.Context, hub Backend) error {
		var err error
		instRes, err = hub.SkillInstall(ctx, params)
		if err != nil {
			return err
		}
		if lr, lerr := hub.ListSkills(ctx, protocol.SkillListParams{}); lerr == nil {
			listRes = lr
		}
		return nil
	}, func(err error) {
		delete(s.SkillInstallBusy, "__direct__")
		if err != nil {
			s.Touch(DomainData)
			s.PushToast(ToastError, "Install skill failed", err.Error())
			return
		}
		s.installed(instRes, listRes.Skills)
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
	s.askHub(func(ctx context.Context, hub Backend) error {
		var err error
		res, err = hub.SkillCheckUpdates(ctx, protocol.SkillCheckUpdatesParams{})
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

// allSkills stands for all of them in SkillUpdateBusy.
const allSkills = "__all__"

// SkillBusy reports whether a skill is being changed or updated. Another change
// waits until then: both write the same skill.
func (s *AppState) SkillBusy(id string) bool {
	return s.SkillUpdateBusy[id] || s.SkillUpdateBusy[allSkills]
}

// SkillsUpdating reports whether all skills are being updated.
func (s *AppState) SkillsUpdating() bool { return s.SkillUpdateBusy[allSkills] }

// SkillsBusy reports whether any skill is being changed or updated. Updating
// all of them waits until then.
func (s *AppState) SkillsBusy() bool { return len(s.SkillUpdateBusy) > 0 }

// changeSkill marks a skill as being changed. It reports false if it is already,
// or there is no hub to ask.
func (s *AppState) changeSkill(id string) bool {
	if s.Backend == nil || s.SkillBusy(id) {
		return false
	}
	if s.SkillUpdateBusy == nil {
		s.SkillUpdateBusy = make(map[string]bool)
	}
	s.SkillUpdateBusy[id] = true
	return true
}

// UpdateAllSkills updates every skill that has a newer version.
func (s *AppState) UpdateAllSkills() {
	if names := OutdatedSkills(s.SkillUpdates); len(names) > 0 && !s.SkillsBusy() {
		s.updateSkills(names, "", "", allSkills)
	}
}

// UpdateSkill updates one skill, if there is a newer version.
func (s *AppState) UpdateSkill(sk protocol.Skill) {
	if u, ok := FindSkillUpdate(s.SkillUpdates, sk); ok {
		s.updateSkills([]string{nonEmpty(u.Name, sk.Name)}, nonEmpty(u.Scope, nonEmpty(sk.Scope, "project")), sk.ProjectID, sk.ID)
	}
}

func (s *AppState) updateSkills(names []string, scope, projectID, busyKey string) {
	if !s.changeSkill(busyKey) {
		return
	}
	s.Touch(DomainData)
	updates := slices.Clone(s.SkillUpdates) // a check may change them meanwhile
	var res *protocol.SkillUpdateResult
	var listRes protocol.SkillListResult
	s.askHub(func(ctx context.Context, hub Backend) error {
		var err error
		res, err = hub.SkillUpdate(ctx, protocol.SkillUpdateParams{
			Names:     names,
			Scope:     scope,
			ProjectID: projectID,
		})
		if err != nil {
			return err
		}
		if lr, lerr := hub.ListSkills(ctx, protocol.SkillListParams{}); lerr == nil {
			listRes = lr
		}
		return nil
	}, func(err error) {
		delete(s.SkillUpdateBusy, busyKey)
		if err != nil {
			s.Touch(DomainData)
			s.PushToast(ToastError, "Skill update failed", err.Error())
			return
		}
		s.takeSkills(listRes.Skills, func(sk protocol.Skill) bool {
			_, outdated := FindSkillUpdate(updates, sk)
			return sk.ID == busyKey || busyKey == allSkills && outdated
		})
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

// takeSkills takes the skills of a list that are new here, or that were asked
// for. The others may have been changed since the hub made the list.
func (s *AppState) takeSkills(list []protocol.Skill, asked func(protocol.Skill) bool) {
	for _, sk := range list {
		known := slices.ContainsFunc(s.Skills, func(x protocol.Skill) bool { return x.ID == sk.ID })
		if !known || asked(sk) && !s.SkillBusy(sk.ID) {
			s.upsertSkill(sk)
		}
	}
}

// installed adds the skill that was installed, as the list has it if it does.
func (s *AppState) installed(res *protocol.SkillInstallResult, list []protocol.Skill) {
	if res != nil && res.Skill.ID != "" {
		list = append([]protocol.Skill{res.Skill}, list...)
	}
	s.takeSkills(list, func(sk protocol.Skill) bool { return res != nil && sk.ID == res.Skill.ID })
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

// Registry says whether a skill of the directory is installed, and in which
// scope if that is known.
func (s *AppState) Registry(it protocol.SkillRegistryItem) (installed bool, scope string) {
	installed, scope = it.Installed || SkillInstalled(s.Skills, it), it.InstalledScope
	for _, res := range s.SkillRegistryResults {
		if res.ID == it.ID && res.SkillID == it.SkillID {
			return installed || res.Installed, nonEmpty(res.InstalledScope, scope)
		}
	}
	return installed, scope
}

// SkillInstallKey names the installation of a skill among those under way.
func SkillInstallKey(it protocol.SkillRegistryItem) string {
	return it.Source + "/" + nonEmpty(it.SkillID, it.Name)
}

// MatchesSkill reports whether a skill has the words looked for.
func MatchesSkill(query string, sk protocol.Skill) bool {
	return MatchesQuery(query, sk.Name, sk.Description, sk.Scope, SkillScopeLabel(sk.Scope), sk.SourcePath)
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

// ToggleSkill switches a skill on or off, and back if the hub refuses. It does
// nothing while another change of the skill is under way.
func (s *AppState) ToggleSkill(id string) {
	find := func() *protocol.Skill {
		if i := slices.IndexFunc(s.Skills, func(x protocol.Skill) bool { return x.ID == id }); i >= 0 {
			return &s.Skills[i]
		}
		return nil
	}
	sk := find()
	if sk == nil || !s.changeSkill(id) {
		return
	}
	next := !sk.Enabled
	sk.Enabled = next
	s.Touch(DomainData)
	s.askHub(func(ctx context.Context, hub Backend) error {
		return hub.Call(ctx, protocol.MethodSkillToggle, protocol.SkillToggleParams{ID: id, Enabled: next}, nil)
	}, func(err error) {
		delete(s.SkillUpdateBusy, id)
		s.Touch(DomainData)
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

// ConfirmRemoveSkill asks whether to remove a skill that the hub calls
// removable, and removes it if it is still the one that the question names.
// Then it runs gone, if the hub didn't refuse.
func (s *AppState) ConfirmRemoveSkill(id string, gone func()) {
	sk, ok := s.SkillByID(id)
	if !ok || !sk.Removable || s.SkillBusy(id) {
		return
	}
	body := "Its entry in Nova is deleted, with its text. If it also has a file on the hub, that stays where it is."
	if sk.Folder != "" {
		body = "Its folder on the hub moves out of the skills, with everything in it:\n" + sk.Folder + "\n\nNothing in it is deleted. Afterwards Nova says where it went."
	}
	_, here := s.hubNow()
	s.Confirm(fmt.Sprintf("Remove skill %q?", sk.Name), body, "Remove", func() {
		now, _ := s.SkillByID(id)
		same := now.Name == sk.Name && now.Scope == sk.Scope && now.ProjectID == sk.ProjectID && now.Folder == sk.Folder && now.Removable
		if !here() || !same || !s.changeSkill(id) {
			s.PushToast(ToastWarning, "Skill not removed", "It changed in the meantime. Look at it again first.")
			return
		}
		s.removeSkill(sk, gone)
	})
}

// removeSkill asks the hub to remove a skill, whose change is marked. The hub's
// hint loads the list again, so that isn't done here.
func (s *AppState) removeSkill(sk protocol.Skill, gone func()) {
	s.Touch(DomainData)
	var res protocol.SkillDeleteResult
	s.askHub(func(ctx context.Context, hub Backend) error {
		return hub.Call(ctx, protocol.MethodSkillDelete, protocol.IDParams{ID: sk.ID}, &res)
	}, func(err error) {
		delete(s.SkillUpdateBusy, sk.ID)
		s.Touch(DomainData)
		if err != nil {
			s.PushToast(ToastError, "Skill not removed", err.Error())
			return
		}
		// The results of a search say what is installed.
		if s.SkillSearchLoading {
			s.skillSearchAgain = true
		} else if len(s.SkillRegistryResults) > 0 {
			s.SearchSkills(s.SkillRegistryQuery)
		}
		text := sk.Name
		if res.MovedTo != "" {
			text = "Its folder is on the hub in " + res.MovedTo
		}
		s.PushToast(ToastSuccess, "Skill removed", text)
		if gone != nil {
			gone()
		}
	})
}

// OffersSkillScope reports whether a skill can go to a scope. One without a
// project can't be a project's.
func OffersSkillScope(sk protocol.Skill, scope string) bool {
	return sk.ProjectID != "" || !strings.EqualFold(scope, "project")
}

// SetSkillScope moves a skill to another scope, and back if the hub refuses.
func (s *AppState) SetSkillScope(id, scope string) {
	cur, ok := s.SkillByID(id)
	if !ok || !s.changeSkill(id) {
		return
	}
	set := func(tried, scope string) {
		if i := slices.IndexFunc(s.Skills, func(x protocol.Skill) bool { return x.ID == id }); i >= 0 {
			Back(&s.Skills[i].Scope, tried, scope)
			s.Touch(DomainData)
		}
	}
	set(cur.Scope, scope)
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
	s.askHub(func(ctx context.Context, hub Backend) error {
		return hub.Call(ctx, protocol.MethodSkillSave, params, &saved)
	}, func(err error) {
		delete(s.SkillUpdateBusy, id)
		s.Touch(DomainData)
		if err != nil {
			set(scope, cur.Scope)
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
