package thread_test

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// newEmptyCodexState has Claude with a model, and Codex signed in without a
// model list, as with accounts from the pool.
func newEmptyCodexState(prefProvider, prefModel string) (*mockBackend, *state.AppState) {
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Projects = []protocol.Project{{ID: "p1", Name: "nova", RootPath: "/tmp/nova", DefaultBranch: "main"}}
	st.SetProviders([]protocol.ProviderInfo{
		{
			ID: "claude", Name: "Claude Code", Available: true, Authenticated: true, DefaultModel: "claude-opus-5-6",
			Models: []protocol.ModelInfo{{ID: "claude-opus-5-6", ProviderID: "claude", Name: "Opus 5.6", Enabled: true, SupportsEffort: true}},
		},
		{ID: "codex", Name: "Codex", Available: true, Authenticated: true},
	})
	st.Preferences.DefaultProviderID = prefProvider
	st.Preferences.DefaultModelID = prefModel
	return mb, st
}

func TestHomeStartsCodexWithoutModelList(t *testing.T) {
	for _, tc := range []struct {
		name, prefProvider, prefModel string
		pick                          bool
		want, shown                   string
	}{
		{"picked over Claude", "claude", "claude-opus-5-6", true, "", "OpenAI Default"},
		{"saved as the default", "codex", "", false, "", "OpenAI Default"},
		{"saved with a Claude model", "codex", "claude-opus-5-6", false, "", "OpenAI Default"},
		{"saved with a Claude model no longer listed", "codex", "claude-opus-4-1", false, "", "OpenAI Default"},
		{"saved with its own model", "codex", "gpt-6.2-sol", false, "gpt-6.2-sol", "gpt-6.2-sol"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mb, st := newEmptyCodexState(tc.prefProvider, tc.prefModel)
			tt := ui.NewTester(func() {
				theme.ApplySystemTheme(theme.Overrides{})
				thread.HomeView(st)
			}, 1280, 840)
			t.Cleanup(tt.Close)
			if tc.pick {
				for _, label := range []string{"Opus 5.6", "OpenAI", "OpenAI Default"} {
					if err := tt.Click(label); err != nil {
						t.Fatalf("click %s: %v; texts=%q", label, err, tt.Texts())
					}
				}
				tt.Key(0, ui.KeyEscape)
				tt.Frame()
			}
			if !tt.HasText(tc.shown) {
				t.Errorf("expected the picker to show %s; texts=%q", tc.shown, tt.Texts())
			}
			if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
				t.Fatalf("focus composer: %v", err)
			}
			tt.Type("Audit the diff")
			if err := tt.Click("Start"); err != nil {
				t.Fatalf("click Start: %v", err)
			}
			if len(mb.createdThreads) != 1 {
				t.Fatalf("expected one thread, got %+v", mb.createdThreads)
			}
			if got := mb.createdThreads[0]; got.ProviderID != "codex" || got.ModelID != tc.want {
				t.Fatalf("started %s/%q, want codex/%q", got.ProviderID, got.ModelID, tc.want)
			}
		})
	}
}
