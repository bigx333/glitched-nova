package state

import (
	"fmt"
	"slices"
)

// PaneKind identifies every content pane tab supported inside a Thread's TileSurface.
type PaneKind string

const (
	PaneChat           PaneKind = "chat"
	PaneOverview       PaneKind = "overview"
	PaneFiles          PaneKind = "files"
	PaneFile           PaneKind = "file"
	PaneDriveFile      PaneKind = "drive_file"
	PaneAttachment     PaneKind = "attachment"
	PaneDiffs          PaneKind = "diffs"
	PaneShell          PaneKind = "shell"
	PaneBrowser        PaneKind = "browser"
	PaneServicePreview PaneKind = "service_preview"
	// PanePreview aliases PaneServicePreview for visual artifact & localhost previews.
	PanePreview       PaneKind = PaneServicePreview
	PanePR            PaneKind = "pr"
	PaneIssue         PaneKind = "issue"
	PaneCaptainIssues PaneKind = "captain_issues"
	PaneTask          PaneKind = "task"
	PaneSideThread    PaneKind = "side_thread"
	PaneSetup         PaneKind = "setup"
)

// PaneKindInfo provides display label and SF Symbol icon metadata for a PaneKind.
type PaneKindInfo struct {
	Kind  PaneKind
	Label string
	Icon  string
}

// AddablePaneKinds lists the standard pane kinds surfaced in a tile leaf's "+" menu.
func AddablePaneKinds() []PaneKindInfo {
	return []PaneKindInfo{
		{Kind: PaneOverview, Label: "Overview", Icon: "square.grid.2x2"},
		{Kind: PaneFiles, Label: "Files", Icon: "folder"},
		{Kind: PaneDiffs, Label: "Diffs", Icon: "doc.on.doc"},
		{Kind: PaneShell, Label: "Shell", Icon: "terminal"},
		{Kind: PaneServicePreview, Label: "Preview", Icon: "globe"},
		{Kind: PaneBrowser, Label: "Browser", Icon: "safari"},
		{Kind: PanePR, Label: "Pull request", Icon: "arrow.triangle.pull"},
		{Kind: PaneIssue, Label: "Issue", Icon: "circle.inset.filled"},
		{Kind: PaneTask, Label: "Subagent task", Icon: "sparkles"},
		{Kind: PaneSideThread, Label: "Side thread", Icon: "bubble.left.and.bubble.right"},
		{Kind: PaneSetup, Label: "Setup", Icon: "wrench.and.screwdriver"},
	}
}

// PaneKindMeta returns the default label and SF Symbol name for kind.
func PaneKindMeta(kind PaneKind) (label, icon string) {
	switch kind {
	case PaneChat:
		return "Chat", "bubble.left.and.bubble.right"
	case PaneOverview:
		return "Overview", "square.grid.2x2"
	case PaneFiles:
		return "Files", "folder"
	case PaneFile:
		return "File", "doc.text"
	case PaneDriveFile:
		return "Drive file", "externaldrive"
	case PaneAttachment:
		return "Attachment", "paperclip"
	case PaneDiffs:
		return "Diffs", "doc.on.doc"
	case PaneShell:
		return "Shell", "terminal"
	case PaneBrowser:
		return "Browser", "safari"
	case PaneServicePreview:
		return "Preview", "globe"
	case PanePR:
		return "PR", "arrow.triangle.pull"
	case PaneIssue:
		return "Issue", "circle.inset.filled"
	case PaneCaptainIssues:
		return "Captain issues", "circle.inset.filled"
	case PaneTask:
		return "Task", "sparkles"
	case PaneSideThread:
		return "Side thread", "bubble.left.and.bubble.right"
	case PaneSetup:
		return "Setup", "wrench.and.screwdriver"
	default:
		return string(kind), "doc"
	}
}

// PaneTab is a single tab living inside a leaf TileNode.
type PaneTab struct {
	ID         string   `json:"id"`
	Kind       PaneKind `json:"kind"`
	Title      string   `json:"title"`
	Icon       string   `json:"icon,omitempty"`
	ResourceID string   `json:"resourceId,omitempty"` // e.g. terminalID, prID, issueID, sideThreadID
	Path       string   `json:"path,omitempty"`       // e.g. workspace-relative file path or preview URL
	Pinned     bool     `json:"pinned,omitempty"`
	Closable   bool     `json:"closable"`
	Dirty      bool     `json:"dirty,omitempty"`
}

// SplitAxis defines the orientation of an internal split TileNode.
type SplitAxis string

const (
	AxisRow SplitAxis = "row" // Left | Right (ui.SplitPercent)
	AxisCol SplitAxis = "col" // Top / Bottom (ui.SplitVerticalPercent)
)

// DropZone identifies where a dragged PaneTab lands on a target leaf.
type DropZone string

const (
	DropCenter DropZone = "center"
	DropLeft   DropZone = "left"
	DropRight  DropZone = "right"
	DropTop    DropZone = "top"
	DropBottom DropZone = "bottom"
)

// TileNode is a recursive binary-split layout tree node:
// either a Split (IsSplit == true) with Axis, Ratio, First, Second,
// or a Leaf (IsSplit == false) holding Tabs and ActiveTabID.
type TileNode struct {
	ID string `json:"id"`

	// Split fields (when IsSplit == true)
	IsSplit  bool      `json:"isSplit,omitempty"`
	Axis     SplitAxis `json:"axis,omitempty"`
	Ratio    float32   `json:"ratio,omitempty"`    // Normalized [0.15..0.85], default 0.5
	RatioPct float32   `json:"ratioPct,omitempty"` // Percentage [15..85] bound directly to ui.SplitPercent
	First    *TileNode `json:"first,omitempty"`
	Second   *TileNode `json:"second,omitempty"`

	// Leaf fields (when IsSplit == false)
	Tabs        []PaneTab `json:"tabs,omitempty"`
	ActiveTabID string    `json:"activeTabId,omitempty"`
}

// SyncRatioFromPct keeps Ratio (0..1) aligned after ui.SplitPercent mutates RatioPct (0..100).
func (n *TileNode) SyncRatioFromPct() {
	if n == nil || !n.IsSplit {
		return
	}
	pct := clampFloat32(n.RatioPct, 15, 85)
	n.RatioPct = pct
	n.Ratio = pct / 100
}

// SetRatio updates both Ratio (0..1) and RatioPct (0..100).
func (n *TileNode) SetRatio(r float32) {
	if n == nil || !n.IsSplit {
		return
	}
	r = clampFloat32(r, 0.15, 0.85)
	n.Ratio = r
	n.RatioPct = r * 100
}

// ActiveTab returns the active PaneTab of a leaf node (or nil).
func (n *TileNode) ActiveTab() *PaneTab {
	if n == nil || n.IsSplit || len(n.Tabs) == 0 {
		return nil
	}
	for i := range n.Tabs {
		if n.Tabs[i].ID == n.ActiveTabID {
			return &n.Tabs[i]
		}
	}
	n.ActiveTabID = n.Tabs[0].ID
	return &n.Tabs[0]
}

// FindNode locates any node (split or leaf) by ID.
func (n *TileNode) FindNode(id string) *TileNode {
	if n == nil {
		return nil
	}
	if n.ID == id {
		return n
	}
	if n.IsSplit {
		if found := n.First.FindNode(id); found != nil {
			return found
		}
		return n.Second.FindNode(id)
	}
	return nil
}

// FirstLeaf returns the leftmost/topmost leaf in the subtree.
func (n *TileNode) FirstLeaf() *TileNode {
	if n == nil {
		return nil
	}
	if !n.IsSplit {
		return n
	}
	if leaf := n.First.FirstLeaf(); leaf != nil {
		return leaf
	}
	return n.Second.FirstLeaf()
}

// LastLeaf returns the rightmost/bottommost leaf in the subtree.
func (n *TileNode) LastLeaf() *TileNode {
	if n == nil {
		return nil
	}
	if !n.IsSplit {
		return n
	}
	if leaf := n.Second.LastLeaf(); leaf != nil {
		return leaf
	}
	return n.First.LastLeaf()
}

// LeafCount counts all leaf panes in the subtree.
func (n *TileNode) LeafCount() int {
	if n == nil {
		return 0
	}
	if !n.IsSplit {
		return 1
	}
	return n.First.LeafCount() + n.Second.LeafCount()
}

// ThreadLayout stores the tiling workspace state for a single Thread.
type ThreadLayout struct {
	ThreadID       string    `json:"threadId"`
	Root           *TileNode `json:"root"`
	ActivePaneID   string    `json:"activePaneId"`
	ExpandedPaneID string    `json:"expandedPaneId,omitempty"`

	// HiddenSide is the side panel while it is hidden: out of view, but still
	// open, so its shells and pages keep running. It is the whole split tree,
	// with an empty hiddenChatSlot leaf where the pane left in view goes back.
	HiddenSide *TileNode `json:"hiddenSide,omitempty"`
}

// ChatOnScreen returns the thread whose chat the window shows, or "". Another
// tab of the chat's pane hides it, and so does another pane that is expanded.
func (s *AppState) ChatOnScreen() string {
	r := s.ActiveRoute()
	if r.Kind != RouteThread {
		return ""
	}
	l := s.LayoutForThread(r.ID)
	root := l.Root
	if l.ExpandedPaneID != "" {
		if n := root.FindNode(l.ExpandedPaneID); n != nil && !n.IsSplit {
			root = n
		}
	}
	if _, tab := findActiveTabOfKind(root, PaneChat); tab == nil {
		return ""
	}
	return r.ID
}

// hiddenChatSlot is the ID of the leaf holding the chat's place in HiddenSide.
const hiddenChatSlot = "hidden-chat-slot"

// ChatLeaf returns the pane holding the thread's Chat tab, or nil. Chat is the
// thread's fixed pane; every other pane makes up the side panel.
func (l *ThreadLayout) ChatLeaf() *TileNode {
	if l == nil {
		return nil
	}
	leaf, _ := findFirstTabOfKind(l.Root, PaneChat)
	return leaf
}

// lastSideLeaf returns the last pane that does not hold Chat, or nil when the
// side panel is closed.
func (l *ThreadLayout) lastSideLeaf() *TileNode {
	chat := l.ChatLeaf()
	if chat == nil {
		return l.Root.LastLeaf()
	}
	return removedLeaf(l.Root, chat.ID).LastLeaf()
}

// SideCorner returns the pane in the side panel's top-right corner, or nil
// while the panel is hidden.
func (l *ThreadLayout) SideCorner() *TileNode {
	if l == nil || l.Root.LeafCount() <= 1 {
		return nil
	}
	n := removedLeaf(l.Root, l.fixedLeaf().ID)
	for n != nil && n.IsSplit {
		if n.Axis == AxisCol {
			n = n.First
		} else {
			n = n.Second
		}
	}
	return n
}

// fixedLeaf returns the pane that stays when the side panel hides: Chat's, or
// the first in a layout without one.
func (l *ThreadLayout) fixedLeaf() *TileNode {
	if chat := l.ChatLeaf(); chat != nil {
		return chat
	}
	return l.Root.FirstLeaf()
}

// DefaultThreadLayout constructs Nova's signature initial thread workspace:
// a left "main" leaf with a pinned Chat tab and a right "side" inspector leaf
// with Overview, Diffs, and Files tabs.
func DefaultThreadLayout(threadID string) *ThreadLayout {
	mainLeaf := &TileNode{
		ID: "main",
		Tabs: []PaneTab{
			{
				ID:       "tab-chat",
				Kind:     PaneChat,
				Title:    "Chat",
				Icon:     "bubble.left.and.bubble.right",
				Pinned:   true,
				Closable: false,
			},
		},
		ActiveTabID: "tab-chat",
	}
	sideLeaf := &TileNode{
		ID: "side",
		Tabs: []PaneTab{
			{ID: "tab-overview", Kind: PaneOverview, Title: "Overview", Icon: "square.grid.2x2", Closable: true},
			{ID: "tab-diffs", Kind: PaneDiffs, Title: "Diffs", Icon: "doc.on.doc", Closable: true},
			{ID: "tab-files", Kind: PaneFiles, Title: "Files", Icon: "folder", Closable: true},
		},
		ActiveTabID: "tab-overview",
	}
	root := &TileNode{
		ID:       "split-root",
		IsSplit:  true,
		Axis:     AxisRow,
		Ratio:    0.55,
		RatioPct: 55,
		First:    mainLeaf,
		Second:   sideLeaf,
	}
	return &ThreadLayout{
		ThreadID:     threadID,
		Root:         root,
		ActivePaneID: "main",
	}
}

// LayoutForThread returns (creating lazily if absent) the ThreadLayout for threadID.
func (s *AppState) LayoutForThread(threadID string) *ThreadLayout {
	if s.Layouts == nil {
		s.Layouts = make(map[string]*ThreadLayout)
	}
	if l, ok := s.Layouts[threadID]; ok && l != nil && l.Root != nil {
		return l
	}
	l := DefaultThreadLayout(threadID)
	s.Layouts[threadID] = l
	return l
}

// OpenPaneTab opens (or focuses an existing matching) PaneTab inside leafID.
// When leafID is empty, non-chat tabs target the secondary leaf (opening a side
// split if only one leaf exists).
func (s *AppState) OpenPaneTab(threadID, leafID string, tab PaneTab) string {
	l := s.LayoutForThread(threadID)
	if tab.Title == "" || tab.Icon == "" {
		defLabel, defIcon := PaneKindMeta(tab.Kind)
		if tab.Title == "" {
			tab.Title = defLabel
		}
		if tab.Icon == "" {
			tab.Icon = defIcon
		}
	}
	if tab.Kind != PaneChat && !tab.Pinned {
		tab.Closable = true
	}

	// A tool opened while the side panel is hidden brings the panel back,
	// unless the pane in view already has it.
	if tab.Kind != PaneChat && l.HiddenSide != nil && l.Root.LeafCount() == 1 && (leafID == "" || l.Root.FindNode(leafID) == nil) {
		if shown, _ := findMatchingTab(l.Root, tab); shown == nil || tab.Kind == PaneShell || tab.Kind == PaneSideThread {
			s.ToggleRightPane(threadID)
			if leaf := leafWithTab(l.Root, tab.ID); leaf != nil {
				s.FocusPaneTab(threadID, leaf.ID, tab.ID)
				return tab.ID
			}
		}
	}

	// Deduplicate singleton / same-resource tabs across the layout (except shell/task).
	if tab.Kind != PaneShell && tab.Kind != PaneSideThread {
		if existingLeaf, existingTab := findMatchingTab(l.Root, tab); existingLeaf != nil {
			existingLeaf.ActiveTabID = existingTab.ID
			l.ActivePaneID = existingLeaf.ID
			l.ExpandedPaneID = ""
			s.Touch(DomainTiles)
			return existingTab.ID
		}
	}

	if tab.ID == "" {
		tab.ID = s.nextID("pane-tab")
	}

	var target *TileNode
	if leafID != "" {
		if n := l.Root.FindNode(leafID); n != nil && !n.IsSplit {
			target = n
		}
	}
	if target == nil {
		if tab.Kind == PaneChat {
			target = l.Root.FirstLeaf()
		} else if l.Root.LeafCount() > 1 {
			target = l.lastSideLeaf()
		} else {
			// Split single pane horizontally to open inspector pane on the right.
			newLeaf := &TileNode{
				ID:          s.nextID("pane"),
				Tabs:        []PaneTab{tab},
				ActiveTabID: tab.ID,
			}
			l.Root = &TileNode{
				ID:       s.nextID("split"),
				IsSplit:  true,
				Axis:     AxisRow,
				Ratio:    0.55,
				RatioPct: 55,
				First:    l.Root,
				Second:   newLeaf,
			}
			l.ActivePaneID = newLeaf.ID
			l.ExpandedPaneID = ""
			s.Touch(DomainTiles)
			return tab.ID
		}
	}

	target.Tabs = append(target.Tabs, tab)
	target.ActiveTabID = tab.ID
	l.ActivePaneID = target.ID
	if l.ExpandedPaneID != "" && l.ExpandedPaneID != target.ID {
		l.ExpandedPaneID = ""
	}
	s.Touch(DomainTiles)
	return tab.ID
}

// EnsureShellTab activates an existing PaneShell tab in threadID's layout or
// opens a new one when none exists, returning the targeted tab's ID.
func (s *AppState) EnsureShellTab(threadID string) string {
	if s == nil {
		return ""
	}
	l := s.LayoutForThread(threadID)

	var foundLeaf *TileNode
	var foundTab *PaneTab

	if l.ActivePaneID != "" {
		if activeLeaf := l.Root.FindNode(l.ActivePaneID); activeLeaf != nil && !activeLeaf.IsSplit {
			if tab := activeLeaf.ActiveTab(); tab != nil && tab.Kind == PaneShell {
				foundLeaf, foundTab = activeLeaf, tab
			}
		}
	}
	if foundLeaf == nil {
		foundLeaf, foundTab = findActiveTabOfKind(l.Root, PaneShell)
	}
	if foundLeaf == nil {
		foundLeaf, foundTab = findFirstTabOfKind(l.Root, PaneShell)
	}

	if foundLeaf == nil && l.Root.LeafCount() == 1 {
		if hidden, _ := findFirstTabOfKind(l.HiddenSide, PaneShell); hidden != nil {
			s.ToggleRightPane(threadID)
			foundLeaf, foundTab = findFirstTabOfKind(l.Root, PaneShell)
		}
	}

	if foundLeaf != nil && foundTab != nil {
		foundLeaf.ActiveTabID = foundTab.ID
		l.ActivePaneID = foundLeaf.ID
		if l.ExpandedPaneID != "" && l.ExpandedPaneID != foundLeaf.ID {
			l.ExpandedPaneID = ""
		}
		s.Touch(DomainTiles)
		return foundTab.ID
	}

	return s.OpenPaneTab(threadID, "", PaneTab{
		Kind:     PaneShell,
		Title:    "Shell",
		Icon:     "terminal",
		Closable: true,
	})
}

// RequestClosePaneTab closes a tab as the user asks for, after a question if it
// has unsaved changes.
func (s *AppState) RequestClosePaneTab(threadID, leafID, tabID string) {
	l := s.LayoutForThread(threadID)
	leaf := l.Root.FindNode(leafID)
	if leaf == nil {
		leaf = l.HiddenSide.FindNode(leafID)
	}
	if leaf != nil {
		for _, t := range leaf.Tabs {
			if t.ID == tabID && t.Dirty {
				s.Confirm(fmt.Sprintf("Close %q without saving?", t.Title), "What you changed since the last save is lost.", "Close Without Saving", func() {
					s.ClosePaneTab(threadID, leafID, tabID)
				})
				return
			}
			if t.ID == tabID && t.Kind == PaneShell && s.BeforeCloseShell != nil {
				s.BeforeCloseShell(threadID, tabID, func() { s.ClosePaneTab(threadID, leafID, tabID) })
				return
			}
		}
	}
	s.ClosePaneTab(threadID, leafID, tabID)
}

// ClosePaneTab removes tabID from leafID, collapsing the leaf and promoting its
// sibling split when no tabs remain. Never leaves a thread with zero panes. It
// closes tabs of a hidden side panel too.
func (s *AppState) ClosePaneTab(threadID, leafID, tabID string) bool {
	l := s.LayoutForThread(threadID)
	leaf := l.Root.FindNode(leafID)
	hidden := false
	if leaf == nil {
		leaf = l.HiddenSide.FindNode(leafID)
		hidden = leaf != nil
	}
	if leaf == nil || leaf.IsSplit {
		return false
	}
	idx := -1
	for i := range leaf.Tabs {
		if leaf.Tabs[i].ID == tabID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return false
	}
	// Chat never closes, nor does a non-closable tab that is the layout's last.
	if leaf.Tabs[idx].Kind == PaneChat || (!leaf.Tabs[idx].Closable && l.Root.LeafCount() == 1 && len(leaf.Tabs) == 1) {
		return false
	}
	closedTab := leaf.Tabs[idx]
	leaf.Tabs = slices.Delete(leaf.Tabs, idx, idx+1)
	if closedTab.Kind == PaneShell {
		delete(s.pendingShellCommands, shellCommandKey{threadID: threadID, tabID: closedTab.ID})
	}
	if len(leaf.Tabs) > 0 {
		if leaf.ActiveTabID == tabID {
			nextIdx := min(idx, len(leaf.Tabs)-1)
			leaf.ActiveTabID = leaf.Tabs[nextIdx].ID
		}
		s.Touch(DomainTiles)
		return true
	}

	// Leaf is now empty: collapse it out of the tree.
	if hidden {
		l.HiddenSide = removeEmptyLeaf(l.HiddenSide, leafID)
		if l.HiddenSide.ID == hiddenChatSlot {
			l.HiddenSide = nil
		}
		s.Touch(DomainTiles)
		return true
	}
	if l.Root.ID == leafID {
		// Re-seed Chat tab if the sole root leaf became empty.
		leaf.Tabs = []PaneTab{{
			ID:       "tab-chat",
			Kind:     PaneChat,
			Title:    "Chat",
			Icon:     "bubble.left.and.bubble.right",
			Pinned:   true,
			Closable: false,
		}}
		leaf.ActiveTabID = "tab-chat"
		l.ExpandedPaneID = ""
		s.Touch(DomainTiles)
		return true
	}
	l.Root = removeEmptyLeaf(l.Root, leafID)
	if l.ExpandedPaneID == leafID {
		l.ExpandedPaneID = ""
	}
	if l.ActivePaneID == leafID || l.Root.FindNode(l.ActivePaneID) == nil {
		if first := l.Root.FirstLeaf(); first != nil {
			l.ActivePaneID = first.ID
		}
	}
	s.Touch(DomainTiles)
	return true
}

// CloseLeaf closes an entire tile leaf and its tabs (if another leaf exists).
// The pane holding Chat never closes. ToggleRightPane hides panes instead.
func (s *AppState) CloseLeaf(threadID, leafID string) bool {
	l := s.LayoutForThread(threadID)
	if l.Root.LeafCount() <= 1 {
		return false
	}
	leaf := l.Root.FindNode(leafID)
	if leaf == nil || leaf.IsSplit || leaf == l.ChatLeaf() {
		return false
	}
	for _, tab := range leaf.Tabs {
		if tab.Kind == PaneShell {
			delete(s.pendingShellCommands, shellCommandKey{threadID: threadID, tabID: tab.ID})
		}
	}
	l.Root = removeEmptyLeaf(l.Root, leafID)
	if l.ExpandedPaneID == leafID {
		l.ExpandedPaneID = ""
	}
	if l.ActivePaneID == leafID || l.Root.FindNode(l.ActivePaneID) == nil {
		if first := l.Root.FirstLeaf(); first != nil {
			l.ActivePaneID = first.ID
		}
	}
	s.Touch(DomainTiles)
	return true
}

// FocusPaneTab selects tabID inside leafID and marks leafID as the active pane.
func (s *AppState) FocusPaneTab(threadID, leafID, tabID string) bool {
	l := s.LayoutForThread(threadID)
	leaf := l.Root.FindNode(leafID)
	if leaf == nil || leaf.IsSplit {
		return false
	}
	if tabID != "" {
		found := false
		for _, t := range leaf.Tabs {
			if t.ID == tabID {
				found = true
				break
			}
		}
		if !found {
			return false
		}
		leaf.ActiveTabID = tabID
	}
	l.ActivePaneID = leafID
	s.Touch(DomainTiles)
	return true
}

// MovePaneTab moves tabID from fromLeafID onto toLeafID in the specified DropZone
// (center merges into target leaf's tab strip; left/right/top/bottom splits target
// leaf into a binary split containing the moved tab in its own new leaf).
func (s *AppState) MovePaneTab(threadID, fromLeafID, tabID, toLeafID string, zone DropZone) bool {
	l := s.LayoutForThread(threadID)
	fromLeaf := l.Root.FindNode(fromLeafID)
	toLeaf := l.Root.FindNode(toLeafID)
	if fromLeaf == nil || toLeaf == nil || fromLeaf.IsSplit || toLeaf.IsSplit {
		return false
	}
	// Moving a leaf's only tab onto itself is a no-op.
	if fromLeafID == toLeafID && len(fromLeaf.Tabs) <= 1 {
		return false
	}
	if fromLeafID == toLeafID && zone == DropCenter {
		// Focus it (no-op merge onto same leaf).
		fromLeaf.ActiveTabID = tabID
		l.ActivePaneID = fromLeafID
		return true
	}

	idx := -1
	for i := range fromLeaf.Tabs {
		if fromLeaf.Tabs[i].ID == tabID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return false
	}
	moved := fromLeaf.Tabs[idx]
	fromLeaf.Tabs = slices.Delete(fromLeaf.Tabs, idx, idx+1)
	if len(fromLeaf.Tabs) > 0 && fromLeaf.ActiveTabID == tabID {
		fromLeaf.ActiveTabID = fromLeaf.Tabs[min(idx, len(fromLeaf.Tabs)-1)].ID
	}

	if zone == DropCenter || zone == "" {
		toLeaf.Tabs = append(toLeaf.Tabs, moved)
		toLeaf.ActiveTabID = moved.ID
		l.ActivePaneID = toLeaf.ID
	} else {
		newLeaf := &TileNode{
			ID:          s.nextID("pane"),
			Tabs:        []PaneTab{moved},
			ActiveTabID: moved.ID,
		}
		axis := AxisRow
		if zone == DropTop || zone == DropBottom {
			axis = AxisCol
		}
		first, second := toLeaf, newLeaf
		if zone == DropLeft || zone == DropTop {
			first, second = newLeaf, toLeaf
		}
		replacement := &TileNode{
			ID:       s.nextID("split"),
			IsSplit:  true,
			Axis:     axis,
			Ratio:    0.5,
			RatioPct: 50,
			First:    first,
			Second:   second,
		}
		l.Root = replaceNode(l.Root, toLeafID, replacement)
		l.ActivePaneID = newLeaf.ID
	}

	// Clean up emptied source leaf if all its tabs moved away.
	if len(fromLeaf.Tabs) == 0 {
		l.Root = removeEmptyLeaf(l.Root, fromLeafID)
		if l.ExpandedPaneID == fromLeafID {
			l.ExpandedPaneID = ""
		}
	}
	l.ExpandedPaneID = ""
	s.Touch(DomainTiles)
	return true
}

// SetSplitRatio updates a split node's normalized ratio in [0.15..0.85].
func (s *AppState) SetSplitRatio(threadID, splitID string, ratio float32) bool {
	l := s.LayoutForThread(threadID)
	node := l.Root.FindNode(splitID)
	if node == nil || !node.IsSplit {
		return false
	}
	node.SetRatio(ratio)
	s.Touch(DomainTiles)
	return true
}

// ResetSplitRatio resets a split node back to 0.5 (50%).
func (s *AppState) ResetSplitRatio(threadID, splitID string) bool {
	return s.SetSplitRatio(threadID, splitID, 0.5)
}

// ToggleRightPane shows or hides the side panel (Cmd+\): every pane but the
// one holding Chat, which stays put. Hiding closes nothing: the panel comes back
// with the same panes, tabs and width.
func (s *AppState) ToggleRightPane(threadID string) {
	l := s.LayoutForThread(threadID)
	chat := l.fixedLeaf()
	if l.Root.LeafCount() > 1 {
		// An expanded chat covers the panel, so showing it is the toggle.
		if l.ExpandedPaneID == chat.ID {
			l.ExpandedPaneID = ""
			s.Touch(DomainTiles)
			return
		}
		// Panes split off the chat while the panel was hidden join it.
		if l.HiddenSide != nil {
			l.Root = replaceNode(l.HiddenSide, hiddenChatSlot, l.Root)
		}
		l.HiddenSide = replaceNode(l.Root, chat.ID, &TileNode{ID: hiddenChatSlot})
		l.Root = chat
		l.ActivePaneID = chat.ID
		l.ExpandedPaneID = ""
		s.Touch(DomainTiles)
		return
	}

	if l.HiddenSide == nil {
		l.HiddenSide = &TileNode{
			ID:       s.nextID("split"),
			IsSplit:  true,
			Axis:     AxisRow,
			Ratio:    0.55,
			RatioPct: 55,
			First:    &TileNode{ID: hiddenChatSlot},
			Second:   s.newSidePane(chat),
		}
	}
	l.Root = replaceNode(l.HiddenSide, hiddenChatSlot, l.Root)
	l.HiddenSide = nil
	l.ActivePaneID = removedLeaf(l.Root, chat.ID).FirstLeaf().ID
	l.ExpandedPaneID = ""
	s.Touch(DomainTiles)
}

// newSidePane makes the pane of a new side panel: the tools docked into the
// chat's own tab strip, moved out of it, or else the default ones.
func (s *AppState) newSidePane(chat *TileNode) *TileNode {
	var own, docked []PaneTab
	for _, tab := range chat.Tabs {
		if tab.Kind == PaneChat {
			own = append(own, tab)
		} else {
			docked = append(docked, tab)
		}
	}
	if len(own) == 0 || len(docked) == 0 {
		docked = []PaneTab{
			{ID: s.nextID("pane-tab"), Kind: PaneOverview, Title: "Overview", Icon: "square.grid.2x2", Closable: true},
			{ID: s.nextID("pane-tab"), Kind: PaneDiffs, Title: "Diffs", Icon: "doc.on.doc", Closable: true},
			{ID: s.nextID("pane-tab"), Kind: PaneFiles, Title: "Files", Icon: "folder", Closable: true},
		}
		return &TileNode{ID: s.nextID("pane"), Tabs: docked, ActiveTabID: docked[0].ID}
	}
	side := &TileNode{ID: s.nextID("pane"), Tabs: docked, ActiveTabID: chat.ActiveTabID}
	side.ActiveTab() // falls back to the first tab when Chat was active
	chat.Tabs, chat.ActiveTabID = own, own[0].ID
	return side
}

// ToggleExpandPane maximizes a leaf pane to fill the TileSurface, or restores all tiles.
func (s *AppState) ToggleExpandPane(threadID, leafID string) {
	l := s.LayoutForThread(threadID)
	if l.ExpandedPaneID == leafID {
		l.ExpandedPaneID = ""
		s.Touch(DomainTiles)
		return
	}
	if n := l.Root.FindNode(leafID); n != nil && !n.IsSplit {
		l.ExpandedPaneID = leafID
		l.ActivePaneID = leafID
		s.Touch(DomainTiles)
	}
}

func findMatchingTab(n *TileNode, want PaneTab) (*TileNode, *PaneTab) {
	if n == nil {
		return nil, nil
	}
	if n.IsSplit {
		if l, t := findMatchingTab(n.First, want); l != nil {
			return l, t
		}
		return findMatchingTab(n.Second, want)
	}
	for i := range n.Tabs {
		cur := &n.Tabs[i]
		if cur.Kind == want.Kind && cur.ResourceID == want.ResourceID && cur.Path == want.Path {
			return n, cur
		}
	}
	return nil, nil
}

func findActiveTabOfKind(n *TileNode, kind PaneKind) (*TileNode, *PaneTab) {
	if n == nil {
		return nil, nil
	}
	if n.IsSplit {
		if l, t := findActiveTabOfKind(n.First, kind); l != nil {
			return l, t
		}
		return findActiveTabOfKind(n.Second, kind)
	}
	if tab := n.ActiveTab(); tab != nil && tab.Kind == kind {
		return n, tab
	}
	return nil, nil
}

func findFirstTabOfKind(n *TileNode, kind PaneKind) (*TileNode, *PaneTab) {
	if n == nil {
		return nil, nil
	}
	if n.IsSplit {
		if l, t := findFirstTabOfKind(n.First, kind); l != nil {
			return l, t
		}
		return findFirstTabOfKind(n.Second, kind)
	}
	for i := range n.Tabs {
		if n.Tabs[i].Kind == kind {
			return n, &n.Tabs[i]
		}
	}
	return nil, nil
}

// leafWithTab returns the leaf of n holding the tab tabID, or nil.
func leafWithTab(n *TileNode, tabID string) *TileNode {
	if n == nil || tabID == "" {
		return nil
	}
	if n.IsSplit {
		if leaf := leafWithTab(n.First, tabID); leaf != nil {
			return leaf
		}
		return leafWithTab(n.Second, tabID)
	}
	if slices.ContainsFunc(n.Tabs, func(tab PaneTab) bool { return tab.ID == tabID }) {
		return n
	}
	return nil
}

// removedLeaf returns the subtree n without the leaf targetID, leaving n as it
// is. It shares n's leaves, but copies the splits above the removed one.
func removedLeaf(n *TileNode, targetID string) *TileNode {
	if n == nil || (!n.IsSplit && n.ID == targetID) {
		return nil
	}
	if !n.IsSplit {
		return n
	}
	first, second := removedLeaf(n.First, targetID), removedLeaf(n.Second, targetID)
	if first == nil {
		return second
	}
	if second == nil {
		return first
	}
	cp := *n
	cp.First, cp.Second = first, second
	return &cp
}

func removeEmptyLeaf(n *TileNode, targetID string) *TileNode {
	if n == nil {
		return nil
	}
	if !n.IsSplit {
		if n.ID == targetID {
			return nil
		}
		return n
	}
	if n.First != nil && !n.First.IsSplit && n.First.ID == targetID {
		return n.Second
	}
	if n.Second != nil && !n.Second.IsSplit && n.Second.ID == targetID {
		return n.First
	}
	n.First = removeEmptyLeaf(n.First, targetID)
	n.Second = removeEmptyLeaf(n.Second, targetID)
	if n.First == nil {
		return n.Second
	}
	if n.Second == nil {
		return n.First
	}
	return n
}

func replaceNode(n *TileNode, targetID string, replacement *TileNode) *TileNode {
	if n == nil {
		return nil
	}
	if n.ID == targetID {
		return replacement
	}
	if n.IsSplit {
		n.First = replaceNode(n.First, targetID, replacement)
		n.Second = replaceNode(n.Second, targetID, replacement)
	}
	return n
}

func clampFloat32(v, lo, hi float32) float32 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// BrowserToggleMode is what a thread header's browser toggle does.
type BrowserToggleMode int

const (
	// BrowserToggleNone: no toggle; the app can't show pages.
	BrowserToggleNone BrowserToggleMode = iota
	// BrowserToggleOpen opens a new page for the thread in a floating
	// browser.
	BrowserToggleOpen
	// BrowserToggleShow shows the thread's hidden page in its floating
	// browser.
	BrowserToggleShow
	// BrowserToggleHide hides the thread's floating browser.
	BrowserToggleHide
	// BrowserToggleInPane: a pane shows the thread's page; the toggle
	// shows on, and does nothing.
	BrowserToggleInPane
)
