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
