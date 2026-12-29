package blockedit

import (
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/richtext"
)

func TestMarkdownRoundTrip(t *testing.T) {
	for _, md := range []string{
		"",
		"hello",
		"a\nb",
		"a\n```go\nfunc f() {}\n```\nb",
		"```go\n```",
		"```go\n\n\n```",
		"```go\na\n```\n```py\nb\n```",
		"```go\na\n```\n```py\n```",
		"~~~~sh\nx\n~~~~",
		"````md\n```js\n```\n````",
		"> quoted\n\nafter",
		"```go\nunclosed",
		"# not a heading\n**not bold**",
	} {
		if got := New(md).Markdown(); got != md {
			t.Errorf("round trip of %q gave %q", md, got)
		}
	}
}

type blockShape struct {
	code bool
	lang string
}

func shapes(d *Doc) []blockShape {
	var out []blockShape
	for _, b := range d.Blocks() {
		out = append(out, blockShape{b.Code, b.Lang})
	}
	return out
}

func TestRestoreBlocks(t *testing.T) {
	for _, tc := range []struct {
		md   string
		want []blockShape
	}{
		{"a\n```go\nx\n```\n```py\ny\n```", []blockShape{{false, ""}, {true, "go"}, {true, "py"}}},
		{"```go\nunclosed", []blockShape{{false, ""}}},
		{"```go\nx\n```\n```py\n```", []blockShape{{true, "go"}, {true, "py"}}},
		{"> q\n```\n```", []blockShape{{false, ""}, {true, ""}}},
	} {
		if got := shapes(New(tc.md)); !slices.Equal(got, tc.want) {
			t.Errorf("%q: blocks %v, want %v", tc.md, got, tc.want)
		}
	}
}

func TestQuoteRestoresAsQuoteParagraph(t *testing.T) {
	d := New("> q\nplain")
	if st := d.Document().Text().ParagraphStyleAt(0); !st.Quote {
		t.Fatalf("quote line restored as %+v", st)
	}
}

func TestCodeWithFenceGetsLongerFence(t *testing.T) {
	d := New("```md\nx\n```")
	b := d.Blocks()[0]
	d.Document().Edit(func(e *richtext.Edit) {
		e.ReplaceString(b.End, b.End, "\n```", richtext.Attributes{})
	})
	if got, want := d.Markdown(), "````md\nx\n```\n````"; got != want {
		t.Fatalf("markdown %q, want %q", got, want)
	}
	if got := New(d.Markdown()).Markdown(); got != d.Markdown() {
		t.Fatalf("longer fence doesn't round trip: %q", got)
	}
}

// Enter in code makes a paragraph the block keeps, through undo and redo.
func TestLanguageFollowsEditsUndoRedo(t *testing.T) {
	d := New("intro\n```go\nab\n```\nouter")
	b := d.Blocks()[1]
	d.Document().Edit(func(e *richtext.Edit) {
		e.ReplaceString(b.Start+1, b.Start+1, "\n", richtext.Attributes{})
	})
	after := "intro\n```go\na\nb\n```\nouter"
	if got := d.Markdown(); got != after {
		t.Fatalf("split: %q", got)
	}
	d.Document().Undo()
	if got := d.Markdown(); got != "intro\n```go\nab\n```\nouter" {
		t.Fatalf("undo: %q", got)
	}
	d.Document().Redo()
	if got := d.Markdown(); got != after {
		t.Fatalf("redo: %q", got)
	}
}

func TestSetLanguageUndoRedo(t *testing.T) {
	d := New("```go\nx\n```\n```py\ny\n```")
	d.SetLanguage(d.Blocks()[0], "rust")
	want := "```rust\nx\n```\n```py\ny\n```"
	if got := d.Markdown(); got != want {
		t.Fatalf("set: %q", got)
	}
	d.Document().Undo()
	if got := d.Markdown(); got != "```go\nx\n```\n```py\ny\n```" {
		t.Fatalf("undo: %q", got)
	}
	d.Document().Redo()
	if got := d.Markdown(); got != want {
		t.Fatalf("redo: %q", got)
	}
}

func TestFragment(t *testing.T) {
	d := New("ab\n```go\nxy\nz\n```\ncd")
	code := d.Blocks()[1]
	if got := d.Fragment(code.Start, code.Start+2); got != "xy" {
		t.Fatalf("inside code: %q", got)
	}
	if got := d.Fragment(1, code.End+3); got != "b\n```go\nxy\nz\n```\ncd" {
		t.Fatalf("across: %q", got)
	}
}

// A pasted fragment's code blocks keep their languages, through undo and
// redo, wherever it lands.
func TestPasteKeepsLanguages(t *testing.T) {
	d := New("one\ntwo")
	d.Document().SetSelection(3, 3) // end of "one"
	d.Paste("```py\nx = 1\n```", false)
	want := "one\n```py\nx = 1\n```\ntwo"
	if got := d.Markdown(); got != want {
		t.Fatalf("paste at a line end: %q", got)
	}
	d.Document().Undo()
	if got := d.Markdown(); got != "one\ntwo" {
		t.Fatalf("undo: %q", got)
	}
	d.Document().Redo()
	if got := d.Markdown(); got != want {
		t.Fatalf("redo: %q", got)
	}

	d = New("abcd")
	d.Document().SetSelection(2, 2)
	d.Paste("x\n```go\ny\n```\nz", false)
	if got := d.Markdown(); got != "abx\n```go\ny\n```\nzcd" {
		t.Fatalf("paste mid-line: %q", got)
	}
}

func TestPasteInsideCodeIsLiteral(t *testing.T) {
	d := New("```go\nab\n```")
	b := d.Blocks()[0]
	d.Document().SetSelection(b.End, b.End)
	d.Paste("x\n```\ny", true)
	if got, want := d.Markdown(), "````go\nabx\n```\ny\n````"; got != want {
		t.Fatalf("markdown %q, want %q", got, want)
	}
	if n := len(d.Blocks()); n != 1 {
		t.Fatalf("%d blocks after a literal paste", n)
	}
}

// Copying a code block and pasting it elsewhere keeps its language.
func TestCopyPasteCodeBlockElsewhere(t *testing.T) {
	d := New("top\n```rust\nfn x() {}\n```\nbottom")
	code := d.Blocks()[1]
	clip := d.Fragment(code.Start-1, code.End+1) // from the end of "top" to the start of "bottom"
	n := d.Document().Text().Len()
	d.Document().SetSelection(n, n)
	d.Paste(clip, false)
	if got, want := d.Markdown(), "top\n```rust\nfn x() {}\n```\nbottom\n```rust\nfn x() {}\n```\n"; got != want {
		t.Fatalf("markdown %q, want %q", got, want)
	}
}

// A reply after a quote is never the quote's lazy continuation: a blank
// line always ends a quote before the text after it, the break #154 gives
// Add to chat, and that blank line is no paragraph of its own.
func TestQuoteEndsBeforeReply(t *testing.T) {
	for _, tc := range []struct{ md, want string }{
		{"> q\n", "> q\n\n"},
		{"> q\nreply", "> q\n\nreply"},
		{"> q\n\nreply", "> q\n\nreply"},
		{"> a\n> b", "> a\n> b"},
		{"> a\n\n\n> b", "> a\n\n\n> b"},
		{"> q\n```\nx\n```", "> q\n```\nx\n```"},
	} {
		if got := New(tc.md).Markdown(); got != tc.want {
			t.Errorf("%q gave %q, want %q", tc.md, got, tc.want)
		}
	}
	// The quote of Add to chat leaves one empty paragraph, the caret's,
	// and a reply typed there sends outside the quote.
	d := New("> q\n")
	if n := len(paragraphs(d.Document().Text())); n != 2 {
		t.Fatalf("%d paragraphs, want the quote and one for the reply", n)
	}
	end := d.Document().Text().Len()
	d.Document().Edit(func(e *richtext.Edit) {
		e.ReplaceString(end, end, "reply", richtext.Attributes{})
	})
	if got := d.Markdown(); got != "> q\n\nreply" {
		t.Fatalf("reply after the quote gave %q", got)
	}
}

// Each paragraph's text is in the Markdown at its start, as the composer
// styles a paragraph by the Markdown's ranges.
func TestMarkdownStarts(t *testing.T) {
	d := New("a 👋\n```go\nx\n\n```\n> q\n\nr\n````md\n```\n````")
	md := []rune(d.Markdown())
	ps := paragraphs(d.Document().Text())
	starts := d.MarkdownStarts()
	if len(starts) != len(ps) {
		t.Fatalf("%d starts for %d paragraphs", len(starts), len(ps))
	}
	for k, p := range ps {
		n := len([]rune(p.text))
		if s := starts[k]; s < 0 || s+n > len(md) || string(md[s:s+n]) != p.text {
			t.Errorf("paragraph %d %q: start %d", k, p.text, starts[k])
		}
	}
	if k := starts[2]; k != len([]rune("a 👋\n```go\nx\n")) {
		t.Errorf("empty code line starts at %d", k)
	}
}

// A draft set over code takes the new draft's paragraphs' styles: a send
// from inside a code block empties the draft, leaving no code.
func TestSetMarkdownOverCode(t *testing.T) {
	for _, md := range []string{"", "plain", "> q\n"} {
		d := New("```go\nx\n```")
		d.SetMarkdown(md)
		want := New(md).Markdown()
		if got := d.Markdown(); got != want {
			t.Errorf("SetMarkdown(%q) over code gave %q, want %q", md, got, want)
		}
	}
}

func TestCodeOfBlock(t *testing.T) {
	d := New("a\n```go\nx\n\ny 👋\n```\n```py\n```")
	var got []string
	for _, b := range d.Blocks() {
		if b.Code {
			got = append(got, d.Code(b))
		}
	}
	if want := []string{"x\n\ny 👋", ""}; !slices.Equal(got, want) {
		t.Fatalf("code %q, want %q", got, want)
	}
}

// The cold review of ae11b4d: each case is a probe that failed there.

// Undo after a draft set or a paste brings back the old blocks with their
// old languages: an edit never points an ID already used at a new block.
func TestUndoAfterSetMarkdownOrPasteKeepsLanguage(t *testing.T) {
	d := New("```go\nx\n```")
	d.SetMarkdown("```py\ny\n```")
	d.Document().Undo()
	expectMD(t, d, "```go\nx\n```")
	d.Document().Redo()
	expectMD(t, d, "```py\ny\n```")

	d = New("```go\nab\n```\nc")
	d.Document().SetSelection(0, 4)
	d.Paste("```py\nx\n```\nz", false)
	d.Document().Undo()
	expectMD(t, d, "```go\nab\n```\nc")
}

func expectMD(t *testing.T, d *Doc, want string) {
	t.Helper()
	if got := d.Markdown(); got != want {
		t.Fatalf("markdown %q, want %q", got, want)
	}
}

func TestSetMarkdownEmptyIsOnePlainParagraph(t *testing.T) {
	d := New("```go\nx\n```")
	d.SetMarkdown("")
	expectMD(t, d, "")
	if n := len(paragraphs(d.Document().Text())); n != 1 || d.Document().Text().ParagraphStyleAt(0).CodeBlock {
		t.Fatalf("%d paragraphs, first %+v", n, d.Document().Text().ParagraphStyleAt(0))
	}
}

func TestEmptyLastBlockKeepsLanguage(t *testing.T) {
	expectMD(t, New("a\n```go\n```"), "a\n```go\n```")
}

// A language set on a block whose last line is blank names the whole
// block; so does unwrapping it.
func TestSetLanguageBlockEndingBlank(t *testing.T) {
	d := New("```go\nx\n\n```")
	d.SetLanguage(d.Blocks()[0], "rust")
	expectMD(t, d, "```rust\nx\n\n```")
	d.Document().Undo()
	expectMD(t, d, "```go\nx\n\n```")
}

// A line broken at the start of the second of two blocks stays in it.
func TestEnterAtStartOfAdjacentBlock(t *testing.T) {
	d, tt, _ := rulesFixture(t, "```go\na\n```\n```py\nb\n```")
	b := d.Blocks()[1]
	d.Document().SetSelection(b.Start, b.Start)
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	expectMD(t, d, "```go\na\n```\n```py\n\nb\n```")
	if got := codeLangs(d); !slices.Equal(got, []string{"go", "py"}) {
		t.Fatalf("languages %v", got)
	}
}

// A literal paste of lines into code keeps them in that block.
func TestLiteralPasteStaysInAdjacentBlock(t *testing.T) {
	d := New("```go\na\n```\n```py\nb\n```")
	b := d.Blocks()[1]
	d.Document().SetSelection(b.Start, b.Start)
	d.Paste("x\ny\n", true)
	expectMD(t, d, "```go\na\n```\n```py\nx\ny\nb\n```")
}

func TestBlockOfOneBlankLineRoundTrips(t *testing.T) {
	for _, md := range []string{"```go\n\n```", "```go\n```", "a\n```\n\n```\nb", "```go\n\n\n```"} {
		expectMD(t, New(md), md)
	}
}

func TestCRLFRestoresAsLF(t *testing.T) {
	d := New("a\r\n```go\r\nx\r\n```\r\nb")
	expectMD(t, d, "a\n```go\nx\n```\nb")
	if got := codeLangs(d); !slices.Equal(got, []string{"go"}) {
		t.Fatalf("languages %q", got)
	}
	d.Document().SetSelection(d.Document().Text().Len(), d.Document().Text().Len())
	d.Paste("\r\n```py\r\ny\r\n```", false)
	expectMD(t, d, "a\n```go\nx\n```\nb\n```py\ny\n```")
	b := d.Blocks()[3]
	d.Document().SetSelection(b.End, b.End)
	d.Paste("\r\nz", true)
	expectMD(t, d, "a\n```go\nx\n```\nb\n```py\ny\nz\n```")
}

// Copying no rune of a block copies no block.
func TestFragmentInventsNoEmptyBlock(t *testing.T) {
	d := New("a\n```go\nx\n```")
	b := d.Blocks()[1]
	if got := d.Fragment(b.Start-1, b.Start); got != "\n" {
		t.Fatalf("line break before a block copied as %q", got)
	}
	if got := d.Fragment(b.End, b.End); got != "" {
		t.Fatalf("empty selection copied %q", got)
	}
}

// A whole block copied keeps its fences; part of one is its bare code.
func TestFragmentOfWholeBlockKeepsFences(t *testing.T) {
	d := New("```go\nx\ny\n```")
	n := d.Document().Text().Len()
	if got := d.Fragment(0, n); got != "```go\nx\ny\n```" {
		t.Fatalf("select-all copied %q", got)
	}
	if got := d.Fragment(0, 1); got != "x" {
		t.Fatalf("part copied %q", got)
	}
}

func TestSetLanguageKeepsOneBlankLine(t *testing.T) {
	d := New("```go\n\n```")
	d.SetLanguage(d.Blocks()[0], "rust")
	expectMD(t, d, "```rust\n\n```")
}

// Backspace unwraps the whole block, its blank last line too.
func TestUnwrapBlockEndingBlank(t *testing.T) {
	d, tt, _ := rulesFixture(t, "a\n```go\nx\n\n```")
	b := d.Blocks()[1]
	d.Document().SetSelection(b.Start, b.Start)
	tt.Frame()
	tt.Key(0, ui.KeyBackspace)
	expectMD(t, d, "a\nx\n")
}

// A closing fence typed in a block makes text of all the code after it,
// its blank last line too.
func TestTypedClosingFenceExitsBlankTail(t *testing.T) {
	d, tt, _ := rulesFixture(t, "```go\na\nb\n\n```")
	d.Document().SetSelection(1, 1)
	tt.Frame()
	tt.Key(ui.Shift, ui.KeyEnter)
	typeRunes(tt, "```")
	tt.Key(0, ui.KeyEnter)
	expectMD(t, d, "```go\na\n```\n\nb\n")
}

// A blank line in a quote, as Add to chat writes a bare ">", is a line of
// the quote, not text between two quotes.
func TestQuoteBlankLineStaysInQuote(t *testing.T) {
	for _, tc := range []struct{ md, want string }{
		{"> one\n>\n> two\n\nreply", "> one\n>\n> two\n\nreply"},
		{"> one\n>   \n> two", "> one\n>\n> two"},
		{"> > a\n> >\n> > b", "> > a\n> >\n> > b"},
	} {
		d := New(tc.md)
		if got := d.Markdown(); got != tc.want {
			t.Errorf("%q gave %q, want %q", tc.md, got, tc.want)
		}
		if st := d.Document().Text().ParagraphStyleAt(len([]rune(strings.SplitN(tc.md, "\n", 2)[0])) + 1); !st.Quote {
			t.Errorf("%q: blank quote line restored as %+v", tc.md, st)
		}
	}
	// A blank line before a bare ">" is between two quotes, as before
	// "> b": the quotes stay two.
	if st := New("> a\n\n>").Document().Text().ParagraphStyleAt(2); st.Quote {
		t.Errorf("the blank line between two quotes taken as their break: %+v", st)
	}
	// A quote of one paragraph, and one with a fence, still end where
	// they did.
	for _, md := range []string{"> q\n\nafter", "> ```go\n> x\n> ```\n\nafter", "> q\n>\n\nafter"} {
		if got := New(md).Markdown(); got != md {
			t.Errorf("%q gave %q", md, got)
		}
	}
}

// Drafts as Add to chat writes them (#154: a blank line before and after
// the quote) come back as they are, the reply's line after the quote's
// blank line outside it.
func TestAddToChatDraftRoundTrips(t *testing.T) {
	for _, md := range []string{"see\n\n> q\n\n", "> q\n\n", "see\n\n> one\n>\n> two\n\n", "see\n\n> q\n\nreply"} {
		d := New(md)
		if got := d.Markdown(); got != md {
			t.Errorf("%q gave %q", md, got)
		}
		n := d.Document().Text().Len()
		if st := d.Document().Text().ParagraphStyleAt(n); st.Quote {
			t.Errorf("%q: the reply's line is in the quote", md)
		}
	}
}

// Markdown read and written again is as it was the first time: the draft
// written is one the editor reads back to itself. Those the editor
// writes itself come back exactly, a blank line between a quote and code
// among them; a quote's reply line gets #154's break (TestQuoteEndsBeforeReply).
func TestMarkdownRoundTripIsIdempotent(t *testing.T) {
	exact := []string{
		"> a\n\n",
		"> a",
		"> a\n```go\nx\n```",
		"> a\n\n```go",
		"> a\n\n```go\nx",
		"> a\n\n```go\nx\n```",
		"> a\n\nb",
		"> a\n>\n> b\n\nc",
		">\n> a",
		"```go\nx\n```\n\n> a",
		"a\n\n```\nx\n```\n\nb",
		"```\n\n```",
		"````md\n```go\nx\n```\n````",
		"> > deep\n\nout",
		"a\n",
		"\n",
	}
	normalized := []string{
		"> a\n",
		"> a\nb",
		"```go\nunclosed",
		"x\n```\n\n```py\ny\n```\n\n```",
		"> a\n\n\n```\nx\n```\n\n\n> b\n",
	}
	for _, x := range append(exact, normalized...) {
		once := New(x).Markdown()
		if twice := New(once).Markdown(); twice != once {
			t.Errorf("%q: written %q, then %q", x, once, twice)
		}
	}
	for _, x := range exact {
		if got := New(x).Markdown(); got != x {
			t.Errorf("%q written back as %q", x, got)
		}
	}
}

// Many unclosed fences read in one pass, as text: each scan for a closing
// fence that one before already failed is skipped.
func TestManyUnclosedFencesReadAsText(t *testing.T) {
	// Work is counted, not timed: four times the fences is about four times
	// the memory, where quadratic reading makes it sixteen.
	read := func(fences int) (*Doc, uint64) {
		md := strings.Repeat("```go\nx\n", fences)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		d := New(md)
		runtime.ReadMemStats(&after)
		if lines := 2*fences + 1; d.closerScans > lines {
			t.Fatalf("reading %d unclosed fences scanned %d lines for a closing one, want one pass of %d at most", fences, d.closerScans, lines)
		}
		return d, after.TotalAlloc - before.TotalAlloc
	}
	_, small := read(1000)
	d, large := read(4000)
	if large > 8*small {
		t.Fatalf("four times the unclosed fences allocated %d times the memory (%d, then %d bytes)", large/small, small, large)
	}
	for _, b := range d.Blocks() {
		if b.Code {
			t.Fatal("an unclosed fence read as code")
		}
	}
	// A shorter fence after a longer unclosed one still finds its closer.
	d = New("````\na\n```\nb\n```")
	if got := d.Markdown(); got != "````\na\n```\nb\n```" {
		t.Fatalf("markdown %q", got)
	}
	code := 0
	for _, b := range d.Blocks() {
		if b.Code {
			code++
		}
	}
	if code != 1 {
		t.Fatalf("%d code blocks, want the ``` one", code)
	}
}

// "Add to chat" twice puts two quotes in a draft, with a blank line between.
func TestBlankLinesBetweenQuotesCountOneForOne(t *testing.T) {
	for _, md := range []string{"> one\n\n> two", "> one\n\n\n> two", "see\n\n> one\n\n> two\n\nreply", "> a\n\n> b\n\n> c\n\n"} {
		if got := New(md).Markdown(); got != md {
			t.Errorf("%q gave %q", md, got)
		}
	}
}

// A > pasted within a line stays, and one at its start makes a quote (270).
func TestPasteOfAQuoteMarkWithinALine(t *testing.T) {
	d := New("echo hi ")
	d.rt.Edit(func(e *richtext.Edit) { e.Select(8, 8) })
	d.Paste("> out.txt", false)
	if got, want := d.Markdown(), "echo hi > out.txt"; got != want {
		t.Errorf("within a line: %q, want %q", got, want)
	}
	d = New("")
	d.Paste("> said", false)
	if ps := paragraphs(d.rt.Text()); !ps[0].style.Quote || ps[0].text != "said" {
		t.Errorf("at a line's start: %+v", ps)
	}
}

// Words copied out of a quote are only the words (271).
func TestFragmentOfWordsInAQuote(t *testing.T) {
	d := New("> one two\n> three")
	if got := d.Fragment(4, 7); got != "two" {
		t.Errorf("a word: %q", got)
	}
	if got := d.Fragment(0, 7); got != "> one two" {
		t.Errorf("the whole line: %q", got)
	}
}
