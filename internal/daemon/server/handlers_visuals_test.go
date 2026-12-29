package server_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/visual"
)

func makeTestPNGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 45, G: 212, B: 191, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestServer_VisualArtifacts_RPCAndHTTP(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	dataDir := t.TempDir()
	srv, err := server.New(server.Config{
		DataDir:        dataDir,
		ListenAddr:     "127.0.0.1:0",
		SkipLock:       true,
		SkipWriteFiles: true,
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	t.Cleanup(func() {
		sctx, scancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer scancel()
		_ = srv.Shutdown(sctx)
	})

	fullCli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	agentCli := newConnectedClient(t, srv, srv.Tokens().Agent, protocol.ScopeAgent)

	th1, err := fullCli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		Kind:  protocol.ThreadKindThread,
		Title: "Visual Host Thread 1",
	})
	if err != nil {
		t.Fatalf("ThreadCreate 1: %v", err)
	}
	th2, err := fullCli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		Kind:  protocol.ThreadKindThread,
		Title: "Visual Host Thread 2",
	})
	if err != nil {
		t.Fatalf("ThreadCreate 2: %v", err)
	}

	// Subscribe to realtime hints to verify TableVisualArtifacts broadcast.
	sub, err := fullCli.SubscribeEvents(ctx, protocol.SubscribeEventsParams{
		Tables: []string{protocol.TableVisualArtifacts},
	})
	if err != nil {
		t.Fatalf("SubscribeEvents: %v", err)
	}
	defer sub.Cancel()
	// The visuals are published on another connection, which doesn't wait for the
	// subscription. This one answers only once it is registered.
	if _, err := fullCli.DaemonInfo(ctx); err != nil {
		t.Fatalf("DaemonInfo: %v", err)
	}

	waitHint := func(wantOp protocol.HintOp, wantID string) {
		t.Helper()
		hCtx, hCancel := context.WithTimeout(ctx, 3*time.Second)
		defer hCancel()
		for {
			var ev protocol.RealtimeEvent
			ok, err := sub.NextContext(hCtx, &ev)
			if err != nil || !ok {
				t.Fatalf("waiting for visual hint op=%s id=%s: ok=%v err=%v", wantOp, wantID, ok, err)
			}
			if ev.Hint != nil && ev.Hint.Table == protocol.TableVisualArtifacts && ev.Hint.Op == wantOp && ev.Hint.EntityID == wantID && ev.Hint.Scopes.ThreadID == th1.ID {
				return
			}
		}
	}

	// 1. Agent-scoped token can publish visuals (widget, HTML, image).
	widgetSpec := visual.DefaultWidgetExampleJSON()
	var pubWidget protocol.VisualPublishResult
	if err := agentCli.Call(ctx, protocol.MethodVisualPublish, protocol.VisualPublishParams{
		ThreadID:      th1.ID,
		Kind:          protocol.VisualKindWidget,
		Title:         "Service Health",
		Description:   "Live latency and SLO",
		ContentBase64: base64.StdEncoding.EncodeToString([]byte(widgetSpec)),
	}, &pubWidget); err != nil {
		t.Fatalf("agent visual.publish widget: %v", err)
	}
	if pubWidget.Artifact.Version != 1 || !strings.HasPrefix(pubWidget.Artifact.ID, "vis_widget_") {
		t.Fatalf("unexpected widget artifact: %+v", pubWidget.Artifact)
	}
	if pubWidget.Artifact.APIURL != "/api/visuals/"+pubWidget.Artifact.ID+"?v=1" {
		t.Fatalf("APIURL = %q", pubWidget.Artifact.APIURL)
	}
	if !strings.HasPrefix(pubWidget.Artifact.FileURL, "file://") {
		t.Fatalf("FileURL = %q", pubWidget.Artifact.FileURL)
	}
	waitHint(protocol.HintInsert, pubWidget.Artifact.ID)

	// 2. Publish HTML visual & update it in place v1 -> v2, verifying old file cleanup and hint broadcast.
	htmlV1 := "<!doctype html><html><body><h1>Architecture v1</h1></body></html>"
	var pubHTML1 protocol.VisualPublishResult
	if err := agentCli.Call(ctx, protocol.MethodVisualPublish, protocol.VisualPublishParams{
		ThreadID:      th1.ID,
		Kind:          protocol.VisualKindHTML,
		Title:         "Arch Flow",
		ContentBase64: base64.StdEncoding.EncodeToString([]byte(htmlV1)),
		UIStateJSON:   `{"tab":"overview"}`,
	}, &pubHTML1); err != nil {
		t.Fatalf("visual.publish html v1: %v", err)
	}
	waitHint(protocol.HintInsert, pubHTML1.Artifact.ID)
	v1Path := strings.TrimPrefix(pubHTML1.Artifact.FileURL, "file://")
	if _, err := os.Stat(v1Path); err != nil {
		t.Fatalf("v1 blob missing on disk at %s: %v", v1Path, err)
	}

	htmlV2 := "<!doctype html><html><body><h1>Architecture v2</h1></body></html>"
	var pubHTML2 protocol.VisualPublishResult
	if err := agentCli.Call(ctx, protocol.MethodVisualPublish, protocol.VisualPublishParams{
		ID:            pubHTML1.Artifact.ID,
		ThreadID:      th1.ID,
		Kind:          protocol.VisualKindHTML,
		Title:         "Arch Flow v2",
		ContentBase64: base64.StdEncoding.EncodeToString([]byte(htmlV2)),
	}, &pubHTML2); err != nil {
		t.Fatalf("visual.publish html v2: %v", err)
	}
	if pubHTML2.Artifact.Version != 2 || pubHTML2.Artifact.APIURL != "/api/visuals/"+pubHTML1.Artifact.ID+"?v=2" {
		t.Fatalf("unexpected v2 artifact: %+v", pubHTML2.Artifact)
	}
	if pubHTML2.Artifact.UIStateJSON != `{"tab":"overview"}` {
		t.Fatalf("v2 did not preserve uiStateJson: %q", pubHTML2.Artifact.UIStateJSON)
	}
	waitHint(protocol.HintUpdate, pubHTML1.Artifact.ID)
	if _, err := os.Stat(v1Path); !os.IsNotExist(err) {
		t.Fatalf("expected old v1 file %s to be cleaned up, stat err=%v", v1Path, err)
	}

	// 3. Cross-thread overwrite is rejected with ErrCodeConflict.
	var conflictRes protocol.VisualPublishResult
	err = agentCli.Call(ctx, protocol.MethodVisualPublish, protocol.VisualPublishParams{
		ID:            pubHTML1.Artifact.ID,
		ThreadID:      th2.ID,
		Kind:          protocol.VisualKindHTML,
		Title:         "Hijack",
		ContentBase64: base64.StdEncoding.EncodeToString([]byte("<html>hijack</html>")),
	}, &conflictRes)
	var rpcErr *protocol.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeConflict {
		t.Fatalf("cross-thread publish err = %v, want ErrCodeConflict", err)
	}

	// 4. Publish valid PNG image and verify dimensions + MIME type populated from header.
	pngBytes := makeTestPNGBytes(t, 32, 24)
	var pubImg protocol.VisualPublishResult
	if err := agentCli.Call(ctx, protocol.MethodVisualPublish, protocol.VisualPublishParams{
		ThreadID:      th1.ID,
		Kind:          protocol.VisualKindImage,
		Title:         "Sample Chart",
		ContentBase64: base64.StdEncoding.EncodeToString(pngBytes),
	}, &pubImg); err != nil {
		t.Fatalf("visual.publish image: %v", err)
	}
	if pubImg.Artifact.Width != 32 || pubImg.Artifact.Height != 24 || pubImg.Artifact.ContentType != "image/png" {
		t.Fatalf("unexpected image metadata: %+v", pubImg.Artifact)
	}
	waitHint(protocol.HintInsert, pubImg.Artifact.ID)

	// 5. ScopeAgent is DENIED on visual.get, visual.list, visual.updateState, and GET /api/visuals/{id};
	//    ScopeFull succeeds on all of them.
	var deniedGet protocol.VisualGetResult
	err = agentCli.Call(ctx, protocol.MethodVisualGet, protocol.VisualGetParams{
		ID:             pubHTML1.Artifact.ID,
		IncludeContent: true,
	}, &deniedGet)
	if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeForbidden {
		t.Fatalf("agent visual.get err = %v, want ErrCodeForbidden", err)
	}

	var deniedList protocol.VisualListResult
	err = agentCli.Call(ctx, protocol.MethodVisualList, protocol.VisualListParams{ThreadID: th1.ID}, &deniedList)
	if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeForbidden {
		t.Fatalf("agent visual.list err = %v, want ErrCodeForbidden", err)
	}

	var deniedUpd protocol.VisualUpdateStateResult
	err = agentCli.Call(ctx, protocol.MethodVisualUpdateState, protocol.VisualUpdateStateParams{
		ID:          pubWidget.Artifact.ID,
		UIStateJSON: `{"env":"hijacked"}`,
	}, &deniedUpd)
	if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeForbidden {
		t.Fatalf("agent visual.updateState err = %v, want ErrCodeForbidden", err)
	}

	// ScopeFull visual.get with IncludeContent=true returns decoded payload; visual.list returns all 3 in order.
	var gotHTML protocol.VisualGetResult
	if err := fullCli.Call(ctx, protocol.MethodVisualGet, protocol.VisualGetParams{
		ID:             pubHTML1.Artifact.ID,
		IncludeContent: true,
	}, &gotHTML); err != nil {
		t.Fatalf("full visual.get: %v", err)
	}
	decodedHTML, err := base64.StdEncoding.DecodeString(gotHTML.ContentBase64)
	if err != nil || string(decodedHTML) != htmlV2 {
		t.Fatalf("visual.get content = %q (err=%v), want %q", string(decodedHTML), err, htmlV2)
	}

	var listRes protocol.VisualListResult
	if err := fullCli.Call(ctx, protocol.MethodVisualList, protocol.VisualListParams{ThreadID: th1.ID}, &listRes); err != nil {
		t.Fatalf("full visual.list: %v", err)
	}
	if len(listRes.Visuals) != 3 {
		t.Fatalf("visual.list count = %d, want 3", len(listRes.Visuals))
	}
	for _, v := range listRes.Visuals {
		if v.APIURL == "" || v.FileURL == "" {
			t.Fatalf("visual.list item missing URLs: %+v", v)
		}
	}

	// 6. ScopeFull visual.updateState updates persisted UI state and emits hint.
	var updRes protocol.VisualUpdateStateResult
	if err := fullCli.Call(ctx, protocol.MethodVisualUpdateState, protocol.VisualUpdateStateParams{
		ID:          pubWidget.Artifact.ID,
		UIStateJSON: `{"env":"staging"}`,
	}, &updRes); err != nil {
		t.Fatalf("full visual.updateState: %v", err)
	}
	if !updRes.OK || updRes.UpdatedAt.IsZero() {
		t.Fatalf("unexpected updateState result: %+v", updRes)
	}
	waitHint(protocol.HintUpdate, pubWidget.Artifact.ID)

	// 7. HTTP GET /api/visuals/{id}: auth enforcement (401 unauth, 403 agent scope, 200 full scope),
	//    version matching (?v=1 -> 404 after v2, ?v=2 -> 200 immutable, ?v=bad -> 400, unversioned -> no-cache + ETag).
	httpClient := &http.Client{Timeout: 5 * time.Second}
	htmlBaseURL := srv.URL() + "/api/visuals/" + pubHTML2.Artifact.ID
	htmlURL := srv.URL() + pubHTML2.Artifact.APIURL

	unauthResp, err := httpClient.Get(htmlURL)
	if err != nil {
		t.Fatalf("unauth GET: %v", err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d, want 401", unauthResp.StatusCode)
	}

	// Agent token is rejected with 403 Forbidden.
	reqAgent, _ := http.NewRequestWithContext(ctx, http.MethodGet, htmlURL, nil)
	reqAgent.Header.Set("Authorization", "Bearer "+srv.Tokens().Agent)
	respAgent, err := httpClient.Do(reqAgent)
	if err != nil {
		t.Fatalf("agent bearer GET: %v", err)
	}
	_ = respAgent.Body.Close()
	if respAgent.StatusCode != http.StatusForbidden {
		t.Fatalf("agent bearer status = %d, want 403", respAgent.StatusCode)
	}

	// Matching ?v=2 with Full scope returns 200 + immutable Cache-Control.
	reqBearer, _ := http.NewRequestWithContext(ctx, http.MethodGet, htmlURL, nil)
	reqBearer.Header.Set("Authorization", "Bearer "+srv.Tokens().Full)
	respBearer, err := httpClient.Do(reqBearer)
	if err != nil {
		t.Fatalf("full bearer GET: %v", err)
	}
	bodyBearer, _ := io.ReadAll(respBearer.Body)
	_ = respBearer.Body.Close()
	if respBearer.StatusCode != http.StatusOK {
		t.Fatalf("bearer status = %d, want 200 (body=%q)", respBearer.StatusCode, string(bodyBearer))
	}
	if string(bodyBearer) != htmlV2 {
		t.Fatalf("HTTP HTML body = %q, want %q", string(bodyBearer), htmlV2)
	}
	if got := respBearer.Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := respBearer.Header.Get("Cache-Control"); got != "private, max-age=3600, immutable" {
		t.Fatalf("Cache-Control = %q, want private, max-age=3600, immutable", got)
	}
	if got := respBearer.Header.Get("Content-Security-Policy"); got != visual.CSPHeader(false) {
		t.Fatalf("CSP = %q, want %q", got, visual.CSPHeader(false))
	}

	// Stale ?v=1 after v2 publish returns 404 Not Found.
	reqStaleV1, _ := http.NewRequestWithContext(ctx, http.MethodGet, htmlBaseURL+"?v=1", nil)
	reqStaleV1.Header.Set("Authorization", "Bearer "+srv.Tokens().Full)
	respStaleV1, err := httpClient.Do(reqStaleV1)
	if err != nil {
		t.Fatalf("stale v=1 GET: %v", err)
	}
	_ = respStaleV1.Body.Close()
	if respStaleV1.StatusCode != http.StatusNotFound {
		t.Fatalf("stale ?v=1 status = %d, want 404", respStaleV1.StatusCode)
	}

	// Invalid ?v= parameters return 400 Bad Request.
	for _, badQuery := range []string{"?v=bad", "?v=0", "?v=-2", "?v="} {
		reqBadV, _ := http.NewRequestWithContext(ctx, http.MethodGet, htmlBaseURL+badQuery, nil)
		reqBadV.Header.Set("Authorization", "Bearer "+srv.Tokens().Full)
		respBadV, err := httpClient.Do(reqBadV)
		if err != nil {
			t.Fatalf("bad query %s GET: %v", badQuery, err)
		}
		_ = respBadV.Body.Close()
		if respBadV.StatusCode != http.StatusBadRequest {
			t.Fatalf("query %s status = %d, want 400", badQuery, respBadV.StatusCode)
		}
	}

	// Unversioned GET returns 200 with private, no-cache and SHA-256 ETag.
	reqUnver, _ := http.NewRequestWithContext(ctx, http.MethodGet, htmlBaseURL, nil)
	reqUnver.Header.Set("Authorization", "Bearer "+srv.Tokens().Full)
	respUnver, err := httpClient.Do(reqUnver)
	if err != nil {
		t.Fatalf("unversioned GET: %v", err)
	}
	bodyUnver, _ := io.ReadAll(respUnver.Body)
	_ = respUnver.Body.Close()
	if respUnver.StatusCode != http.StatusOK || string(bodyUnver) != htmlV2 {
		t.Fatalf("unversioned status=%d body=%q", respUnver.StatusCode, string(bodyUnver))
	}
	if got := respUnver.Header.Get("Cache-Control"); got != "private, no-cache" {
		t.Fatalf("unversioned Cache-Control = %q, want private, no-cache", got)
	}
	wantETag := `"` + pubHTML2.Artifact.SHA256 + `"`
	if got := respUnver.Header.Get("ETag"); got != wantETag {
		t.Fatalf("unversioned ETag = %q, want %q", got, wantETag)
	}

	reqXToken, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL()+pubImg.Artifact.APIURL, nil)
	reqXToken.Header.Set("X-Nova-Token", srv.Tokens().Full)
	respXToken, err := httpClient.Do(reqXToken)
	if err != nil {
		t.Fatalf("X-Nova-Token GET: %v", err)
	}
	bodyImg, _ := io.ReadAll(respXToken.Body)
	_ = respXToken.Body.Close()
	if respXToken.StatusCode != http.StatusOK || !bytes.Equal(bodyImg, pngBytes) {
		t.Fatalf("image download status=%d len=%d want 200 len=%d", respXToken.StatusCode, len(bodyImg), len(pngBytes))
	}
	if got := respXToken.Header.Get("Content-Type"); got != "image/png" {
		t.Fatalf("image Content-Type = %q, want image/png", got)
	}

	// 8. Invalid widget and invalid image payloads are rejected cleanly.
	badWidget := `{"version":1,"root":{"type":"text","text":"bad","color":"#ff0000"}}`
	err = agentCli.Call(ctx, protocol.MethodVisualPublish, protocol.VisualPublishParams{
		ThreadID:      th1.ID,
		Kind:          protocol.VisualKindWidget,
		Title:         "Bad Widget",
		ContentBase64: base64.StdEncoding.EncodeToString([]byte(badWidget)),
	}, &pubWidget)
	if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeInvalidRequest {
		t.Fatalf("bad widget err = %v, want ErrCodeInvalidRequest", err)
	}

	err = agentCli.Call(ctx, protocol.MethodVisualPublish, protocol.VisualPublishParams{
		ThreadID:      th1.ID,
		Kind:          protocol.VisualKindImage,
		Title:         "Fake PNG",
		ContentBase64: base64.StdEncoding.EncodeToString([]byte("not a real png file")),
	}, &pubImg)
	if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeInvalidRequest {
		t.Fatalf("fake png err = %v, want ErrCodeInvalidRequest", err)
	}

	// 9. Thread delete removes visual rows AND thread visual files on disk.
	threadVisualDir := filepath.Join(dataDir, "visuals", th1.ID)
	if _, err := os.Stat(threadVisualDir); err != nil {
		t.Fatalf("expected thread visual dir %s to exist: %v", threadVisualDir, err)
	}
	if _, err := fullCli.ThreadDelete(ctx, th1.ID); err != nil {
		t.Fatalf("ThreadDelete: %v", err)
	}
	if _, err := os.Stat(threadVisualDir); !os.IsNotExist(err) {
		t.Fatalf("expected thread visual dir %s to be deleted after ThreadDelete, err=%v", threadVisualDir, err)
	}
	var afterDel protocol.VisualListResult
	if err := fullCli.Call(ctx, protocol.MethodVisualList, protocol.VisualListParams{ThreadID: th1.ID}, &afterDel); err != nil {
		t.Fatalf("visual.list after delete: %v", err)
	}
	if len(afterDel.Visuals) != 0 {
		t.Fatalf("expected 0 visuals after ThreadDelete, got %d", len(afterDel.Visuals))
	}
}
