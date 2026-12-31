package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// tellingAdapter's sessions say, if tells is set, that the conversation has its
// instructions as each turn starts.
type tellingAdapter struct {
	*provider.MockAdapter
	mu    sync.Mutex
	tells bool
	asked []provider.SessionRequest
}

type tellingSession struct {
	provider.Session
	events chan provider.AgentEvent
}

func (s tellingSession) Events() <-chan provider.AgentEvent { return s.events }

func (a *tellingAdapter) StartSession(ctx context.Context, req provider.SessionRequest, ctrl *provider.TurnControl) (provider.Session, error) {
	a.mu.Lock()
	a.asked = append(a.asked, req)
	tells := a.tells
	a.mu.Unlock()
	s, err := a.MockAdapter.StartSession(ctx, req, ctrl)
	if err != nil {
		return nil, err
	}
	out := tellingSession{s, make(chan provider.AgentEvent, 64)}
	go func() {
		defer close(out.events)
		for ev := range s.Events() {
			out.events <- ev
			if tells && ev.Kind == provider.EventTurnStarted {
				out.events <- provider.AgentEvent{Kind: provider.EventInstructionsTold}
			}
		}
	}()
	return out, nil
}

// What a conversation was told of Nova's instructions is noted when the provider
// says so, and is known after a restart to that conversation only.
func TestInstructionsAConversationWasTold(t *testing.T) {
	st := openTestStore(t)
	ctx := t.Context()
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "model-0"})
	if err != nil {
		t.Fatal(err)
	}
	instruct := func(text string) {
		t.Helper()
		if _, err := st.UpdatePreferences(ctx, json.RawMessage(fmt.Sprintf(`{"globalInstructions":%q}`, text))); err != nil {
			t.Fatal(err)
		}
	}
	// run has a new hub send the thread a message, and returns how it started the agent.
	run := func(tells bool) provider.SessionRequest {
		t.Helper()
		a := &tellingAdapter{MockAdapter: provider.NewMockAdapter(endsSoon), tells: tells}
		eng, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(a), EffectPollInterval: 10 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		eng.StartEffectWorkers(context.Background())
		earlier, err := st.ListRuns(ctx, th.ID)
		if err != nil {
			t.Fatal(err)
		}
		before := len(earlier)
		defer func() { _ = eng.Shutdown(context.Background()) }()
		if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "hi"}); err != nil {
			t.Fatal(err)
		}
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			runs, err := st.ListRuns(ctx, th.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(runs) > before && !slices.ContainsFunc(runs, func(r protocol.Run) bool { return r.Status != protocol.RunStatusCompleted }) {
				a.mu.Lock()
				defer a.mu.Unlock()
				return a.asked[0]
			}
		}
		t.Fatal("the turn doesn't end")
		return provider.SessionRequest{}
	}
	same := func(a, b provider.InstructionsTold) bool { return a != nil && maps.Equal(a, b) }

	instruct("Be brief.")
	first := run(false)
	if first.InstructionsTold != nil || !strings.Contains(first.SystemPrompt, "Be brief.") || provider.JoinInstructions(first.Instructions) != first.SystemPrompt {
		t.Fatalf("the first start had %+v", first)
	}
	// Nova ended before it was noted.
	second := run(true)
	if second.ProviderSessionID == "" {
		t.Fatal("the conversation wasn't resumed")
	}
	if second.InstructionsTold != nil {
		t.Errorf("nobody said it was told, but it knows %v", second.InstructionsTold)
	}
	instruct("Be thorough.")
	third := run(false)
	if !same(third.InstructionsTold, provider.FingerprintInstructions(second.Instructions)) {
		t.Errorf("it was told %v", third.InstructionsTold)
	}
	if now := provider.FingerprintInstructions(third.Instructions); now["The user's instructions"] == third.InstructionsTold["The user's instructions"] || now["Glitched Nova"] != third.InstructionsTold["Glitched Nova"] {
		t.Errorf("of %v it knows %v", now, third.InstructionsTold)
	}
	// That it wasn't told doesn't hide what it was told before.
	if fourth := run(true); !same(fourth.InstructionsTold, third.InstructionsTold) {
		t.Errorf("then it was told %v", fourth.InstructionsTold)
	}
	if fifth := run(true); !same(fifth.InstructionsTold, provider.FingerprintInstructions(fifth.Instructions)) {
		t.Errorf("with nothing new it was told %v", fifth.InstructionsTold)
	}

	// A compaction with others leaves open which of them the conversation has.
	eng, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(provider.NewMockAdapter())})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()
	compact := func() map[string]string {
		t.Helper()
		if _, err := eng.compactConversation(ctx, provider.NewMockAdapter(endsSoon), th, second.ProviderSessionID, "model-0", "", true, func() bool { return true }); err != nil {
			t.Fatal(err)
		}
		told, err := st.InstructionsTold(ctx, th.ID, second.ProviderSessionID)
		if err != nil {
			t.Fatal(err)
		}
		return told
	}
	if told := compact(); !same(told, provider.FingerprintInstructions(third.Instructions)) {
		t.Errorf("after a compaction with the same it was told %v", told)
	}
	instruct("Be kind.")
	if told := compact(); told != nil {
		t.Errorf("after a compaction with others it was told %v", told)
	}

	for thread, session := range map[string]string{th.ID: "another", "another": second.ProviderSessionID} {
		if told, err := st.InstructionsTold(ctx, thread, session); err != nil || told != nil {
			t.Errorf("conversation %s of thread %s was told %v, %v", session, thread, told, err)
		}
	}
}

// No two sections have one name, and it stays when the text changes, so that the
// agent can tell which one changed.
func TestInstructionSectionsHaveTheirNames(t *testing.T) {
	st := openTestStore(t)
	ctx := t.Context()
	eng, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(provider.NewMockAdapter())})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()
	proj, err := st.CreateProject(ctx, protocol.ProjectCreateParams{Name: "P", RootPath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	captain, err := st.CreateCaptain(ctx, protocol.CaptainCreateParams{Title: "Owner", ProjectID: proj.ID})
	if err != nil {
		t.Fatal(err)
	}
	captain.CaptainMeta.SystemNote = "Mind the budget."
	crew := protocol.Thread{ID: "crew", CaptainID: captain.ID}
	files := []string{"## Workspace Instructions (AGENTS.md)\nOne", "## Workspace Instructions (AGENTS.md)\nTwo"}
	for _, th := range []protocol.Thread{{ID: "plain"}, {ID: "sub", Kind: protocol.ThreadKindSubagent}, captain, crew} {
		for _, prefs := range []protocol.AppPreferences{{}, {GlobalInstructions: "## Style\nBe brief.", CaptainPrompt: "Lead.", CrewPrompt: "Work."}} {
			names := map[string]bool{}
			for _, s := range eng.instructionSections(ctx, th, prefs, files, []protocol.MemoryTopic{{Title: "Tea"}}, false) {
				if s.Name == "" || names[s.Name] || s.Text == "" {
					t.Errorf("%s has a section %q with %.80q", th.ID, s.Name, s.Text)
				}
				names[s.Name] = true
			}
			if names["The user's instructions"] != (prefs.GlobalInstructions != "") || names["Note of the Captain"] != (th.ID == captain.ID) || names["Your role"] != (th.ID != "plain") || !names["Workspace Instructions (AGENTS.md) (2)"] {
				t.Errorf("%s has %v", th.ID, names)
			}
		}
	}
}

// A compaction has the instructions too, as Codex keeps only the ones it then gets.
func TestCompactionHasTheInstructions(t *testing.T) {
	e := newQueueEnv(t, openTestStore(t), endsSoon)
	e.start()
	th, err := e.st.GetThread(t.Context(), e.thread)
	if err != nil {
		t.Fatal(err)
	}
	var got provider.SessionRequest
	e.adapter.starting = func(req provider.SessionRequest) { got = req }
	if _, err := e.eng.compactConversation(t.Context(), e.adapter, th, "s", "model-0", "", true, func() bool { return false }); err != nil || got.SystemPrompt == "" || len(got.Instructions) == 0 {
		t.Errorf("it was started with %q, %v", got.SystemPrompt, err)
	}
}
