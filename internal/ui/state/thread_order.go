package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"glitched-nova/internal/protocol"
)

// ThreadDropEdge is the edge of a sidebar row a dragged thread drops on.
type ThreadDropEdge uint8

const (
	DropNone ThreadDropEdge = iota
	DropBefore
	DropAfter
)

// ApplySidebarThreadOrder returns threads ordered by order, the user's
// sidebar order of thread IDs. Threads order does not name sort first, in
// their order in threads, so new threads show on top.
func ApplySidebarThreadOrder(threads []protocol.Thread, order []string) []protocol.Thread {
	if len(order) == 0 || len(threads) <= 1 {
		return threads
	}
	rank := make(map[string]int, len(order))
	for i, id := range order {
		if _, ok := rank[id]; id != "" && !ok {
			rank[id] = i
		}
	}
	rankOf := func(th protocol.Thread) int {
		if r, ok := rank[th.ID]; ok {
			return r
		}
		return -1
	}
	out := slices.Clone(threads)
	slices.SortStableFunc(out, func(a, b protocol.Thread) int { return rankOf(a) - rankOf(b) })
	return out
}

// ReorderSidebarThread moves draggedID to the edge of targetID in baseIDs,
// the sidebar's live IDs in display order, and returns the new sidebar
// order. IDs of currentOrder not in baseIDs and not archived, such as the
// other section's or an offline host's, follow in their order. It returns
// currentOrder and false when the move is invalid, or changes nothing and
// forceRank is false.
func ReorderSidebarThread(baseIDs, currentOrder []string, archivedIDs map[string]bool, draggedID, targetID string, edge ThreadDropEdge, forceRank bool) ([]string, bool) {
	if draggedID == "" || targetID == "" || draggedID == targetID || (edge != DropBefore && edge != DropAfter) {
		return currentOrder, false
	}
	active := uniqueIDs(baseIDs, nil, nil)
	from := slices.Index(active, draggedID)
	if from < 0 || !slices.Contains(active, targetID) {
		return currentOrder, false
	}
	moved := slices.Delete(slices.Clone(active), from, from+1)
	at := slices.Index(moved, targetID)
	if edge == DropAfter {
		at++
	}
	moved = slices.Insert(moved, at, draggedID)
	if !forceRank && slices.Equal(moved, active) {
		return currentOrder, false
	}
	return uniqueIDs(currentOrder, moved, archivedIDs), true
}

// uniqueIDs appends to dst the non-empty IDs of ids not already in dst and
// not in skip, keeping their order.
func uniqueIDs(ids, dst []string, skip map[string]bool) []string {
	seen := make(map[string]bool, len(ids)+len(dst))
	for _, id := range dst {
		seen[id] = true
	}
	for _, id := range ids {
		if id == "" || seen[id] || skip[id] {
			continue
		}
		seen[id] = true
		dst = append(dst, id)
	}
	return dst
}

// ReorderSidebarThread moves draggedID to the edge of targetID within
// groupIDs (the display order of that sidebar group) and stores the new
// order in Preferences. Untouched groups stay unranked so live activity
// keeps sorting them. When groupIDs is empty, all live items of that kind
// are used. A list that shows only some of a group passes what WithHiddenSiblings
// returns. It reports whether the order changed.
func (s *AppState) ReorderSidebarThread(groupIDs []string, draggedID, targetID string, edge ThreadDropEdge, isCaptain, forceRank bool) bool {
	source := s.Threads
	if isCaptain {
		source = s.Captains
	}
	live := make([]protocol.Thread, 0, len(source))
	liveSet := make(map[string]bool, len(source))
	for _, th := range source {
		if th.Archived || IsPendingLaunchID(th.ID) || (!isCaptain && th.Kind == protocol.ThreadKindCaptain) {
			continue
		}
		live = append(live, th)
		liveSet[th.ID] = true
	}
	if !liveSet[draggedID] || !liveSet[targetID] {
		return false
	}

	var baseIDs []string
	if len(groupIDs) > 0 {
		baseIDs = make([]string, 0, len(groupIDs)+1)
		for _, id := range groupIDs {
			if liveSet[id] || !s.knowsThread(id) {
				baseIDs = append(baseIDs, id)
			}
		}
		if forceRank && !slices.Contains(baseIDs, draggedID) {
			baseIDs = append(baseIDs, draggedID)
		}
	} else {
		live = ApplySidebarThreadOrder(live, s.Preferences.SidebarThreadOrder)
		baseIDs = make([]string, len(live))
		for i, th := range live {
			baseIDs[i] = th.ID
		}
	}

	archived := make(map[string]bool)
	for _, list := range [][]protocol.Thread{s.Threads, s.Captains} {
		for _, th := range list {
			if th.Archived {
				archived[th.ID] = true
			}
		}
	}

	order, changed := ReorderSidebarThread(baseIDs, s.Preferences.SidebarThreadOrder, archived, draggedID, targetID, edge, forceRank)
	if !changed {
		return false
	}
	s.Preferences.SidebarThreadOrder = order
	s.Touch(DomainThreads, DomainSidebar)
	return true
}

// WithHiddenSiblings returns the IDs of shown, a list in display order that has
// only some threads of its groups, with the others between them: the rest of
// those groups, and what the order names already, also IDs that aren't known
// now, as of a machine that is off. So they keep their places as
// ReorderSidebarThread moves one of shown.
func (s *AppState) WithHiddenSiblings(shown []string, isCaptain bool) []string {
	source := s.Threads
	if isCaptain {
		source = s.Captains
	}
	inShown := make(map[string]bool, len(shown))
	for _, id := range shown {
		inShown[id] = true
	}
	live := make([]protocol.Thread, 0, len(source))
	for _, th := range source {
		if !th.Archived && !IsPendingLaunchID(th.ID) && (isCaptain || th.Kind != protocol.ThreadKindCaptain) {
			live = append(live, th)
		}
	}
	named := make(map[string]bool, len(shown))
	for _, id := range s.Preferences.SidebarThreadOrder {
		named[id] = true
	}
	if !isCaptain {
		for _, g := range s.GroupThreads(live) {
			if slices.ContainsFunc(g.Threads, func(th protocol.Thread) bool { return inShown[th.ID] }) {
				for _, th := range g.Threads {
					named[th.ID] = true
				}
			}
		}
	}
	out := make([]string, 0, len(live))
	for _, th := range ApplySidebarThreadOrder(live, s.Preferences.SidebarThreadOrder) {
		if inShown[th.ID] || named[th.ID] {
			out = append(out, th.ID)
		}
	}
	// Those that the order doesn't name come first, then the order's own.
	at := slices.IndexFunc(out, func(id string) bool { return slices.Contains(s.Preferences.SidebarThreadOrder, id) })
	if at < 0 {
		at = len(out)
	}
	for _, id := range s.Preferences.SidebarThreadOrder {
		if i := slices.Index(out, id); i >= 0 {
			at = i + 1
		} else if id != "" && !s.knowsThread(id) {
			out = slices.Insert(out, at, id)
			at++
		}
	}
	return out
}

// knowsThread tells whether id is of a thread or Captain that the app has,
// archived or not.
func (s *AppState) knowsThread(id string) bool {
	is := func(th protocol.Thread) bool { return th.ID == id }
	return slices.ContainsFunc(s.Threads, is) || slices.ContainsFunc(s.Captains, is)
}

// SavePreferences persists prefs via Backend.UpdateSettings. When a window is
// attached, concurrent saves are serialized with latest-wins coalescing so an
// earlier drop can never overwrite a later one on the daemon.
func (s *AppState) SavePreferences(prefs protocol.AppPreferences) { s.SavePreferencesThen(prefs, nil) }

// SavePreferencesThen saves prefs and tells done how it went, on the UI
// thread. A failure is always said; what was chosen stays, and goes with the
// next save. The hub shown now gets it, or none if another one is shown before
// it is sent; done isn't told after such a switch. The worktree folder,
// sidebar order, sandbox sizes, crew provider and settings text are saved separately.
func (s *AppState) SavePreferencesThen(prefs protocol.AppPreferences, done func(error)) {
	if s == nil || s.Backend == nil {
		return
	}
	s.save(s.newPrefsSave(prefs, done))
}

// SaveWorktreeFolder saves the hub's worktree folder and tells done how it
// went, like SavePreferencesThen. The hub looks at the folder first and may
// refuse it, so it is sent alone, and is in Preferences once the hub took it.
func (s *AppState) SaveWorktreeFolder(folder string, done func(error)) {
	if s == nil || s.Backend == nil {
		return
	}
	save := s.newPrefsSave(protocol.AppPreferences{}, done)
	save.folder = &folder
	s.save(save)
}

// SaveSandboxDefaultSize saves only this provider's entry. Another app may
// have changed the others since the last refresh.
func (s *AppState) SaveSandboxDefaultSize(provider protocol.SandboxProviderID, size string, done func(error)) {
	s.SavePreferencesPatch(map[string]any{
		"sandboxDefaultSizes": map[protocol.SandboxProviderID]string{provider: size},
	}, done)
}

// SaveCrewSandboxProvider saves which provider makes VMs for crew. It goes alone: a
// window that missed a change would otherwise undo it with its next save.
func (s *AppState) SaveCrewSandboxProvider(provider protocol.SandboxProviderID, done func(error)) {
	s.SavePreferencesPatch(map[string]any{"crewSandboxProvider": provider}, done)
}

// SavePreferencesPatch sends only the edited fields and applies them once
// the hub accepts them. Ordinary saves must omit fields saved this way.
func (s *AppState) SavePreferencesPatch(fields map[string]any, done func(error)) {
	if s == nil || s.Backend == nil {
		return
	}
	save := s.newPrefsSave(protocol.AppPreferences{}, done)
	patch, err := json.Marshal(fields)
	if err != nil {
		s.preferencesSaved(save, err)
		return
	}
	save.patch, save.known = patch, s.hubPrefs
	s.save(save)
}

func (s *AppState) save(save *prefsSave) {
	if s.prefsAwaited {
		s.preferencesSaved(save, fmt.Errorf("the hub's settings are not loaded yet: %w", ErrBackendUnavailable))
		return
	}
	if s.Window() == nil && s.asyncDispatch == nil {
		s.preferencesSaved(save, s.savePreferencesNow(save))
		return
	}
	s.enqueueSave(save)
}

// prefsSave is a save for one hub. After a switch to another it neither goes
// there nor says anything.
type prefsSave struct {
	prefs  protocol.AppPreferences
	folder *string // the worktree folder, saved instead of prefs
	patch  json.RawMessage
	known  *protocol.AppPreferences // the hub's preferences when the patch was queued
	hub    Backend
	epoch  uint64
	done   []func(error)
}

func (s *AppState) newPrefsSave(prefs protocol.AppPreferences, done func(error)) *prefsSave {
	save := &prefsSave{prefs: *clonePreferences(prefs), hub: s.PinHub(), epoch: s.HubEpoch()}
	if done != nil {
		save.done = []func(error){done}
	}
	return save
}

func (s *AppState) savePreferencesNow(save *prefsSave) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	s.prefsSeq.Add(1)
	defer s.prefsSeq.Add(1)
	if save.folder != nil {
		return save.hub.SetWorktreeFolder(ctx, *save.folder)
	}
	if save.patch != nil {
		return save.hub.Call(ctx, protocol.MethodSettingsUpdate, protocol.SettingsUpdateParams{Patch: save.patch}, nil)
	}
	_, err := save.hub.UpdateSettings(ctx, save.prefs)
	return err
}

func (s *AppState) preferencesSaved(save *prefsSave, err error) {
	if save.epoch != s.HubEpoch() {
		return
	}
	switch {
	case err == nil && save.patch != nil:
		// A refresh during the save may already include a later edit from
		// another window. Ask again instead of replaying our patch over it.
		if s.hubPrefs != save.known {
			s.refreshPreferences()
			break
		}
		// Merge just the accepted fields, as the hub does in UpdatePreferences.
		for _, prefs := range []*protocol.AppPreferences{&s.Preferences, s.hubPrefs} {
			if prefs != nil && json.Unmarshal(save.patch, prefs) != nil {
				s.refreshPreferences()
				break
			}
		}
		s.Touch(DomainData)
	case err == nil && save.folder != nil:
		s.Preferences.WorktreeFolder = *save.folder
		if s.hubPrefs != nil {
			s.hubPrefs.WorktreeFolder = *save.folder
		}
		s.Touch(DomainData)
	case err == nil:
		// A queued snapshot may predate a confirmed patch. The text is
		// omitted from ordinary saves, so keep its current values.
		save.prefs.UserName = s.Preferences.UserName
		save.prefs.UserEmail = s.Preferences.UserEmail
		save.prefs.GlobalInstructions = s.Preferences.GlobalInstructions
		save.prefs.IssuePrefix = s.Preferences.IssuePrefix
		save.prefs.BackgroundImage = s.Preferences.BackgroundImage
		if s.hubPrefs != nil {
			save.prefs.WorktreeFolder = s.hubPrefs.WorktreeFolder // not sent, nor is the order
			save.prefs.SidebarThreadOrder = s.hubPrefs.SidebarThreadOrder
			save.prefs.SandboxDefaultSizes = s.hubPrefs.SandboxDefaultSizes
			save.prefs.CrewSandboxProvider = s.hubPrefs.CrewSandboxProvider
		}
		s.hubPrefs = &save.prefs
	case len(save.done) > 0 || !errors.Is(err, ErrBackendUnavailable):
		// Without a hub, a change of the window's layout isn't worth a word.
		why := err.Error()
		var rpc *protocol.RPCError
		if errors.As(err, &rpc) {
			why = rpc.Message // written for the user
		}
		s.PushToast(ToastError, "Settings not saved", why)
	}
	for _, done := range save.done {
		done(err)
	}
}

func (s *AppState) enqueuePreferencesSave(prefs protocol.AppPreferences, done func(error)) {
	s.enqueueSave(s.newPrefsSave(prefs, done))
}

// enqueueSave has preferences replace those that still wait for the same hub.
// Folder changes and patches keep their turns, each with its own answer.
func (s *AppState) enqueueSave(save *prefsSave) {
	s.prefsSaveMu.Lock()
	i := slices.IndexFunc(s.pendingPrefs, func(was *prefsSave) bool {
		return was.epoch == save.epoch && was.folder == nil && save.folder == nil && was.patch == nil && save.patch == nil
	})
	if i >= 0 {
		save.done = append(s.pendingPrefs[i].done, save.done...)
		s.pendingPrefs[i] = save
	} else {
		s.pendingPrefs = append(s.pendingPrefs, save)
	}
	if s.prefsSaving {
		s.prefsSaveMu.Unlock()
		return
	}
	s.prefsSaving = true
	s.prefsSaveMu.Unlock()

	go func() {
		for {
			s.prefsSaveMu.Lock()
			if len(s.pendingPrefs) == 0 {
				s.prefsSaving = false
				s.prefsSaveMu.Unlock()
				return
			}
			next := s.pendingPrefs[0]
			s.pendingPrefs = s.pendingPrefs[1:]
			s.prefsSaveMu.Unlock()

			err := s.savePreferencesNow(next)
			dispatch := s.Dispatch
			if s.asyncDispatch != nil {
				dispatch = s.asyncDispatch
			}
			dispatch(func() { s.preferencesSaved(next, err) })
		}
	}()
}
