package orchestrator

import (
	"context"
	"reflect"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

func answersIn(t *testing.T, st *store.Store, threadID string) (items []protocol.TurnItem, asked []protocol.AskedCall) {
	t.Helper()
	all, err := st.ListTurnItems(context.Background(), threadID, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range all {
		if c, ok := it.AskedCall(); ok {
			items, asked = append(items, it), append(asked, c)
		}
	}
	return items, asked
}

var colorQuestions = []protocol.ClarifyQuestion{
	{ID: "q1", Prompt: "Which color?", Options: []protocol.ClarifyOption{{ID: "o1", Label: "Red"}, {ID: "o2", Label: "Blue"}}},
	{ID: "q2", Prompt: "Which name?", AllowOther: true},
}

// The answer to a question of the agent's own process can be read in the chat,
// in the user's words, whether or not the chat has a call that asked it.
func TestAnswerToAnAgentsQuestionShowsInTheChat(t *testing.T) {
	confirm := protocol.RuntimeRequestResolution{Decision: "confirm", Answers: map[string][]string{"q1": {"o2"}, "q2": {"Sky"}}}
	answered := protocol.AskedCall{Asked: []protocol.AskedQuestion{{Question: "Which color?", Answers: []string{"Blue"}}, {Question: "Which name?", Answers: []string{"Sky"}}}}
	for name, c := range map[string]struct {
		tool   string
		answer protocol.RuntimeRequestResolution
		want   protocol.AskedCall
	}{
		"claude":    {protocol.ToolAskUser, confirm, answered},
		"codex":     {"requestUserInput", confirm, answered},
		"closed":    {"requestUserInput", protocol.RuntimeRequestResolution{}, protocol.AskedCall{Dismissed: true, Asked: []protocol.AskedQuestion{{Question: "Which color?"}, {Question: "Which name?"}}}},
		"dismissed": {protocol.ToolAskUser, protocol.RuntimeRequestResolution{Decision: "dismiss"}, protocol.AskedCall{Dismissed: true, Asked: []protocol.AskedQuestion{{Question: "Which color?"}, {Question: "Which name?"}}}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			eng, st, _ := newMockEngine(t, provider.MockTurnScript{Requests: []provider.MockRequestScript{{
				ID: "ask", ToolCallID: "call-ask", Kind: protocol.RequestKindClarify, Title: "Look", ToolName: c.tool, Questions: colorQuestions,
			}}, TextChunks: []string{"done"}})
			th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
			if err != nil {
				t.Fatal(err)
			}
			req := openPlan(t, eng, st, th.ID)
			if _, asked := answersIn(t, st, th.ID); len(asked) != 0 {
				t.Errorf("before the answer the chat has %+v", asked)
			}
			call := protocol.TurnItem{}
			if c.tool == protocol.ToolAskUser {
				as := eng.liveSession(th.ID)
				eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventToolCallUpdate, ToolCallUpdate: &provider.ToolCallUpdateEvent{
					ItemID: "call-ask", ToolCallID: "call-ask", Kind: protocol.TurnItemToolCall, Phase: protocol.TurnPhaseRunning, ToolName: c.tool,
				}})
				call.ID = "call-ask"
			}
			if c.answer.Decision == "" {
				if _, err := eng.DismissRequest(ctx, "", req.ID); err != nil {
					t.Fatal(err)
				}
			} else if _, _, err := eng.AnswerRequest(ctx, "", protocol.RequestResolveParams{ID: req.ID, Resolution: c.answer}); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 5*time.Second, func() bool { return !eng.HasActiveRun(th.ID) }, "the turn didn't end")
			items, asked := answersIn(t, st, th.ID)
			if len(asked) != 1 || !reflect.DeepEqual(asked[0], c.want) {
				t.Fatalf("the chat has %+v, want %+v", asked, c.want)
			}
			if call.ID != "" && items[0].ID != call.ID {
				t.Errorf("it is in %q, not in the call that asked", items[0].ID)
			}
			if call.ID == "" && (items[0].Phase != protocol.TurnPhaseDone || items[0].MessageID != "") {
				t.Errorf("it is %s, with message %q", items[0].Phase, items[0].MessageID)
			}
		})
	}
}

// What a tool call collects shows too: no message of the user has it.
func TestCollectedAnswerShowsInTheChat(t *testing.T) {
	turn := heldTurn()
	turn.TextChunks = []string{"thanks"}
	r := newCardRig(t, true, turn)
	r.eng.answerCollectGrace = time.Hour
	r.start()
	r.waitHeld()
	card := r.card(protocol.RequestKindClarify, true)
	r.answer(card.ID)
	if _, asked := answersIn(t, r.st, r.th.ID); len(asked) != 0 {
		t.Errorf("not collected yet, but the chat has %+v", asked)
	}
	if res, err := r.eng.CollectRequest(t.Context(), protocol.RequestCollectParams{ID: card.ID}); err != nil || !res.Collected {
		t.Fatalf("collect: %+v, %v", res, err)
	}
	want := protocol.AskedCall{Asked: []protocol.AskedQuestion{{Question: "Approve?", Answers: []string{"Approve it"}}}}
	if _, asked := answersIn(t, r.st, r.th.ID); len(asked) != 1 || !reflect.DeepEqual(asked[0], want) {
		t.Errorf("the chat has %+v, want %+v", asked, want)
	}
	if got := r.eng.liveSession(r.th.ID); got == nil || got.unconfirmedAnswers == "" {
		t.Error("the card counts as proof that the agent has the answer")
	}
	r.release()
	r.waitState(card.ID, store.AnswerDelivered)
}

// A question that comes without an ID gets one, for its answer to name.
func TestQuestionsGetIDs(t *testing.T) {
	r := newCardRig(t, true, heldTurn())
	req, err := r.eng.CreateRuntimeRequest(t.Context(), protocol.RequestCreateParams{ThreadID: r.th.ID, Kind: protocol.RequestKindClarify, Questions: []protocol.ClarifyQuestion{{Prompt: "One?"}, {ID: "two", Prompt: "Two?"}}})
	if err != nil || len(req.Questions) != 2 || req.Questions[0].ID != "q-0" || req.Questions[1].ID != "two" {
		t.Errorf("%+v, %v", req.Questions, err)
	}
}
