package blockedit

import (
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/richtext"
)

const codeIndent = "  "

// key takes the keys T3 Code's composer gives code blocks, each edit a
// step of undo:
//   - Shift+Enter ending a line that is an opening fence makes it an
//     empty code block, closed, with the caret inside (plain Enter there
//     is the app's, which sends);
//   - Enter and Shift+Enter in code never send: on a typed closing fence,
//     or after two blank lines at the end, they leave the block, else they
//     break the line keeping its indent;
//   - Tab and Shift+Tab in code indent and outdent;
//   - Backspace at the start of a block unwraps it into text, and at the
//     start of another of its lines joins it to the line above;
//   - Down at the end of the last block, the draft's last, adds a line of
//     text after it, and Up on the first line of a block that starts the
//     draft one before it.
func (d *Doc) key(key ui.Key, mods ui.Modifiers) bool {
	a, c := d.rt.Selection()
	start, end := min(a, c), max(a, c)
	ps := paragraphs(d.rt.Text())
	b, inCode := d.CodeBlockAt(start)
	inCode = inCode && end <= b.End
	switch {
	case key == ui.KeyEnter && (mods == 0 || mods == ui.Shift) && inCode:
		return d.enterInCode(ps, b, start, end)
	case key == ui.KeyEnter && mods == ui.Shift:
		return d.openFence(ps, start, end)
	case key == ui.KeyTab && (mods == 0 || mods == ui.Shift) && (inCode || start != end && d.touchesCode(start, end)):
		// A selection is never replaced by a tab: across blocks, its code
		// lines indent and its prose stays. Prose alone lets Tab move the
		// focus.
		d.indent(ps, start, end, mods == ui.Shift)
		return true
	case key == ui.KeyBackspace && mods == 0 && start == end:
		return d.backspace(ps, start)
	case key == ui.KeyUp && mods == 0 && start == end && inCode && b.First == 0 && paraIndex(ps, start) == 0 && d.onFirstRow():
		d.rt.Edit(func(e *richtext.Edit) {
			e.ReplaceString(0, 0, "\n", richtext.Attributes{})
			e.FormatParagraphs(0, 0, func(p *richtext.ParagraphStyle) { *p = richtext.ParagraphStyle{ID: d.newID()} })
			e.Select(0, 0)
		})
		return true
	case key == ui.KeyDown && mods == 0 && start == end && inCode:
		blocks := d.Blocks()
		if start == b.End && blocks[len(blocks)-1].ID == b.ID {
			d.rt.Edit(func(e *richtext.Edit) {
				e.ReplaceString(b.End, b.End, "\n", richtext.Attributes{})
				e.FormatParagraphs(b.End+1, b.End+1, func(p *richtext.ParagraphStyle) { p.CodeBlock = false })
				e.Select(b.End+1, b.End+1)
			})
			return true
		}
	}
	return false
}

// touchesCode reports whether the selection from start to end holds a
// code line, as indent finds them: one it ends at the start of is not.
func (d *Doc) touchesCode(start, end int) bool {
	for _, b := range d.Blocks() {
		if b.Code && b.Start < end && start <= b.End {
			return true
		}
	}
	return false
}

// onFirstRow reports whether the caret is on the draft's first row of
// text, not a row its first line wraps to, as the editor last laid it out.
func (d *Doc) onFirstRow() bool {
	r, ok := d.rt.CaretRect()
	boxes := d.rt.VisibleParagraphs()
	if !ok || len(boxes) == 0 || boxes[0].Index != 0 {
		return true
	}
	return r.Y < boxes[0].Top+r.H/2
}

func (d *Doc) openFence(ps []para, start, end int) bool {
	k := paraIndex(ps, start)
	p := ps[k]
	if start != end || start != p.end || p.style.CodeBlock || p.style.Quote {
		return false
	}
	fence, lang, ok := parseOpeningFence(p.text)
	if !ok {
		return false
	}
	nb := d.newBlock(fence, lang)
	d.rt.Edit(func(e *richtext.Edit) {
		e.ReplaceString(p.start, p.end, "", richtext.Attributes{})
		e.FormatParagraphs(p.start, p.start, func(s *richtext.ParagraphStyle) {
			*s = richtext.ParagraphStyle{CodeBlock: true, ID: d.newID()}
			d.blockOf[s.ID] = nb
		})
		e.Select(p.start, p.start)
	})
	return true
}

func (d *Doc) enterInCode(ps []para, b Block, start, end int) bool {
	k := paraIndex(ps, start)
	p := ps[k]
	switch {
	case start == end && start == p.end && isClosingFence(p.text, b.Fence):
		// A typed closing fence ends the block there: its line becomes
		// the line of text the caret goes to, the code after it text.
		d.rt.Edit(func(e *richtext.Edit) {
			e.ReplaceString(p.start, p.end, "", richtext.Attributes{})
			if k == b.First {
				// Code above it is none: the block keeps an empty line,
				// with its language.
				e.ReplaceString(p.start, p.start, "\n", richtext.Attributes{})
				d.adopt(e, p.start, p.start, b.ID)
				p.start++
			}
			n := e.Text().Len()
			formatParagraphs(e, p.start, min(n, p.start+(b.End-p.end)), func(s *richtext.ParagraphStyle) { s.CodeBlock = false })
			e.Select(p.start, p.start)
		})
		return true
	case start == end && start == b.End && b.Last-b.First >= 2 && blank(ps[b.Last].text) && blank(ps[b.Last-1].text):
		// Two blank lines end the block: they go, and a line of text
		// follows it.
		at := ps[b.Last-1].start - 1
		d.rt.Edit(func(e *richtext.Edit) {
			e.ReplaceString(at, b.End, "\n", richtext.Attributes{})
			e.FormatParagraphs(at+1, at+1, func(s *richtext.ParagraphStyle) { s.CodeBlock = false })
			e.Select(at+1, at+1)
		})
		return true
	}
	line := []rune(p.text)[:start-p.start]
	indent := string(line[:len(line)-len([]rune(strings.TrimLeft(string(line), " \t")))])
	ins := "\n" + indent
	d.rt.Edit(func(e *richtext.Edit) {
		e.ReplaceString(start, end, ins, e.Text().AttributesAt(start))
		n := start + len([]rune(ins))
		// Both lines are the block's, even at the start of a block right
		// under another.
		d.adopt(e, start, start+1, b.ID)
		e.Select(n, n)
	})
	return true
}

func blank(s string) bool { return strings.TrimLeft(s, " \t\r") == "" }

// indent indents (or outdents) the code lines the selection touches, or
// puts an indent at a caret.
func (d *Doc) indent(ps []para, start, end int, out bool) {
	if start == end && !out {
		d.rt.Edit(func(e *richtext.Edit) {
			e.ReplaceString(start, start, codeIndent, e.Text().AttributesAt(start))
			e.Select(start+len(codeIndent), start+len(codeIndent))
		})
		return
	}
	ka, kz := paraIndex(ps, start), paraIndex(ps, max(start, end-1))
	if end > start && end == ps[kz].start && kz > ka {
		kz-- // a selection ending at a line's start leaves that line
	}
	a, c := d.rt.Selection()
	d.rt.Edit(func(e *richtext.Edit) {
		for k := kz; k >= ka; k-- {
			p := ps[k]
			var n int
			switch {
			case !p.style.CodeBlock:
			case out && strings.HasPrefix(p.text, codeIndent):
				n = -len(codeIndent)
			case out && (strings.HasPrefix(p.text, " ") || strings.HasPrefix(p.text, "\t")):
				n = -1
			case !out && !blank(p.text):
				n = len(codeIndent)
			}
			if n > 0 {
				e.ReplaceString(p.start, p.start, codeIndent, e.Text().AttributesAt(p.start))
			} else if n < 0 {
				e.ReplaceString(p.start, p.start-n, "", richtext.Attributes{})
			}
			shift := func(i int) int {
				if i < p.start {
					return i
				}
				return max(p.start, i+n)
			}
			a, c = shift(a), shift(c)
		}
		e.Select(a, c)
	})
}

// backspace is Backspace at a caret at a code line's start.
func (d *Doc) backspace(ps []para, at int) bool {
	b, ok := d.CodeBlockAt(at)
	if !ok {
		return false
	}
	k := paraIndex(ps, at)
	if at != ps[k].start {
		return false
	}
	if k == b.First {
		d.rt.Edit(func(e *richtext.Edit) {
			formatParagraphs(e, b.Start, b.End, func(s *richtext.ParagraphStyle) { s.CodeBlock = false })
			e.Select(at, at)
		})
		return true
	}
	d.rt.Edit(func(e *richtext.Edit) {
		e.ReplaceString(at-1, at, "", richtext.Attributes{})
		e.Select(at-1, at-1)
	})
	return true
}
