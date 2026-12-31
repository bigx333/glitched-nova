package blockedit

import (
	"runtime"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/richtext"
)

// Options are an Editor's.
type Options struct {
	Label, Placeholder string
	// Font, FontSize and LineHeight are the text's, richtext's.
	Font                 string
	FontSize, LineHeight float32
	Theme                *richtext.Theme
	// OnKey sees a key before the editor does, as richtext's: true takes
	// it.
	OnKey func(key ui.Key, mods ui.Modifiers) bool
	// KeyFirst is OnKey before code's own keys.
	KeyFirst func(key ui.Key, mods ui.Modifiers) bool
	// EnterNewLine has Enter do what Shift+Enter does and the other way
	// round: OnKey gets Shift+Enter as Enter, in code too, and Enter only
	// reaches KeyFirst.
	EnterNewLine func() bool
	// WindowKey gets the keys the editor keeps from rich text's
	// formatting, which never reach the window's shortcuts, to run the
	// window's action on one.
	WindowKey func(key ui.Key, mods ui.Modifiers)
	// OnPaste sees a paste first, as a composer takes pasted images: true
	// takes it.
	OnPaste func() bool
	// OnChange runs as the draft changes, richtext's.
	OnChange func()
	// Spans and Space are richtext's, for the app to draw code blocks.
	Spans        func(p int, style richtext.ParagraphStyle, spans []ui.Span) []ui.Span
	SpansVersion func() int
	Space        func(p int) float32
	NoScrollbar  bool
}

// Editor edits the draft d in a MyGo rich text editor of the app's own
// look (richtext.EditorBase) kept to prose and code: its Markdown
// shortcuts and formatting off, and copy and paste in Markdown, so a code
// block copied keeps its language. The editor has the keys first, as any
// focused element, and takes those it types (see OnKey).
func Editor(d *Doc, o Options) ui.Element {
	c := ui.Current()
	// The selection as an edit finds it: richtext tells of an edit once it
	// is made, and an event's edits run before what they wake.
	type selection struct {
		a, z    int
		version uint64
	}
	ui.Watch(func() selection {
		a, z := d.rt.Selection()
		return selection{a, z, d.rt.Version()}
	}, func(s, _ selection) {
		d.cleared = -1
		if start, end := min(s.a, s.z), max(s.a, s.z); d.clearsBlock(start, end) {
			d.cleared = start
		}
	})
	ed := richtext.EditorBase(d.rt, richtext.EditorOptions{
		Label:       o.Label,
		Placeholder: o.Placeholder,
		Font:        o.Font,
		FontSize:    o.FontSize,
		LineHeight:  o.LineHeight,
		Theme:       o.Theme,
		NoMarkdown:  true,
		OnChange: func() {
			d.unwrapCleared()
			if o.OnChange != nil {
				o.OnChange()
			}
		},
		Spans: func(p int, st richtext.ParagraphStyle, spans []ui.Span) []ui.Span {
			d.noteSpans(p, spans)
			if o.Spans != nil {
				return o.Spans(p, st, spans)
			}
			return spans
		},
		SpansVersion: o.SpansVersion,
		Space:        o.Space,
		NoScrollbar:  o.NoScrollbar,
		OnKey: func(key ui.Key, mods ui.Modifiers) bool {
			if o.KeyFirst != nil && o.KeyFirst(key, mods) {
				return true
			}
			if key == ui.KeyEnter && o.EnterNewLine != nil && o.EnterNewLine() {
				switch mods {
				case 0:
					return d.key(key, ui.Shift)
				case ui.Shift:
					return o.OnKey != nil && o.OnKey(key, 0)
				}
			}
			// Code's keys come first: Enter in code never reaches the app.
			if d.key(key, mods) {
				return true
			}
			if o.OnKey != nil && o.OnKey(key, mods) {
				return true
			}
			if formatShortcut(key, mods) {
				// Kept from rich text, the key is still the window's.
				if o.WindowKey != nil {
					o.WindowKey(key, mods)
				}
				return true
			}
			if mods == ui.Cmd {
				switch key {
				case ui.KeyC:
					return d.command(c, "copy", o)
				case ui.KeyX:
					return d.command(c, "cut", o)
				case ui.KeyV:
					return d.command(c, "paste", o)
				}
			}
			// The keys that type are left unclaimed: on macOS a key the
			// tree takes types nothing (only a TextClient keeps one to
			// type), so window shortcuts on them are the app's to gate.
			return false
		},
		OnCommand: func(name string) bool { return d.command(c, name, o) },
	})
	// Canceling the only text in a paragraph leaves no spans to report
	// the end of composition. The client also announces the end before
	// committing a replacement. Let it finish before changing the editor.
	ended := false
	return ed.ObserveInput(func(ev ui.InputEvent) {
		if ev.Kind != ui.InputCompose {
			return
		}
		ended = ev.Text == ""
		if ended && d.composing.Peek() {
			c.Post(func() {
				if ended && ed.Valid() {
					d.composing.Set(false)
				}
			})
		}
	})
}

// macKeys says richtext reads keys as a Mac's (its platform.MacKeys,
// which isn't public). A var for tests.
var macKeys = runtime.GOOS == "darwin" || runtime.GOOS == "ios"

// formatShortcut reports whether a key is one of richtext's formatting
// shortcuts, which a draft of prose and code has no use for: richtext's
// own table (richtext/input.go shortcut), as it differs on a Mac.
func formatShortcut(key ui.Key, mods ui.Modifiers) bool {
	mac := macKeys
	switch mods {
	case ui.Cmd:
		switch key {
		case ui.KeyB, ui.KeyI, ui.KeyU, ui.KeyK, ui.KeyE, ui.KeyBracketLeft, ui.KeyBracketRight:
			return true
		case ui.KeyL, ui.KeyR:
			return !mac
		}
	case ui.Cmd | ui.Shift:
		switch key {
		case ui.KeyX, ui.Key7, ui.Key8, ui.KeyL:
			return true
		case ui.KeyBracketLeft, ui.KeyBracketRight, ui.KeyBackslash:
			return mac
		case ui.KeyE:
			return !mac
		}
	case ui.Cmd | ui.Alt:
		return key >= ui.Key0 && key <= ui.Key6
	}
	return false
}

// command does an edit command of the menus or their keys: copy, cut and
// paste in Markdown; the formatting commands nothing; the rest as the
// editor does them.
func (d *Doc) command(c *ui.Context, name string, o Options) bool {
	a, z := d.rt.Selection()
	start, end := min(a, z), max(a, z)
	switch name {
	case "copy", "cut":
		if start == end {
			return true
		}
		c.Clipboard().SetText(d.Fragment(start, end))
		if name == "cut" {
			d.cleared = -1
			clears := d.clearsBlock(start, end)
			d.rt.Edit(func(e *richtext.Edit) {
				e.Replace(start, end, richtext.Text{})
				if clears {
					formatParagraphs(e, start, start, func(s *richtext.ParagraphStyle) { s.CodeBlock = false })
				}
				e.Select(start, start)
			})
		}
		return true
	case "paste", "pasteAndMatchStyle":
		d.cleared = -1
		if o.OnPaste != nil && o.OnPaste() {
			return true
		}
		if s := c.Clipboard().Text(); s != "" {
			d.PasteText(s)
		}
		return true
	case "bold", "italic", "underline", "strikethrough", "code", "link", "bullets", "numbers", "tasks",
		"indent", "outdent", "alignLeft", "alignCenter", "alignRight", "quote", "codeBlock",
		"heading0", "heading1", "heading2", "heading3", "heading4", "heading5", "heading6":
		return true
	}
	return false
}

// Composing reports whether an input method composes in the editor.
func (d *Doc) Composing() bool { return d.composing.Get() }

// noteSpans notes from the spans of paragraph p, as the editor lays it
// out, whether an input method composes there: richtext draws what is
// composed in the caret's paragraph, not yet in the text.
func (d *Doc) noteSpans(p int, spans []ui.Span) {
	ui.Untrack(func() struct{} {
		t := d.rt.Text()
		_, caret := d.rt.Selection()
		ps, pe := t.ParagraphRange(caret)
		if t.Slice(0, ps).ParagraphCount()-1 != p {
			return struct{}{}
		}
		n := 0
		for _, s := range spans {
			n += utf8.RuneCountInString(s.Text)
		}
		d.composing.Set(n > pe-ps)
		return struct{}{}
	})
}

// PasteText pastes s at the selection as the editor does: into code as it is.
func (d *Doc) PasteText(s string) {
	a, z := d.rt.Selection()
	start, end := min(a, z), max(a, z)
	d.cleared = -1
	d.Paste(s, d.inOneCodeBlock(start, end) && !d.clearsBlock(start, end))
}

// inOneCodeBlock reports whether the runes from start to end are in one
// code block.
func (d *Doc) inOneCodeBlock(start, end int) bool {
	b, ok := d.CodeBlockAt(start)
	return ok && end <= b.End
}

// CodeBlockAt returns the code block holding rune i.
func (d *Doc) CodeBlockAt(i int) (Block, bool) {
	for _, b := range d.Blocks() {
		if b.Code && b.Start <= i && i <= b.End {
			return b, true
		}
	}
	return Block{}, false
}
