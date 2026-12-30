package server_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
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
	th, err := user.ThreadCreate(t.Context(), protocol.ThreadCreateParams{WorktreeMode: "scratch", Title: "T", ProviderID: "mock", ModelID: "mock-sonnet", PermissionMode: protocol.PermissionAutoEdit})
	if err != nil {
		t.Fatal(err)
	}
	for name, give := range map[string]func(context.Context, protocol.MessageSendParams) (*protocol.MessageSendResult, error){"send": user.MessageSend, "steer": user.MessageSteer} {
		_, err = give(t.Context(), protocol.MessageSendParams{ThreadID: th.ID, Text: "hi", PermissionMode: "what"})
		if err == nil || !strings.Contains(err.Error(), `invalid permissionMode "what"`) {
			t.Errorf("%s: %v", name, err)
		}
		// Blank is none.
		if _, err = give(t.Context(), protocol.MessageSendParams{ThreadID: th.ID, Text: "hi", PermissionMode: " "}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if got, err := user.ThreadGet(t.Context(), th.ID); err != nil || got.PermissionMode != protocol.PermissionAutoEdit {
			t.Errorf("%s: the thread has %+v, %v", name, got, err)
		}
	}
}

// The machine of a thread knows what it had before plan mode, and follows its
// own default. An agent can't use that to get more.
func TestLeavingPlanOnAnotherMachine(t *testing.T) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	ctx := t.Context()
	painter := f.spawn(t, crewParams("Painter"))
	const none, plan, ask, full = protocol.PermissionMode(""), protocol.PermissionPlan, protocol.PermissionSupervised, protocol.PermissionFullAccess
	vm := f.vms[0].Store()
	for st, mode := range map[*store.Store]protocol.PermissionMode{f.hub.Store(): full, vm: ask} {
		if _, err := st.UpdatePreferences(ctx, []byte(`{"defaultPermissions":"`+string(mode)+`"}`)); err != nil {
			t.Fatal(err)
		}
	}
	for _, had := range []protocol.PermissionMode{none, full} {
		if _, err := vm.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: painter.ID, PermissionMode: &had}); err != nil {
			t.Fatal(err)
		}
		mode, older := plan, ask
		in, err := f.app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: painter.ID, PermissionMode: &mode})
		if err != nil {
			t.Fatal(err)
		}
		if in.DefaultAccess != ask { // Not the hub's.
			t.Errorf("without an access of its own it would have %q", in.DefaultAccess)
		}
		for _, mode := range []*protocol.PermissionMode{nil, &older} {
			_, _ = newAgentClient(t, f.vms[0], painter.ID).ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: painter.ID, PermissionMode: mode, LeavePlan: &in.PlanEntry})
		}
		if th, err := vm.GetThread(ctx, painter.ID); err != nil || th.PermissionMode != plan {
			t.Errorf("its agent took it from plan mode to %q, %v", th.PermissionMode, err)
		}
		th, err := f.app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: painter.ID, PermissionMode: &older, LeavePlan: &in.PlanEntry})
		if err != nil || th.PermissionMode != had {
			t.Errorf("it had %q and got %+v, %v", had, th, err)
		}
	}
}

// Every thread says the default, so all of them change with it.
func TestTheDefaultAccessChangesThreads(t *testing.T) {
	srv := startTestServer(t, provider.NewMockAdapter())
	app := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	events, err := app.SubscribeEvents(ctx, protocol.SubscribeEventsParams{})
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Call(t.Context(), protocol.MethodSettingsUpdate, protocol.SettingsUpdateParams{Patch: []byte(`{"defaultPermissions":"plan"}`)}, nil); err != nil {
		t.Fatal(err)
	}
	for {
		var ev protocol.RealtimeEvent
		if ok, err := events.NextContext(ctx, &ev); !ok {
			t.Fatalf("no hint for all threads: %v", err)
		}
		if ev.Hint != nil && ev.Hint.Table == protocol.TableThreads && ev.Hint.EntityID == "" {
			return
		}
	}
}
