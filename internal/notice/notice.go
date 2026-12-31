// Package notice says what the user is notified of, and under which title. The
// apps go by it for the notifications that they show themselves, and the hub for
// those that it pushes to phones.
package notice

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"

	"glitched-nova/internal/protocol"
)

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

// ThreadLink is what a tap on a notification about a thread opens. It is also
// the notification's ID, so a thread has one at most. hub is the phone's own ID
// for the hub.
func ThreadLink(threadID, hub string) string {
	link := url.URL{Scheme: "nova", Host: "thread", Path: "/" + threadID}
	if hub != "" {
		link.RawQuery = url.Values{"hub": {hub}}.Encode()
	}
	return link.String()
}

// PushLink is the ThreadLink of a notification that the hub sends. A thread has
// one at most of its questions, and one of the ends of its runs. So the app can
// remove the first once nothing waits for the user, whatever else came since.
func PushLink(threadID, hub string, asks bool) string {
	link := url.URL{Scheme: "nova", Host: "thread", Path: "/" + threadID}
	about := "run"
	if asks {
		about = "question"
	}
	link.RawQuery = url.Values{"hub": {hub}, "push": {about}}.Encode()
	return link.String()
}

// AppleID is the ID that a notification with a PushLink has on an iPhone, where
// Apple allows 64 bytes.
func AppleID(link string) string {
	sum := sha256.Sum256([]byte(link))
	return hex.EncodeToString(sum[:16])
}
