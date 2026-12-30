package shell_test

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

func TestNewCaptainOnCodexWithoutModelList(t *testing.T) {
	for _, tc := range []struct {
		name string
		pick bool
	}{
		{"picked over Claude", true},
		{"saved with a Claude model", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mb := &captainCreateMockBackend{}
			st := seedTestState()
			st.Backend = mb
			st.Projects = []protocol.Project{{ID: "proj-1", Name: "glitched-nova", RootPath: "/Users/dev/glitched-nova", RepoIdentity: "https://github.com/acme/glitched-nova.git", DefaultBranch: "main"}}
			st.SandboxProviders = []protocol.SandboxProviderInfo{{ID: protocol.SandboxProviderBoat, Name: "boat.dev", Credentials: protocol.SandboxCredentialStatus{Configured: true}}}
			st.SetProviders([]protocol.ProviderInfo{
				{
					ID: "claude", Available: true, Authenticated: true, DefaultModel: "claude-opus-5-6",
					Models: []protocol.ModelInfo{{ID: "claude-opus-5-6", ProviderID: "claude", Name: "Opus 5.6", Enabled: true}},
				},
				{ID: "codex", Available: true, Authenticated: true},
			})
			st.Preferences.DefaultProviderID, st.Preferences.DefaultModelID = "claude", "claude-opus-5-6"
			if !tc.pick {
				st.Preferences.DefaultProviderID = "codex"
			}
			st.Navigate(state.Route{Kind: state.RouteIssues})
			tt := ui.NewTester(func() { shell.RootView(st, shell.RouteRenderer{}) }, 1440, 1000)
			t.Cleanup(tt.Close)
			click := func(label string) {
				t.Helper()
				if err := tt.Click(label); err != nil {
					t.Fatalf("click %s: %v; texts=%q", label, err, tt.Texts())
				}
				tt.Frame()
			}
			click("New Captain")
			if tc.pick {
				click("Model: Opus 5.6")
				click("OpenAI")
				click("OpenAI Default")
				tt.Key(0, ui.KeyEscape)
				tt.Frame()
			}
			if _, ok := tt.Find("Model: OpenAI Default"); !ok {
				t.Errorf("expected the picker to show OpenAI Default; texts=%q", tt.Texts())
			}
			click("Launch Captain")
			launched := mb.launchedCaptains()
			if len(launched) != 1 || launched[0].ProviderID != "codex" || launched[0].ModelID != "" {
				t.Fatalf("launched %+v, want one Captain on codex without a model", launched)
			}
		})
	}
}
