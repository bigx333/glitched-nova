package orchestrator

import (
	"context"
	"errors"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// A client sends a request again when the connection broke before the answer.
func TestRepeatedCommandsDoNothingTwice(t *testing.T) {
	ctx := context.Background()
	say := func(s string) provider.MockTurnScript { return provider.MockTurnScript{TextChunks: []string{s}} }
	eng, st, _ := newMockEngine(t, say("first answer"), say("second answer"), say("third answer"))
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	send := protocol.MessageSendParams{ThreadID: th.ID, Text: "one"}
	first, err := eng.SendMessage(ctx, "c1", send)
	if err != nil {
		t.Fatal(err)
	}
	settled := func(n int) {
		t.Helper()
		waitUntil(t, 5*time.Second, func() bool {
			s := runStatuses(st, th.ID)
			return len(s) == n && s[n-1] == protocol.RunStatusCompleted
		}, "the turn did not end")
	}
	settled(1)
	runMockTurn(t, eng, st, protocol.MessageSendParams{ThreadID: th.ID, Text: "two"}, 2)
	again, err := eng.SendMessage(ctx, "c1", send)
	if err != nil || again.Message == nil || again.Message.ID != first.Message.ID || again.Run == nil || again.Run.ID != first.Run.ID {
		t.Fatalf("the repeat answers with %+v (%v), want %s", again.Message, err, first.Message.ID)
	}
	if _, err := eng.SendMessage(ctx, "c1", protocol.MessageSendParams{ThreadID: th.ID, Text: "x"}); err != nil {
		t.Fatal(err)
	}
	if err := eng.StopThread(ctx, "c1", protocol.ThreadStopParams{ThreadID: th.ID}); !errors.Is(err, store.ErrInvalidInput) {
		t.Fatalf("an ID used for another call: %v", err)
	}

	edit := protocol.MessageEditParams{ThreadID: th.ID, MessageID: again.Message.ID, Text: "one, edited"}
	e1, err := eng.EditMessage(ctx, "c2", edit)
	if err != nil {
		t.Fatal(err)
	}
	settled(3)
	e2, err := eng.EditMessage(ctx, "c2", edit)
	if err != nil || e2.Message == nil || e2.Message.ID != e1.Message.ID {
		t.Fatalf("the edit's repeat: %+v (%v), want %s", e2.Message, err, e1.Message.ID)
	}
	if s := runStatuses(st, th.ID); len(s) != 3 {
		t.Fatalf("repeats started turns: %v", s)
	}

	f1, err := eng.ForkThread(ctx, "c3", protocol.ThreadForkParams{ThreadID: th.ID})
	if err != nil {
		t.Fatal(err)
	}
	f2, err := eng.ForkThread(ctx, "c3", protocol.ThreadForkParams{ThreadID: th.ID})
	if err != nil || f2.ID != f1.ID {
		t.Fatalf("the repeat forked again: %s, %s (%v)", f1.ID, f2.ID, err)
	}
}

func TestRepeatedStopAndQueueCommands(t *testing.T) {
	ctx := context.Background()
	eng, st, _ := newMockEngine(t, provider.MockTurnScript{WaitUntilStopped: true}, provider.MockTurnScript{WaitUntilStopped: true})
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	start := func(text string) {
		t.Helper()
		if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: text}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 5*time.Second, func() bool { return eng.HasActiveRun(th.ID) }, "no turn")
	}
	start("one")
	q := protocol.MessageSendParams{ThreadID: th.ID, Text: "later", Delivery: "queue"}
	q1, err := eng.SendMessage(ctx, "q", q)
	if err != nil || q1.Queued == nil {
		t.Fatalf("queue: %+v, %v", q1, err)
	}
	if q2, err := eng.SendMessage(ctx, "q", q); err != nil || q2.Queued == nil || q2.Queued.ID != q1.Queued.ID {
		t.Fatalf("the repeat of a queued message: %+v, %v", q2, err)
	}
	for range 2 {
		if err := eng.QueueCancel(ctx, "qc", th.ID, q1.Queued.ID); err != nil {
			t.Fatalf("cancel: %v", err)
		}
	}
	if err := eng.StopThread(ctx, "s", protocol.ThreadStopParams{ThreadID: th.ID}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, func() bool { return !eng.HasActiveRun(th.ID) }, "not stopped")
	start("two")
	if err := eng.StopThread(ctx, "s", protocol.ThreadStopParams{ThreadID: th.ID}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if !eng.HasActiveRun(th.ID) {
		t.Fatal("the repeat of an old stop ended the turn that runs now")
	}
}

func TestRequiredCredentialNeedsAValue(t *testing.T) {
	ctx := context.Background()
	eng, st, _ := newMockEngine(t)
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T"})
	if err != nil {
		t.Fatal(err)
	}
	req, err := eng.CreateRuntimeRequest(ctx, protocol.RequestCreateParams{ThreadID: th.ID, Kind: protocol.RequestKindEnvRequest,
		EnvFields: []protocol.EnvRequestField{{Key: "API_KEY", Required: true}, {Key: "REGION"}}})
	if err != nil {
		t.Fatal(err)
	}
	answer := func(vals map[string]string) (protocol.RuntimeRequest, error) {
		return eng.RespondRequest(ctx, "", protocol.RequestResolveParams{ID: req.ID, Resolution: protocol.RuntimeRequestResolution{Decision: "submit", EnvValues: vals}})
	}
	for _, vals := range []map[string]string{nil, {"API_KEY": ""}, {"API_KEY": " \n", "REGION": "eu"}} {
		if _, err := answer(vals); !errors.Is(err, store.ErrInvalidInput) {
			t.Errorf("%v: %v", vals, err)
		}
	}
	if got, _ := st.GetRuntimeRequest(ctx, req.ID); got.Status != protocol.RequestStatusPending {
		t.Fatalf("the request is %s", got.Status)
	}
	if got, err := answer(map[string]string{"API_KEY": "k"}); err != nil || got.Status != protocol.RequestStatusResolved {
		t.Fatalf("%s, %v", got.Status, err)
	}
	// A second answer, or dismissing it now, changes nothing.
	if _, answered, err := eng.AnswerRequest(ctx, "", protocol.RequestResolveParams{ID: req.ID, Resolution: protocol.RuntimeRequestResolution{Decision: "deny"}}); err != nil || answered {
		t.Fatalf("answered twice (%v)", err)
	}
	if got, err := eng.DismissRequest(ctx, "", req.ID); err != nil || got.Status != protocol.RequestStatusResolved {
		t.Fatalf("dismissed after the answer: %s, %v", got.Status, err)
	}
}

// An automation can be made before the scheduler has started.
func TestAutomationHasItsNextRunBeforeTheSchedulerStarts(t *testing.T) {
	ctx := context.Background()
	eng, st, _ := newMockEngine(t)
	auto, err := st.CreateAutomation(ctx, protocol.AutomationCreateParams{Name: "Daily", Prompt: "go", CronExpr: "0 9 * * *", Timezone: "UTC", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := NewScheduler(st, eng).Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetAutomation(ctx, auto.ID); got.NextRunAt == nil || !got.NextRunAt.After(time.Now()) || got.NextRunAt.UTC().Hour() != 9 {
		t.Fatalf("next run: %v", got.NextRunAt)
	}
}
