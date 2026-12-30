package pages_test

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

// showsEditorLine reports whether an editor shows a line of text: a
// cleared editor keeps its text area but loses its line rows.
func showsEditorLine(tt *ui.Tester, line string) bool {
	for _, a := range tt.AccessAll() {
		if a.Name == line && a.Bounds.W > 0 && a.Bounds.H > 0 {
			return true
		}
	}
	return false
}

func TestPullDiffViewSurvivesFileSwitchAndLayoutToggle(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	bk.prDiffFiles = append(bk.prDiffFiles, protocol.PullDiffFile{DiffFile: protocol.DiffFile{
		Path:   "b.go",
		Status: "modified",
		Patch:  "--- a/b.go\n+++ b/b.go\n@@ -1,1 +1,2 @@\n package b\n+var second = 1\n",
	}})
	pg := newTestPages()
	tt := ui.NewTester(func() { shell.RootView(st, pg.RouteRenderer()) }, 1440, 1280)
	t.Cleanup(tt.Close)
	st.Navigate(state.Route{Kind: state.RoutePullDetail, ID: "org/nova#7"})
	tt.Frame()
	if err := tt.Click("Diff (2)"); err != nil {
		t.Fatalf("click Diff tab: %v", err)
	}
	tt.Frame()
	if !showsEditorLine(tt, "package pages") {
		t.Fatal("first file's diff is blank")
	}

	steps := []struct{ click, line string }{
		{"b.go", "var second = 1"},
		{"Unified", "var second = 1"},
		{"Split", "var second = 1"},
		{"internal/ui/pages/pulls.go", "package pages"},
	}
	for _, s := range steps {
		if err := tt.Click(s.click); err != nil {
			t.Fatalf("click %s: %v", s.click, err)
		}
		tt.Frame()
		if !showsEditorLine(tt, s.line) {
			t.Fatalf("diff is blank after clicking %s", s.click)
		}
	}
}

// editorPaintsText reports whether the editor labeled name paints more
// than its background in its first lines.
func editorPaintsText(tt *ui.Tester, name string) bool {
	box, ok := tt.AccessNamed(name)
	if !ok || box.Bounds.W <= 0 {
		return false
	}
	img := tt.Image()
	x0, y0 := int(box.Bounds.X)+4, int(box.Bounds.Y)+4
	bg := img.RGBAAt(x0, y0)
	for y := y0; y < y0+60; y++ {
		for x := x0; x < int(box.Bounds.X+box.Bounds.W)-4; x++ {
			if img.RGBAAt(x, y) != bg {
				return true
			}
		}
	}
	return false
}

func TestDriveCodeEditorSurvivesFontChange(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	pg := newTestPages()
	var c *ui.Context
	tt := ui.NewTester(func() {
		c = ui.Current()
		shell.RootView(st, pg.RouteRenderer())
	}, 1440, 1280)
	t.Cleanup(tt.Close)
	st.Navigate(state.Route{Kind: state.RouteDrive})
	tt.Frame()
	if err := tt.Click("Files"); err != nil {
		t.Fatalf("click Files: %v", err)
	}
	tt.Frame()
	if !editorPaintsText(tt, "Code editor") {
		t.Fatal("drive code editor is blank on open")
	}

	// Same file, new font: the editor's view is made again.
	c.Post(func() {
		st.Preferences.CodeFontSize = 15
		st.Touch(state.DomainTheme)
	})
	tt.Frame()
	tt.Frame()
	if !editorPaintsText(tt, "Code editor") {
		t.Fatal("drive code editor is blank after a font size change")
	}
}

func TestDriveModifiedIndicatorAfterPreviewRoundTrip(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	pg := newTestPages()
	tt := ui.NewTester(func() {
		shell.RootView(st, pg.RouteRenderer())
	}, 1440, 1280)
	t.Cleanup(tt.Close)
	st.Navigate(state.Route{Kind: state.RouteDrive})
	tt.Frame()
	if err := tt.Click("Files"); err != nil {
		t.Fatalf("click Files: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Save Version"); err != nil {
		t.Fatalf("initial save: %v", err)
	}
	tt.Advance(time.Second)
	if !tt.HasText("Drive saved") {
		t.Fatal("initial save did not finish")
	}
	if err := tt.Click("Preview"); err != nil {
		t.Fatalf("click Preview: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Edit"); err != nil {
		t.Fatalf("click Edit: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Code editor"); err != nil {
		t.Fatalf("focus Code editor: %v", err)
	}
	tt.Type("more text")
	tt.Frame()
	if _, ok := tt.Find("Modified"); !ok {
		t.Fatal("Modified indicator missing after Preview -> Edit remount")
	}
}

// A comment is about the file one chose, wherever a refresh puts it. If the
// refresh removes it, the comment isn't sent and stays written.
func TestPullCommentKeepsItsFile(t *testing.T) {
	const id, first = "org/nova#7", "internal/ui/pages/pulls.go"
	file := func(path string) protocol.PullDiffFile {
		return protocol.PullDiffFile{DiffFile: protocol.DiffFile{Path: path, Status: "modified", Patch: "--- a/" + path + "\n+++ b/" + path + "\n@@ -1,1 +1,2 @@\n package x\n+var y = 1\n"}}
	}
	for name, choose := range map[string]string{"the first file": "", "another": "b.go"} {
		t.Run(name, func(t *testing.T) {
			bk := newRecordingBackend()
			st := seedPagesTestStateWithBackend(bk)
			bk.prDiffFiles = append(bk.prDiffFiles, file("b.go"))
			pg := newTestPages()
			tt := ui.NewTester(func() { shell.RootView(st, pg.RouteRenderer()) }, 1440, 1280)
			t.Cleanup(tt.Close)
			click := func(label string) {
				t.Helper()
				if err := tt.Click(label); err != nil {
					t.Fatalf("click %s: %v", label, err)
				}
				tt.Frame()
			}
			st.Navigate(state.Route{Kind: state.RoutePullDetail, ID: id})
			tt.Frame()
			click("Diff (2)")
			chosen := first
			if choose != "" {
				click(choose)
				chosen = choose
			}
			draft := pg.Pulls.Drafts(id).Review
			refresh := func(files ...protocol.PullDiffFile) {
				bk.prDiffFiles = files
				pg.Pulls.FetchDiff(st, st.Pulls[0], true)
				tt.Frame()
			}

			draft.Set("Why?")
			refresh(file("a.go"), file("b.go"), file(first))
			click("Submit Review")
			calls := bk.callsFor(protocol.MethodPRComment)
			if len(calls) != 1 || calls[0].Params.(protocol.PRCommentParams).Path != chosen {
				t.Fatalf("after a refresh the hub was asked for %+v, want one about %s", calls, chosen)
			}

			draft.Set("And this?")
			refresh(file("a.go"))
			if !tt.HasText("File not changed any more") {
				t.Errorf("nothing says that the file is gone; texts=%q", tt.Texts())
			}
			click("Submit Review")
			if calls := bk.callsFor(protocol.MethodPRComment); len(calls) != 1 {
				t.Errorf("a comment about a file that is gone was sent: %+v", calls[1:])
			}
			if len(st.Toasts) == 0 || st.Toasts[len(st.Toasts)-1].Title != "Comment not sent" || draft.Peek() != "And this?" {
				t.Errorf("toasts %+v, draft %q", st.Toasts, draft.Peek())
			}
			// Nor does it go to another file after a look at the list.
			click("Overview")
			st.Navigate(state.Route{Kind: state.RoutePulls})
			tt.Frame()
			click(st.Pulls[0].Title)
			click("Diff (2)")
			if !tt.HasText("File not changed any more") || len(bk.callsFor(protocol.MethodPRComment)) != 1 {
				t.Errorf("opened again it is about another file; texts=%q", tt.Texts())
			}
			// With no file left it can still be read.
			refresh()
			if !tt.HasText("File not changed any more") || !tt.HasText("And this?") || tt.HasText("Viewed") {
				t.Errorf("without files; texts=%q", tt.Texts())
			}
			refresh(file("a.go"))
			click("a.go")
			click("Submit Review")
			if calls := bk.callsFor(protocol.MethodPRComment); len(calls) != 2 || calls[1].Params.(protocol.PRCommentParams).Path != "a.go" {
				t.Errorf("about the next file the hub was asked for %+v", calls)
			}
		})
	}
}
