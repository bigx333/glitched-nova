package markdown

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown/parser"
)

// blocksOf returns the blocks of a kind, in the document's order.
func blocksOf(st *viewState, kind parser.Kind) []int {
	var out []int
	for i := 1; i < st.doc.Len(); i++ {
		if st.doc.Block(i).Kind == kind {
			out = append(out, i)
		}
	}
	return out
}

// Code copied with what is around it stays code (272).
func TestCodeCopiedWithOthersKeepsItsFences(t *testing.T) {
	code := "a := 1\nb := 2"
	_, st := rvView(t, "```go\n"+code+"\n```\n\nBetween\n\n~~~~\nlast one\n~~~~\n", nil)
	blocks, para := blocksOf(st, parser.CodeBlock), blocksOf(st, parser.Paragraph)[0]
	first, mid, last := rvElemOf(t, st, blocks[0]), rvElemOf(t, st, para), rvElemOf(t, st, blocks[1])
	between := rvPart(mid, "Between", 0, 7)
	for name, c := range map[string]struct {
		from, to int // in the first and in the last block
		want     string
	}{
		"all of both":   {0, 8, "```go\n" + code + "\n```\n\nBetween\n\n~~~~\nlast one\n~~~~"},
		"parts of both": {7, 4, "```go\nb := 2\n```\n\nBetween\n\n~~~~\nlast\n~~~~"},
	} {
		got := st.copyMarkdown([]ui.SelectedText{rvPart(first, code, c.from, len(code)), between, rvPart(last, "last one", 0, c.to)})
		if strings.TrimRight(got, "\n") != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	if got := st.copyMarkdown([]ui.SelectedText{rvPart(first, code, 7, 13)}); got != "b := 2" {
		t.Errorf("lines of code alone: %q", got)
	}
}

func htmlOf(t *testing.T, st *viewState, parts ...ui.SelectedText) string {
	t.Helper()
	raw, err := st.copyData(parts).Read(transfer.HTML)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimPrefix(string(raw), `<meta charset="utf-8">`)
}

// Code and cells go to other apps as what they are (273).
func TestCodeAndCellsCopyAsWhatTheyAre(t *testing.T) {
	code := "# setup\n- x *y*"
	_, st := rvView(t, "```sh\n"+code+"\nmore\n```\n\n| a | b |\n|---|---|\n| 1 | 2 |\n| 3 | 4 |\n", nil)
	block := blocksOf(st, parser.CodeBlock)[0]
	if got, want := htmlOf(t, st, rvPart(rvElemOf(t, st, block), code+"\nmore", 0, len(code))), "<pre><code class=\"language-sh\"># setup\n- x *y*\n</code></pre>\n"; got != want {
		t.Errorf("code: %q, want %q", got, want)
	}
	cells := blocksOf(st, parser.TableCell)
	var parts []ui.SelectedText
	for i, text := range []string{"1", "2", "3", "4"} {
		parts = append(parts, rvPart(rvElemOf(t, st, cells[i+2]), text, 0, 1))
	}
	if got, want := htmlOf(t, st, parts...), "<table>\n<tr><td>1</td><td>2</td></tr>\n<tr><td>3</td><td>4</td></tr>\n</table>\n"; got != want {
		t.Errorf("cells: %q, want %q", got, want)
	}
}

// Anchors name headings as GitHub does, also when they are encoded (276).
func TestEncodedAnchorNamesItsHeading(t *testing.T) {
	_, st := rvView(t, "# Intro\n\n## Über uns\n", nil)
	want := blocksOf(st, parser.Heading)[1]
	for _, name := range []string{"über-uns", "%C3%BCber-uns", "%c3%bcber-uns"} {
		if got := st.headingNamed(name); got != want {
			t.Errorf("%s names block %d, want %d", name, got, want)
		}
	}
}
