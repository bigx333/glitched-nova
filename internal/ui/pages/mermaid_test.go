package pages_test

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/visuals"
)

// waitText runs frames until tt shows s, letting diagram renders land.
func waitText(t *testing.T, tt *ui.Tester, s string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !tt.HasText(s) {
		if time.Now().After(deadline) {
			t.Fatalf("no %q; texts=%q", s, tt.Texts())
		}
		time.Sleep(2 * time.Millisecond)
		tt.Frame()
	}
}

// expandsIntoLightbox clicks Expand and checks the lightbox shows title.
func expandsIntoLightbox(t *testing.T, tt *ui.Tester, rt *visuals.Runtime, title string) {
	t.Helper()
	if err := tt.Click("Expand diagram"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	lb := rt.Lightbox
	if items := lb.Images.Peek(); !lb.Open.Peek() || len(items) != 1 || items[0].Title != title {
		t.Fatalf("lightbox open=%v items=%+v, want %q", lb.Open.Peek(), items, title)
	}
	if _, ok := tt.Find("Close lightbox"); !ok {
		t.Fatalf("lightbox dialog not shown; texts=%q", tt.Texts())
	}
	lb.Open.Set(false)
	tt.Frame()
}

func TestPagesRenderMermaid(t *testing.T) {
	rt := visuals.NewRuntime(visuals.RuntimeConfig{})
	defer rt.Close()
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	st.VisualRuntime = rt
	st.Issues[0].Description = "Flow:\n\n```mermaid\nflowchart LR\n  Todo --> Doing --> Done\n```\n"

	pg := newTestPages()
	pg.Drive.SelectedVolID.Set("vol-user-1")
	pg.Drive.PreviewMode.Set(true)
	pg.Drive.Entries["vol-user-1"] = []protocol.DriveEntry{
		{VolumeID: "vol-user-1", Path: "docs/flow.mmd"},
	}
	pg.Drive.Contents["vol-user-1"] = map[string]string{
		"docs/flow.mmd": "sequenceDiagram\n  Captain->>Crew: Assign\n  Crew-->>Captain: Done\n",
	}
	pg.Drive.TreeFetched["vol-user-1"] = true
	pg.Drive.ReadFetched["vol-user-1\x00docs/flow.mmd"] = true

	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
		rt.RenderLightbox()
	}, 1440, 1280)
	t.Cleanup(tt.Close)

	st.Navigate(state.Route{Kind: state.RouteIssueDetail, ID: "iss-1"})
	tt.Frame()
	waitText(t, tt, "mermaid · flowchart")
	if tt.HasText("Todo --> Doing --> Done") {
		t.Fatalf("issue diagram shows its source; texts=%q", tt.Texts())
	}
	expandsIntoLightbox(t, tt, rt, "Mermaid flowchart")

	pg.Drive.SelectedPath.Set("docs/flow.mmd")
	st.Navigate(state.Route{Kind: state.RouteDrive, ID: "vol-user-1", SubPath: "docs/flow.mmd"})
	tt.Frame()
	waitText(t, tt, "mermaid · sequence")
	if tt.HasText("Captain->>Crew: Assign") {
		t.Fatalf(".mmd preview shows its source; texts=%q", tt.Texts())
	}
	expandsIntoLightbox(t, tt, rt, "Mermaid sequence")
}
