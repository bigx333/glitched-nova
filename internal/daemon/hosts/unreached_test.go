package hosts_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
)

const lost = "Box can't be reached from the hub: the connection failed"

func (b *movingBox) answers(f func(http.ResponseWriter, *http.Request) bool) { b.old.front.Store(&f) }

func (b *movingBox) awaitRedialing(t *testing.T) {
	t.Helper()
	eventually(t, "the hub to notice", func() bool { return b.peer.State() == client.StateReconnecting })
}

// A call that began well can still fail on the way.
func TestAnswersThatStopHideTheAddress(t *testing.T) {
	t.Parallel()
	b := newMovingBox(t, false)
	stream, err := b.peer.SubscribeEvents(t.Context(), protocol.SubscribeEventsParams{})
	if err != nil {
		t.Fatal(err)
	}

	b.answers(func(w http.ResponseWriter, req *http.Request) bool {
		if !strings.HasPrefix(req.URL.Path, "/api/") {
			return false
		}
		w.Header().Set("Content-Length", "10")
		_, _ = io.WriteString(w, "half")
		return true
	})
	body, _, err := b.peer.DownloadAttachment(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(body)
	_ = body.Close()
	if string(got) != "half" || err == nil || err.Error() != lost || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("a download that stops: %q, %v", got, err)
	}

	const upstream = "no answer from 10.0.0.7:4711"
	for name, call := range map[string]func() error{
		"download": func() error { _, _, err := b.peer.DownloadAttachment(t.Context(), "a"); return err },
		"visual":   func() error { _, _, err := b.peer.VisualDownload(t.Context(), "v", 0); return err },
		"upload": func() error {
			_, err := b.peer.UploadAttachment(t.Context(), "th", "a.txt", "text/plain", strings.NewReader("a"))
			return err
		},
	} {
		for _, size := range []int{len(upstream), 5000} { // Longer than what is shown.
			text := upstream + strings.Repeat(" ", size-len(upstream))
			for _, missing := range []int{0, 1} {
				b.answers(func(w http.ResponseWriter, _ *http.Request) bool {
					w.Header().Set("Content-Length", strconv.Itoa(size+missing))
					w.WriteHeader(http.StatusBadGateway)
					_, _ = io.WriteString(w, text)
					return true
				})
				err := call()
				if missing == 0 && (err == nil || !strings.HasSuffix(err.Error(), "(HTTP 502): "+upstream)) {
					t.Errorf("%s, a whole error of %d bytes: %v", name, size, err)
				}
				if missing > 0 && (err == nil || err.Error() != lost || !errors.Is(err, io.ErrUnexpectedEOF)) {
					t.Errorf("%s, an error of %d bytes that stops: %v", name, size, err)
				}
			}
		}
	}

	ctx, cancel := context.WithCancel(t.Context())
	b.answers(func(_ http.ResponseWriter, req *http.Request) bool {
		cancel()
		<-req.Context().Done()
		return true
	})
	if _, _, err := b.peer.DownloadAttachment(ctx, "a"); !errors.Is(err, context.Canceled) || err.Error() != "context canceled" {
		t.Errorf("a cancelled download: %v", err)
	}

	b.answers(func(w http.ResponseWriter, _ *http.Request) bool { panic(http.ErrAbortHandler) })
	b.old.drop()
	for err = nil; err == nil; {
		var more bool
		if more, err = stream.Next(nil); !more && err == nil {
			t.Fatal("the stream ended without an error")
		}
	}
	if err.Error() != lost || !errors.Is(err, client.ErrConnectionLost) {
		t.Errorf("a stream that stops: %v", err)
	}
}

// Only what fails on the way is a machine that can't be reached.
func TestOtherFailuresKeepTheirText(t *testing.T) {
	t.Parallel()
	b := newMovingBox(t, false)
	secret := errors.New("the hub's secrets can't be read")
	b.mu.Lock()
	b.secretErr = secret
	b.mu.Unlock()
	b.old.drop()
	b.awaitRedialing(t)
	if _, err := b.mgr.Connect(t.Context(), "box"); !errors.Is(err, secret) || !strings.Contains(err.Error(), secret.Error()) {
		t.Errorf("without the secret: %v", err)
	}
	b.mu.Lock()
	b.secretErr = nil
	b.mu.Unlock()

	b.answers(func(w http.ResponseWriter, _ *http.Request) bool {
		w.Header().Set("Content-Length", "10")
		_, _ = io.WriteString(w, "half")
		return true
	})
	if _, err := b.mgr.Connect(t.Context(), "box"); err == nil || err.Error() != lost {
		t.Errorf("half an identity: %v", err)
	}
	b.answers(func(_ http.ResponseWriter, req *http.Request) bool {
		if req.Header.Get("Upgrade") != "" {
			panic(http.ErrAbortHandler)
		}
		return false
	})
	if _, err := b.mgr.Connect(t.Context(), "box"); err == nil || err.Error() != lost {
		t.Errorf("no WebSocket: %v", err)
	}

	// Who sets a machine up gets everything.
	b.answers(func(http.ResponseWriter, *http.Request) bool { panic(http.ErrAbortHandler) })
	res, err := b.mgr.TestHost(t.Context(), protocol.HostTestParams{Transport: protocol.HostTransportDirect, HTTPURL: b.old.URL})
	if err == nil || !strings.Contains(err.Error(), b.old.URL) || res.Error != err.Error() {
		t.Errorf("a test of the address: %+v, %v", res, err)
	}

	for want, f := range map[string]func(http.ResponseWriter){
		"ready=false":                    func(w http.ResponseWriter) { _, _ = io.WriteString(w, `{"ready":false}`) },
		"HTTP 503: it is still updating": func(w http.ResponseWriter) { http.Error(w, "it is still updating", http.StatusServiceUnavailable) },
	} {
		b.answers(func(w http.ResponseWriter, _ *http.Request) bool { f(w); return true })
		if _, err := b.mgr.Disconnect(t.Context(), "box"); err != nil {
			t.Fatal(err)
		}
		if _, err := b.mgr.Connect(t.Context(), "box"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
}

func TestAFailedConnectIsLoggedOnce(t *testing.T) {
	var logged bytes.Buffer
	before := slog.Default()
	t.Cleanup(func() { slog.SetDefault(before) })
	b := newMovingBox(t, false)
	if _, err := b.mgr.Disconnect(t.Context(), "box"); err != nil {
		t.Fatal(err)
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	for name, f := range map[string]func(http.ResponseWriter, *http.Request) bool{
		"no answer":    func(http.ResponseWriter, *http.Request) bool { panic(http.ErrAbortHandler) },
		"a bad answer": func(w http.ResponseWriter, _ *http.Request) bool { w.WriteHeader(http.StatusBadGateway); return true },
	} {
		logged.Reset()
		b.answers(f)
		if _, err := b.mgr.Connect(t.Context(), "box"); err == nil {
			t.Fatal(name, "is no error")
		}
		if n := strings.Count(logged.String(), " reached\" "); n != 1 {
			t.Errorf("%s is logged %d times: %s", name, n, logged.String())
		}
	}
}
