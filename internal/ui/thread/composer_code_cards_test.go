package thread

import (
	"strings"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/richtext"

	"glitched-nova/internal/ui/blockedit"
)

// Each block's first line has its header's room above it, and a block
// right under another the room for that one's bottom and a gap too; text
// and cards keep a margin.
func TestComposerCodeSpace(t *testing.T) {
	doc := blockedit.New("a\n```go\nx\ny\n```\n```py\nz\n```\nb\nc")
	space := composerCodeSpace(doc)
	if got := composerCodeSpace(blockedit.New("```go\nx\n```"))(0); got != composerCodeHeader {
		t.Errorf("space above a draft's first block = %v", got)
	}
	adjacent := 2*composerCodePadY + composerCodeGap + composerCodeHeader
	for p, want := range []float32{0, composerCodeMargin + composerCodeHeader, 0, adjacent, composerCodeMargin, 0} {
		if got := space(p); got != want {
			t.Errorf("space above paragraph %d = %v, want %v", p, got, want)
		}
	}
}

// Adjacent blocks are two cards, apart, each from its header to its last
// line; a block scrolled partly out runs past the view.
func TestComposerCodeCardRects(t *testing.T) {
	doc := blockedit.New("a\n```go\nx\ny\n```\n```py\nz\n```")
	boxes := []richtext.ParagraphBox{
		{Index: 0, Top: 0, Height: 20},
		{Index: 1, Top: 60, Height: 20},
		{Index: 2, Top: 80, Height: 20},
		{Index: 3, Top: 160, Height: 20},
	}
	cards := composerCodeCardRects(doc.Blocks(), boxes, 10, 300, 5, 400)
	if len(cards) != 2 {
		t.Fatalf("%d cards for two blocks", len(cards))
	}
	a, b := cards[0], cards[1]
	near := func(x, y float32) bool { return x-y < 0.01 && y-x < 0.01 }
	if !near(a.rect.Y, 5+60-composerCodePadY-composerCodeHeader) || !near(a.rect.Y+a.rect.H, 5+100+composerCodePadY) {
		t.Errorf("first card %+v", a.rect)
	}
	if b.rect.Y <= a.rect.Y+a.rect.H || !b.head {
		t.Errorf("second card %+v overlaps the first %+v", b.rect, a.rect)
	}
	if a.rect.X != 10 || a.rect.W != 300 {
		t.Errorf("card x %v w %v", a.rect.X, a.rect.W)
	}
	// The first block's first line scrolled out: its card starts above
	// the view, headerless.
	cards = composerCodeCardRects(doc.Blocks(), boxes[2:], 10, 300, 5, 400)
	if len(cards) != 2 || cards[0].head || cards[0].rect.Y >= 5 || !cards[1].head {
		t.Errorf("card scrolled partly out: %+v", cards)
	}
	// A block scrolled all out has no card.
	if cards = composerCodeCardRects(doc.Blocks(), boxes[3:], 10, 300, 5, 400); len(cards) != 1 || cards[0].block.Lang != "py" {
		t.Errorf("cards with the first block out of view: %+v", cards)
	}
}

// Code is colored by its language's tokens, its lines carrying the
// tokenizer's state, as a comment over two lines; prose isn't.
func TestComposerCodeHighlight(t *testing.T) {
	doc := blockedit.New("say **b**\n```go\nfunc f() {}\n/* a\nb */\n```")
	var md composerMarkdownCache
	var hl composerCodeHighlighter
	ct := editor.DefaultTheme(ui.DarkTheme())
	spans := composerSpanLooks(doc, &md, testMDPal, &hl, ct)
	code := richtext.ParagraphStyle{CodeBlock: true}
	color := func(p int, text string, at int) s.Color {
		t.Helper()
		var i int
		for _, l := range spans(p, code, []ui.Span{{Text: text}}) {
			if n := len([]rune(l.span.Text)); at < i+n {
				return l.color
			}
			i += len([]rune(l.span.Text))
		}
		t.Fatalf("no rune %d in %q", at, text)
		return s.Color{}
	}
	if kw := color(1, "func f() {}", 0); kw != ct.TokenColor(editor.TokenKeyword) {
		t.Errorf("func colored %v, want the keyword color", kw)
	}
	comment := ct.TokenColor(editor.TokenComment)
	if c := color(2, "/* a", 3); c != comment {
		t.Errorf("comment colored %v", c)
	}
	if c := color(3, "b */", 0); c != comment {
		t.Errorf("comment's second line colored %v, want the comment color", c)
	}
	// An edit to the code colors it anew.
	start := doc.Blocks()[1].Start
	doc.Document().Edit(func(e *richtext.Edit) { e.ReplaceString(start, start+4, "//", richtext.Attributes{}) })
	if c := color(1, "// f() {}", 0); c != comment {
		t.Errorf("code edited into a comment colored %v", c)
	}
	// Prose takes Markdown's look, not code's.
	got := spans(0, richtext.ParagraphStyle{}, []ui.Span{{Text: "say **b**"}})
	bold := false
	for _, l := range got {
		bold = bold || l.span.Text == "b" && l.weight > 400
	}
	if !bold {
		t.Errorf("prose not styled as Markdown: %+v", got)
	}
}

// Code over the highlighting limit stays uncolored.
func TestComposerCodeHighlightLimit(t *testing.T) {
	big := strings.Repeat("func f() {}\n", composerCodeHighlightMax/12+1)
	doc := blockedit.New("```go\n" + big + "```")
	var md composerMarkdownCache
	var hl composerCodeHighlighter
	ct := editor.DefaultTheme(ui.DarkTheme())
	spans := composerSpanLooks(doc, &md, testMDPal, &hl, ct)
	in := []ui.Span{{Text: "func f() {}"}}
	if out := spans(0, richtext.ParagraphStyle{CodeBlock: true}, in); len(out) != 1 || out[0].span.Text != in[0].Text || out[0].color.A != 0 {
		t.Fatalf("big block colored: %+v", out)
	}
}

// Each card has a language button in its header, adjacent blocks too, and
// picking a language from its list names it in the draft.
func TestComposerCodeLanguagePicker(t *testing.T) {
	_, cs, tt, sent := composerSubmitFixture(t, "enter")
	typeDraft(t, tt, "")
	cs.Draft.Set("```go\nx\n```\n```\ny\n```")
	tt.Frame()
	tt.Frame()
	buttons := 0
	for _, a := range tt.AccessAll() {
		if strings.HasPrefix(a.Name, "Code language: ") {
			buttons++
		}
	}
	if buttons != 2 {
		t.Fatalf("%d language buttons for two adjacent blocks", buttons)
	}
	// The editor leaves each card's header room above its code.
	boxes := cs.editor.doc.Document().VisibleParagraphs()
	if len(boxes) < 2 || boxes[1].Top-(boxes[0].Top+boxes[0].Height) < composerCodeHeader {
		t.Fatalf("no header room between the blocks: %+v", boxes)
	}
	if err := tt.Click("Code language: Plain text"); err != nil {
		t.Fatalf("open picker: %v", err)
	}
	tt.Type("pyth")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if want := "```go\nx\n```\n```python\ny\n```"; cs.Draft.Peek() != want {
		t.Fatalf("Draft %q, want %q", cs.Draft.Peek(), want)
	}
	if len(*sent) != 0 {
		t.Fatalf("Enter in the picker sent %q", *sent)
	}
	if _, open := tt.AccessNamed("Search languages"); open {
		t.Fatalf("picker stayed open")
	}
}
