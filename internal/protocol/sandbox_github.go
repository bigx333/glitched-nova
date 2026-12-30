package protocol

import "time"

// CapabilitySandboxGitHub is advertised by a sandbox daemon that asks the hub
// for the GitHub login whenever git or gh needs it.
const CapabilitySandboxGitHub = "sandbox-github"

// CapabilityKeepLowerAccess is advertised by a daemon that knows
// ThreadUpdateParams.KeepLowerAccess.
const CapabilityKeepLowerAccess = "keep-lower-access"

// GitHubAccessState says whether managed sandboxes can use the hub's GitHub
// login, or why not.
type GitHubAccessState string

const (
	GitHubAccessReady     GitHubAccessState = "ready"
	GitHubAccessOff       GitHubAccessState = "off"        // The preference is off.
	GitHubAccessNoCLI     GitHubAccessState = "no_cli"     // gh was not found on the hub.
	GitHubAccessSignedOut GitHubAccessState = "signed_out" // gh has no github.com login.
	GitHubAccessTimeout   GitHubAccessState = "timeout"    // gh did not answer in time.
	GitHubAccessRejected  GitHubAccessState = "rejected"   // GitHub refused the login.
	GitHubAccessError     GitHubAccessState = "error"

	// A sandbox also reports these about its connection to the hub.
	GitHubAccessDisconnected GitHubAccessState = "disconnected"
	GitHubAccessUnsupported  GitHubAccessState = "unsupported" // The hub is too old.
)

// SandboxGitHubAccessParams asks for the state. Refresh asks gh again instead
// of answering from the last check.
type SandboxGitHubAccessParams struct {
	Refresh bool `json:"refresh,omitempty"`
}

// SandboxGitHubAccess is the hub's GitHub login as sandboxes can use it. It
// never holds the token.
type SandboxGitHubAccess struct {
	State GitHubAccessState `json:"state"`
	// Account is the github.com login name. Empty when GitHub could not be
	// asked for it.
	Account string `json:"account,omitempty"`
	// Message says what is wrong and Fix what to do about it. Both are empty
	// when State is ready.
	Message   string    `json:"message,omitempty"`
	Fix       string    `json:"fix,omitempty"`
	CheckedAt time.Time `json:"checkedAt,omitzero"`
}

// Same reports whether a and b say the same, whenever they were checked.
func (a SandboxGitHubAccess) Same(b SandboxGitHubAccess) bool {
	a.CheckedAt, b.CheckedAt = time.Time{}, time.Time{}
	return a == b
}
