package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

const cardAnswer = "Decision for \"Approve the plan\":\n- Approve it"

// cardRig is a thread with a card and a mock provider. Turns that run
// heldTurn go on until release.
type cardRig struct {
	t    *testing.T
	eng  *Engine
	st   *store.Store
	mock *provider.MockAdapter
	th   protocol.Thread
}

func heldTurn() provider.MockTurnScript {
	return provider.MockTurnScript{Requests: []provider.MockRequestScript{{ID: "hold", Kind: protocol.RequestKindPermission, Title: "hold"}}}
}

func newCardEngine(t *testing.T, st *store.Store, mock *provider.MockAdapter) *Engine {
	t.Helper()
	return newCardEngineAt(t, st, mock, nil)
}

func newCardEngineAt(t *testing.T, st *store.Store, mock *provider.MockAdapter, now func() time.Time) *Engine {
	t.Helper()
	eng, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(mock), EffectPollInterval: 20 * time.Millisecond, Now: now})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })
	return eng
}

func newCardRig(t *testing.T, steers bool, scripts ...provider.MockTurnScript) *cardRig {
	t.Helper()
	mock := provider.NewMockAdapter(scripts...)
	caps := mock.Capabilities()
	caps.SteerInFlight = steers
	mock.SetCapabilities(caps)
	st := openTestStore(t)
	r := &cardRig{t: t, st: st, mock: mock, eng: newCardEngine(t, st, mock)}
	r.eng.StartEffectWorkers(context.Background())
	th, err := st.CreateThread(context.Background(), protocol.ThreadCreateParams{Title: "Cards", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	r.th = th
	return r
}

// restart keeps the store, but recovers on a fresh engine before starting
// its workers, in the same order as Server.Start.
func (r *cardRig) restart() {
	r.t.Helper()
	ctx := r.t.Context()
	if err := r.eng.Shutdown(ctx); err != nil {
		r.t.Fatal(err)
	}
	r.mock = provider.NewMockAdapter()
	r.eng = newCardEngine(r.t, r.st, r.mock)
	if _, err := r.eng.RecoverOnBoot(ctx); err != nil {
		r.t.Fatal(err)
	}
	r.eng.StartEffectWorkers(ctx)
}

func (r *cardRig) start() {
	r.t.Helper()
	if _, err := r.eng.SendMessage(context.Background(), "", protocol.MessageSendParams{ThreadID: r.th.ID, Text: "work"}); err != nil {
		r.t.Fatalf("SendMessage: %v", err)
	}
	r.waitTurns(1)
}

// waitHeld waits until the running turn has asked what release answers.
func (r *cardRig) waitHeld() string {
	r.t.Helper()
	var id string
	waitUntil(r.t, 5*time.Second, func() bool {
		reqs, _ := r.st.ListRuntimeRequests(context.Background(), protocol.RequestListParams{ThreadID: r.th.ID, Status: protocol.RequestStatusPending})
		for _, q := range reqs {
			if q.Title == "hold" {
				id = q.ID
			}
		}
		return id != ""
	}, "the turn did not reach its hold")
	return id
}

func (r *cardRig) release() {
	r.t.Helper()
	if _, err := r.eng.RespondRequest(context.Background(), "", protocol.RequestResolveParams{ID: r.waitHeld(), Resolution: protocol.RuntimeRequestResolution{Decision: "allow"}}); err != nil {
		r.t.Fatalf("release the turn: %v", err)
	}
}

func (r *cardRig) card(kind protocol.RuntimeRequestKind, awaited bool) protocol.RuntimeRequest {
	r.t.Helper()
	p := protocol.RequestCreateParams{ThreadID: r.th.ID, Kind: kind, Title: "Approve the plan", Awaited: awaited}
	if kind == protocol.RequestKindEnvRequest {
		p.EnvFields = []protocol.EnvRequestField{{Key: "API_KEY"}} // request_credentials always names them
	}
	if kind == protocol.RequestKindClarify {
		p.Questions = []protocol.ClarifyQuestion{{ID: "q-1", Prompt: "Approve?", Options: []protocol.ClarifyOption{{ID: "approve", Label: "Approve it"}}}}
	}
	req, err := r.eng.CreateRuntimeRequest(context.Background(), p)
	if err != nil {
		r.t.Fatalf("CreateRuntimeRequest: %v", err)
	}
	return req
}

func (r *cardRig) answer(id string) {
	r.t.Helper()
	r.resolve(id, protocol.RuntimeRequestResolution{Decision: "confirm", Answers: map[string][]string{"q-1": {"approve"}}})
}

func (r *cardRig) resolve(id string, res protocol.RuntimeRequestResolution) {
	r.t.Helper()
	if _, err := r.eng.RespondRequest(context.Background(), "", protocol.RequestResolveParams{ID: id, Resolution: res}); err != nil {
		r.t.Fatalf("RespondRequest: %v", err)
	}
}

// received lists all that the provider was given, in order: turns, then the
// steers of each session.
func (r *cardRig) received() (turns, steers []string) {
	for _, s := range r.mock.Sessions() {
		for _, in := range s.SentTurns() {
			turns = append(turns, in.Text)
		}
		for _, st := range s.RecordedSteers() {
			steers = append(steers, st.Text)
		}
	}
	return turns, steers
}

func (r *cardRig) waitTurns(n int) []string {
	r.t.Helper()
	var turns []string
	waitUntil(r.t, 5*time.Second, func() bool { turns, _ = r.received(); return len(turns) >= n }, "the provider did not get the turn")
	return turns
}

func (r *cardRig) waitState(id string, want store.AnswerState) {
	r.t.Helper()
	waitUntil(r.t, 5*time.Second, func() bool {
		got, err := r.st.RequestAnswerState(context.Background(), id)
		return err == nil && got == want
	}, "the answer did not become "+string(want))
}

// restsAfterRestart has no run go on by itself after the next restart, as if each
// had done so already: the thread then waits for the user.
func (r *cardRig) restsAfterRestart() {
	r.t.Helper()
	if _, err := r.st.WriteTx(context.Background(), []sqlite.Statement{{SQL: `UPDATE runs SET continues = 'user' WHERE thread_id = ?`, Args: []any{r.th.ID}}}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *cardRig) waitIdle() {
	r.t.Helper()
	waitUntil(r.t, 5*time.Second, func() bool {
		th, err := r.st.GetThread(context.Background(), r.th.ID)
		return err == nil && th.ActiveRunID == "" && !r.eng.threadBusy(th)
	}, "the thread did not become idle")
}

// wantOnce checks that the agent was told text exactly once, and that the
// user sees it once.
func (r *cardRig) wantOnce(text string, shown int) {
	r.t.Helper()
	turns, steers := r.received()
	if n := strings.Count(strings.Join(append(turns, steers...), "\n"), text); n != 1 {
		r.t.Errorf("the agent got the answer %d times, want once\nturns: %q\nsteers: %q", n, turns, steers)
	}
	if n := countUserMessages(r.t, r.eng, r.th.ID, text); n != shown {
		r.t.Errorf("%d user messages show the answer, want %d", n, shown)
	}
}

func TestCardAnswer_IdleThreadStartsTurn(t *testing.T) {
	r := newCardRig(t, true)
	card := r.card(protocol.RequestKindClarify, false)
	r.answer(card.ID)
	r.answer(card.ID) // A double click.
	r.waitState(card.ID, store.AnswerDelivered)
	r.waitIdle()
	r.wantOnce(cardAnswer, 1)
}

func TestCardAnswer_SteersIntoRunningTurn(t *testing.T) {
	r := newCardRig(t, true, provider.MockTurnScript{WaitUntilStopped: true})
	r.start()
	card := r.card(protocol.RequestKindClarify, false)
	r.answer(card.ID)
	r.waitState(card.ID, store.AnswerDelivered)
	r.wantOnce(cardAnswer, 1)
}

// Without steering, the answer is the next turn, before what was queued.
func TestCardAnswer_GoesBeforeQueuedNotifications(t *testing.T) {
	r := newCardRig(t, false, heldTurn())
	r.start()
	card := r.card(protocol.RequestKindClarify, false)
	r.waitHeld()
	if _, err := r.eng.DeliverAgentNotification(context.Background(), AgentNotificationParams{TargetThreadID: r.th.ID, FromTitle: "Crew", Status: "completed", Summary: "crew is done"}); err != nil {
		t.Fatalf("DeliverAgentNotification: %v", err)
	}
	r.answer(card.ID)
	if turns, steers := r.received(); len(turns) != 1 || len(steers) != 0 {
		t.Fatalf("the running turn was disturbed: turns %q, steers %q", turns, steers)
	}
	r.release()
	turns := r.waitTurns(3)
	if turns[1] != cardAnswer || !strings.Contains(turns[2], "crew is done") {
		t.Fatalf("want the answer, then the notification, got %q", turns[1:])
	}
	r.waitState(card.ID, store.AnswerDelivered)
	r.wantOnce(cardAnswer, 1)
}

// A steer that the provider never confirms before its process ends is given
// to the next one.
func TestCardAnswer_SurvivesProviderCrash(t *testing.T) {
	noAck := false
	r := newCardRig(t, true, provider.MockTurnScript{WaitUntilStopped: true, AckSteers: &noAck})
	r.start()
	card := r.card(protocol.RequestKindClarify, false)
	r.answer(card.ID)
	waitUntil(t, 5*time.Second, func() bool { _, s := r.received(); return len(s) == 1 }, "the answer was not steered")
	r.mock.SetScripts() // The next process replies.
	_ = r.mock.Sessions()[0].Close()
	if turns := r.waitTurns(2); turns[1] != cardAnswer {
		t.Fatalf("turn after the crash = %q", turns[1])
	}
	r.waitState(card.ID, store.AnswerDelivered)
	if n := countUserMessages(t, r.eng, r.th.ID, cardAnswer); n != 1 {
		t.Errorf("%d user messages show the answer, want 1", n)
	}
}

// After a stop nothing starts by itself. The next message brings the answer.
func TestCardAnswer_StoppedThreadGetsItWithNextTurn(t *testing.T) {
	r := newCardRig(t, false, provider.MockTurnScript{WaitUntilStopped: true})
	r.start()
	card := r.card(protocol.RequestKindClarify, false)
	r.answer(card.ID)
	if err := r.eng.StopThread(context.Background(), "", protocol.ThreadStopParams{ThreadID: r.th.ID}); err != nil {
		t.Fatalf("StopThread: %v", err)
	}
	r.waitIdle()
	r.waitState(card.ID, store.AnswerCarry)
	if _, err := r.eng.SendMessage(context.Background(), "", protocol.MessageSendParams{ThreadID: r.th.ID, Text: "go on"}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if turns := r.waitTurns(2); !strings.HasPrefix(turns[1], cardAnswer) || !strings.HasSuffix(turns[1], "go on") {
		t.Fatalf("next turn = %q, want the answer and the message", turns[1])
	}
	r.waitState(card.ID, store.AnswerDelivered)
	r.wantOnce(cardAnswer, 1)
}

// A stopped run whose end isn't noted yet, as while it tries to resume, leaves
// the answer it was to bring to the next message.
func TestCardAnswer_StoppedRunLeavesItsAnswer(t *testing.T) {
	ctx := context.Background()
	r := newCardRig(t, false, provider.MockTurnScript{WaitUntilStopped: true})
	r.start()
	card := r.card(protocol.RequestKindClarify, false)
	r.answer(card.ID)
	old, err := r.st.CreateRun(ctx, protocol.Run{ThreadID: r.th.ID, Ordinal: 2, ProviderID: provider.MockDriverID, ModelID: "mock-fast", Status: protocol.RunStatusRunning, StartedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.WriteTx(ctx, []sqlite.Statement{store.AnswerSentProjection(card.ID, old.ID)}); err != nil {
		t.Fatal(err)
	}
	if err := r.eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: r.th.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: r.th.ID, Text: "go on"}); err != nil {
		t.Fatal(err)
	}
	if turns := r.waitTurns(2); turns[1] != cardAnswer+"\n\n---\n\ngo on" {
		t.Fatalf("next turn = %q, want the answer and the message", turns[1])
	}
}

// A stop before the tool call collects the answer holds it back too.
func TestCardAnswer_StopBeforeCollect(t *testing.T) {
	ctx := context.Background()
	r := newCardRig(t, false, provider.MockTurnScript{WaitUntilStopped: true})
	r.eng.answerCollectGrace = 100 * time.Millisecond
	r.start()
	card := r.card(protocol.RequestKindClarify, true)
	r.answer(card.ID)
	if err := r.eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: r.th.ID}); err != nil {
		t.Fatal(err)
	}
	r.waitIdle()
	time.Sleep(3 * r.eng.answerCollectGrace)
	if turns, _ := r.received(); len(turns) != 1 {
		t.Fatalf("the stopped thread went on by itself: %q", turns)
	}
	if _, err := r.eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: r.th.ID, Text: "go on"}); err != nil {
		t.Fatal(err)
	}
	if turns := r.waitTurns(2); turns[1] != cardAnswer+"\n\n---\n\ngo on" {
		t.Fatalf("next turn = %q, want the answer and the message", turns[1])
	}
}

// A steer from before a stop waits for the user's next message instead of
// starting the thread again, whether its session is still there or not.
func TestSteerFromBeforeAStopWaits(t *testing.T) {
	for _, teardown := range []bool{false, true} {
		t.Run(fmt.Sprintf("teardown %v", teardown), func(t *testing.T) {
			ctx := context.Background()
			r := newCardRig(t, true)
			r.start()
			r.waitIdle()
			steer := turnSteerEffectPayload{ThreadID: r.th.ID, SteerID: "steer_late", Text: "late steer", StopEpoch: r.eng.threadStopEpoch(r.th.ID)}
			if err := r.eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: r.th.ID, Teardown: teardown}); err != nil {
				t.Fatal(err)
			}
			if err := r.eng.runProviderTurnSteer(ctx, steer); err != nil {
				t.Fatal(err)
			}
			if _, steers := r.received(); len(steers) != 0 || len(runStatuses(r.st, r.th.ID)) != 1 {
				t.Fatalf("the stopped thread went on by itself: steers %q, runs %v", steers, runStatuses(r.st, r.th.ID))
			}
			if _, err := r.eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: r.th.ID, Text: "go on"}); err != nil {
				t.Fatal(err)
			}
			if turns := r.waitTurns(3); !slices.Equal(turns[1:], []string{"go on", "late steer"}) {
				t.Fatalf("turns after the stop = %q, want the message and then the steer", turns[1:])
			}
			// One that comes only now isn't left in the queue.
			r.waitIdle()
			steer.SteerID, steer.Text = "steer_later", "later steer"
			if err := r.eng.runProviderTurnSteer(ctx, steer); err != nil {
				t.Fatal(err)
			}
			if turns := r.waitTurns(4); turns[3] != "later steer" {
				t.Fatalf("turns after the stop = %q", turns[1:])
			}
		})
	}
}

// Around a stop whose turn is still ending, the user's answer and message reach
// the agent in the order they were given, and none is lost.
func TestCardAnswer_AndMessageAroundStop(t *testing.T) {
	for _, tc := range []struct {
		name  string
		steps string // a: the answer, s: the stop, m: a message
		want  []string
	}{
		{"answer, stop, message", "asm", []string{cardAnswer + "\n\n---\n\ngo on"}},
		{"stop, answer, message", "sam", []string{cardAnswer, "go on"}},
		{"stop, message, answer", "sma", nil}, // One turn or two: the answer may come before the message's turn begins.
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCardRig(t, false)
			as := idleSession(t, r.eng, r.st, r.th)
			card := r.card(protocol.RequestKindClarify, false)
			do := func(steps string) {
				for _, step := range steps {
					if step == 'a' {
						r.answer(card.ID)
					} else if _, err := r.eng.SendMessage(context.Background(), "", protocol.MessageSendParams{ThreadID: r.th.ID, Text: "go on"}); err != nil {
						t.Fatalf("SendMessage: %v", err)
					}
				}
			}
			before, after, _ := strings.Cut(tc.steps, "s")
			stopSlowly(t, r.eng, r.st, r.th, as, func() { do(before) })
			do(after)
			if turns := r.waitTurns(1 + len(tc.want)); tc.want != nil && !slices.Equal(turns[1:], tc.want) {
				t.Fatalf("turns after the stop = %q, want %q", turns[1:], tc.want)
			}
			r.waitState(card.ID, store.AnswerDelivered)
			r.wantOnce(cardAnswer, 1)
			if turns, _ := r.received(); strings.Count(strings.Join(turns, "\n"), "go on") != 1 {
				t.Fatalf("the agent got %q, want the message once", turns)
			}
		})
	}
}

// The daemon ends right after the answer, before or while it is delivered.
func TestCardAnswer_SurvivesRestart(t *testing.T) {
	for _, steers := range []bool{false, true} {
		name := "queued"
		if steers {
			name = "steered but not confirmed"
		}
		t.Run(name, func(t *testing.T) {
			ctx, noAck := context.Background(), false
			r := newCardRig(t, steers, provider.MockTurnScript{WaitUntilStopped: true, AckSteers: &noAck})
			r.start()
			card := r.card(protocol.RequestKindClarify, false)
			r.answer(card.ID)
			if steers {
				waitUntil(t, 5*time.Second, func() bool { _, s := r.received(); return len(s) == 1 }, "the answer was not steered")
			}
			if err := r.eng.Shutdown(ctx); err != nil {
				t.Fatalf("Shutdown: %v", err)
			}

			r.mock = provider.NewMockAdapter()
			r.eng = newCardEngine(t, r.st, r.mock)
			if _, err := r.eng.RecoverOnBoot(ctx); err != nil {
				t.Fatalf("RecoverOnBoot: %v", err)
			}
			r.eng.StartEffectWorkers(ctx)
			r.waitTurns(1)
			r.waitState(card.ID, store.AnswerDelivered)
			r.waitIdle()
			r.wantOnce(cardAnswer, 1)
		})
	}
}

// A dismissed card tells a running agent, but wakes no idle one.
func TestCardAnswer_Dismissed(t *testing.T) {
	const told = `The user dismissed your card "Approve the plan" without an answer.`
	dismiss := map[string]func(*cardRig, string){
		"resolve": func(r *cardRig, id string) { r.resolve(id, protocol.RuntimeRequestResolution{Decision: "dismiss"}) },
		"dismiss": func(r *cardRig, id string) {
			if _, err := r.eng.DismissRequest(context.Background(), "", id); err != nil {
				r.t.Fatalf("DismissRequest: %v", err)
			}
		},
	}
	for name, do := range dismiss {
		t.Run(name+" busy", func(t *testing.T) {
			r := newCardRig(t, true, provider.MockTurnScript{WaitUntilStopped: true})
			r.start()
			card := r.card(protocol.RequestKindClarify, false)
			do(r, card.ID)
			r.waitState(card.ID, store.AnswerDelivered)
			r.wantOnce(told, 0)
		})
		t.Run(name+" idle", func(t *testing.T) {
			r := newCardRig(t, true)
			card := r.card(protocol.RequestKindClarify, false)
			do(r, card.ID)
			if runs, err := r.st.ListRuns(context.Background(), r.th.ID); err != nil || len(runs) != 0 {
				t.Fatalf("a dismissed card started %d runs (%v)", len(runs), err)
			}
			r.waitState(card.ID, store.AnswerCarry)
			r.start()
			r.waitState(card.ID, store.AnswerDelivered)
			r.wantOnce(told, 0)
		})
	}
}

// A tool call that waits gets the answer, and nothing else does.
func TestCardAnswer_AwaitedIsCollectedOnce(t *testing.T) {
	ctx := context.Background()
	r := newCardRig(t, true, provider.MockTurnScript{WaitUntilStopped: true})
	r.eng.answerCollectGrace = time.Hour
	r.start()
	card := r.card(protocol.RequestKindClarify, true)
	collect := func() protocol.RequestCollectResult {
		t.Helper()
		res, err := r.eng.CollectRequest(ctx, protocol.RequestCollectParams{ID: card.ID})
		if err != nil {
			t.Fatalf("CollectRequest: %v", err)
		}
		return res
	}
	if collect().Collected {
		t.Fatal("collected before there was an answer")
	}
	r.answer(card.ID)
	if res := collect(); !res.Collected || res.Request.Resolution == nil || res.Request.Resolution.Answers["q-1"][0] != "approve" {
		t.Fatalf("collected %+v", res)
	}
	if collect().Collected {
		t.Fatal("the answer was collected twice")
	}
	if turns, steers := r.received(); len(turns) != 1 || len(steers) != 0 {
		t.Fatalf("the answer also came as a message: turns %q, steers %q", turns, steers)
	}
}

// If the tool call is gone, the answer comes as a message after all.
func TestCardAnswer_AwaitedButNotCollected(t *testing.T) {
	ctx := context.Background()
	release := func(r *cardRig, id string) {
		if res, err := r.eng.CollectRequest(ctx, protocol.RequestCollectParams{ID: id, Release: true}); err != nil || res.Collected {
			r.t.Fatalf("release: %+v, %v", res, err)
		}
	}
	for name, do := range map[string]func(*cardRig, string){
		"timed out before the answer": func(r *cardRig, id string) { release(r, id); r.answer(id) },
		"canceled after the answer":   func(r *cardRig, id string) { r.answer(id); release(r, id) },
		"reply lost": func(r *cardRig, id string) {
			r.answer(id)
			if res, err := r.eng.CollectRequest(ctx, protocol.RequestCollectParams{ID: id}); err != nil || !res.Collected {
				r.t.Fatalf("collect: %+v, %v", res, err)
			}
			release(r, id)
		},
		"killed": func(r *cardRig, id string) { r.eng.answerCollectGrace = time.Millisecond; r.answer(id) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newCardRig(t, true, provider.MockTurnScript{WaitUntilStopped: true})
			r.eng.answerCollectGrace = time.Hour
			r.start()
			card := r.card(protocol.RequestKindClarify, true)
			do(r, card.ID)
			r.waitState(card.ID, store.AnswerDelivered)
			if res, err := r.eng.CollectRequest(ctx, protocol.RequestCollectParams{ID: card.ID}); err != nil || res.Collected {
				t.Fatalf("delivered and collected: %+v, %v", res, err)
			}
			r.wantOnce(cardAnswer, 1)
		})
	}
}

// A tool call ends with its turn. An answer that comes after that must reach the
// agent as a message, and not be left for the call to collect.
func TestCardAnswer_AwaitedPastTheEndOfItsTurn(t *testing.T) {
	ctx := context.Background()
	for _, busy := range []bool{false, true} {
		t.Run(fmt.Sprintf("another turn runs %v", busy), func(t *testing.T) {
			r := newCardRig(t, true, heldTurn(), provider.MockTurnScript{TextChunks: []string{"ok"}, WaitUntilStopped: busy})
			r.eng.answerCollectGrace = time.Hour
			r.start()
			r.waitHeld()
			card := r.card(protocol.RequestKindClarify, true)
			r.release()
			r.waitIdle()
			if busy {
				if _, err := r.eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: r.th.ID, Text: "more work"}); err != nil {
					t.Fatal(err)
				}
				r.waitTurns(2)
			}
			r.answer(card.ID)
			r.waitState(card.ID, store.AnswerDelivered)
			if res, err := r.eng.CollectRequest(ctx, protocol.RequestCollectParams{ID: card.ID}); err != nil || res.Collected {
				t.Fatalf("delivered and collected: %+v, %v", res, err)
			}
			r.wantOnce(cardAnswer, 1)
		})
	}
}

// An answer that is still to be collected when its turn ends goes out then, and
// doesn't wait for the call any longer.
func TestCardAnswer_AwaitedWhenItsTurnEnds(t *testing.T) {
	ctx := context.Background()
	check := func(r *cardRig, card protocol.RuntimeRequest) {
		r.t.Helper()
		r.waitState(card.ID, store.AnswerDelivered)
		if res, err := r.eng.CollectRequest(ctx, protocol.RequestCollectParams{ID: card.ID}); err != nil || res.Collected {
			r.t.Errorf("delivered and collected: %+v, %v", res, err)
		}
		r.wantOnce(cardAnswer, 1)
	}
	t.Run("stored before the end", func(t *testing.T) {
		r := newCardRig(t, true, heldTurn())
		r.eng.answerCollectGrace = time.Hour
		r.start()
		r.waitHeld()
		card := r.card(protocol.RequestKindClarify, true)
		r.answer(card.ID)
		r.waitState(card.ID, store.AnswerAwaited)
		r.release()
		check(r, card)
	})
	storedAfter := func(t *testing.T, reopened bool) (*cardRig, protocol.RuntimeRequest) {
		r := newCardRig(t, true, heldTurn())
		_ = r.eng.Shutdown(ctx)
		var beforeStore atomic.Pointer[func()]
		r.eng = newCardEngineAt(t, r.st, r.mock, func() time.Time {
			// Only as the answer is stored: the session's own goroutine may still be
			// at the request before, and would wait here for an end that it handles.
			if beforeStore.Load() != nil && strings.Contains(string(debug.Stack()), ".AnswerRequest(") {
				if f := beforeStore.Swap(nil); f != nil {
					(*f)()
				}
			}
			return time.Now()
		})
		r.eng.answerCollectGrace = time.Hour
		r.eng.StartEffectWorkers(ctx)
		r.start()
		r.waitHeld()
		card := r.card(protocol.RequestKindClarify, true)
		// The answer takes its time once it is to be left for the call.
		end := func() {
			if err := r.mock.Sessions()[0].RespondRequest(ctx, "hold", map[string]any{"decision": "allow"}); err != nil {
				t.Errorf("end the turn: %v", err)
			}
			r.waitIdle()
			if reopened { // As a follow-up turn does.
				if err := r.st.UpdateThreadRuntimeStateIfRun(ctx, r.th.ID, card.RunID, protocol.ThreadStatusWorking, card.RunID, false); err != nil {
					t.Error(err)
				}
			}
		}
		beforeStore.Store(&end)
		r.answer(card.ID)
		if beforeStore.Load() != nil {
			t.Fatal("the turn did not end before the answer was stored")
		}
		return r, card
	}
	t.Run("stored right after the end", func(t *testing.T) {
		r, card := storedAfter(t, false)
		check(r, card)
	})
	t.Run("stored after the end, as the run goes on", func(t *testing.T) {
		r, card := storedAfter(t, true)
		if got, err := r.st.RequestAnswerState(ctx, card.ID); err != nil || got == store.AnswerAwaited {
			t.Errorf("the answer is %q, %v: it waits for a call that is over", got, err)
		}
	})
	t.Run("while a stopped turn ends", func(t *testing.T) {
		r := newCardRig(t, true, provider.MockTurnScript{WaitUntilStopped: true, StopDelay: 200 * time.Millisecond})
		r.eng.answerCollectGrace = time.Hour
		r.start()
		card := r.card(protocol.RequestKindClarify, true)
		if err := r.eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: r.th.ID}); err != nil {
			t.Fatal(err)
		}
		if !r.eng.hasActiveRun(r.th.ID) {
			t.Fatal("the turn ended at once")
		}
		r.answer(card.ID)
		check(r, card)
	})
}

// The end of a turn takes the run off the session before it stores that. A call
// that asks in between is about to be dropped, so it doesn't get the answer.
func TestCardAnswer_CollectedAsItsTurnEnds(t *testing.T) {
	ctx := context.Background()
	r := newCardRig(t, true, heldTurn())
	r.eng.answerCollectGrace = time.Hour
	r.start()
	r.waitHeld()
	card := r.card(protocol.RequestKindClarify, true)
	r.answer(card.ID)
	r.waitState(card.ID, store.AnswerAwaited)

	as := r.eng.liveSession(r.th.ID)
	setRun := func(id string) {
		as.mu.Lock()
		defer as.mu.Unlock()
		as.activeRunID = id
	}
	setRun("")
	res, err := r.eng.CollectRequest(ctx, protocol.RequestCollectParams{ID: card.ID})
	if err != nil || res.Collected {
		t.Errorf("collected by a call whose turn is over: %+v, %v", res, err)
	}
	if got, err := r.st.RequestAnswerState(ctx, card.ID); err != nil || got != store.AnswerOwed {
		t.Errorf("the answer is %q, %v, want it owed", got, err)
	}
	setRun(card.RunID)
	r.release()
	r.waitState(card.ID, store.AnswerDelivered)
	r.wantOnce(cardAnswer, 1)
}

// A follow-up turn goes on with the run of the turn before, whose tool calls are
// over all the same.
func TestCardAnswer_AwaitedByTheTurnBefore(t *testing.T) {
	ctx := context.Background()
	r := newCardRig(t, true, heldTurn())
	r.eng.answerCollectGrace = time.Hour
	r.start()
	r.waitHeld()
	card := r.card(protocol.RequestKindClarify, true)
	r.release()
	r.waitIdle()
	if err := r.st.UpdateThreadRuntimeStateIfRun(ctx, r.th.ID, card.RunID, protocol.ThreadStatusWorking, card.RunID, false); err != nil {
		t.Fatal(err)
	}
	r.answer(card.ID)
	if got, err := r.st.RequestAnswerState(ctx, card.ID); err != nil || got == store.AnswerAwaited {
		t.Fatalf("the answer is %q, %v: it waits for a call that is over", got, err)
	}
}

// Credentials come as names, never as values.
func TestCardAnswer_CredentialsAfterToolCallGaveUp(t *testing.T) {
	r := newCardRig(t, true, provider.MockTurnScript{WaitUntilStopped: true})
	r.start()
	card := r.card(protocol.RequestKindEnvRequest, false)
	r.resolve(card.ID, protocol.RuntimeRequestResolution{Decision: "submit", EnvValues: map[string]string{"API_KEY": "s3cret-value"}})
	r.waitState(card.ID, store.AnswerDelivered)
	_, steers := r.received()
	if len(steers) != 1 || !strings.Contains(steers[0], "API_KEY") || strings.Contains(steers[0], "s3cret-value") {
		t.Fatalf("steers = %q", steers)
	}
}

// The user can interrupt the turn for an answer that the provider holds.
func TestCardAnswer_InterruptForSteeredAnswer(t *testing.T) {
	noAck := false
	r := newCardRig(t, true, provider.MockTurnScript{WaitUntilStopped: true, AckSteers: &noAck}, provider.MockTurnScript{TextChunks: []string{"ok"}})
	r.start()
	card := r.card(protocol.RequestKindClarify, false)
	r.answer(card.ID)
	waitUntil(t, 5*time.Second, func() bool { _, s := r.received(); return len(s) == 1 }, "the answer was not steered")
	res, err := r.eng.InterruptSteer(context.Background(), r.th.ID, "ans_"+card.ID)
	if err != nil || res.Run == nil {
		t.Fatalf("InterruptSteer: %+v, %v", res, err)
	}
	if turns := r.waitTurns(2); turns[1] != cardAnswer {
		t.Fatalf("turn after the interrupt = %q", turns[1])
	}
	r.waitState(card.ID, store.AnswerDelivered)
	if n := countUserMessages(t, r.eng, r.th.ID, cardAnswer); n != 1 {
		t.Errorf("%d user messages show the answer, want 1", n)
	}
}

// refusingSession refuses steers, as Codex does when the turn just ended.
type refusingSession struct{ provider.Session }

func (refusingSession) Steer(context.Context, string, string, []provider.TurnAttachment) error {
	return errors.New("no active turn to steer")
}

type refusingAdapter struct{ *provider.MockAdapter }

func (a refusingAdapter) StartSession(ctx context.Context, req provider.SessionRequest, ctrl *provider.TurnControl) (provider.Session, error) {
	s, err := a.MockAdapter.StartSession(ctx, req, ctrl)
	return refusingSession{s}, err
}

func TestCardAnswer_RefusedSteerIsNextTurn(t *testing.T) {
	r := newCardRig(t, true, heldTurn())
	r.eng.registry = provider.NewRegistry(refusingAdapter{r.mock})
	r.start()
	card := r.card(protocol.RequestKindClarify, false)
	r.answer(card.ID)
	r.release()
	if turns := r.waitTurns(2); turns[1] != cardAnswer {
		t.Fatalf("next turn = %q", turns[1])
	}
	r.waitState(card.ID, store.AnswerDelivered)
	r.wantOnce(cardAnswer, 1)
}

// A turn that fails drains no queue, but the answer still gets its turn. If
// that one fails too, the answer waits for the next.
func TestCardAnswer_FailedTurns(t *testing.T) {
	fail := provider.MockTurnScript{Outcome: "error", Error: "refused"}
	held := heldTurn()
	held.Outcome, held.Error = "error", "refused"
	r := newCardRig(t, false, held, fail)
	r.start()
	card := r.card(protocol.RequestKindClarify, false)
	r.answer(card.ID)
	r.release()
	if turns := r.waitTurns(2); turns[1] != cardAnswer {
		t.Fatalf("turn after the failed one = %q", turns[1])
	}
	r.waitIdle()
	if _, err := r.eng.SendMessage(context.Background(), "", protocol.MessageSendParams{ThreadID: r.th.ID, Text: "try again"}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	turns := r.waitTurns(3)
	if !strings.HasPrefix(turns[2], cardAnswer) || !strings.HasSuffix(turns[2], "try again") {
		t.Fatalf("next message's turn = %q", turns[2])
	}
	r.waitState(card.ID, store.AnswerDelivered)
}

func TestCardAnswer_DroppedSteerIsNextTurn(t *testing.T) {
	held := heldTurn()
	held.DropSteers = true
	r := newCardRig(t, true, held)
	r.start()
	card := r.card(protocol.RequestKindClarify, false)
	r.answer(card.ID)
	waitUntil(t, 5*time.Second, func() bool { _, s := r.received(); return len(s) == 1 }, "the answer was not steered")
	r.release() // The mock drops it only now.
	if turns := r.waitTurns(2); turns[1] != cardAnswer {
		t.Fatalf("next turn = %q", turns[1])
	}
	r.waitState(card.ID, store.AnswerDelivered)
}

// A stop that comes before the steer is sent holds the answer back, though
// the session is still there.
func TestCardAnswer_StopBeforeSteer(t *testing.T) {
	ctx := context.Background()
	r := newCardRig(t, true)
	r.start()
	r.waitIdle()
	card := r.card(protocol.RequestKindClarify, false)
	if _, err := r.st.WriteTx(ctx, []sqlite.Statement{store.AnswerSentProjection(card.ID, "steer_late")}); err != nil {
		t.Fatal(err)
	}
	r.eng.answerSteers.Store("steer_late", answerSteer{r.th.ID, r.eng.threadStopEpoch(r.th.ID)})
	r.eng.bumpThreadStopEpoch(r.th.ID)
	if err := r.eng.runProviderTurnSteer(ctx, turnSteerEffectPayload{ThreadID: r.th.ID, SteerID: "steer_late", Text: cardAnswer}); err != nil {
		t.Fatalf("runProviderTurnSteer: %v", err)
	}
	r.waitState(card.ID, store.AnswerCarry)
	if turns, steers := r.received(); len(turns) != 1 || len(steers) != 0 {
		t.Fatalf("the stopped thread got turns %q, steers %q", turns, steers)
	}
}

// A stop also holds after the daemon has gone down, for an answer that the
// provider hasn't confirmed. The daemon goes down here before the steer with it
// is sent, or before the end of the run that began with it is stored.
func TestCardAnswer_StopOutlivesTheDaemon(t *testing.T) {
	for _, via := range []string{"steer", "run"} {
		for _, confirmed := range []string{"never", "before the stop", "after the stop"} {
			t.Run(via+" confirmed "+confirmed, func(t *testing.T) {
				ctx := context.Background()
				r := newCardRig(t, true)
				r.start()
				r.waitIdle()
				card := r.card(protocol.RequestKindClarify, false)
				id := "steer_late"
				if via == "run" {
					run, err := r.st.CreateRun(ctx, protocol.Run{ThreadID: r.th.ID, Ordinal: 2, ProviderID: provider.MockDriverID, ModelID: "mock-fast", Status: protocol.RunStatusRunning, StartedAt: time.Now()})
					if err != nil {
						t.Fatal(err)
					}
					id = run.ID
				}
				if _, err := r.st.WriteTx(ctx, []sqlite.Statement{
					store.AnswerProjection(card.ID, protocol.RequestStatusResolved, `{"decision":"confirm","answers":{"q-1":["approve"]}}`, time.Now(), store.AnswerOwed),
					store.AnswerSentProjection(card.ID, id),
				}); err != nil {
					t.Fatal(err)
				}
				confirm := func(when string) {
					if when == confirmed {
						r.eng.settleAnswer(ctx, id, store.AnswerDelivered)
					}
				}
				confirm("before the stop")
				if err := r.eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: r.th.ID}); err != nil {
					t.Fatal(err)
				}
				if state, err := r.st.RequestAnswerState(ctx, card.ID); err != nil || state != map[bool]store.AnswerState{true: store.AnswerDelivered, false: store.AnswerCarry}[confirmed == "before the stop"] {
					t.Errorf("the stop left the answer %q, %v", state, err) // Not a state that an older daemon doesn't know.
				}
				confirm("after the stop")

				if err := r.eng.Shutdown(ctx); err != nil {
					t.Fatal(err)
				}
				r.mock = provider.NewMockAdapter()
				r.eng = newCardEngine(t, r.st, r.mock)
				if _, err := r.eng.RecoverOnBoot(ctx); err != nil {
					t.Fatal(err)
				}
				if owed, err := r.st.ThreadsOwedAnswers(ctx); err != nil || len(owed) != 0 {
					t.Fatalf("the restart sends answers to %q, %v", owed, err)
				}
				r.eng.StartEffectWorkers(ctx)
				if _, err := r.eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: r.th.ID, Text: "go on"}); err != nil {
					t.Fatal(err)
				}
				want := "go on"
				if confirmed == "never" {
					want = cardAnswer + "\n\n---\n\ngo on"
				}
				if turns := r.waitTurns(1); turns[0] != want {
					t.Errorf("next turn = %q, want %q", turns[0], want)
				}
				r.waitState(card.ID, store.AnswerDelivered)
			})
		}
	}
}

// The first message after a stop brings the answer that was in a steer, though
// nobody knows yet what became of that. What comes of it later changes nothing.
func TestCardAnswer_NextMessageHasTheStoppedSteersAnswer(t *testing.T) {
	ctx, noAck := context.Background(), false
	for _, later := range []string{"taken back", "confirmed"} {
		t.Run(later, func(t *testing.T) {
			r := newCardRig(t, true, provider.MockTurnScript{}, provider.MockTurnScript{WaitUntilStopped: true, AckSteers: &noAck})
			r.start()
			r.waitIdle()
			card := r.card(protocol.RequestKindClarify, false)
			if _, err := r.st.WriteTx(ctx, []sqlite.Statement{
				store.AnswerProjection(card.ID, protocol.RequestStatusResolved, `{"decision":"confirm","answers":{"q-1":["approve"]}}`, time.Now(), store.AnswerOwed),
				store.AnswerSentProjection(card.ID, "steer_late"),
			}); err != nil {
				t.Fatal(err)
			}
			r.eng.answerSteers.Store("steer_late", answerSteer{r.th.ID, r.eng.threadStopEpoch(r.th.ID)})
			if err := r.eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: r.th.ID}); err != nil {
				t.Fatal(err)
			}
			if _, err := r.eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: r.th.ID, Text: "go on"}); err != nil {
				t.Fatal(err)
			}
			if turns := r.waitTurns(2); turns[1] != cardAnswer+"\n\n---\n\ngo on" {
				t.Fatalf("next turn = %q, want the answer and the message", turns[1])
			}
			before, err := r.st.RequestAnswerState(ctx, card.ID)
			if err != nil {
				t.Fatal(err)
			}
			if later == "confirmed" {
				r.eng.confirmAnswerSteer(ctx, "steer_late")
			} else {
				r.eng.takeBackAnswer(ctx, "steer_late", false)
			}
			if after, err := r.st.RequestAnswerState(ctx, card.ID); err != nil || after != before && after != store.AnswerDelivered {
				t.Errorf("the old steer made the answer %q, %v, was %q", after, err, before)
			}
			r.wantOnce(cardAnswer, 1)
		})
	}
}

// If the stop itself can't be stored, an answer on its way isn't held back.
func TestCardAnswer_StopThatFailedHoldsNothing(t *testing.T) {
	r := newCardRig(t, true)
	r.start()
	r.waitIdle()
	card := r.card(protocol.RequestKindClarify, false)
	if _, err := r.st.WriteTx(context.Background(), []sqlite.Statement{store.AnswerSentProjection(card.ID, "steer_late")}); err != nil {
		t.Fatal(err)
	}
	ctx, giveUp := context.WithCancel(context.Background())
	r.eng.AddOnThreadStop(func(string) string { giveUp(); return "" })
	if err := r.eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: r.th.ID}); err == nil {
		t.Fatal("the stop didn't fail")
	}
	r.waitState(card.ID, store.AnswerSent)
}

// A run that ends without a word after a tool call collected the answer, as
// when the daemon goes down, may not have got it.
func TestCardAnswer_CollectedButUnconfirmed(t *testing.T) {
	ctx := context.Background()
	r := newCardRig(t, true, provider.MockTurnScript{WaitUntilStopped: true})
	r.start()
	card := r.card(protocol.RequestKindClarify, true)
	r.answer(card.ID)
	if res, err := r.eng.CollectRequest(ctx, protocol.RequestCollectParams{ID: card.ID}); err != nil || !res.Collected {
		t.Fatalf("collect: %+v, %v", res, err)
	}
	// What the adapters say for a tool call that is open when they exit.
	r.eng.handleProviderEvent(ctx, r.eng.liveSession(r.th.ID), provider.AgentEvent{
		Kind:           provider.EventToolCallUpdate,
		ToolCallUpdate: &provider.ToolCallUpdateEvent{ItemID: "ask", ToolName: "clarify_questions", Phase: protocol.TurnPhaseFailed, Error: "session exited before tool completed"},
	})
	if err := r.eng.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	r.mock = provider.NewMockAdapter()
	r.eng = newCardEngine(t, r.st, r.mock)
	if _, err := r.eng.RecoverOnBoot(ctx); err != nil {
		t.Fatalf("RecoverOnBoot: %v", err)
	}
	r.eng.StartEffectWorkers(ctx)
	if turns := r.waitTurns(1); turns[0] != cardAnswer {
		t.Fatalf("turn after the restart = %q", turns[0])
	}
	r.waitState(card.ID, store.AnswerDelivered)
}

// A permission request that closed with the daemon takes one answer, unless the
// thread has gone on. An answer that is sent again counts once.
func TestCardAnswer_LateForPermission(t *testing.T) {
	ctx := context.Background()
	r := newCardRig(t, false, heldTurn())
	r.start()
	held, sibling := r.waitHeld(), r.card(protocol.RequestKindPermission, false)
	if err := r.eng.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	restart := func() {
		r.restsAfterRestart()
		r.mock = provider.NewMockAdapter()
		r.eng = newCardEngine(t, r.st, r.mock)
		if _, err := r.eng.RecoverOnBoot(ctx); err != nil {
			t.Fatal(err)
		}
		r.eng.StartEffectWorkers(ctx)
	}
	restart()
	answer := func(command, id, decision string, want bool) {
		t.Helper()
		_, answered, err := r.eng.AnswerRequest(ctx, command, protocol.RequestResolveParams{ID: id, Resolution: protocol.RuntimeRequestResolution{Decision: decision}})
		if err != nil || answered != want {
			t.Errorf("%s: answered %v, want %v (%v)", command, answered, want, err)
		}
	}
	answer("c1", held, "allow", true)
	answer("c1", held, "allow", true)
	answer("c2", held, "allow", false)
	r.waitTurns(1)
	r.waitIdle()
	if _, _, err := r.eng.AnswerRequest(ctx, "c1", protocol.RequestResolveParams{ID: sibling.ID, Resolution: protocol.RuntimeRequestResolution{Decision: "allow"}}); err == nil {
		t.Error("another card took the command ID of the first")
	}
	answer("c3", sibling.ID, "deny", true) // Its turn is the same, which only went on with an answer.
	r.waitTurns(2)
	r.waitIdle()
	r.wantOnce("has allowed that request", 0) // the whole text, which the chat shows
	r.wantOnce("has denied that request", 0)
	if msg, err := r.st.GetMessage(ctx, "ans_"+held); err != nil || msg.Role != protocol.RoleUser {
		t.Errorf("the chat has %+v %v", msg, err)
	}

	late := r.card(protocol.RequestKindPermission, false)
	if _, err := r.st.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE runtime_requests SET run_id = ? WHERE id = ?`, Args: []any{func() string {
		runs, _ := r.st.ListRuns(ctx, r.th.ID)
		return runs[0].ID
	}(), late.ID}}}); err != nil {
		t.Fatal(err)
	}
	_ = r.eng.Shutdown(ctx)
	restart()
	if _, err := r.eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: r.th.ID, Text: "never mind"}); err != nil {
		t.Fatal(err)
	}
	r.waitTurns(1)
	r.waitIdle()
	answer("c4", late.ID, "allow", false)
}

// An answer started a turn, and the user said something else in it.
func TestCardAnswer_LateAfterASteer(t *testing.T) {
	ctx := context.Background()
	r := newCardRig(t, true, heldTurn())
	r.start()
	held, sibling := r.waitHeld(), r.card(protocol.RequestKindPermission, false)
	if err := r.eng.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	r.restsAfterRestart()
	r.mock = provider.NewMockAdapter(provider.MockTurnScript{WaitUntilStopped: true})
	r.eng = newCardEngine(t, r.st, r.mock)
	if _, err := r.eng.RecoverOnBoot(ctx); err != nil {
		t.Fatal(err)
	}
	r.eng.StartEffectWorkers(ctx)
	r.resolve(held, protocol.RuntimeRequestResolution{Decision: "allow"})
	r.waitTurns(1)
	if ok, err := r.st.TakesLateAnswer(ctx, sibling.ID); err != nil || !ok {
		t.Errorf("before the message: %v %v", ok, err)
	}
	if _, err := r.eng.SteerMessage(ctx, "", protocol.MessageSendParams{ThreadID: r.th.ID, Text: "do something else"}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, func() bool { _, s := r.received(); return len(s) == 1 }, "the message was not steered")
	_, answered, err := r.eng.AnswerRequest(ctx, "", protocol.RequestResolveParams{ID: sibling.ID, Resolution: protocol.RuntimeRequestResolution{Decision: "allow"}})
	if err != nil || answered {
		t.Errorf("after the message: answered %v (%v)", answered, err)
	}
}

// Answers on two threads have the same command ID. Only one may count, and the
// agent of the other must not hear of it.
func TestCardAnswer_SameCommandOnTwoThreads(t *testing.T) {
	ctx := context.Background()
	a, b := newCardRig(t, false, heldTurn()), newCardRig(t, false)
	a.start()
	other, err := a.st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Other", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	b.eng, b.st, b.th = a.eng, a.st, other
	for i := range 40 {
		cards := []protocol.RuntimeRequest{a.card(protocol.RequestKindPermission, false), b.card(protocol.RequestKindPermission, false)}
		var counted [2]bool
		var wg sync.WaitGroup
		for j, card := range cards {
			wg.Go(func() {
				_, ok, err := a.eng.AnswerRequest(ctx, fmt.Sprint("same", i), protocol.RequestResolveParams{ID: card.ID, Resolution: protocol.RuntimeRequestResolution{Decision: "allow"}})
				counted[j] = ok && err == nil
			})
		}
		wg.Wait()
		for j, card := range cards {
			now, err := a.st.GetRuntimeRequest(ctx, card.ID)
			if err != nil || counted[j] != (now.Status == protocol.RequestStatusResolved) || counted[0] == counted[1] {
				t.Fatalf("round %d: counted %v, card %d is %s (%v)", i, counted, j, now.Status, err)
			}
		}
	}
}

// What is stored of an answer to any other card is what the client sent.
func TestCardAnswer_ValuesOnlyForCredentials(t *testing.T) {
	r := newCardRig(t, true, provider.MockTurnScript{WaitUntilStopped: true})
	r.start()
	for _, kind := range []protocol.RuntimeRequestKind{protocol.RequestKindPermission, protocol.RequestKindClarify} {
		card := r.card(kind, false)
		_, answered, err := r.eng.AnswerRequest(context.Background(), "", protocol.RequestResolveParams{ID: card.ID, Resolution: protocol.RuntimeRequestResolution{
			Decision: "allow", EnvValues: map[string]string{"API_KEY": "s3cret-value"},
		}})
		if answered || !errors.Is(err, store.ErrInvalidInput) || strings.Contains(err.Error(), "s3cret-value") {
			t.Errorf("%s: answered %v (%v)", kind, answered, err)
		}
		now, err := r.st.GetRuntimeRequest(context.Background(), card.ID)
		if err != nil || now.Status != protocol.RequestStatusPending || now.Resolution != nil {
			t.Errorf("%s: card = %+v (%v)", kind, now, err)
		}
	}
}

// A message of the thread and an answer have the same command ID. The answer's
// credentials are saved only if it is the one that counts.
func TestCardAnswer_SameCommandAsAMessage(t *testing.T) {
	ctx := context.Background()
	r := newCardRig(t, true, provider.MockTurnScript{WaitUntilStopped: true})
	r.start()
	var won [2]int
	for i := range 40 {
		card := r.card(protocol.RequestKindEnvRequest, false)
		id, value := fmt.Sprint("same", i), fmt.Sprint("s3cret-", i)
		var answered bool
		var wg sync.WaitGroup
		wg.Go(func() {
			_, _ = r.eng.SendMessage(ctx, id, protocol.MessageSendParams{ThreadID: r.th.ID, Text: "hello"})
		})
		wg.Go(func() {
			_, ok, err := r.eng.AnswerRequest(ctx, id, protocol.RequestResolveParams{ID: card.ID, Resolution: protocol.RuntimeRequestResolution{
				Decision: "submit", EnvValues: map[string]string{"API_KEY": value},
			}})
			answered = ok && err == nil
		})
		wg.Wait()
		if saved := r.eng.vault.Values(r.th.ID)["API_KEY"] == value; saved != answered {
			t.Fatalf("round %d: answered %v, saved %v", i, answered, saved)
		}
		if answered {
			won[1]++
		} else {
			won[0]++
		}
	}
	t.Logf("the message won %d times, the answer %d", won[0], won[1])
}
