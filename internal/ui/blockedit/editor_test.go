package blockedit

import (
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/richtext"
)

func editorFixture(t *testing.T, md string) (*Doc, *ui.Tester) {
	t.Helper()
	d := New(md)
	tt := ui.NewTester(func() {
		Editor(d, Options{Label: "Draft"})
	}, 600, 400)
	if err := tt.Click("Draft"); err != nil {
		t.Fatalf("focus: %v", err)
	}
	return d, tt
}

func TestEditorKeepsProseAndCodeOnly(t *testing.T) {
	d, tt := editorFixture(t, "")
	tt.Type("# hi **x**")
	tt.Key(ui.Cmd, ui.KeyA)
	for _, k := range []struct {
		mods ui.Modifiers
		key  ui.Key
	}{{ui.Cmd, ui.KeyB}, {ui.Cmd, ui.KeyI}, {ui.Cmd, ui.KeyU}, {ui.Cmd | ui.Shift, ui.Key8}, {ui.Cmd | ui.Alt, ui.Key1}, {ui.Cmd, ui.KeyE}} {
		tt.Key(k.mods, k.key)
	}
	tt.Command("bold")
	if got := d.Markdown(); got != "# hi **x**" {
		t.Fatalf("markdown %q", got)
	}
	for i := range d.Document().Text().Len() {
		if a := d.Document().Text().AttributesAt(i); a != (richtext.Attributes{}) {
			t.Fatalf("rune %d formatted: %+v", i, a)
		}
	}
	if st := d.Document().Text().ParagraphStyleAt(0); st.Heading != 0 || st.List != richtext.NoList {
		t.Fatalf("paragraph styled: %+v", st)
	}
}

// Copy and paste go through Markdown: a code block copied and pasted
// keeps its language.
func TestEditorCopyPasteKeepsLanguage(t *testing.T) {
	d, tt := editorFixture(t, "see\n```go\nfunc f() {}\n```\nend")
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Key(ui.Cmd, ui.KeyC)
	if got := tt.Clipboard(); got != d.Markdown() {
		t.Fatalf("copied %q", got)
	}
	tt.Key(0, ui.KeyRight) // to the end
	tt.Key(ui.Shift, ui.KeyEnter)
	tt.Key(ui.Cmd, ui.KeyV)
	want := "see\n```go\nfunc f() {}\n```\nend\nsee\n```go\nfunc f() {}\n```\nend"
	if got := d.Markdown(); got != want {
		t.Fatalf("markdown %q, want %q", got, want)
	}
	tt.Command("undo")
	if got := d.Markdown(); got != "see\n```go\nfunc f() {}\n```\nend\n" {
		t.Fatalf("undo: %q", got)
	}
	tt.Command("redo")
	if got := d.Markdown(); got != want {
		t.Fatalf("redo: %q", got)
	}
}

func TestEditorCutPasteKeepsLanguage(t *testing.T) {
	d, tt := editorFixture(t, "a\n```py\nx\n```\nb")
	code := d.Blocks()[1]
	d.Document().SetSelection(code.Start-1, code.End+1) // the block with its line breaks
	tt.Frame()
	tt.Key(ui.Cmd, ui.KeyX)
	if got := d.Markdown(); got != "ab" {
		t.Fatalf("after cut %q", got)
	}
	tt.Key(ui.Cmd, ui.KeyV)
	if got := d.Markdown(); got != "a\n```py\nx\n```\nb" {
		t.Fatalf("after paste %q", got)
	}
}

// Paste in code is the clipboard's text, literally.
func TestEditorPasteInCodeIsLiteral(t *testing.T) {
	d, tt := editorFixture(t, "```go\nab\n```")
	b := d.Blocks()[0]
	d.Document().SetSelection(b.End, b.End)
	tt.Frame()
	tt.SetClipboard("\n```js\nq\n```")
	tt.Key(ui.Cmd, ui.KeyV)
	if n := len(d.Blocks()); n != 1 || !d.Blocks()[0].Code {
		t.Fatalf("blocks %+v", d.Blocks())
	}
	if got, want := d.Markdown(), "````go\nab\n```js\nq\n```\n````"; got != want {
		t.Fatalf("markdown %q, want %q", got, want)
	}
}

// The keys that type are left to the input method, so on macOS their
// text comes: a key the tree takes types nothing there (typeKey). The
// editor's own keys, as an app's Enter and Shift+Enter, are still taken.
func TestEditorTypesUnderMacKeyRule(t *testing.T) {
	d := New("")
	var sent []string
	tt := ui.NewTester(macRoot(func() {
		Editor(d, Options{Label: "Draft", OnKey: func(k ui.Key, m ui.Modifiers) bool {
			if k == ui.KeyEnter && m == 0 {
				sent = append(sent, d.Markdown())
				return true
			}
			return false
		}})
	}), 600, 400)
	if err := tt.Click("Draft"); err != nil {
		t.Fatal(err)
	}
	tt.Type("hello")
	typeKey(tt, 0, ui.KeyA, "a")
	typeKey(tt, ui.Shift, ui.KeyA, "A")
	typeKey(tt, 0, ui.KeySpace, " ")
	typeKey(tt, 0, ui.Key1, "1")
	tt.Key(ui.Shift, ui.KeyEnter)
	typeKey(tt, 0, ui.KeyA, "b")
	tt.Key(0, ui.KeyEnter)
	if want := "helloaA 1\nb"; len(sent) != 1 || sent[0] != want {
		t.Fatalf("sent %q, want %q", sent, want)
	}
}

// Reset sets the draft as no step of undo, the history gone.
func TestResetClearsHistory(t *testing.T) {
	d := New("")
	d.Document().Edit(func(e *richtext.Edit) { e.ReplaceString(0, 0, "x", richtext.Attributes{}) })
	d.Reset("```go\ny\n```")
	if got := d.Markdown(); got != "```go\ny\n```" {
		t.Fatalf("markdown %q", got)
	}
	if d.Document().CanUndo() {
		t.Fatalf("history kept after Reset")
	}
}

// Enter reaches the editor as it comes, in order with the text typed
// around it, not in a frame after: the Tester can't put a key and text in
// one frame, so this checks Enter is done before the frame the key asks
// for. Typed text is applied at once, so the two keep their order.
func TestEditorTakesEnterAsItComes(t *testing.T) {
	d := New("")
	frames, at := 0, -1
	tt := ui.NewTester(func() {
		frames++
		Editor(d, Options{Label: "Draft", OnKey: func(k ui.Key, m ui.Modifiers) bool {
			if k == ui.KeyEnter && m == 0 {
				at = frames
				return true
			}
			return false
		}})
	}, 600, 400)
	if err := tt.Click("Draft"); err != nil {
		t.Fatal(err)
	}
	tt.Type("msg")
	before := frames
	tt.Key(0, ui.KeyEnter)
	if at != before {
		t.Fatalf("Enter done in frame %d, the key came after frame %d", at, before)
	}
	// Shift+Enter breaks the line at once too, and code's Enter.
	tt.Key(ui.Shift, ui.KeyEnter)
	tt.Type("n")
	if got := d.Markdown(); got != "msg\nn" {
		t.Fatalf("markdown %q", got)
	}
}

// keyLeft is set as a key pressed reaches a macRoot, nothing with the
// focus having taken it.
var keyLeft bool

// macRoot puts a test's content under an element seeing the keys what
// has the focus leaves, for typeKey.
func macRoot(fn func()) func() {
	return func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).
			OnKey(func(ui.KeyEvent) bool { keyLeft = true; return false }).
			Children(fn)
	}
}

// typeKey presses key with mods and types its text as macOS does: a key
// the focused content took (KeyPressed Handled) never reaches the input
// method, so its text never comes. The Tester sends the two apart, so it
// can't see that alone. Needs the content under macRoot.
func typeKey(tt *ui.Tester, mods ui.Modifiers, key ui.Key, text string) {
	keyLeft = false
	tt.KeyPress(mods, key)
	if keyLeft {
		tt.Type(text)
	}
	tt.KeyRelease(mods, key)
}

// formatKeyCases are rich text's formatting keys and a few it leaves,
// kept or not on a Mac and elsewhere.
var formatKeyCases = []struct {
	mods            ui.Modifiers
	key             ui.Key
	keptMac, keptPC bool
}{
	{ui.Cmd, ui.KeyB, true, true},
	{ui.Cmd, ui.KeyBracketLeft, true, true},
	{ui.Cmd, ui.KeyE, true, true},
	{ui.Cmd | ui.Shift, ui.KeyL, true, true},
	{ui.Cmd | ui.Alt, ui.Key1, true, true},
	{ui.Cmd | ui.Shift, ui.KeyBackslash, true, false},
	{ui.Cmd | ui.Shift, ui.KeyBracketRight, true, false},
	{ui.Cmd, ui.KeyL, false, true},
	{ui.Cmd, ui.KeyR, false, true},
	{ui.Cmd | ui.Shift, ui.KeyE, false, true},
	{ui.Cmd | ui.Alt, ui.Key7, false, false},
	{ui.Cmd | ui.Alt, ui.Key9, false, false},
	{ui.Cmd, ui.KeyJ, false, false},
}

// The editor keeps from rich text only the formatting keys rich text
// binds on this platform, passing them to the window; the others go on
// to the window untouched.
func TestEditorKeepsOnlyRichTextFormattingKeys(t *testing.T) {
	d := New("x")
	var window []string
	tt := ui.NewTester(macRoot(func() {
		Editor(d, Options{Label: "Draft", WindowKey: func(k ui.Key, m ui.Modifiers) {
			window = append(window, ui.ShortcutText(m, k))
		}})
	}), 600, 400)
	if err := tt.Click("Draft"); err != nil {
		t.Fatal(err)
	}
	for _, k := range formatKeyCases {
		kept := k.keptPC
		if macKeys {
			kept = k.keptMac
		}
		keyLeft = false
		window = nil
		tt.Key(k.mods, k.key)
		name := ui.ShortcutText(k.mods, k.key)
		if kept && (keyLeft || len(window) != 1) {
			t.Errorf("%s: left %v, passed to the window %q; want kept and passed", name, keyLeft, window)
		}
		if !kept && (!keyLeft || len(window) != 0) {
			t.Errorf("%s: left %v, passed to the window %q; want left untouched", name, keyLeft, window)
		}
	}
	if got := d.Markdown(); got != "x" {
		t.Fatalf("formatting keys changed the draft: %q", got)
	}
}

// formatShortcut follows rich text's table on either platform.
func TestFormatShortcutTables(t *testing.T) {
	was := macKeys
	t.Cleanup(func() { macKeys = was })
	for _, mac := range []bool{true, false} {
		macKeys = mac
		for _, k := range formatKeyCases {
			want := k.keptPC
			if mac {
				want = k.keptMac
			}
			if got := formatShortcut(k.key, k.mods); got != want {
				t.Errorf("mac %v: %s kept %v, want %v", mac, ui.ShortcutText(k.mods, k.key), got, want)
			}
		}
	}
}
