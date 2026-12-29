package protocol

import (
	"strconv"
	"strings"
)

// IsCrewSuccessNotification reports whether it is the card for crew runs that
// all completed. The Captain acts on those reports, so the user is not shown
// the card. The engine writes these titles; agents cannot choose one.
func IsCrewSuccessNotification(it TurnItem) bool {
	if it.Kind != TurnItemKindNotification || it.Phase == TurnPhaseFailed {
		return false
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
