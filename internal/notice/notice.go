// Package notice says what the user is notified of, and in which words. The
// apps go by it for the notifications that they show themselves, and the hub for
// those that it pushes to phones.
package notice

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"strings"

	"github.com/egoist/mygo/ui/markdown/parser"

	"glitched-nova/internal/protocol"
)

// What a notification says of its thread. What the hub pushes says no more than
// this, as it goes through the servers of Google or Apple.
const (
	Finished    = "Finished"
	Failed      = "Failed"
	NeedsAnswer = "Needs your answer"
)

// RunEnd returns what to say of the end of a run. ok is false if the user isn't
// told of it: they stopped it, or it finished and wasn't theirs. If it isn't
// known whose it was, that goes by whether the thread is crew, which its Captain
// hears of.
func RunEnd(status protocol.RunStatus, by protocol.RunStarter, crew bool) (what string, ok bool) {
	switch status {
	case protocol.RunStatusCompleted:
		return Finished, by == protocol.RunByUser || by == "" && !crew
	case protocol.RunStatusFailed:
		return Failed, true
	}
	return "", false
}

// Text returns a notification with the thread's name as its title. Without a
// name, what happened is the title. detail replaces that in the body, if any.
func Text(thread, what, detail string) (title, body string) {
	if thread = strings.TrimSpace(thread); thread == "" {
		return what, detail
	}
	return thread, cmp.Or(detail, what)
}

// maxLine is how many characters of an answer or an error a notification has.
const maxLine = 200

// Line returns the first paragraph of Markdown as plain text on one line. A
// heading counts only if there is nothing else.
func Line(markdown string) string {
	d := parser.Parse(markdown)
	heading := ""
	for i := 1; i < d.Len(); i++ {
		var text string
		switch d.Block(i).Kind {
		case parser.Paragraph, parser.TableCell:
			text = parser.PlainText(d.Inlines(i))
		case parser.CodeBlock:
			text = d.Lines(i)
		case parser.Heading:
			heading = cmp.Or(heading, oneLine(parser.PlainText(d.Inlines(i))))
		}
		if text = oneLine(text); text != "" {
			return text
		}
	}
	return heading
}

func oneLine(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if r := []rune(text); len(r) > maxLine {
		return strings.TrimSpace(string(r[:maxLine-1])) + "…"
	}
	return text
}

// Error returns what to say of a run that failed with an error.
func Error(text string) string {
	if text = oneLine(text); text == "" {
		return Failed
	}
	return Failed + ": " + text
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
