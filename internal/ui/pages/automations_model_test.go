package pages_test

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

func newAutomationModelTester(t *testing.T) (*recordingBackend, *state.AppState, *ui.Tester) {
	t.Helper()
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	st.Providers = append(st.Providers, protocol.ProviderInfo{ID: "antigravity", Name: "Antigravity", Available: true, Authenticated: true})
	routes := newTestPages().RouteRenderer()
	tt := ui.NewTester(func() { shell.RootView(st, routes) }, 1440, 1280)
	t.Cleanup(tt.Close)
	return bk, st, tt
}

func openExistingAutomation(t *testing.T) (*recordingBackend, *state.AppState, *ui.Tester) {
	t.Helper()
	bk, st, tt := newAutomationModelTester(t)
	st.Navigate(state.Route{Kind: state.RouteAutomations})
	tt.Frame()
	if err := tt.Click("Daily PR Digest"); err != nil {
		t.Fatalf("click Daily PR Digest: %v", err)
	}
	tt.Frame()
	return bk, st, tt
}

func pickAutomationModel(t *testing.T, tt *ui.Tester, current, option string) {
	t.Helper()
	if err := tt.Click("Model: " + current); err != nil {
		t.Fatalf("open Model menu: %v; texts=%q", err, tt.Texts())
	}
	tt.Frame()
	if err := chooseSelectOption(tt, option); err != nil {
		t.Fatalf("choose %s: %v; texts=%q", option, err, tt.Texts())
	}
	tt.Frame()
}

func saveAutomationAndLastUpdate(t *testing.T, bk *recordingBackend, tt *ui.Tester) protocol.AutomationUpdateParams {
	t.Helper()
	if err := tt.Click("Save Automation"); err != nil {
		t.Fatalf("click Save Automation: %v", err)
	}
	tt.Frame()
	calls := bk.callsFor(protocol.MethodAutomationUpdate)
	if len(calls) != 1 {
		t.Fatalf("expected 1 automation.update call, got %d", len(calls))
	}
	upd, ok := calls[0].Params.(protocol.AutomationUpdateParams)
	if !ok {
		t.Fatalf("expected AutomationUpdateParams, got %T", calls[0].Params)
	}
	if upd.ProviderID == nil || upd.ModelID == nil {
		t.Fatalf("expected provider and model in update, got %+v", upd)
	}
	return upd
}

func assertNoOtherProviderModel(t *testing.T, tt *ui.Tester) {
	t.Helper()
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, "Antigravity ·") || strings.Contains(txt, "Claude Sonnet 4.5") {
			t.Fatalf("expected no model from another provider, found %q", txt)
		}
	}
}

func TestAutomationEditorShowsOneModelControl(t *testing.T) {
	_, _, tt := openExistingAutomation(t)

	if !tt.HasText("Model: Anthropic · Claude Sonnet 4.5") {
		t.Fatalf("expected provider and model in one Model control; texts=%q", tt.Texts())
	}
	for _, txt := range tt.Texts() {
		if txt == "Provider" || strings.HasPrefix(txt, "Provider:") {
			t.Fatalf("expected no separate provider control, found %q", txt)
		}
	}
}

func TestAutomationEditorModelPickSavesProviderAndModel(t *testing.T) {
	bk, st, tt := openExistingAutomation(t)

	pickAutomationModel(t, tt, "Anthropic · Claude Sonnet 4.5", "GPT-5 Codex")
	if !tt.HasText("Model: OpenAI · GPT-5 Codex") {
		t.Fatalf("expected Model control to follow the pick; texts=%q", tt.Texts())
	}

	upd := saveAutomationAndLastUpdate(t, bk, tt)
	if upd.ID != "auto-1" || *upd.ProviderID != "codex" || *upd.ModelID != "gpt-5-codex" {
		t.Fatalf("expected auto-1 codex/gpt-5-codex, got %q %q/%q", upd.ID, *upd.ProviderID, *upd.ModelID)
	}
	if a := st.Automations[0]; a.ProviderID != "codex" || a.ModelID != "gpt-5-codex" {
		t.Fatalf("expected local automation codex/gpt-5-codex, got %q/%q", a.ProviderID, a.ModelID)
	}
}

func TestAutomationEditorProviderDefaultDoesNotLeakOtherModel(t *testing.T) {
	bk, st, tt := openExistingAutomation(t)

	pickAutomationModel(t, tt, "Anthropic · Claude Sonnet 4.5", "Antigravity Default")
	if !tt.HasText("Model: Antigravity Default") {
		t.Fatalf("expected Model: Antigravity Default; texts=%q", tt.Texts())
	}
	assertNoOtherProviderModel(t, tt)

	upd := saveAutomationAndLastUpdate(t, bk, tt)
	if *upd.ProviderID != "antigravity" || *upd.ModelID != "" {
		t.Fatalf("expected antigravity with no model, got %q/%q", *upd.ProviderID, *upd.ModelID)
	}
	if a := st.Automations[0]; a.ProviderID != "antigravity" || a.ModelID != "" {
		t.Fatalf("expected local automation antigravity with no model, got %q/%q", a.ProviderID, a.ModelID)
	}
}

func TestNewAutomationUsesZeroModelDefaultProvider(t *testing.T) {
	_, st, tt := newAutomationModelTester(t)
	st.Preferences.DefaultProviderID = "antigravity"
	st.Preferences.DefaultModelID = ""
	st.Navigate(state.Route{Kind: state.RouteAutomations})
	tt.Frame()

	if err := tt.Click("New Automation"); err != nil {
		t.Fatalf("click New Automation: %v", err)
	}
	tt.Frame()

	if !tt.HasText("Model: Antigravity Default") {
		t.Fatalf("expected new draft to show Model: Antigravity Default; texts=%q", tt.Texts())
	}
	assertNoOtherProviderModel(t, tt)
}

// chooseSelectOption picks an option from an open ui.Select: a native menu
// when one is shown, otherwise the popup's option row.
func chooseSelectOption(tt *ui.Tester, label string) error {
	if len(tt.Menu()) > 0 {
		return tt.ChooseMenuItem(label)
	}
	return tt.Click(label)
}

// An automation or a default saved with another provider's model shows and
// saves the provider's default.
func TestAutomationDropsAnotherProvidersModel(t *testing.T) {
	bk, st, tt := newAutomationModelTester(t)
	st.Providers[1].DefaultModel = ""
	st.Models = st.Models[:1] // Codex has no list, as with accounts from the pool.
	st.Preferences.DefaultProviderID = "codex"
	st.Preferences.DefaultModelID = "claude-sonnet-4-5"
	st.Automations[0].ProviderID = "codex"
	st.Automations[0].ModelID = "claude-sonnet-4-5"
	st.Navigate(state.Route{Kind: state.RouteAutomations})
	tt.Frame()

	for _, open := range []string{"New Automation", "Daily PR Digest"} {
		if err := tt.Click(open); err != nil {
			t.Fatalf("click %s: %v", open, err)
		}
		tt.Frame()
		if !tt.HasText("Model: OpenAI Default") {
			t.Fatalf("%s: expected Model: OpenAI Default; texts=%q", open, tt.Texts())
		}
	}
	upd := saveAutomationAndLastUpdate(t, bk, tt)
	if *upd.ProviderID != "codex" || *upd.ModelID != "" {
		t.Fatalf("saved %q/%q, want codex without a model", *upd.ProviderID, *upd.ModelID)
	}
}
