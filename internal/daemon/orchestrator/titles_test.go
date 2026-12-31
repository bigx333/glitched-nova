package orchestrator

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// titleAdapter runs turns as a mock does, and answers Nova's own questions with
// answer once gate is closed.
type titleAdapter struct {
	*recordingStartAdapter
	answer provider.MockTurnScript
	gate   chan struct{}
	asked  atomic.Int32
}

func (a *titleAdapter) Models(context.Context) ([]protocol.ModelInfo, error) {
	return []protocol.ModelInfo{
		{ID: "mock-large", ProviderID: provider.MockDriverID, Enabled: true},
		{ID: "mock-haiku", ProviderID: provider.MockDriverID, Enabled: true},
	}, nil
}

func (a *titleAdapter) StartSession(ctx context.Context, req provider.SessionRequest, ctrl *provider.TurnControl) (provider.Session, error) {
	if !req.OneQuestion {
		return a.recordingStartAdapter.StartSession(ctx, req, ctrl)
	}
	a.mu.Lock()
	a.reqs = append(a.reqs, req)
	a.mu.Unlock()
	a.asked.Add(1)
	select {
	case <-a.gate:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return provider.NewMockAdapter(a.answer).StartSession(ctx, req, ctrl)
}

func startTitled(t *testing.T, answer provider.MockTurnScript, prefs protocol.AppPreferences, title, prompt string) (*store.Store, *titleAdapter, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	ctx := context.Background()
	st := openTestStore(t)
	if prefs.WrittenTitles != nil {
		patch, _ := json.Marshal(prefs)
		if _, err := st.UpdatePreferences(ctx, json.RawMessage(patch)); err != nil {
			t.Fatal(err)
		}
	}
	ad := &titleAdapter{recordingStartAdapter: &recordingStartAdapter{MockAdapter: provider.NewMockAdapter()}, answer: answer, gate: make(chan struct{})}
	eng, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(ad), EffectPollInterval: 20 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	eng.SetAccountPoolRouter(&fakePoolRouter{signature: "tok"})
	eng.StartEffectWorkers(ctx)
	t.Cleanup(func() { _ = eng.Shutdown(ctx) })
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: title, ProviderID: provider.MockDriverID, ModelID: "mock-large", WorktreePath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: prompt}); err != nil {
		t.Fatal(err)
	}
	return st, ad, th.ID
}

func titleOf(t *testing.T, st *store.Store, id string) string {
	t.Helper()
	th, err := st.GetThread(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return th.Title
}

const titlePrompt = "can you look at why the checkout page shows the wrong total?"
const localTitle = "Look at why the checkout page shows the wrong total"

func TestSmallModelWritesTheTitle(t *testing.T) {
	st, ad, id := startTitled(t, provider.MockTurnScript{TextChunks: []string{"\"Wrong checkout", " total\"\n"}}, protocol.AppPreferences{}, "", titlePrompt)
	if got := titleOf(t, st, id); got != localTitle {
		t.Fatalf("title while the model writes = %q, want %q", got, localTitle)
	}
	close(ad.gate)
	waitUntil(t, 5*time.Second, func() bool { return titleOf(t, st, id) == "Wrong checkout total" }, "the written title never came")

	i := slices.IndexFunc(ad.started(), func(r provider.SessionRequest) bool { return r.OneQuestion })
	req := ad.started()[i]
	if req.Model != "mock-haiku" || req.Env["ANTHROPIC_AUTH_TOKEN"] != "tok" || req.ThreadID == id || req.MCPConfigPath != "" {
		t.Fatalf("asked with %+v", req)
	}
	th, _ := st.GetThread(context.Background(), id)
	if th.TitleCustom || req.Cwd == th.WorktreePath {
		t.Fatalf("thread %+v, asked in %q", th, req.Cwd)
	}
	waitUntil(t, 5*time.Second, func() bool { _, err := os.Stat(req.Cwd); return os.IsNotExist(err) }, "the question's folder stayed")
}

func TestGivenTitlesStay(t *testing.T) {
	st, ad, id := startTitled(t, provider.MockTurnScript{TextChunks: []string{"Another"}}, protocol.AppPreferences{}, "Mine", titlePrompt)
	close(ad.gate)
	waitUntil(t, 5*time.Second, func() bool { return len(ad.started()) > 0 }, "the turn never started")
	if got := titleOf(t, st, id); got != "Mine" || ad.asked.Load() != 0 {
		t.Fatalf("title %q, asked %d times", got, ad.asked.Load())
	}

	// One that is given while the model writes stays as well, even the same one.
	for _, given := range []string{"Mine", localTitle} {
		st, ad, id := startTitled(t, provider.MockTurnScript{TextChunks: []string{"Another"}}, protocol.AppPreferences{}, "", titlePrompt)
		waitUntil(t, 5*time.Second, func() bool { return ad.asked.Load() == 1 }, "the model wasn't asked")
		custom := true
		if _, err := st.UpdateThread(context.Background(), protocol.ThreadUpdateParams{ID: id, Title: &given, TitleCustom: &custom}); err != nil {
			t.Fatal(err)
		}
		dir := ad.started()[slices.IndexFunc(ad.started(), func(r provider.SessionRequest) bool { return r.OneQuestion })].Cwd
		close(ad.gate)
		waitUntil(t, 5*time.Second, func() bool { _, err := os.Stat(dir); return os.IsNotExist(err) }, "the question never ended")
		time.Sleep(50 * time.Millisecond)
		if got := titleOf(t, st, id); got != given {
			t.Fatalf("title = %q, want %q", got, given)
		}
	}
}

func TestLocalTitleStaysWithoutAModel(t *testing.T) {
	off := false
	for name, tc := range map[string]struct {
		answer provider.MockTurnScript
		prefs  protocol.AppPreferences
		asked  int32
	}{
		"off":        {provider.MockTurnScript{TextChunks: []string{"Another"}}, protocol.AppPreferences{WrittenTitles: &off}, 0},
		"fails":      {provider.MockTurnScript{Error: "no credit", Outcome: "error"}, protocol.AppPreferences{}, 1},
		"wants tool": {provider.MockTurnScript{TextChunks: []string{"Another"}, Tools: []provider.MockToolScript{{ItemID: "t", ToolName: "Bash", Kind: protocol.TurnItemCommand}}}, protocol.AppPreferences{}, 1},
		"answers":    {provider.MockTurnScript{TextChunks: []string{"Sure!\n\nThe total is wrong because the code is applied twice."}}, protocol.AppPreferences{}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			st, ad, id := startTitled(t, tc.answer, tc.prefs, "", titlePrompt)
			close(ad.gate)
			time.Sleep(400 * time.Millisecond)
			if got := titleOf(t, st, id); got != localTitle || ad.asked.Load() != tc.asked {
				t.Fatalf("title %q, asked %d times", got, ad.asked.Load())
			}
		})
	}
}

func TestSmallModel(t *testing.T) {
	list := func(ids ...string) (out []protocol.ModelInfo) {
		for _, id := range ids {
			id, hidden := strings.CutPrefix(id, "-")
			out = append(out, protocol.ModelInfo{ID: id, Enabled: !hidden})
		}
		return out
	}
	for _, tc := range []struct {
		models []protocol.ModelInfo
		thread string
		want   string
	}{
		{list("opus", "sonnet", "haiku"), "opus", "haiku"},
		{list("gpt-6.2-sol", "gpt-6-luna", "gpt-5.6-luna"), "gpt-6.2-sol", "gpt-6-luna"},
		{list("gemini-3-pro", "gemini-3-flash"), "gemini-3-pro", "gemini-3-flash"}, // Not "mini" in "gemini".
		{list("gemini-3-pro"), "gemini-3-pro", ""},
		{list("openai/gpt-mini", "anthropic/claude-haiku"), "anthropic/claude-opus", "anthropic/claude-haiku"},
		{list("openai/gpt-mini"), "anthropic/claude-opus", ""},
		{list("-gpt-6-luna", "gpt-5.6-luna"), "gpt-6.2-sol", "gpt-5.6-luna"},
		{list("-haiku"), "opus", "haiku"},
	} {
		if got := smallModel(tc.models, tc.thread); got != tc.want {
			t.Errorf("smallModel for %s = %q, want %q", tc.thread, got, tc.want)
		}
	}
}

func TestTidyTitle(t *testing.T) {
	for in, want := range map[string]string{
		"Fix login tests":                 "Fix login tests",
		"\n**Fix login tests.**\n":        "Fix login tests",
		"Title: „Login-Tests reparieren“": "Login-Tests reparieren",
		"# Fix   login":                   "Fix login",
		"Sure!\nHere is one":              "",
		"":                                "",
		strings.Repeat("long ", 30):       "",
	} {
		if got := tidyTitle(in); got != want {
			t.Errorf("tidyTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPromptTitle(t *testing.T) {
	link := protocol.LinkedThreadRef{ThreadID: "thr_1", Title: "Old work"}
	for in, want := range map[string]string{
		titlePrompt: localTitle,
		protocol.ComposeMessageWithLinkedThreads("go on here", []protocol.LinkedThreadRef{link}): "Go on here",
		protocol.ComposeMessageWithLinkedThreads("", []protocol.LinkedThreadRef{link}):           "Linked: Old work",
		"": "",
	} {
		if got := PromptTitle(in); got != want {
			t.Errorf("PromptTitle(%q) = %q, want %q", in, got, want)
		}
	}
}
