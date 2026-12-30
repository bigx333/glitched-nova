package thread_test

import (
	"strings"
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
	t.Cleanup(tt.Close)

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

// TestTimelineMermaidNoOverlap renders messages holding one and two
// diagrams with a message after each: each row holds its diagrams, and the
// next row starts a list gap below it, in fit-content user bubbles and
// full-width assistant rows alike.
func TestTimelineMermaidNoOverlap(t *testing.T) {
	const (
		// Wider than any message column, so layout narrows it.
		flow = "```mermaid\nflowchart LR\n  A[Client application] --> B[Gateway hub] --> C[Agent runner] --> D[Tool executor] --> E[Result store] --> F[Notifier]\n```\n"
		seq  = "```mermaid\nsequenceDiagram\n  Alice->>Bob: Hello Bob, how are you?\n  Bob-->>Alice: Fine, thanks\n  Alice->>Bob: Great\n```\n"
	)
	for _, tc := range []struct {
		name string
		role protocol.MessageRole
		text string
		n    int
	}{
		{"user flowchart", protocol.RoleUser, "Here:\n\n" + flow, 1},
		{"user sequence", protocol.RoleUser, "Here:\n\n" + seq, 1},
		{"user both", protocol.RoleUser, "Here:\n\n" + flow + "\nAnd:\n\n" + seq, 2},
		{"assistant flowchart", protocol.RoleAssistant, "Here:\n\n" + flow, 1},
		{"assistant sequence", protocol.RoleAssistant, "Here:\n\n" + seq, 1},
		{"assistant both", protocol.RoleAssistant, "Here:\n\n" + flow + "\nAnd:\n\n" + seq, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := visuals.NewRuntime(visuals.RuntimeConfig{})
			defer rt.Close()
			st := state.NewAppState(nil)
			st.Sound.SetMuted(true)
			st.VisualRuntime = rt
			tid := "th-overlap"
			now := time.Now()
			st.UpsertThread(protocol.Thread{ID: tid, Title: "Diagrams", Status: protocol.ThreadStatusIdle, CreatedAt: now, UpdatedAt: now})
			const next = "Next message marker"
			st.ActiveMessages[tid] = []protocol.Message{
				{ID: "m1", ThreadID: tid, Role: tc.role, Text: tc.text, CreatedAt: now, UpdatedAt: now},
				{ID: "m2", ThreadID: tid, Role: tc.role, Text: next, CreatedAt: now.Add(time.Second), UpdatedAt: now.Add(time.Second)},
			}
			tt := ui.NewTester(func() {
				theme.ApplySystemTheme(theme.Overrides{})
				thread.ChatView(st, tid)
			}, 980, 2000)
			t.Cleanup(tt.Close)

			// diagrams are the diagrams' boxes; rows the message rows, by
			// the start of their text.
			var diagrams []ui.Rect
			rows := map[string]ui.Rect{}
			scan := func() {
				diagrams, rows = nil, map[string]ui.Rect{}
				for _, a := range tt.AccessAll() {
					switch {
					case a.Name == "Expand mermaid diagram":
						diagrams = append(diagrams, a.Bounds)
					case a.Role == ui.RoleListItem && strings.HasPrefix(a.Name, "Here:"):
						rows["m1"] = a.Bounds
					case a.Role == ui.RoleListItem && strings.HasPrefix(a.Name, next):
						rows["m2"] = a.Bounds
					}
				}
			}
			deadline := time.Now().Add(3 * time.Second)
			for scan(); len(diagrams) < tc.n; scan() {
				if time.Now().After(deadline) {
					t.Fatalf("diagrams never rendered; texts=%q", tt.Texts())
				}
				time.Sleep(2 * time.Millisecond)
				tt.Frame()
			}
			for range 5 {
				tt.Frame()
			}
			scan()
			m1, ok1 := rows["m1"]
			m2, ok2 := rows["m2"]
			if !ok1 || !ok2 {
				t.Fatalf("rows not found: %v", rows)
			}
			m1Bottom := m1.Y + m1.H
			for _, d := range diagrams {
				if d.Y+d.H > m1Bottom+0.5 {
					t.Errorf("diagram %v ends below its row's bottom %v", d, m1Bottom)
				}
			}
			if gap := m2.Y - m1Bottom; gap < theme.Space16-0.5 {
				t.Errorf("next row at y=%v overlaps the row ending at y=%v (gap %v, want >= %v)", m2.Y, m1Bottom, gap, theme.Space16)
			}
		})
	}
}
