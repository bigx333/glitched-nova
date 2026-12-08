package panes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"glitched-nova/internal/browsermcp"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/visuals"
)

func TestAgentBrowserRoutesInternalVisualPreviewWithoutExposingPublicTool(t *testing.T) {
	// 1. Verify InternalVisualPreviewTool is NOT exposed in browsermcp's public tool list.
	for _, def := range browsermcp.Tools {
		if def.Name == browsermcp.InternalVisualPreviewTool {
			t.Fatalf("public browsermcp.Tools() must NEVER expose %q", browsermcp.InternalVisualPreviewTool)
		}
	}

	st := state.NewAppState(nil)
	mgr := panes.NewManager()
	defer mgr.Close()
	ab := mgr.AgentBrowser(st)

	// 2. Without a handler wired, calling __nova_visual_preview returns ErrNoApp.
	reqBytes, err := json.Marshal(browsermcp.VisualPreviewRequest{
		HTML:       "<h1>Draft</h1>",
		Width:      728,
		Appearance: "dark",
		Title:      "Draft Visual",
	})
	if err != nil {
		t.Fatalf("marshal req: %v", err)
	}
	if _, err := ab.Call(context.Background(), browsermcp.InternalVisualPreviewTool, reqBytes); !errors.Is(err, browsermcp.ErrNoApp) {
		t.Fatalf("expected ErrNoApp without handler, got %v", err)
	}

	// 3. With Manager.SetVisualPreviewHandler wired, returns PNG + diagnostics JSON.
	wantPNG := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 1, 2, 3}
	var gotReq browsermcp.VisualPreviewRequest
	mgr.SetVisualPreviewHandler(func(_ context.Context, req browsermcp.VisualPreviewRequest) (*browsermcp.VisualPreviewResult, error) {
		gotReq = req
		return &browsermcp.VisualPreviewResult{
			PNG:             wantPNG,
			Width:           req.Width,
			ContentHeight:   412,
			CapturedHeight:  412,
			ConsoleMessages: []string{"warn: chart legend wrapped"},
		}, nil
	})

	reply, err := ab.Call(context.Background(), browsermcp.InternalVisualPreviewTool, reqBytes)
	if err != nil {
		t.Fatalf("Call(InternalVisualPreviewTool): %v", err)
	}
	if gotReq.HTML != "<h1>Draft</h1>" || gotReq.Width != 728 || gotReq.Appearance != "dark" {
		t.Fatalf("unexpected decoded request: %+v", gotReq)
	}
	if reply.MimeType != "image/png" || !bytes.Equal(reply.Image, wantPNG) {
		t.Fatalf("expected PNG reply image, got mime=%q len=%d", reply.MimeType, len(reply.Image))
	}
	var meta browsermcp.VisualPreviewResult
	if err := json.Unmarshal([]byte(reply.Text), &meta); err != nil {
		t.Fatalf("decode reply metadata %q: %v", reply.Text, err)
	}
	if meta.Width != 728 || meta.ContentHeight != 412 || meta.CapturedHeight != 412 || len(meta.ConsoleMessages) != 1 {
		t.Fatalf("unexpected reply metadata: %+v", meta)
	}
}

func TestPanePreviewSupportsNovaVisualScheme(t *testing.T) {
	st := state.NewAppState(nil)
	rt := visuals.NewRuntime(visuals.RuntimeConfig{})
	defer rt.Close()
	st.VisualRuntime = rt

	tid := "thread-novavisual"
	mgr := panes.NewManager()
	defer mgr.Close()

	tabID := st.OpenVisualSidePane(tid, "vis_side_1", "file:///tmp/side-chart.html", "Throughput Chart")
	if tabID == "" {
		t.Fatal("expected non-empty tabID from OpenVisualSidePane")
	}
	layout := st.LayoutForThread(tid)
	leaf := layout.Root.FindNode(layout.ActivePaneID)
	if leaf == nil || leaf.ActiveTab() == nil || leaf.ActiveTab().ID != tabID {
		t.Fatalf("expected active PanePreview tab %q, got leaf=%+v", tabID, leaf)
	}
	tab := *leaf.ActiveTab()
	if !strings.HasPrefix(tab.Path, visuals.Scheme+"://v/vis_side_1/index.html") {
		t.Fatalf("expected novavisual:// tab.Path, got %q", tab.Path)
	}

	view := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, tab, leaf.ID, true)
	}
	tt, _, _ := renderInBothModes(t, view)

	if !tt.HasText("Throughput Chart") || !tt.HasText(tab.Path) {
		t.Fatalf("expected visual title and novavisual:// URL in PanePreview; texts=%q", tt.Texts())
	}
	if tt.HasText("No listening dev servers detected") {
		t.Fatalf("did not expect localhost ports strip for novavisual:// preview; texts=%q", tt.Texts())
	}
}
