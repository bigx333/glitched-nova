package orchestrator

import (
	"strings"

	"glitched-nova/internal/protocol"
)

// The parts of a turn are kept as they came: a call has its place in the
// message's text and reasoning, and each block of reasoning its place in the
// text. Text that is held back, as it may start a secret, counts as written:
// what is shown of it later may be a few bytes shorter or longer.

// maxSubagentText is how much is kept of a text that a subagent writes.
const maxSubagentText = 16 << 10

// textHereLocked returns how much of the message's text comes before out. What
// comes in the middle of a block goes before that block, not into a sentence.
func (as *activeSession) textHereLocked(out output) int {
	if out.mid {
		return as.textBlockAt
	}
	return as.assistantText.Len() + len(as.textRedactHeld)
}

// placeLocked returns where a call that is made now belongs.
func (as *activeSession) placeLocked(out output) *protocol.Place {
	return &protocol.Place{Text: as.textHereLocked(out), Thought: as.assistantReason.Len() + len(as.reasonRedactHeld)}
}

// noteThoughtLocked starts a block of reasoning if the agent has written text
// since the last one. Calls between two thoughts have places of their own.
func (as *activeSession) noteThoughtLocked(out output) {
	text := as.textHereLocked(out)
	if n := len(as.thoughts); n == 0 || as.thoughts[n-1].Text < text {
		as.thoughts = append(as.thoughts, protocol.Thought{At: as.assistantReason.Len() + len(as.reasonRedactHeld), Text: text})
	}
}

// cutText returns at most limit bytes of the start of s, and says so.
func cutText(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return strings.ToValidUTF8(s[:limit], "") + "…"
}
