package panes_test

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/visuals"
)

// TestPanesRenderMermaid shows a diagram in each pane that renders
// Markdown, a .mmd file's included, and expands each into the lightbox.
func TestPanesRenderMermaid(t *testing.T) {
	rt := visuals.NewRuntime(visuals.RuntimeConfig{})
	defer rt.Close()
	st := state.NewAppState(nil)
	st.VisualRuntime = rt
	tid := "thread-mmd"
	st.Threads = []protocol.Thread{
		{ID: tid, Title: "Main", Status: protocol.ThreadStatusIdle},
		{ID: "task-1", ParentThreadID: tid, Kind: protocol.ThreadKindSubagent, Title: "Sketch", Status: protocol.ThreadStatusIdle},
	}
	st.ActiveMessages["task-1"] = []protocol.Message{
		{ID: "m1", ThreadID: "task-1", Role: protocol.RoleAssistant, Text: "```mermaid\nstateDiagram-v2\n  [*] --> Idle\n  Idle --> [*]\n```\n"},
	}
	st.Pulls = []protocol.PullRequest{{ID: "org/nova#7", Number: 7, Title: "Flow", State: protocol.PullStateOpen,
		Body: "```mermaid\nerDiagram\n  PANE ||--o{ TAB : holds\n```\n"}}
	st.Issues = []protocol.Issue{{ID: "iss-1", Code: "CAP-1", Title: "Diagram",
		Description: "```mermaid\nclassDiagram\n  class Pane\n  Pane <|-- Files\n```\n"}}

	mgr := panes.NewManager()
	defer mgr.Close()
	mdTab := state.PaneTab{ID: "tab-md", Kind: state.PaneFile, Title: "README.md", Path: "README.md", Closable: true}
	mgr.SetFileContent(tid, mdTab.ID, "README.md", "# Flow\n\n```mermaid\nflowchart LR\n  A --> B\n```\n", "", "sha-md")
	mmdTab := state.PaneTab{ID: "tab-mmd", Kind: state.PaneFile, Title: "flow.mmd", Path: "docs/flow.mmd", Closable: true}
	mgr.SetFileContent(tid, mmdTab.ID, "docs/flow.mmd", "sequenceDiagram\n  Pane->>Manager: render\n", "", "sha-mmd")

	for _, tc := range []struct {
		name    string
		tab     state.PaneTab
		preview bool
		kind    string
	}{
		{"markdown file", mdTab, true, "flowchart"},
		{"mermaid file", mmdTab, true, "sequence"},
		{"nested thread", state.PaneTab{ID: "tab-task", Kind: state.PaneTask, Title: "Sketch", ResourceID: "task-1"}, false, "state"},
		{"pull request", state.PaneTab{ID: "tab-pr", Kind: state.PanePR, Title: "PR #7", ResourceID: "org/nova#7"}, false, "er"},
		{"issue", state.PaneTab{ID: "tab-iss", Kind: state.PaneIssue, Title: "CAP-1", ResourceID: "iss-1"}, false, "class"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tt := ui.NewTester(func() {
				theme.ApplySystemTheme(theme.Overrides{})
				mgr.RenderPane(st, tid, tc.tab, "side", true)
				rt.RenderLightbox()
			}, 1100, 900)
			t.Cleanup(tt.Close)
			if tc.preview {
				if err := tt.Click("Preview"); err != nil {
					t.Fatalf("click Preview: %v; texts=%q", err, tt.Texts())
				}
			}
			caption := "mermaid · " + tc.kind
			deadline := time.Now().Add(3 * time.Second)
			for !tt.HasText(caption) {
				if time.Now().After(deadline) {
					t.Fatalf("no %q; texts=%q", caption, tt.Texts())
				}
				time.Sleep(2 * time.Millisecond)
				tt.Frame()
			}
			if err := tt.Click("Expand diagram"); err != nil {
				t.Fatal(err)
			}
			tt.Frame()
			lb := rt.Lightbox
			if items := lb.Images.Peek(); !lb.Open.Peek() || len(items) != 1 || items[0].Title != "Mermaid "+tc.kind {
				t.Fatalf("lightbox open=%v items=%+v", lb.Open.Peek(), items)
			}
			if _, ok := tt.Find("Close lightbox"); !ok {
				t.Fatalf("lightbox dialog not shown; texts=%q", tt.Texts())
			}
			lb.Open.Set(false)
		})
	}
}
