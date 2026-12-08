package browsermcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestCallVisualPreview_RoundTripAndHeadless(t *testing.T) {
	// 1. InternalVisualPreviewTool must never be exposed on public nova-browser Tools.
	for _, tool := range Tools {
		if tool.Name == InternalVisualPreviewTool {
			t.Fatalf("InternalVisualPreviewTool %q must not appear in public Tools", tool.Name)
		}
	}

	// 2. Headless (no socket listening) and empty dataDir both return ErrNoApp.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if _, err := CallVisualPreview(ctx, "", "thr_1", VisualPreviewRequest{HTML: "<p>hi</p>"}); !errors.Is(err, ErrNoApp) {
		t.Fatalf("empty dataDir err = %v, want ErrNoApp", err)
	}
	if _, err := CallVisualPreview(ctx, t.TempDir(), "thr_1", VisualPreviewRequest{HTML: "<p>hi</p>"}); !errors.Is(err, ErrNoApp) {
		t.Fatalf("headless dataDir err = %v, want ErrNoApp", err)
	}

	// 3. Real Listen/Accept Unix socket round-trip with token + peer credential auth.
	dir := socketDir(t)
	ln, err := Listen(dir)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	defer func() { _ = ln.Close() }()

	fakePNG := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3, 4}
	var gotTool, gotThread string
	var gotReq VisualPreviewRequest

	done := make(chan error, 1)
	go func() {
		done <- Accept(ln, func(ctx context.Context, tool string, args json.RawMessage) (Reply, error) {
			gotTool = tool
			gotThread = ThreadFromContext(ctx)
			if err := json.Unmarshal(args, &gotReq); err != nil {
				return Reply{}, err
			}
			meta, err := json.Marshal(VisualPreviewResult{
				Width:           gotReq.Width,
				ContentHeight:   412,
				CapturedHeight:  412,
				ConsoleMessages: []string{"warn: minor deprecation"},
			})
			if err != nil {
				return Reply{}, err
			}
			return Reply{
				Text:     string(meta),
				Image:    fakePNG,
				MimeType: "image/png",
			}, nil
		})
	}()

	res, err := CallVisualPreview(ctx, dir, "thr_preview_42", VisualPreviewRequest{
		HTML:       "<!doctype html><html><body><h1>Hi</h1></body></html>",
		Width:      728,
		Appearance: "dark",
		Title:      "Preview Test",
	})
	if err != nil {
		t.Fatalf("CallVisualPreview: %v", err)
	}

	if gotTool != InternalVisualPreviewTool {
		t.Fatalf("bridge tool = %q, want %q", gotTool, InternalVisualPreviewTool)
	}
	if gotThread != "thr_preview_42" {
		t.Fatalf("bridge thread = %q, want thr_preview_42", gotThread)
	}
	if gotReq.Width != 728 || gotReq.Appearance != "dark" || gotReq.Title != "Preview Test" {
		t.Fatalf("bridge req mismatch: %+v", gotReq)
	}
	if res.Width != 728 || res.ContentHeight != 412 || res.CapturedHeight != 412 {
		t.Fatalf("result metrics mismatch: %+v", res)
	}
	if len(res.ConsoleMessages) != 1 || res.ConsoleMessages[0] != "warn: minor deprecation" {
		t.Fatalf("consoleMessages = %v", res.ConsoleMessages)
	}
	if !bytes.Equal(res.PNG, fakePNG) {
		t.Fatalf("PNG bytes mismatch: got %x want %x", res.PNG, fakePNG)
	}

	_ = ln.Close()
	if err := <-done; err != nil {
		t.Fatalf("Accept returned error: %v", err)
	}
}
