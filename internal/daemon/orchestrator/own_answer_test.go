package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// killedSession keeps what the disk has when the daemon is killed as it gives an
// answer to the agent.
type killedSession struct {
	provider.Session
	kill func()
	took bool // The agent has the answer by then.
}

func (s killedSession) RespondRequest(ctx context.Context, id string, res map[string]any) error {
	if !s.took {
		s.kill()
	}
	err := s.Session.RespondRequest(ctx, id, res)
	if s.took {
		s.kill()
	}
	return err
}

type killedAdapter struct {
	*provider.MockAdapter
	kill func()
	took bool
}

func (a killedAdapter) StartSession(ctx context.Context, req provider.SessionRequest, ctrl *provider.TurnControl) (provider.Session, error) {
	s, err := a.MockAdapter.StartSession(ctx, req, ctrl)
	return killedSession{s, a.kill, a.took}, err
}

// A question of the agent's own process is answered there, and the daemon is
// killed before the agent shows that it has the answer.
func TestAnswerToTheAgentsOwnQuestionSurvivesAKill(t *testing.T) {
	question := provider.MockRequestScript{ID: "ask", Kind: protocol.RequestKindClarify, Title: "Approve the plan", ToolName: "AskUserQuestion",
		Questions: []protocol.ClarifyQuestion{{ID: "q-1", Prompt: "Approve?", Options: []protocol.ClarifyOption{{ID: "approve", Label: "Approve it"}}}}}
	permission := provider.MockRequestScript{ID: "ask", Kind: protocol.RequestKindPermission, Title: "Bash", Command: "make deploy"}
	confirm := protocol.RuntimeRequestResolution{Decision: "confirm", Answers: map[string][]string{"q-1": {"approve"}}}
	for _, tc := range []struct {
		name   string
		ask    provider.MockRequestScript
		answer protocol.RuntimeRequestResolution
		took   bool
		want   string // In the turn after the restart, which goes on with the work anyway.
	}{
		{"question", question, confirm, false, cardAnswer},
		{"question, but the agent took it", question, confirm, true, cardAnswer},
		{"dismissed question", question, protocol.RuntimeRequestResolution{Decision: "dismiss"}, false, "dismissed your card"},
		{"allowed", permission, protocol.RuntimeRequestResolution{Decision: "allow"}, false, "has allowed that request"},
		{"denied", permission, protocol.RuntimeRequestResolution{Decision: "deny"}, false, "has denied that request"},
		{"secret question", asksSecret().Requests[0], secretAnswer, false, protocol.ContinuePrompt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			r := newCardRig(t, false, provider.MockTurnScript{Requests: []provider.MockRequestScript{tc.ask}, WaitUntilStopped: true})
			dir := t.TempDir()
			var once sync.Once
			r.eng.registry = provider.NewRegistry(killedAdapter{r.mock, func() {
				once.Do(func() { copyStore(t, r.st, dir) })
			}, tc.took})
			card := openPlan(t, r.eng, r.st, r.th.ID)
			r.resolve(card.ID, tc.answer)
			if err := r.eng.Shutdown(ctx); err != nil {
				t.Fatal(err)
			}

			st, err := store.Open(ctx, store.Options{DataDir: dir, JournalFlushInterval: 10 * time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = st.Close() })
			r.st, r.mock = st, provider.NewMockAdapter()
			r.eng = newCardEngine(t, st, r.mock)
			if _, err := r.eng.RecoverOnBoot(ctx); err != nil {
				t.Fatal(err)
			}
			r.eng.StartEffectWorkers(ctx)
			if turns := r.waitTurns(1); !strings.Contains(turns[0], tc.want) {
				t.Errorf("the turn after the restart has %q", turns[0])
			}
			r.waitIdle()
			if turns, _ := r.received(); len(turns) != 1 || tc.name == "secret question" && turns[0] != tc.want {
				t.Errorf("turns after the restart: %q", turns)
			}
			got, err := st.GetRuntimeRequest(ctx, card.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !got.AsksSecret() {
				r.waitState(card.ID, store.AnswerDelivered)
			} else if got.Status != protocol.RequestStatusDismissed {
				t.Errorf("the card is %s", got.Status)
			}
		})
	}
}

func copyStore(t *testing.T, st *store.Store, dir string) {
	t.Helper()
	if err := st.WithWriteLock(context.Background(), func(*sqlite.DB) error {
		for _, name := range []string{"nova.sqlite", "nova.sqlite-wal"} {
			raw, err := os.ReadFile(filepath.Join(st.DataDir(), name))
			if err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Error(err)
	}
}

// The agent takes its question back just as the answer comes: it gets it as a
// message then.
func TestAnswerThatTheAgentsProcessDidntTakeIsOwed(t *testing.T) {
	question := provider.MockRequestScript{ID: "ask", Kind: protocol.RequestKindClarify, Title: "Approve the plan", ToolName: "AskUserQuestion",
		Questions: []protocol.ClarifyQuestion{{ID: "q-1", Prompt: "Approve?", Options: []protocol.ClarifyOption{{ID: "approve", Label: "Approve it"}}}}}
	for name, says := range map[string][]string{"taken": {"Going on."}, "taken without a word": nil, "taken back": nil} {
		t.Run(name, func(t *testing.T) {
			takenBack := name == "taken back"
			r := newCardRig(t, true, provider.MockTurnScript{Requests: []provider.MockRequestScript{question}, TextChunks: says})
			card := openPlan(t, r.eng, r.st, r.th.ID)
			if takenBack {
				as := r.eng.liveSession(r.th.ID)
				as.mu.Lock()
				as.requestNames[card.ID] = "taken back"
				as.mu.Unlock()
			}
			r.answer(card.ID)
			if takenBack {
				waitUntil(t, 5*time.Second, func() bool { _, steers := r.received(); return len(steers) == 1 }, "the answer didn't come as a message")
				r.wantOnce(cardAnswer, 1)
				return
			}
			r.waitState(card.ID, store.AnswerDelivered)
			r.waitIdle()
			if turns, steers := r.received(); len(turns) != 1 || len(steers) != 0 {
				t.Errorf("the agent got it again: %q, %q", turns, steers)
			}
		})
	}
}

// What the agent said before its process got the answer doesn't confirm it.
func TestEarlierOutputDoesntConfirmTheAgentsOwnAnswer(t *testing.T) {
	r := newCardRig(t, false, provider.MockTurnScript{Requests: []provider.MockRequestScript{{ID: "ask", Kind: protocol.RequestKindClarify, Title: "Approve the plan"}}, WaitUntilStopped: true})
	var state store.AnswerState
	var card protocol.RuntimeRequest
	r.eng.registry = provider.NewRegistry(killedAdapter{r.mock, func() {
		as := r.eng.liveSession(r.th.ID)
		r.eng.awaitRunConfirmation(r.th.ID, card.RunID) // For an answer before this one.
		r.eng.handleProviderEvent(t.Context(), as, provider.AgentEvent{Kind: provider.EventReasoningDelta, ReasoningDelta: &provider.ReasoningDeltaEvent{Delta: "Hm."}})
		state, _ = r.st.RequestAnswerState(t.Context(), card.ID)
	}, false})
	card = openPlan(t, r.eng, r.st, r.th.ID)
	r.answer(card.ID)
	if state != store.AnswerSent {
		t.Errorf("the answer was %q before the process got it", state)
	}
	// Nor does a confirmation of the run's other answers that comes late.
	r.eng.settleAnswer(t.Context(), card.RunID, store.AnswerDelivered)
	if got, _ := r.st.RequestAnswerState(t.Context(), card.ID); got != store.AnswerSent {
		t.Errorf("the answer is %q before the agent said anything", got)
	}
}

// The turn ends just after the process took the answer, before that is noted.
func TestTurnThatEndsAsItsProcessTakesTheAnswer(t *testing.T) {
	for outcome, want := range map[string]store.AnswerState{"settled": store.AnswerDelivered, "error": store.AnswerSent} {
		t.Run(outcome, func(t *testing.T) {
			r := newCardRig(t, false, provider.MockTurnScript{Outcome: outcome, Requests: []provider.MockRequestScript{{ID: "ask", Kind: protocol.RequestKindClarify, Title: "Approve the plan"}}})
			r.eng.registry = provider.NewRegistry(killedAdapter{r.mock, r.waitIdle, true})
			card := openPlan(t, r.eng, r.st, r.th.ID)
			r.answer(card.ID)
			if got, err := r.st.RequestAnswerState(t.Context(), card.ID); err != nil || got != want {
				t.Fatalf("the answer is %q, want %q, %v", got, want, err)
			}
			if _, err := r.eng.SendMessage(t.Context(), "", protocol.MessageSendParams{ThreadID: r.th.ID, Text: "next"}); err != nil {
				t.Fatal(err)
			}
			if turns := r.waitTurns(2); strings.Contains(turns[1], "Decision for") != (want == store.AnswerSent) {
				t.Errorf("the next turn has %q", turns[1])
			}
		})
	}
}

// The agent takes a question back, and its card is about to close as open when the
// answer comes.
func TestQuestionTakenBackKeepsAnAnswerThatWasFirst(t *testing.T) {
	r := newCardRig(t, false, provider.MockTurnScript{Requests: []provider.MockRequestScript{{ID: "ask", Kind: protocol.RequestKindClarify, Title: "Approve the plan"}}})
	card := openPlan(t, r.eng, r.st, r.th.ID)
	as := r.eng.liveSession(r.th.ID)
	as.mu.Lock()
	as.requestNames[card.ID] = "taken back"
	as.mu.Unlock()
	r.answer(card.ID)
	if err := r.eng.closeUnanswered(t.Context(), card); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("closing it: %v", err)
	}
	if got, err := r.st.GetRuntimeRequest(t.Context(), card.ID); err != nil || got.Status != protocol.RequestStatusResolved {
		t.Errorf("the card is %s, %v", got.Status, err)
	}
	r.waitState(card.ID, store.AnswerOwed)
}

// Its card can't be closed, so it still looks answered.
func TestRepeatOfASecretAnswerThatWasntTaken(t *testing.T) {
	r := newCardRig(t, false, asksSecret())
	card := openPlan(t, r.eng, r.st, r.th.ID)
	as := r.eng.liveSession(r.th.ID)
	as.mu.Lock()
	as.requestNames[card.ID] = "taken back"
	as.mu.Unlock()
	if _, err := r.st.WriteTx(t.Context(), []sqlite.Statement{{SQL: `CREATE TRIGGER no_room BEFORE UPDATE ON runtime_requests WHEN NEW.status = 'dismissed' BEGIN SELECT RAISE(ABORT, 'database or disk is full'); END`}}); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		if _, answered, err := r.eng.AnswerRequest(t.Context(), "cmd", protocol.RequestResolveParams{ID: card.ID, Resolution: secretAnswer}); err != nil || answered {
			t.Errorf("try %d: answered %v, %v", i+1, answered, err)
		}
	}
	if _, err := r.eng.RecoverOnBoot(t.Context()); err != nil { // It can't close it either.
		t.Fatal(err)
	}
	if _, answered, err := r.eng.AnswerRequest(t.Context(), "cmd", protocol.RequestResolveParams{ID: card.ID, Resolution: secretAnswer}); err != nil || answered {
		t.Errorf("after a restart: answered %v, %v", answered, err)
	}
	if owed, err := r.st.ThreadsOwedAnswers(t.Context()); err != nil || len(owed) != 0 {
		t.Errorf("owed to %v, %v", owed, err)
	}
}
