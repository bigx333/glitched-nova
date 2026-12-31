package thread_test

import (
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

func TestSleepingDockerChatUsesSavedHistory(t *testing.T) {
	be := &cachedBoatBackend{hubCache: map[string]protocol.MessageListResult{
		"chat": {Cached: true, Messages: []protocol.Message{
			{ID: "saved", ThreadID: "chat", Role: protocol.RoleAssistant, Text: "Saved report", CreatedAt: time.Now()},
		}},
	}}
	st := state.NewAppState(be)
	st.Connection = state.ConnConnected
	st.UpsertHost(protocol.Host{ID: "docker", Kind: protocol.HostKindSandbox, Enabled: true, Status: protocol.HostStatusStopped,
		Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderDocker, SandboxState: "stopped"}})
	st.UpsertThread(protocol.Thread{ID: "chat", HostID: "docker", Status: protocol.ThreadStatusIdle, WorktreePath: "/project"})
	st.Navigate(state.Route{Kind: state.RouteThread, ID: "chat"})
	mgr := panes.NewManager()
	t.Cleanup(mgr.Close)
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ThreadWorkspaceView(st, "chat", mgr.RendererForThread(st, "chat", nil))
	}, 1280, 800)
	t.Cleanup(tt.Close)
	tt.Frame()
	tt.Frame()
	for _, want := range []string{"Overview", "Saved report", "Asleep, showing saved messages", "Wake machine"} {
		if !tt.HasText(want) {
			t.Fatalf("missing %q in %q", want, tt.Texts())
		}
	}
	be.mu.Lock()
	calls := slices.Clone(be.calledMethods)
	be.mu.Unlock()
	if be.hubCacheCalls != 1 || be.listMessagesCalls != 0 || slices.Contains(calls, protocol.MethodGitBranches) || slices.Contains(calls, protocol.MethodThreadChildren) || slices.Contains(calls, protocol.MethodHostConnect) {
		t.Fatalf("hub copies %d, live history %d, calls %q", be.hubCacheCalls, be.listMessagesCalls, calls)
	}
	if err := tt.Click("Wake machine"); err != nil {
		t.Fatal(err)
	}
	be.mu.Lock()
	defer be.mu.Unlock()
	if !slices.Contains(be.calledMethods, protocol.MethodHostConnect) || len(be.sentMessages) != 0 {
		t.Fatalf("Wake should only connect: %q, sent %v", be.calledMethods, be.sentMessages)
	}
}
