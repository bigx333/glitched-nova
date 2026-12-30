package mobile

import (
	"testing"

	"glitched-nova/internal/protocol"
)

// A permission card shows all that the request says, and each button gives the
// answer that it gives on the desktop.
func TestMobilePermissionCardAnswers(t *testing.T) {
	for button, want := range map[string]protocol.RuntimeRequestResolution{
		"Allow once":   {Decision: "allow"},
		"Always allow": {Decision: "always", RulePattern: "Bash"},
		"Deny":         {Decision: "deny"},
		"Later":        {Decision: "later"},
	} {
		for _, once := range []bool{false, true} {
			if once && button == "Always allow" {
				continue
			}
			be := &mockMobileBackend{}
			st := seededAppState(be, &mockMobileHubs{})
			st.ActiveRequests["th-1"] = []protocol.RuntimeRequest{{ID: "r1", ThreadID: "th-1", Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending,
				Title: "Allow Bash", ToolName: "Bash", Description: "Paints the shed.", Command: "make paint", TargetPath: "/srv/shed", OnceOnly: once}}
			sh := NewShell()
			sh.MessagesLoaded["th-1"] = true
			tt := newPhoneTester(st, sh)
			tt.Resize(320, 640)
			sh.openThread(st, "th-1")
			tt.Frame()
			tt.Frame()
			for _, text := range []string{"Paints the shed.", "make paint", "Target: /srv/shed"} {
				if !tt.HasText(text) {
					t.Fatalf("the card doesn't say %q; texts=%q", text, tt.Texts())
				}
			}
			if at := findRect(t, tt, button); at.H < HitMin || at.X < 0 || at.X+at.W > 320 {
				t.Errorf("%s at %+v is too small or outside", button, at)
			}
			tapByLabel(t, tt, button)
			tt.Frame()
			be.mu.Lock()
			if len(be.resolved) != 1 || be.resolved[0].Resolution.Decision != want.Decision || be.resolved[0].Resolution.RulePattern != want.RulePattern {
				t.Errorf("%s answers %+v", button, be.resolved)
			}
			be.mu.Unlock()
			status := protocol.RequestStatusResolved
			if button == "Later" {
				status = protocol.RequestStatusDismissed
			}
			if req := st.ActiveRequests["th-1"][0]; req.Status != status {
				t.Errorf("after %s the request is %s", button, req.Status)
			}
		}
	}
}

func TestMobileSecretsGoToTheThreadOrTheProject(t *testing.T) {
	for button, want := range map[string]protocol.EnvVarScope{"Save to Thread": protocol.EnvScopeThread, "Save to Project": protocol.EnvScopeProject} {
		be := &mockMobileBackend{}
		st := seededAppState(be, &mockMobileHubs{})
		st.ActiveRequests["th-1"] = []protocol.RuntimeRequest{{ID: "r1", ThreadID: "th-1", Kind: protocol.RequestKindEnvRequest, Status: protocol.RequestStatusPending, Title: "Keys",
			EnvFields: []protocol.EnvRequestField{{Key: "API_KEY", Required: true}, {Key: "REGION"}}}}
		sh := NewShell()
		sh.MessagesLoaded["th-1"] = true
		tt := newPhoneTester(st, sh)
		tt.Resize(320, 640)
		sh.openThread(st, "th-1")
		tt.Frame()
		tt.Frame()
		if a, ok := tt.AccessNamed(button); !ok || !a.Disabled {
			t.Errorf("%s is on without the value that is needed", button)
		}
		sh.envDraftSig("th-1/r1:API_KEY", "").Set("k")
		tt.Frame()
		if at := findRect(t, tt, button); at.H < HitMin || at.X < 0 || at.X+at.W > 320 {
			t.Errorf("%s at %+v is too small or outside", button, at)
		}
		tapByLabel(t, tt, button)
		tt.Frame()
		be.mu.Lock()
		if len(be.resolved) != 1 || be.resolved[0].Resolution.EnvScope != want || len(be.resolved[0].Resolution.EnvValues) != 1 {
			t.Errorf("%s answers %+v", button, be.resolved)
		}
		be.mu.Unlock()
	}
}
