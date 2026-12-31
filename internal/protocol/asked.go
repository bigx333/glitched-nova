package protocol

import (
	"bytes"
	"encoding/json"
	"strings"
)

// ToolAskUser is the tool with which Claude Code asks the user a question.
const ToolAskUser = "AskUserQuestion"

// AskedCall is what TurnItem.Meta keeps of questions that the user answered or
// dismissed, so that both can be read in the chat.
type AskedCall struct {
	Asked     []AskedQuestion `json:"askedUser"`
	Note      string          `json:"askedNote,omitempty"`
	Dismissed bool            `json:"askedDismissed,omitempty"`
}

// AskedQuestion is a question with its answers, as the user read them. It has
// none if the user left it out.
type AskedQuestion struct {
	Question string   `json:"question"`
	Answers  []string `json:"answers,omitempty"`
}

// AnswerItemID is the ID of the turn item that shows the answer to a request, if
// no call does, and AnswerMessageID that of the user message that takes the
// answer to the agent. A chat shows the message if it has both: the answer went
// out again, as the agent may not have got it from the call that waited for it.
func AnswerItemID(requestID string) string    { return answerItem + requestID }
func AnswerMessageID(requestID string) string { return "ans_" + requestID }

const answerItem = "answer_"

// AnswerMessageOf returns the ID of the message that shows what the item with
// the given ID does, or "".
func AnswerMessageOf(itemID string) string {
	if id, ok := strings.CutPrefix(itemID, answerItem); ok {
		return AnswerMessageID(id)
	}
	return ""
}

// AskedCall returns the questions that t asked and their answers, if any.
func (t TurnItem) AskedCall() (AskedCall, bool) {
	var c AskedCall
	if !bytes.Contains(t.Meta, []byte(`"askedUser"`)) || json.Unmarshal(t.Meta, &c) != nil {
		return AskedCall{}, false
	}
	return c, len(c.Asked) > 0
}

// Asked returns the questions of r with the answers in res.
func (r RuntimeRequest) Asked(res RuntimeRequestResolution) AskedCall {
	var c AskedCall
	switch strings.ToLower(strings.TrimSpace(res.Decision)) {
	case "dismiss", "later", "cancel", "deny", "rejected":
		c.Dismissed = true // The note is Nova's then.
	default:
		c.Note = strings.TrimSpace(res.Note)
	}
	about := strings.TrimSpace(r.Description)
	if about == "" {
		about = strings.TrimSpace(r.Title)
	}
	questions := r.Questions
	if len(questions) == 0 {
		// The card asks what the request is about, under an ID of its own.
		var said []string
		for _, vals := range res.Answers {
			said = append(said, vals...)
		}
		c.Asked = []AskedQuestion{{Question: about, Answers: said}}
		return c
	}
	for _, q := range questions {
		a := AskedQuestion{Question: strings.TrimSpace(q.Prompt)}
		if a.Question == "" {
			a.Question = about
		}
		if !c.Dismissed {
			a.Answers = q.Labels(res.Answers[q.ID])
		}
		c.Asked = append(c.Asked, a)
	}
	return c
}

// Labels returns the answers vals, IDs of options or the user's own words, as
// the user read them.
func (q ClarifyQuestion) Labels(vals []string) []string {
	var out []string
	for _, v := range vals {
		v = strings.TrimSpace(v)
		for _, o := range q.Options {
			if id, label := strings.TrimSpace(o.ID), strings.TrimSpace(o.Label); id != "" && id == v && label != "" {
				v = label
				break
			}
		}
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}
