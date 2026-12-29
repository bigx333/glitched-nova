package client

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestLargeAttachmentsGetTheTimeTheyNeed(t *testing.T) {
	if got := uploadTime(64 << 20); got < 1000*time.Second { // 18 Mbit/s would be needed without
		t.Fatalf("64 MiB may take %s more", got)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		time.Sleep(300 * time.Millisecond) // a slow line
		_, _ = w.Write([]byte(`{"id":"a"}`))
	}))
	defer srv.Close()
	c, err := New(Options{
		StaticConfig: &protocol.BootstrapConfig{HTTPURL: srv.URL, Token: "t"},
		HTTPClient:   &http.Client{Timeout: 100 * time.Millisecond},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.UploadAttachment(t.Context(), "", "big.bin", "", bytes.NewReader(make([]byte, 200<<10))); err != nil {
		t.Fatal(err)
	}
	if c.opts.HTTPClient.Timeout != 100*time.Millisecond {
		t.Fatal("the timeout of all other requests changed")
	}
}

// A phone that comes back from the picker may still have a connection that the
// hub has closed.
func TestUploadAttachmentRepeatsOnAClosedConnection(t *testing.T) {
	var uploads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := r.Header["Idempotency-Key"]; ok {
			t.Error("the marker for net/http was sent")
		}
		body, _ := io.ReadAll(r.Body)
		n := uploads.Add(1)
		if n == 2 {
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
			return
		}
		if !bytes.Contains(body, []byte("hello")) {
			t.Errorf("upload %d has no file", n)
		}
		_ = json.NewEncoder(w).Encode(protocol.Attachment{ID: "att-1"})
	}))
	defer srv.Close()
	c, err := New(Options{StaticConfig: &protocol.BootstrapConfig{HTTPURL: srv.URL, Token: "t"}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for range 2 {
		if _, err := c.UploadAttachment(t.Context(), "", "a.txt", "", strings.NewReader("hello")); err != nil {
			t.Fatal(err)
		}
	}
	if n := uploads.Load(); n != 3 {
		t.Fatalf("%d uploads arrived, want 3", n)
	}
}
