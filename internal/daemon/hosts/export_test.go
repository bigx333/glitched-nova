package hosts

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/daemon/store"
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

// RoundTripperForTest exposes roundTripper to hosts_test.
func (m *SSHTunnelManager) RoundTripperForTest(base http.RoundTripper) http.RoundTripper {
	return m.roundTripper(base)
}

// ShortConversationWaits has a move ask again right away until the test ends.
func ShortConversationWaits(t interface{ Cleanup(func()) }) {
	answer, pause := conversationAnswer, conversationPause
	conversationAnswer, conversationPause = 2*time.Second, 10*time.Millisecond
	t.Cleanup(func() { conversationAnswer, conversationPause = answer, pause })
}

// AccessThereForTest exposes accessThere to hosts_test.
var AccessThereForTest = accessThere

// PassTime has the background's pauses end d earlier.
func (m *SSHTunnelManager) PassTime(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now
	m.now = func() time.Time { return now().Add(d) }
}

// Run the migrations once, before any daemon creates its own identity or data.
// Close the store first so the database includes the writes from its WAL.
var emptyDatabase = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "nova-hosts-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	db, err := store.Open(context.Background(), store.Options{DataDir: dir})
	if err != nil {
		return nil, err
	}
	if err := db.Close(); err != nil {
		return nil, err
	}
	return os.ReadFile(db.DBPath())
})

// DataDirForTest gives each host its own writable copy of the empty database.
func DataDirForTest(t *testing.T) string {
	t.Helper()
	data, err := emptyDatabase()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "nova.sqlite"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}
