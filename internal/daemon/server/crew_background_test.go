package server_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// A crew thread ends its turn while its test run goes on, and nobody else is at
// work. Its sandbox must stay up until the run is over, and its report must then
// start a turn of its Captain, also of one whose own sandbox sleeps by then.
func TestSandboxStaysUpUntilTheCrewReports(t *testing.T) {
	for _, together := range []bool{true, false} {
		t.Run(map[bool]string{true: "on the Captain's sandbox", false: "on another sandbox"}[together], func(t *testing.T) {
			ctx := t.Context()
			crew := newCrewFixture(t, 1)
			captains, crews := provider.NewMockAdapter(), provider.NewMockAdapter()
			crew.vms = []*server.Server{startTestServer(t, captains)}
			if together {
				crews = captains
			} else {
				crew.vms = append(crew.vms, startTestServer(t, crews))
			}
			crew.adapter.targetServers = append([]*server.Server(nil), crew.vms...)
			f := putCaptainOnVM(t, crew)
			captainTurn := func(text string) bool {
				for _, s := range captains.Sessions() {
					for _, turn := range s.SentTurns() {
						if s.Request().ThreadID == f.kirk.ID && strings.Contains(turn.Text, text) {
							return true
						}
					}
				}
				return false
			}
			if _, err := f.app.MessageSend(ctx, protocol.MessageSendParams{ThreadID: f.kirk.ID, Text: "Get it tested"}); err != nil {
				t.Fatal(err)
			}
			eventually(t, 10*time.Second, func() bool { return captainTurn("Get it tested") }, "the Captain has had no turn")

			crews.SetScripts(provider.MockTurnScript{TextChunks: []string{"The suite runs."}, Background: []provider.BackgroundWork{{Name: "full suite", Started: time.Now()}}})
			vm := f.vms[len(f.vms)-1]
			var painter string
			if together {
				// The hub starts no crew there any more, but older ones are left.
				th, err := vm.Store().CreateThread(ctx, protocol.ThreadCreateParams{CaptainID: f.kirk.ID, Title: "Painter", ProviderID: "mock", ModelID: "mock-sonnet"})
				if err != nil {
					t.Fatal(err)
				}
				painter = th.ID
				there := newConnectedClient(t, vm, vm.Tokens().Full, protocol.ScopeFull)
				if _, err := there.MessageSend(ctx, protocol.MessageSendParams{ThreadID: painter, Text: "Do Painter"}); err != nil {
					t.Fatal(err)
				}
			} else {
				painter = f.start(t, crewParams("Painter")).ID
			}
			status := func(srv *server.Server, id string) protocol.ThreadStatus {
				th, err := srv.Store().GetThread(context.Background(), id)
				if err != nil {
					t.Fatal(err)
				}
				return th.Status
			}
			eventually(t, 10*time.Second, func() bool {
				return status(vm, painter) == protocol.ThreadStatusBackground && status(f.vms[0], f.kirk.ID) == protocol.ThreadStatusIdle
			}, "the crew thread doesn't wait for its test run, or the Captain is at work")

			// An hour passes.
			f.hub.ReapIdleSandboxesOnceForTest(ctx, time.Now().UTC().Add(time.Hour))
			state := func(hostID string) string {
				h, err := f.hub.Store().GetHost(ctx, hostID)
				if err != nil {
					t.Fatal(err)
				}
				return h.Sandbox.SandboxState
			}
			if together {
				if got := state(f.kirk.HostID); got != sandbox.StateRunning {
					t.Fatalf("the sandbox is %s while the test run goes on", got)
				}
			} else {
				link, err := f.hub.Store().CrewLink(ctx, painter)
				if err != nil {
					t.Fatal(err)
				}
				if got := state(link.HostID); got != sandbox.StateRunning {
					t.Fatalf("the crew's sandbox is %s while the test run goes on", got)
				}
				if got := state(f.kirk.HostID); got != sandbox.StateStopped {
					t.Fatalf("the idle Captain's sandbox is %s, want it asleep", got)
				}
			}
			if captainTurn("Painter") {
				t.Fatal("the Captain got a report before the test run was over")
			}

			for _, s := range crews.Sessions() {
				if s.Request().ThreadID != painter {
					continue
				}
				s.Emit(provider.AgentEvent{Kind: provider.EventBackgroundWork})
				s.Emit(provider.AgentEvent{Kind: provider.EventSessionStarted, SessionStarted: &provider.SessionStartedEvent{ProviderSessionID: s.ProviderSessionID()}})
				s.Emit(provider.AgentEvent{Kind: provider.EventTextDelta, TextDelta: &provider.TextDeltaEvent{Delta: "All tests are green."}})
				s.Emit(provider.AgentEvent{Kind: provider.EventTurnCompleted, TurnCompleted: &provider.TurnCompletedEvent{Outcome: "settled"}})
			}
			eventually(t, 20*time.Second, func() bool { return captainTurn("All tests are green.") }, "the report started no turn of the Captain")
			if got := state(f.kirk.HostID); got != sandbox.StateRunning {
				t.Errorf("the Captain's sandbox is %s when it has the report", got)
			}
		})
	}
}
