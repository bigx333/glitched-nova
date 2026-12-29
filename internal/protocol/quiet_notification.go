package protocol

import (
	"strconv"
	"strings"
)

// IsQuietNotification reports whether the user is not shown the card it in the
// thread target: crew runs that all completed, and routine updates sent up to
// a Captain or parent. The agent still gets them. What a thread's own Captain
// or parent sends it are its instructions, and stay visible, as does a message
// from a thread that does not report to target. find looks up a thread and is
// called only for routine updates. The engine writes these titles; agents
// cannot choose one.
func IsQuietNotification(it TurnItem, target string, find func(id string) (*Thread, bool)) bool {
	if it.Kind != TurnItemKindNotification || it.Phase == TurnPhaseFailed {
		return false
	}
	if strings.HasPrefix(it.Title, "Agent update (working): ") || strings.HasPrefix(it.Title, "Agent update (final): ") {
		to, ok := find(target)
		if !ok || it.SubThreadID != "" && (it.SubThreadID == to.ParentThreadID || it.SubThreadID == to.CaptainID) {
			return false
		}
		from, ok := find(it.SubThreadID)
		return !ok || from.ParentThreadID == target || from.CaptainID == target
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
