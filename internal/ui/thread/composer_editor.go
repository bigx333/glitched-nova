package thread

import (
	"github.com/egoist/mygo/style"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/richtext"

	"glitched-nova/internal/ui/blockedit"
)

// composerEditor keeps a composer's Draft and its block editor in step:
// Draft is the Markdown of what the editor holds. The editor's edits go
// into Draft as the document changes, and a Draft the app writes, as a
// mention, a quote or a suggestion, goes into the editor as a step of
// undo (bind).
type composerEditor struct {
	doc *blockedit.Doc
	// synced is Draft as the editor last gave or took it.
	synced string
}

// document returns the editor's document, made from the draft the first
// time.
func (e *composerEditor) document(draft string) *blockedit.Doc {
	if e.doc == nil {
		e.doc = blockedit.New(draft)
		e.synced = e.doc.Markdown()
	}
	return e.doc
}

// bind keeps draft and the editor in step while the composer is mounted.
// Call it as the composer builds.
func (e *composerEditor) bind(draft *ui.Signal[string]) {
	doc := ui.Untrack(func() *blockedit.Doc { return e.document(draft.Peek()) })
	// The editor's edits, the user's and its rules', into Draft.
	ui.Watch(func() uint64 {
		doc.Document().Text()
		return doc.Document().Version()
	}, func(uint64, uint64) {
		if md := doc.Markdown(); md != e.synced {
			e.synced = md
			draft.Set(md)
		}
	})
	// A Draft the app writes into the editor, the caret at its end, one
	// written while the composer was away (quotes drained before it
	// mounts) as it mounts. A synced draft is Markdown as the editor
	// writes it, so the app's may change to it. Both watches apply as
	// their values change, so Draft is the editor's for any handler.
	ui.Watch(draft.Get, func(v, _ string) { e.take(draft, v) })
}

// take writes v, the app's Draft, into the editor as a step of undo, the
// caret at its end, unless the editor already holds it.
func (e *composerEditor) take(draft *ui.Signal[string], v string) {
	if v == e.synced {
		return
	}
	e.doc.SetMarkdown(v)
	e.synced = e.doc.Markdown()
	e.caretToEnd()
	if e.synced != v {
		draft.Set(e.synced)
	}
}

// resetDraft writes the draft as a new one, as a send empties it or a
// draft is restored: the editor takes it now, with no history, so undo
// doesn't bring back what was sent and what is typed after it stays.
// Other writes to Draft, as a mention picked, are a step of undo.
func (cs *composerState) resetDraft(s string) {
	cs.initSignals()
	doc := cs.editor.document(s)
	doc.Reset(s)
	cs.editor.synced = doc.Markdown()
	cs.Draft.Set(cs.editor.synced)
}

// caretToEnd puts the caret at the end of the draft.
func (e *composerEditor) caretToEnd() {
	if e.doc == nil {
		return
	}
	n := e.doc.Document().Text().Len()
	e.doc.Document().SetSelection(n, n)
}

// composerLineHeight is a line of the composer's text in DIPs, of its
// font: the chat's prose.
const (
	composerEditorFontSize   = 14
	composerEditorLineHeight = 1.55
	composerLineHeight       = composerEditorFontSize * composerEditorLineHeight
)

// The editor is as tall as its text from two lines to ten, past which it
// scrolls.
const (
	composerEditorMinHeight = 2 * composerLineHeight
	composerEditorMaxHeight = 10 * composerLineHeight
	// composerEditorBeside is what a chat needs above and below the editor.
	composerEditorBeside = 180
)

// composerSpans is the editor's Spans: prose shows its Markdown live, as
// the text area did, and code its language's colors.
func composerSpans(doc *blockedit.Doc, md *composerMarkdownCache, pal composerMarkdownPalette, hl *composerCodeHighlighter, ct *editor.Theme) func(int, richtext.ParagraphStyle, []ui.Span) []ui.Span {
	looks := composerSpanLooks(doc, md, pal, hl, ct)
	return func(i int, st richtext.ParagraphStyle, spans []ui.Span) []ui.Span {
		return composerLooksSpans(looks(i, st, spans))
	}
}

// composerSpanLooks is composerSpans before its looks become styles.
func composerSpanLooks(doc *blockedit.Doc, md *composerMarkdownCache, pal composerMarkdownPalette, hl *composerCodeHighlighter, ct *editor.Theme) func(int, richtext.ParagraphStyle, []ui.Span) []composerSpanLook {
	return func(i int, st richtext.ParagraphStyle, spans []ui.Span) []composerSpanLook {
		if st.CodeBlock {
			return hl.looks(doc, ct, i, spans)
		}
		starts := doc.MarkdownStarts()
		if i >= len(starts) {
			return composerPlainLooks(spans)
		}
		return composerStyleLooks(spans, md.rangesFor(doc.Markdown(), pal), starts[i])
	}
}

// composerSpanLook is a span and the color and weight ranges give it, the
// zero ones the span's own.
type composerSpanLook struct {
	span   ui.Span
	color  style.Color
	weight style.Weight
}

func composerPlainLooks(spans []ui.Span) []composerSpanLook {
	out := make([]composerSpanLook, len(spans))
	for i, s := range spans {
		out[i] = composerSpanLook{span: s}
	}
	return out
}

// composerLooksSpans gives each span its look as its style.
func composerLooksSpans(looks []composerSpanLook) []ui.Span {
	out := make([]ui.Span, len(looks))
	for i, l := range looks {
		s := l.span
		if l.color.A != 0 || l.weight != 0 {
			attrs := []style.Attr{s.Style}
			if l.color.A != 0 {
				attrs = append(attrs, style.TextColor(l.color))
			}
			if l.weight != 0 {
				attrs = append(attrs, style.FontWeight(l.weight))
			}
			s.Style = style.Of(attrs...)
		}
		out[i] = s
	}
	return out
}

// composerStyleLooks styles spans, a paragraph whose text starts at rune
// start of the draft's Markdown, by ranges of that Markdown, as the text
// area's live Markdown styling was: each rune takes the color and weight
// of the last range over it that sets them.
func composerStyleLooks(spans []ui.Span, ranges []ui.TextRange, start int) []composerSpanLook {
	end := start
	for _, s := range spans {
		end += utf8.RuneCountInString(s.Text)
	}
	var over []ui.TextRange
	for _, r := range ranges {
		if r.Start < end && r.End > start {
			over = append(over, r)
		}
	}
	if len(over) == 0 {
		return composerPlainLooks(spans)
	}
	lookAt := func(s ui.Span, i int) composerSpanLook {
		l := composerSpanLook{span: s}
		for _, r := range over {
			if r.Start <= i && i < r.End {
				if r.Color.A != 0 {
					l.color = r.Color
				}
				if r.Weight != 0 {
					l.weight = r.Weight
				}
			}
		}
		return l
	}
	out := make([]composerSpanLook, 0, len(spans)+2*len(over))
	at := start
	for _, s := range spans {
		if s.Text == "" {
			out = append(out, composerSpanLook{span: s})
			continue
		}
		from := 0
		var cur composerSpanLook
		for i := range s.Text {
			l := lookAt(s, at)
			if i == 0 {
				cur = l
			} else if l.color != cur.color || l.weight != cur.weight {
				cur.span.Text = s.Text[from:i]
				out = append(out, cur)
				from, cur = i, l
			}
			at++
		}
		cur.span.Text = s.Text[from:]
		out = append(out, cur)
	}
	return out
}
