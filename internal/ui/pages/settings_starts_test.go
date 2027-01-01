package pages_test

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/pages"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

func TestStartsLeftInSettings(t *testing.T) {
	b := newRecordingBackend()
	wallet := 4.2
	b.sandboxAccount = protocol.SandboxAccount{StartsPerDay: 200, StartsLeft: 37, WalletDollars: &wallet}
	st := seedPagesTestStateWithBackend(b)
	st.SandboxProviders = []protocol.SandboxProviderInfo{{ID: protocol.SandboxProviderBoat, Available: true, Credentials: protocol.SandboxCredentialStatus{Configured: true}}}
	pg := pages.NewPages()
	pg.Settings.DevicesFetched = true
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices"})
	tt := ui.NewTester(func() { shell.RootView(st, pg.RouteRenderer()) }, 1100, 1600)
	t.Cleanup(tt.Close)
	tt.Frame()
	tt.Frame()
	if !tt.HasText("37 of 200 starts left today · Wallet $4.20") {
		t.Fatalf("no starts: %q", tt.Texts())
	}
	hint := func() bool { return strings.Contains(strings.Join(tt.Texts(), "\n"), "Only 37 of 200 boat.dev starts") }
	if hint() {
		t.Error("a hint without a chosen time")
	}
	for _, c := range []struct {
		label string
		hint  bool
		patch string
	}{{"15 min", true, `15`}, {"60 min", false, `60`}, {"5 min", true, `5`}, {"Auto", false, `null`}} {
		if err := tt.Click(c.label); err != nil {
			t.Fatalf("%s: %v", c.label, err)
		}
		tt.Frame()
		tt.Frame()
		if hint() != c.hint {
			t.Errorf("%s: hint %v", c.label, !c.hint)
		}
		calls := b.callsFor(protocol.MethodSettingsUpdate)
		if len(calls) == 0 || !strings.Contains(string(calls[len(calls)-1].Params.(protocol.SettingsUpdateParams).Patch), `"sandboxAutoSleepMinutes":`+c.patch) {
			t.Errorf("%s was saved as %+v", c.label, calls)
		}
	}
	if st.Preferences.SandboxAutoSleepChosen() {
		t.Error("Auto left a time")
	}
	if len(tt.Untracked())+len(tt.StaticEffects())+len(tt.OwnedWrites()) != 0 {
		t.Errorf("reactive warnings: %v %v %v", tt.Untracked(), tt.StaticEffects(), tt.OwnedWrites())
	}
}
