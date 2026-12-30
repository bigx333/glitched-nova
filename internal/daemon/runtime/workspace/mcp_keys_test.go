package workspace

import (
	"bufio"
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
		bufio.NewReader(os.Stdin).ReadString('\n') // the request, or sending it fails first
		os.Stderr.WriteString("bad key " + key + " from " + strings.Join(os.Args, " "))
		os.Exit(3)
	}
}

func TestMCPErrorsHaveNoKeys(t *testing.T) {
	host := NewMCPHost()
	defer host.CloseAll()
	host.httpClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		said := "refused " + req.Header.Get("Authorization") + " and " + strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ") + " at " + req.URL.String() + ` {"key":"fake\/query-value","other":"` + req.URL.Query()["key"][1] + `"}`
		return &http.Response{StatusCode: 401, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(said))}, nil
	})}
	for name, srv := range map[string]protocol.MCPServer{
		"stdio": {Transport: protocol.MCPTransportStdio, Command: os.Args[0],
			Args: []string{"-test.run=^TestHelperMCPServerThatTells$", "--", "--api-key", "fake-argument-one", "--token=fake-argument-two", "--folder", "plain-folder", "--filter=type=message&format=long-format", "--url=postgres://fake-user:fake-p%2fss%20word@db/x"},
			Env:  map[string]string{"NOVA_TEST_MCP_KEY": "fake-environment", "MODE": "bad"}},
		"http": {Transport: protocol.MCPTransportHTTP, URL: "https://mcp.example/rpc?key=fake%2fquery-value&key=fake-second-value&v=2",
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
			want := map[string][]string{"stdio": {"bad key [NOVA_TEST_MCP_KEY]", "plain-folder", "format=long-format", "[api-key]"}, "http": {"status 401", "mcp.example/rpc", "[Authorization]"}}[name]
			for _, w := range want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("%q lacks %q", err, w)
				}
			}
		})
	}
}

// A server's words are cut, maybe in the middle of a key, and an address that
// is no valid one is repeated in the error.
func TestMCPKeysInCutAndBrokenText(t *testing.T) {
	srv := protocol.MCPServer{Transport: protocol.MCPTransportHTTP, URL: "https://user:fake-password@bad host/%zz?token=fake-token", Env: map[string]string{"K": "fake&environment", "Q": `fake"quote/slash`}}
	if _, err := NewMCPHost().Probe(context.Background(), srv); err == nil || strings.Contains(err.Error(), "fake") {
		t.Errorf("says %v", err)
	}
	said := strings.Repeat("x", maxMCPError-10) + srv.Env["K"]
	for text, want := range map[string]string{cutMCPError([]byte(said)): "[K", `{"k":"fake\u0026environment"}`: "[K]", `{"k":"fake\"quote\/slash"}`: "[Q]"} {
		if got := withoutKeys(srv, errors.New(text)).Error(); strings.Contains(got, "fake") || !strings.Contains(got, want) {
			t.Errorf("says %q", got[max(0, len(got)-60):])
		}
	}
}

func TestCleanErrorKeepsItsCause(t *testing.T) {
	cause := errors.New("no long-enough-key")
	err := withoutKeys(protocol.MCPServer{Env: map[string]string{"K": "long-enough-key"}}, cause)
	if err.Error() != "no [K]" || !errors.Is(err, cause) {
		t.Fatalf("%v", err)
	}
}
