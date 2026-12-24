//go:build !android && !ios

package main

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/mobile"
	"glitched-nova/internal/ui/pages"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

func TestThreadRoutePrunesClosedPaneTabs(t *testing.T) {
	st := state.NewAppState(nil)
	paneMgr := panes.NewManager()
	t.Cleanup(paneMgr.Close)
	routes := buildRouteRenderer(paneMgr, pages.NewPages())

	const tid = "th-prune"
	st.Threads = append(st.Threads, protocol.Thread{ID: tid, Title: "Prune"})
	st.OpenOrFocusThread(tid)
	shellID := st.OpenPaneTab(tid, "side", state.PaneTab{Kind: state.PaneShell, Title: "Shell"})

	var c *ui.Context
	tt := ui.NewTester(func() {
		c = ui.Current()
		shell.RootView(st, routes)
	}, 1440, 900)
	tt.Frame()

	c.Post(func() { paneMgr.ToggleShellFind(tid, shellID) })
	tt.Frame()
	if !paneMgr.ShellFindOpen(tid, shellID) {
		t.Fatal("expected the shell's find bar open before closing its tab")
	}

	// Hiding the side panel closes nothing in it.
	c.Post(func() { st.ToggleRightPane(tid) })
	tt.Frame()
	if !paneMgr.ShellFindOpen(tid, shellID) {
		t.Fatal("hiding the side panel dropped its shell")
	}
	c.Post(func() { st.ToggleRightPane(tid) })
	tt.Frame()

	c.Post(func() { st.ClosePaneTab(tid, "side", shellID) })
	tt.Frame()
	if paneMgr.ShellFindOpen(tid, shellID) {
		t.Fatal("closing the shell tab kept its pane state; PruneThread did not run")
	}
}

func TestKeptMobileStateIsReadAtSave(t *testing.T) {
	sh := mobile.NewShell()
	// Changes made after the shell was mounted are what the save writes.
	sh.ActiveTab = mobile.TabMachines
	sh.ActiveThreadID = "th-42"
	sh.DraftText = "half-written prompt"
	sh.DraftPermission = protocol.PermissionFullAccess

	restored := mobile.NewShell()
	applyKeptMobileState(restored, decodeKeptMobileState(encodeKeptMobileState(sh)))
	if restored.ActiveTab != mobile.TabMachines || restored.ActiveThreadID != "th-42" ||
		restored.DraftText != "half-written prompt" || restored.DraftPermission != protocol.PermissionFullAccess {
		t.Fatalf("restored shell = tab %d thread %q draft %q permission %q",
			restored.ActiveTab, restored.ActiveThreadID, restored.DraftText, restored.DraftPermission)
	}

	if encodeKeptMobileState(nil) != nil {
		t.Fatal("expected nothing saved before the shell exists")
	}
	if decodeKeptMobileState([]byte("not json")) != nil {
		t.Fatal("expected unreadable saved state to be ignored")
	}
}
