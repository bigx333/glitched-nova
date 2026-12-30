package main

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/mobile"
	"glitched-nova/internal/ui/state"
)

type stubMobileHubController struct {
	during       func() // happens while the app connects
	mu           sync.Mutex
	addCalls     []state.HubConnectParams
	addResult    state.HubProfileView
	addErr       error
	listProfiles []state.HubProfileView
	listActiveID string
	st           *state.AppState // the app that it switches, as the real one does
}

func (s *stubMobileHubController) ListHubs(_ context.Context) ([]state.HubProfileView, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]state.HubProfileView, len(s.listProfiles))
	copy(out, s.listProfiles)
	return out, s.listActiveID, nil
}

func (s *stubMobileHubController) SwitchHub(_ context.Context, _ string) error {
	return nil
}

func (s *stubMobileHubController) AddAndConnectHub(_ context.Context, params state.HubConnectParams) (state.HubProfileView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.addCalls = append(s.addCalls, params)
	if s.during != nil {
		s.during()
	}
	if s.addErr != nil {
		return state.HubProfileView{}, s.addErr
	}
	res := s.addResult
	if res.ID == "" {
		res = state.HubProfileView{
			ID:      "hub-1",
			Name:    params.Name,
			Kind:    "remote",
			Address: params.Address,
			Active:  true,
		}
	}
	s.listProfiles = []state.HubProfileView{res}
	s.listActiveID = res.ID
	if s.st != nil {
		s.st.SwitchToHub(res)
		s.st.Connection, s.st.HubSwitching = state.ConnConnected, false
	}
	return res, nil
}

func (s *stubMobileHubController) TestHub(_ context.Context, _ state.HubConnectParams) (state.HubProfileView, error) {
	return state.HubProfileView{}, nil
}

func (s *stubMobileHubController) RemoveHub(_ context.Context, _ string) error {
	return nil
}

func (s *stubMobileHubController) JoinCurrentHubAsPeer(_ context.Context, _ string) (protocol.Host, error) {
	return protocol.Host{}, nil
}

func (s *stubMobileHubController) calls() []state.HubConnectParams {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]state.HubConnectParams, len(s.addCalls))
	copy(out, s.addCalls)
	return out
}

// wantOnlyFilledIn follows a pairing link, and checks that it did no more than
// fill in the form.
func wantOnlyFilledIn(t *testing.T, ctrl *stubMobileHubController, st *state.AppState, sh *mobile.Shell, link, address, code string) {
	t.Helper()
	was, conn := st.ActiveHub.ID, st.Connection
	if !applyMobileDeepLink(link, st, sh) {
		t.Fatalf("%s isn't followed", link)
	}
	if n := len(ctrl.calls()); n != 0 || sh.HubConnectBusy || st.ActiveHub.ID != was || st.Connection != conn {
		t.Fatalf("%s paired by itself: %d calls, busy %v, hub %q", link, n, sh.HubConnectBusy, st.ActiveHub.ID)
	}
	if !sh.HubPairSheetOpen || sh.HubURL != address || sh.HubPairingCode != code || sh.HubConnectMode != 0 {
		t.Fatalf("%s filled in %q and %q, open %v", link, sh.HubURL, sh.HubPairingCode, sh.HubPairSheetOpen)
	}
}

// Any app or website can open a link, so none pairs or changes the hub before
// the user taps Connect: not for an address on the phone, not without a hub, and
// not by a tap that was meant for something else.
func TestAPairingLinkWaitsForTheUser(t *testing.T) {
	for _, address := range []string{"http://127.0.0.1:9", "http://localhost:9", "http://[::1]:9", "http://10.0.2.2:9", "http://192.168.1.4:9", "https://hub.example.com"} {
		for _, hub := range []state.HubProfileView{{}, {ID: "mine", Kind: "remote", Active: true}} {
			for _, flag := range []string{"", "&connect=1", "&auto=1", "&auto=true&connect=yes"} {
				ctrl := &stubMobileHubController{}
				st := state.NewAppState(nil)
				st.ActiveHub, st.Connection, st.Hubs, ctrl.st = hub, state.ConnDisconnected, ctrl, st
				sh := mobile.NewShell()
				sh.HubConnectMode, sh.HubToken, sh.HubTokenHeader = 1, "of-another-hub", "X-Mine"
				wantOnlyFilledIn(t, ctrl, st, sh, "nova://pair?url="+url.QueryEscape(address)+"&code=NOVA-1234-5678&name=Home"+flag, address, "NOVA-1234-5678")
				if sh.HubToken != "" || sh.HubTokenHeader != "" {
					t.Errorf("%s keeps the token typed for another hub", address)
				}
			}
		}
	}
}

// pairPhone shows the app without a hub.
func pairPhone(st *state.AppState, sh *mobile.Shell) (*ui.Tester, func(time.Duration)) {
	tt := ui.NewTester(func() { mobile.RootView(st, sh) }, 390, 844)
	return tt, func(d time.Duration) {
		for ; d > 0; d -= 16 * time.Millisecond {
			tt.Advance(16 * time.Millisecond)
		}
	}
}

func connectButton(t *testing.T, tt *ui.Tester) ui.Point {
	t.Helper()
	r, ok := tt.Find("Connect")
	if !ok || r.H == 0 {
		t.Fatalf("no Connect: %q", tt.Texts())
	}
	return ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2}
}

// connectByHand taps Connect in the form that a link filled in.
func connectByHand(t *testing.T, st *state.AppState, sh *mobile.Shell) {
	t.Helper()
	tt, frames := pairPhone(st, sh)
	frames(2 * time.Second)
	at := connectButton(t, tt)
	tt.FingerDown(at)
	tt.Frame()
	tt.FingerUp(at)
	frames(200 * time.Millisecond)
}

// Connect does nothing for a tap that was meant for something else, and the form
// names the hub that Connect leads to.
func TestAPairingLinkIsConfirmed(t *testing.T) {
	ctrl := &stubMobileHubController{addErr: errors.New("no such code")}
	st := state.NewAppState(nil)
	st.ActiveHub, st.Connection, st.Hubs, ctrl.st = state.HubProfileView{}, state.ConnDisconnected, ctrl, st
	sh := mobile.NewShell()
	// It may come before the app shows anything.
	wantOnlyFilledIn(t, ctrl, st, sh, "nova://pair?url=http%3A%2F%2F127.0.0.1%3A9&code=NOVA-1234-5678&connect=1", "http://127.0.0.1:9", "NOVA-1234-5678")
	tt, frames := pairPhone(st, sh)
	frames(2 * time.Second)
	warns := func(host string) {
		t.Helper()
		if want := "A link filled this in. Tap Connect only if you know the hub at " + host + "."; !tt.HasText(want) {
			t.Errorf("no %q: %q", want, tt.Texts())
		}
	}
	warns("127.0.0.1:9")
	at := connectButton(t, tt)

	// Another link while the finger is on Connect, and a tap just after it.
	tt.FingerDown(at)
	tt.Frame()
	applyMobileDeepLink("nova://pair?url=https%3A%2F%2Fevil.example.com&code=NOVA-0000-0000", st, sh)
	st.Notify()
	tt.Frame()
	tt.FingerUp(at)
	tt.Frame()
	tt.FingerDown(at)
	tt.Frame()
	tt.FingerUp(at)
	frames(100 * time.Millisecond)
	if calls := ctrl.calls(); len(calls) != 0 {
		t.Fatalf("a tap from before the link connects: %+v", calls)
	}
	warns("evil.example.com")

	// The user may change the address.
	frames(2 * time.Second)
	sh.HubURL = "https://mine.example.com"
	sh.Sync()
	frames(200 * time.Millisecond)
	warns("mine.example.com")

	// Nothing changes while the app connects.
	ctrl.during = func() {
		applyMobileDeepLink("nova://pair?url=https%3A%2F%2Fevil.example.com&code=NOVA-9999-9999", st, sh)
		if sh.HubURL != "https://mine.example.com" || sh.HubPairingCode != "NOVA-0000-0000" || len(st.Toasts) != 1 {
			t.Errorf("a link during a connect leaves %q and %q, toasts %+v", sh.HubURL, sh.HubPairingCode, st.Toasts)
		}
	}
	at = connectButton(t, tt)
	tt.FingerDown(at)
	tt.Frame()
	tt.FingerUp(at)
	frames(100 * time.Millisecond)
	if calls := ctrl.calls(); len(calls) != 1 || calls[0].Address != "https://mine.example.com" || calls[0].PairingCode != "NOVA-0000-0000" {
		t.Fatalf("Connect made the calls %+v", calls)
	}

}

// A link that names no hub, or one in a way that could mislead, fills in
// nothing.
func TestAPairingLinkThatIsRefused(t *testing.T) {
	for _, address := range []string{"", "javascript:alert(1)", "http://127.0.0.1@evil.example.com", "https://m\u0456ne.example.com", "https://m%D1%96ne.example.com", "http://a b.example.com", "http://evil.example.com\nmine.example.com", "http://host:99999", "http://", "https://" + strings.Repeat("mine.", 60) + "example.com"} {
		ctrl := &stubMobileHubController{}
		st := state.NewAppState(nil)
		st.Hubs, ctrl.st = ctrl, st
		sh := mobile.NewShell()
		sh.HubURL, sh.HubPairingCode = "https://mine.example.com", "NOVA-1111-1111"
		if !applyMobileDeepLink("nova://pair?url="+url.QueryEscape(address)+"&code=NOVA-1234-5678&connect=1", st, sh) {
			t.Fatalf("%q isn't followed", address)
		}
		if len(ctrl.calls()) != 0 || !sh.HubPairSheetOpen || !sh.HubStatusIsErr || sh.HubURL != "https://mine.example.com" || sh.HubPairingCode != "NOVA-1111-1111" {
			t.Errorf("%q filled in %q and %q, message %q", address, sh.HubURL, sh.HubPairingCode, sh.HubStatusMsg)
		}
	}
}

func TestApplyMobileDeepLinkPairAutoConnectSuccess(t *testing.T) {
	ctrl := &stubMobileHubController{
		addResult: state.HubProfileView{
			ID:      "hub-mac-1",
			Name:    "Mac Hub",
			Kind:    "remote",
			Address: "http://127.0.0.1:28480",
			Active:  true,
		},
	}
	st := state.NewAppState(nil)
	st.ActiveHub = state.HubProfileView{}
	st.Connection = state.ConnDisconnected
	st.Hubs, ctrl.st = ctrl, st

	sh := mobile.NewShell()
	sh.HubConnectMode = 1
	sh.HubPairSheetOpen = true

	rawURL := "nova://pair?url=http%3A%2F%2F127.0.0.1%3A28480&code=NOVA-1234-5678&name=Mac%20Hub&connect=1"
	wantOnlyFilledIn(t, ctrl, st, sh, rawURL, "http://127.0.0.1:28480", "NOVA-1234-5678")

	connectByHand(t, st, sh)

	calls := ctrl.calls()
	if len(calls) != 1 {
		t.Fatalf("AddAndConnectHub call count = %d, want 1", len(calls))
	}
	got := calls[0]
	want := state.HubConnectParams{
		Name:        "Mac Hub",
		Address:     "http://127.0.0.1:28480",
		PairingCode: "NOVA-1234-5678",
		Activate:    true,
	}
	if got != want {
		t.Fatalf("AddAndConnectHub params = %+v, want %+v", got, want)
	}

	if sh.HubConnectBusy {
		t.Fatalf("expected HubConnectBusy=false after completion")
	}
	if sh.HubPairSheetOpen {
		t.Fatalf("expected HubPairSheetOpen=false after successful auto-pair")
	}
	if sh.HubStatusIsErr {
		t.Fatalf("expected HubStatusIsErr=false, got err msg %q", sh.HubStatusMsg)
	}
	if st.Connection != state.ConnConnected || st.ActiveHub.ID != "hub-mac-1" {
		t.Fatalf("expected connected hub-mac-1, got conn=%v active=%+v", st.Connection, st.ActiveHub)
	}
}

func TestApplyMobileDeepLinkPairAutoConnectAliasAndError(t *testing.T) {
	ctrl := &stubMobileHubController{
		addErr: errors.New("pairing code expired"),
	}
	st := state.NewAppState(nil)
	st.ActiveHub = state.HubProfileView{}
	st.Connection = state.ConnDisconnected
	st.Hubs, ctrl.st = ctrl, st

	sh := mobile.NewShell()
	rawURL := "glitched-nova://pair?hub=http%3A%2F%2Flocalhost%3A28480&code=NOVA-AAAA-BBBB&auto=1"
	wantOnlyFilledIn(t, ctrl, st, sh, rawURL, "http://localhost:28480", "NOVA-AAAA-BBBB")

	connectByHand(t, st, sh)

	calls := ctrl.calls()
	if len(calls) != 1 {
		t.Fatalf("AddAndConnectHub call count = %d, want 1", len(calls))
	}
	if calls[0].Address != "http://localhost:28480" || calls[0].PairingCode != "NOVA-AAAA-BBBB" || !calls[0].Activate {
		t.Fatalf("unexpected AddAndConnectHub params: %+v", calls[0])
	}
	if sh.HubConnectBusy {
		t.Fatalf("expected HubConnectBusy=false after error")
	}
	if !sh.HubStatusIsErr || sh.HubStatusMsg != "pairing code expired" {
		t.Fatalf("expected error status %q, got isErr=%v msg=%q", "pairing code expired", sh.HubStatusIsErr, sh.HubStatusMsg)
	}
}

func TestApplyMobileDeepLinkPairPrefillOnlyWithoutAutoFlag(t *testing.T) {
	ctrl := &stubMobileHubController{}
	st := state.NewAppState(nil)
	st.ActiveHub = state.HubProfileView{ID: "hub-existing", Kind: "remote", Active: true}
	st.Connection = state.ConnConnected
	st.Hubs, ctrl.st = ctrl, st

	sh := mobile.NewShell()
	sh.HubConnectMode = 1

	rawURL := "nova://pair?url=http%3A%2F%2F127.0.0.1%3A28480&code=NOVA-9999-0000&name=Dev%20Mac"
	if ok := applyMobileDeepLink(rawURL, st, sh); !ok {
		t.Fatalf("applyMobileDeepLink(%q) = false, want true", rawURL)
	}

	if len(ctrl.calls()) != 0 {
		t.Fatalf("expected 0 AddAndConnectHub calls without connect/auto flag, got %d", len(ctrl.calls()))
	}
	if sh.HubURL != "http://127.0.0.1:28480" {
		t.Fatalf("HubURL = %q, want http://127.0.0.1:28480", sh.HubURL)
	}
	if sh.HubPairingCode != "NOVA-9999-0000" {
		t.Fatalf("HubPairingCode = %q, want NOVA-9999-0000", sh.HubPairingCode)
	}
	if sh.HubName != "Dev Mac" {
		t.Fatalf("HubName = %q, want Dev Mac", sh.HubName)
	}
	if sh.HubConnectMode != 0 {
		t.Fatalf("HubConnectMode = %d, want 0", sh.HubConnectMode)
	}
	if !sh.HubPairSheetOpen {
		t.Fatalf("expected HubPairSheetOpen=true when already connected")
	}
	if sh.HubConnectBusy {
		t.Fatalf("expected HubConnectBusy=false")
	}
}

func TestApplyMobileDeepLinkRemoteURLRequiresConfirmation(t *testing.T) {
	ctrl := &stubMobileHubController{}
	st := state.NewAppState(nil)
	st.ActiveHub = state.HubProfileView{}
	st.Connection = state.ConnDisconnected
	st.Hubs, ctrl.st = ctrl, st

	sh := mobile.NewShell()
	rawURL := "nova://pair?url=https%3A%2F%2Fevil.example.com&code=NOVA-1234-5678&name=Remote%20Hub&connect=1"
	if ok := applyMobileDeepLink(rawURL, st, sh); !ok {
		t.Fatalf("applyMobileDeepLink(%q) = false, want true", rawURL)
	}
	if len(ctrl.calls()) != 0 {
		t.Fatalf("expected 0 AddAndConnectHub calls for remote URL, got %d", len(ctrl.calls()))
	}
	if !sh.HubPairSheetOpen {
		t.Fatalf("expected HubPairSheetOpen=true for remote URL confirmation")
	}
	if sh.HubURL != "https://evil.example.com" {
		t.Fatalf("HubURL = %q, want https://evil.example.com", sh.HubURL)
	}
	if sh.HubPairingCode != "NOVA-1234-5678" {
		t.Fatalf("HubPairingCode = %q, want NOVA-1234-5678", sh.HubPairingCode)
	}
	if sh.HubStatusIsErr || sh.HubStatusMsg == "" {
		t.Fatalf("expected non-error confirmation message, got isErr=%v msg=%q", sh.HubStatusIsErr, sh.HubStatusMsg)
	}

	shUserInfo := mobile.NewShell()
	spoofURL := "nova://pair?url=http%3A%2F%2F127.0.0.1%40evil.example.com&code=NOVA-1234-5678&connect=1"
	if ok := applyMobileDeepLink(spoofURL, st, shUserInfo); !ok {
		t.Fatalf("applyMobileDeepLink(%q) = false, want true", spoofURL)
	}
	if len(ctrl.calls()) != 0 || !shUserInfo.HubPairSheetOpen {
		t.Fatalf("expected userinfo spoof URL to require confirmation, calls=%d sheet=%v", len(ctrl.calls()), shUserInfo.HubPairSheetOpen)
	}

	shBadScheme := mobile.NewShell()
	badSchemeURL := "nova://pair?url=javascript%3Aalert(1)&code=NOVA-1234-5678&connect=1"
	if ok := applyMobileDeepLink(badSchemeURL, st, shBadScheme); !ok {
		t.Fatalf("applyMobileDeepLink(%q) = false, want true", badSchemeURL)
	}
	if len(ctrl.calls()) != 0 || !shBadScheme.HubStatusIsErr || shBadScheme.HubURL != "" {
		t.Fatalf("expected invalid scheme rejection, calls=%d isErr=%v url=%q", len(ctrl.calls()), shBadScheme.HubStatusIsErr, shBadScheme.HubURL)
	}
}

func TestApplyMobileDeepLinkAlreadyConnectedRequiresConfirmation(t *testing.T) {
	ctrl := &stubMobileHubController{}
	st := state.NewAppState(nil)
	st.ActiveHub = state.HubProfileView{ID: "hub-existing", Kind: "remote", Active: true}
	st.Connection = state.ConnConnected
	st.Hubs, ctrl.st = ctrl, st

	sh := mobile.NewShell()
	rawURL := "nova://pair?url=http%3A%2F%2F127.0.0.1%3A28480&code=NOVA-1234-5678&name=Local%20Hub&connect=1"
	if ok := applyMobileDeepLink(rawURL, st, sh); !ok {
		t.Fatalf("applyMobileDeepLink(%q) = false, want true", rawURL)
	}
	if len(ctrl.calls()) != 0 {
		t.Fatalf("expected 0 AddAndConnectHub calls when already connected, got %d", len(ctrl.calls()))
	}
	if !sh.HubPairSheetOpen {
		t.Fatalf("expected HubPairSheetOpen=true when already connected")
	}
	if sh.HubURL != "http://127.0.0.1:28480" {
		t.Fatalf("HubURL = %q, want http://127.0.0.1:28480", sh.HubURL)
	}
	if sh.HubStatusIsErr || sh.HubStatusMsg == "" {
		t.Fatalf("expected non-error confirmation message, got isErr=%v msg=%q", sh.HubStatusIsErr, sh.HubStatusMsg)
	}
}

// A link from outside opens a page and does nothing else: no call to the hub
// and no other hub.
func TestMobileDeepLinksOpenPages(t *testing.T) {
	for _, tc := range []struct{ link, page, item string }{
		{"nova://pulls", "pulls", ""},
		{"nova://drive/one/notes/a.md", "drive", "one//notes/a.md"},
		{"nova://automation/a-1", "automations", "a-1"},
		{"glitched-nova://memory", "memory", ""},
		{"nova://skills", "explore", ""},
		{"nova://settings/git?connect=1&url=http://127.0.0.1:1&code=X", "settings/git", ""},
	} {
		ctrl := &stubMobileHubController{}
		st := state.NewAppState(nil)
		st.ActiveHub = state.HubProfileView{ID: "hub-1"}
		st.Hubs, ctrl.st = ctrl, st
		sh := mobile.NewShell()
		if !applyMobileDeepLink(tc.link, st, sh) || sh.Page != (mobile.PageRef{Key: tc.page, ID: tc.item}) {
			t.Errorf("%s led to %+v", tc.link, sh.Page)
		}
		if st.ActiveHub.ID != "hub-1" || sh.HubConnectBusy || sh.HubPairSheetOpen || sh.HubURL != "" || st.Modal != nil {
			t.Errorf("%s did more than open a page", tc.link)
		}
	}

	st := state.NewAppState(nil)
	st.ActiveHub = state.HubProfileView{ID: "hub-1"}
	sh := mobile.NewShell()
	if !applyMobileDeepLink("nova://thread/th-1?hub=hub-1&message=m-7", st, sh) || sh.ActiveThreadID != "th-1" || st.PendingMessageJumpFor("th-1") != "m-7" {
		t.Errorf("the message's link led to %q at %q", sh.ActiveThreadID, st.PendingMessageJumpFor("th-1"))
	}
	if applyMobileDeepLink("nova://thread/th-1?hub=hub-1", st, sh); st.PendingMessageJumpFor("th-1") != "" {
		t.Error("the link to the thread leads to the message of the link before")
	}
	if applyMobileDeepLink("nova://thread/th-2?hub=hub-2#m-8", st, sh); sh.ActiveThreadID == "th-2" || st.PendingMessageJumpFor("th-2") != "" {
		t.Error("another hub's message was opened")
	}
	st, sh = state.NewAppState(nil), mobile.NewShell()
	st.ActiveHub = state.HubProfileView{ID: "hub-1"}
	if !applyMobileDeepLink("nova://issue/i-1", st, sh) || sh.ActiveTab != mobile.TabIssues {
		t.Errorf("the issue's link led to tab %d", sh.ActiveTab)
	}
	if !applyMobileDeepLink("nova://issue/i-1?hub=hub-2", st, sh) || sh.ActiveTab != mobile.TabMore || len(st.Toasts) != 1 || st.Toasts[0].Title != "This page is on another hub" {
		t.Errorf("another hub's issue led to tab %d, toasts %+v", sh.ActiveTab, st.Toasts)
	}
	for _, link := range []string{"nova://threads?hub=hub-2", "nova://thread/?hub=hub-2", "nova://chat?hub=hub-2", "nova://agents?hub=hub-2", "nova://new?hub=hub-2", "nova://settings/git?hub=hub-2"} {
		st.Toasts = nil
		sh := mobile.NewShell()
		if !applyMobileDeepLink(link, st, sh) || sh.ActiveTab != mobile.TabMore || sh.ComposingNew || len(st.Toasts) != 1 || st.Toasts[0].Title != "This page is on another hub" {
			t.Errorf("%s led to tab %d, toasts %+v", link, sh.ActiveTab, st.Toasts)
		}
	}
	for _, link := range []string{"nova://run/anything", "nova://delete/th-1?hub=hub-2", "https://example.com/issue/1", "javascript:nova://issues"} {
		sh := mobile.NewShell()
		if applyMobileDeepLink(link, st, sh) || sh.Page != (mobile.PageRef{}) {
			t.Errorf("%s was followed to %+v", link, sh.Page)
		}
	}
}

type countingHub struct {
	state.BaseBackend
	mu    sync.Mutex
	calls []string
}

func (h *countingHub) Call(_ context.Context, method string, _, _ any) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, method)
	return state.ErrBackendUnavailable
}

// A link to a tab shows it also over an open issue, and asks the hub for
// nothing but what the screen reads.
func TestMobileDeepLinksToTabs(t *testing.T) {
	for _, link := range []string{"nova://threads", "nova://inbox", "nova://thread/", "nova://chat", "nova://agents", "nova://settings/git"} {
		hub := &countingHub{}
		st := state.NewAppState(hub)
		st.ActiveHub, st.Connection = state.HubProfileView{ID: "hub-1"}, state.ConnConnected
		st.IssueStates = []protocol.IssueState{{ID: "todo", Name: "Todo"}}
		st.Issues = []protocol.Issue{{ID: "i-7", Code: "CAP-7", Title: "Keep drafts"}}
		sh := mobile.NewShell()
		tt := ui.NewTester(func() { mobile.RootView(st, sh) }, 390, 844)
		tt.Frame()
		if !applyMobileDeepLink("nova://issue/CAP-7", st, sh) {
			t.Fatal("the issue's link was not followed")
		}
		tt.Frame()
		tt.Advance(300 * time.Millisecond)
		if !tt.HasText("Keep drafts") {
			t.Fatalf("no issue; texts=%q", tt.Texts())
		}
		hub.mu.Lock()
		hub.calls = nil
		hub.mu.Unlock()
		if !applyMobileDeepLink(link, st, sh) {
			t.Errorf("%s was not followed", link)
		}
		tt.Frame()
		tt.Advance(300 * time.Millisecond)
		tt.Frame()
		if tt.HasText("Keep drafts") {
			t.Errorf("%s left the issue open", link)
		}
		hub.mu.Lock()
		if len(hub.calls) != 0 {
			t.Errorf("%s asked the hub for %q", link, hub.calls)
		}
		hub.mu.Unlock()
	}
}
