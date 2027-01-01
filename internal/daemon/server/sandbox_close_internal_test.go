package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestSandboxCloseFallsBackOnlyOnUnknownMethod(t *testing.T) {
	hub, cli := startInternalHub(t)
	var calls atomic.Int32
	url, token := startFakePeerWS(t, "worker", func(_ context.Context, req protocol.Request) (any, error) {
		if req.Method == methodSandboxClose {
			p, _ := decodeParams[closureRequest](req.Params)
			if p.Action == "close" {
				if calls.Add(1) == 1 {
					return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, "unknown RPC method", false)
				}
				return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, "cannot read the final state", false)
			}
		}
		return protocol.OKResult{OK: true}, nil
	})
	h := protocol.Host{ID: connectFakePeer(t, cli, "worker", url, token), Sandbox: &protocol.HostSandboxMeta{SandboxID: "box"}}
	if c, err := hub.closeForDelete(t.Context(), h); err != nil || c == nil || !c.legacy || calls.Load() != 1 {
		t.Fatalf("older daemon: %v, %v", c, err)
	}
	if _, err := hub.closeForDelete(t.Context(), h); err == nil {
		t.Fatal("treated a failed close as an old daemon")
	}
}

// A handler that cannot be interrupted must prevent both a successful close
// and a second runtime using its store, even after the caller stops waiting.
func TestSandboxCloseWaitLimit(t *testing.T) {
	box, _ := startInternalHub(t)
	box.hubManages.Store(true)
	box.calls.Add(1)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := box.changeClosure(ctx, protocol.Request{Params: []byte(`{"action":"close","token":"busy"}`)})
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("close with a busy store: %v", err)
		}
	case <-time.After(3 * time.Second):
		box.calls.Done()
		t.Fatal("close ignored the deadline")
	}
	for _, action := range []string{"open", "submit"} {
		if _, err := box.changeClosure(t.Context(), protocol.Request{Params: []byte(`{"action":"` + action + `","token":"busy"}`)}); err == nil {
			t.Errorf("accepted %s before drain", action)
		}
	}
	box.calls.Done()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		box.closeMu.RLock()
		active := box.active
		box.closeMu.RUnlock()
		if active != nil && active != box {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("did not resume after the last handler left")
		}
	}
}

func closureCall(t *testing.T, box *Server, action string) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := box.changeClosure(ctx, protocol.Request{Params: []byte(`{"action":"` + action + `","token":"box"}`)})
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// The hub reads the visuals of a closed sandbox. If it stops in the middle, the
// sandbox must still hear what comes next.
func TestStalledVisualDoesNotBlockAClosedSandbox(t *testing.T) {
	box, _ := startInternalHub(t)
	box.hubManages.Store(true)
	box.routes = http.NewServeMux()
	box.routes.HandleFunc("GET /api/visuals/{id}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Visual", "yes")
		_, _ = w.Write(make([]byte, 24<<20))
	})
	if err := closureCall(t, box, "close"); err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(http.HandlerFunc(box.serveHTTP))
	resp, err := http.Get(front.URL + "/api/visuals/large")
	if err != nil || resp.Header.Get("X-Visual") != "yes" {
		t.Fatalf("visual: %+v, %v", resp, err)
	}
	t.Cleanup(front.Close)
	t.Cleanup(func() { _ = resp.Body.Close() }) // Nobody reads it until then.
	for _, action := range []string{"submit", "open"} {
		if err := closureCall(t, box, action); err != nil {
			t.Errorf("%s: %v", action, err)
		}
	}
}

// A connection outlives the close. What was cut short on it must not break the
// next request after reopening.
func TestConnectionWorksAfterReopening(t *testing.T) {
	box, _ := startInternalHub(t)
	box.hubManages.Store(true)
	began := make(chan struct{})
	routes := http.NewServeMux()
	routes.HandleFunc("POST /api/attachments", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		close(began)
		<-box.bgCtx.Done()
		time.Sleep(50 * time.Millisecond)
		_, _ = io.WriteString(w, "saved")
	})
	box.routes = routes
	front := httptest.NewServer(http.HandlerFunc(box.serveHTTP))
	t.Cleanup(front.Close)
	answer := make(chan string, 1)
	go func() {
		resp, err := front.Client().Post(front.URL+"/api/attachments", "text/plain", strings.NewReader("file"))
		if err != nil {
			answer <- err.Error()
			return
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		answer <- fmt.Sprint(string(b), err)
	}()
	<-began
	if err := closureCall(t, box, "close"); err != nil {
		t.Fatal(err)
	}
	if got := <-answer; got != "saved<nil>" {
		t.Fatalf("the request on its way got %q", got)
	}
	if err := closureCall(t, box, "open"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(sendLimit) // Its deadline is over, too.
	reused := false
	trace := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{GotConn: func(c httptrace.GotConnInfo) { reused = c.Reused }})
	req, _ := http.NewRequestWithContext(trace, http.MethodGet, front.URL+"/api/attachments/none", nil)
	req.Header.Set("Authorization", "Bearer "+box.Tokens().Full)
	resp, err := front.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound || !reused {
		t.Errorf("after reopening: %s, same connection %t", resp.Status, reused)
	}
}
