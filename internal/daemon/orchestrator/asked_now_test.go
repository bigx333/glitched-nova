package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// A message that was to interrupt the turn starts the next one, once, also if the end
// of the old turn can't be stored for a while and the user sends it again. What else is
// in the queue waits for its turn as ever.
func TestInterruptAndSendWhileTheEndIsNotStored(t *testing.T) {
	const now, waiting = "This now.", "Waiting."
	send := func(r *lastTextRig, text, delivery string) (protocol.MessageSendResult, error) {
		return r.eng.SendMessage(r.t.Context(), "", protocol.MessageSendParams{ThreadID: r.th.ID, Text: text, Delivery: delivery})
	}
	queue := func(r *lastTextRig, text string) string {
		p := protocol.MessageSendParams{ThreadID: r.th.ID, Text: text, Delivery: "queue"}
		if text == now {
			p.ModelID = "mock-other" // The turn that runs can't take it.
		}
		res, err := r.eng.SendMessage(r.t.Context(), "", p)
		if err != nil || res.Queued == nil {
			r.t.Fatalf("%+v, %v", res, err)
		}
		return res.Queued.ID
	}
	stop := func(r *lastTextRig) {
		if err := r.eng.StopThread(r.t.Context(), "", protocol.ThreadStopParams{ThreadID: r.th.ID}); err != nil {
			r.t.Fatal(err)
		}
		waitUntil(r.t, 3*time.Second, func() bool { return r.eng.retryingEnd(r.th.ID) }, "the end was stored")
	}
	refused := func(r *lastTextRig, err error) {
		wantNotStored(r.t, "the first try", err)
	}
	for name, tc := range map[string]struct {
		before func(r *lastTextRig) (again func())
		want   []string
	}{
		"sent again": {func(r *lastTextRig) func() {
			queue(r, waiting)
			return func() {
				_, err := send(r, now, "interrupt")
				refused(r, err)
				if res, err := send(r, now, "interrupt"); err != nil || res.Queued == nil {
					r.t.Fatalf("%+v, %v", res, err)
				}
			}
		}, []string{now, waiting}},
		"send now, twice": {func(r *lastTextRig) func() {
			queue(r, waiting)
			id := queue(r, now)
			return func() {
				_, err := r.eng.QueueSendNow(r.t.Context(), "", r.th.ID, id)
				refused(r, err)
				if _, err := r.eng.QueueSendNow(r.t.Context(), "", r.th.ID, id); err != nil {
					r.t.Fatal(err)
				}
			}
		}, []string{now, waiting}},
		"send now, once": {func(r *lastTextRig) func() {
			queue(r, waiting)
			id := queue(r, now)
			return func() {
				_, err := r.eng.QueueSendNow(r.t.Context(), "", r.th.ID, id)
				refused(r, err)
			}
		}, []string{now, waiting}},
		"a steer sent now": {func(r *lastTextRig) func() {
			queue(r, waiting)
			res, err := send(r, now, "steer")
			if err != nil || res.Message == nil {
				r.t.Fatalf("%+v, %v", res, err)
			}
			waitUntil(r.t, 3*time.Second, func() bool { return len(r.eng.liveSession(r.th.ID).ctrl.PendingSteers()) == 1 }, "the steer didn't go out")
			return func() {
				_, err := r.eng.InterruptSteer(r.t.Context(), r.th.ID, res.Message.ID)
				refused(r, err)
			}
		}, []string{now, waiting}},
		"after a stop": {func(r *lastTextRig) func() {
			queue(r, waiting)
			return func() {
				stop(r)
				if res, err := send(r, now, ""); err != nil || res.Queued == nil {
					r.t.Fatalf("%+v, %v", res, err)
				}
			}
		}, []string{now, waiting}},
		"with less access, after a stop": {func(r *lastTextRig) func() {
			queue(r, waiting)
			return func() {
				stop(r)
				res, err := r.eng.SendMessage(r.t.Context(), "", protocol.MessageSendParams{ThreadID: r.th.ID, Text: now, PermissionMode: protocol.PermissionPlan})
				if err != nil || res.Queued == nil {
					r.t.Fatalf("%+v, %v", res, err)
				}
			}
		}, []string{now, waiting}},
		"stopped since": {func(r *lastTextRig) func() {
			return func() {
				stop(r)
				if _, err := send(r, now, "interrupt"); err != nil {
					r.t.Fatal(err)
				}
				stop(r)
			}
		}, nil},
		"stop, then the turn completes": {func(r *lastTextRig) func() {
			queue(r, waiting)
			return func() {
				r.sess.Emit(provider.AgentEvent{Kind: provider.EventTurnCompleted, TurnCompleted: &provider.TurnCompletedEvent{Outcome: "settled"}})
				waitUntil(r.t, 3*time.Second, func() bool { return r.eng.retryingEnd(r.th.ID) }, "the end was stored")
				stop(r)
				if res, err := send(r, now, "interrupt"); err != nil || res.Queued == nil {
					r.t.Fatalf("%+v, %v", res, err)
				}
			}
		}, []string{now, waiting}},
		"taken back": {func(r *lastTextRig) func() {
			id := queue(r, now)
			return func() {
				_, err := r.eng.QueueSendNow(r.t.Context(), "", r.th.ID, id)
				refused(r, err)
				if err := r.eng.QueueCancel(r.t.Context(), "", r.th.ID, id); err != nil {
					r.t.Fatal(err)
				}
			}
		}, nil},
		"only queued": {func(r *lastTextRig) func() {
			queue(r, waiting)
			return func() { stop(r) }
		}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			noAck := false
			r := newLastTextRigWith(t, provider.MockTurnScript{WaitUntilStopped: true, AckSteers: &noAck})
			mockAdapter(t, r.eng).SetScripts() // The turns of a later session complete.
			r.eng.settleLimit, r.eng.lastTextLimit = 300*time.Millisecond, 300*time.Millisecond
			again := tc.before(r)
			free := sync.OnceFunc(failStatement(t, r.st, runEndInsert))
			defer free()
			again()
			free()
			waitUntil(t, 10*time.Second, func() bool { return !r.eng.retryingEnd(r.th.ID) }, "the end isn't stored")
			defer func() {
				if t.Failed() {
					t.Logf("the next turns were %q", r.sentAfter())
				}
			}()
			waitUntil(t, 5*time.Second, func() bool {
				queue, err := r.st.ListQueuedMessages(t.Context(), r.th.ID)
				return err == nil && len(r.sentAfter()) >= len(tc.want) && (len(tc.want) == 0 || len(queue) == 0)
			}, "the message stays in the queue")
			time.Sleep(200 * time.Millisecond) // Nothing goes out twice.
			if !slices.Equal(r.sentAfter(), tc.want) {
				t.Errorf("the next turns are %q, want %q", r.sentAfter(), tc.want)
			}
		})
	}
}

// sentAfter is what the agent got after the rig's first message.
func (r *lastTextRig) sentAfter() (texts []string) {
	for _, s := range mockAdapter(r.t, r.eng).Sessions() {
		for _, turn := range s.SentTurns() {
			texts = append(texts, turn.Text)
		}
	}
	return texts[1:]
}

// If the user edits it when the old turn's end is stored, it goes out after the edit,
// and not what else waits.
func TestInterruptAndSendGoesOutAfterItsEdit(t *testing.T) {
	for _, completes := range []bool{false, true} {
		t.Run(fmt.Sprintf("completes=%v", completes), func(t *testing.T) {
			t.Parallel()
			testEditOfAsked(t, completes)
		})
	}
}

func testEditOfAsked(t *testing.T, completes bool) {
	r := newLastTextRig(t)
	r.eng.settleLimit, r.eng.lastTextLimit = 300*time.Millisecond, 300*time.Millisecond
	mockAdapter(t, r.eng).SetScripts(provider.MockTurnScript{WaitUntilStopped: true})
	var ids []string
	for _, p := range []protocol.MessageSendParams{{Text: "Waiting."}, {Text: "This now.", ModelID: "mock-other"}} {
		p.ThreadID, p.Delivery = r.th.ID, "queue"
		res, err := r.eng.SendMessage(t.Context(), "", p)
		if err != nil || res.Queued == nil {
			t.Fatalf("%+v, %v", res, err)
		}
		ids = append(ids, res.Queued.ID)
	}
	edit := func(action string) {
		t.Helper()
		if _, err := r.eng.QueueEdit(t.Context(), protocol.MessageQueueEditParams{ThreadID: r.th.ID, ItemID: ids[1], EditID: "edit", Action: action, Text: "This, edited."}); err != nil {
			t.Fatal(err)
		}
	}
	free := sync.OnceFunc(failStatement(t, r.st, runEndInsert))
	defer free()
	if completes {
		r.sess.Emit(provider.AgentEvent{Kind: provider.EventTurnCompleted, TurnCompleted: &provider.TurnCompletedEvent{Outcome: "settled"}})
		waitUntil(t, 3*time.Second, func() bool { return r.eng.retryingEnd(r.th.ID) }, "the end was stored")
	}
	_, err := r.eng.QueueSendNow(t.Context(), "", r.th.ID, ids[1])
	if !completes {
		wantNotStored(t, "send now", err)
	} else if err != nil {
		t.Fatal(err)
	}
	edit(protocol.QueueEditBegin)
	free()
	waitUntil(t, 10*time.Second, func() bool {
		th, err := r.st.GetThread(t.Context(), r.th.ID)
		return err == nil && !r.eng.threadBusy(th)
	}, "the end isn't stored")
	time.Sleep(200 * time.Millisecond)
	if got := r.sentAfter(); len(got) > 0 {
		t.Fatalf("during the edit, %q went out", got)
	}
	edit(protocol.QueueEditSave)
	waitUntil(t, 5*time.Second, func() bool { return len(r.sentAfter()) > 0 }, "the message stays in the queue")
	if got := r.sentAfter(); !slices.Equal(got, []string{"This, edited."}) {
		t.Errorf("the next turns are %q", got)
	}
}

// A stop that comes while the steer is handed back calls it off.
func TestInterruptSteerThenStop(t *testing.T) {
	noAck := false
	r := newLastTextRigWith(t, provider.MockTurnScript{WaitUntilStopped: true, AckSteers: &noAck})
	res, err := r.eng.SendMessage(t.Context(), "", protocol.MessageSendParams{ThreadID: r.th.ID, Text: "This now.", Delivery: "steer"})
	if err != nil || res.Message == nil {
		t.Fatalf("%+v, %v", res, err)
	}
	waitUntil(t, 3*time.Second, func() bool { return len(r.eng.liveSession(r.th.ID).ctrl.PendingSteers()) == 1 }, "the steer didn't go out")
	r.eng.interruptSteerSend = func(ctx context.Context, threadID, _ string, _ []string) (protocol.MessageSendResult, error) {
		if err := r.eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: threadID}); err != nil {
			t.Error(err)
		}
		waitUntil(t, 5*time.Second, func() bool { run, _ := activeSessionState(r.eng, threadID); return run == "" }, "the turn didn't end")
		return protocol.MessageSendResult{}, errEndNotStored()
	}
	_, err = r.eng.InterruptSteer(t.Context(), r.th.ID, res.Message.ID)
	wantNotStored(t, "the steer", err)
	time.Sleep(200 * time.Millisecond)
	if got := r.sentAfter(); len(got) > 0 {
		t.Errorf("after the stop, %q went out", got)
	}
}

// failsAtFirst can't start its first session.
type failsAtFirst struct {
	*provider.MockAdapter
	failed *atomic.Bool
}

func (a failsAtFirst) StartSession(ctx context.Context, req provider.SessionRequest, ctrl *provider.TurnControl) (provider.Session, error) {
	if !a.failed.Swap(true) {
		return nil, errors.New("could not start")
	}
	return a.MockAdapter.StartSession(ctx, req, ctrl)
}

// A turn that never reached the agent has an end to store too.
func TestInterruptAndSendAfterAFailedStart(t *testing.T) {
	st, mock := openTestStore(t), provider.NewMockAdapter()
	e, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(failsAtFirst{mock, new(atomic.Bool)}), EffectPollInterval: 15 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	e.StartEffectWorkers(context.Background())
	t.Cleanup(func() { _ = e.Shutdown(context.Background()) })
	th, err := st.CreateThread(t.Context(), protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	free := sync.OnceFunc(failStatement(t, st, runEndInsert))
	defer free()
	send := func(text, delivery string) (protocol.MessageSendResult, error) {
		return e.SendMessage(t.Context(), "", protocol.MessageSendParams{ThreadID: th.ID, Text: text, Delivery: delivery})
	}
	if _, err := send("go", ""); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, func() bool { return e.retryingEnd(th.ID) }, "the end was stored")
	if res, err := send("This now.", "interrupt"); err != nil || res.Queued == nil {
		t.Fatalf("%+v, %v", res, err)
	}
	free()
	waitUntil(t, 10*time.Second, func() bool {
		s := mock.Sessions()
		return len(s) == 1 && len(s[0].SentTurns()) == 1 && s[0].SentTurns()[0].Text == "This now."
	}, "the message stays in the queue")
}
