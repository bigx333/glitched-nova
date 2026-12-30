package mobile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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
	var copiedText string
	rt := visuals.NewRuntime(visuals.RuntimeConfig{
		Actions: visuals.HostActions{
			CopyText: func(s string) { copiedText = s },
		},
	})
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
	messagesLoaded(st, sh, tid)
	tt := newPhoneTester(t, st, sh)

	// 1. html_preview renders quietly with crisp label "Previewed visual", in
	// the group of tool calls.
	tapByLabel(t, tt, "1 tool action")
	tt.Frame()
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

	// Mobile sheet bridge action renders confirmation bar inside sheet and waits for native tap.
	sheetTok := visuals.ExtractTokenFromURL(sh.VisualSheetURL)
	if sheetTok == "" {
		t.Fatalf("expected capability token in mobile sheet URL %q", sh.VisualSheetURL)
	}
	sheetBridgeBody, _ := json.Marshal(map[string]any{
		"token":         sheetTok,
		"type":          "copy",
		"text":          "canary-token-42",
		"userActivated": true,
	})
	sheetRec := httptest.NewRecorder()
	rt.Protocol.ServeHTTP(sheetRec, httptest.NewRequest(http.MethodPost, visuals.Scheme+"://v/vis_mob_h1/bridge", bytes.NewReader(sheetBridgeBody)))
	if sheetRec.Code != http.StatusOK {
		t.Fatalf("mobile sheet POST /bridge status = %d, want 200 (%s)", sheetRec.Code, sheetRec.Body.String())
	}
	tt.Frame()
	if copiedText != "" {
		t.Fatalf("mobile copy executed before confirmation: %q", copiedText)
	}
	if !tt.HasText("canary-token-42") {
		t.Fatalf("expected copy confirmation bar inside mobile sheet; texts=%q", tt.Texts())
	}
	tapByLabel(t, tt, "Copy")
	if copiedText != "canary-token-42" {
		t.Fatalf("confirmed mobile CopyText = %q, want canary-token-42", copiedText)
	}
	if tt.HasText("canary-token-42") {
		t.Fatalf("expected mobile confirmation bar cleared after tap; texts=%q", tt.Texts())
	}

	// 4. Tapping Close dismisses the mobile visual sheet cleanly.
	tapByLabel(t, tt, "Close")
	if sh.VisualSheetOpen {
		t.Fatal("expected mobile visual sheet closed after tapping Close")
	}
}

// awayWidgetFetcher has a widget on a machine that is away at first.
type awayWidgetFetcher struct {
	mu   sync.Mutex
	why  error
	data []byte
}

func (f *awayWidgetFetcher) FetchContent(context.Context, string, int, string) ([]byte, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.data, "application/json", f.why
}

func (*awayWidgetFetcher) SaveUIState(context.Context, string, string) error { return nil }

// A widget whose machine is away says so, and "Try again" loads it.
func TestWidgetThatFailedIsRetried(t *testing.T) {
	const why = "build-box is asleep. Wake it, then try again."
	f := &awayWidgetFetcher{why: errors.New(why), data: []byte(`{"version":1,"root":{"type":"text","text":"Back again"}}`)}
	onUI := make(chan func(), 64)
	rt := visuals.NewRuntime(visuals.RuntimeConfig{Fetcher: f, OnUI: func(fn func()) { onUI <- fn }})
	defer rt.Close()
	st := state.NewAppState(&mockMobileBackend{})
	st.Sound.SetMuted(true)
	st.VisualRuntime = rt
	tid, now := "th-away-widget", time.Now()
	st.UpsertThread(protocol.Thread{ID: tid, Title: "Away", Status: protocol.ThreadStatusIdle, CreatedAt: now, UpdatedAt: now})
	st.ActiveMessages[tid] = []protocol.Message{{ID: "m1", ThreadID: tid, Role: protocol.RoleUser, Text: "Show it", CreatedAt: now, UpdatedAt: now}}
	st.ActiveTurnItems[tid] = []protocol.TurnItem{{
		ID: "ti-1", ThreadID: tid, Kind: protocol.TurnItemMCPTool, Phase: protocol.TurnPhaseDone, ToolName: "show_visual", CreatedAt: now,
		OutputPreview: `{"id":"vis_away","version":1,"kind":"widget_visual","visualKind":"widget","title":"Crew load"}`,
	}}
	st.Connection = state.ConnConnected
	sh := NewShell()
	sh.ActiveTab = TabChat
	sh.ActiveThreadID = tid
	messagesLoaded(st, sh, tid)
	tt := newPhoneTester(t, st, sh)
	wait := func(text string) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); !strings.Contains(strings.Join(tt.Texts(), "\n"), text); time.Sleep(5 * time.Millisecond) {
			for len(onUI) > 0 {
				(<-onUI)()
			}
			tt.Frame()
			if time.Now().After(end) {
				t.Fatalf("no %q; texts=%q", text, tt.Texts())
			}
		}
	}
	wait(why)
	tt.Frame()
	f.mu.Lock()
	f.why = nil
	f.mu.Unlock()
	if err := tt.Click("Try again"); err != nil {
		t.Fatal(err)
	}
	wait("Back again")
}
