package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/secrets"
	"glitched-nova/internal/protocol"
)

const hiddenText = "made_up_answer_5128"

func asksSecret() provider.MockTurnScript {
	return provider.MockTurnScript{
		Requests: []provider.MockRequestScript{{
			ID: "ask", Kind: protocol.RequestKindClarify, Title: "Sign in", ToolName: "requestUserInput",
			Questions: []protocol.ClarifyQuestion{{ID: "who", Prompt: "Which user?", AllowOther: true}, {ID: "pass", Prompt: "Which password?", AllowOther: true, Secret: true}},
		}},
		TextChunks: []string{"I got made_up_", "answer_5128, thanks"}, // An agent may repeat it.
	}
}

// secretAnswer has the secret wherever a client can put text.
var secretAnswer = protocol.RuntimeRequestResolution{Decision: "confirm", Note: "It is " + hiddenText, RulePattern: hiddenText, SavedKeys: []string{hiddenText},
	Answers: map[string][]string{"who": {"ada"}, "pass": {hiddenText}, "x " + hiddenText: {hiddenText}}}

func TestSecretAnswerGoesToTheAgentOnly(t *testing.T) {
	ctx := t.Context()
	eng, st, mock := newMockEngine(t, asksSecret())
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	sub := eng.Hub().Subscribe(EventFilter{})
	defer sub.Close()
	req := openPlan(t, eng, st, th.ID)
	if !req.AsksSecret() {
		t.Fatalf("the mark is lost: %+v", req.Questions)
	}
	resolved, answered, err := eng.AnswerRequest(ctx, "cmd", protocol.RequestResolveParams{ID: req.ID, Resolution: secretAnswer})
	if err != nil || !answered {
		t.Fatalf("answered %v, %v", answered, err)
	}
	waitUntil(t, 5*time.Second, func() bool { return !eng.HasActiveRun(th.ID) }, "the turn didn't end")

	got := mock.Sessions()[0].RecordedResolutions()
	if raw, _ := json.Marshal(got); len(got) != 1 || !strings.Contains(string(raw), `"pass":["`+hiddenText+`"]`) {
		t.Errorf("the agent got %d answers", len(got))
	}
	items, asked := answersIn(t, st, th.ID)
	if len(asked) != 1 || len(asked[0].Asked) != 2 || asked[0].Asked[0].Answers[0] != "ada" || asked[0].Asked[1].Answers[0] != protocol.AnswerHidden {
		t.Errorf("the chat has %+v", asked)
	}
	stored, _ := st.GetRuntimeRequest(ctx, req.ID)
	if a := stored.Resolution.Answers; len(a) != 2 || a["who"][0] != "ada" || a["pass"][0] != protocol.AnswerHidden {
		t.Errorf("the request keeps %+v", a)
	}
	events := 0
	seen := []any{resolved, stored, items}
	for {
		select {
		case ev := <-sub.Events():
			seen, events = append(seen, ev), events+1
			continue
		case <-time.After(100 * time.Millisecond):
		}
		break
	}
	if raw, err := json.Marshal(seen); err != nil || events < 5 || bytes.Contains(raw, []byte(hiddenText)) {
		t.Errorf("%d events, %v; the text is in them: %v", events, err, bytes.Contains(raw, []byte(hiddenText)))
	}
	if err := eng.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	dir := st.DataDir()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	files := 0
	if err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		files++
		raw, err := os.ReadFile(path)
		if bytes.Contains(raw, []byte(hiddenText)) {
			t.Errorf("%s has the text", path)
		}
		return err
	}); err != nil || files == 0 {
		t.Fatalf("%d files, %v", files, err)
	}
}

// Only the call that asked can take the answer. Without it the question closes,
// instead of the answer going out as a message, which is stored.
func TestSecretAnswerWithoutItsCallIsNotUsed(t *testing.T) {
	ctx := t.Context()
	r := newCardRig(t, true, heldTurn())
	for name, late := range map[string]bool{"open": false, "closed by a restart": true} {
		req, err := r.eng.CreateRuntimeRequest(ctx, protocol.RequestCreateParams{ThreadID: r.th.ID, Kind: protocol.RequestKindClarify, Questions: asksSecret().Requests[0].Questions})
		if err != nil {
			t.Fatal(err)
		}
		if late {
			if _, err := r.eng.RecoverOnBoot(ctx); err != nil {
				t.Fatal(err)
			}
		}
		got, answered, err := r.eng.AnswerRequest(ctx, "", protocol.RequestResolveParams{ID: req.ID, Resolution: secretAnswer})
		if err != nil || answered || got.Status != protocol.RequestStatusDismissed {
			t.Errorf("%s: answered %v, %s, %v", name, answered, got.Status, err)
		}
	}
	msgs, err := r.st.ListMessages(ctx, protocol.MessageListParams{ThreadID: r.th.ID})
	if err != nil || len(msgs.Messages) != 0 {
		t.Errorf("messages %+v, %v", msgs.Messages, err)
	}
}

// The agent takes its question back just as the answer comes.
func TestSecretAnswerToAQuestionTakenBackIsNotUsed(t *testing.T) {
	ctx := t.Context()
	eng, st, mock := newMockEngine(t, asksSecret())
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	req := openPlan(t, eng, st, th.ID)
	as := eng.liveSession(th.ID)
	as.mu.Lock()
	as.requestNames[req.ID] = "taken back"
	as.mu.Unlock()
	for range 2 { // The hub may ask again.
		got, answered, err := eng.AnswerRequest(ctx, "cmd", protocol.RequestResolveParams{ID: req.ID, Resolution: secretAnswer})
		if err != nil || answered || got.Status != protocol.RequestStatusDismissed {
			t.Errorf("answered %v, %s, %v", answered, got.Status, err)
		}
	}
	if _, asked := answersIn(t, st, th.ID); len(asked) != 1 || !asked[0].Dismissed {
		t.Errorf("the chat has %+v", asked)
	}
	if n := len(mock.Sessions()[0].RecordedResolutions()); n != 0 {
		t.Errorf("the agent got %d answers", n)
	}
	if th, _ := st.GetThread(ctx, th.ID); th.NeedsAttention || th.Status != protocol.ThreadStatusWorking {
		t.Errorf("the thread is %s, needs attention %v", th.Status, th.NeedsAttention)
	}
}

func TestSecretsInTouchedPathsAreHidden(t *testing.T) {
	paths := []string{"notes/" + hiddenText + ".txt"}
	ev := redactAgentEvent(provider.AgentEvent{ToolCallUpdate: &provider.ToolCallUpdateEvent{TouchedPaths: paths}}, map[string]string{"KEY": hiddenText})
	if got := ev.ToolCallUpdate.TouchedPaths[0]; strings.Contains(got, hiddenText) || !strings.Contains(paths[0], hiddenText) {
		t.Errorf("shown %q, the agent's own %q", got, paths[0])
	}
}

// The agent has a secret answer before it is stored, so its turn can end first.
func TestTurnThatEndsBeforeItsSecretAnswerIsStored(t *testing.T) {
	ctx := t.Context()
	eng, st, _ := newMockEngine(t, asksSecret())
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	req := openPlan(t, eng, st, th.ID)
	if !eng.deliverRequestResolution(ctx, th.ID, req.ID, secretAnswer) {
		t.Fatal("the agent didn't get it")
	}
	waitUntil(t, 5*time.Second, func() bool {
		th, _ = st.GetThread(ctx, th.ID)
		return th.ActiveRunID == "" && !eng.HasActiveRun(th.ID)
	}, "the turn didn't end")
	if th.NeedsAttention || th.Status != protocol.ThreadStatusIdle {
		t.Errorf("the thread is %s, needs attention %v", th.Status, th.NeedsAttention)
	}
}

func TestSecretAnswerIsHiddenWithAndWithoutItsSpaces(t *testing.T) {
	eng, _, _ := newMockEngine(t)
	req := protocol.RuntimeRequest{ThreadID: "t", Questions: asksSecret().Requests[0].Questions}
	eng.hideAnswers(req, protocol.RuntimeRequestResolution{Answers: map[string][]string{"pass": {" short1 "}}})
	eng.hideAnswers(req, protocol.RuntimeRequestResolution{Answers: map[string][]string{"pass": {hiddenText + " "}}})
	for _, said := range []string{"it is short1 !", "it is " + hiddenText + "."} {
		if got := secrets.Redact(said, eng.redactValues("t")); strings.Contains(got, "short1") || strings.Contains(got, hiddenText) {
			t.Errorf("shown %q", got)
		}
	}
}
