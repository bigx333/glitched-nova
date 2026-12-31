package thread

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

// Cmd+Enter while an input method composes sends nothing: what it
// composes isn't the draft yet.
func TestComposerCmdEnterWaitsForComposition(t *testing.T) {
	_, cs, tt, sent := composerSubmitFixture(t)
	typeDraft(t, tt, "a")
	tt.Compose("に", 1)
	tt.Key(ui.Cmd, ui.KeyEnter)
	if len(*sent) != 0 {
		t.Fatalf("sent %q during composition, draft %q", *sent, cs.Draft.Peek())
	}
	tt.Type("に")
	tt.Key(ui.Cmd, ui.KeyEnter)
	if len(*sent) != 1 || (*sent)[0] != "aに" {
		t.Fatalf("after commit sent %q", *sent)
	}
}

// A placeholder changing under a composition in the empty draft keeps
// the editor, and the composition with it.
func TestComposerPlaceholderChangeKeepsComposition(t *testing.T) {
	ph := ui.NewSignal(submitTestPlaceholder)
	_, cs, tt, _ := composerOptsFixture(t, func(o *composerOptions) { o.PlaceholderFn = ph.Get })
	typeDraft(t, tt, "")
	tt.Compose("に", 1)
	ph.Set("Updated placeholder")
	tt.Frame()
	in := tt.TextInputState()
	if in.Client == nil {
		t.Fatal("lost the text client")
	}
	if _, ok := in.Client.MarkedRange(); !ok {
		t.Fatal("placeholder update dropped the composition")
	}
	in.Client.ReplaceText(nil, "日")
	tt.Frame()
	if got := cs.Draft.Peek(); got != "日" {
		t.Fatalf("committed %q after the placeholder changed", got)
	}
}

// Select All then Backspace, Delete, typing or a paste leaves no code
// block behind.
func TestComposerSelectAllOverCodeLeavesProse(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(tt *ui.Tester)
		want string
	}{
		{"backspace", func(tt *ui.Tester) { tt.Key(0, ui.KeyBackspace) }, ""},
		{"delete", func(tt *ui.Tester) { tt.Key(0, ui.KeyDelete) }, ""},
		{"type", func(tt *ui.Tester) { tt.Type("new prompt") }, "new prompt"},
		{"paste", func(tt *ui.Tester) { tt.SetClipboard("new prompt"); tt.Key(ui.Cmd, ui.KeyV) }, "new prompt"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, cs, tt, _ := composerSubmitFixture(t)
			typeDraft(t, tt, "")
			tt.SetClipboard("```go\nx\n```\nprose\n```py\ny\n```")
			tt.Key(ui.Cmd, ui.KeyV)
			tt.Key(ui.Cmd, ui.KeyA)
			c.edit(tt)
			tt.Frame()
			if got := cs.Draft.Peek(); got != c.want {
				t.Fatalf("draft %q, want %q", got, c.want)
			}
		})
	}
}

// A Markdown quote pasted into the empty draft keeps its first line's
// quote.
func TestComposerPastedQuoteKeepsFirstLine(t *testing.T) {
	_, _, tt, sent := composerSubmitFixture(t)
	typeDraft(t, tt, "")
	tt.SetClipboard("> one\n> two")
	tt.Key(ui.Cmd, ui.KeyV)
	tt.Key(ui.Cmd, ui.KeyEnter)
	if len(*sent) != 1 || (*sent)[0] != "> one\n> two" {
		t.Fatalf("sent %q", *sent)
	}
}

// Tab with prose selected moves the focus on.
func TestComposerTabWithProseSelectedMovesFocus(t *testing.T) {
	st, cs, _, _ := composerSubmitFixture(t)
	tt := ui.NewTester(func() {
		renderComposer(st, cs, composerOptions{KeyPrefix: "t", IsHome: true})
		ui.Button("Other Button")
	}, 900, 700)
	t.Cleanup(tt.Close)
	typeDraft(t, tt, "prompt")
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Key(0, ui.KeyTab)
	if tt.Focused(submitTestPlaceholder) {
		t.Fatal("Tab kept the focus with prose selected")
	}
	if cs.Draft.Peek() != "prompt" {
		t.Fatalf("draft %q", cs.Draft.Peek())
	}
}

// Escape with modifiers is the window's shortcut, focused composer or not.
func TestComposerModifiedEscapeReachesWindow(t *testing.T) {
	st, cs, _, _ := composerSubmitFixture(t)
	hits := 0
	tt := ui.NewTester(func() {
		ui.Shortcut(ui.Shift, ui.KeyEscape, func() { hits++ })
		renderComposer(st, cs, composerOptions{KeyPrefix: "t", IsHome: true})
	}, 900, 500)
	t.Cleanup(tt.Close)
	typeDraft(t, tt, "prompt")
	tt.Key(ui.Shift, ui.KeyEscape)
	if hits != 1 {
		t.Fatalf("Shift+Escape ran the shortcut %d times", hits)
	}
	tt.Key(0, ui.KeyEscape)
	if !tt.Focused(submitTestPlaceholder) {
		t.Fatal("plain Escape let the composer's focus go")
	}
}

// Escape in the language picker goes back to the draft, as picking does.
func TestComposerPickerEscapeRefocusesDraft(t *testing.T) {
	_, cs, tt, _ := composerSubmitFixture(t)
	typeDraft(t, tt, "")
	tt.SetClipboard("```go\nx\n```")
	tt.Key(ui.Cmd, ui.KeyV)
	tt.Frame()
	if err := tt.Click("Code language: Go"); err != nil {
		t.Fatal(err)
	}
	if !tt.Focused("Search languages") {
		t.Fatal("search not focused")
	}
	tt.Key(0, ui.KeyEscape)
	if _, open := tt.AccessNamed("Search languages"); open {
		t.Fatal("picker stayed open")
	}
	tt.Type("y")
	if got := cs.Draft.Peek(); got != "```go\nxy\n```" {
		t.Fatalf("typing after Escape made %q", got)
	}
}

// Escape in the language picker goes back to the draft with the focus
// away from its search, Tab having moved it.
func TestComposerPickerEscapeAfterTabRefocusesDraft(t *testing.T) {
	_, cs, tt, _ := composerSubmitFixture(t)
	typeDraft(t, tt, "")
	tt.SetClipboard("```go\nx\n```")
	tt.Key(ui.Cmd, ui.KeyV)
	tt.Frame()
	if err := tt.Click("Code language: Go"); err != nil {
		t.Fatal(err)
	}
	tt.Key(0, ui.KeyTab)
	if tt.Focused("Search languages") {
		t.Fatal("Tab kept the search focused")
	}
	tt.Key(0, ui.KeyEscape)
	if _, open := tt.AccessNamed("Search languages"); open {
		t.Fatal("picker stayed open")
	}
	tt.Type("y")
	if got := cs.Draft.Peek(); got != "```go\nxy\n```" {
		t.Fatalf("typing after Escape made %q", got)
	}
}

// Shift+Escape with the attachment bar open is the window's shortcut: the
// bar stays open.
func TestComposerShiftEscapeWithAttachBarReachesWindow(t *testing.T) {
	st, cs, _, _ := composerSubmitFixture(t)
	hits := 0
	tt := ui.NewTester(func() {
		ui.Shortcut(ui.Shift, ui.KeyEscape, func() { hits++ })
		renderComposer(st, cs, composerOptions{KeyPrefix: "t", IsHome: true})
	}, 900, 500)
	t.Cleanup(tt.Close)
	typeDraft(t, tt, "prompt")
	cs.ShowAttachBar.Set(true)
	tt.Frame()
	tt.Key(ui.Shift, ui.KeyEscape)
	if hits != 1 {
		t.Fatalf("Shift+Escape ran the shortcut %d times", hits)
	}
	if !cs.ShowAttachBar.Peek() {
		t.Fatal("Shift+Escape closed the attachment bar")
	}
	tt.Key(0, ui.KeyEscape)
	if cs.ShowAttachBar.Peek() {
		t.Fatal("plain Escape left the attachment bar open")
	}
}
