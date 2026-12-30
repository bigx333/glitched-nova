package thread

import (
	"slices"

	"github.com/egoist/mygo/style"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/richtext"

	"glitched-nova/internal/ui/blockedit"
	"glitched-nova/internal/ui/theme"
)

// The composer draws each code block as a card, as T3 Code does: a header
// with the block's language, which opens a list to pick another, over its
// code, colored by that language. The editor leaves room for the header
// above each block (Space) and paints no code background of its own; the
// box around it paints the cards from where the editor laid the blocks
// out, behind the text. A block right under another is a card of its own,
// apart from that one's.
const (
	composerCodeHeader = 30
	composerCodeGap    = theme.Space8
	// composerCodeMargin is between a card and the text above or below it.
	composerCodeMargin = theme.Space6
	// The code's room inside its card, of the font size, as richtext's
	// CodeBlockPadding, and in DIPs.
	composerCodePadXEm = 0.85
	composerCodePadYEm = 0.6
	composerCodePadY   = composerCodePadYEm * 14
)

// The editor's place in the box that holds it and paints its cards.
const (
	composerTextPadTop = theme.Space12
	composerTextPadX   = theme.Space16
)

// composerCodeHighlightMax is the most runes of a block the composer
// colors, as T3 Code leaves big blocks plain to type in.
const composerCodeHighlightMax = 20_000

// composerEditorTheme is the editor's look: the composer's text, and code
// in cards the composer paints, so no background of the editor's own.
func composerEditorTheme(text, placeholder style.Color) *richtext.Theme {
	return &richtext.Theme{
		Text:                text,
		Muted:               placeholder,
		CodeBlockBackground: style.RGBA(255, 255, 255, 0),
		CodeBlockPadding:    [2]float32{composerCodePadXEm, composerCodePadYEm},
	}
}

// composerCodeSpace is the editor's Space: room above each block's first
// line for its header, and above a block right under another for that
// one's bottom and a gap too; and a margin between a card and text.
func composerCodeSpace(doc *blockedit.Doc) func(p int) float32 {
	return func(p int) float32 {
		blocks := doc.Blocks()
		for i, b := range blocks {
			switch {
			case b.First != p || i == 0 && !b.Code:
				continue
			case !b.Code: // text under a card
				return composerCodeMargin
			case i > 0 && blocks[i-1].Code:
				return 2*composerCodePadY + composerCodeGap + composerCodeHeader
			case i > 0:
				return composerCodeMargin + composerCodeHeader
			}
			return composerCodeHeader
		}
		return 0
	}
}

// composerCodeCard is a block's card where it shows: rect from the top of
// its header to below its code, and head whether its header shows.
type composerCodeCard struct {
	block blockedit.Block
	rect  ui.Rect
	head  bool
}

// composerCodeCardRects places the cards of the blocks with lines in view,
// boxes those lines (VisibleParagraphs), in a box at x of width w whose
// text starts at top: a card scrolled partly out runs far past the view,
// whose clip cuts it.
func composerCodeCardRects(blocks []blockedit.Block, boxes []richtext.ParagraphBox, x, w, top, far float32) []composerCodeCard {
	if len(boxes) == 0 {
		return nil
	}
	first, last := boxes[0].Index, boxes[len(boxes)-1].Index
	box := func(p int) richtext.ParagraphBox { return boxes[p-first] }
	var out []composerCodeCard
	for _, b := range blocks {
		if !b.Code || b.Last < first || b.First > last {
			continue
		}
		card := composerCodeCard{block: b, head: b.First >= first}
		y0, y1 := top-far, top+far
		if card.head {
			y0 = top + box(b.First).Top - composerCodePadY - composerCodeHeader
		}
		if b.Last <= last {
			l := box(b.Last)
			y1 = top + l.Top + l.Height + composerCodePadY
		}
		card.rect = ui.Rect{X: x, Y: y0, W: w, H: y1 - y0}
		out = append(out, card)
	}
	return out
}

// paintComposerCodeCards paints cards in clip, the editor's view.
func paintComposerCodeCards(pt *ui.Painter, cards []composerCodeCard, clip ui.Rect, p theme.Palette) {
	border := p.Hairline
	if p.Dark {
		border = p.CodeBg
	}
	pt.Clip(clip, 0, func() {
		for _, card := range cards {
			r := card.rect
			pt.Fill(r, p.CodeBg, theme.CardRadius)
			pt.Border(r, border, theme.HairlineWidth, theme.CardRadius)
			head := r.Y + composerCodeHeader
			pt.Line(r.X, head, r.X+r.W, head, theme.HairlineWidth, p.Hairline)
		}
	})
}

// composerCodePicker is the cards' headers as the editor last painted
// them, and the search of a block's open language list.
type composerCodePicker struct {
	heads         *ui.Signal[[]composerCodeHead]
	query         *ui.Signal[string]
	searchFocused *ui.Signal[bool]
}

// typing reports the composer's editor or a code block's language search
// focused, whose typing keys are theirs.
func (cs *composerState) typing() bool {
	return cs.editorFocused.Get() || cs.codePicker.searchFocused.Get()
}

// composerCodeHead is a card's header in view: its block, and its top in
// the editor's box.
type composerCodeHead struct {
	block blockedit.Block
	y     float32
}

// follow takes the headers of cards, painted in the editor's box r, for
// the frame after: a header the editor scrolled moves with it.
func (cp *composerCodePicker) follow(c *ui.Context, cards []composerCodeCard, r ui.Rect) {
	var heads []composerCodeHead
	for _, card := range cards {
		if card.head {
			heads = append(heads, composerCodeHead{block: card.block, y: card.rect.Y - r.Y})
		}
	}
	if !slices.Equal(heads, cp.heads.Peek()) {
		c.Post(func() { cp.heads.Set(heads) })
	}
}

// renderComposerCodeHeaders builds the language button of each card whose
// header shows, over the editor's box and clipped to it as the cards are,
// and the list a button opens.
func renderComposerCodeHeaders(cs *composerState, doc *blockedit.Doc, keyPrefix string, pFn func() theme.Palette) {
	ui.Column().Key(keyPrefix+"-code-heads").
		Style(
			style.Position(style.Absolute),
			style.Top(composerTextPadTop), style.Left(0), style.Right(0), style.Bottom(theme.Space4),
			style.Overflow(style.Clip),
		).
		PassThrough(true).
		Children(func() {
			ui.For(cs.codePicker.heads.Get, func(h composerCodeHead) string { return h.block.ID }, func(h composerCodeHead) {
				id := h.block.ID
				head := func() composerCodeHead {
					for _, x := range cs.codePicker.heads.Get() {
						if x.block.ID == id {
							return x
						}
					}
					return h
				}
				hgt := float32(theme.SizeCompact.Height())
				open := ui.NewSignal(false)
				btn := composerCodeLanguageButton(keyPrefix+"-code-lang-"+id, func() string { return head().block.Lang }, pFn).
					Style(
						style.Position(style.Absolute),
						style.Top(func() float32 { return head().y + (composerCodeHeader-hgt)/2 }),
						style.Left(composerTextPadX+theme.Space4),
						style.Height(hgt),
					)
				btn.OnClick(func() {
					cs.codePicker.query.Set("")
					open.Set(!open.Peek())
				})
				renderComposerCodeLanguagePicker(cs, doc, btn, open, id, keyPrefix, pFn)
			})
		})
}

// composerCodeLanguageButton builds a card's language button: a ghost
// button with a code icon, the language and a chevron.
func composerCodeLanguageButton(key string, lang func() string, pFn func() theme.Palette) ui.Element {
	label := func() string { return composerCodeLanguageLabel(lang()) }
	btn := ui.ButtonBase().Key(key).
		Style(
			style.Padding(0, theme.Space6),
			style.Gap(theme.Space4),
			style.Align(style.Center),
			style.Radius(theme.ControlRadius),
			style.Cursor(style.CursorPointer),
			style.Dynamic(func() style.Attr {
				return style.Hover(style.Background(pFn().Hover))
			}),
			theme.HoverFade,
		).
		Label(func() string { return "Code language: " + label() })
	return btn.Children(func() {
		fg := ui.Untrack(pFn).TextMuted
		theme.Icon("chevron.left.forwardslash.chevron.right", 11, fg)
		ui.Text(label).Style(theme.SmallStrong.StyleAttr(), style.TextColor(func() style.Color { return pFn().TextMuted }), style.SingleLine(true), style.MaxWidth(160))
		theme.Icon("chevron.down", 9, fg)
	})
}

// renderComposerCodeLanguagePicker builds the searchable language list of
// block id under its button: the search's alias match first, a check by
// the block's language, and Enter picking the first entry. A language
// picked is a step of the draft's undo.
func renderComposerCodeLanguagePicker(cs *composerState, doc *blockedit.Doc, btn ui.Element, open *ui.Signal[bool], id, keyPrefix string, pFn func() theme.Palette) {
	block := func() (blockedit.Block, bool) {
		for _, b := range doc.Blocks() {
			if b.ID == id {
				return b, true
			}
		}
		return blockedit.Block{}, false
	}
	items := func() []composerCodeLanguage {
		b, _ := block()
		return filterComposerCodeLanguages(composerCodeLanguageItems(b.Lang), cs.codePicker.query.Get())
	}
	dismiss := func() {
		open.Set(false)
		if cs.Editor.Valid() {
			cs.Editor.Focus()
		}
	}
	pick := func(lang string) {
		if b, ok := block(); ok && lang != composerCodeLanguageID(b.Lang) {
			doc.SetLanguage(b, lang)
		}
		dismiss()
	}
	theme.CoverWhile(open)
	ui.PopoverBase(btn, open, func(panel ui.Element) {
		panel.Key(keyPrefix+"-code-lang-pop").
			Style(style.Width(224), style.Padding(theme.Space6), style.Gap(theme.Space4))
		// Escape goes back to the draft, as a language picked does, from
		// the search or any row Tab moved to.
		panel.OnKey(func(k ui.KeyEvent) bool {
			if k.Key == ui.KeyEscape && k.Mods == 0 {
				dismiss()
				return true
			}
			return false
		})
		popoverPanel(panel, ui.Untrack(pFn)).Children(func() {
			search := ui.TextInput(cs.codePicker.query).
				Placeholder("Search languages").
				OnSubmit(func() {
					if its := ui.Untrack(items); len(its) > 0 {
						pick(its[0].ID)
					}
				})
			search.Key(keyPrefix + "-code-lang-search").Label("Search languages").Style(style.Width(style.Fill))
			ui.Watch(search.Focused, func(on, _ bool) { cs.codePicker.searchFocused.Set(on) })
			ui.OnCleanup(func() { cs.codePicker.searchFocused.Set(false) })
			ui.Current().Post(func() { search.Focus() })
			ui.Dynamic(func() {
				its := items()
				p := pFn()
				if len(its) == 0 {
					theme.Label(theme.Small, "No matching languages.", p.TextMuted).Style(style.Padding(theme.Space6, theme.Space8))
					return
				}
				b, _ := ui.Untrack(func() struct {
					b  blockedit.Block
					ok bool
				} {
					b, ok := block()
					return struct {
						b  blockedit.Block
						ok bool
					}{b, ok}
				}).b, true
				current := composerCodeLanguageID(b.Lang)
				ui.ScrollView().Key(keyPrefix+"-code-lang-list").Style(style.Width(style.Fill), style.MaxHeight(260)).Children(func() {
					for _, it := range its {
						row := theme.ListRow(keyPrefix+"-code-lang-"+it.ID, theme.ListRowSpec{Height: theme.SizeCompact.Height() + 4, Selected: it.ID == current}).
							Label(it.Label)
						row.OnClick(func() { pick(it.ID) })
						row.Children(func() {
							theme.Label(theme.Small, it.Label, p.Text).Style(style.SingleLine(true), style.Grow(1))
							if it.ID == current {
								theme.Icon("checkmark", 11, p.TextMuted)
							}
						})
					}
				})
			})
		})
	})
}

// composerCodeHighlighter colors the draft's code blocks by their
// languages, with the reply highlighter's tokenizers: each block's colors
// made once for its language and code, and found for a line by its
// paragraph.
type composerCodeHighlighter struct {
	themeKey [3]style.Color
	theme    *editor.Theme

	doc     *blockedit.Doc
	version uint64
	blocks  map[string]composerBlockColors // by block ID
	lines   []composerLineColors           // by paragraph
	// gen counts the changes of colors, as the editor's SpansVersion.
	gen int
}

type composerBlockColors struct {
	lang, code string
	ranges     []ui.TextRange // in runes from the start of the code
}

// composerLineColors are the colors of a line's block, and where in its
// code the line starts; nil ranges for prose.
type composerLineColors struct {
	ranges []ui.TextRange
	at     int
}

// themeFor returns the code colors of the window theme t, made once per
// theme.
func (h *composerCodeHighlighter) themeFor(t *ui.Theme) *editor.Theme {
	key := [3]style.Color{t.Text, t.Background, t.Accent}
	if h.theme == nil || h.themeKey != key {
		h.theme, h.themeKey = editor.DefaultTheme(t), key
		h.blocks = nil
		h.gen++
	}
	return h.theme
}

// sync colors the blocks of doc as it is, once a version.
func (h *composerCodeHighlighter) sync(doc *blockedit.Doc, ct *editor.Theme) {
	v := doc.Document().Version()
	if h.doc == doc && h.version == v && h.lines != nil {
		return
	}
	h.doc, h.version = doc, v
	blocks := doc.Blocks()
	was := h.blocks
	h.blocks = make(map[string]composerBlockColors, len(blocks))
	h.lines = h.lines[:0]
	changed := false
	for _, b := range blocks {
		for len(h.lines) <= b.Last {
			h.lines = append(h.lines, composerLineColors{})
		}
		if !b.Code {
			continue
		}
		code := doc.Code(b)
		colors, ok := was[b.ID]
		if !ok || colors.lang != b.Lang || colors.code != code {
			colors = composerBlockColors{lang: b.Lang, code: code}
			if tok := composerCodeTokenizer(b.Lang); tok != nil && utf8.RuneCountInString(code) <= composerCodeHighlightMax {
				colors.ranges = composerTokenRanges(code, tok, ct)
			}
			changed = true
		}
		h.blocks[b.ID] = colors
		at := 0
		for k, line := range strings.Split(code, "\n") {
			h.lines[b.First+k] = composerLineColors{ranges: colors.ranges, at: at}
			at += utf8.RuneCountInString(line) + 1
		}
	}
	if changed || len(was) != len(h.blocks) {
		h.gen++
	}
}

// looks colors the spans of code paragraph i.
func (h *composerCodeHighlighter) looks(doc *blockedit.Doc, ct *editor.Theme, i int, spans []ui.Span) []composerSpanLook {
	h.sync(doc, ct)
	if i >= len(h.lines) || h.lines[i].ranges == nil {
		return composerPlainLooks(spans)
	}
	return composerStyleLooks(spans, h.lines[i].ranges, h.lines[i].at)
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
