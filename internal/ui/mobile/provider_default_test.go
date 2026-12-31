package mobile

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// newEmptyCodexPhone has Claude with a model, and Codex signed in without a
// model list, as with accounts from the pool.
func newEmptyCodexPhone() (*mockMobileBackend, *state.AppState, *Shell) {
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	st.SetProviders([]protocol.ProviderInfo{
		{
			ID: "claude", Available: true, Authenticated: true, DefaultModel: "claude-opus-5-6",
			Models: []protocol.ModelInfo{{ID: "claude-opus-5-6", ProviderID: "claude", Name: "Opus 5.6", Enabled: true, SupportsEffort: true}},
		},
		{ID: "codex", Available: true, Authenticated: true},
	})
	st.Preferences.DefaultProviderID, st.Preferences.DefaultModelID = "claude", "claude-opus-5-6"
	return be, st, NewShell()
}

func sendOnPhone(t *testing.T, tt *ui.Tester, sh *Shell) {
	t.Helper()
	sh.DraftText = "Audit the diff"
	sh.Sync()
	tt.Frame()
	tapByLabel(t, tt, "Send message")
	advanceFrames(tt, time.Second)
}

func TestPhoneStartsCodexWithoutModelList(t *testing.T) {
	for _, tc := range []struct {
		name, draftProvider, draftModel string
		pick                            bool
	}{
		{"picked over Claude", "", "", true},
		{"draft kept without a model", "codex", "", false},
		{"draft kept with a Claude model", "codex", "claude-opus-5-6", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			be, st, sh := newEmptyCodexPhone()
			sh.ActiveTab, sh.ComposingNew = TabChat, true
			sh.DraftProviderID, sh.DraftModelID, sh.DraftProjectID = tc.draftProvider, tc.draftModel, "proj-1"
			tt := newPhoneTester(t, st, sh)
			if tc.pick {
				tapByLabel(t, tt, "Model Opus 5.6 · Medium")
				advanceFrames(tt, time.Second)
				tapByLabel(t, tt, "OpenAI")
				advanceFrames(tt, 200*time.Millisecond)
				tapByLabel(t, tt, "OpenAI Default")
				sh.ModelSheetOpen = false
				sh.Sync()
				advanceFrames(tt, time.Second)
			}
			if _, ok := tt.Find("Model OpenAI Default · Medium"); !ok {
				t.Errorf("expected the model chip to say OpenAI Default; texts=%q", tt.Texts())
			}
			sendOnPhone(t, tt, sh)

			be.mu.Lock()
			defer be.mu.Unlock()
			for _, call := range be.rpcCalls {
				if p, ok := call.Params.(protocol.LaunchStartParams); ok && p.Thread != nil {
					if p.Thread.ProviderID != "codex" || p.Thread.ModelID != "" {
						t.Fatalf("started %s/%q, want codex without a model", p.Thread.ProviderID, p.Thread.ModelID)
					}
					return
				}
			}
			t.Fatalf("no thread was started; calls=%+v", be.rpcCalls)
		})
	}
}

func TestPhoneThreadKeepsProviderAndModelTogether(t *testing.T) {
	for _, tc := range []struct{ name, model, want string }{
		{"no model", "", ""},
		{"saved with a Claude model", "claude-opus-5-6", ""},
		{"own model that is not listed", "gpt-6.2-sol", "gpt-6.2-sol"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			be, st, sh := newEmptyCodexPhone()
			sh.DraftProviderID, sh.DraftModelID = "claude", "claude-opus-5-6"
			th, _ := st.FindThread("th-1")
			th.ProviderID, th.ModelID = "codex", tc.model
			sh.ActiveTab = TabChat
			sh.openThread(st, "th-1")
			tt := newPhoneTester(t, st, sh)
			sendOnPhone(t, tt, sh)

			be.mu.Lock()
			defer be.mu.Unlock()
			if len(be.sent) != 1 || be.sent[0].ProviderID != "codex" || be.sent[0].ModelID != tc.want {
				t.Fatalf("sent %+v, want codex/%q", be.sent, tc.want)
			}
		})
	}
}

func TestPhoneCaptainOnCodexWithoutModelList(t *testing.T) {
	for _, tc := range []struct {
		name, prefModel, want string
		pick                  bool
	}{
		{"picked over Claude", "claude-opus-5-6", "", true},
		{"saved with a Claude model", "claude-opus-5-6", "", false},
		{"saved with its own model", "gpt-6.2-sol", "gpt-6.2-sol", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			be, st, sh := newEmptyCodexPhone()
			st.SandboxProviders = []protocol.SandboxProviderInfo{{ID: protocol.SandboxProviderBoat, Credentials: protocol.SandboxCredentialStatus{Configured: true}}}
			if !tc.pick {
				st.Preferences.DefaultProviderID, st.Preferences.DefaultModelID = "codex", tc.prefModel
			}
			sh.ActiveTab = TabAgents
			tt := newPhoneTester(t, st, sh)
			tapByLabel(t, tt, "New Captain")
			advanceFrames(tt, 600*time.Millisecond)
			if tc.pick {
				openCaptainModels(t, tt)
				tapByLabel(t, tt, "OpenAI")
				advanceFrames(tt, 200*time.Millisecond)
				tapByLabel(t, tt, "OpenAI Default")
				sh.modelSheetSig.Set(false)
				advanceFrames(tt, time.Second)
			}
			tapByLabel(t, tt, "Launch Captain")
			advanceFrames(tt, time.Second)

			be.mu.Lock()
			defer be.mu.Unlock()
			for _, call := range be.rpcCalls {
				if p, ok := call.Params.(protocol.LaunchStartParams); ok && p.Captain != nil {
					if p.Captain.ProviderID != "codex" || p.Captain.ModelID != tc.want {
						t.Fatalf("started %s/%q, want codex/%q", p.Captain.ProviderID, p.Captain.ModelID, tc.want)
					}
					return
				}
			}
			t.Fatal("no Captain was started")
		})
	}
}
