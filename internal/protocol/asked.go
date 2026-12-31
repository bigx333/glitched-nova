package protocol

import (
	"bytes"
	"encoding/json"
	"slices"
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

// AnswerHidden is what everybody but the agent gets of a secret answer.
const AnswerHidden = "Answered (hidden)"

// AsksSecret reports whether a question of r has a secret answer.
func (r RuntimeRequest) AsksSecret() bool {
	return slices.ContainsFunc(r.Questions, func(q ClarifyQuestion) bool { return q.Secret })
}

// Shown is what may be stored, published and shown of res, the answer to r. If r
// asks for a secret, that is only what the other questions got: a client may
// have put the secret into any other text.
func (r RuntimeRequest) Shown(res RuntimeRequestResolution) RuntimeRequestResolution {
	if !r.AsksSecret() {
		return res
	}
	switch strings.ToLower(strings.TrimSpace(res.Decision)) {
	case "dismiss", "later", "cancel", "deny", "rejected":
		return RuntimeRequestResolution{Decision: "dismiss"}
	}
	out := RuntimeRequestResolution{Decision: "confirm"}
	if strings.TrimSpace(res.Note) != "" {
		out.Note = AnswerHidden
	}
	hidden := make(map[string]bool)
	for _, q := range r.Questions {
		hidden[q.ID] = hidden[q.ID] || q.Secret
	}
	for id, hide := range hidden {
		vals := res.Answers[id]
		if len(vals) == 0 {
			continue
		}
		if hide {
			vals = []string{AnswerHidden}
		}
		if out.Answers == nil {
			out.Answers = make(map[string][]string)
		}
		out.Answers[id] = vals
	}
	return out
}
