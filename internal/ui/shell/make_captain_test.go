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
)

type promoteBackend struct {
	state.BaseBackend
	refuse error
	calls  []protocol.CaptainPromoteThreadParams
}

func (b *promoteBackend) Call(_ context.Context, method string, params, out any) error {
	if method != protocol.MethodCaptainPromoteThread {
		return nil
	}
	p := params.(protocol.CaptainPromoteThreadParams)
	b.calls = append(b.calls, p)
	if b.refuse == nil {
		*out.(*protocol.Thread) = protocol.Thread{ID: p.ThreadID, HostID: p.HostID, ProjectID: "p", Title: "Kirk", Kind: protocol.ThreadKindCaptain, PermissionMode: protocol.PermissionFullAccess}
	}
	return b.refuse
}

// The menu of a thread in a sandbox makes it a Captain, once the user has seen
// where it runs and what it may do.
func TestMakeCaptainInTheMenu(t *testing.T) {
	for name, kind := range map[string]protocol.ThreadKind{"thread": protocol.ThreadKindThread, "unrecorded Captain": protocol.ThreadKindCaptain} {
		t.Run(name, func(t *testing.T) {
			be := &promoteBackend{refuse: errors.New("bridge is asleep")}
			st := state.NewAppState(be)
			st.Sound.SetMuted(true)
			st.Hosts = []protocol.Host{{ID: "box", Name: "bridge", Kind: protocol.HostKindSandbox, Enabled: true, Status: protocol.HostStatusOnline}}
			st.Sandboxes = []protocol.SandboxInstance{{ID: "sb", HostID: "box", State: "running"}}
			st.Projects = []protocol.Project{{ID: "p", HostID: "box", Name: "app", RootPath: "/p"}}
			st.UpsertThread(protocol.Thread{ID: "t1", HostID: "box", ProjectID: "p", Kind: kind, Title: "Kirk", Status: protocol.ThreadStatusIdle})
			st.UpsertThread(protocol.Thread{ID: "t2", ProjectID: "p", Kind: kind, Title: "Homebody", Status: protocol.ThreadStatusIdle})
			st.UnrecordedCaptains = []string{}
			if kind == protocol.ThreadKindCaptain {
				st.UnrecordedCaptains = []string{"t1"}
			}
			tt := ui.NewTester(func() {
				theme.ApplyTheme(true, style.Color{})
				shell.RootView(st, shell.RouteRenderer{})
			}, 1280, 820)
			t.Cleanup(tt.Close)
			menu := func(title string) bool {
				t.Helper()
				if err := tt.RightClick(title); err != nil {
					t.Fatal(err)
				}
				if !tt.HasText("Archive") {
					t.Fatalf("no menu; texts=%q", tt.Texts())
				}
				return tt.HasText("Make Captain")
			}
			confirm := func() {
				t.Helper()
				if !menu("Kirk") {
					t.Fatalf("no Make Captain; texts=%q", tt.Texts())
				}
				had := len(be.calls)
				if err := tt.Click("Make Captain"); err != nil {
					t.Fatal(err)
				}
				tt.Frame()
				if len(be.calls) != had || st.Modal == nil {
					t.Fatalf("not asked first: calls = %+v", be.calls)
				}
				for _, says := range []string{"bridge", "full access"} {
					if !strings.Contains(st.Modal.Body, says) || !tt.HasText(st.Modal.Body) {
						t.Errorf("the dialog doesn't show %q; texts=%q", says, tt.Texts())
					}
				}
				if err := tt.Click("Make Captain"); err != nil {
					t.Fatal(err)
				}
				tt.Frame()
				if len(be.calls) != had+1 || be.calls[had].ThreadID != "t1" || be.calls[had].HostID != "box" {
					t.Fatalf("calls = %+v", be.calls)
				}
			}
			confirm()
			if !slices.ContainsFunc(st.Toasts, func(n state.Toast) bool { return strings.Contains(n.Body, "bridge is asleep") }) {
				t.Errorf("no reason shown: %+v", st.Toasts)
			}
			if th, _ := st.FindThread("t1"); th.Kind != kind {
				t.Errorf("after a refusal it is a %s", th.Kind)
			}
			be.refuse = nil
			confirm()
			if th, _ := st.FindThread("t1"); th.Kind != protocol.ThreadKindCaptain || len(st.UnrecordedCaptains) != 0 {
				t.Errorf("thread = %+v, unrecorded = %q", th, st.UnrecordedCaptains)
			}
			if menu("Kirk") {
				t.Error("a Captain on record can be made one again")
			}
			tt.Key(0, ui.KeyEscape)
			tt.Frame()
			if menu("Homebody") {
				t.Error("one that isn't in a sandbox can be made a Captain")
			}
		})
	}
}
