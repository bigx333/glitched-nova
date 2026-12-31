package chat

import (
	"strings"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/theme"
)

// AnswersNote is what the card of answered questions calls the user's note.
const AnswersNote = "Your note"

// AnswersTitle is the title of the card of answered questions.
func AnswersTitle(c protocol.AskedCall) string {
	if len(c.Asked) == 1 {
		return "Your answer"
	}
	return "Your answers"
}

// AnswersStatus says in a word that the questions were dismissed, or "".
func AnswersStatus(c protocol.AskedCall) (string, theme.Tone) {
	if c.Dismissed {
		return "Dismissed", theme.ToneNeutral
	}
	return "", theme.ToneNeutral
}

// AnswerText is the answer to q in a card, and whether there is one.
func AnswerText(q protocol.AskedQuestion) (string, bool) {
	if len(q.Answers) == 0 {
		return "No answer", false
	}
	return strings.Join(q.Answers, "\n"), true
}
