package state

import (
	"slices"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
)

// QuestionDraft is what the user has chosen so far on a card with questions. It
// stays while the chat is left, until the hub or the thread is gone.
type QuestionDraft struct {
	Step    *ui.Signal[int] // the question that shows
	answers map[string]*QuestionAnswer
}

// QuestionAnswer is the choice for one question.
type QuestionAnswer struct {
	Selected *ui.Signal[[]string] // IDs of options
	Other    *ui.Signal[string]   // the user's own words
	UseOther *ui.Signal[bool]
}

// QuestionDraft returns the choices on the card of req, for all views of it.
func (s *AppState) QuestionDraft(req protocol.RuntimeRequest) *QuestionDraft {
	e := s.MessageEdits(req.ThreadID)
	d := e.questions[req.Key()]
	if d == nil {
		if e.questions == nil {
			e.questions = make(map[string]*QuestionDraft)
		}
		d = &QuestionDraft{Step: ui.NewSignal(0), answers: make(map[string]*QuestionAnswer)}
		e.questions[req.Key()] = d
	}
	return d
}

// NewQuestionAnswer returns an empty choice. That for a secret question belongs
// to the view, which forgets it, instead of a QuestionDraft.
func NewQuestionAnswer() *QuestionAnswer {
	return &QuestionAnswer{Selected: ui.NewSignalFunc[[]string](nil, slices.Equal), Other: ui.NewSignal(""), UseOther: ui.NewSignal(false)}
}

// Answer returns the choice for the question with the given ID.
func (d *QuestionDraft) Answer(questionID string) *QuestionAnswer {
	a := d.answers[questionID]
	if a == nil {
		a = NewQuestionAnswer()
		d.answers[questionID] = a
	}
	return a
}
