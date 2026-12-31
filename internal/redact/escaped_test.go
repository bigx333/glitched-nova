package redact

import (
	"encoding/json"
	"strings"
	"testing"
)

// A secret with quotes, slashes or & reads otherwise within JSON.
func TestSecretsWithinJSON(t *testing.T) {
	const secret = `pa"ss\wo<rd&12345`
	values := map[string]string{"KEY": secret}
	inner, _ := json.Marshal(map[string]string{"text": secret + " end"})
	outer, _ := json.Marshal(map[string]string{"arguments_json": string(inner)})
	var plain strings.Builder
	enc := json.NewEncoder(&plain)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(map[string]string{"text": secret + " end"})
	for _, s := range []string{secret, string(inner), string(outer), plain.String()} {
		if got := Text(s, values); !strings.Contains(got, "[KEY]") || strings.Contains(got, "12345") {
			t.Errorf("%s reads %s", s, got)
		}
	}
	if got := string(JSON(outer, values)); !json.Valid([]byte(got)) || strings.Contains(got, "12345") {
		t.Errorf("JSON in JSON reads %s", got)
	}
	// While it comes in, the beginning of one is held back.
	whole := `{"command":"login ` + escaped(secret, false) + `"}`
	for i := range whole {
		if shown, _ := Stream(whole[:i], values, false); strings.Contains(shown, `pa\"`) {
			t.Fatalf("shows %s", shown)
		}
	}
}
