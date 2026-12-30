package workspace

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

// TestHelperMCPServerThatTells is a server that prints its key and ends.
func TestHelperMCPServerThatTells(t *testing.T) {
	if key := os.Getenv("NOVA_TEST_MCP_KEY"); key != "" {
		os.Stderr.WriteString("bad key " + key + " from " + strings.Join(os.Args, " "))
		os.Exit(3)
	}
}

func TestMCPErrorsHaveNoKeys(t *testing.T) {
	host := NewMCPHost()
	defer host.CloseAll()
	host.httpClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		said := "refused " + req.Header.Get("Authorization") + " and " + strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ") + " at " + req.URL.String()
		return &http.Response{StatusCode: 401, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(said))}, nil
	})}
	for name, srv := range map[string]protocol.MCPServer{
		"stdio": {Transport: protocol.MCPTransportStdio, Command: os.Args[0],
			Args: []string{"-test.run=^TestHelperMCPServerThatTells$", "--", "--api-key", "fake-argument-one", "--token=fake-argument-two", "--folder", "plain-folder", "postgres://fake-user:fake-password@db/x"},
			Env:  map[string]string{"NOVA_TEST_MCP_KEY": "fake-environment", "MODE": "bad"}},
		"http": {Transport: protocol.MCPTransportHTTP, URL: "https://mcp.example/rpc?api_key=fake%2Fquery-value&v=2",
			Headers: map[string]string{"Authorization": "Bearer fake-header-value"}},
	} {
		t.Run(name, func(t *testing.T) {
			probed, err := host.Probe(context.Background(), srv)
			if err == nil || probed.LastError != err.Error() {
				t.Fatalf("error %v, stored %q", err, probed.LastError)
			}
			_, listErr := host.ListTools(context.Background(), srv)
			_, callErr := host.CallTool(context.Background(), srv, "x", nil)
			for _, err := range []error{err, listErr, callErr} {
				if err == nil || strings.Contains(err.Error(), "fake") {
					t.Errorf("says %v", err)
				}
			}
			// What isn't a key stays readable.
			want := map[string][]string{"stdio": {"bad key [NOVA_TEST_MCP_KEY]", "plain-folder", "[api-key]"}, "http": {"status 401", "mcp.example/rpc", "[Authorization]"}}[name]
			for _, w := range want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("%q lacks %q", err, w)
				}
			}
		})
	}
}

func TestCleanErrorKeepsItsCause(t *testing.T) {
	cause := errors.New("no long-enough-key")
	err := withoutKeys(protocol.MCPServer{Env: map[string]string{"K": "long-enough-key"}}, cause)
	if err.Error() != "no [K]" || !errors.Is(err, cause) {
		t.Fatalf("%v", err)
	}
}
