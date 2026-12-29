package state_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/visuals"
	"glitched-nova/internal/visual"
)

type fakeVisualBackend struct {
	state.BaseBackend
	mu      sync.Mutex
	visuals map[string]protocol.VisualArtifact
	byID    map[string][]byte
}

func (f *fakeVisualBackend) VisualList(_ context.Context, p protocol.VisualListParams) (*protocol.VisualListResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var list []protocol.VisualArtifact
	for _, art := range f.visuals {
		if p.ThreadID == "" || art.ThreadID == p.ThreadID {
			list = append(list, art)
		}
	}
	return &protocol.VisualListResult{Visuals: list}, nil
}

func (f *fakeVisualBackend) VisualGet(_ context.Context, p protocol.VisualGetParams) (*protocol.VisualGetResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	art, ok := f.visuals[p.ID]
	if !ok {
		return nil, state.ErrBackendUnavailable
	}
	return &protocol.VisualGetResult{Artifact: art}, nil
}

func (f *fakeVisualBackend) VisualDownload(_ context.Context, id string, _ int) ([]byte, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if data, ok := f.byID[id]; ok {
		return data, "text/html; charset=utf-8", nil
	}
	return nil, "", state.ErrBackendUnavailable
}

func TestParseVisualTurnItemDisplayToolsPrefixesAndEnvelopes(t *testing.T) {
	// 1. Tool classification helpers across provider prefixes.
	for _, name := range []string{
		"show_visual", "mcp__nova__show_visual", "mcp_nova_show_visual", "nova:show_visual", "nova/show_visual", "nova.show_visual",
		"html_render", "mcp__nova__html_render", "nova:html_render",
		"show_image", "mcp__nova__show_image", "nova.show_image",
	} {
		if !state.IsDisplayVisualTool(name) {
			t.Fatalf("IsDisplayVisualTool(%q) = false, want true", name)
		}
		if state.IsVisualPreviewTool(name) {
			t.Fatalf("IsVisualPreviewTool(%q) = true, want false", name)
		}
	}
	for _, previewName := range []string{"html_preview", "mcp__nova__html_preview", "mcp_nova_html_preview", "nova:html_preview", "nova/html_preview"} {
		if !state.IsVisualPreviewTool(previewName) {
			t.Fatalf("IsVisualPreviewTool(%q) = false, want true", previewName)
		}
		if state.IsDisplayVisualTool(previewName) {
			t.Fatalf("IsDisplayVisualTool(%q) = true, want false", previewName)
		}
		if _, ok := state.ParseVisualTurnItem(protocol.TurnItem{ToolName: previewName, OutputPreview: `{"rendered":true}`}, ""); ok {
			t.Fatalf("ParseVisualTurnItem(%q) = true, want false", previewName)
		}
	}

	// 2. show_visual with inline validated WidgetSpec.
	widgetSpec := visual.WidgetSpec{
		Version: 1,
		State:   map[string]any{"tab": "overview"},
		Root: visual.Node{
			Type: visual.NodeText,
			Text: "Latency p95: 42ms",
		},
	}
	specJSON, err := json.Marshal(widgetSpec)
	if err != nil {
		t.Fatalf("marshal spec: %v", err)
	}
	widgetOut := `{"id":"vis_w1","version":2,"kind":"widget_visual","visualKind":"widget","title":"Service KPIs","description":"Live latency","spec":` + string(specJSON) + `}`
	wVis, ok := state.ParseVisualTurnItem(protocol.TurnItem{
		ID:            "ti-w1",
		ToolName:      "mcp__nova__show_visual",
		Phase:         protocol.TurnPhaseDone,
		OutputPreview: widgetOut,
	}, "")
	if !ok || wVis.VisualKind != visual.KindWidget || wVis.ID != "vis_w1" || wVis.Version != 2 || wVis.Title != "Service KPIs" || wVis.ToolKey != "show_visual" {
		t.Fatalf("unexpected show_visual parse: ok=%v vis=%+v", ok, wVis)
	}
	if wVis.Widget == nil || wVis.Widget.Root.Text != "Latency p95: 42ms" {
		t.Fatalf("expected inline WidgetSpec decoded, got %+v", wVis.Widget)
	}

	// 3. html_render v1 (legacy) and v2 (version + apiUrl).
	v1Vis, ok := state.ParseVisualTurnItem(protocol.TurnItem{
		ID:            "ti-h1",
		ToolName:      "html_render",
		Phase:         protocol.TurnPhaseDone,
		OutputPreview: `{"kind":"html_visual","title":"Legacy Graph","fileUrl":"file:///tmp/legacy.html","artifactPath":"/tmp/legacy.html"}`,
	}, "")
	if !ok || v1Vis.VisualKind != visual.KindHTML || v1Vis.Version != 1 || v1Vis.FileURL != "file:///tmp/legacy.html" {
		t.Fatalf("unexpected html_render v1 parse: ok=%v vis=%+v", ok, v1Vis)
	}

	v2Vis, ok := state.ParseVisualTurnItem(protocol.TurnItem{
		ID:            "ti-h2",
		ToolName:      "nova:html_render",
		Phase:         protocol.TurnPhaseDone,
		OutputPreview: `{"id":"vis_h2","version":3,"kind":"html_visual","visualKind":"html","title":"Pipeline v3","description":"Refined","height":520,"apiUrl":"/api/visuals/vis_h2?v=3","fileUrl":"file:///tmp/pipe.html"}`,
	}, "")
	if !ok || v2Vis.VisualKind != visual.KindHTML || v2Vis.ID != "vis_h2" || v2Vis.Version != 3 || v2Vis.Height != 520 || v2Vis.APIURL != "/api/visuals/vis_h2?v=3" {
		t.Fatalf("unexpected html_render v2 parse: ok=%v vis=%+v", ok, v2Vis)
	}

	// 4. show_image + tool_call envelope unwrapping.
	imgWrapped, ok := state.ParseVisualTurnItem(protocol.TurnItem{
		ID:            "ti-img1",
		ToolName:      "tool_call",
		Phase:         protocol.TurnPhaseDone,
		OutputPreview: `{"tool":"show_image","result":{"id":"vis_img_1","version":1,"kind":"image_visual","visualKind":"image","title":"Architecture Diagram","description":"Rendered PNG","width":1200,"height":800,"contentType":"image/png","fileUrl":"file:///tmp/arch.png"}}`,
	}, "")
	if !ok || imgWrapped.VisualKind != visual.KindImage || imgWrapped.ID != "vis_img_1" || imgWrapped.Width != 1200 || imgWrapped.Height != 800 || imgWrapped.ToolKey != "show_image" {
		t.Fatalf("unexpected wrapped show_image parse: ok=%v vis=%+v", ok, imgWrapped)
	}

	// 5. tool_call wrapping html_preview must NOT parse as a display visual.
	if _, ok := state.ParseVisualTurnItem(protocol.TurnItem{
		ID:            "ti-prev-wrap",
		ToolName:      "tool_call",
		Phase:         protocol.TurnPhaseDone,
		OutputPreview: `{"tool":"html_preview","result":{"rendered":true,"width":728}}`,
	}, ""); ok {
		t.Fatal("expected tool_call(html_preview) NOT to parse as display visual")
	}

	// 6. Failed display tool sets Failed=true and concise ErrorText.
	failedVis, ok := state.ParseVisualTurnItem(protocol.TurnItem{
		ID:           "ti-fail",
		ToolName:     "mcp_nova_show_visual",
		Phase:        protocol.TurnPhaseFailed,
		InputSummary: `{"title":"Broken Chart"}`,
		Error:        "root.children[0].color: forbidden raw CSS property\nstack trace...",
	}, "")
	if !ok || !failedVis.Failed || failedVis.Title != "Broken Chart" || !strings.Contains(failedVis.ErrorText, "forbidden raw CSS property") || strings.Contains(failedVis.ErrorText, "\n") {
		t.Fatalf("unexpected failed parse: ok=%v vis=%+v", ok, failedVis)
	}
}

func TestHydrateThreadVisualsTableHintAndSidePane(t *testing.T) {
	now := time.Now()
	be := &fakeVisualBackend{
		visuals: map[string]protocol.VisualArtifact{
			"vis_1": {
				ID:          "vis_1",
				ThreadID:    "th-1",
				Kind:        protocol.VisualKindHTML,
				Version:     1,
				Title:       "Latency Overview",
				UIStateJSON: `{"range":"1h"}`,
				FileURL:     "file:///tmp/latency.html",
				CreatedAt:   now,
				UpdatedAt:   now,
			},
		},
	}
	st := state.NewAppState(be)
	rt := visuals.NewRuntime(visuals.RuntimeConfig{})
	defer rt.Close()
	st.VisualRuntime = rt

	// 1. HydrateThreadVisuals populates VisualArtifacts + LatestVisualMeta.
	if err := st.HydrateThreadVisuals(context.Background(), "th-1"); err != nil {
		t.Fatalf("HydrateThreadVisuals: %v", err)
	}
	meta, ok := st.LatestVisualMeta("vis_1")
	if !ok || meta.Version != 1 || meta.UIStateJSON != `{"range":"1h"}` {
		t.Fatalf("unexpected hydrated meta: ok=%v meta=%+v", ok, meta)
	}

	// 2. TableVisualArtifacts update hint refreshes v1 -> v2 metadata.
	be.mu.Lock()
	be.visuals["vis_1"] = protocol.VisualArtifact{
		ID:          "vis_1",
		ThreadID:    "th-1",
		Kind:        protocol.VisualKindHTML,
		Version:     2,
		Title:       "Latency Overview v2",
		UIStateJSON: `{"range":"24h"}`,
		FileURL:     "file:///tmp/latency.html",
		CreatedAt:   now,
		UpdatedAt:   now.Add(time.Second),
	}
	be.mu.Unlock()

	st.ApplyHint(protocol.HintEvent{
		Seq:      42,
		Table:    protocol.TableVisualArtifacts,
		Op:       protocol.HintUpdate,
		EntityID: "vis_1",
		Scopes:   protocol.HintScopes{ThreadID: "th-1"},
	})
	meta2, ok := st.LatestVisualMeta("vis_1")
	if !ok || meta2.Version != 2 || meta2.UIStateJSON != `{"range":"24h"}` {
		t.Fatalf("expected v2 after TableVisualArtifacts hint, got ok=%v meta=%+v", ok, meta2)
	}

	// 3. OpenVisualSidePane binds novavisual:// URL and reuses tab on repeat call.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "latency.html"), []byte("<p>p95"), 0o644); err != nil {
		t.Fatal(err)
	}
	st.UpsertThread(protocol.Thread{ID: "th-1", WorktreePath: root})
	latencyURL := "file://" + filepath.Join(root, "latency.html")
	tabID := st.OpenVisualSidePane("th-1", "vis_1", latencyURL, "Latency Overview v2")
	if tabID == "" {
		t.Fatal("expected non-empty tabID from OpenVisualSidePane")
	}
	if !strings.HasPrefix(st.PreviewURLs["th-1"], visuals.Scheme+"://v/vis_1/index.html") {
		t.Fatalf("expected novavisual:// side-pane URL, got %q", st.PreviewURLs["th-1"])
	}
	if st.VisualSidePaneID(tabID) != "vis_1" || st.VisualSidePaneExternalURL(tabID) != latencyURL {
		t.Fatalf("unexpected side-pane metadata: id=%q ext=%q", st.VisualSidePaneID(tabID), st.VisualSidePaneExternalURL(tabID))
	}
	tabID2 := st.OpenVisualSidePane("th-1", "vis_1", latencyURL, "Latency Overview v2")
	if tabID2 != tabID {
		t.Fatalf("expected repeat OpenVisualSidePane to focus existing tab %q, got %q", tabID, tabID2)
	}

	// 4. OpenWorkspaceFile opens PaneFile and records pending jump line.
	fileTabID := st.OpenWorkspaceFile("th-1", "internal/ui/state/visuals.go", 88)
	if fileTabID == "" {
		t.Fatal("expected non-empty fileTabID from OpenWorkspaceFile")
	}
	if gotLine := st.TakePendingFileLine("th-1", fileTabID); gotLine != 88 {
		t.Fatalf("TakePendingFileLine = %d, want 88", gotLine)
	}

	// 5. TableVisualArtifacts delete hint prunes metadata.
	st.ApplyHint(protocol.HintEvent{
		Seq:      43,
		Table:    protocol.TableVisualArtifacts,
		Op:       protocol.HintDelete,
		EntityID: "vis_1",
	})
	if _, exists := st.LatestVisualMeta("vis_1"); exists {
		t.Fatal("expected vis_1 removed after HintDelete")
	}
}

func TestVisualFileOpensOnlyFromThreadsFolders(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file := func(parts ...string) string {
		path := filepath.Join(append([]string{base}, parts...)...)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	outside, link := file("outside", "secret"), filepath.Join(base, "work", "link")
	inWork := file("work", "page.html")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	st := state.NewAppState(nil)
	st.LocalDataDir = filepath.Join(base, "work", "data")
	st.UpsertThread(protocol.Thread{ID: "th-1", WorktreePath: filepath.Join(base, "work")})
	st.UpsertThread(protocol.Thread{ID: "far", HostID: "other", WorktreePath: filepath.Join(base, "work")})

	for _, ok := range []string{inWork, file("work", "data", "visuals", "v.html"), file("work", "data", "html-artifacts", "v.html"), file("work", "data", "scratch", "th-1", "v.html")} {
		if st.OpenVisualArtifact("th-1", "file://"+ok, "Report") == "" || st.PreviewURLs["th-1"] != "file://"+ok {
			t.Errorf("%s did not open: %+v", ok, st.Toasts)
		}
	}
	st.PreviewURLs = nil
	for _, bad := range []string{outside, link, filepath.Join(base, "work"), file("work", "data", "ipc-token"), file("work", "data", "scratch", "th-2", "v.html"), filepath.Join(base, "work", "..", "outside", "secret"), filepath.Join(base, "none")} {
		if st.OpenVisualArtifact("th-1", "file://"+bad, "Report") != "" || st.OpenVisualSidePane("th-1", "", "file://"+bad, "Report") != "" {
			t.Errorf("%s opened", bad)
		}
	}
	if st.OpenVisualSidePane("far", "", "file://"+inWork, "Report") != "" || len(st.PreviewURLs) != 0 {
		t.Errorf("a file of another machine's thread opened: %v", st.PreviewURLs)
	}
	if st.OpenVisualArtifact("th-1", "https://example.com/", "Report") == "" {
		t.Error("a web address no longer opens")
	}
}

func TestParseVisualTurnItemNonVisualFastPath(t *testing.T) {
	largeJSON := `{"status":"ok","result":{"threads":[` + strings.Repeat(`{"id":"t","title":"crew member","status":"working"},`, 200) + `{"id":"end"}]}}`
	truncatedCode := "func main() {\n" + strings.Repeat("\tfmt.Println(map[string]any{\"k\": \"v\"})\n", 200)

	for _, item := range []protocol.TurnItem{
		{ID: "bash-1", ToolName: "Bash", Phase: protocol.TurnPhaseDone, OutputPreview: truncatedCode, InputSummary: `{"command":"go test ./..."}`},
		{ID: "crew-1", ToolName: "mcp__nova__delegate_task", Phase: protocol.TurnPhaseDone, OutputPreview: largeJSON, InputSummary: `{"task":"check"}`},
		{ID: "wrap-1", ToolName: "tool_call", Phase: protocol.TurnPhaseDone, OutputPreview: `{"tool":"delegate_task","result":` + largeJSON + `}`},
	} {
		if _, ok := state.ParseVisualTurnItem(item, largeJSON); ok {
			t.Fatalf("ParseVisualTurnItem(%s) = true, want false", item.ID)
		}
	}

	// Legacy tool_call wrapping html_render in InputSummary (including \u escapes) with only fileUrl in output.
	for _, in := range []string{`{"tool":"html_render","title":"Legacy Input Wrap"}`, `{"tool":"html\u005frender","title":"Escaped Wrap"}`} {
		legacyHTML, ok := state.ParseVisualTurnItem(protocol.TurnItem{
			ID:            "ti-legacy-input-wrap",
			ToolName:      "tool_call",
			Phase:         protocol.TurnPhaseDone,
			InputSummary:  in,
			OutputPreview: `{"fileUrl":"file:///tmp/input-wrap.html"}`,
		}, "")
		if !ok || legacyHTML.VisualKind != visual.KindHTML || legacyHTML.FileURL != "file:///tmp/input-wrap.html" {
			t.Fatalf("expected legacy input-wrapped html_render (%s) to retain fileUrl, got ok=%v vis=%+v", in, ok, legacyHTML)
		}
	}

	// Escaped output wrapper with no tool name in InputSummary.
	escapedOut, ok := state.ParseVisualTurnItem(protocol.TurnItem{
		ID:            "ti-escaped-out-wrap",
		ToolName:      "tool_call",
		Phase:         protocol.TurnPhaseDone,
		OutputPreview: `{"tool":"html\u005frender","result":{"fileUrl":"file:///tmp/view.html"}}`,
	}, "")
	if !ok || escapedOut.VisualKind != visual.KindHTML || escapedOut.FileURL != "file:///tmp/view.html" {
		t.Fatalf("expected escaped output wrapper to parse, got ok=%v vis=%+v", ok, escapedOut)
	}

	// Ensure non-visual tool calls allocate nothing on the fast path.
	item := protocol.TurnItem{
		ID:            "bash-alloc",
		ToolName:      "Bash",
		Phase:         protocol.TurnPhaseDone,
		OutputPreview: truncatedCode,
		InputSummary:  `{"command":"go test ./..."}`,
	}
	if allocs := testing.AllocsPerRun(20, func() {
		if _, ok := state.ParseVisualTurnItem(item, largeJSON); ok {
			t.Fatal("unexpected visual match")
		}
	}); allocs > 0 {
		t.Fatalf("ParseVisualTurnItem non-visual fast path allocated %.1f times, want 0", allocs)
	}
}

func TestTrackThreadMessagesIsolatesBackgroundCrewStreaming(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	st.UpsertThread(protocol.Thread{ID: "cap-1", Title: "Captain", Kind: protocol.ThreadKindCaptain, Status: protocol.ThreadStatusIdle})
	st.UpsertThread(protocol.Thread{ID: "crew-1", Title: "Crew 1", Kind: protocol.ThreadKindSubagent, CaptainID: "cap-1", Status: protocol.ThreadStatusWorking})

	capBefore := st.TrackThreadMessages("cap-1")
	crewBefore := st.TrackThreadMessages("crew-1")
	threadsBefore := st.Track(state.DomainThreads)

	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Seq:      1,
			ThreadID: "crew-1",
			RunID:    "run-1",
			Kind:     protocol.DeltaTextDelta,
			Text:     &protocol.TextDelta{MessageID: "m-1", Delta: "hello from crew"},
		},
	})
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Seq:      2,
			ThreadID: "crew-1",
			RunID:    "run-1",
			Kind:     protocol.DeltaToolActivity,
			ToolActivity: &protocol.ToolActivityDelta{
				ItemID:   "ti-1",
				ToolName: "Bash",
				Phase:    protocol.TurnPhaseRunning,
				Preview:  `{"ok":true}`,
			},
		},
	})

	if got := st.TrackThreadMessages("cap-1"); got != capBefore {
		t.Fatalf("captain thread message signal changed from %d to %d on crew streaming delta", capBefore, got)
	}
	if got := st.Track(state.DomainThreads); got != threadsBefore {
		t.Fatalf("DomainThreads changed from %d to %d on streaming text/tool delta", threadsBefore, got)
	}
	if got := st.TrackThreadMessages("crew-1"); got == crewBefore {
		t.Fatalf("crew thread message signal did not advance from %d", crewBefore)
	}

	// CDC message.list reload for the crew thread (which calls ReconcileRuntimeRequests)
	// must also leave the Captain thread and DomainThreads untouched when requests don't change.
	crewAfterDelta := st.TrackThreadMessages("crew-1")
	st.ApplyMessageList("crew-1", protocol.MessageListResult{
		Messages:  []protocol.Message{{ID: "m-1", ThreadID: "crew-1", Role: protocol.RoleAssistant, Text: "hello from crew"}},
		TurnItems: []protocol.TurnItem{{ID: "ti-1", ThreadID: "crew-1", ToolName: "Bash", Phase: protocol.TurnPhaseDone}},
	})
	if got := st.TrackThreadMessages("cap-1"); got != capBefore {
		t.Fatalf("captain thread message signal changed from %d to %d on crew ApplyMessageList", capBefore, got)
	}
	if got := st.Track(state.DomainThreads); got != threadsBefore {
		t.Fatalf("DomainThreads changed from %d to %d on crew ApplyMessageList with unchanged requests", threadsBefore, got)
	}
	if got := st.TrackThreadMessages("crew-1"); got == crewAfterDelta {
		t.Fatalf("crew thread message signal did not advance on ApplyMessageList")
	}

	// Reply-action delta for the crew thread must not wake the Captain thread.
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Seq:      3,
			ThreadID: "crew-1",
			Kind:     protocol.DeltaReplyAction,
			ReplyAction: &protocol.ReplyActionDelta{
				Action: protocol.ReplyAction{ID: "act-1", ThreadID: "crew-1", Label: "Open"},
			},
		},
	})
	if got := st.TrackThreadMessages("cap-1"); got != capBefore {
		t.Fatalf("captain thread message signal changed from %d to %d on crew reply action delta", capBefore, got)
	}

	// Global Touch(DomainMessages) and Notify() still wake per-thread subscribers.
	st.Touch(state.DomainMessages)
	if got := st.TrackThreadMessages("cap-1"); got == capBefore {
		t.Fatalf("Touch(DomainMessages) did not wake captain thread message signal")
	}
}
