package thread

import (
	"fmt"
	"strings"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// What the phone's contents of a chat share with the desktop's.

const (
	contentsMinUserMessages = 3 // a shorter chat has no contents
	contentsLabelMaxRunes   = 280
)

// ContentsRole is who wrote a message in the contents.
type ContentsRole uint8

const (
	ContentsUser ContentsRole = iota
	ContentsAgent
)

// ContentsItem is a message in the contents of a chat.
type ContentsItem struct {
	EntryIdx   int
	messageIdx int
	MessageID  string
	Role       ContentsRole
	Label      string
}

// CurrentLabel keeps a visible preview up to date without remaking the
// contents of the whole chat as the agent writes.
func (it ContentsItem) CurrentLabel(st *state.AppState, threadID string) string {
	if it.Role == ContentsAgent {
		st.TrackThreadRows(threadID)
		msgs := st.MessagesFor(threadID)
		if i := it.messageIdx; i >= 0 && i < len(msgs) && msgs[i].ID == it.MessageID && msgs[i].Status == "streaming" {
			st.TrackThreadMessages(threadID)
			return contentsLabel(msgs[i])
		}
	}
	return it.Label
}

// ChatContents lists the user and agent messages of the timeline in
// order, skipping tools, diffs, reasoning and agent messages without text.
func ChatContents(entries []timelineEntry, msgs []protocol.Message) []ContentsItem {
	return contentsLabels(nil).contents(entries, msgs)
}

// contentsLabels are the labels made before, by message. nil keeps none.
type contentsLabels map[string]struct{ text, label string }

func (l contentsLabels) of(m protocol.Message) string {
	if l == nil || m.ID == "" || strings.TrimSpace(m.Text) == "" { // the label is of its parts
		return contentsLabel(m)
	}
	made, ok := l[m.ID]
	if !ok || made.text != m.Text {
		made.text, made.label = m.Text, contentsLabel(m)
		l[m.ID] = made
	}
	return made.label
}

func (l contentsLabels) contents(entries []timelineEntry, msgs []protocol.Message) []ContentsItem {
	if len(l) > 2*len(msgs) {
		clear(l) // most are of messages that are gone
	}
	var items []ContentsItem
	last := -1 // A reply can have a row for each of its texts.
	for i, e := range entries {
		if e.Kind != entryUserMessage && e.Kind != entryAgentMessage {
			continue
		}
		if e.MessageIdx < 0 || e.MessageIdx >= len(msgs) {
			continue
		}
		if e.MessageIdx == last {
			continue
		}
		last = e.MessageIdx
		m := msgs[e.MessageIdx]
		label := l.of(m)
		role := ContentsUser
		if e.Kind == entryAgentMessage {
			role = ContentsAgent
			if label == "" {
				continue
			}
		}
		if label == "" {
			label = "Message"
		}
		items = append(items, ContentsItem{EntryIdx: i, messageIdx: e.MessageIdx, MessageID: m.ID, Role: role, Label: label})
	}
	return items
}

// contentsLabel is the message text with whitespace collapsed, or an
// attachment summary for attachment-only messages; empty when it has neither.
func contentsLabel(m protocol.Message) string {
	text := linkedMessagePreview(m.Text)
	if strings.TrimSpace(text) == "" {
		for _, part := range m.Parts {
			if part.Type == "text" && strings.TrimSpace(part.Text) != "" {
				text = part.Text
				break
			}
		}
	}
	if label := strings.Join(strings.Fields(text), " "); label != "" {
		if r := []rune(label); len(r) > contentsLabelMaxRunes {
			label = string(r[:contentsLabelMaxRunes]) + "…"
		}
		return label
	}
	images, files := 0, 0
	count := func(mime string) {
		if strings.HasPrefix(mime, "image/") {
			images++
		} else {
			files++
		}
	}
	if len(m.Attachments) > 0 {
		for _, a := range m.Attachments {
			count(a.MimeType)
		}
	} else {
		for _, part := range m.Parts {
			if part.Type == "attachment" {
				count(part.MimeType)
			}
		}
	}
	return contentsAttachmentLabel(images, files)
}

func contentsAttachmentLabel(images, files int) string {
	switch total := images + files; {
	case total == 0:
		return ""
	case total == 1 && images == 1:
		return "Image attachment"
	case total == 1:
		return "File attachment"
	default:
		return fmt.Sprintf("%d attachments", total)
	}
}

// HasContents reports whether a chat is long enough for contents.
func HasContents(items []ContentsItem) bool {
	return len(ContentsByRole(items, ContentsUser)) >= contentsMinUserMessages
}

// ActiveContents picks the item that marks the scroll position among items:
// the last message in view at the end of the timeline, else the first in
// view, else the last one above the viewport. It returns -1 when none fits.
func ActiveContents(items []ContentsItem, visFirst, visLast int, atEnd bool) int {
	firstIn, lastIn, above := -1, -1, -1
	for i, it := range items {
		switch {
		case it.EntryIdx < visFirst:
			above = i
		case it.EntryIdx <= visLast:
			if firstIn < 0 {
				firstIn = i
			}
			lastIn = i
		}
	}
	if atEnd && lastIn >= 0 {
		return lastIn
	}
	if firstIn >= 0 {
		return firstIn
	}
	return above
}

// NearestContents is the ID of the message of role that the active item is, or
// that is above it. It is "" without one.
func NearestContents(items []ContentsItem, active int, role ContentsRole) string {
	for i := min(active, len(items)-1); i >= 0; i-- {
		if items[i].Role == role {
			return items[i].MessageID
		}
	}
	return ""
}

// ContentsByRole returns the items of role.
func ContentsByRole(items []ContentsItem, role ContentsRole) []ContentsItem {
	var out []ContentsItem
	for _, it := range items {
		if it.Role == role {
			out = append(out, it)
		}
	}
	return out
}
