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
	"glitched-nova/internal/daemon/store"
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
	const code = "904177231186" // An agent may repeat it as a number.
	answer := secretAnswer
	answer.Answers = map[string][]string{"who": {"ada"}, "pass": {hiddenText, code}, "x " + hiddenText: {hiddenText}}
	turn := asksSecret()
	turn.Requests = append(turn.Requests, provider.MockRequestScript{ID: "hold", Kind: protocol.RequestKindPermission, Title: "Go on?", ToolName: "Bash"})
	eng, st, mock := newMockEngine(t, turn)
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
	resolved, answered, err := eng.AnswerRequest(ctx, "cmd", protocol.RequestResolveParams{ID: req.ID, Resolution: answer})
	if err != nil || !answered {
		t.Fatalf("answered %v, %v", answered, err)
	}

	// The agent repeats it in a call, whose arguments come in parts that cut it.
	var hold protocol.RuntimeRequest
	waitUntil(t, 5*time.Second, func() bool {
		open, _ := st.ListRuntimeRequests(ctx, protocol.RequestListParams{ThreadID: th.ID, Status: protocol.RequestStatusPending})
		if len(open) == 1 {
			hold = open[0]
		}
		return len(open) == 1
	}, "the turn didn't go on")
	arguments := func(said string) string {
		return `{"command":"login ` + said + `","n":` + code + `,"nested":"{\"p\":\"` + said + `\"}"}`
	}
	call := func(id string, phase protocol.TurnItemPhase, input, said string) string {
		t.Helper()
		ev := provider.AgentEvent{Kind: provider.EventToolCallUpdate, ToolCallUpdate: &provider.ToolCallUpdateEvent{
			ItemID: id, ToolCallID: id, Kind: protocol.TurnItemToolCall, Phase: phase, ToolName: "Login", InputJSON: input, InputSummary: input,
		}}
		if said != "" { // Agents of ACP tell the call as far as it is, with all that belongs to it.
			ev.Raw = json.RawMessage(`{"update":` + input + `}`)
			ev.ToolCallUpdate.Title, ev.ToolCallUpdate.ToolName, ev.ToolCallUpdate.TouchedPaths = "login "+said, "login "+said, []string{"/n/" + said}
		}
		eng.handleProviderEvent(ctx, eng.liveSession(th.ID), ev)
		kept, err := st.ToolInput(ctx, th.ID, id)
		if err != nil || phase == protocol.TurnPhaseForming && kept != "" {
			t.Fatalf("%s: a part of the call keeps %q, %v", id, kept, err)
		}
		return kept
	}
	whole := arguments(hiddenText)
	for n := 1; n <= len(whole); n++ {
		call("claude", protocol.TurnPhaseForming, whole[:n], "")
	}
	for n := len("made_up"); n <= len(hiddenText); n++ {
		call("acp", protocol.TurnPhaseForming, arguments(hiddenText[:n]), hiddenText[:n])
	}
	for id, said := range map[string]string{"claude": "", "acp": hiddenText} {
		for _, phase := range []protocol.TurnItemPhase{protocol.TurnPhaseRunning, protocol.TurnPhaseDone} {
			if kept := call(id, phase, whole, said); strings.Contains(kept, "made_up") || strings.Contains(kept, code) || strings.Count(kept, "[hidden answer") != 3 {
				t.Errorf("%s: the call keeps %q", id, kept)
			}
		}
	}
	if _, _, err := eng.AnswerRequest(ctx, "", protocol.RequestResolveParams{ID: hold.ID, Resolution: protocol.RuntimeRequestResolution{Decision: "allow"}}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, func() bool { return !eng.HasActiveRun(th.ID) }, "the turn didn't end")

	got := mock.Sessions()[0].RecordedResolutions()
	if raw, _ := json.Marshal(got); len(got) != 2 || !strings.Contains(string(raw), `"pass":["`+hiddenText+`","`+code+`"]`) {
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
	hasPart := func(raw []byte) bool {
		return bytes.Contains(raw, []byte("made_up")) || bytes.Contains(raw, []byte(code))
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
	// The start of it is enough to look for: the parts of the call end there.
	if raw, err := json.Marshal(seen); err != nil || events < 5 || hasPart(raw) {
		t.Errorf("%d events, %v; the text is in them: %v", events, err, hasPart(raw))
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
		if hasPart(raw) {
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
	for name, late := range map[string]bool{"open": false, "closed by a restart": true} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			r := newCardRig(t, true, heldTurn())
			req, err := r.eng.CreateRuntimeRequest(ctx, protocol.RequestCreateParams{ThreadID: r.th.ID, Kind: protocol.RequestKindClarify, Questions: asksSecret().Requests[0].Questions})
			if err != nil {
				t.Fatal(err)
			}
			if late {
				r.restart()
				if card, err := r.st.GetRuntimeRequest(ctx, req.ID); err != nil || card.Status != protocol.RequestStatusDismissed {
					t.Fatalf("after recovery the question is %s, %v", card.Status, err)
				}
			}
			got, answered, err := r.eng.AnswerRequest(ctx, "", protocol.RequestResolveParams{ID: req.ID, Resolution: secretAnswer})
			if err != nil || answered || got.Status != protocol.RequestStatusDismissed {
				t.Errorf("answered %v, %s, %v", answered, got.Status, err)
			}
			if state, err := r.st.RequestAnswerState(ctx, req.ID); err != nil || state != store.AnswerNone {
				t.Errorf("answer state %q, %v", state, err)
			}
			msgs, err := r.st.ListMessages(ctx, protocol.MessageListParams{ThreadID: r.th.ID})
			if err != nil || len(msgs.Messages) != 0 || len(msgs.Queue) != 0 {
				t.Errorf("%d messages and %d queued, %v", len(msgs.Messages), len(msgs.Queue), err)
			}
		})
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

// What is typed stays out of the arguments, whatever else is hidden.
func TestHiddenToolNameStillDecides(t *testing.T) {
	vals := map[string]string{"KEY": "browser_type"}
	ev := filterToolInput(redactAgentEvent(provider.AgentEvent{ToolCallUpdate: &provider.ToolCallUpdateEvent{
		ToolName: "mcp__nova-browser__browser_type", Phase: protocol.TurnPhaseRunning, InputJSON: `{"text":"typed"}`, InputSummary: "typed",
	}}, vals), vals)
	if tc := ev.ToolCallUpdate; tc.InputJSON != "" || tc.InputSummary != "" || strings.Contains(tc.ToolName, "browser_type") {
		t.Errorf("%+v", tc)
	}
}

// The apps show a text that is the output and the error once. Two that only begin
// alike have to stay different, with the reason at the end of the error.
func TestCutErrorStaysApartFromTheOutput(t *testing.T) {
	long := strings.Repeat("a line of the log\n", 100)
	for name, tc := range map[string]struct {
		output, failed string
		same           bool
	}{
		"same":  {long + "boom", long + "boom", true},
		"alike": {long + "OK", long + "boom", false},
		"short": {"OK", "boom", false},
	} {
		tu := filterToolInput(provider.AgentEvent{ToolCallUpdate: &provider.ToolCallUpdateEvent{ToolName: "Bash", OutputPreview: tc.output, Error: tc.failed}}, nil).ToolCallUpdate
		if (tu.Error == tu.OutputPreview) != tc.same || !tc.same && !strings.HasSuffix(tu.Error, "boom") || len(tu.Error) > maxAdapterText {
			t.Errorf("%s: output %q, error %q", name, tu.OutputPreview, tu.Error)
		}
	}
}

// An agent of ACP may end a call, or go on with it, without all of what it told
// while the call was coming in. Its adapter then repeats what there was.
func TestCallThatStaysIncompleteKeepsNoPartOfASecret(t *testing.T) {
	ctx, st, eng, th := startInterleaveThread(t, provider.MockTurnScript{WaitUntilStopped: true}, func(eng *Engine, th protocol.Thread) {
		if err := eng.Vault().Put(th.ID, map[string]string{"KEY": hiddenText, "WITHIN": hiddenText[4:12]}); err != nil {
			t.Fatal(err)
		}
	})
	waitUntil(t, 5*time.Second, func() bool { return eng.hasActiveRun(th.ID) }, "the turn didn't start")
	sub := eng.Hub().Subscribe(EventFilter{})
	defer sub.Close()
	const part, whole = `{"command":"login made_up_an","n":1}`, `{"command":"ls","n":1}`
	for name, tc := range map[string]struct {
		title, input, paths string
		kept                string
	}{
		"cut":          {"login made_up_an", part, "/n/made_up_an", ""},
		"cut path":     {"login", whole, "/n/made_up_an", ""},
		"cut title":    {"login made_up_an", whole, "/n/x", whole},
		"all of it":    {"login", whole, "/n/x", whole},
		"twice":        {"login", `{"command":"ls","p":"made_up_an","p":"x"}`, "/n/x", ""},
		"other secret": {"login made_up_answ", `{"command":"ls","p":"made_up_answ"}`, "/n/made_up_answ", ""},
		"with a mark":  {"login made_up_answ...", `{"command":"ls"}`, "/n/x", `{"command":"ls"}`},
		"marked input": {"login", `{"command":"login made_up_an..."}`, "/n/x", ""},
		"marked path":  {"login", whole, "/n/made_up_an…", ""},
		"JSON in text": {"login", `"{\"command\":\"made_up_an"`, "/n/x", ""},
	} {
		for _, end := range []protocol.TurnItemPhase{protocol.TurnPhaseRunning, protocol.TurnPhaseDone, protocol.TurnPhaseFailed} {
			id := name + " " + string(end)
			for _, phase := range []protocol.TurnItemPhase{protocol.TurnPhaseForming, end} {
				eng.handleProviderEvent(ctx, eng.liveSession(th.ID), provider.AgentEvent{Kind: provider.EventToolCallUpdate, Raw: json.RawMessage(`{"update":{"title":"` + tc.title + `"}}`), ToolCallUpdate: &provider.ToolCallUpdateEvent{
					ItemID: id, ToolCallID: id, Kind: protocol.TurnItemToolCall, Phase: phase, Formed: true,
					Title: tc.title, ToolName: tc.title, InputJSON: tc.input, InputSummary: tc.input, TouchedPaths: []string{tc.paths},
				}})
			}
			if kept, err := st.ToolInput(ctx, th.ID, id); err != nil || kept != tc.kept {
				t.Errorf("%s: the call keeps %q, %v", id, kept, err)
			}
		}
	}
	items, err := st.ListTurnItems(ctx, th.ID, "")
	if err != nil || len(items) < 30 {
		t.Fatalf("%d items, %v", len(items), err)
	}
	seen := []any{items}
	for {
		select {
		case ev := <-sub.Events():
			seen = append(seen, ev)
			continue
		case <-time.After(100 * time.Millisecond):
		}
		break
	}
	if raw, err := json.Marshal(seen); err != nil || len(seen) < 21 || bytes.Contains(raw, []byte("made")) {
		t.Errorf("%d events, %v; a part of the secret is there: %v", len(seen), err, bytes.Contains(raw, []byte("made")))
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
		if err == nil && d.IsDir() && path == filepath.Join(dir, "secrets") {
			return fs.SkipDir // The vault itself.
		}
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		files++
		raw, err := os.ReadFile(path)
		if at := bytes.Index(raw, []byte("made_")); at >= 0 {
			t.Errorf("%s has a part of the secret: %q", path, raw[max(at-60, 0):min(at+30, len(raw))])
		}
		return err
	}); err != nil || files == 0 {
		t.Fatalf("%d files, %v", files, err)
	}
}
