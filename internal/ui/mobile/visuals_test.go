package mobile

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/visuals"
	"glitched-nova/internal/visual"
)

func TestMobileShowVisualInlineAndHTMLRenderSheet(t *testing.T) {
	be := &mockMobileBackend{}
	st := state.NewAppState(be)
	st.Sound.SetMuted(true)
	st.Connection = state.ConnConnected
	rt := visuals.NewRuntime(visuals.RuntimeConfig{})
	defer rt.Close()
	st.VisualRuntime = rt

	now := time.Now()
	tid := "thr-mob-vis"
	st.UpsertThread(protocol.Thread{
		ID:        tid,
		Title:     "Mobile Visuals",
		Status:    protocol.ThreadStatusIdle,
		CreatedAt: now,
		UpdatedAt: now,
	})
	st.ActiveMessages[tid] = []protocol.Message{
		{ID: "m-1", ThreadID: tid, Role: protocol.RoleUser, Text: "Show deployment health", CreatedAt: now, UpdatedAt: now},
	}

	spec := visual.WidgetSpec{
		Version: 1,
		State:   map[string]any{"env": "staging"},
		Root: visual.Node{
			Type: visual.NodeColumn,
			Children: []visual.Node{
				{Type: visual.NodeText, Text: "Target env: {{env}}"},
				{
					Type:   visual.NodeButton,
					Label:  "Promote to Prod",
					Action: &visual.Action{Type: visual.ActionSet, StateKey: "env", Value: "production"},
				},
			},
		},
	}
	specJSON, err := json.Marshal(spec)
	if err != nil {
		t.Fatalf("marshal spec: %v", err)
	}

	st.ActiveTurnItems[tid] = []protocol.TurnItem{
		{
			ID:            "ti-mob-prev",
			ThreadID:      tid,
			Kind:          protocol.TurnItemMCPTool,
			Phase:         protocol.TurnPhaseDone,
			ToolName:      "html_preview",
			OutputPreview: `{"rendered":true}`,
			CreatedAt:     now,
		},
		{
			ID:            "ti-mob-widget",
			ThreadID:      tid,
			Kind:          protocol.TurnItemMCPTool,
			Phase:         protocol.TurnPhaseDone,
			ToolName:      "show_visual",
			OutputPreview: `{"id":"vis_mob_w1","version":1,"kind":"widget_visual","visualKind":"widget","title":"Deploy Health","spec":` + string(specJSON) + `}`,
			CreatedAt:     now.Add(time.Second),
		},
		{
			ID:            "ti-mob-html",
			ThreadID:      tid,
			Kind:          protocol.TurnItemMCPTool,
			Phase:         protocol.TurnPhaseDone,
			ToolName:      "html_render",
			OutputPreview: `{"id":"vis_mob_h1","version":2,"kind":"html_visual","visualKind":"html","title":"Canary Graph","description":"Error rate over 24h","apiUrl":"/api/visuals/vis_mob_h1?v=2"}`,
			CreatedAt:     now.Add(2 * time.Second),
		},
	}

	sh := NewShell()
	sh.ActiveTab = TabChat
	sh.ActiveThreadID = tid
	sh.MessagesLoaded[tid] = true
	tt := newPhoneTester(st, sh)

	// 1. html_preview renders quietly with crisp label "Previewed visual".
	if !tt.HasText("Previewed visual") {
		t.Fatalf("expected html_preview row labeled 'Previewed visual'; texts=%q", tt.Texts())
	}

	// 2. show_visual renders natively inline and responds to native button taps.
	for _, want := range []string{"Deploy Health", "Target env: staging", "Promote to Prod"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in inline mobile widget; texts=%q", want, tt.Texts())
		}
	}
	tapByLabel(t, tt, "Promote to Prod")
	if !tt.HasText("Target env: production") {
		t.Fatalf("expected mobile widget state updated to production; texts=%q", tt.Texts())
	}

	// 3. html_render v2 card shows title, version chip, and opens in-app novavisual:// modal sheet.
	for _, want := range []string{"Interactive Visual", "Canary Graph", "v2", "Open Visual"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in mobile HTML visual card; texts=%q", want, tt.Texts())
		}
	}
	tapByLabel(t, tt, "Open Visual")
	if !sh.VisualSheetOpen {
		t.Fatal("expected mobile visual modal sheet open after tapping Open Visual")
	}
	if !strings.HasPrefix(sh.VisualSheetURL, visuals.Scheme+"://v/vis_mob_h1/index.html") {
		t.Fatalf("expected mobile visual sheet URL to use novavisual://, got %q", sh.VisualSheetURL)
	}
	if !tt.HasText("Close") {
		t.Fatalf("expected Close button inside mobile visual sheet; texts=%q", tt.Texts())
	}

	// 4. Tapping Close dismisses the mobile visual sheet cleanly.
	tapByLabel(t, tt, "Close")
	if sh.VisualSheetOpen {
		t.Fatal("expected mobile visual sheet closed after tapping Close")
	}
}
