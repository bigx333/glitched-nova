package thread

import (
	"strings"
	"unicode"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
)

// composerMarkdownPalette holds the colors the composer uses to style the
// Markdown a user types. The raw characters stay visible and editable; they
// are only colored and bolded.
type composerMarkdownPalette struct {
	Marker   style.Color      // syntax characters: #, **, `, ```, [](), >
	Emphasis style.Color      // *italic* text, which can't be drawn italic
	Code     style.Color      // inline code and fenced blocks
	Link     style.Color      // link text and bare URLs
	LinkURL  style.Color      // the (url) part of [text](url)
	List     style.Color      // list markers and task boxes
	Chip     theme.ToneColors // a mention's chip
}

const composerMarkdownBold style.Weight = 700

func composerMarkdownPaletteFor(p theme.Palette) composerMarkdownPalette {
	return composerMarkdownPalette{
		Marker:   p.TextFaint,
		Emphasis: p.TextSecondary,
		Code:     p.WarningInk,
		Link:     p.AccentInk,
		LinkURL:  p.TextMuted,
		List:     p.AccentInk,
		Chip:     p.Tone(theme.ToneAccent),
	}
}

// Range layers, applied in this order so later layers win where they
// overlap (TextRanges is last-wins): syntax markers and code always keep
// their color inside emphasis, links and headings.
const (
	mdLayerBlock = iota
	mdLayerEmphasis
	mdLayerLink
	mdLayerTop
	mdLayers
)

type mdScanner struct {
	rs     []rune
	pal    composerMarkdownPalette
	layers [mdLayers][]ui.TextRange
	// match holds, for each [, ( and backtick run of the line being
	// scanned, where its matching ], ) or backtick run starts, or -1, so an
	// unclosed opener costs O(1).
	match []int
	// linkDepth counts the link texts being scanned; past
	// mdMaxLinkDepth a link's text is colored but not scanned.
	linkDepth int
}

const mdMaxLinkDepth = 8

func (s *mdScanner) add(layer, start, end int, color style.Color, weight style.Weight) {
	if end <= start {
		return
	}
	s.layers[layer] = append(s.layers[layer], ui.TextRange{Start: start, End: end, Color: color, Weight: weight})
}

func (s *mdScanner) marker(start, end int) { s.add(mdLayerTop, start, end, s.pal.Marker, 0) }

// composerMarkdownRanges returns the styling runs for the Markdown in text,
// with rune offsets as ui.TextRange expects. Inline constructs don't span
// lines, so an unclosed marker never styles past its own line; an unclosed
// fence runs to the end, as it renders.
func composerMarkdownRanges(text string, pal composerMarkdownPalette) []ui.TextRange {
	if text == "" {
		return nil
	}
	s := &mdScanner{rs: []rune(text), pal: pal}
	s.match = make([]int, len(s.rs))
	for i := range s.match {
		s.match[i] = -1
	}
	var fenceCh rune
	var fenceLen int
	for start := 0; start < len(s.rs); {
		end := start
		for end < len(s.rs) && s.rs[end] != '\n' {
			end++
		}
		if fenceLen > 0 {
			if ch, n, rest := s.fence(start, end); ch == fenceCh && n >= fenceLen && s.blank(rest, end) {
				s.marker(start, end)
				fenceLen = 0
			} else {
				s.add(mdLayerBlock, start, end, pal.Code, 0)
			}
		} else if ch, n, _ := s.fence(start, end); n > 0 {
			s.marker(start, end)
			fenceCh, fenceLen = ch, n
		} else {
			s.matchBrackets(start, end)
			s.line(start, end)
		}
		start = end + 1
	}
	var ranges []ui.TextRange
	for _, layer := range s.layers {
		ranges = append(ranges, layer...)
	}
	return ranges
}

// indent skips up to three leading spaces, as block markers allow.
func (s *mdScanner) indent(i, end int) int {
	for n := 0; n < 3 && i < end && s.rs[i] == ' '; n++ {
		i++
	}
	return i
}

func (s *mdScanner) blank(i, end int) bool {
	for ; i < end; i++ {
		if s.rs[i] != ' ' && s.rs[i] != '\t' {
			return false
		}
	}
	return true
}

// fence reports a ``` or ~~~ fence opening the line: its character, its
// length (0 when there is none) and where the run ends.
func (s *mdScanner) fence(start, end int) (rune, int, int) {
	i := s.indent(start, end)
	if i >= end || (s.rs[i] != '`' && s.rs[i] != '~') {
		return 0, 0, i
	}
	ch, j := s.rs[i], i
	for j < end && s.rs[j] == ch {
		j++
	}
	if j-i < 3 {
		return 0, 0, i
	}
	if ch == '`' {
		for k := j; k < end; k++ {
			if s.rs[k] == '`' {
				return 0, 0, i // a backtick info string is not a fence
			}
		}
	}
	return ch, j - i, j
}

func (s *mdScanner) line(start, end int) {
	i := s.indent(start, end)

	// Blockquote markers, possibly nested: "> > text".
	for i < end && s.rs[i] == '>' {
		s.add(mdLayerTop, i, i+1, s.pal.List, 0)
		i++
		if i < end && s.rs[i] == ' ' {
			i++
		}
		i = s.indent(i, end)
	}

	if s.thematicBreak(i, end) {
		s.marker(i, end)
		return
	}

	// Heading: 1-6 #s followed by a space or the end of the line.
	if i < end && s.rs[i] == '#' {
		j := i
		for j < end && s.rs[j] == '#' {
			j++
		}
		if j-i <= 6 && (j == end || s.rs[j] == ' ' || s.rs[j] == '\t') {
			s.add(mdLayerBlock, i, end, style.Color{}, composerMarkdownBold)
			s.marker(i, j)
			// A closing run of #s is markup too: "## Title ##".
			k := end
			for k > j && (s.rs[k-1] == ' ' || s.rs[k-1] == '\t') {
				k--
			}
			c := k
			for c > j && s.rs[c-1] == '#' {
				c--
			}
			if c < k && c > j && (s.rs[c-1] == ' ' || s.rs[c-1] == '\t') {
				s.marker(c, k)
				end = c
			}
			s.inline(j, end)
			return
		}
	}

	// List marker: -, *, + or 1. / 1) followed by a space, then a task box.
	if m := s.listMarker(i, end); m > i {
		s.add(mdLayerTop, i, m, s.pal.List, 0)
		i = m + 1
		if i+2 < end && s.rs[i] == '[' && s.rs[i+2] == ']' &&
			(s.rs[i+1] == ' ' || s.rs[i+1] == 'x' || s.rs[i+1] == 'X') &&
			(i+3 == end || s.rs[i+3] == ' ') {
			s.add(mdLayerTop, i, i+3, s.pal.List, 0)
			i += 3
		}
	}
	s.inline(i, end)
}

// listMarker returns where a list marker at i ends, or i when there is none.
func (s *mdScanner) listMarker(i, end int) int {
	if i >= end {
		return i
	}
	followed := func(j int) bool { return j < end && (s.rs[j] == ' ' || s.rs[j] == '\t') }
	switch r := s.rs[i]; {
	case r == '-' || r == '*' || r == '+':
		if followed(i + 1) {
			return i + 1
		}
	case r >= '0' && r <= '9':
		j := i
		for j < end && j-i < 9 && s.rs[j] >= '0' && s.rs[j] <= '9' {
			j++
		}
		if j < end && (s.rs[j] == '.' || s.rs[j] == ')') && followed(j+1) {
			return j + 1
		}
	}
	return i
}

func (s *mdScanner) thematicBreak(i, end int) bool {
	if i >= end || (s.rs[i] != '-' && s.rs[i] != '*' && s.rs[i] != '_') {
		return false
	}
	ch, n := s.rs[i], 0
	for ; i < end; i++ {
		switch s.rs[i] {
		case ch:
			n++
		case ' ', '\t':
		default:
			return false
		}
	}
	return n >= 3
}

// delim is a run of * or _ that may open or close emphasis; pos and n
// track what is left of it as matches use its characters up.
type delim struct {
	pos, n, orig int
	ch           rune
	open, close  bool
}

func isMDPunct(r rune) bool { return unicode.IsPunct(r) || unicode.IsSymbol(r) }

// inline styles code spans, links, URLs and emphasis in rs[start:end].
func (s *mdScanner) inline(start, end int) {
	var stack []delim
	var bottoms openersBottom
	at := func(i int) rune {
		if i < start || i >= end {
			return ' '
		}
		return s.rs[i]
	}
	for i := start; i < end; {
		r := s.rs[i]
		switch {
		case r == '\\' && i+1 < end && s.rs[i+1] < unicode.MaxASCII && isMDPunct(s.rs[i+1]):
			i += 2
			continue
		case r == '`':
			j := i
			for j < end && s.rs[j] == '`' {
				j++
			}
			n := j - i
			if c := s.match[i]; c > i && c+n <= end {
				s.marker(i, j)
				s.add(mdLayerTop, j, c, s.pal.Code, 0)
				s.marker(c, c+n)
				i = c + n
			} else {
				i = j
			}
			continue
		case r == '[' || (r == '!' && at(i+1) == '['):
			if next, ok := s.link(i, end); ok {
				i = next
				continue
			}
		case r == '<':
			if j := s.urlEnd(i+1, end); j > i+1 && at(j) == '>' {
				s.marker(i, i+1)
				s.add(mdLayerTop, i+1, j, s.pal.Link, 0)
				s.marker(j, j+1)
				i = j + 1
				continue
			}
		case r == 'h' && !unicode.IsLetter(at(i-1)) && !unicode.IsDigit(at(i-1)):
			if j := s.urlEnd(i, end); j > i {
				s.add(mdLayerTop, i, j, s.pal.Link, 0)
				i = j
				continue
			}
		case r == '*' || r == '_':
			j := i
			for j < end && s.rs[j] == r {
				j++
			}
			before, after := at(i-1), at(j)
			left := !unicode.IsSpace(after) && (!isMDPunct(after) || unicode.IsSpace(before) || isMDPunct(before))
			right := !unicode.IsSpace(before) && (!isMDPunct(before) || unicode.IsSpace(after) || isMDPunct(after))
			d := delim{pos: i, n: j - i, orig: j - i, ch: r, open: left, close: right}
			if r == '_' {
				d.open = left && (!right || isMDPunct(before))
				d.close = right && (!left || isMDPunct(after))
			}
			stack = s.emphasis(stack, &bottoms, d)
			i = j
			continue
		}
		i++
	}
}

// openersBottom records, per kind of closer, the stack depth below which a
// search for its opener already failed, as CommonMark's openers_bottom does,
// so runs of unmatchable closers don't rescan the stack each time.
type openersBottom [2][2][3]int

func (b *openersBottom) at(d delim) *int {
	ch, open := 0, 0
	if d.ch == '_' {
		ch = 1
	}
	if d.open {
		open = 1
	}
	return &b[ch][open][d.orig%3]
}

// truncate keeps the bottoms within a stack cut to n entries, so openers
// pushed after the cut are searched again.
func (b *openersBottom) truncate(n int) {
	for i := range b {
		for j := range b[i] {
			for k := range b[i][j] {
				b[i][j][k] = min(b[i][j][k], n)
			}
		}
	}
}

// emphasis matches closer d against the openers on the stack, CommonMark's
// way, styling each match, and returns the stack with d pushed if it can
// still open.
func (s *mdScanner) emphasis(stack []delim, bottoms *openersBottom, d delim) []delim {
	if d.close {
		bottom := bottoms.at(d)
		for d.n > 0 {
			k := len(stack) - 1
			for ; k >= *bottom; k-- {
				o := stack[k]
				if o.ch != d.ch || !o.open {
					continue
				}
				// The rule of 3: a run that can both open and close only
				// pairs with one whose length doesn't sum to a multiple of 3.
				if (o.close || d.open) && (o.orig+d.orig)%3 == 0 && (o.orig%3 != 0 || d.orig%3 != 0) {
					continue
				}
				break
			}
			if k < *bottom {
				*bottom = len(stack)
				break
			}
			o := &stack[k]
			use := 1
			if o.n >= 2 && d.n >= 2 {
				use = 2
			}
			inner, innerEnd := o.pos+o.n, d.pos
			s.marker(inner-use, inner)
			s.marker(innerEnd, innerEnd+use)
			if use == 2 {
				s.add(mdLayerEmphasis, inner, innerEnd, style.Color{}, composerMarkdownBold)
			} else {
				s.add(mdLayerEmphasis, inner, innerEnd, s.pal.Emphasis, 0)
			}
			o.n -= use
			d.pos += use
			d.n -= use
			stack = stack[:k+1]
			if o.n == 0 {
				stack = stack[:k]
			}
			bottoms.truncate(len(stack))
		}
	}
	if d.n > 0 && d.open {
		stack = append(stack, d)
	}
	return stack
}

// matchBrackets fills s.match for the [ and ( of rs[start:end], skipping
// backslash-escaped characters, and for each backtick run with the next run
// of the same length, which closes it as a code span. Entries default to -1.
func (s *mdScanner) matchBrackets(start, end int) {
	next := map[int]int{} // run length -> start of the nearest run to the right
	for j := end - 1; j >= start; {
		if s.rs[j] != '`' {
			j--
			continue
		}
		i := j
		for i > start && s.rs[i-1] == '`' {
			i--
		}
		n := j - i + 1
		if c, ok := next[n]; ok {
			s.match[i] = c
		}
		// After a backslash, inline may escape the first backtick and open
		// a code span with the rest of the run.
		if n > 1 && i > start && s.rs[i-1] == '\\' {
			if c, ok := next[n-1]; ok {
				s.match[i+1] = c
			}
		}
		next[n] = i
		j = i - 1
	}

	var brackets, parens []int
	for j := start; j < end; j++ {
		switch s.rs[j] {
		case '\\':
			j++
		case '[':
			s.match[j] = -1
			brackets = append(brackets, j)
		case ']':
			if n := len(brackets); n > 0 {
				s.match[brackets[n-1]] = j
				brackets = brackets[:n-1]
			}
		case '(':
			s.match[j] = -1
			parens = append(parens, j)
		case ')':
			if n := len(parens); n > 0 {
				s.match[parens[n-1]] = j
				parens = parens[:n-1]
			}
		}
	}
}

// link styles [text](url) or ![alt](src) at i and returns where it ends.
func (s *mdScanner) link(i, end int) (int, bool) {
	open := i
	if s.rs[i] == '!' {
		open++
	}
	closeBracket := s.match[open]
	if closeBracket < 0 || closeBracket+1 >= end || s.rs[closeBracket+1] != '(' {
		return 0, false
	}
	closeParen := s.match[closeBracket+1]
	if closeParen < 0 || closeParen >= end {
		return 0, false
	}
	s.marker(i, open+1)
	s.add(mdLayerLink, open+1, closeBracket, s.pal.Link, 0)
	if s.linkDepth < mdMaxLinkDepth {
		s.linkDepth++
		s.inline(open+1, closeBracket)
		s.linkDepth--
	}
	s.marker(closeBracket, closeBracket+2)
	s.add(mdLayerTop, closeBracket+2, closeParen, s.pal.LinkURL, 0)
	s.marker(closeParen, closeParen+1)
	return closeParen + 1, true
}

// urlEnd returns where an http(s) URL starting at i ends, or i when there
// is none. Trailing sentence punctuation and unbalanced ) are left out.
func (s *mdScanner) urlEnd(i, end int) int {
	j := i
	switch {
	case s.hasPrefix(i, end, "https://"):
		j += len("https://")
	case s.hasPrefix(i, end, "http://"):
		j += len("http://")
	default:
		return i
	}
	host := j
	for j < end && !unicode.IsSpace(s.rs[j]) && s.rs[j] != '<' && s.rs[j] != '>' && s.rs[j] != '`' {
		j++
	}
	opens, closes := s.count(host, j, '('), s.count(host, j, ')')
	for j > host {
		r := s.rs[j-1]
		if strings.ContainsRune(".,:;!?'\"*_", r) {
			j--
			continue
		}
		if r == ')' && opens < closes {
			closes--
			j--
			continue
		}
		break
	}
	if j == host {
		return i
	}
	return j
}

func (s *mdScanner) hasPrefix(i, end int, prefix string) bool {
	for _, r := range prefix {
		if i >= end || s.rs[i] != r {
			return false
		}
		i++
	}
	return true
}

func (s *mdScanner) count(from, to int, r rune) int {
	n := 0
	for i := from; i < to; i++ {
		if s.rs[i] == r {
			n++
		}
	}
	return n
}

// composerMarkdownCache keeps the last draft's ranges so a frame that
// doesn't change the text doesn't scan it again.
type composerMarkdownCache struct {
	text   string
	pal    composerMarkdownPalette
	ranges []ui.TextRange
	valid  bool
	chips  *MentionChips
	// chipsRev is that of chips as last looked at.
	chipsRev int
	// gen counts the scans, as the editor's SpansVersion.
	gen int
}

func (m *composerMarkdownCache) rangesFor(text string, pal composerMarkdownPalette) []ui.TextRange {
	if !m.valid || m.text != text || m.pal != pal || m.chips != nil && m.chips.rev != m.chipsRev {
		m.text, m.pal, m.valid = text, pal, true
		m.ranges = composerMarkdownRanges(text, pal)
		if m.chips != nil {
			m.chipsRev = m.chips.rev
			for _, r := range m.chips.Ranges(text) {
				m.ranges = append(m.ranges, ui.TextRange{Start: r[0], End: r[1], Color: pal.Chip.Ink, Weight: 400, Background: pal.Chip.Soft})
			}
		}
		m.gen++
	}
	return m.ranges
}
