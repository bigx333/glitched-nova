// Package blockedit is a draft of prose and fenced code blocks, edited in
// one MyGo rich text editor as T3 Code's composer edits its ProseMirror
// document: a code block is a run of code paragraphs, its language kept
// by the paragraphs' IDs, and the draft reads and writes as Markdown.
package blockedit

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/richtext"
)

// Block is a stretch of the draft: prose paragraphs, or one code block.
type Block struct {
	Code bool
	// Fence and Lang are a code block's fence ("```") and info string.
	Fence, Lang string
	// ID names a code block across edits.
	ID string
	// First and Last are its paragraphs; Start and End the runes from the
	// start of the first to the end of the last, before its newline.
	First, Last int
	Start, End  int

	blank bool
}

type codeInfo struct {
	fence, lang string
	// blank is a block restored with one blank line, which it writes
	// while it is one empty line.
	blank bool
}

// Doc is a draft: a rich text document of prose, quote and code
// paragraphs, and the languages of its code blocks.
type Doc struct {
	rt      *richtext.Document
	seq     int
	blockOf map[string]string   // paragraph ID → code block ID
	info    map[string]codeInfo // code block ID → fence and language

	version uint64
	blocks  []Block

	// The Markdown of the version serialized, and where each paragraph
	// starts in it.
	serialized uint64
	markdown   string
	starts     []int

	// cleared is where the selection starts while it holds a whole code
	// block from its start, -1 else: the edit the editor makes of it next
	// leaves prose there (unwrapCleared).
	cleared int
	// closerScans counts the lines parse read looking for a closing fence.
	closerScans int
	// composing says an input method composes in the editor (noteSpans).
	composing *ui.Signal[bool]
}

// New returns a draft of markdown, as Restore reads it.
func New(markdown string) *Doc {
	d := &Doc{blockOf: map[string]string{}, info: map[string]codeInfo{}, cleared: -1}
	d.composing = ui.NewSignal(false)
	d.rt = richtext.NewDocument(d.textOf(markdown))
	d.rt.IdentifyParagraphs(d.newID)
	return d
}

// Document is the rich text document the editor edits.
func (d *Doc) Document() *richtext.Document { return d.rt }

func (d *Doc) newID() string {
	d.seq++
	return "p" + strconv.Itoa(d.seq)
}

// replace replaces the runes from start to end with t, whose paragraphs'
// code blocks are blocks, as a step of undo, putting the caret at caret.
// The paragraphs take IDs as the edit gives them, which then name their
// blocks: undo and redo bring the IDs back with the text.
func (d *Doc) replace(start, end int, t richtext.Text, blocks []string, caret int) {
	d.rt.Edit(func(e *richtext.Edit) {
		e.Replace(start, end, t)
		// Each paragraph put there takes t's style and an ID of its own,
		// of its block: an ID already used keeps its block, which undo
		// brings back. (A paragraph would keep the style and ID of the one
		// its first rune came from.)
		at, i := start, 0
		for _, p := range t.Paragraphs() {
			block := blocks[i]
			e.FormatParagraphs(at, at, func(s *richtext.ParagraphStyle) {
				*s = p.Style
				s.ID = d.newID()
				if block != "" {
					d.blockOf[s.ID] = block
				}
			})
			for _, r := range p.Runs {
				at += utf8.RuneCountInString(r.Text)
			}
			at, i = at+1, i+1
		}
		e.Select(caret, caret)
	})
}

// formatParagraphs formats the paragraphs from the one holding rune start
// to the one holding rune end, each by itself: richtext's range leaves out
// an empty last paragraph.
func formatParagraphs(e *richtext.Edit, start, end int, fn func(*richtext.ParagraphStyle)) {
	t := e.Text()
	for at := start; ; {
		e.FormatParagraphs(at, at, fn)
		_, pe := t.ParagraphRange(at)
		if pe >= end || pe >= t.Len() {
			return
		}
		at = pe + 1
	}
}

// adopt gives the paragraphs from rune start to end new IDs of block: the
// lines an edit made in a block are its, whatever block is next to them.
func (d *Doc) adopt(e *richtext.Edit, start, end int, block string) {
	formatParagraphs(e, start, end, func(s *richtext.ParagraphStyle) {
		s.CodeBlock = true
		s.ID = d.newID()
		d.blockOf[s.ID] = block
	})
}

func (d *Doc) newBlock(fence, lang string) string {
	d.seq++
	b := "b" + strconv.Itoa(d.seq)
	d.info[b] = codeInfo{fence: fence, lang: lang}
	return b
}

// Reset replaces the draft with markdown as no step of undo, the history
// gone, as after a send or for a draft restored. The caret goes to the end.
func (d *Doc) Reset(markdown string) {
	d.rt.SetText(d.textOf(markdown))
}

// SetMarkdown replaces the draft with markdown, as a step of undo.
func (d *Doc) SetMarkdown(markdown string) {
	t, blocks := d.parse(markdown)
	d.replace(0, d.rt.Text().Len(), t, blocks, t.Len())
}

var (
	openingFence = regexp.MustCompile("^(`{3,}|~{3,})([^\n]*)$")
	closingFence = regexp.MustCompile("^(`{3,}|~{3,})[ \t]*\r?$")
)

func parseOpeningFence(line string) (fence, lang string, ok bool) {
	m := openingFence.FindStringSubmatch(line)
	if m == nil || m[1][0] == '`' && strings.Contains(m[2], "`") {
		return "", "", false
	}
	return m[1], strings.TrimSpace(m[2]), true
}

func isClosingFence(line, fence string) bool {
	// Up to three spaces may indent it, as CommonMark's.
	if l := strings.TrimLeft(line, " "); len(line)-len(l) <= 3 {
		line = l
	}
	m := closingFence.FindStringSubmatch(line)
	return m != nil && m[1][0] == fence[0] && len(m[1]) >= len(fence)
}

// parse reads markdown as T3 Code restores a draft, but for a fence no
// fence closes, which stays text, as a fence typed does: each line a
// paragraph, "> " lines quotations, and fenced blocks code. It returns the
// text and the code block of each of its paragraphs, "" for prose.
func (d *Doc) parse(markdown string) (richtext.Text, []string) {
	lines := strings.Split(strings.ReplaceAll(markdown, "\r\n", "\n"), "\n")
	var paras []richtext.Paragraph
	var blocks []string
	quoted := false // the last line was a quote's
	// unclosed is, by fence character, the shortest fence found to have
	// no closing fence after it.
	unclosed := map[byte]int{}
	prose := func(line string) {
		st := richtext.ParagraphStyle{}
		line, depth := quoteOf(line)
		if depth > 0 {
			st.Quote, st.QuoteDepth = true, depth
		}
		quoted = depth > 0
		paras = append(paras, richtext.Paragraph{Style: st, Runs: []richtext.Run{{Text: line}}})
		blocks = append(blocks, "")
	}
	// fenceAt reads line j as an opening fence and finds the line closing
	// it, -1 for none. A fence no line after closes, nor does one of its
	// kind as long or longer after it: the scan for those is skipped, so a
	// paste of many unclosed fences reads in one pass. The last line read
	// is kept, as the blank before it asks about it first.
	memo, memoEnd, memoFence, memoLang := -1, -1, "", ""
	fenceAt := func(j int) (fence, lang string, end int) {
		if j == memo {
			return memoFence, memoLang, memoEnd
		}
		end = -1
		fence, lang, ok := parseOpeningFence(lines[j])
		if ok && !(unclosed[fence[0]] > 0 && len(fence) >= unclosed[fence[0]]) {
			for k := j + 1; k < len(lines); k++ {
				d.closerScans++
				if isClosingFence(lines[k], fence) {
					end = k
					break
				}
			}
			if end < 0 {
				unclosed[fence[0]] = len(fence)
			}
		}
		memo, memoEnd, memoFence, memoLang = j, end, fence, lang
		return fence, lang, end
	}
	for i := 0; i < len(lines); i++ {
		// The blank line that ends a quote before prose is the break
		// markdownOf writes there, no paragraph; before a code block it
		// is a line of its own, as no break goes there.
		// Between two quotes each blank line is one too.
		if quoted && lines[i] == "" && i+1 < len(lines) && depthOf(lines[i+1]) == 0 && !quoteAfterBlanks(lines[i:]) {
			if _, _, end := fenceAt(i + 1); end < 0 {
				quoted = false
				continue
			}
		}
		quoted = false
		fence, lang, end := fenceAt(i)
		if end < 0 {
			prose(lines[i])
			continue
		}
		b := d.newBlock(fence, lang)
		body := lines[i+1 : end]
		if len(body) == 0 {
			body = []string{""}
		} else if len(body) == 1 && body[0] == "" {
			// One blank line, which an empty block's one empty line would
			// write as no line.
			d.info[b] = codeInfo{fence: fence, lang: lang, blank: true}
		}
		for _, line := range body {
			paras = append(paras, richtext.Paragraph{Style: richtext.ParagraphStyle{CodeBlock: true}, Runs: []richtext.Run{{Text: line}}})
			blocks = append(blocks, b)
		}
		i = end
	}
	return richtext.TextOf(paras...), blocks
}

// textOf is the text of markdown with the IDs of its code paragraphs.
func (d *Doc) textOf(markdown string) richtext.Text {
	t, blocks := d.parse(markdown)
	// Each paragraph by itself: a range to the end leaves out an empty
	// last one, as an empty block's.
	var ps []richtext.Paragraph
	for _, p := range t.Paragraphs() {
		if p.Style.CodeBlock {
			p.Style.ID = d.newID()
			d.blockOf[p.Style.ID] = blocks[len(ps)]
		}
		ps = append(ps, p)
	}
	return richtext.TextOf(ps...)
}

type para struct {
	style      richtext.ParagraphStyle
	text       string
	start, end int
}

func paragraphs(t richtext.Text) []para {
	var out []para
	for start, p := range t.Paragraphs() {
		var b strings.Builder
		for _, r := range p.Runs {
			b.WriteString(r.Text)
		}
		text := b.String()
		out = append(out, para{p.Style, text, start, start + len([]rune(text))})
	}
	return out
}

// Blocks returns the draft's stretches of prose and its code blocks, in
// order. Paragraphs an edit made join the code block they are in.
func (d *Doc) Blocks() []Block {
	if v := d.rt.Version(); v != d.version || d.blocks == nil {
		d.version, d.blocks = v, d.blocksOf(paragraphs(d.rt.Text()))
	}
	return d.blocks
}

func (d *Doc) blocksOf(ps []para) []Block {
	// A code paragraph with no block yet, as Enter in code makes, takes
	// the block of the code paragraph before it, else after it.
	owner := make([]string, len(ps))
	for i, p := range ps {
		if p.style.CodeBlock {
			owner[i] = d.blockOf[p.style.ID]
		}
	}
	for i, p := range ps {
		if !p.style.CodeBlock || owner[i] != "" {
			continue
		}
		switch {
		case i > 0 && owner[i-1] != "":
			owner[i] = owner[i-1]
		default:
			j := i + 1
			for j < len(ps) && ps[j].style.CodeBlock && owner[j] == "" {
				j++
			}
			if j < len(ps) && ps[j].style.CodeBlock {
				owner[i] = owner[j]
			} else {
				owner[i] = d.newBlock("```", "")
			}
		}
		if id := p.style.ID; id != "" {
			d.blockOf[id] = owner[i]
		}
	}
	var out []Block
	for i, p := range ps {
		code := p.style.CodeBlock
		if n := len(out); n > 0 && out[n-1].Code == code && (!code || out[n-1].ID == owner[i]) {
			out[n-1].Last, out[n-1].End = i, p.end
			continue
		}
		b := Block{Code: code, First: i, Last: i, Start: p.start, End: p.end}
		if code {
			info := d.info[owner[i]]
			b.ID, b.Fence, b.Lang, b.blank = owner[i], info.fence, info.lang, info.blank
		}
		out = append(out, b)
	}
	return out
}

// Markdown is the draft as Markdown: prose as typed, quotations behind
// "> ", and code blocks fenced, as T3 Code writes them.
func (d *Doc) Markdown() string {
	d.serialize()
	return d.markdown
}

// MarkdownStarts returns where in Markdown, in runes, each paragraph's
// text starts.
func (d *Doc) MarkdownStarts() []int {
	d.serialize()
	return d.starts
}

// serialize writes the Markdown of the draft as it is, once a version.
func (d *Doc) serialize() {
	blocks := d.Blocks()
	if d.serialized == d.version && d.starts != nil {
		return
	}
	d.serialized = d.version
	d.markdown, d.starts = markdownOf(paragraphs(d.rt.Text()), blocks)
}

// mdWriter writes Markdown and counts its runes.
type mdWriter struct {
	b strings.Builder
	n int
}

func (w *mdWriter) write(s string) {
	w.b.WriteString(s)
	w.n += utf8.RuneCountInString(s)
}

// quoteOf splits a line into its text and the depth of the quote it is a
// line of: each "> " a level, and a bare ">" at the end, as Add to chat
// writes a quote's blank line, an empty line of the quote.
func quoteOf(line string) (string, int) {
	depth := 0
	for {
		switch {
		case strings.TrimRight(line, " ") == ">":
			return "", depth + 1
		case strings.HasPrefix(line, "> "):
			line, depth = line[2:], depth+1
		default:
			return line, depth
		}
	}
}

// quoteAfterBlanks reports whether lines begin with blank ones and go on with a
// quote.
func quoteAfterBlanks(lines []string) bool {
	for i, line := range lines {
		if line != "" {
			return i > 0 && depthOf(line) > 0
		}
	}
	return false
}

// emptyUntilQuote is quoteAfterBlanks for paragraphs.
func emptyUntilQuote(ps []para) bool {
	for i, p := range ps {
		if p.style.Quote || p.text != "" {
			return i > 0 && p.style.Quote
		}
	}
	return false
}

func depthOf(line string) int {
	_, depth := quoteOf(line)
	return depth
}

// markdownOf writes the paragraphs ps of blocks as Markdown, and where
// each paragraph's text starts in it.
func markdownOf(ps []para, blocks []Block) (string, []int) {
	var w mdWriter
	starts := make([]int, 0, len(ps))
	for i, bl := range blocks {
		if i > 0 {
			w.write("\n")
		}
		if !bl.Code {
			for k := bl.First; k <= bl.Last; k++ {
				if k > bl.First {
					w.write("\n")
					// A blank line ends a quote, or the prose after it
					// would be the quote's lazy continuation. Before code
					// an empty line is that blank line itself (parse).
					// The same goes for empty lines before another quote.
					if ps[k-1].style.Quote && !ps[k].style.Quote && !(ps[k].text == "" && k == bl.Last && k < len(ps)-1) && !emptyUntilQuote(ps[k:bl.Last+1]) {
						w.write("\n")
					}
				}
				if st := ps[k].style; st.Quote {
					prefix := strings.Repeat("> ", max(1, st.QuoteDepth))
					if ps[k].text == "" {
						prefix = strings.TrimRight(prefix, " ")
					}
					w.write(prefix)
				}
				starts = append(starts, w.n)
				w.write(ps[k].text)
			}
			continue
		}
		lines := make([]string, 0, bl.Last-bl.First+1)
		for k := bl.First; k <= bl.Last; k++ {
			lines = append(lines, ps[k].text)
		}
		starts = writeCode(&w, bl, lines, starts)
	}
	return w.b.String(), starts
}

// writeCode writes a code block of lines, fenced longer than any fence in
// them, and appends where each line starts to starts.
func writeCode(w *mdWriter, bl Block, lines []string, starts []int) []int {
	fence, lang := bl.Fence, bl.Lang
	if fence == "" {
		fence = "```"
	}
	longest := 0
	for _, line := range lines {
		if l := strings.TrimLeft(line, " "); len(line)-len(l) <= 3 && isClosingFence(l, fence) {
			longest = max(longest, len(strings.TrimRight(l, " \t\r")))
		}
	}
	if longest > 0 {
		fence = strings.Repeat(fence[:1], longest+1)
	}
	w.write(fence + lang + "\n")
	// One empty line is an empty block: the fences with nothing between.
	if len(lines) == 1 && lines[0] == "" && !bl.blank {
		starts = append(starts, w.n)
		w.write(fence)
		return starts
	}
	for _, line := range lines {
		starts = append(starts, w.n)
		w.write(line + "\n")
	}
	w.write(fence)
	return starts
}

// Code returns code block b's code, its lines joined by newlines.
func (d *Doc) Code(b Block) string {
	return d.rt.Text().Slice(b.Start, b.End).String()
}

// SetLanguage names lang as block b's language, as a step of undo: the
// block takes new paragraph IDs, of a new block of that language, so undo
// brings the old language back with the old IDs.
func (d *Doc) SetLanguage(b Block, lang string) {
	nb := d.newBlock(b.Fence, lang)
	if b.blank {
		d.info[nb] = codeInfo{fence: b.Fence, lang: lang, blank: true}
	}
	d.rt.Edit(func(e *richtext.Edit) { d.adopt(e, b.Start, b.End, nb) })
}

// Fragment is the Markdown of the runes from start to end, as copy
// writes it: the code alone within one code block, else prose and fenced
// blocks.
func (d *Doc) Fragment(start, end int) string {
	start, end = min(start, end), max(start, end)
	ps := paragraphs(d.rt.Text())
	blocks := d.Blocks()
	if start == end {
		return ""
	}
	var keep []para
	var owners []Block
	for _, bl := range blocks {
		// A block the selection holds no rune of is no block of the
		// fragment, only the line breaks around it: an empty one counts
		// when the selection runs past both its ends.
		covered := start < bl.End && end > bl.Start || bl.Start == bl.End && start < bl.Start && end > bl.End
		for k := bl.First; k <= bl.Last; k++ {
			p := ps[k]
			if p.end < start || p.start > end {
				continue
			}
			rs := []rune(p.text)
			p.text = string(rs[max(start, p.start)-p.start : min(end, p.end)-p.start])
			owner := bl
			if bl.Code && !covered {
				owner, p.style = Block{}, richtext.ParagraphStyle{}
			}
			keep = append(keep, p)
			owners = append(owners, owner)
		}
	}
	if len(keep) == 0 {
		return ""
	}
	// Words of one line of a quote are only the words.
	if p := keep[0]; len(keep) == 1 && !owners[0].Code && p.style.Quote && !(start <= p.start && end >= p.end) {
		return p.text
	}
	// Code within one block is its bare code; the whole block keeps its
	// fences.
	if b := owners[0]; b.Code && b.ID == owners[len(owners)-1].ID && !(start <= b.Start && end >= b.End) {
		texts := make([]string, len(keep))
		for i, p := range keep {
			texts[i] = p.text
		}
		return strings.Join(texts, "\n")
	}
	var frag []Block
	for i, p := range keep {
		bl := owners[i]
		if n := len(frag); n > 0 && frag[n-1].Code == bl.Code && frag[n-1].ID == bl.ID {
			frag[n-1].Last = i
			continue
		}
		_ = p
		bl.First, bl.Last = i, i
		frag = append(frag, bl)
	}
	md, _ := markdownOf(keep, frag)
	return md
}

// Paste puts markdown at the selection, as a step of undo, as T3 Code
// pastes: into code literally, the code alone; elsewhere read as a
// draft, so its fenced blocks become code blocks.
func (d *Doc) Paste(markdown string, literal bool) {
	a, c := d.rt.Selection()
	start, end := min(a, c), max(a, c)
	t := d.rt.Text()
	if literal {
		markdown = strings.ReplaceAll(markdown, "\r\n", "\n")
		b, _ := d.CodeBlockAt(start)
		d.rt.Edit(func(e *richtext.Edit) {
			e.ReplaceString(start, end, markdown, t.AttributesAt(start))
			n := start + len([]rune(markdown))
			d.adopt(e, start, n, b.ID)
			e.Select(n, n)
		})
		return
	}
	frag, fragBlocks := d.parse(markdown)
	fps := paragraphs(frag)
	ps := paragraphs(t)
	pa, pz := paraIndex(ps, start), paraIndex(ps, end)
	head := []rune(ps[pa].text)[:start-ps[pa].start]
	tail := []rune(ps[pz].text)[end-ps[pz].start:]
	if len(head) > 0 && len(fps) == 1 && fps[0].style.Quote {
		// Within a line a > is no quote's mark: "echo hi" and "> out.txt".
		fps[0] = para{text: strings.TrimSuffix(strings.ReplaceAll(markdown, "\r\n", "\n"), "\n")}
	}
	headStyle, tailStyle := ps[pa].style, ps[pz].style
	headStyle.ID, tailStyle.ID = "", ""
	headBlock, tailBlock := d.ownerOf(ps, pa), d.ownerOf(ps, pz)
	if d.clearsBlock(start, end) {
		// The block the paste replaces whole is gone, its style with it.
		headStyle, headBlock = richtext.ParagraphStyle{}, ""
	}

	var out []richtext.Paragraph
	var blocks []string
	add := func(st richtext.ParagraphStyle, text, block string) {
		out = append(out, richtext.Paragraph{Style: st, Runs: []richtext.Run{{Text: text}}})
		blocks = append(blocks, block)
	}
	caret := ps[pa].start
	for i, fp := range fps {
		st, text, block := fp.style, fp.text, fragBlocks[i]
		if i == 0 && !st.CodeBlock {
			// A quote pasted at a line's start keeps its quote, as on
			// the lines after it.
			if !st.Quote || len(head) > 0 || headStyle.CodeBlock {
				st = headStyle
			}
			text, block = string(head)+text, headBlock
		} else if i == 0 && len(head) > 0 {
			add(headStyle, string(head), headBlock)
			caret += len(head) + 1
		}
		if i == len(fps)-1 {
			caret += len([]rune(text))
			if !st.CodeBlock {
				text += string(tail)
			} else if len(tail) > 0 {
				add(st, text, block)
				st, text, block = tailStyle, string(tail), tailBlock
			}
		} else {
			caret += len([]rune(text)) + 1
		}
		add(st, text, block)
	}
	d.replace(ps[pa].start, ps[pz].end, richtext.TextOf(out...), blocks, caret)
}

// clearsBlock reports whether the runes from start to end hold a whole
// code block from its start: what replaces them there is prose.
func (d *Doc) clearsBlock(start, end int) bool {
	b, ok := d.CodeBlockAt(start)
	return ok && start < end && start == b.Start && end >= b.End
}

// unwrapCleared makes prose of the paragraphs an edit of the editor put
// where a selection held a whole code block from its start: richtext
// gives what replaces a selection its first paragraph's style. Undo and
// redo put back what was, and are left as they are.
func (d *Doc) unwrapCleared() {
	at := d.cleared
	d.cleared = -1
	if at < 0 || at > d.rt.Text().Len() || d.rt.CanRedo() || !d.rt.Text().ParagraphStyleAt(at).CodeBlock {
		return
	}
	a, c := d.rt.Selection()
	d.rt.Edit(func(e *richtext.Edit) {
		formatParagraphs(e, at, max(at, a, c), func(s *richtext.ParagraphStyle) { s.CodeBlock = false })
		e.Select(a, c)
	})
}

func paraIndex(ps []para, i int) int {
	for k, p := range ps {
		if i <= p.end {
			return k
		}
	}
	return len(ps) - 1
}

func (d *Doc) ownerOf(ps []para, k int) string {
	if !ps[k].style.CodeBlock {
		return ""
	}
	return d.blockOf[ps[k].style.ID]
}
