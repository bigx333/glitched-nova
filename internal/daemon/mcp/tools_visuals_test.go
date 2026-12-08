package mcp_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"glitched-nova/internal/browsermcp"
	"glitched-nova/internal/daemon/mcp"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/visual"
)

func makeVisualTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 56, G: 189, B: 248, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func shortSocketTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "nova-vis-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestMCP_VisualToolDocsAndInitializeInstructions(t *testing.T) {
	h := newServerHarness(t, mcp.Config{
		ThreadID:  "thr_docs",
		ProjectID: "proj_docs",
	})

	// 1. Initialize advertises concise generative UI instructions.
	initResp := h.call("initialize", map[string]any{
		"protocolVersion": mcp.ProtocolVersion,
		"clientInfo":      map[string]any{"name": "test", "version": "1"},
	})
	if initResp.Error != nil {
		t.Fatalf("initialize error: %+v", initResp.Error)
	}
	var initOut struct {
		Instructions string `json:"instructions"`
	}
	if err := json.Unmarshal(initResp.Result, &initOut); err != nil {
		t.Fatalf("decode initialize result: %v", err)
	}
	for _, want := range []string{"show_visual", "html_preview", "html_render", "show_image"} {
		if !strings.Contains(initOut.Instructions, want) {
			t.Fatalf("initialize instructions missing %q: %q", want, initOut.Instructions)
		}
	}

	// 2. Fetch tools/list and verify show_visual and html_render documentation contracts.
	listResp := h.call("tools/list", nil)
	if listResp.Error != nil {
		t.Fatalf("tools/list error: %+v", listResp.Error)
	}
	var listOut struct {
		Tools []mcp.ToolDefinition `json:"tools"`
	}
	if err := json.Unmarshal(listResp.Result, &listOut); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}
	defs := make(map[string]mcp.ToolDefinition, len(listOut.Tools))
	for _, tool := range listOut.Tools {
		defs[tool.Name] = tool
	}

	showDef, ok := defs["show_visual"]
	if !ok {
		t.Fatalf("show_visual missing from eager tools/list")
	}
	// Every semantic tone in visual.TokenNames must appear in show_visual's description.
	for _, tok := range visual.TokenNames {
		if !strings.Contains(showDef.Description, tok) {
			t.Fatalf("show_visual description missing tone token %q", tok)
		}
	}
	// Embedded JSON example in show_visual's description must pass visual.ValidateWidgetRaw.
	const fenceStart = "```json\n"
	idx := strings.Index(showDef.Description, fenceStart)
	if idx < 0 {
		t.Fatalf("show_visual description missing fenced ```json example")
	}
	rest := showDef.Description[idx+len(fenceStart):]
	endIdx := strings.Index(rest, "\n```")
	if endIdx < 0 {
		t.Fatalf("show_visual description missing closing ``` fence")
	}
	exampleJSON := strings.TrimSpace(rest[:endIdx])
	if _, err := visual.ValidateWidgetRaw([]byte(exampleJSON)); err != nil {
		t.Fatalf("embedded show_visual JSON example failed ValidateWidgetRaw: %v\nJSON:\n%s", err, exampleJSON)
	}

	htmlDef, ok := defs["html_render"]
	if !ok {
		t.Fatalf("html_render missing from eager tools/list")
	}
	for _, want := range []string{
		"--nova-bg",
		"--nova-fg",
		"--nova-accent",
		"--nova-chart-1",
		"transparent",
		"vh",
		"window.nova.sendPrompt",
		"window.nova.openFile",
		"window.nova.copy",
		"window.nova.openLink",
		"window.nova.getState",
		"window.nova.setState",
		"window.nova.onThemeChange",
	} {
		if !strings.Contains(htmlDef.Description, want) {
			t.Fatalf("html_render description missing %q", want)
		}
	}
}

func TestMCP_ShowVisual_PublishUpdateAndValidation(t *testing.T) {
	ctx := context.Background()
	srv, dataDir := startTestDaemon(t)
	fullCli := connectDaemonClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	agentCli := connectDaemonClient(t, srv, srv.Tokens().Agent, protocol.ScopeAgent)

	th, err := fullCli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		Kind:  protocol.ThreadKindThread,
		Title: "Widget Thread",
	})
	if err != nil {
		t.Fatalf("ThreadCreate: %v", err)
	}

	h := newServerHarness(t, mcp.Config{
		DataDir:  dataDir,
		ThreadID: th.ID,
		Client:   agentCli,
	})

	var exampleSpec map[string]any
	if err := json.Unmarshal([]byte(visual.DefaultWidgetExampleJSON()), &exampleSpec); err != nil {
		t.Fatalf("unmarshal default widget spec: %v", err)
	}

	type widgetResp struct {
		ID         string            `json:"id"`
		Version    int               `json:"version"`
		Kind       string            `json:"kind"`
		VisualKind string            `json:"visualKind"`
		Title      string            `json:"title"`
		APIURL     string            `json:"apiUrl"`
		FileURL    string            `json:"fileUrl"`
		Bytes      int               `json:"bytes"`
		Spec       visual.WidgetSpec `json:"spec"`
		Message    string            `json:"message"`
	}

	// 1. Initial publish v1.
	res1, rpc1 := h.callTool("show_visual", map[string]any{
		"title":       "SLO Dashboard",
		"description": "Latency metrics",
		"spec":        exampleSpec,
	})
	if rpc1.Error != nil || res1.IsError {
		t.Fatalf("show_visual v1 failed: rpc=%+v res=%+v", rpc1.Error, res1)
	}
	out1 := decodeToolJSON[widgetResp](t, res1)
	if out1.Version != 1 || out1.Kind != "widget_visual" || out1.VisualKind != "widget" || out1.APIURL == "" || out1.FileURL == "" {
		t.Fatalf("unexpected show_visual v1 response: %+v", out1)
	}
	if !strings.Contains(out1.Message, "Shown inline") {
		t.Fatalf("unexpected message: %q", out1.Message)
	}

	// 2. In-place update v1 -> v2.
	res2, rpc2 := h.callTool("show_visual", map[string]any{
		"id":    out1.ID,
		"title": "SLO Dashboard v2",
		"spec":  exampleSpec,
	})
	if rpc2.Error != nil || res2.IsError {
		t.Fatalf("show_visual v2 failed: rpc=%+v res=%+v", rpc2.Error, res2)
	}
	out2 := decodeToolJSON[widgetResp](t, res2)
	if out2.ID != out1.ID || out2.Version != 2 || out2.Title != "SLO Dashboard v2" {
		t.Fatalf("unexpected show_visual v2 response: %+v", out2)
	}

	// Verify persisted in novad.
	got, err := fullCli.VisualGet(ctx, protocol.VisualGetParams{ID: out1.ID, IncludeContent: true})
	if err != nil {
		t.Fatalf("VisualGet: %v", err)
	}
	if got.Artifact.Version != 2 || got.Artifact.Kind != protocol.VisualKindWidget {
		t.Fatalf("VisualGet artifact = %+v", got.Artifact)
	}

	// 3. Invalid widget returns MCP tool error (isError=true) for LLM self-correction.
	badRes, badRPC := h.callTool("show_visual", map[string]any{
		"title": "Forbidden Style",
		"spec": map[string]any{
			"version": 1,
			"root": map[string]any{
				"type":  "text",
				"text":  "hello",
				"color": "#ff0000",
			},
		},
	})
	if badRPC.Error != nil {
		t.Fatalf("expected MCP tool isError=true, got JSON-RPC error: %+v", badRPC.Error)
	}
	if !badRes.IsError || len(badRes.Content) == 0 || !strings.Contains(badRes.Content[0].Text, "forbidden") {
		t.Fatalf("expected actionable validation error, got: %+v", badRes)
	}
}

func TestMCP_HTMLPreview_HeadlessAndLiveBridge(t *testing.T) {
	workspaceDir := t.TempDir()
	imgBytes := makeVisualTestPNG(t, 16, 16)
	if err := os.WriteFile(filepath.Join(workspaceDir, "logo.png"), imgBytes, 0o644); err != nil {
		t.Fatalf("write logo.png: %v", err)
	}

	// 1. Headless (no desktop app socket): static checks pass, rendered=false, reports missingImages + warnings.
	headlessDir := t.TempDir()
	hHeadless := newServerHarness(t, mcp.Config{
		DataDir:      headlessDir,
		WorkspaceDir: workspaceDir,
		ThreadID:     "thr_preview_headless",
	})

	type previewMeta struct {
		Rendered        bool     `json:"rendered"`
		Reason          string   `json:"reason"`
		Width           int      `json:"width"`
		ContentHeight   int      `json:"contentHeight"`
		CapturedHeight  int      `json:"capturedHeight"`
		ConsoleMessages []string `json:"consoleMessages"`
		Warnings        []string `json:"warnings"`
		MissingImages   []string `json:"missingImages"`
		InlinedImages   int      `json:"inlinedImages"`
		Message         string   `json:"message"`
	}

	resH, rpcH := hHeadless.callTool("html_preview", map[string]any{
		"html": `<div><img src="logo.png"><img src="missing.png"><script src="https://cdn.example.com/x.js"></script></div>`,
	})
	if rpcH.Error != nil || resH.IsError {
		t.Fatalf("headless html_preview failed: rpc=%+v res=%+v", rpcH.Error, resH)
	}
	metaH := decodeToolJSON[previewMeta](t, resH)
	if metaH.Rendered || metaH.Reason != "desktop_app_unavailable" || metaH.Width != visual.DefaultPreviewWidth {
		t.Fatalf("unexpected headless preview meta: %+v", metaH)
	}
	if metaH.InlinedImages != 1 || len(metaH.MissingImages) != 1 || metaH.MissingImages[0] != "missing.png" {
		t.Fatalf("expected 1 inlined & 1 missing image, got: %+v", metaH)
	}
	if len(metaH.Warnings) == 0 {
		t.Fatalf("expected external script CSP warning, got none")
	}

	// 2. Banned vh unit returns actionable isError=true.
	vhRes, vhRPC := hHeadless.callTool("html_preview", map[string]any{
		"html": `<style>.box{height:100vh;}</style><div class="box">hi</div>`,
	})
	if vhRPC.Error != nil || !vhRes.IsError || !strings.Contains(vhRes.Content[0].Text, "vh") {
		t.Fatalf("expected vh rejection isError=true, got rpc=%+v res=%+v", vhRPC.Error, vhRes)
	}

	// 3. Live desktop preview bridge via mock browsermcp.Listen returns text JSON + real image block!
	sockDir := shortSocketTempDir(t)
	ln, err := browsermcp.Listen(sockDir)
	if err != nil {
		t.Fatalf("browsermcp.Listen: %v", err)
	}
	defer func() { _ = ln.Close() }()

	capturedPNG := makeVisualTestPNG(t, 40, 20)
	go func() {
		_ = browsermcp.Accept(ln, func(ctx context.Context, tool string, args json.RawMessage) (browsermcp.Reply, error) {
			if tool != browsermcp.InternalVisualPreviewTool {
				return browsermcp.Reply{}, os.ErrInvalid
			}
			var req browsermcp.VisualPreviewRequest
			if err := json.Unmarshal(args, &req); err != nil {
				return browsermcp.Reply{}, err
			}
			meta, _ := json.Marshal(browsermcp.VisualPreviewResult{
				Width:           req.Width,
				ContentHeight:   310,
				CapturedHeight:  310,
				ConsoleMessages: []string{"warn: test notice"},
			})
			return browsermcp.Reply{
				Text:     string(meta),
				Image:    capturedPNG,
				MimeType: "image/png",
			}, nil
		})
	}()

	hLive := newServerHarness(t, mcp.Config{
		DataDir:      sockDir,
		WorkspaceDir: workspaceDir,
		ThreadID:     "thr_preview_live",
	})
	resLive, rpcLive := hLive.callTool("html_preview", map[string]any{
		"html":       `<div><img src="logo.png"><h1>Live</h1></div>`,
		"width":      640,
		"appearance": "dark",
		"title":      "Live Preview",
	})
	if rpcLive.Error != nil || resLive.IsError {
		t.Fatalf("live html_preview failed: rpc=%+v res=%+v", rpcLive.Error, resLive)
	}
	if len(resLive.Content) != 2 {
		t.Fatalf("live html_preview content blocks = %d, want 2 (text + image)", len(resLive.Content))
	}
	if resLive.Content[0].Type != "text" {
		t.Fatalf("Content[0].Type = %q, want text", resLive.Content[0].Type)
	}
	metaLive := decodeToolJSON[previewMeta](t, resLive)
	if !metaLive.Rendered || metaLive.Width != 640 || metaLive.ContentHeight != 310 || metaLive.InlinedImages != 1 {
		t.Fatalf("unexpected live preview meta: %+v", metaLive)
	}
	if len(metaLive.ConsoleMessages) != 1 || metaLive.ConsoleMessages[0] != "warn: test notice" {
		t.Fatalf("consoleMessages = %v", metaLive.ConsoleMessages)
	}
	imgBlock := resLive.Content[1]
	if imgBlock.Type != "image" || imgBlock.MimeType != "image/png" {
		t.Fatalf("Content[1] = %+v, want type=image mimeType=image/png", imgBlock)
	}
	decodedPNG, err := base64.StdEncoding.DecodeString(imgBlock.Data)
	if err != nil || !bytes.Equal(decodedPNG, capturedPNG) {
		t.Fatalf("Content[1] PNG bytes mismatch: err=%v len=%d want %d", err, len(decodedPNG), len(capturedPNG))
	}
}

func TestMCP_HTMLRender_PublishUpdateAndStrictChecks(t *testing.T) {
	ctx := context.Background()
	srv, dataDir := startTestDaemon(t)
	fullCli := connectDaemonClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	agentCli := connectDaemonClient(t, srv, srv.Tokens().Agent, protocol.ScopeAgent)

	workspaceDir := t.TempDir()
	pngBytes := makeVisualTestPNG(t, 12, 12)
	if err := os.WriteFile(filepath.Join(workspaceDir, "chart.png"), pngBytes, 0o644); err != nil {
		t.Fatalf("write chart.png: %v", err)
	}
	if err := os.WriteFile(filepath.Join(workspaceDir, "report.html"), []byte(`<!doctype html><html><body><img src="chart.png"></body></html>`), 0o644); err != nil {
		t.Fatalf("write report.html: %v", err)
	}

	th, err := fullCli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		Kind:         protocol.ThreadKindThread,
		Title:        "HTML Render Thread",
		WorktreePath: workspaceDir,
	})
	if err != nil {
		t.Fatalf("ThreadCreate: %v", err)
	}

	h := newServerHarness(t, mcp.Config{
		DataDir:      dataDir,
		WorkspaceDir: workspaceDir,
		ThreadID:     th.ID,
		Client:       agentCli,
	})

	type renderResp struct {
		ID            string `json:"id"`
		Version       int    `json:"version"`
		Kind          string `json:"kind"`
		VisualKind    string `json:"visualKind"`
		Title         string `json:"title"`
		APIURL        string `json:"apiUrl"`
		FileURL       string `json:"fileUrl"`
		ArtifactPath  string `json:"artifactPath"`
		InlinedImages int    `json:"inlinedImages"`
		Message       string `json:"message"`
	}

	// 1. Render workspace HTML with local image inlining & daemon persistence.
	res1, rpc1 := h.callTool("html_render", map[string]any{
		"title": "Perf Report",
		"path":  "report.html",
	})
	if rpc1.Error != nil || res1.IsError {
		t.Fatalf("html_render v1 failed: rpc=%+v res=%+v", rpc1.Error, res1)
	}
	out1 := decodeToolJSON[renderResp](t, res1)
	if out1.Version != 1 || out1.Kind != "html_visual" || out1.VisualKind != "html" || out1.InlinedImages != 1 {
		t.Fatalf("unexpected html_render v1 response: %+v", out1)
	}
	if !strings.HasPrefix(out1.APIURL, "/api/visuals/"+out1.ID) || out1.ArtifactPath == "" {
		t.Fatalf("missing URLs/path: %+v", out1)
	}

	// 2. In-place update v1 -> v2 via id.
	res2, rpc2 := h.callTool("html_render", map[string]any{
		"id":    out1.ID,
		"title": "Perf Report v2",
		"html":  "<div>Updated Inline Report</div>",
	})
	if rpc2.Error != nil || res2.IsError {
		t.Fatalf("html_render v2 failed: rpc=%+v res=%+v", rpc2.Error, res2)
	}
	out2 := decodeToolJSON[renderResp](t, res2)
	if out2.ID != out1.ID || out2.Version != 2 {
		t.Fatalf("expected in-place v2 update, got: %+v", out2)
	}
	body, ct, err := fullCli.VisualDownload(ctx, out2.ID, 2)
	if err != nil || !strings.Contains(ct, "text/html") || !strings.Contains(string(body), "Updated Inline Report") {
		t.Fatalf("VisualDownload v2 = (%q, %q, %v)", string(body), ct, err)
	}

	// 3. Banned vh unit rejected.
	vhRes, vhRPC := h.callTool("html_render", map[string]any{
		"title": "Bad VH",
		"html":  `<div style="min-height: 100dvh">nope</div>`,
	})
	if vhRPC.Error != nil || !vhRes.IsError || !strings.Contains(vhRes.Content[0].Text, "dvh") {
		t.Fatalf("expected dvh rejection isError=true, got rpc=%+v res=%+v", vhRPC.Error, vhRes)
	}

	// 4. Missing local image rejected (StrictImages=true).
	missRes, missRPC := h.callTool("html_render", map[string]any{
		"title": "Missing Image",
		"html":  `<img src="does-not-exist.png">`,
	})
	if missRPC.Error != nil || !missRes.IsError || !strings.Contains(missRes.Content[0].Text, "does-not-exist.png") {
		t.Fatalf("expected missing local image rejection isError=true, got rpc=%+v res=%+v", missRPC.Error, missRes)
	}
}

func TestMCP_ShowImage_ValidFakeAndSymlinkEscape(t *testing.T) {
	ctx := context.Background()
	srv, dataDir := startTestDaemon(t)
	fullCli := connectDaemonClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	agentCli := connectDaemonClient(t, srv, srv.Tokens().Agent, protocol.ScopeAgent)

	workspaceDir := t.TempDir()
	outsideDir := t.TempDir()

	validPNG := makeVisualTestPNG(t, 48, 32)
	if err := os.WriteFile(filepath.Join(workspaceDir, "plot.png"), validPNG, 0o644); err != nil {
		t.Fatalf("write plot.png: %v", err)
	}
	if err := os.WriteFile(filepath.Join(workspaceDir, "fake.png"), []byte("not really a png"), 0o644); err != nil {
		t.Fatalf("write fake.png: %v", err)
	}
	outsidePNG := filepath.Join(outsideDir, "secret.png")
	if err := os.WriteFile(outsidePNG, validPNG, 0o644); err != nil {
		t.Fatalf("write secret.png: %v", err)
	}
	if err := os.Symlink(outsidePNG, filepath.Join(workspaceDir, "escape.png")); err != nil {
		t.Fatalf("symlink escape.png: %v", err)
	}

	th, err := fullCli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		Kind:         protocol.ThreadKindThread,
		Title:        "Image Thread",
		WorktreePath: workspaceDir,
	})
	if err != nil {
		t.Fatalf("ThreadCreate: %v", err)
	}

	h := newServerHarness(t, mcp.Config{
		DataDir:      dataDir,
		WorkspaceDir: workspaceDir,
		ThreadID:     th.ID,
		Client:       agentCli,
	})

	type imgResp struct {
		ID           string `json:"id"`
		Version      int    `json:"version"`
		Kind         string `json:"kind"`
		VisualKind   string `json:"visualKind"`
		Title        string `json:"title"`
		Description  string `json:"description"`
		Width        int    `json:"width"`
		Height       int    `json:"height"`
		ContentType  string `json:"contentType"`
		Bytes        int    `json:"bytes"`
		APIURL       string `json:"apiUrl"`
		FileURL      string `json:"fileUrl"`
		ArtifactPath string `json:"artifactPath"`
		Message      string `json:"message"`
	}

	// 1. Valid PNG publishes cleanly with dimensions and HTTP download parity.
	res, rpc := h.callTool("show_image", map[string]any{
		"path":    "plot.png",
		"caption": "Generated plot",
	})
	if rpc.Error != nil || res.IsError {
		t.Fatalf("show_image valid failed: rpc=%+v res=%+v", rpc.Error, res)
	}
	out := decodeToolJSON[imgResp](t, res)
	if out.Kind != "image_visual" || out.VisualKind != "image" || out.Title != "plot" || out.Description != "Generated plot" {
		t.Fatalf("unexpected show_image response: %+v", out)
	}
	if out.Width != 48 || out.Height != 32 || out.ContentType != "image/png" || out.Bytes != len(validPNG) {
		t.Fatalf("unexpected show_image dimensions/meta: %+v", out)
	}
	downloaded, ct, err := fullCli.VisualDownload(ctx, out.ID, out.Version)
	if err != nil || ct != "image/png" || !bytes.Equal(downloaded, validPNG) {
		t.Fatalf("VisualDownload image mismatch: err=%v ct=%q len=%d want %d", err, ct, len(downloaded), len(validPNG))
	}

	// 2. Fake PNG rejected with isError=true.
	fakeRes, fakeRPC := h.callTool("show_image", map[string]any{"path": "fake.png"})
	if fakeRPC.Error != nil || !fakeRes.IsError {
		t.Fatalf("expected fake PNG rejection isError=true, got rpc=%+v res=%+v", fakeRPC.Error, fakeRes)
	}

	// 3. Symlink escape rejected with JSONRPCInvalidParams.
	_, escRPC := h.callTool("show_image", map[string]any{"path": "escape.png"})
	if escRPC.Error == nil || escRPC.Error.Code != mcp.JSONRPCInvalidParams {
		t.Fatalf("expected symlink escape JSONRPCInvalidParams, got %+v", escRPC.Error)
	}
}
