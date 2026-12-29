package protocol

import (
	"strconv"
	"strings"
)

// IsQuietNotification reports whether the user is not shown the card it in the
// thread target: crew runs that all completed, and agent updates. The agent
// still gets them. An update that says needs_you asks the agent, not the user,
// who is asked with a request card. What the thread's own Captain or parent sends it are
// its instructions, and stay visible. The engine writes these titles; agents
// cannot choose one.
func IsQuietNotification(it TurnItem, target *Thread) bool {
	if it.Kind != TurnItemKindNotification || it.Phase == TurnPhaseFailed || target == nil {
		return false
	}
	if strings.HasPrefix(it.Title, "Agent update (working): ") || strings.HasPrefix(it.Title, "Agent update (final): ") ||
		strings.HasPrefix(it.Title, "Agent update (needs_you): ") {
		return it.SubThreadID == "" || it.SubThreadID != target.ParentThreadID && it.SubThreadID != target.CaptainID
	}
	if strings.HasPrefix(it.Title, "Crew completed: ") {
		return true
	}
	count, ok := strings.CutSuffix(it.Title, " crew runs completed")
	if !ok {
		return false
	}
	_, err := strconv.Atoi(count)
	return err == nil
}
