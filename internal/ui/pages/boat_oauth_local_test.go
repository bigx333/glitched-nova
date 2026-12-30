package pages

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func TestBoatDelayedClientStatusRespectsEmailEdits(t *testing.T) {
	ss := newSettingsPageState()
	ss.BoatOAuthEmail.Set("previous@boat.test")
	configured := ui.NewSignal(false)
	tt := ui.NewTester(func() {
		ss.renderBoatEmail(state.NewAppState(nil), configured, func() {}, func() {})
	}, 432, 400)
	t.Cleanup(tt.Close)
	tt.Frame()
	configured.Set(true)
	tt.Frame()
	if !tt.HasText("Continue in browser") {
		t.Fatal("a prefilled address must not override the hub's browser sign-in")
	}
	configured.Set(false)
	tt.Frame()
	tt.Type("x")
	configured.Set(true)
	tt.Frame()
	if !tt.HasText("Get code") {
		t.Fatal("a late status response must not replace an email being edited")
	}
}

func TestBoatLocalOAuthListenerPinsClientAndRejectsHubSwitch(t *testing.T) {
	// 1. Hub switch with same mutable backend wrapper (mirrors cmd/nova clientBackend.SetClient):
	// callback arriving after hub switch returns 409 and calls neither hub client.
	cliA := &innerRPCCounter{}
	cliB := &innerRPCCounter{}
	wrapper := &swappableBackendWrapper{inner: cliA}

	st := state.NewAppState(wrapper)
	ss := newSettingsPageState()
	ss.boatOAuthFlowID = 1

	startEpoch := st.HubEpoch()
	pinned := pinBackendCall(st.Backend)
	redirectURI, listener, err := startBoatLocalOAuthListener(st, ss, startEpoch, ss.boatOAuthFlowID, pinned)
	if err != nil {
		t.Fatalf("startBoatLocalOAuthListener: %v", err)
	}
	defer listener.stop()

	wrapper.setInner(cliB)
	st.ResetForHubSwitch()

	resp, err := http.Get(redirectURI + "?code=late_code&state=hub_a_state")
	if err != nil {
		t.Fatalf("GET callback after hub switch: %v", err)
	}
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 Conflict when callback arrives after hub switch, got %d", resp.StatusCode)
	}
	if cliA.calls != 0 || cliB.calls != 0 {
		t.Fatalf("expected no sandbox.oauthComplete RPC after hub switch (hubA=%d hubB=%d)", cliA.calls, cliB.calls)
	}

	// 2. Client swap on the SAME wrapper before HubEpoch advances (race window):
	// pinned RPC caller must still target the initiating client (cliA), never cliB.
	cliA2 := &innerRPCCounter{}
	cliB2 := &innerRPCCounter{}
	wrapper2 := &swappableBackendWrapper{inner: cliA2}
	st2 := state.NewAppState(wrapper2)
	ss2 := newSettingsPageState()
	ss2.boatOAuthFlowID = 2

	epoch2 := st2.HubEpoch()
	pinned2 := pinBackendCall(st2.Backend)
	redirectURI2, listener2, err := startBoatLocalOAuthListener(st2, ss2, epoch2, ss2.boatOAuthFlowID, pinned2)
	if err != nil {
		t.Fatalf("startBoatLocalOAuthListener(2): %v", err)
	}
	defer listener2.stop()

	// Swap underlying client inside the same wrapper without bumping HubEpoch yet.
	wrapper2.setInner(cliB2)

	resp2, err := http.Get(redirectURI2 + "?code=race_code&state=hub_a_state")
	if err != nil {
		t.Fatalf("GET callback during client swap: %v", err)
	}
	_ = resp2.Body.Close()

	if cliA2.calls != 1 || cliB2.calls != 0 {
		t.Fatalf("expected pinned callback to hit initiating client only (cliA=%d cliB=%d)", cliA2.calls, cliB2.calls)
	}
}

func TestPrepareBoatDesktopOAuthStartBindsCallbackForRemoteHubPKCE(t *testing.T) {
	st := state.NewAppState(nil)
	ss := newSettingsPageState()
	ss.boatOAuthFlowID = 1

	statusCalls := 0
	pinnedPKCE := func(_ context.Context, method string, _ any, result any) error {
		if method == protocol.MethodSandboxOAuthStatus {
			statusCalls++
			if dst, ok := result.(*protocol.SandboxOAuthStatusResult); ok {
				*dst = protocol.SandboxOAuthStatusResult{
					ProviderID:       protocol.SandboxProviderBoat,
					ClientConfigured: true,
				}
			}
		}
		return nil
	}

	// Remote hub has BOAT_OAUTH_CLIENT_ID configured (ClientConfigured=true) and
	// user leaves both ClientID and Email blank -> desktop must bind local loopback callback.
	mode, email, redirectURI, ln, err := prepareBoatDesktopOAuthStart(
		context.Background(), st, ss, st.HubEpoch(), ss.boatOAuthFlowID, pinnedPKCE,
		"", "", "old@boat.test", true,
	)
	if err != nil {
		t.Fatalf("prepareBoatDesktopOAuthStart(PKCE): %v", err)
	}
	if ln != nil {
		defer ln.stop()
	}
	if statusCalls != 1 || mode != "pkce" || email != "" || redirectURI == "" || ln == nil {
		t.Fatalf("expected PKCE local callback for remote-hub client_id: statusCalls=%d mode=%q email=%q redirectURI=%q ln=%v", statusCalls, mode, email, redirectURI, ln != nil)
	}

	// When user provides an email (with no explicit client_id), clientless claim
	// mode skips status lookup and binds no local loopback callback.
	statusCalls = 0
	mode2, email2, redirectURI2, ln2, err := prepareBoatDesktopOAuthStart(
		context.Background(), st, ss, st.HubEpoch(), ss.boatOAuthFlowID, pinnedPKCE,
		"", "user@boat.test", "", true,
	)
	if err != nil {
		t.Fatalf("prepareBoatDesktopOAuthStart(claim): %v", err)
	}
	if statusCalls != 0 || mode2 != "claim" || email2 != "user@boat.test" || redirectURI2 != "" || ln2 != nil {
		t.Fatalf("expected clientless mode with no local callback: statusCalls=%d mode=%q email=%q redirectURI=%q ln=%v", statusCalls, mode2, email2, redirectURI2, ln2 != nil)
	}
}

type innerRPCCounter struct {
	mu    sync.Mutex
	calls int
}

func (c *innerRPCCounter) call(_ context.Context, method string, _ any, _ any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if method == protocol.MethodSandboxOAuthComplete {
		c.calls++
	}
	return nil
}

type swappableBackendWrapper struct {
	state.BaseBackend
	mu    sync.RWMutex
	inner *innerRPCCounter
}

func (w *swappableBackendWrapper) setInner(c *innerRPCCounter) {
	w.mu.Lock()
	w.inner = c
	w.mu.Unlock()
}

func (w *swappableBackendWrapper) Call(ctx context.Context, method string, params any, result any) error {
	w.mu.RLock()
	cur := w.inner
	w.mu.RUnlock()
	return cur.call(ctx, method, params, result)
}

func (w *swappableBackendWrapper) PinCall() func(context.Context, string, any, any) error {
	w.mu.RLock()
	pinned := w.inner
	w.mu.RUnlock()
	return func(ctx context.Context, method string, params any, result any) error {
		return pinned.call(ctx, method, params, result)
	}
}
