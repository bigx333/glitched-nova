package redact

import (
	"encoding/json"
	"testing"
)

func TestJSONEndsIn(t *testing.T) {
	vals := map[string]string{"KEY": `made"up_value`, "PIN": "904177231186", "SHORT": "abcdefg"}
	for in, want := range map[string]bool{
		`{"a":"say made\"up","b":"x"}`:            true,
		`{"a":["x",{"made\"up_":1}]}`:             true,
		`{"n":90417723}`:                          true,
		`{"a":"{\"p\":\"made\\\"up\"}"}`:          true, // JSON in a text
		`"{\"p\":\"made\\\"up"`:                   true, // and cut
		`{"a":"made\"up it","b":"made\"","n":90}`: false,
		`{"a":"abcdef"}`:                          false,
		``:                                        false,
	} {
		if got := JSONEndsIn(json.RawMessage(in), vals); got != want {
			t.Errorf("%s: %v", in, got)
		}
	}
}
