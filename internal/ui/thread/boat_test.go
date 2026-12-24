package thread_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

type boatBackend struct {
	mockBackend
	timeout time.Duration
}

func (b *boatBackend) SendMessage(ctx context.Context, params protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	deadline, _ := ctx.Deadline()
	b.timeout = time.Until(deadline)
	return b.mockBackend.SendMessage(ctx, params)
}

func TestBoatChatWakeStatusAndDraft(t *testing.T) {
	b := &boatBackend{}
	b.sendMessageErr = errors.New("resume refused")
	st := state.NewAppState(b)
	st.Sound.SetMuted(true)
	st.Connection = state.ConnConnected
	h := protocol.Host{ID: "sbx_boat_build", Name: "build", Kind: protocol.HostKindSandbox, Enabled: true, Status: protocol.HostStatusStopped,
		Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: "build", SandboxState: "stopped"}}
	st.UpsertHost(h)
	st.UpsertThread(protocol.Thread{ID: "chat", Title: "Build", HostID: h.ID, Status: protocol.ThreadStatusIdle, WorktreePath: "/project", Branch: "main"})
	st.Navigate(state.Route{Kind: state.RouteThread, ID: "chat"})
	mgr := panes.NewManager()
	defer mgr.Close()
	open := ui.NewSignal(true)
	tt := ui.NewTester(func() {
		theme.ApplyTheme(ui.Current().Theme().Dark, style.Color{})
		ui.Show(open, func() {
			thread.ThreadWorkspaceView(st, "chat", mgr.RendererForThread(st, "chat", nil))
		})
	}, 1280, 800)
	tt.Frame()
	if !tt.HasText("Sleeping") || !tt.HasText("Wake") {
		t.Fatalf("missing sleeping status: %q", tt.Texts())
	}
	b.mu.Lock()
	calls := slices.Clone(b.calledMethods)
	b.mu.Unlock()
	if !tt.HasText("Overview") || b.listMessagesCalls != 0 || len(b.branchCalls) != 0 || slices.Contains(calls, protocol.MethodThreadPromptSuggestion) || slices.Contains(calls, protocol.MethodThreadChildren) || slices.Contains(calls, protocol.MethodArtifactList) {
		t.Fatalf("opening a sleeping workspace initiated remote reads: %v, history calls %d", calls, b.listMessagesCalls)
	}
	const placeholder = "Ask anything, / for commands, @ for context"
	if err := tt.Click(placeholder); err != nil {
		t.Fatal(err)
	}
	tt.Type("Keep this draft")
	tt.Frame()
	if err := tt.Click("Send"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if len(b.sentMessages) != 1 || b.timeout < 4*time.Minute {
		t.Fatalf("sends %v, timeout %v", b.sentMessages, b.timeout)
	}
	tt.Frame()
	if field, _ := tt.AccessNamed(placeholder); field.Value != "Keep this draft" || len(st.ActiveMessages["chat"]) != 0 {
		t.Fatalf("failed send lost the draft or left a phantom message: %q, %v", field.Value, st.ActiveMessages["chat"])
	}
	open.Set(false)
	tt.Frame()
	open.Set(true)
	tt.Frame()
	for _, step := range []struct {
		vm    string
		conn  protocol.HostStatus
		label string
	}{
		{"stopped", protocol.HostStatusConnecting, "Waking"},
		{"stopped", protocol.HostStatusError, "Wake failed"},
		{"running", protocol.HostStatusOnline, "Awake"},
	} {
		h.Status, h.Sandbox.SandboxState = step.conn, step.vm
		st.UpsertHost(h)
		tt.Frame()
		if !tt.HasText(step.label) {
			t.Fatalf("missing %q: %q", step.label, tt.Texts())
		}
	}
	if b.listMessagesCalls != 1 || len(b.branchCalls) != 1 {
		t.Fatalf("wake did not hydrate history and branches: %d and %d", b.listMessagesCalls, len(b.branchCalls))
	}
	if field, _ := tt.AccessNamed(placeholder); field.Value != "Keep this draft" {
		t.Fatalf("status changes lost the draft: %q", field.Value)
	}

	h.Status, h.Sandbox.SandboxState = protocol.HostStatusStopped, "stopped"
	st.UpsertHost(h)
	tt.Frame()
	if err := tt.Click("Wake"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	b.mu.Lock()
	defer b.mu.Unlock()
	if !slices.Contains(b.calledMethods, protocol.MethodHostConnect) || len(b.sentMessages) != 1 {
		t.Fatalf("manual wake should connect without sending: %v", b.calledMethods)
	}
}
