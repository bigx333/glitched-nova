package pages_test

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

func openDefaultModelSettings(t *testing.T) (*recordingBackend, *state.AppState, *ui.Tester) {
	t.Helper()
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	st.Providers = append(st.Providers, protocol.ProviderInfo{ID: "antigravity", Name: "Antigravity", Available: true, Authenticated: true})
	st.Preferences.DefaultProviderID = "claude"
	st.Preferences.DefaultModelID = "claude-sonnet-4-5"
	routes := newTestPages().RouteRenderer()
	tt := ui.NewTester(func() { shell.RootView(st, routes) }, 1440, 1600)
	t.Cleanup(tt.Close)
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "models"})
	tt.Frame()
	return bk, st, tt
}

func lastSavedPrefs(t *testing.T, bk *recordingBackend) protocol.AppPreferences {
	t.Helper()
	bk.mu.Lock()
	defer bk.mu.Unlock()
	if len(bk.updateSettings) == 0 {
		t.Fatal("expected UpdateSettings to persist the default model")
	}
	return bk.updateSettings[len(bk.updateSettings)-1]
}

func TestSettingsDefaultModelIsOneProviderAndModelControl(t *testing.T) {
	_, _, tt := openDefaultModelSettings(t)

	if !tt.HasText("Default model") {
		t.Fatalf("expected a Default model row; texts=%q", tt.Texts())
	}
	for _, txt := range tt.Texts() {
		if txt == "Default provider" || strings.HasPrefix(txt, "Provider:") {
			t.Fatalf("expected no separate provider control, found %q", txt)
		}
	}
	if !tt.HasText("Anthropic · Claude Sonnet 4.5") {
		t.Fatalf("expected provider and model in one label; texts=%q", tt.Texts())
	}
}

func TestSettingsDefaultModelPickUpdatesProviderAndModel(t *testing.T) {
	bk, st, tt := openDefaultModelSettings(t)

	if err := tt.Click("Anthropic · Claude Sonnet 4.5"); err != nil {
		t.Fatalf("open default model menu: %v", err)
	}
	tt.Frame()
	if err := chooseSelectOption(tt, "GPT-5 Codex"); err != nil {
		t.Fatalf("choose GPT-5 Codex: %v; texts=%q", err, tt.Texts())
	}
	tt.Frame()

	if st.Preferences.DefaultProviderID != "codex" || st.Preferences.DefaultModelID != "gpt-5-codex" {
		t.Fatalf("expected codex/gpt-5-codex, got %q/%q", st.Preferences.DefaultProviderID, st.Preferences.DefaultModelID)
	}
	if saved := lastSavedPrefs(t, bk); saved.DefaultProviderID != "codex" || saved.DefaultModelID != "gpt-5-codex" {
		t.Fatalf("expected persisted codex/gpt-5-codex, got %q/%q", saved.DefaultProviderID, saved.DefaultModelID)
	}
	if !tt.HasText("OpenAI · GPT-5 Codex") {
		t.Fatalf("expected label to follow the pick; texts=%q", tt.Texts())
	}
}

func TestSettingsDefaultModelProviderDefaultDoesNotLeakOtherModel(t *testing.T) {
	bk, st, tt := openDefaultModelSettings(t)

	if err := tt.Click("Anthropic · Claude Sonnet 4.5"); err != nil {
		t.Fatalf("open default model menu: %v", err)
	}
	tt.Frame()
	if err := chooseSelectOption(tt, "Antigravity Default"); err != nil {
		t.Fatalf("choose Antigravity Default: %v; texts=%q", err, tt.Texts())
	}
	tt.Frame()

	if st.Preferences.DefaultProviderID != "antigravity" || st.Preferences.DefaultModelID != "" {
		t.Fatalf("expected antigravity with no model, got %q/%q", st.Preferences.DefaultProviderID, st.Preferences.DefaultModelID)
	}
	if saved := lastSavedPrefs(t, bk); saved.DefaultProviderID != "antigravity" || saved.DefaultModelID != "" {
		t.Fatalf("expected persisted antigravity with no model, got %q/%q", saved.DefaultProviderID, saved.DefaultModelID)
	}
	if !tt.HasText("Antigravity Default") {
		t.Fatalf("expected Antigravity Default label; texts=%q", tt.Texts())
	}
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, "Antigravity ·") {
			t.Fatalf("expected no model from another provider, found %q", txt)
		}
	}
}

func TestSettingsSearchProviderKeepsDefaultModelRow(t *testing.T) {
	_, st, tt := openDefaultModelSettings(t)

	for _, query := range []string{"provider", "default provider"} {
		st.Sidebar.SettingsSearch = query
		st.Touch(state.DomainSidebar)
		tt.Frame()

		if !tt.HasText("Default model & effort") {
			t.Fatalf("search %q: expected sidebar result Default model & effort; texts=%q", query, tt.Texts())
		}
		if !tt.HasText("Default model") || !tt.HasText("Match") {
			t.Fatalf("search %q: expected Default model row marked as a match; texts=%q", query, tt.Texts())
		}
	}
}

// The effort levels have the names of the model picker, and are saved under
// those of the protocol.
func TestSettingsDefaultEffortHasThePickersNames(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	st.Preferences.DefaultEffort = protocol.EffortXHigh
	tt := ui.NewTester(func() { shell.RootView(st, newTestPages().RouteRenderer()) }, 1440, 1600)
	t.Cleanup(tt.Close)
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "models"})
	tt.Frame()
	if err := tt.Click("Extra high"); err != nil {
		t.Fatalf("%v; texts=%q", err, tt.Texts())
	}
	tt.Frame()
	if err := chooseSelectOption(tt, "Max"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if st.Preferences.DefaultEffort != protocol.EffortMax || !tt.HasText("Max") {
		t.Errorf("the default is %q; texts=%q", st.Preferences.DefaultEffort, tt.Texts())
	}
}
