package thread

import (
	"fmt"
	"strings"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/richtext"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/blockedit"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// composerOptsFixture renders a bare composer with opts changed by edit,
// recording what it sends.
func composerOptsFixture(t *testing.T, edit func(*composerOptions)) (*state.AppState, *composerState, *ui.Tester, *[]string) {
	t.Helper()
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	cs := newComposerState()
	var sent []string
	opts := composerOptions{
		KeyPrefix: "ed",
		IsHome:    true,
		OnSubmit:  func(text string) { sent = append(sent, text) },
	}
	if edit != nil {
		edit(&opts)
	}
	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		renderComposer(st, cs, opts)
	}, 900, 500)
	return st, cs, tt, &sent
}

// typeCode types a draft of text, a code block opened by Shift+Enter on
// its fence, and code in it, the caret left at the end of the code.
func typeCode(t *testing.T, tt *ui.Tester, before, fence, code string) {
	t.Helper()
	typeDraft(t, tt, before)
	if before != "" {
		tt.Key(ui.Shift, ui.KeyEnter)
	}
	tt.Type(fence)
	tt.Key(ui.Shift, ui.KeyEnter)
	for i, line := range strings.Split(code, "\n") {
		if i > 0 {
			tt.Key(ui.Shift, ui.KeyEnter)
		}
		tt.Type(line)
	}
}

func TestComposerDraftIsEditorMarkdown(t *testing.T) {
	_, cs, tt, _ := composerSubmitFixture(t, "enter")
	typeCode(t, tt, "look:", "```go", "x := 1")
	tt.Frame()
	if want := "look:\n```go\nx := 1\n```"; cs.Draft.Peek() != want {
		t.Fatalf("Draft %q, want %q", cs.Draft.Peek(), want)
	}
	if got := draftValue(tt); got != "look:\nx := 1" {
		t.Fatalf("editor shows %q, the fences as a block", got)
	}
}

func TestComposerEnterOnFenceSends(t *testing.T) {
	_, _, tt, sent := composerSubmitFixture(t, "enter")
	typeDraft(t, tt, "```go")
	tt.Key(0, ui.KeyEnter)
	if len(*sent) != 1 || (*sent)[0] != "```go" {
		t.Fatalf("plain Enter on a fence must send, sent %q", *sent)
	}
}

func TestComposerCmdEnterSendsFromInsideCode(t *testing.T) {
	for _, mode := range []string{"enter", "cmd_enter"} {
		t.Run(mode, func(t *testing.T) {
			_, cs, tt, sent := composerSubmitFixture(t, mode)
			typeCode(t, tt, "look:", "```go", "x := 1")
			tt.Key(0, ui.KeyEnter)
			if len(*sent) != 0 {
				t.Fatalf("Enter in code sent %q", *sent)
			}
			tt.Type("y")
			tt.Key(ui.Cmd, ui.KeyEnter)
			if want := "look:\n```go\nx := 1\ny\n```"; len(*sent) != 1 || (*sent)[0] != want {
				t.Fatalf("Cmd+Enter in code sent %q, want %q", *sent, want)
			}
			if got := draftValue(tt); got != "" || cs.Draft.Peek() != "" {
				t.Fatalf("send left editor %q draft %q", got, cs.Draft.Peek())
			}
		})
	}
}

// Ctrl+Enter and Alt+Enter aren't code's keys: they neither edit the code
// nor send.
func TestComposerCtrlAltEnterInCodeUntouched(t *testing.T) {
	for _, mode := range []string{"enter", "cmd_enter"} {
		for _, m := range []ui.Modifiers{ui.Ctrl, ui.Alt} {
			_, cs, tt, sent := composerSubmitFixture(t, mode)
			typeCode(t, tt, "", "```go", "  x")
			tt.Key(m, ui.KeyEnter)
			tt.Frame()
			if cs.Draft.Peek() != "```go\n  x\n```" || len(*sent) != 0 {
				t.Fatalf("%s mods %v: draft %q sent %q", mode, m, cs.Draft.Peek(), *sent)
			}
		}
	}
}

// A send empties the editor: what is typed next is a draft of its own.
func TestComposerSendEmptiesEditor(t *testing.T) {
	_, cs, tt, sent := composerSubmitFixture(t, "enter")
	typeDraft(t, tt, "first")
	tt.Key(0, ui.KeyEnter)
	tt.Type("second")
	tt.Frame()
	if len(*sent) != 1 || (*sent)[0] != "first" || cs.Draft.Peek() != "second" {
		t.Fatalf("sent %q, draft %q", *sent, cs.Draft.Peek())
	}
}

// The app writes the draft as mentions, slash commands, suggestions and
// restored drafts do: the editor shows it, the caret at its end.
func TestComposerOutsideDraftShowsInEditor(t *testing.T) {
	_, cs, tt, _ := composerSubmitFixture(t, "enter")
	typeDraft(t, tt, "mine")
	cs.Draft.Set("a\n```py\nx\n```\nb")
	tt.Frame()
	if got := draftValue(tt); got != "a\nx\nb" {
		t.Fatalf("editor shows %q", got)
	}
	tt.Type("c")
	tt.Frame()
	if want := "a\n```py\nx\n```\nbc"; cs.Draft.Peek() != want {
		t.Fatalf("Draft %q, want %q", cs.Draft.Peek(), want)
	}
}

func TestComposerKeepDraftOnSubmit(t *testing.T) {
	_, cs, tt, sent := composerOptsFixture(t, func(o *composerOptions) { o.KeepDraftOnSubmit = true })
	typeDraft(t, tt, "keep me")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if len(*sent) != 1 || cs.Draft.Peek() != "keep me" || draftValue(tt) != "keep me" {
		t.Fatalf("sent %q, draft %q, editor %q", *sent, cs.Draft.Peek(), draftValue(tt))
	}
}

// Add to chat quotes into real quote paragraphs, a blank line before and
// after them (#154), and the reply typed after them sends outside the
// quote.
func TestComposerAddToChatQuotes(t *testing.T) {
	st, cs, tt, sent := composerSubmitFixture(t, "enter")
	typeDraft(t, tt, "see")
	st.AddToChat("", "the answer")
	applyChatQuotes(st, cs, "")
	tt.Frame()
	if cs.Draft.Peek() != "see\n\n> the answer\n\n" {
		t.Fatalf("Draft %q", cs.Draft.Peek())
	}
	if style := cs.editor.doc.Document().Text().ParagraphStyleAt(5); !style.Quote {
		t.Fatalf("quote isn't a quote paragraph: %+v", style)
	}
	if style := cs.editor.doc.Document().Text().ParagraphStyleAt(4); style.Quote {
		t.Fatalf("the blank line before the quote is in it: %+v", style)
	}
	tt.Type("my reply")
	tt.Key(0, ui.KeyEnter)
	if want := "see\n\n> the answer\n\nmy reply"; len(*sent) != 1 || (*sent)[0] != want {
		t.Fatalf("sent %q, want %q", *sent, want)
	}
}

func TestComposerEscapeStopsEmptyRun(t *testing.T) {
	stops := 0
	_, _, tt, _ := composerOptsFixture(t, func(o *composerOptions) {
		o.IsRunning = true
		o.OnStop = func() { stops++ }
		o.Placeholder = submitTestPlaceholder
	})
	typeDraft(t, tt, "x")
	tt.Key(0, ui.KeyEscape)
	if stops != 0 {
		t.Fatalf("Escape with a draft stopped the run")
	}
	tt.Key(0, ui.KeyBackspace)
	tt.Key(0, ui.KeyEscape)
	if stops != 1 {
		t.Fatalf("Escape in an empty composer stopped %d runs", stops)
	}
}

// A paste of Markdown makes its fences code blocks.
func TestComposerPasteMakesCodeBlocks(t *testing.T) {
	_, cs, tt, _ := composerSubmitFixture(t, "enter")
	typeDraft(t, tt, "")
	tt.SetClipboard("see\n```go\nx\n```")
	tt.Key(ui.Cmd, ui.KeyV)
	tt.Frame()
	if cs.Draft.Peek() != "see\n```go\nx\n```" || draftValue(tt) != "see\nx" {
		t.Fatalf("Draft %q, editor %q", cs.Draft.Peek(), draftValue(tt))
	}
}

func TestComposerFormattingAddsNoMarkup(t *testing.T) {
	_, cs, tt, _ := composerSubmitFixture(t, "enter")
	typeDraft(t, tt, "")
	tt.Key(ui.Cmd, ui.KeyB)
	tt.Key(ui.Cmd|ui.Alt, ui.Key1)
	tt.Type("plain")
	tt.Frame()
	if cs.Draft.Peek() != "plain" {
		t.Fatalf("Draft %q", cs.Draft.Peek())
	}
}

// What an input method composes isn't the draft until it is committed.
func TestComposerIMEComposition(t *testing.T) {
	_, cs, tt, sent := composerSubmitFixture(t, "enter")
	typeDraft(t, tt, "a")
	tt.Compose("ni", 2)
	tt.Frame()
	if cs.Draft.Peek() != "a" {
		t.Fatalf("composing went into the draft: %q", cs.Draft.Peek())
	}
	tt.Type("に")
	tt.Frame()
	if cs.Draft.Peek() != "aに" || len(*sent) != 0 {
		t.Fatalf("committed composition: draft %q sent %q", cs.Draft.Peek(), *sent)
	}
}

// The editor grows with its text from two lines to ten, then scrolls.
func TestComposerAutogrows(t *testing.T) {
	_, cs, tt, _ := composerOptsFixture(t, func(o *composerOptions) { o.IsHome = false })
	height := func(lines int) float32 {
		cs.Draft.Set(strings.TrimSuffix(strings.Repeat("line\n", lines), "\n"))
		tt.Frame()
		tt.Frame()
		info, ok := tt.AccessNamed(submitTestPlaceholder)
		if !ok {
			t.Fatalf("no composer")
		}
		return info.Bounds.H
	}
	h1, h2, h5, h10, h30 := height(1), height(2), height(5), height(10), height(30)
	if h1 != h2 || !(h2 < h5 && h5 < h10) || h30-h10 > 0.5 {
		t.Fatalf("heights by lines: 1 %v, 2 %v, 5 %v, 10 %v, 30 %v", h1, h2, h5, h10, h30)
	}
}

// An idle composer asks for no frames: the draft is synced from edits,
// not by polling. The caret blinks for half a minute after the last edit,
// then nothing renders.
func TestComposerIdleAsksNoFrames(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	cs := newComposerState()
	renders := 0
	tt := ui.NewTester(func() {
		c := ui.Current()
		renders++
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		renderComposer(st, cs, composerOptions{KeyPrefix: "idle", IsHome: true})
	}, 900, 500)
	typeCode(t, tt, "x", "```go", "y")
	tt.Advance(time.Minute)
	renders = 0
	tt.Advance(time.Minute)
	if renders != 0 {
		t.Fatalf("idle composer rendered %d times in a minute", renders)
	}
}

// A prose paragraph is styled by the draft's Markdown ranges at its place
// in the Markdown, past code blocks and quotes before it.
func TestComposerStyleSpans(t *testing.T) {
	doc := blockedit.New("```go\nx := 1\n```\n> q\n\nsay **hi** 👋 `x`")
	md := doc.Markdown()
	ranges := composerMarkdownRanges(md, testMDPal)
	starts := doc.MarkdownStarts()
	last := len(starts) - 1
	// The paragraph as richtext gives it, in two spans.
	spans := []ui.Span{{Text: "say **h"}, {Text: "i** 👋 `x`"}}
	got := composerStyleLooks(spans, ranges, starts[last])
	var text strings.Builder
	var weights strings.Builder
	for _, l := range got {
		text.WriteString(l.span.Text)
		for range []rune(l.span.Text) {
			if l.weight > 400 {
				weights.WriteByte('B')
			} else {
				weights.WriteByte('.')
			}
		}
	}
	if text.String() != "say **hi** 👋 `x`" {
		t.Fatalf("spans changed the text: %q", text.String())
	}
	if want := "......BB........"; weights.String() != want {
		t.Fatalf("weights %s, want %s", weights.String(), want)
	}
	// Code keeps its spans: it is styled as code, not as Markdown.
	if out := composerStyleLooks(spans, nil, 0); len(out) != len(spans) {
		t.Fatalf("no ranges changed the spans: %+v", out)
	}
}

// The editor's spans: each prose paragraph styled at its own place in the
// Markdown, past code, which isn't styled as Markdown.
func TestComposerSpansStyleProseOnly(t *testing.T) {
	doc := blockedit.New("```\n**x**\n```\n**b**")
	var md composerMarkdownCache
	var hl composerCodeHighlighter
	spans := composerSpanLooks(doc, &md, testMDPal, &hl, editor.DefaultTheme(ui.DarkTheme()))
	code := []ui.Span{{Text: "**x**"}}
	if got := spans(0, richtext.ParagraphStyle{CodeBlock: true}, code); len(got) != 1 || got[0].span.Text != code[0].Text || got[0].weight != 0 {
		t.Fatalf("code styled as Markdown: %+v", got)
	}
	got := spans(1, richtext.ParagraphStyle{}, []ui.Span{{Text: "**b**"}})
	var weights strings.Builder
	for _, l := range got {
		for range l.span.Text {
			if l.weight > 400 {
				weights.WriteByte('B')
			} else {
				weights.WriteByte('.')
			}
		}
	}
	if weights.String() != "..B.." {
		t.Fatalf("prose after code weighs %s, want ..B..", weights.String())
	}
}

// The app's write wins over the editor's edit before it, as a mention
// picked replaces the token typed, and edits after it go into Draft.
func TestComposerEditorAppWriteWins(t *testing.T) {
	_, cs, tt, _ := composerSubmitFixture(t, "enter")
	typeDraft(t, tt, "a")
	doc := cs.editor.doc
	doc.Document().Edit(func(ed *richtext.Edit) { ed.ReplaceString(1, 1, "b", richtext.Attributes{}) })
	cs.Draft.Set("app")
	tt.Frame()
	if cs.Draft.Peek() != "app" || doc.Markdown() != "app" {
		t.Fatalf("draft %q, editor %q", cs.Draft.Peek(), doc.Markdown())
	}
	doc.Document().Edit(func(ed *richtext.Edit) { ed.ReplaceString(3, 3, "!", richtext.Attributes{}) })
	tt.Frame()
	if cs.Draft.Peek() != "app!" {
		t.Fatalf("edit after the write: draft %q", cs.Draft.Peek())
	}
}

// PendingCaretEnd puts the caret at the end of an unchanged draft as the
// composer mounts again, as a thread's does with quotes drained into it.
func TestComposerPendingCaretEnd(t *testing.T) {
	st, cs, tt, sent := composerSubmitFixture(t, "enter")
	typeDraft(t, tt, "abc")
	tt.Key(ui.Cmd, ui.KeyLeft)
	tt.Frame()
	cs.PendingCaretEnd = true
	tt = ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		renderComposer(st, cs, composerOptions{KeyPrefix: "t2", IsHome: true, OnSubmit: func(text string) { *sent = append(*sent, text) }})
	}, 900, 500)
	tt.Frame()
	typeDraft(t, tt, "d")
	tt.Frame()
	if cs.Draft.Peek() != "abcd" {
		t.Fatalf("Draft %q", cs.Draft.Peek())
	}
}

// A Draft written while the composer was away goes into the editor as it
// mounts again.
func TestComposerTakesDraftWrittenAway(t *testing.T) {
	st, cs, tt, sent := composerSubmitFixture(t, "enter")
	typeDraft(t, tt, "old")
	tt.Frame()
	cs.Draft = ui.NewSignal("> quoted\n\n")
	tt = ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		renderComposer(st, cs, composerOptions{KeyPrefix: "t2", IsHome: true, OnSubmit: func(text string) { *sent = append(*sent, text) }})
	}, 900, 500)
	tt.Frame()
	if got := cs.editor.doc.Markdown(); got != "> quoted\n\n" {
		t.Fatalf("editor %q after the draft written away", got)
	}
}

// Keys read the editor as it is, not Draft as of the last frame: events
// can come between frames.
func TestComposerKeysReadEditsSinceFrame(t *testing.T) {
	_, cs, tt, sent := composerSubmitFixture(t, "enter")
	typeDraft(t, tt, "ab")
	edit := func(f func(e *richtext.Edit)) { cs.editor.doc.Document().Edit(f) }
	edit(func(e *richtext.Edit) { e.ReplaceString(2, 2, "c", richtext.Attributes{}) })
	tt.Key(0, ui.KeyEnter)
	if len(*sent) != 1 || (*sent)[0] != "abc" {
		t.Fatalf("sent %q, want the edit since the frame", *sent)
	}

	stops := 0
	_, cs, tt, _ = composerOptsFixture(t, func(o *composerOptions) {
		o.IsRunning = true
		o.OnStop = func() { stops++ }
		o.Placeholder = submitTestPlaceholder
	})
	typeDraft(t, tt, "x")
	edit = func(f func(e *richtext.Edit)) { cs.editor.doc.Document().Edit(f) }
	edit(func(e *richtext.Edit) { e.Replace(0, 1, richtext.Text{}) })
	tt.Key(0, ui.KeyEscape)
	if stops != 1 {
		t.Fatalf("Escape after the draft was emptied since the frame stopped %d runs", stops)
	}
}

// In the cmd_enter mode, plain Enter breaks the line and Cmd+Enter sends.
func TestComposerCmdEnterModeEnterBreaksLine(t *testing.T) {
	_, cs, tt, sent := composerSubmitFixture(t, "cmd_enter")
	typeDraft(t, tt, "a")
	tt.Key(0, ui.KeyEnter)
	tt.Type("b")
	tt.Frame()
	if len(*sent) != 0 || cs.Draft.Peek() != "a\nb" {
		t.Fatalf("sent %q, draft %q", *sent, cs.Draft.Peek())
	}
	tt.Key(ui.Cmd, ui.KeyEnter)
	if len(*sent) != 1 || (*sent)[0] != "a\nb" {
		t.Fatalf("Cmd+Enter sent %q", *sent)
	}
}

// The composer's own keys beat the window's shortcuts: Enter sends over
// a window Enter. Its typing is left to the input method, so on macOS
// (typeKey) the text comes; window shortcuts on typing keys are gated
// on its focus by their owners (TestClarifyHotkeysYieldToFocusedComposer).
func TestComposerKeysBeatWindowShortcuts(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	cs := newComposerState()
	var sent []string
	shortcuts := 0
	tt := ui.NewTester(macRoot(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		ui.Shortcut(0, ui.KeyEnter, func() { shortcuts++ })
		renderComposer(st, cs, composerOptions{KeyPrefix: "sc", IsHome: true, OnSubmit: func(s string) { sent = append(sent, s) }})
	}), 900, 500)
	typeDraft(t, tt, "hello")
	typeKey(tt, 0, ui.KeyA, "a")
	typeKey(tt, ui.Shift, ui.KeyB, "B")
	tt.Key(0, ui.KeyEnter)
	if shortcuts != 0 || len(sent) != 1 || sent[0] != "helloaB" {
		t.Fatalf("shortcuts fired %d, sent %q", shortcuts, sent)
	}
}

// A send empties the draft for good: undo doesn't bring the sent text
// back to send twice. A draft restored has no history either.
func TestComposerUndoAfterSend(t *testing.T) {
	_, cs, tt, sent := composerSubmitFixture(t, "enter")
	typeDraft(t, tt, "x")
	tt.Key(0, ui.KeyEnter)
	tt.Key(ui.Cmd, ui.KeyZ)
	tt.Frame()
	if cs.Draft.Peek() != "" {
		t.Fatalf("undo after send brought back %q", cs.Draft.Peek())
	}
	tt.Key(0, ui.KeyEnter)
	if len(*sent) != 1 {
		t.Fatalf("sent %q", *sent)
	}
	cs.resetDraft("restored")
	tt.Frame()
	tt.Key(ui.Cmd, ui.KeyZ)
	tt.Frame()
	if cs.Draft.Peek() != "restored" {
		t.Fatalf("undo after a restore gave %q", cs.Draft.Peek())
	}
}

// A mention picked is one step of undo, the typing before it kept.
func TestComposerAppWriteIsOneUndoStep(t *testing.T) {
	_, cs, tt, _ := composerSubmitFixture(t, "enter")
	typeDraft(t, tt, "see @rea")
	d := cs.Draft.Peek()
	replaceTrailingToken(&d, "@README.md ")
	cs.Draft.Set(d)
	tt.Frame()
	tt.Key(ui.Cmd, ui.KeyZ)
	tt.Frame()
	if cs.Draft.Peek() != "see @rea" {
		t.Fatalf("undo of the mention gave %q", cs.Draft.Peek())
	}
}

// Quotes go after the edits since the last frame, not over them.
func TestComposerQuoteKeepsEditsSinceFrame(t *testing.T) {
	st, cs, tt, _ := composerSubmitFixture(t, "enter")
	typeDraft(t, tt, "ab")
	cs.editor.doc.Document().Edit(func(e *richtext.Edit) { e.ReplaceString(2, 2, "c", richtext.Attributes{}) })
	st.AddToChat("", "q")
	applyChatQuotes(st, cs, "")
	tt.Frame()
	if cs.Draft.Peek() != "abc\n\n> q\n\n" {
		t.Fatalf("Draft %q", cs.Draft.Peek())
	}
}

// The buttons send the editor as it is when they run: an edit made right
// before, with no frame between, is in what is sent.
func TestComposerSendButtonReadsEditsSinceBuild(t *testing.T) {
	_, cs, tt, sent := composerSubmitFixture(t, "enter")
	typeDraft(t, tt, "go")
	tt.Frame()
	doc := cs.editor.doc
	n := doc.Document().Text().Len()
	doc.Document().Edit(func(e *richtext.Edit) { e.ReplaceString(n, n, "!", richtext.Attributes{}) })
	if err := tt.Click("Send"); err != nil {
		t.Fatalf("click Send: %v", err)
	}
	if len(*sent) != 1 || (*sent)[0] != "go!" {
		t.Fatalf("sent %q, want go!", *sent)
	}
}

// A mention picked goes into the editor as it is when the pick runs: an
// edit made right before, with no frame between, stays.
func TestComposerMentionPickKeepsEditsSinceBuild(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	st.Projects = []protocol.Project{{ID: "p1", Name: "alpha"}}
	cs := newComposerState()
	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		renderComposer(st, cs, composerOptions{KeyPrefix: "men", IsHome: true})
	}, 900, 500)
	typeDraft(t, tt, "see @al")
	tt.Frame()
	cs.editor.doc.Document().Edit(func(e *richtext.Edit) { e.ReplaceString(0, 0, "X", richtext.Attributes{}) })
	if err := tt.Click("Mention alpha"); err != nil {
		t.Fatalf("pick: %v", err)
	}
	tt.Frame()
	if want := "Xsee @alpha "; cs.Draft.Peek() != want {
		t.Fatalf("Draft %q, want %q", cs.Draft.Peek(), want)
	}
}

// An Add to chat quote of paragraphs is one quote, its blank lines its
// own, and the reply after it.
func TestComposerQuoteOfParagraphsIsOneQuote(t *testing.T) {
	st, cs, tt, sent := composerSubmitFixture(t, "enter")
	typeDraft(t, tt, "")
	st.AddToChat("", "one\n\ntwo")
	applyChatQuotes(st, cs, "")
	tt.Frame()
	tt.Type("reply")
	tt.Key(0, ui.KeyEnter)
	if want := "> one\n>\n> two\n\nreply"; len(*sent) != 1 || (*sent)[0] != want {
		t.Fatalf("sent %q, want %q", *sent, want)
	}
}

// A card's language button shows only inside the editor's view: scrolled
// up past it, its header goes with the card's top, not over what is
// above the editor.
func TestComposerCodeHeaderClippedToView(t *testing.T) {
	_, cs, tt, _ := composerOptsFixture(t, func(o *composerOptions) { o.IsHome = false })
	typeDraft(t, tt, "")
	cs.Draft.Set("```go\n" + strings.Repeat("x := 1\n", 40) + "```")
	tt.Frame()
	tt.Frame()
	ed, _ := tt.AccessNamed(submitTestPlaceholder)
	clicked := 0
	// Access bounds aren't clipped: a click on the button's part above
	// the editor, where it would show unclipped, mustn't reach it.
	check := func(when string) {
		t.Helper()
		btn, ok := tt.AccessNamed("Code language: Go")
		if !ok || btn.Bounds.Y+1 >= ed.Bounds.Y {
			return
		}
		tt.ClickAt(ui.Point{X: btn.Bounds.X + btn.Bounds.W/2, Y: btn.Bounds.Y + 1})
		if _, open := tt.AccessNamed("Search languages"); open {
			t.Fatalf("%s: the language button answered at y %v, above the editor at y %v", when, btn.Bounds.Y+1, ed.Bounds.Y)
		}
		clicked++
	}
	check("caret at the end")
	for _, dy := range []float32{-1000, 15, 15, 15} {
		tt.Wheel(ui.Point{X: ed.Bounds.X + 50, Y: ed.Bounds.Y + 50}, 0, dy, false, 0)
		tt.Frame()
		check(fmt.Sprintf("after a wheel of %v", dy))
	}
	if clicked == 0 {
		t.Fatalf("the header never scrolled above the editor")
	}
}

// A send empties the editor then and there: what is typed after it,
// before the next frame, is the new draft, not lost to the empty one.
func TestComposerTypingAfterSendStays(t *testing.T) {
	_, cs, tt, sent := composerSubmitFixture(t, "enter")
	typeDraft(t, tt, "msg")
	tt.Key(0, ui.KeyEnter)
	if len(*sent) != 1 || (*sent)[0] != "msg" {
		t.Fatalf("sent %q", *sent)
	}
	// A send as the frame's event handler does it, and a key typed
	// before the frame after it.
	cs.Draft.Set("second")
	tt.Frame()
	cs.resetDraft("")
	cs.editor.doc.Document().Edit(func(e *richtext.Edit) { e.ReplaceString(0, 0, "n", richtext.Attributes{}) })
	tt.Frame()
	if cs.Draft.Peek() != "n" {
		t.Fatalf("draft %q, want the n typed after the send", cs.Draft.Peek())
	}
}

// A long block scrolled in the editor stays in the editor's view: no line
// of it paints in the room above the editor, over the composer's edge and
// what is behind it.
func TestComposerScrolledCodeStaysInView(t *testing.T) {
	for _, home := range []bool{false, true} {
		t.Run(fmt.Sprintf("home=%v", home), func(t *testing.T) { testScrolledCodeStaysInView(t, home) })
	}
}

func testScrolledCodeStaysInView(t *testing.T, home bool) {
	st := state.NewAppState(nil)
	cs := newComposerState()
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Justify(s.End)).Children(func() {
			renderComposer(st, cs, composerOptions{KeyPrefix: "ov", IsHome: home, Placeholder: submitTestPlaceholder, OnSubmit: func(string) {}})
		})
	}, 700, 600)
	tt.Frame()
	if err := tt.Click(submitTestPlaceholder); err != nil {
		t.Fatal(err)
	}
	tt.SetClipboard("```csharp\n" + strings.Repeat("string name = \"Alex\";\n", 14) + "```\n")
	tt.Key(ui.Cmd, ui.KeyV)
	tt.Frame()
	ed, _ := tt.AccessNamed(submitTestPlaceholder)
	if ed.Bounds.H < 9*composerLineHeight || ed.Bounds.H > 10*composerLineHeight+1 {
		t.Fatalf("editor %v tall, not at its cap", ed.Bounds.H)
	}
	if caret, ok := tt.TextCaret(); !ok || caret.Y < ed.Bounds.Y || caret.Y+caret.H > ed.Bounds.Y+ed.Bounds.H+0.5 {
		t.Fatalf("caret %+v (%v) out of the editor %+v", caret, ok, ed.Bounds)
	}
	// Scrolled to the caret at the end, then a little up: both cut lines
	// at the view's top.
	// Up a little from the end, then from the top down a little, as the
	// user scrolled a pasted snippet.
	for i, dy := range []float32{0, -7, -13, -1000, 9, 15, 15} {
		if i > 0 {
			tt.Wheel(ui.Point{X: ed.Bounds.X + 50, Y: ed.Bounds.Y + 50}, 0, dy, false, 0)
			tt.Frame()
		}
		img := tt.Image()
		s := float32(img.Bounds().Dx()) / 700
		// The composer's room above the editor, from below its edge to
		// the editor's top: one color, the composer's, without text.
		top, bottom := int((ed.Bounds.Y-composerTextPadTop+3)*s), int(ed.Bounds.Y*s)-1
		want := img.RGBAAt(int((ed.Bounds.X+2)*s), top)
		for y := top; y <= bottom; y++ {
			for x := int(ed.Bounds.X * s); x < int((ed.Bounds.X+300)*s); x++ {
				if got := img.RGBAAt(x, y); got != want {
					t.Fatalf("wheel %v: %v painted at (%d, %d) above the editor at y %v, the room's color %v", dy, got, x, y, ed.Bounds.Y, want)
				}
			}
		}
	}
	// The wheel still reaches the block's top, its header in view.
	tt.Wheel(ui.Point{X: ed.Bounds.X + 50, Y: ed.Bounds.Y + 50}, 0, -1000, false, 0)
	tt.Frame()
	if boxes := cs.editor.doc.Document().VisibleParagraphs(); len(boxes) == 0 || boxes[0].Index != 0 {
		t.Fatalf("scrolled up, the first line isn't in view: %+v", boxes)
	}
	if _, ok := tt.AccessNamed("Code language: C#"); !ok {
		t.Fatalf("scrolled up, no language button")
	}
}

// A block pasted into an empty composer has a line above it for the
// asking: Up on its first line, and what is typed there sends before it.
func TestComposerArrowUpAboveLeadingBlock(t *testing.T) {
	_, cs, tt, sent := composerSubmitFixture(t, "enter")
	typeDraft(t, tt, "")
	tt.SetClipboard("```csharp\nstring name = \"Alex\";\nvar x = 1;\n```")
	tt.Key(ui.Cmd, ui.KeyV)
	tt.Frame()
	cs.editor.doc.Document().SetSelection(0, 0) // the start of "string name"
	tt.Frame()
	tt.Key(0, ui.KeyUp)
	tt.Type("above")
	tt.Key(0, ui.KeyEnter)
	if want := "above\n```csharp\nstring name = \"Alex\";\nvar x = 1;\n```"; len(*sent) != 1 || (*sent)[0] != want {
		t.Fatalf("sent %q, want %q", *sent, want)
	}
}

// keyLeft is set as a key pressed reaches a macRoot, nothing with the
// focus having taken it.
var keyLeft bool

// macRoot puts a test's content under an element seeing the keys what
// has the focus leaves, for typeKey.
func macRoot(fn func()) func() {
	return func() {
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).
			OnKey(func(ui.KeyEvent) bool { keyLeft = true; return false }).
			Children(fn)
	}
}

// typeKey presses key with mods and types its text as macOS does: a key
// the focused content took (KeyPressed Handled) never reaches the input
// method, so its text never comes. The Tester sends the two apart, so it
// can't see that alone. Needs the content under macRoot.
func typeKey(tt *ui.Tester, mods ui.Modifiers, key ui.Key, text string) {
	keyLeft = false
	tt.KeyPress(mods, key)
	if keyLeft {
		tt.Type(text)
	}
	tt.KeyRelease(mods, key)
}

// A placeholder changing under a draft, as a run ends or starts, leaves
// the editor as it is: made anew it would drop a composition, the
// scroll and a drag. With the draft empty the placeholder follows.
func TestComposerEditorKeptAsPlaceholderChangesUnderDraft(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	cs := newComposerState()
	running := ui.NewSignal(false)
	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		renderComposer(st, cs, composerOptions{KeyPrefix: "ph", ThreadID: "th-ph", IsRunningFn: running.Get, OnSubmit: func(string) {}})
	}, 900, 500)
	idle := submitTestPlaceholder
	if err := tt.Click(idle); err != nil {
		t.Fatalf("focus composer: %v", err)
	}
	tt.Type("half a thought")
	before := cs.Editor
	running.Set(true)
	tt.Frame()
	running.Set(false)
	tt.Frame()
	running.Set(true)
	tt.Frame()
	if cs.Editor != before {
		t.Fatal("the editor was made anew as the placeholder changed under a draft")
	}
	if !cs.Editor.Focused() || cs.Draft.Peek() != "half a thought" {
		t.Fatalf("focused %v, draft %q", cs.Editor.Focused(), cs.Draft.Peek())
	}
	cs.resetDraft("")
	tt.Frame()
	if _, ok := tt.AccessNamed(idle); ok {
		t.Fatalf("the empty draft's placeholder didn't follow the run: still %q", idle)
	}
}
