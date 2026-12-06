package thread

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"glitched-nova/internal/ui/theme"
)

// Live highlighting of the composer's code blocks, as T3 Code's: blocks
// over composerCodeHighlightMax runes stay uncolored, and those over
// composerCodeHighlightDefer are colored composerCodeHighlightDelay after
// their last change, so typing in them stays smooth.
const (
	composerCodeHighlightMax   = 20_000
	composerCodeHighlightDefer = 2_000
	composerCodeHighlightDelay = 300 * time.Millisecond
)

// composerCodeHighlighter colors the code of the draft's blocks with the
// reply highlighter's tokenizers, caching each block's colors by its
// language and code.
type composerCodeHighlighter struct {
	themeKey [3]ui.Color
	theme    *editor.Theme
	done     map[string][]ui.TextRange // by block key, from the block's code start
	due      map[string]time.Time      // deferred blocks, by key
	last     []string                  // the key last colored, by block index

	// lastText and lastOut are the last call's, which a frame with the
	// same draft and nothing waiting reuses.
	lastText string
	lastOut  []ui.TextRange
	lastOK   bool
}

func composerCodeHighlightKey(b composerCodeBlock, body string) string {
	return composerCodeLanguageID(b.Lang) + "\x00" + body
}

// themeFor returns the code colors of the window theme t, made once per
// theme.
func (h *composerCodeHighlighter) themeFor(t *ui.Theme) *editor.Theme {
	key := [3]ui.Color{t.Text, t.Background, t.Accent}
	if h.theme == nil || h.themeKey != key {
		h.theme, h.themeKey = editor.DefaultTheme(t), key
		h.done, h.lastOK = nil, false
	}
	return h.theme
}

// ranges returns the token colors of the blocks of text, and how long
// until a deferred block is due, 0 when none waits: the frame asks to be
// built again then.
func (h *composerCodeHighlighter) ranges(text string, blocks []composerCodeBlock, ct *editor.Theme, now time.Time) ([]ui.TextRange, time.Duration) {
	if len(blocks) == 0 {
		*h = composerCodeHighlighter{theme: h.theme, themeKey: h.themeKey}
		return nil, 0
	}
	if h.lastOK && text == h.lastText && len(h.due) == 0 {
		return h.lastOut, 0
	}
	rs := []rune(text)
	done := make(map[string][]ui.TextRange, len(blocks))
	due := map[string]time.Time{}
	last := make([]string, len(blocks))
	var out []ui.TextRange
	var wake time.Duration
	for i, b := range blocks {
		n := b.Body.End - b.Body.Start
		tok := composerCodeTokenizer(b.Lang)
		if n == 0 || n > composerCodeHighlightMax || tok == nil {
			continue
		}
		body := string(rs[b.Body.Start:b.Body.End])
		key := composerCodeHighlightKey(b, body)
		rel, ok := h.done[key]
		if !ok && n > composerCodeHighlightDefer {
			at, waiting := h.due[key]
			if !waiting {
				at = now.Add(composerCodeHighlightDelay)
			}
			if now.Before(at) {
				due[key] = at
				if d := at.Sub(now); wake == 0 || d < wake {
					wake = d
				}
				// Until then the block keeps its last colors, cut to its
				// code, as T3 Code maps its old decorations.
				if i < len(h.last) {
					if prev, ok := h.done[h.last[i]]; ok {
						done[h.last[i]] = prev
						last[i] = h.last[i]
						out = appendShifted(out, prev, b.Body.Start, n)
					}
				}
				continue
			}
		}
		if !ok {
			rel = composerTokenRanges(body, tok, ct)
		}
		done[key] = rel
		last[i] = key
		out = appendShifted(out, rel, b.Body.Start, n)
	}
	h.done, h.due, h.last = done, due, last
	h.lastText, h.lastOut, h.lastOK = text, out, true
	return out, wake
}

func appendShifted(out, rel []ui.TextRange, at, n int) []ui.TextRange {
	for _, r := range rel {
		if r.Start >= n {
			break
		}
		out = append(out, ui.TextRange{Start: at + r.Start, End: at + min(r.End, n), Color: r.Color, Weight: r.Weight})
	}
	return out
}

// composerTokenRanges colors body's tokens, in runes from its start.
func composerTokenRanges(body string, tok editor.Tokenizer, ct *editor.Theme) []ui.TextRange {
	var out []ui.TextRange
	var toks []editor.Token
	state := uint64(0)
	at := 0 // rune offset of the line
	for line := range strings.SplitSeq(body, "\n") {
		toks, state = tok.Tokenize(line, state, toks[:0])
		start, runeStart := 0, at
		for _, t := range toks {
			end := min(t.End, len(line))
			if end <= start {
				continue
			}
			runeEnd := runeStart + utf8.RuneCountInString(line[start:end])
			r := ui.TextRange{Start: runeStart, End: runeEnd, Color: ct.TokenColor(t.Kind)}
			if ct.Tokens[t.Kind].Bold {
				r.Weight = 600
			}
			out = append(out, r)
			start, runeStart = end, runeEnd
		}
		at += utf8.RuneCountInString(line) + 1
	}
	return out
}

// composerCodeCardPalette colors the text of a code card: Hidden for the
// fence lines the card draws as its header and bottom edge, Fence for one
// under the caret, and Code for its code before highlighting.
type composerCodeCardPalette struct{ Hidden, Fence, Code ui.Color }

// composerCodeCardRanges colors blocks as cards: their fences
// hidden in the card's color but where the caret is, which shows them
// subdued to edit, and their code in the code color.
func composerCodeCardRanges(blocks []composerCodeBlock, caret int, pal composerCodeCardPalette) []ui.TextRange {
	out := make([]ui.TextRange, 0, 3*len(blocks))
	fence := func(span runeSpan) {
		c := pal.Hidden
		if span.on(caret) {
			c = pal.Fence
		}
		if span.End > span.Start {
			out = append(out, ui.TextRange{Start: span.Start, End: span.End, Color: c})
		}
	}
	for _, b := range blocks {
		fence(b.Open)
		if b.Body.End > b.Body.Start {
			out = append(out, ui.TextRange{Start: b.Body.Start, End: b.Body.End, Color: pal.Code})
		}
		if b.CloseLine >= 0 {
			fence(b.Close)
		}
	}
	return out
}

// composerMapCaret maps a caret at pos in old to new, the text after an
// edit: a caret after the changed runes keeps its distance from the end,
// as when text was typed at it.
func composerMapCaret(old string, pos int, new string) int {
	if old == new {
		return pos
	}
	o, n := []rune(old), []rune(new)
	suffix := 0
	for suffix < len(o) && suffix < len(n) && o[len(o)-1-suffix] == n[len(n)-1-suffix] {
		suffix++
	}
	if fromEnd := len(o) - pos; fromEnd <= suffix {
		return len(n) - fromEnd
	}
	return min(pos, len(n))
}

// composerCodeOp is a code-block key the composer took between frames,
// which the next frame applies at the input's selection.
type composerCodeOp int

const (
	composerCodeOpEnter composerCodeOp = iota
	composerCodeOpTab
	composerCodeOpOutdent
)

// composerCodeCards is what a composer keeps to show the code blocks of
// its draft as cards.
type composerCodeCards struct {
	lines  ui.TextLines
	scroll ui.ScrollState
	hl     composerCodeHighlighter

	blocksText  string
	blocks      []composerCodeBlock
	blocksValid bool

	// ops are the keys to apply; selText, selStart and selEnd the draft
	// and selection the last frame left, from which a key between frames
	// tells whether the caret is in a block.
	ops              []composerCodeOp
	selText          string
	selStart, selEnd int

	tops      []float32 // the language buttons' tops the last frame placed
	lastDraft string

	pickerOpen  bool
	pickerLine  int // the opening line of the block whose picker is open
	pickerQuery string
}

func (cc *composerCodeCards) blocksFor(text string) []composerCodeBlock {
	if !cc.blocksValid || text != cc.blocksText {
		cc.blocksText, cc.blocks, cc.blocksValid = text, composerCodeBlocks(text), true
	}
	return cc.blocks
}

// takeKey reports whether a key that came between frames is the code
// block's, and queues it for the next frame: text is the input's text as
// the key comes, its selection that of the last frame, mapped through
// what was typed since.
func (cc *composerCodeCards) takeKey(key ui.Key, mods ui.Modifiers, text string) bool {
	if mods&(ui.Cmd|ui.Ctrl|ui.Alt) != 0 {
		return false
	}
	start := composerMapCaret(cc.selText, cc.selStart, text)
	end := composerMapCaret(cc.selText, cc.selEnd, text)
	start, end = min(start, end), max(start, end)
	switch key {
	case ui.KeyEnter:
		if _, ok := composerCodeEnter(text, start, end); ok {
			cc.ops = append(cc.ops, composerCodeOpEnter)
			return true
		}
	case ui.KeyTab:
		out := mods&ui.Shift != 0
		if _, ok := composerCodeTab(text, start, end, out); ok {
			op := composerCodeOpTab
			if out {
				op = composerCodeOpOutdent
			}
			cc.ops = append(cc.ops, op)
			return true
		}
	}
	return false
}

// apply applies the queued keys at the input's selection, each a step of
// undo. A caret that left the block meanwhile gets
// a plain line break for Enter, never a send.
func (cc *composerCodeCards) apply(ta ui.Element, draft *string) {
	ops := cc.ops
	cc.ops = nil
	for _, op := range ops {
		cc.applyOne(ta, *draft, op)
	}
}

func (cc *composerCodeCards) applyOne(ta ui.Element, draft string, op composerCodeOp) {
	start, end := ta.TextSelection()
	var e composerEdit
	ok := false
	switch op {
	case composerCodeOpEnter:
		if e, ok = composerCodeEnter(draft, start, end); !ok {
			e, ok = composerEdit{Start: start, End: end, Text: "\n", SelStart: start + 1, SelEnd: start + 1}, true
		}
	case composerCodeOpTab, composerCodeOpOutdent:
		e, ok = composerCodeTab(draft, start, end, op == composerCodeOpOutdent)
	}
	if !ok {
		return
	}
	ta.ReplaceText(e.Start, e.End, e.Text)
	ta.SetTextSelection(e.SelStart, e.SelEnd)
}

// setLanguage rewrites the info string of the block opening on line to
// name lang, keeping the input's selection where it was.
func (cc *composerCodeCards) setLanguage(ta ui.Element, draft string, line int, lang string) {
	for _, b := range composerCodeBlocks(draft) {
		if b.OpenLine != line {
			continue
		}
		start, end := ta.TextSelection()
		e := composerSetCodeLanguage(draft, b, lang)
		delta := utf8.RuneCountInString(e.Text) - (e.End - e.Start)
		move := func(i int) int {
			switch {
			case i >= e.End:
				return i + delta
			case i > e.Start:
				return min(i, e.End+delta)
			}
			return i
		}
		ta.ReplaceText(e.Start, e.End, e.Text)
		ta.SetTextSelection(move(start), move(end))
		return
	}
}

// The text area's padding, which places its lines in its box.
const (
	composerTextPadTop = theme.Space12
	composerTextPadX   = theme.Space16
	// composerCardInset is how far a card reaches past the text on each
	// side.
	composerCardInset = theme.Space8
)

// renderComposerCodeCards shows the code blocks of the draft as cards in
// the text area ta, built in a box of its own, as T3 Code's composer does:
// each fence's opening line is the card's header, with a language button
// over it, its code is colored by language on the card, and its closing
// line is the card's bottom edge. The draft stays the Markdown it is.
func renderComposerCodeCards(c *ui.Context, cs *composerState, ta ui.Element, p theme.Palette, keyPrefix string) {
	cc := &cs.code
	ta.TrackLines(&cc.lines).TrackScroll(&cc.scroll)
	if len(cc.ops) > 0 {
		cc.apply(ta, &cs.Draft)
	}
	start, end := ta.TextSelection()
	cc.selText, cc.selStart, cc.selEnd = cs.Draft, start, end
	blocks := cc.blocksFor(cs.Draft)
	if len(blocks) == 0 {
		cc.tops, cc.lastDraft, cc.pickerOpen = nil, cs.Draft, false
		cc.hl.ranges("", nil, nil, c.Now())
		return
	}

	// The caret shows a fence only while the input has the focus: an idle
	// one keeps its caret at the start, on the first card's header.
	caret := -1
	if ta.Focused() && start == end {
		caret = start
	}
	if !ta.Composing() {
		ta.TextRanges(composerCodeCardRanges(blocks, caret, composerCodeCardPalette{
			Hidden: p.CodeBg, Fence: p.TextFaint, Code: p.Text,
		})...)
		hl, wake := cc.hl.ranges(cs.Draft, blocks, cc.hl.themeFor(c.Theme()), c.Now())
		ta.TextRanges(hl...)
		if wake > 0 {
			c.After(wake)
		}
	}

	border := p.Hairline
	if p.Dark {
		border = p.CodeBg
	}
	ta.Draw(func(pt *ui.Painter, r ui.Rect) {
		top := r.Y + composerTextPadTop - cc.scroll.Y
		pt.Clip(r, 0, func() {
			for _, b := range blocks {
				y0, y1 := top+cc.lines.Top(b.OpenLine), top+cc.lines.Top(b.LastLine+1)
				if y1 < r.Y || y0 > r.Y+r.H {
					continue
				}
				card := ui.Rect{X: r.X + composerTextPadX - composerCardInset, Y: y0, W: r.W - 2*(composerTextPadX-composerCardInset), H: y1 - y0}
				pt.Fill(card, p.CodeBg, theme.CardRadius)
				pt.Stroke(card, border, theme.CardRadius, theme.HairlineWidth)
				head := top + cc.lines.Top(b.OpenLine+1)
				pt.Line(card.X, head, card.X+card.W, head, theme.HairlineWidth, p.Hairline)
			}
		})
	})

	// The buttons sit over the header lines, where the last frame laid
	// them out: a frame that moved them asks for one more to follow.
	tops := make([]float32, len(blocks))
	for i, b := range blocks {
		tops[i] = composerTextPadTop - cc.scroll.Y + cc.lines.Top(b.OpenLine)
	}
	if cs.Draft != cc.lastDraft || !slices.Equal(tops, cc.tops) {
		c.After(0)
	}
	cc.tops, cc.lastDraft = tops, cs.Draft

	pickerShown := false
	for i, b := range blocks {
		if b.Open.on(caret) {
			continue // the caret edits the fence text the button would cover
		}
		lh := cc.lines.Top(b.OpenLine+1) - cc.lines.Top(b.OpenLine)
		h := min(lh, theme.SizeCompact.Height())
		btn := composerCodeLanguageButton(c.Key(fmt.Sprintf("%s-code-lang-%d", keyPrefix, b.OpenLine)), p, b.Lang).
			Absolute().
			Top(tops[i] + (lh-h)/2).
			Left(composerTextPadX - composerCardInset + theme.Space2).
			Height(h)
		line := b.OpenLine
		btn.OnClick(func() {
			if cc.pickerOpen && cc.pickerLine == line {
				cc.pickerOpen = false
				return
			}
			cc.pickerOpen, cc.pickerLine, cc.pickerQuery = true, line, ""
		})
		if cc.pickerOpen && cc.pickerLine == line {
			pickerShown = true
			renderComposerCodeLanguagePicker(c, cs, ta, btn, b, p, keyPrefix)
		}
	}
	if !pickerShown {
		cc.pickerOpen = false
	}
}

// composerCodeLanguageButton builds a card's language button: a ghost
// button with a code icon, the language and a chevron.
func composerCodeLanguageButton(c *ui.Context, p theme.Palette, lang string) ui.Element {
	label := composerCodeLanguageLabel(lang)
	btn := ui.ButtonBase(c).
		Padding(0, theme.Space6).
		Gap(theme.Space4).
		AlignItems(ui.Center).
		Radius(theme.ControlRadius).
		Cursor(ui.CursorPointer).
		Transition(theme.HoverFade).
		Label("Code language: " + label)
	fg := p.TextMuted
	if btn.Hovered() {
		btn.Background(p.Hover)
		fg = p.Text
	}
	return btn.Children(func() {
		theme.Icon(c, "chevron.left.forwardslash.chevron.right", 11, fg)
		theme.Label(c, theme.SmallStrong, label, fg).SingleLine().MaxWidth(160)
		theme.Icon(c, "chevron.down", 9, fg)
	})
}

// renderComposerCodeLanguagePicker builds the searchable language list of
// block b below its button: the search's alias match first, a check by the
// block's language, and Enter picking the first entry.
func renderComposerCodeLanguagePicker(c *ui.Context, cs *composerState, ta, btn ui.Element, b composerCodeBlock, p theme.Palette, keyPrefix string) {
	cc := &cs.code
	open := true
	current := composerCodeLanguageID(b.Lang)
	items := filterComposerCodeLanguages(composerCodeLanguageItems(b.Lang), cc.pickerQuery)
	pick := func(id string) {
		cc.pickerOpen = false
		if id != current {
			cc.setLanguage(ta, cs.Draft, b.OpenLine, id)
		}
	}
	ui.PopoverBase(c.Key(keyPrefix+"-code-lang-pop"), btn, &open, func(panel ui.Element) {
		panel.Width(224).Padding(theme.Space6).Gap(theme.Space4).Transition(theme.Enter(c, theme.EnterPop))
		theme.PopoverSurface(panel, p)
		search := ui.TextInput(c.Key(keyPrefix+"-code-lang-search"), &cc.pickerQuery).
			AutoFocus().
			Placeholder("Search languages").
			Label("Search languages").
			FillWidth()
		if search.Submitted() && len(items) > 0 {
			pick(items[0].ID)
		}
		if len(items) == 0 {
			theme.Label(c, theme.Small, "No matching languages.", p.TextMuted).Padding(theme.Space6, theme.Space8)
			return
		}
		ui.Scroll(c.Key(keyPrefix + "-code-lang-list")).FillWidth().MaxHeight(260).Children(func() {
			for _, it := range items {
				row := theme.ListRow(c, keyPrefix+"-code-lang-"+it.ID, theme.ListRowSpec{Height: theme.SizeCompact.Height() + 4, Selected: it.ID == current}).
					Label(it.Label)
				row.Children(func() {
					theme.Label(c, theme.Small, it.Label, p.Text).SingleLine().Grow(1)
					if it.ID == current {
						theme.Icon(c, "checkmark", 11, p.TextMuted)
					}
				})
				if row.Clicked() {
					pick(it.ID)
				}
			}
		})
	})
	if !open {
		cc.pickerOpen = false
	}
}
