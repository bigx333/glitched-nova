package state

import (
	"fmt"
	"slices"
)

// RouteKind identifies every top-level screen inside a Nova window tab.
type RouteKind string

const (
	RouteNew              RouteKind = "new"
	RouteThread           RouteKind = "thread"
	RouteThreads          RouteKind = "threads"
	RouteIssues           RouteKind = "issues"
	RouteIssueDetail      RouteKind = "issue_detail"
	RoutePulls            RouteKind = "pulls"
	RoutePullDetail       RouteKind = "pull_detail"
	RouteAutomations      RouteKind = "automations"
	RouteAutomationDetail RouteKind = "automation_detail"
	RouteDrive            RouteKind = "drive"
	RouteMemory           RouteKind = "memory"
	RouteExplore          RouteKind = "explore"
	RouteSettings         RouteKind = "settings"
)

// Route represents a navigable screen destination inside a window tab.
type Route struct {
	Kind    RouteKind `json:"kind"`
	ID      string    `json:"id,omitempty"`      // ThreadID, IssueCode/ID, PullID, AutomationID, VolumeID, etc.
	SubPath string    `json:"subPath,omitempty"` // Optional sub-resource path (e.g. drive file, settings row anchor)
	Section string    `json:"section,omitempty"` // Settings section ID (e.g. "general", "appearance", "models")
	Query   string    `json:"query,omitempty"`   // Optional filter/search query
	Label   string    `json:"label,omitempty"`   // Optional display title override
	Project string    `json:"project,omitempty"` // With RouteNew and a Query: the project the new thread is for
}

// IsSettings reports whether r renders inside SettingsSidebar mode.
func (r Route) IsSettings() bool {
	return r.Kind == RouteSettings
}

// Key returns a canonical string key uniquely identifying r.
func (r Route) Key() string {
	return fmt.Sprintf("%s:%s:%s:%s", r.Kind, r.ID, r.Section, r.SubPath)
}

// DefaultTitle returns a human-readable fallback title for r.
func (r Route) DefaultTitle() string {
	if r.Label != "" {
		return r.Label
	}
	switch r.Kind {
	case RouteNew:
		return "New thread"
	case RouteThread:
		if r.ID != "" {
			return "Thread " + r.ID
		}
		return "Thread"
	case RouteThreads:
		return "Threads"
	case RouteIssues:
		return "Issues"
	case RouteIssueDetail:
		if r.ID != "" {
			return r.ID
		}
		return "Issue"
	case RoutePulls:
		return "Pull requests"
	case RoutePullDetail:
		if r.ID != "" {
			return r.ID
		}
		return "Pull request"
	case RouteAutomations:
		return "Automations"
	case RouteAutomationDetail:
		if r.ID != "" {
			return "Automation " + r.ID
		}
		return "Automation"
	case RouteDrive:
		switch r.Section {
		case "memory":
			return "Drive · Memory"
		case "skills":
			return "Drive · Skills"
		case "mcp":
			return "Drive · MCP Servers"
		default:
			return "Drive"
		}
	case RouteMemory:
		return "Memory"
	case RouteExplore:
		return "Explore"
	case RouteSettings:
		if r.Section != "" {
			return "Settings · " + SettingsSectionTitle(r.Section)
		}
		return "Settings"
	default:
		return "Nova"
	}
}

// IconName returns the SF Symbol name associated with r.
func (r Route) IconName() string {
	switch r.Kind {
	case RouteNew:
		return "square.and.pencil"
	case RouteThread:
		return "bubble.left.and.bubble.right"
	case RouteThreads:
		return "tray.full"
	case RouteIssues, RouteIssueDetail:
		return "circle.inset.filled"
	case RoutePulls, RoutePullDetail:
		return "arrow.triangle.pull"
	case RouteAutomations, RouteAutomationDetail:
		return "bolt"
	case RouteDrive:
		return "externaldrive"
	case RouteMemory:
		return "brain"
	case RouteExplore:
		return "compass"
	case RouteSettings:
		return "gearshape"
	default:
		return "app"
	}
}

// Tab represents one browser-style tab in Nova's top DesktopTabStrip with its
// own Back/Forward history stack.
type Tab struct {
	ID         string  `json:"id"`
	Route      Route   `json:"route"`
	Title      string  `json:"title"`
	Icon       string  `json:"icon"`
	Pinned     bool    `json:"pinned,omitempty"`
	History    []Route `json:"history,omitempty"`
	HistoryIdx int     `json:"historyIdx"`
	BadgeCount int     `json:"badgeCount,omitempty"`
}

const maxClosedTabs = 20

// ActiveTab returns a pointer to the currently active window tab (or nil if none).
func (s *AppState) ActiveTab() *Tab {
	for i := range s.Tabs {
		if s.Tabs[i].ID == s.ActiveTabID {
			return &s.Tabs[i]
		}
	}
	if len(s.Tabs) > 0 {
		s.ActiveTabID = s.Tabs[0].ID
		return &s.Tabs[0]
	}
	return nil
}

// ActiveRoute returns the current route of the active tab.
func (s *AppState) ActiveRoute() Route {
	if tab := s.ActiveTab(); tab != nil {
		return tab.Route
	}
	return Route{Kind: RouteNew}
}

// HasNewThreadTab reports whether any open tab currently shows the New thread page.
func (s *AppState) HasNewThreadTab() bool {
	for i := range s.Tabs {
		if s.Tabs[i].Route.Kind == RouteNew {
			return true
		}
	}
	return false
}

func (s *AppState) focusNewThreadTab(route Route) *Tab {
	for i := range s.Tabs {
		if s.Tabs[i].Route.Kind == RouteNew {
			if route.Query != "" {
				s.Tabs[i].Route.Query, s.Tabs[i].Route.Project = route.Query, route.Project
				if idx := s.Tabs[i].HistoryIdx; idx >= 0 && idx < len(s.Tabs[i].History) {
					s.Tabs[i].History[idx] = s.Tabs[i].Route
				}
			}
			s.ActiveTabID = s.Tabs[i].ID
			s.syncRouteContext(s.Tabs[i].Route)
			return s.ActiveTab()
		}
	}
	return nil
}

// forget takes places that are gone out of a tab's history, so that Back and
// Forward don't lead there.
func (t *Tab) forget(gone func(Route) bool) {
	kept, idx := make([]Route, 0, len(t.History)), 0
	for i, r := range t.History {
		if !gone(r) && (len(kept) == 0 || kept[len(kept)-1].Key() != r.Key()) {
			kept = append(kept, r)
		}
		if i == t.HistoryIdx {
			idx = max(0, len(kept)-1)
		}
	}
	t.History, t.HistoryIdx = kept, idx
}

// NewTab opens and selects a new window tab positioned after pinned tabs or at the end.
func (s *AppState) NewTab(route Route) *Tab {
	if route.Kind == "" {
		route.Kind = RouteNew
	}
	if route.Kind == RouteNew {
		if existing := s.focusNewThreadTab(route); existing != nil {
			s.Touch(DomainNav)
			return existing
		}
	}
	s.visited, s.visits = route.Key(), s.visits+1
	if route.Kind == RouteSettings && route.Section == "" {
		route.Section = s.Sidebar.ActiveSettingsSection
		if route.Section == "" {
			route.Section = "general"
		}
	}
	tab := Tab{
		ID:         s.nextID("tab"),
		Route:      route,
		Title:      s.resolveRouteTitle(route),
		Icon:       route.IconName(),
		History:    []Route{route},
		HistoryIdx: 0,
	}
	s.Tabs = append(s.Tabs, tab)
	s.ActiveTabID = tab.ID
	s.syncRouteContext(route)
	s.Touch(DomainNav)
	return s.ActiveTab()
}

// CloseTab closes the tab with id, pushes it onto the reopen stack (max 20),
// and selects a sensible neighbor. If the last tab is closed, a fresh New Thread
// tab is created so the window is never tabless.
func (s *AppState) CloseTab(id string) bool {
	idx := s.tabIndex(id)
	if idx < 0 {
		return false
	}
	closed := s.Tabs[idx]
	s.ClosedTabs = append(s.ClosedTabs, closed)
	if len(s.ClosedTabs) > maxClosedTabs {
		s.ClosedTabs = s.ClosedTabs[len(s.ClosedTabs)-maxClosedTabs:]
	}
	s.Tabs = slices.Delete(s.Tabs, idx, idx+1)
	if len(s.Tabs) == 0 {
		s.NewTab(Route{Kind: RouteNew})
		return true
	}
	if s.ActiveTabID == id {
		nextIdx := idx
		if nextIdx >= len(s.Tabs) {
			nextIdx = len(s.Tabs) - 1
		}
		s.ActiveTabID = s.Tabs[nextIdx].ID
		s.syncRouteContext(s.Tabs[nextIdx].Route)
	}
	s.Touch(DomainNav)
	return true
}

// CloseOtherTabs closes every unpinned tab except id.
func (s *AppState) CloseOtherTabs(id string) {
	if s.tabIndex(id) < 0 {
		return
	}
	kept := make([]Tab, 0, len(s.Tabs))
	for _, tab := range s.Tabs {
		if tab.ID == id || tab.Pinned {
			kept = append(kept, tab)
			continue
		}
		s.ClosedTabs = append(s.ClosedTabs, tab)
	}
	if len(s.ClosedTabs) > maxClosedTabs {
		s.ClosedTabs = s.ClosedTabs[len(s.ClosedTabs)-maxClosedTabs:]
	}
	s.Tabs = kept
	s.ActiveTabID = id
	if tab := s.ActiveTab(); tab != nil {
		s.syncRouteContext(tab.Route)
	}
	s.Touch(DomainNav)
}

// ReopenClosedTab restores the most recently closed tab and selects it.
func (s *AppState) ReopenClosedTab() bool {
	if len(s.ClosedTabs) == 0 {
		return false
	}
	last := s.ClosedTabs[len(s.ClosedTabs)-1]
	s.ClosedTabs = s.ClosedTabs[:len(s.ClosedTabs)-1]
	if last.Route.Kind == RouteNew {
		if existing := s.focusNewThreadTab(last.Route); existing != nil {
			s.Touch(DomainNav)
			return true
		}
	}
	if last.ID == "" || s.tabIndex(last.ID) >= 0 {
		last.ID = s.nextID("tab")
	}
	if last.Pinned {
		insertAt := s.pinnedCount()
		s.Tabs = slices.Insert(s.Tabs, insertAt, last)
	} else {
		s.Tabs = append(s.Tabs, last)
	}
	s.ActiveTabID = last.ID
	s.syncRouteContext(last.Route)
	s.Touch(DomainNav)
	return true
}

// TogglePinTab pins or unpins a tab, keeping all pinned tabs grouped on the left.
func (s *AppState) TogglePinTab(id string) bool {
	idx := s.tabIndex(id)
	if idx < 0 {
		return false
	}
	tab := s.Tabs[idx]
	tab.Pinned = !tab.Pinned
	s.Tabs = slices.Delete(s.Tabs, idx, idx+1)
	insertAt := s.pinnedCount()
	s.Tabs = slices.Insert(s.Tabs, insertAt, tab)
	s.Touch(DomainNav)
	return true
}

// SelectTab activates the tab with id.
func (s *AppState) SelectTab(id string) bool {
	idx := s.tabIndex(id)
	if idx < 0 {
		return false
	}
	s.ActiveTabID = id
	s.syncRouteContext(s.Tabs[idx].Route)
	s.Touch(DomainNav)
	return true
}

// SelectTabIndex activates the tab at zero-based index (past the end: the last one).
func (s *AppState) SelectTabIndex(idx int) bool {
	if len(s.Tabs) == 0 || idx < 0 {
		return false
	}
	if idx >= len(s.Tabs) {
		idx = len(s.Tabs) - 1
	}
	s.ActiveTabID = s.Tabs[idx].ID
	s.syncRouteContext(s.Tabs[idx].Route)
	s.Touch(DomainNav)
	return true
}

// NextTab selects the next tab, wrapping around.
func (s *AppState) NextTab() {
	if len(s.Tabs) <= 1 {
		return
	}
	idx := s.tabIndex(s.ActiveTabID)
	next := (idx + 1) % len(s.Tabs)
	s.SelectTabIndex(next)
}

// PrevTab selects the previous tab, wrapping around.
func (s *AppState) PrevTab() {
	if len(s.Tabs) <= 1 {
		return
	}
	idx := s.tabIndex(s.ActiveTabID)
	prev := (idx - 1 + len(s.Tabs)) % len(s.Tabs)
	s.SelectTabIndex(prev)
}

// MoveTab reorders fromID to the slot currently occupied by toID while keeping
// pinned tabs grouped before unpinned tabs.
func (s *AppState) MoveTab(fromID, toID string) bool {
	if fromID == "" || toID == "" || fromID == toID {
		return false
	}
	fromIdx := s.tabIndex(fromID)
	toIdx := s.tabIndex(toID)
	if fromIdx < 0 || toIdx < 0 {
		return false
	}
	moving := s.Tabs[fromIdx]
	target := s.Tabs[toIdx]
	if moving.Pinned != target.Pinned {
		return false
	}
	// It lands where the target was: after it when moving right.
	s.Tabs = slices.Delete(s.Tabs, fromIdx, fromIdx+1)
	s.Tabs = slices.Insert(s.Tabs, toIdx, moving)
	s.Touch(DomainNav)
	return true
}

// Visits counts how often a link, the palette or a button led to route's
// place last, and is 0 when one is there by Back, Forward or another tab.
func (s *AppState) Visits(route Route) uint64 {
	if s.visited != route.Key() {
		return 0
	}
	return s.visits
}

// Navigate navigates the active tab to route and pushes it onto that tab's history stack.
func (s *AppState) Navigate(route Route) {
	if route.Kind == "" {
		route.Kind = RouteNew
	}
	if route.Kind == RouteNew {
		if existing := s.focusNewThreadTab(route); existing != nil {
			s.Touch(DomainNav)
			return
		}
	}
	s.visited, s.visits = route.Key(), s.visits+1
	if route.Kind == RouteSettings && route.Section == "" {
		route.Section = s.Sidebar.ActiveSettingsSection
		if route.Section == "" {
			route.Section = "general"
		}
	}
	tab := s.ActiveTab()
	if tab == nil {
		s.NewTab(route)
		return
	}
	if tab.Route.Key() == route.Key() {
		tab.Title = s.resolveRouteTitle(route)
		tab.Icon = route.IconName()
		s.syncRouteContext(route)
		s.Touch(DomainNav)
		return
	}
	// Truncate forward history when branching from middle of stack.
	if tab.HistoryIdx >= 0 && tab.HistoryIdx+1 < len(tab.History) {
		tab.History = append([]Route(nil), tab.History[:tab.HistoryIdx+1]...)
	}
	tab.History = append(tab.History, route)
	tab.HistoryIdx = len(tab.History) - 1
	tab.Route = route
	tab.Title = s.resolveRouteTitle(route)
	tab.Icon = route.IconName()
	s.syncRouteContext(route)
	s.Touch(DomainNav)
}

// OpenOrFocusThread switches to an existing tab showing threadID when
// SwitchExistingTab is enabled, otherwise navigates the active tab.
func (s *AppState) OpenOrFocusThread(threadID string) {
	if s.Preferences.SwitchExistingTab {
		for _, tab := range s.Tabs {
			if tab.Route.Kind == RouteThread && tab.Route.ID == threadID {
				s.SelectTab(tab.ID)
				return
			}
		}
	}
	s.Navigate(Route{Kind: RouteThread, ID: threadID})
}

// OpenOrFocusThreadMessage opens threadID and schedules the timeline to scroll
// to messageID once that message is loaded.
func (s *AppState) OpenOrFocusThreadMessage(threadID, messageID string) {
	s.JumpToMessage(threadID, messageID)
	s.OpenOrFocusThread(threadID)
}

// JumpToMessage has the chat of threadID scroll to messageID once it shows and
// has that message.
func (s *AppState) JumpToMessage(threadID, messageID string) {
	if messageID == "" {
		return
	}
	if s.PendingMessageJump == nil {
		s.PendingMessageJump = make(map[string]string)
	}
	s.PendingMessageJump[threadID] = messageID
	s.Touch(DomainNav)
}

// PendingMessageJumpFor returns the pending scroll target message ID for threadID.
func (s *AppState) PendingMessageJumpFor(threadID string) string {
	return s.PendingMessageJump[threadID]
}

// ClearPendingMessageJump clears the pending scroll target for threadID.
func (s *AppState) ClearPendingMessageJump(threadID string) {
	delete(s.PendingMessageJump, threadID)
}

// CanBack reports whether the active tab can navigate backward in history.
func (s *AppState) CanBack() bool {
	tab := s.ActiveTab()
	return tab != nil && tab.HistoryIdx > 0
}

// CanForward reports whether the active tab can navigate forward in history.
func (s *AppState) CanForward() bool {
	tab := s.ActiveTab()
	return tab != nil && tab.HistoryIdx >= 0 && tab.HistoryIdx+1 < len(tab.History)
}

// Back steps the active tab backward one entry in its history stack.
func (s *AppState) Back() bool {
	tab := s.ActiveTab()
	if tab == nil || tab.HistoryIdx <= 0 {
		return false
	}
	tab.HistoryIdx--
	tab.Route = tab.History[tab.HistoryIdx]
	tab.Title = s.resolveRouteTitle(tab.Route)
	tab.Icon = tab.Route.IconName()
	s.syncRouteContext(tab.Route)
	s.Touch(DomainNav)
	return true
}

// Forward steps the active tab forward one entry in its history stack.
func (s *AppState) Forward() bool {
	tab := s.ActiveTab()
	if tab == nil || tab.HistoryIdx+1 >= len(tab.History) {
		return false
	}
	tab.HistoryIdx++
	tab.Route = tab.History[tab.HistoryIdx]
	tab.Title = s.resolveRouteTitle(tab.Route)
	tab.Icon = tab.Route.IconName()
	s.syncRouteContext(tab.Route)
	s.Touch(DomainNav)
	return true
}

func (s *AppState) tabIndex(id string) int {
	for i := range s.Tabs {
		if s.Tabs[i].ID == id {
			return i
		}
	}
	return -1
}

func (s *AppState) pinnedCount() int {
	n := 0
	for _, tab := range s.Tabs {
		if tab.Pinned {
			n++
		}
	}
	return n
}

func (s *AppState) syncRouteContext(route Route) {
	s.askKeyboardFor(route)
	if route.Kind == RouteThread {
		if route.ID != s.LastThreadID {
			s.addedProject, s.projectAdded = "", false
		}
		s.LastThreadID = route.ID
	}
	if route.Kind == RouteSettings && route.Section != "" {
		s.Sidebar.ActiveSettingsSection = route.Section
	}
}

func (s *AppState) resolveRouteTitle(route Route) string {
	if route.Label != "" {
		return route.Label
	}
	switch route.Kind {
	case RouteThread:
		if th, ok := s.FindThread(route.ID); ok && th.Title != "" {
			return th.Title
		}
	case RouteIssueDetail:
		for _, is := range s.Issues {
			if is.ID == route.ID || is.Code == route.ID {
				if is.Code != "" {
					return is.Code + " · " + is.Title
				}
				return is.Title
			}
		}
	case RoutePullDetail:
		for _, pr := range s.Pulls {
			if pr.ID == route.ID {
				return fmt.Sprintf("#%d · %s", pr.Number, pr.Title)
			}
		}
	case RouteAutomationDetail:
		for _, a := range s.Automations {
			if a.ID == route.ID && a.Name != "" {
				return a.Name
			}
		}
	}
	return route.DefaultTitle()
}

// SettingsSectionTitle returns the display label for a settings section slug.
func SettingsSectionTitle(slug string) string {
	switch slug {
	case "general":
		return "General"
	case "appearance":
		return "Appearance"
	case "profile":
		return "Profile"
	case "notifications":
		return "Notifications"
	case "shortcuts":
		return "Shortcuts"
	case "models":
		return "Models & providers"
	case "accounts":
		return "Account pool"
	case "projects":
		return "Projects & setup"
	case "mcp":
		return "MCP & plugins"
	case "devices":
		return "Machines & sandboxes"
	case "import":
		return "Import sessions"
	case "instructions":
		return "Instructions"
	case "skills":
		return "Skills"
	case "threads":
		return "Threads"
	case "git":
		return "Git & pull requests"
	case "issue-states":
		return "Issue states"
	case "usage":
		return "Usage & cost"
	default:
		return slug
	}
}
