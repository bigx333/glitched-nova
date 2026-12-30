package secrets

import (
	"encoding/json"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/redact"
)

// What hides secrets is in internal/redact, which the apps use too.
var (
	Redact       = redact.Text
	RedactStream = redact.Stream
	RedactCut    = redact.Cut
	RedactTail   = redact.Tail
	RedactJSON   = redact.JSON
)

// RedactAnswer returns the answer res to a card without its credentials, and
// with values hidden wherever else they are in it. It is for all that is stored
// or shown of an answer.
func RedactAnswer(res protocol.RuntimeRequestResolution, values map[string]string) (out protocol.RuntimeRequestResolution) {
	res.EnvValues = nil
	raw, err := json.Marshal(res)
	if err != nil || json.Unmarshal(redact.JSON(raw, values), &out) != nil {
		return protocol.RuntimeRequestResolution{Decision: redact.Text(res.Decision, values)}
	}
	return out
}
