package workspace

import (
	"strings"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/redact"
)

// withoutKeys hides the keys of server in err. A server may repeat them in its
// stderr or its answer, and the text is stored and shown in the apps.
func withoutKeys(server protocol.MCPServer, err error) error {
	if err == nil {
		return nil
	}
	text := redact.Cut(err.Error(), redact.MCPKeys(server))
	if text == err.Error() {
		return err
	}
	return &cleanError{text, err}
}

// cleanError says text for err.
type cleanError struct {
	text string
	err  error
}

func (e *cleanError) Error() string { return e.text }
func (e *cleanError) Unwrap() error { return e.err }

// maxMCPError is how much of a server's own words goes into an error.
const maxMCPError = 16 << 10

// cutMCPError shortens what a server said, with "..." for the rest, which tells
// withoutKeys that the cut may have gone through a key.
func cutMCPError(said []byte) string {
	if len(said) >= maxMCPError {
		return string(said[:maxMCPError]) + "..."
	}
	return strings.TrimSpace(string(said))
}
