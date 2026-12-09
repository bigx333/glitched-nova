package thread_test

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
	"glitched-nova/internal/ui/visuals"
)

func TestTimelineMermaidBlockRendersTogglesAndExpands(t *testing.T) {
	rt := visuals.NewRuntime(visuals.RuntimeConfig{})
	defer rt.Close()

	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	st.VisualRuntime = rt
	tid := "th-mermaid"
	now := time.Now()
	st.UpsertThread(protocol.Thread{ID: tid, Title: "Diagrams", Status: protocol.ThreadStatusIdle, CreatedAt: now, UpdatedAt: now})
	st.ActiveMessages[tid] = []protocol.Message{
		{ID: "m1", ThreadID: tid, Role: protocol.RoleUser, Text: "Draw the flow", CreatedAt: now, UpdatedAt: now},
		{ID: "m2", ThreadID: tid, Role: protocol.RoleAssistant, Text: "Here it is:\n\n```mermaid\nflowchart LR\n  Client --> Hub\n  Hub --> Agent\n```\n",
			CreatedAt: now.Add(time.Second), UpdatedAt: now.Add(time.Second)},
	}

	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, tid)
		rt.RenderLightbox()
	}, 980, 900)

	deadline := time.Now().Add(3 * time.Second)
	for !tt.HasText("mermaid · flowchart") {
		if time.Now().After(deadline) {
			t.Fatalf("diagram never rendered; texts=%q", tt.Texts())
		}
		time.Sleep(2 * time.Millisecond)
		tt.Frame()
	}
	if tt.HasText("Hub --> Agent") {
		t.Fatalf("diagram view must hide the source; texts=%q", tt.Texts())
	}

	if err := tt.Click("Show code"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Hub --> Agent") {
		t.Fatalf("source view must show the code; texts=%q", tt.Texts())
	}
	if err := tt.Click("Show diagram"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()

	if err := tt.Click("Expand diagram"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	lb := rt.Lightbox
	if !lb.Open.Peek() || lb.Mode.Peek() != visuals.LightboxImageGallery {
		t.Fatalf("lightbox open=%v mode=%v, want open image gallery", lb.Open.Peek(), lb.Mode.Peek())
	}
	items := lb.Images.Peek()
	if len(items) != 1 || items[0].Title != "Mermaid flowchart" {
		t.Fatalf("lightbox items = %+v", items)
	}
	cached, ok := rt.Images.Lookup(items[0])
	if !ok || cached.SVG == nil || cached.Width <= 0 || cached.Height <= 0 {
		t.Fatalf("SVG not cached for lightbox: ok=%v %+v", ok, cached)
	}
	if _, ok := tt.Find("Close lightbox"); !ok {
		t.Fatalf("lightbox dialog not shown; texts=%q", tt.Texts())
	}
}
