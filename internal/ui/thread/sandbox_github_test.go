package thread_test

import (
	"context"
	"strings"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

type githubBackend struct {
	mockBackend
	access protocol.SandboxGitHubAccess
	asked  []protocol.SandboxGitHubAccessParams
}

func (b *githubBackend) Call(ctx context.Context, method string, params, out any) error {
	if method == protocol.MethodSandboxGitHubAccess {
		b.asked = append(b.asked, params.(protocol.SandboxGitHubAccessParams))
		*out.(*protocol.SandboxGitHubAccess) = b.access
		return nil
	}
	return b.mockBackend.Call(ctx, method, params, out)
}

func TestSandboxGitHubBanner(t *testing.T) {
	const title = "Agents in this sandbox can't use GitHub"
	b := &githubBackend{access: protocol.SandboxGitHubAccess{State: protocol.GitHubAccessSignedOut, Message: "gh isn't signed in on laptop.", Fix: `Run "gh auth login" in a terminal there.`}}
	st := state.NewAppState(b)
	st.Sound.SetMuted(true)
	st.Connection = state.ConnConnected
	host := protocol.Host{ID: "sbx", Name: "build", Kind: protocol.HostKindSandbox, Enabled: true, Status: protocol.HostStatusOnline,
		Capabilities: []string{"git", protocol.CapabilitySandboxGitHub},
		Sandbox:      &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: "build", SandboxState: "running"}}
	st.UpsertHost(host)
	st.UpsertThread(protocol.Thread{ID: "chat", Title: "Build", HostID: "sbx", Status: protocol.ThreadStatusIdle})
	st.Navigate(state.Route{Kind: state.RouteThread, ID: "chat"})
	mgr := panes.NewManager()
	defer mgr.Close()
	tt := ui.NewTester(func() {
		theme.ApplyTheme(ui.Current().Theme().Dark, style.Color{})
		thread.ThreadWorkspaceView(st, "chat", mgr.RendererForThread(st, "chat", nil))
	}, 1280, 800)
	t.Cleanup(tt.Close)
	frames := func() {
		for range 3 {
			tt.Frame()
		}
	}
	frames()
	if !tt.HasText(title) || !strings.Contains(strings.Join(tt.Texts(), "\n"), `gh isn't signed in on laptop. Run "gh auth login" in a terminal there.`) {
		t.Fatalf("no banner with reason and fix: %q", tt.Texts())
	}

	// The hub reports a login: the banner goes by itself.
	problem := b.access
	b.access = protocol.SandboxGitHubAccess{State: protocol.GitHubAccessReady, Account: "octocat"}
	st.ApplyHint(protocol.HintEvent{Table: protocol.TableSandboxes, Op: protocol.HintUpdate, EntityID: "github"})
	frames()
	if tt.HasText(title) {
		t.Fatal("the banner stays after a login")
	}

	b.access = problem
	st.FetchSandboxGitHub(false)
	frames()
	if err := tt.Click("Check again"); err != nil {
		t.Fatal(err)
	}
	if last := b.asked[len(b.asked)-1]; !last.Refresh {
		t.Error("Check again did not ask gh again")
	}
	off := false
	st.Preferences.SandboxGitCredentials = &off
	st.Touch(state.DomainData)
	frames()
	if tt.HasText(title) {
		t.Error("the banner shows although the user turned the access off")
	}
	st.Preferences.SandboxGitCredentials = nil
	st.Touch(state.DomainData)
	frames()
	if _, _, ok := st.SandboxGitHubProblem("sbx"); !ok {
		t.Error("no problem after turning it on again")
	}
	st.DismissSandboxGitHubProblem(problem.Message)
	frames()
	if tt.HasText(title) {
		t.Error("a dismissed banner stays")
	}

	// An older sandbox daemon can't follow the login.
	b.access = protocol.SandboxGitHubAccess{State: protocol.GitHubAccessReady}
	host.Capabilities = []string{"git"}
	st.UpsertHost(host)
	st.FetchSandboxGitHub(false)
	frames()
	if !tt.HasText(title) || !strings.Contains(strings.Join(tt.Texts(), "\n"), "older Nova daemon") {
		t.Errorf("nothing about the older daemon: %q", tt.Texts())
	}
}
