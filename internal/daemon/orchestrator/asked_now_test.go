package orchestrator

import (
	"slices"
	"sync"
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
			var got []string
			turns := func() []string {
				got = nil
				for _, s := range mockAdapter(t, r.eng).Sessions() {
					for _, turn := range s.SentTurns() {
						got = append(got, turn.Text)
					}
				}
				return got[1:]
			}
			defer func() {
				if t.Failed() {
					t.Logf("the next turns were %q", turns())
				}
			}()
			waitUntil(t, 5*time.Second, func() bool {
				queue, err := r.st.ListQueuedMessages(t.Context(), r.th.ID)
				return err == nil && len(turns()) >= len(tc.want) && (len(tc.want) == 0 || len(queue) == 0)
			}, "the message stays in the queue")
			time.Sleep(200 * time.Millisecond) // Nothing goes out twice.
			if !slices.Equal(turns(), tc.want) {
				t.Errorf("the next turns are %q, want %q", turns(), tc.want)
			}
		})
	}
}
