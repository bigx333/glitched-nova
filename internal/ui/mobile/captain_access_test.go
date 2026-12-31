package mobile

import (
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// The message box of a Captain's chat shows and changes its access, both in a chat
// opened from a list and on the Chat tab.
func TestPhoneCaptainAccess(t *testing.T) {
	const autoEdit = "Auto-accept edits, Edit files without asking; other actions may still ask"
	for _, onTab := range []bool{false, true} {
		hub, st, sh, tt := settingsPhone(t)
		st.UpsertThread(protocol.Thread{ID: "cap-1", Kind: protocol.ThreadKindCaptain, Title: "Kirk", PermissionMode: protocol.PermissionFullAccess, Status: protocol.ThreadStatusIdle})
		sh.openThread(st, "cap-1")
		if onTab {
			sh.ActiveThreadID, sh.ActiveTab = "", TabChat
			sh.Sync()
			sh.touch()
		}
		advanceFrames(tt, 600*time.Millisecond)
		has := func() protocol.PermissionMode { th, _ := st.FindThread("cap-1"); return th.PermissionMode }

		tapByLabel(t, tt, "Access Full access")
		advanceFrames(tt, 600*time.Millisecond)
		tapByLabel(t, tt, autoEdit)
		advanceFrames(tt, 600*time.Millisecond)
		if has() != protocol.PermissionAutoEdit || hub.n != 1 {
			t.Fatalf("on the Chat tab %v: access = %s after %d calls", onTab, has(), hub.n)
		}

		hub.refuse = func(int) bool { return true }
		tapByLabel(t, tt, "Access Auto-accept edits")
		advanceFrames(tt, 600*time.Millisecond)
		tapByLabel(t, tt, "Full access, Run commands and edit files without asking")
		advanceFrames(tt, 600*time.Millisecond)
		if _, ok := tt.Find("Access Auto-accept edits"); !ok || has() != protocol.PermissionAutoEdit || hub.n != 2 {
			t.Fatalf("on the Chat tab %v: after a refusal access = %s after %d calls", onTab, has(), hub.n)
		}
		if !slices.ContainsFunc(st.Toasts, func(n state.Toast) bool {
			return n.Title == "The access was not changed" && strings.Contains(n.Body, "not here")
		}) {
			t.Errorf("no reason shown: %+v", st.Toasts)
		}
		sh.startNewThread(st)
		if _, _, _, _, perm, _, _ := activeComposerConfig(st, sh, nil); perm != protocol.PermissionSupervised {
			t.Errorf("a new chat starts with %s", perm)
		}
	}
}

// A Captain that was promoted from a chat with the default access has none of
// its own. Its button shows what it may do.
func TestPhoneCaptainShowsTheDefaultAccess(t *testing.T) {
	_, st, sh, tt := settingsPhone(t)
	st.Preferences.DefaultPermissions = protocol.PermissionFullAccess
	st.UpsertThread(protocol.Thread{ID: "cap-1", Kind: protocol.ThreadKindCaptain, Title: "Kirk", Status: protocol.ThreadStatusIdle})
	sh.openThread(st, "cap-1")
	advanceFrames(tt, 600*time.Millisecond)
	findRect(t, tt, "Access Full access")
}

// A thread without an access of its own shows the default, not the next chat's.
func TestPhoneShowsTheDefaultAccessOfAThread(t *testing.T) {
	st := state.NewAppState(nil)
	sh := &Shell{DraftPermission: protocol.PermissionAutoEdit}
	for mode, label := range map[protocol.PermissionMode]string{protocol.PermissionFullAccess: "Full access", protocol.PermissionPlan: "Plan"} {
		st.Preferences.DefaultPermissions = mode
		_, _, _, _, perm, _, _ := activeComposerConfig(st, sh, &protocol.Thread{ID: "t"})
		if shown, _, _ := accessModeVisuals(theme.Palette{}, perm); perm != mode || shown != label {
			t.Errorf("default %q: it shows %q, %q", mode, perm, shown)
		}
	}
}
