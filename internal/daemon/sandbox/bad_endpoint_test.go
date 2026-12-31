package sandbox

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

// The address can have a login in its query, and the error of a start is stored.
func TestABadEndpointIsNotInTheError(t *testing.T) {
	for _, address := range []string{"https://relay.example:port/?login=made-up", "https://relay example/?login=made-up", "https://relay.example/%zz?login=made-up"} {
		err := probeHTTPHealthz(t.Context(), http.DefaultClient, EndpointInfo{HTTPURL: address})
		if err == nil || !strings.Contains(err.Error(), "address that can't be used") || strings.Contains(err.Error(), "relay") || strings.Contains(err.Error(), "made-up") {
			t.Errorf("%s: %v", address, err)
		}
	}
}

// A provider's address that the user set can have a login in its query too.
func TestAProviderCallKeepsTheQueryOutOfItsError(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	for address, why := range map[string]string{srv.URL + "/api?login=made-up": "connection refused", "https://relay.example:port/?login=made-up": "invalid port"} {
		_, _, err := doJSONRequest(t.Context(), nil, protocol.SandboxProviderBoat, http.MethodPost, address+"/sandboxes", nil, nil, nil)
		if err == nil || !strings.Contains(err.Error(), why) || strings.Contains(err.Error(), "made-up") {
			t.Errorf("%s: %v", address, err)
		}
	}
	if err := downloadVerifiedFile(t.Context(), nil, srv.URL+"/lib?login=made-up", "", filepath.Join(t.TempDir(), "lib"), 0o600); err == nil || strings.Contains(err.Error(), "made-up") {
		t.Errorf("a download: %v", err)
	}
}
