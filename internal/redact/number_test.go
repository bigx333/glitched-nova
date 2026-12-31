package redact

import (
	"encoding/json"
	"testing"
)

func TestJSONHidesNumbers(t *testing.T) {
	got := JSON(json.RawMessage(`{"n":904177231186,"in":[-904177231186,1.50],"other":42}`), map[string]string{"CODE": "904177231186"})
	if want := `{"in":["-[CODE]",1.50],"n":"[CODE]","other":42}`; string(got) != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// A parser keeps only the last value of a key, so the first one needs a look too.
func TestJSONWithTheSameKeyTwice(t *testing.T) {
	vals := map[string]string{"KEY": "made_up_value"}
	for in, want := range map[string]string{
		`{"a":"made_up_value","a":"x"}`:             `{"a":"x"}`,
		`{"a":{"b":["made_up_value"]},"a":1}`:       `{"a":1}`,
		`{"a":"{\"b\":\"made_up_value\",\"b\":2}"}`: `{"a":"{\"b\":2}"}`,
		`{"a":"x","a": "y"}`:                        `{"a":"x","a": "y"}`,
	} {
		if got := string(JSON(json.RawMessage(in), vals)); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}
