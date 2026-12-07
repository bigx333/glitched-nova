package markdown

import (
	"slices"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
)

// TestViewSelectionMenu checks that Options.SelectionMenu adds its items
// after Copy as Markdown only while text is selected, and that its
// selection is what Copy as Markdown and Copy take for the same selection.
func TestViewSelectionMenu(t *testing.T) {
	const src = "Intro text.\n\nSee **bold**, `code` and [the guide](https://example.test/guide).\n\n```go\nfunc f() {}\n```\n\nOutro"
	type got struct{ md, text string }
	var quoted []got
	o := &Options{
		SelectionMenu: func(m *ui.Menu, selection func() (string, string)) {
			m.Separator()
			if m.Item("Quote").Chosen() {
				md, text := selection()
				quoted = append(quoted, got{md, text})
			}
		},
	}
	tt := ui.NewTester(func() {
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(10)).Children(func() {
			View(src, o)
		})
	}, 600, 400)
	tt.Frame()

	// Nothing selected: the view's own menu, without ours.
	if err := tt.RightClick("Outro"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"Copy", "-", "Select All", "Copy as Markdown"}; !slices.Equal(tt.Menu(), want) {
		t.Fatalf("menu without a selection %q, want %q", tt.Menu(), want)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	from, ok := tt.Find("See bold, code and the guide.")
	if !ok {
		t.Fatal("no paragraph")
	}
	to, ok := tt.Find("Outro")
	if !ok {
		t.Fatal("no outro")
	}
	tt.Press(from.X+1, from.Y+from.H/2)
	tt.Move(to.X+to.W-1, to.Y+to.H/2)
	tt.Release(to.X+to.W-1, to.Y+to.H/2)

	choose := func(item string) {
		t.Helper()
		if err := tt.RightClick("Outro"); err != nil {
			t.Fatal(err)
		}
		if err := tt.ChooseMenuItem(item); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
	}

	choose("Copy as Markdown")
	wantMD := clipboardAs(tt, transfer.Markdown)
	choose("Copy")
	wantText := clipboardAs(tt, transfer.Text)
	if err := tt.RightClick("Outro"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"Copy", "-", "Select All", "Copy as Markdown", "-", "Quote"}; !slices.Equal(tt.Menu(), want) {
		t.Fatalf("menu with a selection %q, want %q", tt.Menu(), want)
	}
	if err := tt.ChooseMenuItem("Quote"); err != nil {
		t.Fatal(err)
	}

	if len(quoted) != 1 {
		t.Fatalf("quoted %d times, want 1", len(quoted))
	}
	if quoted[0].md != wantMD || quoted[0].text != wantText {
		t.Errorf("selection %q, want Copy as Markdown's and Copy's %q", quoted[0], got{wantMD, wantText})
	}
	if wantMD != "See **bold**, `code` and [the guide](https://example.test/guide).\n\n```go\nfunc f() {}\n```\n\nOutro" {
		t.Errorf("Copy as Markdown %q", wantMD)
	}
}

func clipboardAs(tt *ui.Tester, f transfer.Format) string {
	b, err := tt.ClipboardData().Read(f)
	if err != nil {
		return tt.Clipboard()
	}
	return string(b)
}
