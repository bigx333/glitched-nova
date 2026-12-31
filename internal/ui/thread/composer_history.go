package thread

import (
	"strings"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// composerRecall is the sent message that Up brought back into the composer.
type composerRecall struct {
	id, text string
	version  uint64 // the document's, to tell if it was edited since
}

func (cs *composerState) recalled() bool {
	return cs.recall.id != "" && cs.recall.version == cs.editor.doc.Document().Version()
}

// sentText is what the user wrote in m, without the threads linked to it.
func sentText(m protocol.Message) string {
	if m.Role != protocol.RoleUser {
		return ""
	}
	_, body := protocol.SplitMessageLinkedThreads(m.Text)
	return strings.TrimSpace(body)
}

// recallKey brings back the message sent before the one that is back, or the
// last one into an empty draft, on Up, and goes the other way on Down. An edited
// message is a draft like any other, whose caret the arrows move.
func (cs *composerState) recallKey(st *state.AppState, threadID string, key ui.Key) bool {
	if st == nil || threadID == "" || key != ui.KeyUp && key != ui.KeyDown {
		return false
	}
	recalled := cs.recalled()
	if !cs.editor.caretAtEnd() || !recalled && (key == ui.KeyDown || cs.editor.doc.Markdown() != "") {
		return false
	}
	msgs := st.MessagesFor(threadID)
	at, step := len(msgs), -1
	if recalled {
		for i, m := range msgs {
			if m.ID == cs.recall.id {
				at = i
			}
		}
	}
	if key == ui.KeyDown {
		step = 1
	}
	for at += step; at >= 0 && at < len(msgs); at += step {
		text := sentText(msgs[at])
		if text == "" || recalled && text == cs.recall.text {
			continue // Sent twice in a row, it comes once.
		}
		cs.Draft.Set(text)
		ui.Flush()
		cs.recall = composerRecall{id: msgs[at].ID, text: text, version: cs.editor.doc.Document().Version()}
		cs.closeOffers() // The arrows go on here if it ends in a command or mention.
		return true
	}
	if key == ui.KeyDown {
		cs.recall = composerRecall{}
		cs.Draft.Set("")
		ui.Flush()
	}
	return recalled
}
