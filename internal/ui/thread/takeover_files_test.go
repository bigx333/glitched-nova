package thread_test

import (
	"fmt"
	"strings"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// The card for an edit shows the change, and says what it leaves out next to the
// buttons until the user asks for all.
func TestPermissionCardShowsTheChange(t *testing.T) {
	st := state.NewAppState(&mockBackend{})
	st.Sound.SetMuted(true)
	st.UpsertThread(protocol.Thread{ID: "t", Title: "Edit", Status: protocol.ThreadStatusWaiting, NeedsAttention: true})
	var patch strings.Builder
	patch.WriteString("@@ -7,3 +7,42 @@ func main() {\n \tname := \"world\"\n-\tfmt.Println(name)\n+\tfmt.Println(\"hello\", name)\n")
	for i := range 39 {
		fmt.Fprintf(&patch, "+\tfmt.Println(%d)\n", i)
	}
	patch.WriteString(" }\n")
	st.ActiveRequests["t"] = []protocol.RuntimeRequest{{
		ID: "r", ThreadID: "t", Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending, Title: "Allow Edit", ToolName: "Edit", TargetPath: "/repo/main.go",
		Files: []protocol.RequestedFile{{DiffFile: protocol.DiffFile{Path: "/repo/main.go", Status: "modified", Patch: patch.String(), Additions: 40, Deletions: 1}}},
	}}
	dark := ui.NewSignal(true)
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		ui.Watch(dark.Get, func(now, _ bool) { theme.ApplyTheme(now, s.Color{}) })
		thread.ChatView(st, "t")
	}, 980, 900)
	defer tt.Close()
	tt.Frame()
	want := func(when string, texts ...string) {
		t.Helper()
		for _, text := range texts {
			if !tt.HasText(text) {
				t.Errorf("%s: no %q; texts=%q", when, text, tt.Texts())
			}
		}
	}
	want("short", "/repo/main.go", "+40", "-1", "Not shown yet: 29 lines.", "Show all", "Allow", "Deny")
	if tt.HasText("Target: /repo/main.go") {
		t.Error("the path shows twice")
	}
	saveNeedsYouProof(t, "edit-short.png", tt.Image())
	dark.Set(false)
	tt.Frame()
	saveNeedsYouProof(t, "edit-short-light.png", tt.Image())
	if err := tt.Click("Show all"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if tt.HasText("Show all") || tt.HasText("Not shown yet: 29 lines.") {
		t.Error("all shows, and yet the card says that some is missing")
	}
	want("all", "Allow", "Deny")
	saveNeedsYouProof(t, "edit-all-light.png", tt.Image())
}
