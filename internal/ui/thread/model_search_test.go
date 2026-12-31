package thread_test

import (
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// With the picker open the keys are the search's: what is typed finds models of
// every provider, the arrows mark one, Enter takes it and Escape closes the
// picker. None of it gets into the message, or sends it.
func TestModelPickerSearch(t *testing.T) {
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	model := func(provider, id, name string, effort bool) protocol.ModelInfo {
		return protocol.ModelInfo{ID: id, ProviderID: provider, Name: name, Enabled: true, SupportsEffort: effort}
	}
	st.SetProviders([]protocol.ProviderInfo{
		{ID: "claude", Available: true, Authenticated: true, DefaultModel: "opus", Models: []protocol.ModelInfo{model("claude", "opus", "Claude Opus 4.6", true), model("claude", "haiku", "Claude Haiku 4.5", false)}},
		{ID: "codex", Available: true, Authenticated: true, Models: []protocol.ModelInfo{model("codex", "gpt-a", "GPT-A", true), model("codex", "gpt-b", "GPT-B", true)}},
		{ID: "antigravity", Available: true, Authenticated: true, Models: []protocol.ModelInfo{model("antigravity", "claude-sonnet", "Claude Sonnet 4.5", true)}},
	})
	st.UpsertThread(protocol.Thread{ID: "x", Title: "Search", Status: protocol.ThreadStatusIdle, ProviderID: "claude", ModelID: "opus", Effort: protocol.EffortMedium})
	tt := ui.NewTester(func() {
		theme.ApplyTheme(ui.Current().Theme().Dark, st.ResolvedAccentColor())
		thread.ChatView(st, "x")
	}, 1180, 820)
	t.Cleanup(tt.Close)
	const box = "Ask anything, / for commands, @ for context"
	do := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		tt.Frame()
	}
	has := func(text string) bool { return slices.Contains(tt.Texts(), text) }
	using := func(provider, id string) {
		t.Helper()
		if th, _ := st.FindThread("x"); th.ProviderID != provider || th.ModelID != id {
			t.Fatalf("the thread runs %q of %q, not %q of %q", th.ModelID, th.ProviderID, id, provider)
		}
	}

	do(tt.Click(box)) // The message had the keys before.
	do(tt.Click("Model: Claude Opus 4.6"))
	if !tt.Focused("Search models") {
		t.Fatal("the search doesn't have the keys")
	}
	tt.Type("claude")
	do(nil)
	if !has("Claude Opus 4.6") || !has("Claude Sonnet 4.5") || !has("Antigravity") || has("GPT-A") {
		t.Fatalf("found %q", tt.Texts())
	}
	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeyEnter)
	do(nil)
	using("antigravity", "claude-sonnet")
	if !tt.Focused("Search models") || !has("Provider") {
		t.Fatalf("after Enter the picker shows %q", tt.Texts())
	}

	// Without a search the arrows go through the models that show, from the one
	// in use, and round.
	do(tt.Click("OpenAI"))
	if !tt.Focused("Search models") {
		t.Fatal("a click on a provider took the keys from the search")
	}
	tt.Key(0, ui.KeyEnter) // marks nothing yet
	do(nil)
	using("antigravity", "claude-sonnet")
	tt.Key(0, ui.KeyUp)
	tt.Key(0, ui.KeyEnter)
	do(nil)
	using("codex", "gpt-b")

	tt.Type("no such model")
	do(nil)
	tt.Key(0, ui.KeyEnter)
	do(nil)
	using("codex", "gpt-b")
	if !has("No matching models.") {
		t.Errorf("nothing says so: %q", tt.Texts())
	}

	tt.Key(0, ui.KeyEscape)
	do(nil)
	if has("Provider") || len(mb.sentMessages) != 0 || !has(box) && !tt.HasText(box) {
		t.Fatalf("after Escape: %d messages sent, texts %q", len(mb.sentMessages), tt.Texts())
	}
	if !tt.Focused(box) {
		t.Error("the message has no keys after Escape")
	}
}

// A model that its agent lists without effort levels has none to set.
func TestModelWithoutEffortLevels(t *testing.T) {
	st := state.NewAppState(&mockBackend{})
	st.Sound.SetMuted(true)
	st.SetProviders([]protocol.ProviderInfo{{ID: "claude", Available: true, Authenticated: true, Models: []protocol.ModelInfo{
		{ID: "opus", ProviderID: "claude", Name: "Claude Opus 4.6", Enabled: true, SupportsEffort: true},
		{ID: "haiku", ProviderID: "claude", Name: "Claude Haiku 4.5", Enabled: true},
	}}})
	st.UpsertThread(protocol.Thread{ID: "x", Title: "Effort", Status: protocol.ThreadStatusIdle, ProviderID: "claude", ModelID: "opus", Effort: protocol.EffortHigh})
	tt := ui.NewTester(func() {
		theme.ApplyTheme(ui.Current().Theme().Dark, st.ResolvedAccentColor())
		thread.ChatView(st, "x")
	}, 1180, 820)
	t.Cleanup(tt.Close)
	if err := tt.Click("Model: Claude Opus 4.6"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second) // the picker has come in
	before, _ := tt.AccessByRole(ui.RoleSlider, "Effort")
	if err := tt.Click("Claude Haiku 4.5"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if _, ok := tt.AccessByRole(ui.RoleSlider, "Effort"); ok || slices.Contains(tt.Texts(), "High") {
		t.Errorf("there is an effort to set; texts=%q", tt.Texts())
	}
	// The same room is left for it, so that the lists stay where they are.
	if err := tt.Click("Claude Opus 4.6"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if after, ok := tt.AccessByRole(ui.RoleSlider, "Effort"); !ok || after.Bounds != before.Bounds {
		t.Errorf("the effort is back at %+v, not %+v", after.Bounds, before.Bounds)
	}
}
