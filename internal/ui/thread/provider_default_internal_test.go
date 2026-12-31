package thread

import (
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// An open thread's composer never pairs its provider with the preferences' or
// a former provider's model.
func TestThreadComposerKeepsProviderAndModelTogether(t *testing.T) {
	for _, tc := range []struct{ name, threadModel, want string }{
		{"no model", "", ""},
		{"saved with a Claude model", "claude-opus-5-6", ""},
		{"own model that is not listed", "gpt-6.2-sol", "gpt-6.2-sol"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := state.NewAppState(nil)
			st.SetProviders([]protocol.ProviderInfo{
				{ID: "claude", Available: true, Authenticated: true, Models: []protocol.ModelInfo{{ID: "claude-opus-5-6", ProviderID: "claude", Enabled: true, SupportsEffort: true}}},
				{ID: "codex", Available: true, Authenticated: true},
			})
			st.Preferences.DefaultProviderID, st.Preferences.DefaultModelID = "claude", "claude-opus-5-6"
			st.Threads = []protocol.Thread{{ID: "th", ProviderID: "codex", ModelID: tc.threadModel}}

			snap := computeComposerDefaults(composerDefaultsSnapshot{}, st, "th")
			if snap.ProviderID != "codex" || snap.ModelID != tc.want {
				t.Fatalf("opened with %s/%q, want codex/%q", snap.ProviderID, snap.ModelID, tc.want)
			}

			// The same change made on the phone while the thread is open.
			for _, from := range [][2]string{{"claude", "claude-opus-5-6"}, {"codex", "gpt-5.5"}} {
				st.Threads[0].ProviderID, st.Threads[0].ModelID = from[0], from[1]
				snap = computeComposerDefaults(composerDefaultsSnapshot{}, st, "th")
				st.Threads[0].ProviderID, st.Threads[0].ModelID = "codex", tc.threadModel
				snap = computeComposerDefaults(snap, st, "th")
				if snap.ProviderID != "codex" || snap.ModelID != tc.want {
					t.Fatalf("followed from %v to %s/%q, want codex/%q", from, snap.ProviderID, snap.ModelID, tc.want)
				}
			}
		})
	}
}
