package blockedit

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

// Replacing a selection that holds a whole code block from its start
// leaves prose: Backspace, Delete, typing, cut and paste alike.
func TestReplacingWholeBlockLeavesProse(t *testing.T) {
	for _, c := range []struct {
		name string
		md   string
		edit func(tt *ui.Tester)
		want string
	}{
		{"backspace", "```go\nx := 1\n```", func(tt *ui.Tester) { tt.Key(0, ui.KeyBackspace) }, ""},
		{"delete", "```go\nx := 1\n```", func(tt *ui.Tester) { tt.Key(0, ui.KeyDelete) }, ""},
		{"type", "```go\nx := 1\n```", func(tt *ui.Tester) { tt.Type("new prompt") }, "new prompt"},
		{"cut", "```go\nx := 1\n```", func(tt *ui.Tester) { tt.Key(ui.Cmd, ui.KeyX) }, ""},
		{"paste", "```go\nx := 1\n```", func(tt *ui.Tester) { tt.SetClipboard("new prompt"); tt.Key(ui.Cmd, ui.KeyV) }, "new prompt"},
		{"paste over blocks", "```go\nx\n```\nprose\n```py\ny\n```", func(tt *ui.Tester) { tt.SetClipboard("new prompt"); tt.Key(ui.Cmd, ui.KeyV) }, "new prompt"},
		{"paste code", "```go\nx\n```", func(tt *ui.Tester) { tt.SetClipboard("```py\ny\n```"); tt.Key(ui.Cmd, ui.KeyV) }, "```py\ny\n```"},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, tt := editorFixture(t, c.md)
			tt.Key(ui.Cmd, ui.KeyA)
			c.edit(tt)
			if got := d.Markdown(); got != c.want {
				t.Fatalf("markdown %q, want %q", got, c.want)
			}
		})
	}
}

// A copy between Select All and the edit leaves the edit replacing the
// block whole: copy changes nothing.
func TestCopyKeepsWholeBlockReplacement(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(tt *ui.Tester)
		want string
	}{
		{"backspace", func(tt *ui.Tester) { tt.Key(0, ui.KeyBackspace) }, ""},
		{"type", func(tt *ui.Tester) { tt.Type("new prompt") }, "new prompt"},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, tt := editorFixture(t, "```go\nx := 1\n```")
			tt.Key(ui.Cmd, ui.KeyA)
			tt.Key(ui.Cmd, ui.KeyC)
			c.edit(tt)
			if got := d.Markdown(); got != c.want {
				t.Fatalf("markdown %q, want %q", got, c.want)
			}
		})
	}
}

// Within a block, its code replaced from a caret's edit stays code, and
// undo brings a block replaced whole back.
func TestReplacingInsideBlockKeepsCode(t *testing.T) {
	d, tt := editorFixture(t, "```go\nab\n```")
	d.Document().SetSelection(1, 2)
	tt.Frame()
	tt.Type("z")
	if got := d.Markdown(); got != "```go\naz\n```" {
		t.Fatalf("markdown %q", got)
	}
	d.Document().SetSelection(0, 2)
	tt.Frame()
	tt.Type("n")
	if got := d.Markdown(); got != "n" {
		t.Fatalf("after replacing the block %q", got)
	}
	tt.Key(ui.Cmd, ui.KeyZ)
	tt.Key(ui.Cmd, ui.KeyZ)
	if got := d.Markdown(); got != "```go\naz\n```" {
		t.Fatalf("after undo %q", got)
	}
}

// A Markdown quote pasted at a line's start keeps its first line's quote.
func TestPasteQuoteKeepsFirstLine(t *testing.T) {
	for _, c := range []struct{ md, paste, want string }{
		{"", "> one\n> two", "> one\n> two"},
		{"", "> quoted", "> quoted"},
		{"say ", "> one\n> two", "say one\n> two"},
	} {
		d := New(c.md)
		d.Paste(c.paste, false)
		if got := d.Markdown(); got != c.want {
			t.Errorf("paste %q into %q: %q, want %q", c.paste, c.md, got, c.want)
		}
	}
}

// Tab takes a selection only when it holds code: prose alone lets the
// focus move.
func TestTabTakesSelectionTouchingCodeOnly(t *testing.T) {
	d := New("prose\n```go\nx\n```")
	d.Document().SetSelection(0, 5)
	if d.key(ui.KeyTab, 0) {
		t.Fatal("Tab took a prose selection")
	}
	d.Document().SetSelection(0, 6) // up to the code's start
	if d.key(ui.KeyTab, 0) {
		t.Fatal("Tab took a selection ending where code starts")
	}
	d.Document().SetSelection(0, 7)
	if !d.key(ui.KeyTab, 0) {
		t.Fatal("Tab passed a selection holding code")
	}
}

func TestCancelMarkedTextInEmptyParagraph(t *testing.T) {
	d, tt := editorFixture(t, "first\n")
	client := tt.TextInputState().Client
	client.SetMarkedText(nil, "に", ui.TextInputRange{Start: 1, End: 1})
	tt.Frame()
	if !d.Composing() {
		t.Fatal("missing composition in the last paragraph")
	}
	client.SetMarkedText(nil, "", ui.TextInputRange{})
	tt.Frame()
	if d.Composing() || d.Markdown() != "first\n" {
		t.Fatalf("after cancellation: composing %v, markdown %q", d.Composing(), d.Markdown())
	}
}

// Composing follows an input method's composition.
func TestComposingFollowsInputMethod(t *testing.T) {
	d, tt := editorFixture(t, "a")
	if d.Composing() {
		t.Fatal("composing before any composition")
	}
	tt.Compose("に", 1)
	if !d.Composing() {
		t.Fatal("not composing during a composition")
	}
	tt.Type("に")
	if d.Composing() || d.Markdown() != "aに" {
		t.Fatalf("composing %v after commit, markdown %q", d.Composing(), d.Markdown())
	}
}
