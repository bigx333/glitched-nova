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

// AppendQuoteToDraft quotes text and appends it to draft, leaving a fresh
// line after the block for the reply. Empty text leaves draft unchanged.
func AppendQuoteToDraft(draft, text string) string {
	block := QuoteMarkdown(text)
	if block == "" {
		return draft
	}
	if draft == "" {
		return block + "\n"
	}
	return draft + "\n" + block + "\n"
}

// ChatQuote is content queued for a composer by AddToChat or
// AddBlockToChat.
type ChatQuote struct {
	Text string
	// Verbatim inserts Text as it is, not as a block quote.
	Verbatim bool
	// Images are PNGs to attach to the composer with Text.
	Images [][]byte
}

// AppendBlockToDraft appends block to draft as it is, leaving a fresh line
// after it, as AppendQuoteToDraft does for a quote.
func AppendBlockToDraft(draft, block string) string {
	block = strings.TrimSpace(block)
	if block == "" {
		return draft
	}
	if draft == "" {
		return block + "\n"
	}
	return draft + "\n" + block + "\n"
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

// AddBlockToChat is AddToChat for a block inserted as it is, such as a
// fenced block of structured context, with images (PNGs) to attach.
func (s *AppState) AddBlockToChat(threadID, block string, images ...[]byte) {
	if strings.TrimSpace(block) == "" {
		return
	}
	s.queueChat(threadID, ChatQuote{Text: strings.TrimSpace(block), Verbatim: true, Images: images})
}

func (s *AppState) queueChat(threadID string, q ChatQuote) {
	if s == nil {
		return
	}
	if s.pendingChatQuotes == nil {
		s.pendingChatQuotes = make(map[string][]ChatQuote)
	}
	s.pendingChatQuotes[threadID] = append(s.pendingChatQuotes[threadID], q)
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
