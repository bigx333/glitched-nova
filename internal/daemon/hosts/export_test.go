package hosts

import (
	"context"
	"net/http"

	"glitched-nova/internal/protocol"
)

// ResolveAddressEndpointsForTest exposes resolveAddressEndpoints to hosts_test.
func ResolveAddressEndpointsForTest(raw string, tlsRequired bool) (string, string, error) {
	return resolveAddressEndpoints(raw, tlsRequired)
}

// ProbeHealthzWithHeadersForTest exposes probeHealthzWithHeaders to hosts_test.
func ProbeHealthzWithHeadersForTest(
	ctx context.Context,
	httpClient *http.Client,
	baseURL string,
	tlsRequired bool,
	headers map[string]string,
) (protocol.HealthStatus, int64, error) {
	return probeHealthzWithHeaders(ctx, httpClient, baseURL, tlsRequired, headers)
}
