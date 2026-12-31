package shell_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

type accessBackend struct {
	state.BaseBackend
	refuse error
	calls  []protocol.ThreadUpdateParams
}

func (b *accessBackend) UpdateThread(_ context.Context, p protocol.ThreadUpdateParams) (protocol.Thread, error) {
	b.calls = append(b.calls, p)
	return protocol.Thread{ID: p.ID}, b.refuse
}

// Both menus of a Captain show and change its access, and show the real one
// again when the hub refuses.
func TestCaptainMenusChangeItsAccess(t *testing.T) {
	for name, view := range map[string]func(*state.AppState){
		"sidebar": func(st *state.AppState) { shell.RootView(st, shell.RouteRenderer{}) },
		"header":  func(st *state.AppState) { thread.ChatView(st, "cap-1") },
	} {
		t.Run(name, func(t *testing.T) {
			be := &accessBackend{}
			st := state.NewAppState(be)
			st.Sound.SetMuted(true)
			st.Preferences.DefaultPermissions = protocol.PermissionFullAccess // What a Captain without its own has.
			st.UpsertThread(protocol.Thread{ID: "cap-1", Kind: protocol.ThreadKindCaptain, Title: "Kirk", Status: protocol.ThreadStatusIdle})
			st.ActiveMessages["cap-1"] = []protocol.Message{{ID: "m1", ThreadID: "cap-1", Role: protocol.RoleUser, Status: "complete", Text: "hello"}}
			tt := ui.NewTester(func() { theme.ApplyTheme(true, style.Color{}); view(st) }, 1280, 820)
			t.Cleanup(tt.Close)
			pick := func(shown, next string) {
				t.Helper()
				if err := tt.RightClick("Kirk"); err != nil {
					t.Fatal(err)
				}
				if !tt.HasText("Access: " + shown) {
					t.Fatalf("no access %q in the menu; texts=%q", shown, tt.Texts())
				}
				if err := choosePopoverMenuItem(tt, "Access: "+shown, next); err != nil {
					t.Fatal(err)
				}
				tt.Frame()
			}
			has := func() protocol.PermissionMode { th, _ := st.FindThread("cap-1"); return th.PermissionMode }

			pick("Full access", "Supervised")
			if len(be.calls) != 1 || be.calls[0].ID != "cap-1" || *be.calls[0].PermissionMode != protocol.PermissionSupervised || has() != protocol.PermissionSupervised {
				t.Fatalf("calls = %+v, access = %s", be.calls, has())
			}
			be.refuse = errors.New("the machine is away")
			pick("Supervised", "Auto-accept edits")
			if len(be.calls) != 2 || has() != protocol.PermissionSupervised {
				t.Fatalf("after a refusal: calls = %+v, access = %s", be.calls, has())
			}
			if !slices.ContainsFunc(st.Toasts, func(n state.Toast) bool {
				return n.Title == "The access was not changed" && strings.Contains(n.Body, "the machine is away")
			}) {
				t.Errorf("no reason shown: %+v", st.Toasts)
			}
		})
	}
}

// So does its message box.
func TestCaptainComposerChangesItsAccess(t *testing.T) {
	be := &accessBackend{}
	st := state.NewAppState(be)
	st.Sound.SetMuted(true)
	st.Preferences.DefaultPermissions = protocol.PermissionFullAccess
	st.UpsertThread(protocol.Thread{ID: "cap-1", Kind: protocol.ThreadKindCaptain, Title: "Kirk", Status: protocol.ThreadStatusIdle})
	tt := ui.NewTester(func() { theme.ApplyTheme(true, style.Color{}); thread.ChatView(st, "cap-1") }, 1280, 820)
	t.Cleanup(tt.Close)
	for _, label := range []string{"Access: Full access", "Auto-accept edits"} {
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
	}
	if len(be.calls) != 1 || be.calls[0].ID != "cap-1" || be.calls[0].PermissionMode == nil || *be.calls[0].PermissionMode != protocol.PermissionAutoEdit {
		t.Fatalf("calls = %+v", be.calls)
	}
}
