package protocol

import (
	"reflect"
	"testing"
)

func TestShownHidesSecretAnswers(t *testing.T) {
	res := RuntimeRequestResolution{Decision: "confirm", Answers: map[string][]string{"a": {"x"}, "b": {"y"}}}
	plain := RuntimeRequest{Questions: []ClarifyQuestion{{ID: "a"}, {ID: "b"}}}
	if got := plain.Shown(res); !reflect.DeepEqual(got, res) {
		t.Errorf("without a secret question: %+v", got)
	}
	secret := RuntimeRequest{Questions: []ClarifyQuestion{{ID: "a", Secret: true}}}
	if got := secret.Shown(RuntimeRequestResolution{Decision: "rejected", Note: "x", Answers: res.Answers}); !reflect.DeepEqual(got, RuntimeRequestResolution{Decision: "dismiss"}) {
		t.Errorf("dismissed: %+v", got)
	}
	for name, c := range map[string]struct {
		questions []ClarifyQuestion
		want      map[string][]string
	}{
		"one of two": {[]ClarifyQuestion{{ID: "a"}, {ID: "b", Secret: true}}, map[string][]string{"a": {"x"}, "b": {AnswerHidden}}},
		"same ID":    {[]ClarifyQuestion{{ID: "b", Secret: true}, {ID: "b"}}, map[string][]string{"b": {AnswerHidden}}},
	} {
		if got := (RuntimeRequest{Questions: c.questions}).Shown(res); !reflect.DeepEqual(got.Answers, c.want) {
			t.Errorf("%s: %+v", name, got.Answers)
		}
	}
}
