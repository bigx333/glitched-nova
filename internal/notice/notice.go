// Package notice says what the user is notified of, and under which title. The
// apps go by it for the notifications that they show themselves, and the hub for
// those that it pushes to phones.
package notice

import "glitched-nova/internal/protocol"

// NeedsInput is the title for a request that waits for the user.
const NeedsInput = "Nova needs your input"

// RunEnd returns the title for the end of a run. ok is false if the user isn't
// told of it: they stopped it, or it is crew that merely finished, which its
// Captain hears of.
func RunEnd(status protocol.RunStatus, crew bool) (title string, ok bool) {
	switch status {
	case protocol.RunStatusCompleted:
		return "Turn completed", !crew
	case protocol.RunStatusFailed:
		return "Run failed", true
	}
	return "", false
}

// IsCrew reports whether a thread works for another one. listed says that a
// Captain lists it as its crew, which the thread itself may not know.
func IsCrew(th protocol.Thread, listed bool) bool {
	return th.Kind != protocol.ThreadKindCaptain &&
		(listed || th.Kind == protocol.ThreadKindSubagent || th.ParentThreadID != "" || th.CaptainID != "")
}
