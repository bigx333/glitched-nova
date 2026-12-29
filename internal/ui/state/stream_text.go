package state

import (
	"slices"

	"glitched-nova/internal/protocol"
)

// A streamed reply comes in pieces, and now and then as a whole in a list of
// messages. A list can be ahead of the pieces still on their way, and after a
// break of the link pieces are missing. Each piece says where in the text it
// belongs, so none is shown twice, and one that doesn't join on waits for a
// list that brings what is missing.

type textPart int

const (
	replyText textPart = iota
	replyReasoning
)

type textPiece struct {
	part   textPart
	offset int
	delta  string
}

// maxHeldText is how much of a reply waits for the text before it.
const maxHeldText = 256 << 10

func partOf(msg *protocol.Message, part textPart) *string {
	if part == replyReasoning {
		return &msg.Reasoning
	}
	return &msg.Text
}

// addTextPiece adds a piece to msg. Older hubs don't say where it belongs.
func (s *AppState) addTextPiece(threadID string, msg *protocol.Message, part textPart, delta string, offset *int) {
	text := partOf(msg, part)
	if offset == nil {
		*text += delta
		return
	}
	piece := textPiece{part, *offset, delta}
	if !joinPiece(text, piece) {
		if s.heldText == nil {
			s.heldText = make(map[string][]textPiece)
		}
		held := append(s.heldText[msg.ID], piece)
		size := 0
		for _, p := range held {
			size += len(p.delta)
		}
		for size > maxHeldText && len(held) > 1 {
			size -= len(held[0].delta)
			held = held[1:]
		}
		s.heldText[msg.ID] = held
		if len(held) == 1 {
			s.noteTextGap(threadID)
		}
		return
	}
	s.joinHeldText(threadID, msg)
}

// joinPiece adds what text doesn't have yet of a piece, and says whether the
// piece joins on.
func joinPiece(text *string, p textPiece) bool {
	have := len(*text)
	if p.offset > have {
		return false
	}
	if end := p.offset + len(p.delta); end > have {
		*text += p.delta[have-p.offset:]
	}
	return true
}

// joinHeldText adds the pieces of msg that waited, as far as they join on now.
func (s *AppState) joinHeldText(threadID string, msg *protocol.Message) {
	held := s.heldText[msg.ID]
	if len(held) == 0 {
		return
	}
	if msg.Status != "streaming" {
		delete(s.heldText, msg.ID) // it is whole
		return
	}
	held = slices.DeleteFunc(held, func(p textPiece) bool { return joinPiece(partOf(msg, p.part), p) })
	if len(held) == 0 {
		delete(s.heldText, msg.ID)
		return
	}
	s.heldText[msg.ID] = held
	s.noteTextGap(threadID)
}

// noteTextGap has an open chat read the thread's messages again.
func (s *AppState) noteTextGap(threadID string) {
	if s.textGaps == nil {
		s.textGaps = make(map[string]uint64)
	}
	s.textGaps[threadID]++
	s.TouchThreadMessages(threadID)
}

// TextGaps counts how often text of threadID turned out to be missing.
func (s *AppState) TextGaps(threadID string) uint64 { return s.textGaps[threadID] }
