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
		`{"a":"made\"up_","a":"x"}`:               true, // A parser keeps only the last.
		`{"a":"abcdef"}`:                          false,
		``:                                        false,
	} {
		if got := JSONEndsIn(json.RawMessage(in), vals); got != want {
			t.Errorf("%s: %v", in, got)
		}
	}
}

// A value that is a part of another one must not leave the beginning of that.
func TestCutWithinOverlappingSecrets(t *testing.T) {
	vals := map[string]string{"LONG": "frag123-ABCtailXYZ", "SHORT": "ABCtailX"}
	if got := Cut("Run frag123-ABCtailX...", vals); got != "Run [LONG]..." {
		t.Error(got)
	}
	if got := Cut("Run ABCtailX and frag1...", vals); got != "Run [SHORT] and frag1..." {
		t.Error(got)
	}
}
