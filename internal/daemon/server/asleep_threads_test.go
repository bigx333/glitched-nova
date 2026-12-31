package server_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// A Boat machine can go to sleep by itself, before the hub hears that the work
// on it ended.
func TestNobodyWorksOnAMachineThatSleeps(t *testing.T) {
	agent := provider.NewMockAdapter(provider.MockTurnScript{TextChunks: []string{"working"}, WaitUntilStopped: true})
	f := newCrewFixture(t, 1, agent)
	close(f.adapter.gate)
	ctx := t.Context()
	painter := f.spawn(t, crewParams("Painter"))
	lists := func() map[string]protocol.Thread {
		out := map[string]protocol.Thread{}
		find := func(name string, all []protocol.Thread, err error) {
			i := slices.IndexFunc(all, func(th protocol.Thread) bool { return th.ID == painter.ID })
			if err != nil || i < 0 {
				t.Fatalf("%s: no painter in %+v, %v", name, all, err)
			}
			out[name] = all[i]
		}
		crew, err := f.app.CaptainCrewList(ctx, f.captain.ID)
		find("crew list", crew.Threads, err)
		all, err := f.app.ThreadList(ctx, protocol.ThreadListParams{Kind: protocol.ThreadKindSubagent, IncludeSubagent: true})
		find("subagent list", all.Threads, err)
		th, err := f.app.ThreadGet(ctx, painter.ID)
		if err != nil {
			t.Fatal(err)
		}
		out["thread"] = *th
		return out
	}
	eventually(t, 20*time.Second, func() bool { return f.crewThread(t, painter.ID).Status == protocol.ThreadStatusWorking }, "the painter never worked")

	f.sleepsByItself(t, painter.HostID)
	if h, err := f.app.HostGet(ctx, protocol.HostGetParams{ID: painter.HostID}); err != nil || h.Status != protocol.HostStatusStopped {
		t.Fatalf("the machine is %+v, %v", h, err)
	}
	for name, th := range lists() {
		if th.AtWork() {
			t.Errorf("%s: the painter is %s with run %q on a machine that sleeps", name, th.Status, th.ActiveRunID)
		}
	}
}

func (f *crewFixture) sleepsByItself(t *testing.T, hostID string) {
	t.Helper()
	id := strings.TrimPrefix(hostID, "sbx_boat_")
	f.adapter.mu.Lock()
	box := f.adapter.sandboxes[id]
	box.State = sandbox.StateStopped
	f.adapter.sandboxes[id] = box
	f.adapter.mu.Unlock()
	f.hub.ReapIdleSandboxesOnceForTest(t.Context(), time.Now())
}

func (f *crewFixture) crewThread(t *testing.T, id string) protocol.Thread {
	t.Helper()
	crew, err := f.app.CaptainCrewList(t.Context(), f.captain.ID)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(crew.Threads, func(th protocol.Thread) bool { return th.ID == id })
	if i < 0 {
		t.Fatalf("no crew %s in %+v", id, crew.Threads)
	}
	return crew.Threads[i]
}

// Crew that finished before the update are asleep, and their older novad didn't
// say how the run ended.
func TestCrewOfAnOlderNovadIsDoneWithoutWakingIt(t *testing.T) {
	agent := provider.NewMockAdapter(provider.MockTurnScript{TextChunks: []string{"Painted."}, Usage: &protocol.TokenUsage{InputTokens: 5, OutputTokens: 2, TotalTokens: 7}})
	f := newCrewFixture(t, 1, agent)
	close(f.adapter.gate)
	ctx := t.Context()
	painter := f.spawn(t, crewParams("Painter"))
	f.waitTold(t, "Painter")
	eventually(t, 20*time.Second, func() bool {
		last, err := f.hub.Store().LastRemoteMessages(ctx, []string{painter.ID})
		return err == nil && last[painter.ID].Status == "complete" && last[painter.ID].HasUsage && last[painter.ID].Role == protocol.RoleAssistant
	}, "the hub never copied the end of the chat")
	if got := f.crewThread(t, painter.ID); got.LastRunStatus != protocol.RunStatusCompleted {
		t.Fatalf("awake: the last run is %q", got.LastRunStatus)
	}
	f.sleepsByItself(t, painter.HostID)

	forget := func(change func(*protocol.Thread)) {
		t.Helper()
		th, ok, err := f.hub.Store().GetRemoteThreadReplica(ctx, painter.ID)
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		th.LastRunStatus, th.UpdatedAt = "", time.Now().Add(time.Hour)
		change(&th)
		if err := f.hub.Store().UpsertRemoteThreadReplicaMeta(ctx, painter.HostID, th); err != nil {
			t.Fatal(err)
		}
	}
	starts := f.adapter.startCalls.Load()
	forget(func(*protocol.Thread) {})
	if got := f.crewThread(t, painter.ID); got.LastRunStatus != protocol.RunStatusCompleted || got.AtWork() {
		t.Errorf("finished: the last run is %q and the thread %s", got.LastRunStatus, got.Status)
	}
	// Its last turn ended after its last message, so that one was not the end.
	forget(func(th *protocol.Thread) { end := time.Now(); th.LastTurnEndedAt = &end })
	if got := f.crewThread(t, painter.ID); got.LastRunStatus != protocol.RunStatusAborted {
		t.Errorf("stopped: the last run is %q", got.LastRunStatus)
	}
	// It worked in the background, which ended with the machine.
	forget(func(th *protocol.Thread) { th.Status, th.LastTurnEndedAt = protocol.ThreadStatusBackground, nil })
	if got := f.crewThread(t, painter.ID); got.LastRunStatus != protocol.RunStatusAborted || got.AtWork() {
		t.Errorf("background: the last run is %q and the thread %s", got.LastRunStatus, got.Status)
	}
	// The machine went to sleep in a second run, of which the hub has no message.
	forget(func(th *protocol.Thread) {
		th.Status, th.ActiveRunID, th.LastRunStatus = protocol.ThreadStatusWorking, "second", protocol.RunStatusRunning
	})
	if got := f.crewThread(t, painter.ID); got.LastRunStatus != protocol.RunStatusAborted || got.AtWork() {
		t.Errorf("a second run cut short: the last run is %q and the thread %s", got.LastRunStatus, got.Status)
	}
	if n := f.adapter.startCalls.Load(); n != starts {
		t.Errorf("listing the crew woke the machine %d times", n-starts)
	}
}

// A machine can be out of reach while its agents work on.
func TestCrewOutOfReachStillWorks(t *testing.T) {
	agent := provider.NewMockAdapter(provider.MockTurnScript{TextChunks: []string{"working"}, WaitUntilStopped: true})
	f := newCrewFixture(t, 1, agent)
	close(f.adapter.gate)
	painter := f.spawn(t, crewParams("Painter"))
	eventually(t, 20*time.Second, func() bool { return f.crewThread(t, painter.ID).AtWork() }, "the painter never worked")
	if _, err := f.app.HostDisconnect(t.Context(), painter.HostID); err != nil {
		t.Fatal(err)
	}
	if got := f.crewThread(t, painter.ID); !got.AtWork() {
		t.Errorf("the painter is %s", got.Status)
	}
}

func TestCrewThatAsksItsCaptain(t *testing.T) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	ctx := t.Context()
	painter := f.spawn(t, crewParams("Painter"))
	f.waitTold(t, "Painter")
	if f.crewThread(t, painter.ID).AsksCaptain {
		t.Fatal("it asks before it did")
	}
	tell := func(text, state string) {
		t.Helper()
		if _, err := newAgentClient(t, f.vms[0], painter.ID).ThreadNotify(ctx, protocol.ThreadNotifyParams{ThreadID: f.captain.ID, Summary: text, State: state}); err != nil {
			t.Fatal(err)
		}
		f.waitTold(t, text)
	}
	tell("Red or blue?", "needs_you")
	if !f.crewThread(t, painter.ID).AsksCaptain {
		t.Error("its question isn't known")
	}
	tell("Never mind.", "")
	if f.crewThread(t, painter.ID).AsksCaptain {
		t.Error("it still asks after a later report")
	}
	tell("Green or blue?", "needs_you")
	if _, err := f.app.MessageSend(ctx, protocol.MessageSendParams{ThreadID: painter.ID, Text: "Blue"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 20*time.Second, func() bool { return !f.crewThread(t, painter.ID).AsksCaptain }, "it still asks after the answer")
}

func TestAMessageForASleepingMachineIsOnItsWay(t *testing.T) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	ctx := t.Context()
	painter := f.spawn(t, crewParams("Painter"))
	f.waitTold(t, "Painter")
	f.sleepsByItself(t, painter.HostID)
	add := protocol.MessageSendParams{ThreadID: painter.ID, Text: "More", CommandID: "more"}
	if err := f.hub.Store().AddWaitingMessage(ctx, store.WaitingMessage{HostID: painter.HostID, Params: add}); err != nil {
		t.Fatal(err)
	}
	if got := f.crewThread(t, painter.ID).WaitingMessage; got != protocol.MessageComing {
		t.Errorf("the message is %q", got)
	}
	if _, err := f.hub.Store().FailWaitingMessages(ctx, painter.HostID, "", "out of reach"); err != nil {
		t.Fatal(err)
	}
	if got := f.crewThread(t, painter.ID).WaitingMessage; got != protocol.MessageHeld {
		t.Errorf("after the last try the message is %q", got)
	}
}
