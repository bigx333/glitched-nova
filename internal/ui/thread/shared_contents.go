package thread

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"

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
	EntryIdx  int
	MessageID string
	Role      ContentsRole
	Label     string
}

// ChatContents lists the user and agent messages of the timeline in
// order, skipping tools, diffs, reasoning and agent messages without text.
func ChatContents(entries []timelineEntry, msgs []protocol.Message) []ContentsItem {
	var items []ContentsItem
	for i, e := range entries {
		if e.Kind != entryUserMessage && e.Kind != entryAgentMessage {
			continue
		}
		if e.MessageIdx < 0 || e.MessageIdx >= len(msgs) {
			continue
		}
		m := msgs[e.MessageIdx]
		label := contentsLabel(m)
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
		items = append(items, ContentsItem{EntryIdx: i, MessageID: m.ID, Role: role, Label: label})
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
	if label := contentsLine(text); label != "" {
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

// contentsLine is the start of text on one line. It reads no more of it.
func contentsLine(text string) string {
	var b strings.Builder
	n := 0
	for word := range strings.FieldsSeq(text) {
		if n > 0 {
			word = " " + word
		}
		for _, r := range word {
			if n++; n > contentsLabelMaxRunes {
				return b.String() + "…"
			}
			b.WriteRune(r)
		}
	}
	return b.String()
}

// LiveLabel is the label of the message in the contents that streams in, or
// zero. It is newer than that in the contents, which are made again only as the
// chat's rows change.
type LiveLabel struct{ MessageID, Label string }

// LiveContents returns the LiveLabel of a thread.
func LiveContents(st *state.AppState, threadID string) *ui.Memo[LiveLabel] {
	return ui.NewMemo(func() LiveLabel {
		st.TrackThreadMessages(threadID)
		msgs := st.MessagesFor(threadID)
		for i := len(msgs) - 1; i >= 0; i-- {
			if msgs[i].Role == protocol.RoleAssistant && msgs[i].Status == "streaming" {
				return LiveLabel{msgs[i].ID, contentsLabel(msgs[i])}
			}
		}
		return LiveLabel{}
	})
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
