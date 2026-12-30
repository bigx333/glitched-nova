package pages_test

import (
	"context"
	"testing"

	"github.com/egoist/mygo/ui"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

type instaBoxBackend struct{ *recordingBackend }

// Like the desktop backend, the hub-bound view can call RPCs but has no
// direct client of its own for PinCall.
func (b instaBoxBackend) PinCall() func(context.Context, string, any, any) error {
	return func(context.Context, string, any, any) error { return state.ErrBackendUnavailable }
}

func (b instaBoxBackend) Call(ctx context.Context, method string, params, result any) error {
	if method == protocol.MethodSandboxSnapshotList {
		return decodeInto(protocol.SandboxSnapshotListResult{Snapshots: []protocol.SandboxSnapshot{
			{ID: "sn_test", Name: "clean", Status: "ready", ProviderID: protocol.SandboxProviderInstaBox},
			{ID: "sn_later", Name: "saving", Status: "pending", ProviderID: protocol.SandboxProviderInstaBox},
		}}, result)
	}
	return b.recordingBackend.Call(ctx, method, params, result)
}

func TestInstaBoxMachineActions(t *testing.T) {
	bk := instaBoxBackend{newRecordingBackend()}
	st := seedPagesTestStateWithBackend(bk.recordingBackend)
	st.Backend = bk
	const provider = protocol.SandboxProviderInstaBox
	st.SandboxProviders = []protocol.SandboxProviderInfo{
		{ID: protocol.SandboxProviderBoat, Credentials: protocol.SandboxCredentialStatus{Configured: true}},
		{ID: provider, Name: "InstaBox", Credentials: protocol.SandboxCredentialStatus{Configured: true}, Capabilities: protocol.SandboxCapabilities{SupportsDesktopURL: true, SupportsBrowserURL: true, SupportsSnapshots: true, SupportsSSH: true, SupportsFork: true}},
	}
	st.Sandboxes = []protocol.SandboxInstance{{ID: "m_test", ProviderID: provider, Name: "studio", State: "stopped", HostID: "hub-test"}}
	pg := newTestPages()
	pg.Settings.DevicesFetched = true
	routes := pg.RouteRenderer()
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices"})
	tt := ui.NewTester(func() { shell.RootView(st, routes) }, 1440, 2800)
	t.Cleanup(tt.Close)
	for _, label := range []string{"Copy SSH command for studio", "Snapshot studio", "Fork studio"} {
		if _, ok := tt.AccessNamed(label); !ok {
			t.Error("missing", label)
		}
	}
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(label, err)
		}
		tt.Frame()
	}
	click("Watch studio")
	if !bk.hasCall(protocol.MethodSandboxStart) || st.Sandboxes[0].State != "running" {
		t.Fatal("watch left the crew machine stopped")
	}
	click("Desktop boat-api")
	click("Browser boat-api")
	if len(bk.callsFor(protocol.MethodSandboxStart)) != 1 {
		t.Fatal("running machine was started again")
	}
	calls := bk.callsFor(protocol.MethodSandboxStreamURL)
	if len(calls) != 3 {
		t.Fatalf("stream calls %d", len(calls))
	}
	for i, surface := range []string{"watch", "desktop", "browser"} {
		p := calls[i].Params.(protocol.SandboxStreamURLParams)
		if p.Surface != surface || p.ProviderID != provider || p.SandboxID != "m_test" {
			t.Fatalf("wrong stream %+v", p)
		}
	}
	click("InstaBox snapshots")
	if _, ok := tt.AccessNamed("Restore saving to new VM"); ok {
		t.Fatal("pending snapshot can be restored")
	}
	click("Restore clean to new VM")
	if bk.hasCall(protocol.MethodSandboxCreate) {
		t.Fatal("selection provisioned a machine before confirmation")
	}
	click("Create sandbox")
	creates := bk.callsFor(protocol.MethodSandboxCreate)
	if len(creates) != 1 {
		t.Fatalf("creates %d", len(creates))
	}
	p := creates[0].Params.(protocol.SandboxCreateParams)
	if p.ProviderID != provider || p.SnapshotID != "sn_test" || p.Image != "" {
		t.Fatalf("wrong restore %+v", p)
	}
}
