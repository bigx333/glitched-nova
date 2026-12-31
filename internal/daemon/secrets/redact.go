package secrets

import "glitched-nova/internal/redact"

// What hides secrets is in internal/redact, which the apps use too.
var (
	Redact       = redact.Text
	RedactStream = redact.Stream
	RedactCut    = redact.Cut
	RedactTail   = redact.Tail
	RedactJSON   = redact.JSON
	RedactPart   = redact.Part
	EndsIn       = redact.EndsIn
	JSONEndsIn   = redact.JSONEndsIn
	JSONEnds     = redact.JSONEnds
)
