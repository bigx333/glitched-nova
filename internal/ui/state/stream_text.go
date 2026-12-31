package state

import (
	"slices"
	"strings"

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

// heldText are the pieces of a reply that wait.
type heldText struct {
	pieces []textPiece
	// The gap in this part of the reply was told so often, with this much text
	// before it and this stream.
	told   int
	part   textPart
	have   int
	stream uint64
}

// maxGapTold is how often a chat reads its messages for the same missing text.
// The hub stores text within a second of sending it.
const maxGapTold = 5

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
			s.heldText = make(map[string]*heldText)
		}
		waits := s.heldText[msg.ID]
		if waits == nil {
			waits = &heldText{}
			s.heldText[msg.ID] = waits
		}
		held := append(waits.pieces, piece)
		size := 0
		for _, p := range held {
			size += len(p.delta)
		}
		for size > maxHeldText && len(held) > 1 {
			size -= len(held[0].delta)
			held = held[1:]
		}
		waits.pieces = held
		if len(held) == 1 {
			s.noteTextGap(threadID, msg)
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
	if held == nil {
		return
	}
	if msg.Status != "streaming" {
		delete(s.heldText, msg.ID) // it is whole
		return
	}
	held.pieces = slices.DeleteFunc(held.pieces, func(p textPiece) bool { return joinPiece(partOf(msg, p.part), p) })
	if len(held.pieces) == 0 {
		delete(s.heldText, msg.ID)
		return
	}
	s.noteTextGap(threadID, msg)
}

// noteTextGap has an open chat read the thread's messages again, unless that
// didn't help so far.
func (s *AppState) noteTextGap(threadID string, msg *protocol.Message) {
	held, stream := s.heldText[msg.ID], s.ThreadStreamSeq(threadID)
	part := held.pieces[0].part
	have := len(*partOf(msg, part))
	if held.part != part || held.have != have || held.stream != stream {
		held.told, held.part, held.have, held.stream = 0, part, have, stream
	}
	if held.told >= maxGapTold {
		return
	}
	held.told++
	s.ReadMessagesAgain(threadID)
}

// ReadMessagesAgain has an open chat read the thread's messages again, and
// another one when it opens.
func (s *AppState) ReadMessagesAgain(threadID string) {
	if s.textGaps == nil {
		s.textGaps = make(map[string]uint64)
	}
	s.textGaps[threadID]++
	s.TouchThreadMessages(threadID)
}

// TextGaps counts how often text of threadID turned out to be missing or wrong.
func (s *AppState) TextGaps(threadID string) uint64 { return s.textGaps[threadID] }

// replyRow is what the rows of a chat depend on in a reply that streams in.
type replyRow struct {
	id              string
	shows           bool // it streams in as a plain reply
	text, reasoning bool // it has some
}

func (s *AppState) replyRow(d *protocol.DeltaEvent) replyRow {
	var id string
	switch {
	case d.Kind == protocol.DeltaTextDelta && d.Text != nil:
		id = d.Text.MessageID
	case d.Kind == protocol.DeltaReasoningDelta && d.Reasoning != nil:
		id = d.Reasoning.MessageID
	default:
		return replyRow{}
	}
	m := s.replyOf(d.ThreadID, d.RunID, id)
	if m == nil {
		return replyRow{}
	}
	return replyRow{
		id:   m.ID,
		text: strings.TrimSpace(m.Text) != "", reasoning: strings.TrimSpace(m.Reasoning) != "",
		// The rows of errors and summaries have their text.
		shows: m.Role == protocol.RoleAssistant && m.Status == "streaming" &&
			!slices.ContainsFunc(m.Parts, func(pt protocol.ContentPart) bool { return pt.Type == "error" || pt.Type == protocol.PartCompact }),
	}
}
