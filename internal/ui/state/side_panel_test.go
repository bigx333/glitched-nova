package state

import "testing"

func leafKinds(n *TileNode) []PaneKind {
	var out []PaneKind
	for _, tab := range n.Tabs {
		out = append(out, tab.Kind)
	}
	return out
}

func TestChatPaneNeverCloses(t *testing.T) {
	st := NewAppState(nil)
	l := st.LayoutForThread("t1")
	if st.CloseLeaf("t1", "main") || st.ClosePaneTab("t1", "main", "tab-chat") {
		t.Fatal("closed the chat pane")
	}
	if l.Root.LeafCount() != 2 || l.Root.FirstLeaf() != l.ChatLeaf() {
		t.Fatalf("layout changed: %+v", l.Root)
	}
}

func TestToggleRightPaneRestoresPanel(t *testing.T) {
	st := NewAppState(nil)
	l := st.LayoutForThread("t1")
	// Files goes between Chat and the rest, so Chat's own split is nested.
	st.MovePaneTab("t1", "side", "tab-files", "main", DropRight)
	st.SetSplitRatio("t1", l.Root.ID, 0.7)
	nested := l.Root.First.ID
	st.SetSplitRatio("t1", nested, 0.6)

	for range 2 {
		st.ToggleRightPane("t1")
		if l.Root != l.ChatLeaf() || l.ActivePaneID != "main" {
			t.Fatalf("want only chat after one toggle, got %d panes", l.Root.LeafCount())
		}
		st.ToggleRightPane("t1")
		if n := l.Root.FindNode(nested); l.Root.LeafCount() != 3 || l.Root.Ratio != 0.7 || n == nil || n.Ratio != 0.6 || n.First != l.ChatLeaf() {
			t.Fatalf("panel not restored: panes=%d root=%+v nested=%+v", l.Root.LeafCount(), l.Root, n)
		}
	}
}

func TestToggleRightPaneChatOnRight(t *testing.T) {
	st := NewAppState(nil)
	l := st.LayoutForThread("t1")
	st.MovePaneTab("t1", "main", "tab-chat", "side", DropRight)
	if l.Root.LastLeaf() != l.ChatLeaf() {
		t.Fatal("chat not on the right")
	}
	st.OpenPaneTab("t1", "", PaneTab{Kind: PaneShell})
	if got := l.ChatLeaf().Tabs; len(got) != 1 {
		t.Fatalf("shell opened inside the chat pane: %+v", got)
	}
	st.ToggleRightPane("t1")
	if l.Root != l.ChatLeaf() {
		t.Fatal("toggle hid the chat instead of the panel")
	}
}

func TestToggleRightPaneUndocksToolsFromChat(t *testing.T) {
	st := NewAppState(nil)
	l := st.LayoutForThread("t1")
	for _, id := range []string{"tab-overview", "tab-diffs", "tab-files"} {
		st.MovePaneTab("t1", "side", id, "main", DropCenter)
	}
	if l.Root.LeafCount() != 1 || len(l.Root.Tabs) != 4 {
		t.Fatalf("want all tabs merged into chat, got %+v", l.Root)
	}
	st.ToggleRightPane("t1")
	if l.Root.LeafCount() != 2 || len(l.ChatLeaf().Tabs) != 1 || len(l.Root.Second.Tabs) != 3 {
		t.Fatalf("tools stayed merged: chat=%v side=%v", leafKinds(l.Root.FirstLeaf()), leafKinds(l.Root.LastLeaf()))
	}
}

func TestToggleRightPaneShowsPanelBehindExpandedChat(t *testing.T) {
	st := NewAppState(nil)
	l := st.LayoutForThread("t1")
	st.ToggleExpandPane("t1", "main")
	st.ToggleRightPane("t1")
	if l.ExpandedPaneID != "" || l.Root.LeafCount() != 2 {
		t.Fatalf("panel still hidden: expanded=%q panes=%d", l.ExpandedPaneID, l.Root.LeafCount())
	}
}

func TestOpenToolWhileHiddenKeepsPanelTabs(t *testing.T) {
	st := NewAppState(nil)
	l := st.LayoutForThread("t1")
	st.ToggleRightPane("t1")
	if id := st.OpenPaneTab("t1", "", PaneTab{Kind: PaneDiffs}); id != "tab-diffs" {
		t.Fatalf("opened %q, want the panel's own Diffs tab", id)
	}
	side := l.Root.LastLeaf()
	if len(side.Tabs) != 3 || side.ActiveTabID != "tab-diffs" || len(l.ChatLeaf().Tabs) != 1 {
		t.Fatalf("panel tabs = %v, active %q", leafKinds(side), side.ActiveTabID)
	}

	st.ToggleRightPane("t1")
	id := st.OpenPaneTab("t1", "", PaneTab{Kind: PaneShell})
	side = l.Root.LastLeaf()
	if len(side.Tabs) != 4 || side.ActiveTabID != id {
		t.Fatalf("panel tabs = %v, active %q", leafKinds(side), side.ActiveTabID)
	}
}

func TestHiddenPanelReusesShell(t *testing.T) {
	st := NewAppState(nil)
	l := st.LayoutForThread("t1")
	shell := st.EnsureShellTab("t1")
	st.ToggleRightPane("t1")
	if got := st.EnsureShellTab("t1"); got != shell || l.HiddenSide != nil {
		t.Fatalf("shell = %q, want the hidden %q brought back", got, shell)
	}
}

func TestCloseTabInHiddenPanel(t *testing.T) {
	st := NewAppState(nil)
	l := st.LayoutForThread("t1")
	st.ToggleRightPane("t1")
	for _, id := range []string{"tab-overview", "tab-diffs", "tab-files"} {
		if !st.ClosePaneTab("t1", "side", id) {
			t.Fatalf("close hidden %s failed", id)
		}
	}
	if l.HiddenSide != nil || l.Root != l.ChatLeaf() {
		t.Fatalf("hidden=%+v root=%+v", l.HiddenSide, l.Root)
	}
}

func TestHidingKeepsPanesSplitOffWhileHidden(t *testing.T) {
	st := NewAppState(nil)
	l := st.LayoutForThread("t1")
	st.MovePaneTab("t1", "side", "tab-diffs", "main", DropCenter)
	st.ToggleRightPane("t1")
	st.MovePaneTab("t1", "main", "tab-diffs", "main", DropRight)
	st.ToggleRightPane("t1")
	st.ToggleRightPane("t1")
	for _, id := range []string{"tab-chat", "tab-overview", "tab-diffs", "tab-files"} {
		if leafWithTab(l.Root, id) == nil {
			t.Fatalf("%s lost", id)
		}
	}
}
