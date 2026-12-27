package sandbox

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// slowBoat gives new tokens, but holds its answer until release is closed.
func slowBoat(t *testing.T) (reg *Registry, asked, release chan struct{}) {
	t.Helper()
	asked, release = make(chan struct{}, 1), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- struct{}{}
		<-release
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "new-access", "refresh_token": "new-refresh", "expires_in": 3600})
	}))
	t.Cleanup(srv.Close)
	secrets := NewSecretStore(t.TempDir())
	reg = NewRegistry(secrets, NewBoatAdapter())
	if err := secrets.Set(protocol.SandboxProviderBoat, map[string]string{
		CredAuthMethod: "oauth", CredAccessToken: "old-access", CredRefreshToken: "old-refresh", CredOAuthClientID: "client",
		CredBaseURL: srv.URL, CredTokenExpiresAt: time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
	return reg, asked, release
}

func TestBoatRenewalIsKeptWhenTheCallerLeaves(t *testing.T) {
	reg, asked, release := slowBoat(t)
	ctx, cancel := context.WithCancel(t.Context())
	creds, _ := reg.secrets.Get(protocol.SandboxProviderBoat)
	done := make(chan struct{})
	go func() { _, _ = reg.boatOAuth.EnsureFreshCreds(ctx, creds); close(done) }()
	<-asked
	cancel()
	time.Sleep(50 * time.Millisecond)
	close(release)
	<-done
	if got, _ := reg.secrets.Get(protocol.SandboxProviderBoat); got[CredRefreshToken] != "new-refresh" || got[CredOAuthRevoked] != "" {
		t.Errorf("the new tokens are lost: %v", got)
	}
}

func TestDeletedBoatCredentialsStayDeleted(t *testing.T) {
	reg, asked, release := slowBoat(t)
	creds, _ := reg.secrets.Get(protocol.SandboxProviderBoat)
	renewed, deleted := make(chan struct{}), make(chan error, 1)
	go func() { _, _ = reg.boatOAuth.EnsureFreshCreds(context.Background(), creds); close(renewed) }()
	<-asked
	go func() { deleted <- reg.DeleteCredentials(protocol.SandboxProviderBoat) }()
	time.Sleep(50 * time.Millisecond)
	close(release)
	<-renewed
	if err := <-deleted; err != nil {
		t.Fatal(err)
	}
	if got, _ := reg.secrets.Get(protocol.SandboxProviderBoat); got[CredAccessToken] != "" || got[CredRefreshToken] != "" {
		t.Errorf("deleted credentials came back: %v", got)
	}
}
