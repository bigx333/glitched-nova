package pages

import (
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"

	"context"
)

type githubAccessBackend struct {
	state.BaseBackend
	access protocol.SandboxGitHubAccess
	err    error
}

func (b *githubAccessBackend) Call(_ context.Context, method string, _, out any) error {
	if method == protocol.MethodSandboxGitHubAccess {
		if b.err == nil {
			*out.(*protocol.SandboxGitHubAccess) = b.access
		}
		return b.err
	}
	return nil
}

func TestSandboxGitHubSummary(t *testing.T) {
	b := &githubAccessBackend{err: protocol.NewRPCError(protocol.ErrCodeNotFound, "unknown RPC method", false)}
	st := state.NewAppState(b)
	check := func(tone theme.Tone, label string, details ...string) {
		t.Helper()
		st.FetchSandboxGitHub(true)
		gotTone, gotLabel, detail := sandboxGitHubSummary(st)
		if gotTone != tone || gotLabel != label {
			t.Errorf("summary = %v %q, want %v %q", gotTone, gotLabel, tone, label)
		}
		for _, d := range details {
			if !strings.Contains(detail, d) {
				t.Errorf("%s: detail %q lacks %q", label, detail, d)
			}
		}
	}
	check(theme.ToneNeutral, "Unknown", "update") // An older hub.
	b.err = nil
	b.access = protocol.SandboxGitHubAccess{State: protocol.GitHubAccessNoCLI, Message: "gh was not found on laptop.", Fix: "Install it."}
	check(theme.ToneWarning, "Not working", "gh was not found on laptop. Install it.")
	b.access = protocol.SandboxGitHubAccess{State: protocol.GitHubAccessReady, Account: "octocat"}
	check(theme.ToneSuccess, "Working", "as octocat")
	st.Hosts = []protocol.Host{{ID: "old", Name: "old-box", Kind: protocol.HostKindSandbox, Sandbox: &protocol.HostSandboxMeta{}, Status: protocol.HostStatusOnline, Capabilities: []string{"git"}}}
	check(theme.ToneWarning, "Restart needed", "as octocat", "old-box")
	off := false
	st.Preferences.SandboxGitCredentials = &off
	check(theme.ToneNeutral, "Off")
}
