package client

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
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
