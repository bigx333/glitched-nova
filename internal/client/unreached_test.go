package client

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// Agents get to see the reason, so it never says where the machine is.
func TestWhyUnreached(t *testing.T) {
	get := func(limit time.Duration, url string) error {
		cli := StayOnHub(&http.Client{Timeout: limit})
		res, err := cli.Get(url)
		if err == nil {
			res.Body.Close()
			t.Fatalf("%s answers", url)
		}
		return err
	}
	serve := func(new func(http.Handler) *httptest.Server, f http.HandlerFunc) string {
		srv := new(f)
		t.Cleanup(srv.Close)
		return srv.URL
	}
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	wait := make(chan struct{})
	t.Cleanup(func() { close(wait) }) // Before the servers close.
	for want, err := range map[string]error{
		"connection refused":          get(time.Minute, down.URL + "/x?token=made-up"),
		"its certificate isn't valid": get(time.Minute, serve(httptest.NewTLSServer, nil)),
		"it timed out": get(200*time.Millisecond, serve(httptest.NewServer, func(_ http.ResponseWriter, r *http.Request) {
			select {
			case <-wait:
			case <-r.Context().Done():
			}
		})),
		"it redirects to another address, which Nova refuses": get(time.Minute, serve(httptest.NewServer, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://elsewhere.example", http.StatusFound)
		})),
		"it redirects to an unencrypted connection, which Nova refuses": fmt.Errorf("dial: %w", ErrHubTLSDowngrade),
		"its name wasn't found": &net.OpError{Op: "dial", Err: &net.DNSError{Name: "a.example", Err: "no such host", IsNotFound: true}},
		"the connection failed": fmt.Errorf("call a.example: %w", ErrConnectionLost),
		"":                      errors.New("no thread at a.example"),
	} {
		if got := WhyUnreached(err); got != want {
			t.Errorf("%v: %q, want %q", err, got, want)
		}
	}
	if got := WhyUnreached(context.Canceled); got != "" {
		t.Errorf("a canceled call: %q", got)
	}
	if got := WhyUnreached(protocol.NewRPCError(protocol.ErrCodeNotFound, "no such thread", false)); strings.Contains(got, "thread") {
		t.Errorf("an answer: %q", got)
	}
}
