package orchestrator

import (
	"strings"

	"glitched-nova/internal/protocol"
)

// textBlocks keeps the blocks of text that a provider sends within one
// message apart. An agent often says something, calls tools and goes on: those
// are blocks of their own, and without a break the last sentence of one runs
// into the first of the next. Pieces of one block join exactly as sent.
type textBlocks struct {
	block string // The provider's name for the block that streams.
	fresh bool   // The block has had no more than newlines so far.
}

// output is a piece of output that is about to be recorded.
type output struct {
	text  bool   // It is a piece of the reply's text.
	block string // The provider's name for its block, if it is text or reasoning.
	mid   bool   // Another block still streams; see provider.AgentEvent.MidBlock.
}

// midBlockLocked reports whether out comes in the middle of a block, where the
// message must not be split. Without names there is no telling where a block
// ends, so none of those hold a split back.
func (as *activeSession) midBlockLocked(out output) bool {
	return out.mid || out.block != "" && out.block == as.streamingBlock
}

// noteBlockLocked records the block that streams after a piece of text or
// reasoning.
func (as *activeSession) noteBlockLocked(out output, delta string, done bool) {
	switch {
	case out.mid:
	case done:
		as.streamingBlock = ""
	case delta != "":
		as.streamingBlock = out.block
	}
}

// next returns delta, a piece of the named block, with the newlines it needs
// in front to start a paragraph after the text so far, which is text and then
// held. A piece with no block named joins the one before it.
func (b *textBlocks) next(block, delta, text, held string) string {
	if block != "" && block != b.block {
		b.block, b.fresh = block, true
	}
	if !b.fresh {
		return delta
	}
	start := strings.TrimLeft(delta, "\r\n")
	if start == "" {
		return delta // The newlines count once the block's text comes.
	}
	b.fresh = false
	lead := delta[:len(delta)-len(start)]
	return lead + protocol.ParagraphGap(text+held+lead, start) + start
}
