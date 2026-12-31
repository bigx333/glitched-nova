package secrets

import "glitched-nova/internal/redact"

// What hides secrets is in internal/redact, which the apps use too.
var (
	Redact       = redact.Text
	RedactStream = redact.Stream
	RedactCut    = redact.Cut
	RedactTail   = redact.Tail
	RedactJSON   = redact.JSON
	RedactOutput = redact.Output
)
