package redact

import (
	"encoding/json"
	"strings"
	"testing"
)

// A secret with quotes, slashes or & reads otherwise within JSON, and encoders
// differ in how they write it.
func TestSecretsWithinJSON(t *testing.T) {
	const secret = `pa"ss\wo<rd&12345`
	values := map[string]string{"KEY": secret}
	inner, _ := json.Marshal(map[string]string{"text": secret + " end"})
	odd := strings.ReplaceAll(string(inner), `\"ss`, `\u0022ss`)
	for _, in := range []string{string(inner), odd} {
		outer, _ := json.Marshal(map[string]string{"arguments_json": in})
		for _, s := range []string{in, string(outer)} {
			if got := string(JSON(json.RawMessage(s), values)); !json.Valid([]byte(got)) || !strings.Contains(got, "[KEY]") || strings.Contains(got, "12345") {
				t.Errorf("%s reads %s", s, got)
			}
		}
	}
}
