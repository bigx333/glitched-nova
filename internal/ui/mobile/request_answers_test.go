package mobile

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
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
			messagesLoaded(st, sh, "th-1")
			tt := newPhoneTester(t, st, sh)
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
			advanceFrames(tt, stopGuard+50*time.Millisecond)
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
		messagesLoaded(st, sh, "th-1")
		tt := newPhoneTester(t, st, sh)
		tt.Resize(320, 844)
		sh.openThread(st, "th-1")
		tt.Frame()
		tt.Frame()
		if a, ok := tt.AccessNamed(button); !ok || !a.Disabled {
			t.Errorf("%s is on without the value that is needed", button)
		}
		field, ok := tt.AccessByRole(ui.RoleTextField, "API_KEY")
		if !ok {
			t.Fatal("missing API_KEY input")
		}
		tapRect(tt, field.Bounds)
		tt.Compose("k", 1)
		tt.Frame()
		if at := findRect(t, tt, button); at.H < HitMin || at.X < 0 || at.X+at.W > 320 {
			t.Errorf("%s at %+v is too small or outside", button, at)
		}
		advanceFrames(tt, stopGuard+50*time.Millisecond)
		tapByLabel(t, tt, button)
		tt.Frame()
		be.mu.Lock()
		if len(be.resolved) != 1 || be.resolved[0].Resolution.EnvScope != want || len(be.resolved[0].Resolution.EnvValues) != 1 || be.resolved[0].Resolution.EnvValues["API_KEY"] != "k" {
			t.Errorf("%s answers %+v", button, be.resolved)
		}
		be.mu.Unlock()
	}
}

// Before the values are saved, the card says who can read the file, right above
// the buttons, and doesn't say that no agent can.
func TestMobileSecretsCardNamesTheFile(t *testing.T) {
	for _, file := range []string{"", ".env.local"} {
		st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
		req := protocol.RuntimeRequest{ID: "r1", ThreadID: "th-1", Kind: protocol.RequestKindEnvRequest, Status: protocol.RequestStatusPending, Title: "Keys",
			EnvFile: file, EnvFields: []protocol.EnvRequestField{{Key: "API_KEY"}, {Key: "REGION"}}}
		st.ActiveRequests["th-1"] = []protocol.RuntimeRequest{req}
		sh := NewShell()
		messagesLoaded(st, sh, "th-1")
		tt := newPhoneTester(t, st, sh)
		sh.openThread(st, "th-1")
		tt.Frame()
		tt.Frame()
		if tt.HasText("Values are never exposed to the model.") != (file == "") {
			t.Errorf("file %q: texts=%q", file, tt.Texts())
		}
		if file == "" {
			continue
		}
		note, save := findRect(t, tt, state.SecretNote(req, false)), findRect(t, tt, "Save to Thread")
		if gap := save.Y - note.Y - note.H; gap < 0 || gap > 24 {
			t.Errorf("the note at %+v is not right above the buttons at %+v", note, save)
		}
	}
}

// The second tap of a double tap comes when the next card is in the place of
// the one that the first tap answered.
func TestMobileDoubleTapAnswersOneCard(t *testing.T) {
	for kind, button := range map[protocol.RuntimeRequestKind]string{protocol.RequestKindPermission: "Allow once", protocol.RequestKindEnvRequest: "Save to Thread", protocol.RequestKindClarify: "Dismiss"} {
		be := &mockMobileBackend{}
		st := seededAppState(be, &mockMobileHubs{})
		for _, id := range []string{"r1", "r2", "r3"} {
			st.ActiveRequests["th-1"] = append(st.ActiveRequests["th-1"], protocol.RuntimeRequest{ID: id, ThreadID: "th-1", Kind: kind, Status: protocol.RequestStatusPending, Title: "Card", Command: "make",
				EnvFields: []protocol.EnvRequestField{{Key: "REGION"}}})
		}
		sh := NewShell()
		messagesLoaded(st, sh, "th-1")
		tt := newPhoneTester(t, st, sh)
		sh.openThread(st, "th-1")
		tt.Frame()
		advanceFrames(tt, stopGuard+50*time.Millisecond)
		answers := func() int {
			be.mu.Lock()
			defer be.mu.Unlock()
			return len(be.resolved)
		}
		at := findRect(t, tt, button)
		tapRect(tt, at)
		advanceFrames(tt, 150*time.Millisecond)
		tapRect(tt, at)
		tt.Frame()
		if n := answers(); n != 1 {
			t.Errorf("%s: a double tap gave %d answers", kind, n)
		}
		// Nor does one count that starts too soon and is held.
		finger := ui.Point{X: at.X + at.W/2, Y: at.Y + at.H/2}
		tt.FingerDown(finger)
		advanceFrames(tt, stopGuard)
		tt.FingerUp(finger)
		tt.Frame()
		if n := answers(); n != 1 {
			t.Errorf("%s: a tap that started too soon counts: %d answers", kind, n)
		}
		tapRect(tt, findRect(t, tt, button))
		tt.Frame()
		if n := answers(); n != 2 {
			t.Errorf("%s: %d answers after a tap on the next card", kind, n)
		}
	}
}

// What was typed goes with its hub on any page, not only once a chat opens.
func TestMobileSecretGoesWithItsHub(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	sh := NewShell()
	tt := newPhoneTester(t, st, sh)
	sh.ActiveThreadID, sh.ActiveTab = "", TabMore
	sh.touch()
	tt.Frame()
	sh.envDraftSig("th-1/r1:API_KEY", "").Set("of-hub-a")
	*sh.envDraftPtr("th-1/r1:API_KEY", "") = "of-hub-a"
	sh.EnvRevealed["th-1/r1:API_KEY"] = true
	*sh.clarifyOtherPtr("th-1/r2:q") = "an answer"
	st.Touch(state.DomainData)
	tt.Frame()
	if len(sh.EnvDrafts) != 1 {
		t.Fatal("the draft goes without a switch")
	}
	st.ResetForHubSwitch()
	st.Touch(state.DomainData)
	tt.Frame()
	if n := len(sh.EnvDrafts) + len(sh.envDraftSigs) + len(sh.EnvRevealed) + len(sh.ClarifyOther); n != 0 {
		t.Errorf("%d things typed on the other hub are still there", n)
	}
}

// Two hubs can have the same thread and request, as after a restored backup.
func TestMobileSecretStaysOnItsHub(t *testing.T) {
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	th := st.Threads[0]
	ask := func() {
		st.Threads = []protocol.Thread{th}
		st.ActiveRequests["th-1"] = []protocol.RuntimeRequest{{ID: "r1", ThreadID: "th-1", Kind: protocol.RequestKindEnvRequest, Status: protocol.RequestStatusPending, Title: "Keys",
			EnvFile: ".env.local", EnvFields: []protocol.EnvRequestField{{Key: "API_KEY", Required: true, Secret: true}}}}
		st.Touch(state.DomainThreads, state.DomainData)
	}
	ask()
	sh := NewShell()
	messagesLoaded(st, sh, "th-1")
	tt := newPhoneTester(t, st, sh)
	sh.openThread(st, "th-1")
	tt.Frame()
	if !strings.Contains(strings.Join(tt.Texts(), "\n"), "file .env.local in the thread's folder. Other threads that work in that folder can read it.") {
		t.Errorf("the card doesn't say who can read the file; texts=%q", tt.Texts())
	}
	tapByLabel(t, tt, "Show API_KEY")
	sh.envDraftSig("th-1/r1:API_KEY", "").Set("of-hub-a")
	tt.Frame()

	st.ResetForHubSwitch()
	ask() // in the same frame
	tt.Frame()
	tt.Frame()
	if got := sh.envDraftSig("th-1/r1:API_KEY", "").Peek(); got != "" || sh.EnvRevealed["th-1/r1:API_KEY"] {
		t.Errorf("the other hub's card has %q, revealed %v", got, sh.EnvRevealed["th-1/r1:API_KEY"])
	}
	if a, ok := tt.AccessNamed("Save to Thread"); ok && !a.Disabled {
		t.Error("the other hub's card can be saved")
	}
	for _, text := range tt.Texts() {
		if strings.Contains(text, "of-hub-a") {
			t.Error("the other hub's card shows the secret")
		}
	}
}
