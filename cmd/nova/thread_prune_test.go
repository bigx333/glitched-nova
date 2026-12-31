//go:build !android && !ios

package main

import (
	"path/filepath"
	"reflect"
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
	st, restoredState := state.NewAppState(nil), state.NewAppState(nil)
	draftDir := t.TempDir()
	drafts := keepPhoneDrafts(st, sh, draftDir)
	// Changes made after the shell was mounted are what the save writes.
	sh.OpenMachines()
	sh.ActiveThreadID = "th-42"
	sh.ShowIssuesBoard(true)
	sh.DraftText, sh.DraftChat = "half-written prompt", "hub-1 th-42"
	sh.Drafts = map[string]string{"hub-1 th-7": "for another chat"}
	sh.DraftPermission = protocol.PermissionFullAccess
	sh.DraftWork = mobile.WorkPick{ProjectID: "proj-1", Mode: "existing_worktree", Path: "/w/topic", Branch: "dev"}
	photo := protocol.Attachment{ID: "att-1", Filename: "beach.jpg", MimeType: "image/jpeg", Size: 7}
	sh.RestoreDraftFiles([]mobile.DraftFile{{Attachment: photo, HubID: "hub-1"}})

	unsent := state.UnsentMessage{CommandID: "c1", Text: "the hub never answered", MayHaveArrived: true}
	dir := t.TempDir()
	keepUnsent(st, dir)
	st.SaveUnsentMessage("th-42", unsent)

	sh.NoteDrafts(st)
	drafts.save()
	restored := mobile.NewShell()
	keepPhoneDrafts(restoredState, restored, draftDir)
	applyKeptMobileState(restored, restoredState, decodeKeptMobileState(encodeKeptMobileState(sh, st)))
	kept, err := readUnsent(filepath.Join(dir, clientUnsentFileName))
	if err != nil {
		t.Fatal(err)
	}
	restoredState.LoadUnsent(kept, nil, nil)
	if got := restoredState.UnsentMessages["th-42"]; len(got) != 1 || !reflect.DeepEqual(got[0], unsent) {
		t.Fatalf("restored unsent messages = %+v", got)
	}
	if restored.ActiveTab != mobile.TabMore || restored.Page != sh.Page || sh.Page.Key == "" || restored.ActiveThreadID != "th-42" ||
		restored.DraftWork != sh.DraftWork || restored.DraftText != "half-written prompt" || restored.DraftPermission != protocol.PermissionFullAccess {
		t.Fatalf("restored shell = tab %d thread %q draft %q permission %q",
			restored.ActiveTab, restored.ActiveThreadID, restored.DraftText, restored.DraftPermission)
	}

	if !restored.IssuesBoard() {
		t.Fatal("the issues came back as a list, not as the board")
	}
	if restored.DraftChat != sh.DraftChat || !reflect.DeepEqual(restored.Drafts, sh.Drafts) {
		t.Fatalf("restored drafts = %q, %v", restored.DraftChat, restored.Drafts)
	}
	if files := restored.DraftFiles(); len(files) != 1 || files[0].Chat != sh.DraftChat || files[0].Attachment != photo || files[0].HubID != "hub-1" {
		t.Fatalf("restored draft files = %+v", files)
	}

	if encodeKeptMobileState(nil, nil) != nil {
		t.Fatal("expected nothing saved before the shell exists")
	}
	if decodeKeptMobileState([]byte("not json")) != nil {
		t.Fatal("expected unreadable saved state to be ignored")
	}
}
