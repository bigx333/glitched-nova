package orchestrator

import (
	"maps"
	"strings"

	"glitched-nova/internal/daemon/secrets"
	"glitched-nova/internal/protocol"
)

// The parts of a turn are kept as they came: a call has its place in the
// message's text and reasoning, and each block of reasoning its place in the
// text. Text that is held back, as it may start a secret, counts as it would be
// written if no more of it came.

// maxSubagentText is how much is kept of a text that a subagent writes.
const maxSubagentText = 16 << 10

// heldLen returns how long held is once it is written.
func heldLen(held string, redactVals map[string]string) int {
	if held == "" {
		return 0
	}
	return len(secrets.Redact(held, redactVals))
}

// textHereLocked returns how much of the message's text comes before out. What
// comes in the middle of a block goes before that block, not into a sentence.
func (as *activeSession) textHereLocked(out output, redactVals map[string]string) int {
	if out.mid {
		return as.textBlockAt
	}
	return as.assistantText.Len() + heldLen(as.textRedactHeld, redactVals)
}

// placeLocked returns where a call that is made now belongs.
func (as *activeSession) placeLocked(out output, redactVals map[string]string) *protocol.Place {
	return &protocol.Place{Text: as.textHereLocked(out, redactVals), Thought: as.assistantReason.Len() + heldLen(as.reasonRedactHeld, redactVals)}
}

// noteThoughtLocked starts a block of reasoning if the agent has written text
// since the last one. Calls between two thoughts have places of their own.
func (as *activeSession) noteThoughtLocked(out output, redactVals map[string]string) {
	text := as.textHereLocked(out, redactVals)
	if n := len(as.thoughts); n == 0 || as.thoughts[n-1].Text < text {
		as.thoughts = append(as.thoughts, protocol.Thought{At: as.assistantReason.Len() + heldLen(as.reasonRedactHeld, redactVals), Text: text})
	}
}

// dropOpenItemsLocked forgets the open calls of an earlier turn, except those of
// subagents that still work in the background.
func (as *activeSession) dropOpenItemsLocked() {
	if as.openItems == nil {
		as.openItems = make(map[string]*protocol.TurnItem)
	}
	maps.DeleteFunc(as.openItems, func(_ string, it *protocol.TurnItem) bool { return it.ParentID == "" })
}

// cutText returns at most limit bytes of the start of s, and says so.
func cutText(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return strings.ToValidUTF8(s[:limit], "") + "…"
}
