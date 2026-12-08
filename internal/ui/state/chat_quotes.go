package state

import "strings"

// QuoteMarkdown turns text into a Markdown block quote: line endings are
// normalised, the text is trimmed, each line gets a "> " prefix and an empty
// line becomes ">". Empty text yields "".
func QuoteMarkdown(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			lines[i] = ">"
		} else {
			lines[i] = "> " + line
		}
	}
	return strings.Join(lines, "\n")
}

// AppendQuoteToDraft quotes text and appends it to draft. The block is
// followed by a blank line, and set off from a non-blank draft by one, so the
// caret lands on a fresh paragraph: a line typed straight after a "> " line
// would be a lazy continuation of the quote. The draft's trailing whitespace
// is dropped first so repeated adds don't pile up blank lines. Empty text
// leaves draft unchanged.
func AppendQuoteToDraft(draft, text string) string {
	block := QuoteMarkdown(text)
	if block == "" {
		return draft
	}
	draft = strings.TrimRight(draft, " \t\r\n")
	if draft == "" {
		return block + "\n\n"
	}
	return draft + "\n\n" + block + "\n\n"
}

// ChatQuote is content queued for a composer by AddToChat, quoted into
// its draft, or by AddAnnotationToChat, attached to it.
type ChatQuote struct {
	Text string
	// Annotation is a browser annotation's JSON, attached with Image, its
	// screenshot (a PNG, or nil), as files named Name: never draft text.
	Annotation []byte
	Image      []byte
	Name       string
}

// AddToChat queues text to be quoted into threadID's composer the next time
// its chat view renders, and brings that composer into view: the thread's
// Chat tab is activated and any maximised pane restored, when the thread has
// a workspace layout. An empty threadID targets the Home composer and
// navigates there when another route is showing.
func (s *AppState) AddToChat(threadID, text string) {
	if QuoteMarkdown(text) == "" {
		return
	}
	s.queueChat(threadID, ChatQuote{Text: text})
}

// AddAnnotationToChat is AddToChat for a browser annotation: its JSON and
// screenshot (a PNG, or nil) go to the composer as attachments named name,
// shown as a card, and the draft keeps only what the user types.
func (s *AppState) AddAnnotationToChat(threadID, name string, annotation, png []byte) {
	if len(annotation) == 0 {
		return
	}
	s.queueChat(threadID, ChatQuote{Annotation: annotation, Image: png, Name: name})
}

func (s *AppState) queueChat(threadID string, q ChatQuote) {
	if s == nil {
		return
	}
	if s.pendingChatQuotes == nil {
		s.pendingChatQuotes = make(map[string][]ChatQuote)
	}
	s.pendingChatQuotes[threadID] = append(s.pendingChatQuotes[threadID], q)
	// Wake the chat and Home views already showing, so they drain the quote.
	s.Touch(DomainMessages, DomainData)
	if threadID == "" {
		if s.ActiveRoute().Kind != RouteNew {
			s.Navigate(Route{Kind: RouteNew})
		}
		return
	}
	// Only a thread whose workspace is set up shows a composer to reveal;
	// don't create a layout for one that has none.
	if l, ok := s.Layouts[threadID]; ok && l != nil && l.Root != nil {
		s.OpenPaneTab(threadID, "", PaneTab{Kind: PaneChat})
	}
}

// TakeChatQuotes removes and returns the quotes queued for threadID ("" for
// the Home composer), oldest first.
func (s *AppState) TakeChatQuotes(threadID string) []ChatQuote {
	if s == nil {
		return nil
	}
	quotes := s.pendingChatQuotes[threadID]
	delete(s.pendingChatQuotes, threadID)
	return quotes
}
