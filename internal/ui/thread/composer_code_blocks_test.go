package thread

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

// caretText splits a "|"-marked text into the text and the caret offset in
// runes; two bars mark a selection.
func caretText(t *testing.T, marked string) (string, int, int) {
	t.Helper()
	first := strings.Index(marked, "|")
	if first < 0 {
		t.Fatalf("no caret in %q", marked)
	}
	rest := marked[first+1:]
	text := marked[:first] + rest
	start := utf8.RuneCountInString(marked[:first])
	end := start
	if second := strings.Index(rest, "|"); second >= 0 {
		text = marked[:first] + rest[:second] + rest[second+1:]
		end = start + utf8.RuneCountInString(rest[:second])
	}
	return text, start, end
}

// applyEdit applies e to text and marks the resulting selection with bars.
func applyEdit(t *testing.T, text string, e composerEdit) string {
	t.Helper()
	rs := []rune(text)
	if e.Start < 0 || e.End > len(rs) || e.Start > e.End {
		t.Fatalf("edit %+v out of range for %d runes", e, len(rs))
	}
	out := []rune(string(rs[:e.Start]) + e.Text + string(rs[e.End:]))
	if e.SelStart > e.SelEnd || e.SelEnd > len(out) {
		t.Fatalf("selection %d..%d out of range for %q", e.SelStart, e.SelEnd, string(out))
	}
	if e.SelStart == e.SelEnd {
		return string(out[:e.SelStart]) + "|" + string(out[e.SelStart:])
	}
	return string(out[:e.SelStart]) + "|" + string(out[e.SelStart:e.SelEnd]) + "|" + string(out[e.SelEnd:])
}

func TestComposerCodeBlocksMultipleWithTextBetween(t *testing.T) {
	text := "intro\n```go\nfunc a() {}\n```\nbetween the cards\n~~~py extra\nx = 1\ny = 2\n~~~\noutro\n```\nunclosed"
	blocks := composerCodeBlocks(text)
	if len(blocks) != 3 {
		t.Fatalf("want 3 blocks, got %d: %+v", len(blocks), blocks)
	}
	want := []struct {
		open, close, last int
		lang, info        string
		body              string
	}{
		{1, 3, 3, "go", "go", "func a() {}"},
		{5, 8, 8, "py", "py extra", "x = 1\ny = 2"},
		{10, -1, 11, "", "", "unclosed"},
	}
	rs := []rune(text)
	for i, w := range want {
		b := blocks[i]
		if b.OpenLine != w.open || b.CloseLine != w.close || b.LastLine != w.last {
			t.Errorf("block %d lines = open %d close %d last %d, want %d %d %d", i, b.OpenLine, b.CloseLine, b.LastLine, w.open, w.close, w.last)
		}
		if b.Lang != w.lang || strings.TrimSpace(string(rs[b.Info.Start:b.Info.End])) != w.info {
			t.Errorf("block %d lang %q info %q, want %q %q", i, b.Lang, string(rs[b.Info.Start:b.Info.End]), w.lang, w.info)
		}
		if got := string(rs[b.Body.Start:b.Body.End]); got != w.body {
			t.Errorf("block %d body %q, want %q", i, got, w.body)
		}
	}
	// The prose between the cards is in no block.
	between := strings.Index(text, "between")
	for _, b := range blocks {
		if b.containsLine(lineOf([]rune(text), utf8.RuneCountInString(text[:between]))) {
			t.Fatalf("prose between cards counted in block %+v", b)
		}
	}
}

func TestComposerCodeBlocksAgreeWithMarkdownScanner(t *testing.T) {
	// A backtick info string is no fence, as the live-Markdown scanner says:
	// the last line opens a block instead.
	if got := composerCodeBlocks("```a`b\ncode\n```"); len(got) != 1 || got[0].OpenLine != 2 || got[0].CloseLine != -1 {
		t.Fatalf("backtick info string must not open a fence: %+v", got)
	}
	// A shorter fence doesn't close a longer one.
	if got := composerCodeBlocks("````\n```\n````"); len(got) != 1 || got[0].CloseLine != 2 {
		t.Fatalf("short fence closed a long one: %+v", got)
	}
}

func TestComposerSetCodeLanguageRewritesOnlyThatBlock(t *testing.T) {
	text := "a\n```go\nx\n```\nb\n```py title=\"x.py\"\ny\n```\nc"
	blocks := composerCodeBlocks(text)
	if len(blocks) != 2 {
		t.Fatalf("want 2 blocks, got %+v", blocks)
	}
	cases := []struct {
		block int
		lang  string
		want  string
	}{
		{1, "rust", "a\n```go\nx\n```\nb\n```rust title=\"x.py\"\ny\n```\nc"},
		{0, "typescript", "a\n```typescript\nx\n```\nb\n```py title=\"x.py\"\ny\n```\nc"},
		{0, "", "a\n```\nx\n```\nb\n```py title=\"x.py\"\ny\n```\nc"},
		// Plain text keeps metadata from being read as the language.
		{1, "", "a\n```go\nx\n```\nb\n```text title=\"x.py\"\ny\n```\nc"},
	}
	for _, tc := range cases {
		e := composerSetCodeLanguage(text, blocks[tc.block], tc.lang)
		got := strings.Replace(applyEdit(t, text, e), "|", "", 1)
		if got != tc.want {
			t.Errorf("block %d -> %q:\n got %q\nwant %q", tc.block, tc.lang, got, tc.want)
		}
	}
}

func TestComposerCodeLanguageUnknownKept(t *testing.T) {
	items := composerCodeLanguageItems("foobar")
	if len(items) == 0 || items[0].ID != "foobar" || items[0].Label != "foobar" {
		t.Fatalf("unknown language must lead the list as its own entry, got %+v", items[:min(3, len(items))])
	}
	if got := composerCodeLanguageLabel("foobar"); got != "foobar" {
		t.Fatalf("label of unknown language = %q", got)
	}
	// A known one, or an alias of one, adds nothing.
	for _, lang := range []string{"go", "ts", ""} {
		if n := len(composerCodeLanguageItems(lang)); n != len(composerCodeLanguages) {
			t.Fatalf("%q added an entry: %d items", lang, n)
		}
	}
	if got := composerCodeLanguageLabel(""); got != "Plain text" {
		t.Fatalf("empty language label = %q", got)
	}
	if got := composerCodeLanguageLabel("yml"); got != "YAML" {
		t.Fatalf("alias label = %q", got)
	}
}

func TestComposerCodeLanguageFilterAliasFirst(t *testing.T) {
	for _, tc := range []struct{ query, first string }{
		{"ts", "typescript"},
		{"yml", "yaml"},
		{"py", "python"},
		{"sh", "bash"},
		{"  RUST ", "rust"},
	} {
		got := filterComposerCodeLanguages(composerCodeLanguages, tc.query)
		if len(got) == 0 || got[0].ID != tc.first {
			t.Errorf("filter %q: first = %+v, want %q", tc.query, got[:min(1, len(got))], tc.first)
		}
	}
	// Substring matches on label or id.
	got := filterComposerCodeLanguages(composerCodeLanguages, "script")
	ids := map[string]bool{}
	for _, l := range got {
		ids[l.ID] = true
	}
	if !ids["javascript"] || !ids["typescript"] || ids["go"] {
		t.Fatalf("substring filter = %+v", got)
	}
	if got := filterComposerCodeLanguages(composerCodeLanguages, ""); len(got) != len(composerCodeLanguages) {
		t.Fatalf("empty query must list all")
	}
	if got := filterComposerCodeLanguages(composerCodeLanguages, "zzzz"); len(got) != 0 {
		t.Fatalf("no match should be empty, got %+v", got)
	}
}

func TestComposerCodeEnter(t *testing.T) {
	cases := []struct {
		name, in, want string // want "" means Enter is not the block's
	}{
		{"plain newline inside block", "```go\nfoo|\n```", "```go\nfoo\n|\n```"},
		{"keeps indent", "```go\nfunc a() {\n\tif x {|\n```", "```go\nfunc a() {\n\tif x {\n\t|\n```"},
		{"keeps space indent before caret only", "```\n    ab|cd\n```", "```\n    ab\n    |cd\n```"},
		{"replaces selection", "```\nab|cd|ef\n```", "```\nab\n|ef\n```"},
		{"exits on closing fence", "```go\nfoo\n```|", "```go\nfoo\n```\n|"},
		{"exits on closing fence before prose", "```go\nfoo\n```|\nafter", "```go\nfoo\n```\n|\nafter"},
		{"exits on trailing blank lines", "```go\nfoo\n\n|\n```\nafter", "```go\nfoo\n```\n|\nafter"},
		{"trailing blanks close an unclosed block", "```go\nfoo\n\n|", "```go\nfoo\n```\n|"},
		{"one blank line stays in", "```go\nfoo\n|\n```", "```go\nfoo\n\n|\n```"},
		{"two blank lines alone stay in", "```\n\n|\n```", "```\n\n\n|\n```"},
		{"fence + Enter opens a block", "text\n```ts|", "text\n```ts\n|\n```"},
		{"fence + Enter above prose opens a block", "```|\nprose", "```\n|\n```\nprose"},
		{"Enter on a closed opener goes into the code", "```go|\nfoo\n```", "```go\n|\nfoo\n```"},
		{"prose is not the block's", "hello|", ""},
		{"prose between blocks", "```\na\n```\nmid|\n```\nb\n```", ""},
		{"caret before the fence end is not the opener", "``|`go\n```", ""},
		{"selection leaving the block", "```\na|b\n```\nc|d", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text, s, e := caretText(t, tc.in)
			edit, ok := composerCodeEnter(text, s, e)
			if tc.want == "" {
				if ok {
					t.Fatalf("Enter taken in prose: %+v", edit)
				}
				return
			}
			if !ok {
				t.Fatalf("Enter not taken")
			}
			if got := applyEdit(t, text, edit); got != tc.want {
				t.Fatalf("\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestComposerCodeTab(t *testing.T) {
	cases := []struct {
		name, in string
		out      bool
		want     string
	}{
		{"collapsed inserts two spaces", "```\nab|c\n```", false, "```\nab  |c\n```"},
		{"selection indents its lines", "```\n|a\n\nb|\nc\n```", false, "```\n  |a\n\n  b|\nc\n```"},
		{"selection ending at line start skips that line", "```\n|a\n|b\n```", false, "```\n  |a\n|b\n```"},
		{"outdent two spaces", "```\n  a|b\n```", true, "```\na|b\n```"},
		{"outdent tab then space", "```\n\t|a\n b|\n```", true, "```\n|a\nb|\n```"},
		{"outdent nothing to do", "```\na|\n```", true, "```\na|\n```"},
		{"prose Tab is not the block's", "hi|", false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text, s, e := caretText(t, tc.in)
			edit, ok := composerCodeTab(text, s, e, tc.out)
			if tc.want == "" {
				if ok {
					t.Fatalf("Tab taken in prose: %+v", edit)
				}
				return
			}
			if !ok {
				t.Fatalf("Tab not taken")
			}
			if got := applyEdit(t, text, edit); got != tc.want {
				t.Fatalf("\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}

func testCodeTheme() *editor.Theme {
	return editor.DefaultTheme(ui.DarkTheme())
}

// colorAt returns the color the last range covering rune i gives it.
func colorAt(ranges []ui.TextRange, i int) (ui.Color, bool) {
	var c ui.Color
	ok := false
	for _, r := range ranges {
		if r.Start <= i && i < r.End && r.Color.A != 0 {
			c, ok = r.Color, true
		}
	}
	return c, ok
}

func TestComposerCodeHighlightPerLanguage(t *testing.T) {
	ct := testCodeTheme()
	text := "say\n```go\nfunc main() {}\n```\nand\n```py\ndef f(): pass\n```\n```nosuchlang\nfunc x\n```"
	blocks := composerCodeBlocks(text)
	var h composerCodeHighlighter
	ranges, wake := h.ranges(text, blocks, ct, time.Unix(0, 0))
	if wake != 0 {
		t.Fatalf("small blocks must not defer, wake %v", wake)
	}
	kw := ct.TokenColor(editor.TokenKeyword)
	goFunc := strings.Index(text, "func main")
	pyDef := utf8.RuneCountInString(text[:strings.Index(text, "def f")])
	if c, ok := colorAt(ranges, goFunc); !ok || c != kw {
		t.Fatalf("go keyword color = %v %v, want %v", c, ok, kw)
	}
	if c, ok := colorAt(ranges, pyDef); !ok || c != kw {
		t.Fatalf("python keyword color = %v %v, want %v", c, ok, kw)
	}
	unknown := utf8.RuneCountInString(text[:strings.LastIndex(text, "func x")])
	if c, ok := colorAt(ranges, unknown); ok && c == kw {
		t.Fatalf("unknown language must not be highlighted as code")
	}
	// Prose between the blocks is untouched.
	if _, ok := colorAt(ranges, strings.Index(text, "and")); ok {
		t.Fatalf("prose got a token color")
	}
}

func TestComposerCodeHighlightSizeLimits(t *testing.T) {
	ct := testCodeTheme()
	kw := ct.TokenColor(editor.TokenKeyword)
	now := time.Unix(100, 0)

	huge := "```go\n" + strings.Repeat("func a() {}\n", 20_001/12+1) + "```"
	var h composerCodeHighlighter
	ranges, wake := h.ranges(huge, composerCodeBlocks(huge), ct, now)
	if len(ranges) != 0 || wake != 0 {
		t.Fatalf("blocks over 20k chars must be skipped: %d ranges, wake %v", len(ranges), wake)
	}

	big := "```go\n" + strings.Repeat("func a() {}\n", 2_001/12+1) + "```"
	blocks := composerCodeBlocks(big)
	ranges, wake = h.ranges(big, blocks, ct, now)
	if len(ranges) != 0 || wake != composerCodeHighlightDelay {
		t.Fatalf("blocks over 2k chars must defer: %d ranges, wake %v", len(ranges), wake)
	}
	// Still waiting: it asks to wake at the same deadline, not later.
	ranges, wake = h.ranges(big, blocks, ct, now.Add(100*time.Millisecond))
	if len(ranges) != 0 || wake != composerCodeHighlightDelay-100*time.Millisecond {
		t.Fatalf("pending block: %d ranges, wake %v", len(ranges), wake)
	}
	ranges, wake = h.ranges(big, blocks, ct, now.Add(composerCodeHighlightDelay))
	if c, ok := colorAt(ranges, 6); !ok || c != kw || wake != 0 {
		t.Fatalf("deferred block not highlighted when due: %v %v wake %v", c, ok, wake)
	}
	// Cached: an idle frame neither waits nor recomputes.
	if _, wake = h.ranges(big, blocks, ct, now.Add(time.Hour)); wake != 0 {
		t.Fatalf("idle frame asked to wake: %v", wake)
	}
	// An edit keeps the last colors while the new ones wait.
	edited := strings.Replace(big, "```go\nfunc", "```go\nfunc ", 1)
	ranges, wake = h.ranges(edited, composerCodeBlocks(edited), ct, now.Add(2*time.Hour))
	if wake != composerCodeHighlightDelay || len(ranges) == 0 {
		t.Fatalf("edit of a big block: %d ranges, wake %v", len(ranges), wake)
	}
}

func TestComposerCodeCardRangesHideFencesAwayFromCaret(t *testing.T) {
	text := "a\n```go\nx\n```\nb"
	blocks := composerCodeBlocks(text)
	pal := composerCodeCardPalette{Hidden: ui.Hex("#000010"), Fence: ui.Hex("#000011"), Code: ui.Hex("#000012")}
	ranges := composerCodeCardRanges(blocks, -1, pal)
	open, closing, code := 2, 10, 8
	if c, _ := colorAt(ranges, open); c != pal.Hidden {
		t.Fatalf("opening fence color %v, want hidden", c)
	}
	if c, _ := colorAt(ranges, closing); c != pal.Hidden {
		t.Fatalf("closing fence color %v, want hidden", c)
	}
	if c, _ := colorAt(ranges, code); c != pal.Code {
		t.Fatalf("code color %v", c)
	}
	if _, ok := colorAt(ranges, 0); ok {
		t.Fatalf("prose colored")
	}
	// The caret on a fence shows it, subdued, to edit it.
	ranges = composerCodeCardRanges(blocks, 7, pal) // after "```go"
	if c, _ := colorAt(ranges, open); c != pal.Fence {
		t.Fatalf("opening fence under the caret = %v, want subdued", c)
	}
	if c, _ := colorAt(ranges, closing); c != pal.Hidden {
		t.Fatalf("closing fence away from caret = %v, want hidden", c)
	}
}

func TestComposerMapCaret(t *testing.T) {
	for _, tc := range []struct {
		old     string
		pos     int
		new     string
		wantPos int
	}{
		{"ab|c", 2, "abX|c", 3},
		{"abc", 3, "abcd", 4},
		{"abc", 1, "abc", 1},
		{"xabc", 4, "abc", 3},
	} {
		if got := composerMapCaret(strings.Replace(tc.old, "|", "", 1), tc.pos, strings.Replace(tc.new, "|", "", 1)); got != tc.wantPos {
			t.Errorf("map %q@%d -> %q = %d, want %d", tc.old, tc.pos, tc.new, got, tc.wantPos)
		}
	}
}
