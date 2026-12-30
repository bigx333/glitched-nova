package server_test

import (
	"strings"
	"testing"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// A hub that changes the access for an agent leaves it to the thread's machine
// to keep one that the user lowered there meanwhile.
func TestAnAgentsChangeFromAHubKeepsALowerAccess(t *testing.T) {
	const plan, full = protocol.PermissionPlan, protocol.PermissionFullAccess
	machine := startTestServer(t, provider.NewMockAdapter())
	hub := newConnectedClient(t, machine, machine.Tokens().Full, protocol.ScopeFull)
	th, err := hub.ThreadCreate(t.Context(), protocol.ThreadCreateParams{WorktreeMode: "scratch", Title: "T", ProviderID: "mock", ModelID: "mock-sonnet", PermissionMode: plan})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		forAgent   bool
		mode, want protocol.PermissionMode
	}{{true, full, plan}, {false, full, full}, {true, plan, plan}} {
		got, err := hub.ThreadUpdate(t.Context(), protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &c.mode, KeepLowerAccess: c.forAgent})
		if err != nil || got.PermissionMode != c.want {
			t.Errorf("changed to %q (for an agent %v): %+v, %v", c.mode, c.forAgent, got, err)
		}
	}
}

func TestAMessageWithAnUnknownAccessIsRefused(t *testing.T) {
	srv := startTestServer(t, provider.NewMockAdapter())
	user := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	th, err := user.ThreadCreate(t.Context(), protocol.ThreadCreateParams{WorktreeMode: "scratch", Title: "T", ProviderID: "mock", ModelID: "mock-sonnet", PermissionMode: protocol.PermissionPlan})
	if err != nil {
		t.Fatal(err)
	}
	_, err = user.MessageSend(t.Context(), protocol.MessageSendParams{ThreadID: th.ID, Text: "hi", PermissionMode: "what"})
	if err == nil || !strings.Contains(err.Error(), `invalid permissionMode "what"`) {
		t.Errorf("answer: %v", err)
	}
	if got, err := user.ThreadGet(t.Context(), th.ID); err != nil || got.PermissionMode != protocol.PermissionPlan {
		t.Errorf("the thread has %+v, %v", got, err)
	}
}
