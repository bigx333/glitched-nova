package pages_test

import (
	"errors"
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/pages"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

func TestBoatSignInRecovery(t *testing.T) {
	b := newRecordingBackend()
	b.boatOAuthStartRes = &protocol.SandboxOAuthStatusResult{
		Mode: "claim", FlowID: 1, Pending: true, UserCode: "012345", VerificationURI: "https://boat.dev/claim",
	}
	st := seedPagesTestStateWithBackend(b)
	st.SandboxProviders = []protocol.SandboxProviderInfo{{ID: protocol.SandboxProviderBoat, Available: true}}
	pg := pages.NewPages()
	pg.Settings.DevicesFetched = true
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices"})
	tt := ui.NewTester(func() { shell.RootView(st, pg.RouteRenderer()) }, 1400, 1200)
	tt.Frame()
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatalf("%s: %v; texts=%q", label, err, tt.Texts())
		}
		tt.Frame()
	}
	click("Sign in to boat.dev")
	tt.Resize(900, 600)
	tt.Frame()
	tt.Type("alex@example.com")
	click("Get code")
	for _, dark := range []bool{true, false} {
		tt.SetDark(dark)
		tt.Frame()
		labels := []string{"Copy Boat code", "Cancel Boat sign-in", "Copy code & open browser"}
		boxes := toolbarBoxes(t, tt, labels)
		assertToolbarFits(t, "Boat code", 900, labels, boxes)
		for _, box := range boxes {
			if box.Y < 0 || box.Y+box.H > 600 {
				t.Errorf("code control clipped: %+v", box)
			}
		}
	}

	tt.FailClipboard(errors.New("clipboard unavailable"))
	click("Copy code & open browser")
	if len(tt.OpenedURLs()) != 0 || !tt.HasText("012 345") || !tt.HasText("Open sign-in page") {
		t.Fatal("a failed copy should leave the code visible with a manual browser action")
	}
	tt.FailOpenURL(errors.New("no browser"))
	click("Open sign-in page")
	if !tt.HasText("Couldn’t open your browser. Check your default browser and try again.") {
		t.Fatal("expected the browser error alongside the active code")
	}
	tt.FailOpenURL(nil)
	click("Open sign-in page")
	if !tt.HasText("Waiting for approval on boat.dev…") || len(b.callsFor(protocol.MethodSandboxOAuthStart)) != 1 {
		t.Fatal("opening the page again must keep the same code")
	}
	click("Cancel Boat sign-in")
	if !b.hasCall(protocol.MethodSandboxOAuthDisconnect) || !tt.HasText("Get code") || tt.HasText("012 345") {
		t.Fatal("cancel should stop the pending attempt and return to email")
	}

	b.boatOAuthStartRes.FlowID++
	click("Get code")
	st.SandboxProviders[0].Credentials = protocol.SandboxCredentialStatus{OAuthFlowID: 2, OAuthError: "Code expired"}
	st.Touch(state.DomainData)
	tt.Frame()
	if !tt.HasText("Code expired") || !tt.HasText("Get code") || tt.HasText("012 345") {
		t.Fatal("expiry should remove the code and keep the email ready for retry")
	}
	b.boatOAuthStartRes.FlowID++
	click("Get code")
	if !tt.HasText("012 345") {
		t.Fatal("retry should ignore the previous attempt’s error")
	}
	st.ResetForHubSwitch()
	if pg.Settings.BoatChallenge.Peek() != nil {
		t.Fatal("the sign-in goes on until a page is opened")
	}
	tt.Frame()
	if pg.Settings.BoatChallenge.Peek() != nil || pg.Settings.BoatOAuthEmail.Peek() != "" || tt.HasText("012 345") {
		t.Fatal("a hub switch must drop the previous sign-in")
	}
	if len(tt.Untracked())+len(tt.StaticEffects())+len(tt.OwnedWrites()) != 0 {
		t.Fatalf("unexpected reactive warnings: %v %v %v", tt.Untracked(), tt.StaticEffects(), tt.OwnedWrites())
	}
}
