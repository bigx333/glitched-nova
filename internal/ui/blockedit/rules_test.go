package blockedit

import (
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

// rulesFixture is an editor whose app sends on Enter and Cmd+Enter, as
// the composer does by default.
func rulesFixture(t *testing.T, md string) (*Doc, *ui.Tester, *[]string) {
	t.Helper()
	d := New(md)
	var sent []string
	tt := ui.NewTester(func() {
		Editor(d, Options{Label: "Draft", OnKey: func(k ui.Key, m ui.Modifiers) bool {
			if k == ui.KeyEnter && (m == 0 || m == ui.Cmd) {
				sent = append(sent, d.Markdown())
				return true
			}
			return false
		}})
	}, 600, 400)
	if err := tt.Click("Draft"); err != nil {
		t.Fatalf("focus: %v", err)
	}
	n := d.Document().Text().Len()
	d.Document().SetSelection(n, n)
	tt.Frame()
	return d, tt, &sent
}

func typeRunes(tt *ui.Tester, s string) {
	for _, r := range s {
		tt.Type(string(r))
	}
}

func codeLangs(d *Doc) []string {
	var out []string
	for _, b := range d.Blocks() {
		if b.Code {
			out = append(out, b.Lang)
		}
	}
	return out
}

func expect(t *testing.T, d *Doc, md string) {
	t.Helper()
	if got := d.Markdown(); got != md {
		t.Fatalf("markdown %q, want %q", got, md)
	}
}

func TestTypedFenceStaysText(t *testing.T) {
	d, tt, sent := rulesFixture(t, "")
	typeRunes(tt, "```go")
	expect(t, d, "```go")
	if len(codeLangs(d)) != 0 || len(*sent) != 0 {
		t.Fatalf("code %v sent %q", codeLangs(d), *sent)
	}
}

func TestShiftEnterOnFenceMakesCodeBlock(t *testing.T) {
	d, tt, sent := rulesFixture(t, "")
	typeRunes(tt, "see:")
	tt.Key(ui.Shift, ui.KeyEnter)
	typeRunes(tt, "```py")
	tt.Key(ui.Shift, ui.KeyEnter)
	typeRunes(tt, "x = 1")
	expect(t, d, "see:\n```py\nx = 1\n```")
	if !slices.Equal(codeLangs(d), []string{"py"}) || len(*sent) != 0 {
		t.Fatalf("code %v sent %q", codeLangs(d), *sent)
	}
	tt.Key(ui.Cmd, ui.KeyZ)
	tt.Key(ui.Cmd, ui.KeyZ)
	expect(t, d, "see:\n```py")
	if len(codeLangs(d)) != 0 {
		t.Fatalf("undone conversion left code %v", codeLangs(d))
	}
	tt.Key(ui.Cmd|ui.Shift, ui.KeyZ)
	expect(t, d, "see:\n```py\n```")
}

func TestEnterOnFenceSends(t *testing.T) {
	d, tt, sent := rulesFixture(t, "")
	typeRunes(tt, "```go")
	tt.Key(0, ui.KeyEnter)
	if !slices.Equal(*sent, []string{"```go"}) || len(codeLangs(d)) != 0 {
		t.Fatalf("sent %q code %v", *sent, codeLangs(d))
	}
}

func TestEnterInCodeNeverSends(t *testing.T) {
	d, tt, sent := rulesFixture(t, "```go\n  x\n```")
	b := d.Blocks()[0]
	d.Document().SetSelection(b.End, b.End)
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	typeRunes(tt, "y")
	tt.Key(ui.Shift, ui.KeyEnter)
	typeRunes(tt, "z")
	expect(t, d, "```go\n  x\n  y\n  z\n```")
	if len(*sent) != 0 {
		t.Fatalf("sent %q", *sent)
	}
	tt.Key(ui.Cmd, ui.KeyEnter)
	if len(*sent) != 1 {
		t.Fatalf("Cmd+Enter in code didn't send: %q", *sent)
	}
}

func TestTypedClosingFenceExits(t *testing.T) {
	d, tt, _ := rulesFixture(t, "")
	typeRunes(tt, "```py")
	tt.Key(ui.Shift, ui.KeyEnter)
	typeRunes(tt, "a")
	tt.Key(0, ui.KeyEnter)
	typeRunes(tt, "```")
	tt.Key(0, ui.KeyEnter)
	typeRunes(tt, "b")
	expect(t, d, "```py\na\n```\nb")
}

func TestTwoBlankLinesExit(t *testing.T) {
	d, tt, sent := rulesFixture(t, "")
	typeRunes(tt, "```py")
	tt.Key(ui.Shift, ui.KeyEnter)
	typeRunes(tt, "a")
	for range 3 {
		tt.Key(0, ui.KeyEnter)
	}
	typeRunes(tt, "b")
	expect(t, d, "```py\na\n```\nb")
	if len(*sent) != 0 {
		t.Fatalf("sent %q", *sent)
	}
	// Blank lines alone, the block's only lines, stay in it.
	d, tt, _ = rulesFixture(t, "")
	typeRunes(tt, "```py")
	tt.Key(ui.Shift, ui.KeyEnter)
	tt.Key(0, ui.KeyEnter)
	tt.Key(0, ui.KeyEnter)
	typeRunes(tt, "c")
	expect(t, d, "```py\n\n\nc\n```")
}

func TestTabIndentsAndOutdentsInCode(t *testing.T) {
	d, tt, _ := rulesFixture(t, "```go\nx\ny\n```")
	b := d.Blocks()[0]
	d.Document().SetSelection(b.End, b.End)
	tt.Frame()
	tt.Key(0, ui.KeyTab)
	expect(t, d, "```go\nx\ny  \n```")
	d.Document().SetSelection(b.Start, b.End+2)
	tt.Frame()
	tt.Key(0, ui.KeyTab)
	expect(t, d, "```go\n  x\n  y  \n```")
	tt.Key(ui.Shift, ui.KeyTab)
	expect(t, d, "```go\nx\ny  \n```")
}

func TestBackspaceAtCodeStartUnwraps(t *testing.T) {
	d, tt, _ := rulesFixture(t, "a\n```go\nx\ny\n```\nb")
	b := d.Blocks()[1]
	d.Document().SetSelection(b.Start, b.Start)
	tt.Frame()
	tt.Key(0, ui.KeyBackspace)
	expect(t, d, "a\nx\ny\nb")
	if len(codeLangs(d)) != 0 {
		t.Fatalf("still code %v", codeLangs(d))
	}
	tt.Key(ui.Cmd, ui.KeyZ)
	expect(t, d, "a\n```go\nx\ny\n```\nb")
}

func TestBackspaceAtCodeLineStartJoinsLines(t *testing.T) {
	d, tt, _ := rulesFixture(t, "```go\nx\ny\n```")
	b := d.Blocks()[0]
	d.Document().SetSelection(b.Start+2, b.Start+2) // the start of "y"
	tt.Frame()
	tt.Key(0, ui.KeyBackspace)
	expect(t, d, "```go\nxy\n```")
}

func TestArrowDownLeavesTrailingCode(t *testing.T) {
	d, tt, _ := rulesFixture(t, "```go\nx\n```")
	b := d.Blocks()[0]
	d.Document().SetSelection(b.End, b.End)
	tt.Frame()
	tt.Key(0, ui.KeyDown)
	typeRunes(tt, "z")
	expect(t, d, "```go\nx\n```\nz")
}

// A closing fence typed between code lines ends the block there: the code
// after it is text, and the caret is on a new line between.
func TestTypedClosingFenceMidBlockExits(t *testing.T) {
	d, tt, _ := rulesFixture(t, "```py\na\nb\n```")
	b := d.Blocks()[0]
	d.Document().SetSelection(b.Start+1, b.Start+1) // end of "a"
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	typeRunes(tt, "```")
	tt.Key(0, ui.KeyEnter)
	typeRunes(tt, "c")
	expect(t, d, "```py\na\n```\nc\nb")
	if !slices.Equal(codeLangs(d), []string{"py"}) {
		t.Fatalf("code %v", codeLangs(d))
	}
}

// Down at the end of a block with text after it only moves the caret.
func TestArrowDownInsideDraftAddsNothing(t *testing.T) {
	d, tt, _ := rulesFixture(t, "```go\nx\n```\nafter")
	b := d.Blocks()[0]
	d.Document().SetSelection(b.End, b.End)
	tt.Frame()
	tt.Key(0, ui.KeyDown)
	expect(t, d, "```go\nx\n```\nafter")
}

// Ctrl+Enter and Alt+Enter in code are neither code's keys nor the app's:
// they leave the code as it is. Where Ctrl is the platform's Cmd, Ctrl+Enter
// sends.
func TestCtrlAltEnterInCodeDoNothing(t *testing.T) {
	for _, m := range []ui.Modifiers{ui.Ctrl, ui.Alt, ui.Ctrl | ui.Shift} {
		d, tt, sent := rulesFixture(t, "```go\n  x\n```")
		tt.Key(m, ui.KeyEnter)
		expect(t, d, "```go\n  x\n```")
		if (len(*sent) != 0) != (m == ui.Cmd) {
			t.Fatalf("mods %v sent %q", m, *sent)
		}
	}
}

// Tab and Shift+Tab with a selection across blocks indent and outdent the
// code lines it covers, leave prose as it is, and never replace it.
func TestTabAcrossBlocksIndentsCodeOnly(t *testing.T) {
	d, tt, sent := rulesFixture(t, "prose\n```go\nx\ny\n```\n```py\nz\n```")
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Key(0, ui.KeyTab)
	expect(t, d, "prose\n```go\n  x\n  y\n```\n```py\n  z\n```")
	tt.Key(ui.Shift, ui.KeyTab)
	expect(t, d, "prose\n```go\nx\ny\n```\n```py\nz\n```")
	// A selection of prose alone isn't replaced either.
	d.Document().SetSelection(0, 3)
	tt.Frame()
	tt.Key(0, ui.KeyTab)
	expect(t, d, "prose\n```go\nx\ny\n```\n```py\nz\n```")
	if len(*sent) != 0 {
		t.Fatalf("sent %q", *sent)
	}
}

// A closing fence typed on a block's first line keeps the block, empty,
// with its language.
func TestTypedClosingFenceOnFirstLineKeepsLanguage(t *testing.T) {
	d, tt, _ := rulesFixture(t, "")
	typeRunes(tt, "```py")
	tt.Key(ui.Shift, ui.KeyEnter)
	typeRunes(tt, "```")
	tt.Key(0, ui.KeyEnter)
	typeRunes(tt, "b")
	expect(t, d, "```py\n```\nb")
}

// A closing fence indented up to three spaces closes, as CommonMark's.
func TestIndentedClosingFenceExits(t *testing.T) {
	d, tt, _ := rulesFixture(t, "")
	typeRunes(tt, "```py")
	tt.Key(ui.Shift, ui.KeyEnter)
	typeRunes(tt, "  x")
	tt.Key(0, ui.KeyEnter)
	typeRunes(tt, "```")
	tt.Key(0, ui.KeyEnter)
	typeRunes(tt, "b")
	expect(t, d, "```py\n  x\n```\nb")
	// Restored too; four spaces are code.
	if got := shapes(New("```go\nx\n   ```\ny")); !slices.Equal(got, []blockShape{{true, "go"}, {false, ""}}) {
		t.Fatalf("three-space closing fence restored as %v", got)
	}
	expect(t, New("```go\nx\n    ```"), "```go\nx\n    ```")
	if got := shapes(New("```go\nx\n    ```")); len(got) != 1 || got[0].code {
		t.Fatalf("four-space fence closed: %v", got)
	}
}

func TestOpeningFenceLanguageTrimmed(t *testing.T) {
	d := New("``` go \nx\n```")
	if got := codeLangs(d); !slices.Equal(got, []string{"go"}) {
		t.Fatalf("languages %q", got)
	}
	expect(t, d, "```go\nx\n```")
	// An info string after the language keeps its own spaces.
	expect(t, New("``` go title=x\ny\n```"), "```go title=x\ny\n```")
}

// Up on the first line of a block that starts the draft adds a line of
// text before it, the caret in it, as Down after a trailing block does:
// one step of undo, the block and its language kept.
func TestArrowUpLeavesLeadingCode(t *testing.T) {
	for _, at := range []int{0, 3} { // the line's start, and inside it
		d, tt, _ := rulesFixture(t, "```cs\nstring name;\nx\n```")
		d.Document().SetSelection(at, at)
		tt.Frame()
		tt.Key(0, ui.KeyUp)
		expect(t, d, "\n```cs\nstring name;\nx\n```")
		typeRunes(tt, "above")
		expect(t, d, "above\n```cs\nstring name;\nx\n```")
		if !slices.Equal(codeLangs(d), []string{"cs"}) {
			t.Fatalf("code %v", codeLangs(d))
		}
		tt.Key(ui.Cmd, ui.KeyZ) // the typing
		tt.Key(ui.Cmd, ui.KeyZ) // the line added
		expect(t, d, "```cs\nstring name;\nx\n```")
	}
}

// Up adds no line where it isn't on a leading block's first line, with a
// selection, or with a modifier.
func TestArrowUpAddsNothingElsewhere(t *testing.T) {
	for _, tc := range []struct {
		name, md string
		a, c     int
		mods     ui.Modifiers
	}{
		{"text above", "a\n```go\nx\n```", 2, 2, 0},
		{"a later line", "```go\nx\ny\n```", 2, 2, 0},
		{"a selection", "```go\nxy\n```", 0, 1, 0},
		{"shift", "```go\nxy\n```", 1, 1, ui.Shift},
		{"cmd", "```go\nxy\n```", 1, 1, ui.Cmd},
		// The caret on the wrapped first line's last row: Up goes up a row.
		{"a wrapped row", "```go\n" + strings.Repeat("word ", 60) + "\n```", 299, 299, 0},
	} {
		d, tt, _ := rulesFixture(t, tc.md)
		d.Document().SetSelection(tc.a, tc.c)
		tt.Frame()
		tt.Key(tc.mods, ui.KeyUp)
		if got := d.Markdown(); got != tc.md {
			t.Errorf("%s: Up made %q", tc.name, got)
		}
	}
}

// Before an editor lays the draft out, its rows unknown, Up still adds a
// line only before a leading block.
func TestArrowUpUnlaidOutOnlyBeforeLeadingBlock(t *testing.T) {
	d := New("a\n```go\nx\n```")
	d.Document().SetSelection(2, 2)
	if d.key(ui.KeyUp, 0) {
		t.Fatalf("Up before a block under text made %q", d.Markdown())
	}
	d = New("```go\nx\n```")
	d.Document().SetSelection(0, 0)
	if !d.key(ui.KeyUp, 0) || d.Markdown() != "\n```go\nx\n```" {
		t.Fatalf("Up before a leading block made %q", d.Markdown())
	}
}
