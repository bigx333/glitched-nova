package thread

import (
	"os"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui/markdown/parser"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func TestApplyChatQuotesDrainsIntoDraft(t *testing.T) {
	st := state.NewAppState(nil)
	cs := newComposerState()
	cs.Draft.Set("see below")

	if applyChatQuotes(st, cs, "t1") {
		t.Fatal("applyChatQuotes reported a change with nothing queued")
	}

	st.AddToChat("t1", "first\n\nsecond")
	st.AddToChat("t1", "third")
	st.AddToChat("t2", "elsewhere")

	if !applyChatQuotes(st, cs, "t1") {
		t.Fatal("applyChatQuotes reported no change")
	}
	want := "see below\n\n> first\n>\n> second\n\n> third\n\n"
	if got := cs.Draft.Peek(); got != want {
		t.Fatalf("Draft = %q, want %q", got, want)
	}
	if !cs.PendingCaretEnd {
		t.Fatal("PendingCaretEnd not set")
	}
	if applyChatQuotes(st, cs, "t1") {
		t.Fatal("queue for t1 not drained")
	}
	if got := st.TakeChatQuotes("t2"); len(got) != 1 {
		t.Fatalf("t2 queue = %+v, want untouched", got)
	}
}

func TestApplyChatQuotesAttachesAnnotationsNotText(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	st := state.NewAppState(nil)
	cs := newComposerState()
	cs.Draft.Set("look:")
	png := []byte("\x89PNG\r\n\x1a\nfake")

	st.AddAnnotationToChat("t1", "browser-annotation-1", []byte(`{"kind":"browser-annotation","version":1}`), png)

	if !applyChatQuotes(st, cs, "t1") {
		t.Fatal("applyChatQuotes reported no change")
	}
	if got := cs.Draft.Peek(); got != "look:" {
		t.Fatalf("Draft = %q, want it untouched", got)
	}
	atts := cs.Attachments.Peek()
	if len(atts) != 2 {
		t.Fatalf("attachments = %+v, want the screenshot and the JSON", atts)
	}
	shot, ann := atts[0], atts[1]
	if shot.Filename != "browser-annotation-1.png" || ann.Filename != "browser-annotation-1"+protocol.AnnotationFileSuffix ||
		ann.MimeType != protocol.AnnotationMIME || ann.Card == nil {
		t.Fatalf("attachments = %+v", atts)
	}
	if data, err := os.ReadFile(shot.Path); err != nil || string(data) != string(png) {
		t.Fatalf("screenshot file = %q, %v", data, err)
	}
}

// A text quote queued with an annotation still goes into the draft by the
// blank-line rule; the annotation adds no text.
func TestApplyChatQuotesMixesAnnotationsAndQuotes(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	st := state.NewAppState(nil)
	cs := newComposerState()
	cs.Draft.Set("look:\n")
	st.AddAnnotationToChat("t1", "browser-annotation-2", []byte(`{"kind":"browser-annotation","version":1}`), []byte("\x89PNG\r\n\x1a\nfake"))
	st.AddToChat("t1", "note")

	applyChatQuotes(st, cs, "t1")
	if want := "look:\n\n> note\n\n"; cs.Draft.Peek() != want {
		t.Fatalf("Draft = %q, want %q", cs.Draft.Peek(), want)
	}
	if atts := cs.Attachments.Peek(); len(atts) != 2 {
		t.Fatalf("attachments = %+v, want the annotation's two files", atts)
	}
}

// TestChatQuoteReplyRendersOutsideQuote types a reply after Add to chat
// quotes and parses the sent text the way the timeline renders a user
// message: the reply must be a top-level paragraph, not part of a quote.
func TestChatQuoteReplyRendersOutsideQuote(t *testing.T) {
	cases := []struct {
		name, draft string
		quotes      []string
		wantQuotes  int
	}{
		{"empty draft", "", []string{"quoted text"}, 1},
		{"existing draft", "context first", []string{"quoted text"}, 1},
		{"draft ending in newline", "context first\n", []string{"quoted text"}, 1},
		{"two quotes", "", []string{"first\nmore", "second"}, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := state.NewAppState(nil)
			cs := newComposerState()
			cs.Draft.Set(tc.draft)
			for _, q := range tc.quotes {
				st.AddToChat("t1", q)
			}
			applyChatQuotes(st, cs, "t1")
			sent := state.UserMessageMarkdown(cs.Draft.Peek() + "my reply")

			doc := parser.New(parser.Default)
			doc.Set(sent)
			reply := strings.Index(sent, "my reply")
			quotes := 0
			for i := range doc.Children(0) {
				b := doc.Block(i)
				if b.Kind == parser.Quote {
					quotes++
					if b.Start <= reply && reply < b.End {
						t.Fatalf("reply is inside a quote:\n%s", sent)
					}
				}
			}
			if quotes != tc.wantQuotes {
				t.Fatalf("top-level quotes = %d, want %d:\n%s", quotes, tc.wantQuotes, sent)
			}
			last := -1
			for i := range doc.Children(0) {
				last = i
			}
			if b := doc.Block(last); b.Kind != parser.Paragraph || sent[b.Start:b.End] != "my reply" {
				t.Fatalf("last block = %v %q, want paragraph \"my reply\":\n%s", b.Kind, sent[b.Start:b.End], sent)
			}
		})
	}
}

// A provider that takes no images gets no screenshot, and the annotation's
// JSON names none: the card and the agent see no image that isn't there.
func TestApplyChatQuotesDropsTheScreenshotWithoutImageSupport(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	st := state.NewAppState(nil)
	st.Providers = []protocol.ProviderInfo{{ID: "text-only", Name: "Text only", Available: true}}
	cs := newComposerState()
	cs.ProviderID.Set("text-only")
	payload := `{"kind":"browser-annotation","version":1,"comment":"Make it red","screenshot":{"file":"browser-annotation-3.png","crop":{"x":0,"y":0,"width":1,"height":1}},"targets":[]}`
	st.AddAnnotationToChat("t1", "browser-annotation-3", []byte(payload), []byte("\x89PNG\r\n\x1a\nfake"))

	applyChatQuotes(st, cs, "t1")
	atts := cs.Attachments.Peek()
	if len(atts) != 1 || atts[0].Card == nil || atts[0].MimeType != protocol.AnnotationMIME {
		t.Fatalf("attachments = %+v, want the annotation's JSON alone", atts)
	}
	if atts[0].Card.Image != "" || atts[0].Card.Comment != "Make it red" {
		t.Fatalf("card = %+v, want no screenshot and the comment", *atts[0].Card)
	}
	data, err := os.ReadFile(atts[0].Path)
	if err != nil || strings.Contains(string(data), "screenshot") {
		t.Fatalf("attached JSON still names a screenshot (%v):\n%s", err, data)
	}
}
