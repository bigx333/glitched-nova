package state

import (
	"errors"
	"testing"
)

func TestLostAnswerIsToldOnce(t *testing.T) {
	s := NewAppState(nil)
	for range 3 {
		s.AnswerDone(errors.New("offline"), func() {})
	}
	if len(s.Toasts) != 1 || s.Toasts[0].Title != AnswerLostTitle {
		t.Errorf("toasts: %+v", s.Toasts)
	}
}
