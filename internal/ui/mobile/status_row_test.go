package mobile

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/theme"
)

// statusPhone shows a chat of kind on a Boat machine in the state vm.
func statusPhone(t *testing.T, width float32, kind protocol.ThreadKind, vm string) *ui.Tester {
	t.Helper()
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	st.UpsertHost(protocol.Host{ID: "host-boat", Name: "build", Kind: protocol.HostKindSandbox, Enabled: true,
		Sandbox: &protocol.HostSandboxMeta{SandboxID: "vm", ProviderID: protocol.SandboxProviderBoat, SandboxState: vm}})
	st.SetHostProviders("host-boat", []protocol.ProviderInfo{{ID: "claude", Name: "Claude", Available: true, Authenticated: true, Models: []protocol.ModelInfo{
		{ID: "long", ProviderID: "claude", Name: "A model with a long name", Enabled: true, SupportsEffort: true, Speeds: []protocol.ModelSpeed{protocol.ModelSpeedFast}},
	}}})
	st.UpsertThread(protocol.Thread{ID: "x", Kind: kind, Title: "Kirk", HostID: "host-boat", Branch: "main", ProviderID: "claude", ModelID: "long",
		Effort: protocol.EffortXHigh, Speed: protocol.ModelSpeedFast, PermissionMode: protocol.PermissionFullAccess, Status: protocol.ThreadStatusIdle,
		DiffStat: &protocol.DiffStat{Additions: 12, Deletions: 3}})
	sh := NewShell()
	tt := newPhoneTester(t, st, sh)
	tt.Resize(width, 800)
	sh.openThread(st, "x")
	advanceFrames(tt, 600*time.Millisecond)
	return tt
}

// The state of the machine shows in the desktop's words, apart from the name.
func TestPhoneMachineStatus(t *testing.T) {
	for vm, want := range map[string]string{"running": "Awake", "stopped": "Sleeping", "stopping": "Going to sleep", "starting": "Waking", "error": "Error"} {
		tt := statusPhone(t, 360, protocol.ThreadKindCaptain, vm)
		if !tt.HasText(want) || !tt.HasText("build") {
			t.Errorf("%s: no chip %q beside the name; texts=%q", vm, want, tt.Texts())
		}
		findRect(t, tt, "Project and host "+want+" · build")
	}
}

// A Captain changes no code itself; its folder's changes are not its own.
func TestPhoneCaptainHasNoDiffStat(t *testing.T) {
	if got := diffStatLabel(statusPhone(t, 360, protocol.ThreadKindCaptain, "running")); got != "" {
		t.Errorf("a Captain shows %q", got)
	}
	if got := diffStatLabel(statusPhone(t, 360, "", "running")); got != "Diff stat +12 -3" {
		t.Errorf("a thread shows %q", got)
	}
}

// The access button is whole, and apart from its neighbours, beside a long
// model name, the longest effort and the bolt of a fast model.
func TestPhoneAccessButtonFits(t *testing.T) {
	check := func(name string, width float32) {
		tt := statusPhone(t, width, protocol.ThreadKindCaptain, "running")
		model := findRect(t, tt, "Model A model with a lo… · Extra high")
		findRect(t, tt, "Speed Fast")
		// The name gives way before the effort is cut, as it is at 320.
		if effort, whole := findRect(t, tt, "Extra high"), navTextWidth(MetaStrong, "Extra high"); width >= 360 && effort.W < whole-0.5 {
			t.Errorf("%s, %v wide: the effort has %v of %v", name, width, effort.W, whole)
		}
		access, attach := findRect(t, tt, "Access Full access"), findRect(t, tt, "Attach photos or files")
		if access.W < HitMin || access.H < HitMin {
			t.Errorf("%s: the access button is %v by %v", name, access.W, access.H)
		}
		if model.X+model.W > access.X+0.5 || access.X+access.W > attach.X+0.5 {
			t.Errorf("%s: they overlap: model %+v, access %+v, attach %+v", name, model, access, attach)
		}
	}
	for _, w := range []float32{320, 360, 430} {
		check("usual text", w)
	}
	largerText(t, 1.3)
	check("larger text", 360)
}

// Each access is told by its color and, for those who don't see it, its icon.
func TestPhoneAccessLooks(t *testing.T) {
	for _, dark := range []bool{true, false} {
		p := theme.PaletteFor(dark, theme.Overrides{})
		seen := map[any]string{}
		for _, mode := range []protocol.PermissionMode{protocol.PermissionSupervised, protocol.PermissionAutoEdit, protocol.PermissionFullAccess, protocol.PermissionPlan} {
			label, icon, fg, bg := accessModeVisuals(p, mode)
			for _, k := range []any{icon, fg} {
				if other := seen[k]; other != "" {
					t.Errorf("dark %v: %s looks like %s", dark, label, other)
				}
				seen[k] = label
			}
			if got := theme.ContrastRatio(fg, theme.Over(bg, p.Card)); got < theme.ContrastText {
				t.Errorf("dark %v: %s has a contrast of %.2f", dark, label, got)
			}
		}
	}
}
