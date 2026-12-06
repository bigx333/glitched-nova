package thread

import (
	"strings"
	"unicode/utf8"
)

// runeSpan is runes Start up to End of a text.
type runeSpan struct{ Start, End int }

// on reports whether a caret at i is in the span or at one of its ends.
func (s runeSpan) on(i int) bool { return s.End > s.Start && s.Start <= i && i <= s.End }

// composerCodeBlock is a fenced code block of the draft, which the
// composer shows as a card: its opening line is the card's header, its
// closing line the card's bottom edge. Lines are counted from 0, offsets
// are in runes.
type composerCodeBlock struct {
	// OpenLine is the line of the opening fence, CloseLine that of the
	// closing one, or -1 for a block that runs to the end of the draft,
	// and LastLine the last line of the block.
	OpenLine, CloseLine, LastLine int
	// Open is the opening line, Info its info string after the fence run,
	// Body the code between the fences, and Close the closing line.
	Open, Info, Body, Close runeSpan
	// Fence is the opening line's indent and fence run, as "```", which
	// closes the block; Lang is the first word of the info string.
	Fence, Lang string
}

// bodyLines reports the first and last line of the code, first > last
// for a block with none.
func (b composerCodeBlock) bodyLines() (int, int) {
	last := b.LastLine
	if b.CloseLine >= 0 {
		last = b.CloseLine - 1
	}
	return b.OpenLine + 1, last
}

func (b composerCodeBlock) containsLine(l int) bool { return l >= b.OpenLine && l <= b.LastLine }

func (b composerCodeBlock) inBody(l int) bool {
	first, last := b.bodyLines()
	return l >= first && l <= last
}

// composerCodeBlocks finds the fenced blocks of text by the rules the
// live-Markdown scanner colors them by: a fence of three or more backticks
// or tildes, closed by a run of the same character as long or longer.
func composerCodeBlocks(text string) []composerCodeBlock {
	if !strings.Contains(text, "```") && !strings.Contains(text, "~~~") {
		return nil
	}
	s := &mdScanner{rs: []rune(text)}
	var blocks []composerCodeBlock
	var cur *composerCodeBlock
	var fenceCh rune
	var fenceLen int
	line := 0
	for start := 0; start <= len(s.rs); line++ {
		end := start
		for end < len(s.rs) && s.rs[end] != '\n' {
			end++
		}
		if cur != nil {
			if ch, n, rest := s.fence(start, end); ch == fenceCh && n >= fenceLen && s.blank(rest, end) {
				cur.CloseLine, cur.LastLine = line, line
				cur.Close = runeSpan{start, end}
				cur.Body.End = max(cur.Body.Start, start-1)
				blocks = append(blocks, *cur)
				cur = nil
			} else {
				cur.LastLine = line
				cur.Body.End = end
			}
		} else if ch, n, runEnd := s.fence(start, end); n > 0 {
			info := string(s.rs[runEnd:end])
			cur = &composerCodeBlock{
				OpenLine: line, CloseLine: -1, LastLine: line,
				Open:  runeSpan{start, end},
				Info:  runeSpan{runEnd, end},
				Body:  runeSpan{min(end+1, len(s.rs)), min(end+1, len(s.rs))},
				Fence: string(s.rs[start:runEnd]),
				Lang:  composerInfoLanguage(info),
			}
			fenceCh, fenceLen = ch, n
		}
		start = end + 1
	}
	if cur != nil {
		blocks = append(blocks, *cur)
	}
	return blocks
}

// composerInfoLanguage is the language an info string names: its first
// word.
func composerInfoLanguage(info string) string {
	if f := strings.Fields(info); len(f) > 0 {
		return f[0]
	}
	return ""
}

// composerInfoWithLanguage puts lang in place of the first word of info.
// Plain text ("") clears it, unless metadata after it would then be read
// as the language, where it writes "text".
func composerInfoWithLanguage(info, lang string) string {
	trimmed := strings.TrimLeft(info, " \t")
	leading := info[:len(info)-len(trimmed)]
	rest := trimmed[len(composerInfoLanguage(trimmed)):]
	if lang != "" {
		return leading + lang + rest
	}
	if strings.TrimSpace(rest) != "" {
		return leading + "text" + rest
	}
	return ""
}

// composerEdit replaces runes Start up to End of a text with Text, then
// selects SelStart up to SelEnd of the result.
type composerEdit struct {
	Start, End       int
	Text             string
	SelStart, SelEnd int
}

// composerSetCodeLanguage rewrites the info string of block b, and nothing
// else, to name lang.
func composerSetCodeLanguage(text string, b composerCodeBlock, lang string) composerEdit {
	rs := []rune(text)
	info := string(rs[b.Info.Start:b.Info.End])
	repl := composerInfoWithLanguage(info, lang)
	caret := b.Info.Start + utf8.RuneCountInString(repl)
	return composerEdit{Start: b.Info.Start, End: b.Info.End, Text: repl, SelStart: caret, SelEnd: caret}
}

// lineOf returns the line rune offset i is on.
func lineOf(rs []rune, i int) int {
	n := 0
	for _, r := range rs[:min(max(i, 0), len(rs))] {
		if r == '\n' {
			n++
		}
	}
	return n
}

func lineStart(rs []rune, i int) int {
	for i > 0 && rs[i-1] != '\n' {
		i--
	}
	return i
}

func lineEnd(rs []rune, i int) int {
	for i < len(rs) && rs[i] != '\n' {
		i++
	}
	return i
}

func blankLine(rs []rune, start, end int) bool {
	for _, r := range rs[start:end] {
		if r != ' ' && r != '\t' {
			return false
		}
	}
	return true
}

// composerCodeBlockAt returns the block whose code holds the selection
// from start to end, both of its ends on the block's code lines.
func composerCodeBlockAt(blocks []composerCodeBlock, rs []rune, start, end int) (composerCodeBlock, bool) {
	ls, le := lineOf(rs, start), lineOf(rs, end)
	for _, b := range blocks {
		if b.inBody(ls) && b.inBody(le) {
			return b, true
		}
	}
	return composerCodeBlock{}, false
}

// composerCodeEnter is Enter in a code block of the draft, with the
// selection from start to end, as T3 Code's composer takes it:
//   - at the end of an opening fence, it opens the block, closing an
//     unclosed one so the text after stays prose;
//   - at the end of a closing fence, it exits the block to a new line;
//   - at the end of the code, after two blank lines, it drops them and
//     exits the block, closing it if it was unclosed;
//   - otherwise it breaks the line, keeping its indent.
//
// It reports false for Enter outside code blocks, which sends as usual.
func composerCodeEnter(text string, start, end int) (composerEdit, bool) {
	blocks := composerCodeBlocks(text)
	if len(blocks) == 0 {
		return composerEdit{}, false
	}
	rs := []rune(text)
	if start == end {
		l := lineOf(rs, start)
		for _, b := range blocks {
			switch {
			case l == b.OpenLine && start == b.Open.End:
				if b.CloseLine < 0 {
					ins := "\n\n" + b.Fence
					return composerEdit{Start: start, End: start, Text: ins, SelStart: start + 1, SelEnd: start + 1}, true
				}
				return composerEdit{Start: start, End: start, Text: "\n", SelStart: start + 1, SelEnd: start + 1}, true
			case l == b.CloseLine && start == b.Close.End:
				return composerEdit{Start: start, End: start, Text: "\n", SelStart: start + 1, SelEnd: start + 1}, true
			}
		}
	}
	b, ok := composerCodeBlockAt(blocks, rs, start, end)
	if !ok {
		return composerEdit{}, false
	}
	if e, ok := exitCodeBlockOnBlankLines(rs, b, start, end); ok {
		return e, true
	}
	ls := lineStart(rs, start)
	indent := ls
	for indent < start && (rs[indent] == ' ' || rs[indent] == '\t') {
		indent++
	}
	ins := "\n" + string(rs[ls:indent])
	caret := start + utf8.RuneCountInString(ins)
	return composerEdit{Start: start, End: end, Text: ins, SelStart: caret, SelEnd: caret}, true
}

// exitCodeBlockOnBlankLines leaves block b when the caret ends its code
// and its last two lines are blank: it drops them and puts the caret on a
// new line after the closing fence, which it writes for an unclosed block.
func exitCodeBlockOnBlankLines(rs []rune, b composerCodeBlock, start, end int) (composerEdit, bool) {
	first, last := b.bodyLines()
	if start != end || start != b.Body.End || last-first < 2 {
		return composerEdit{}, false
	}
	lastStart := lineStart(rs, b.Body.End)
	prevStart := lineStart(rs, lastStart-1)
	if !blankLine(rs, lastStart, b.Body.End) || !blankLine(rs, prevStart, lastStart-1) {
		return composerEdit{}, false
	}
	cut := prevStart - 1 // the newline ending the last line of code
	if b.CloseLine < 0 {
		ins := "\n" + b.Fence + "\n"
		caret := cut + utf8.RuneCountInString(ins)
		return composerEdit{Start: cut, End: len(rs), Text: ins, SelStart: caret, SelEnd: caret}, true
	}
	closing := string(rs[b.Close.Start:b.Close.End])
	ins := "\n" + closing + "\n"
	caret := cut + utf8.RuneCountInString(ins)
	return composerEdit{Start: cut, End: b.Close.End, Text: ins, SelStart: caret, SelEnd: caret}, true
}

const composerCodeIndent = "  "

// composerCodeTab is Tab (or Shift+Tab, out) in a code block of the draft,
// as T3 Code's composer takes it: Tab at a caret inserts two spaces; with
// a selection, or Shift, it indents or outdents the lines selected. It
// reports false outside code blocks.
func composerCodeTab(text string, start, end int, out bool) (composerEdit, bool) {
	rs := []rune(text)
	if _, ok := composerCodeBlockAt(composerCodeBlocks(text), rs, start, end); !ok {
		return composerEdit{}, false
	}
	if start == end && !out {
		caret := start + len(composerCodeIndent)
		return composerEdit{Start: start, End: end, Text: composerCodeIndent, SelStart: caret, SelEnd: caret}, true
	}
	from := lineStart(rs, start)
	to := lineEnd(rs, max(start, end-1))
	selStart, selEnd := start, end
	var b strings.Builder
	for ls := from; ls <= to; {
		le := lineEnd(rs, ls)
		line := string(rs[ls:le])
		var next string
		switch {
		case !out && strings.TrimRight(line, "\r") != "":
			next = composerCodeIndent + line
			if start >= ls {
				selStart += len(composerCodeIndent)
			}
			if end >= ls {
				selEnd += len(composerCodeIndent)
			}
		case out:
			next = composerOutdent(line)
			if n := len(line) - len(next); n > 0 {
				selStart -= min(n, max(0, start-ls))
				selEnd -= min(n, max(0, end-ls))
			}
		default:
			next = line
		}
		b.WriteString(next)
		if le < to {
			b.WriteByte('\n')
		}
		ls = le + 1
	}
	return composerEdit{Start: from, End: to, Text: b.String(), SelStart: selStart, SelEnd: selEnd}, true
}

func composerOutdent(line string) string {
	switch {
	case strings.HasPrefix(line, composerCodeIndent):
		return line[len(composerCodeIndent):]
	case strings.HasPrefix(line, "\t"), strings.HasPrefix(line, " "):
		return line[1:]
	}
	return line
}
