package sandbox

import (
	"net/http"
	"strings"
	"testing"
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
