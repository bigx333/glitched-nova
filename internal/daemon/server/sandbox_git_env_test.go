package server_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/sandboxgithub"
	"glitched-nova/internal/testscript"
)

const sandboxGitEnvTestToken = "gho_test_sandbox_token"

// execRecordingAdapter records every exec call the hub runs inside a sandbox.
type execRecordingAdapter struct {
	*mockSandboxAdapter
	mu    sync.Mutex
	calls []protocol.SandboxExecParams
}

func (a *execRecordingAdapter) Exec(ctx context.Context, creds map[string]string, id string, params protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
	a.mu.Lock()
	a.calls = append(a.calls, params)
	a.mu.Unlock()
	return a.mockSandboxAdapter.Exec(ctx, creds, id, params)
}

// launchCalls returns the recorded novad launch exec calls, oldest first.
func (a *execRecordingAdapter) launchCalls() []protocol.SandboxExecParams {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []protocol.SandboxExecParams
	for _, c := range a.calls {
		if strings.Contains(c.Command, `nohup "$NOVAD_BIN" daemon`) {
			out = append(out, c)
		}
	}
	return out
}

// stubGitHubCLI answers `gh auth token` and `gh api user` like a logged-in
// github.com account with a private email.
func stubGitHubCLI(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gh")
	script := `#!/bin/sh
case "$*" in
  "auth token --hostname github.com") echo ` + sandboxGitEnvTestToken + `; exit 0 ;;
  "api --hostname github.com user") echo '{"login":"octocat","id":42,"email":null}'; exit 0 ;;
esac
exit 1
`
	testscript.Write(t, path, script)
	return path
}

func startGitEnvServer(t *testing.T, cfg server.Config) *server.Server {
	t.Helper()
	if cfg.DataDir == "" {
		cfg.DataDir = t.TempDir()
	}
	cfg.ListenAddr = "127.0.0.1:0"
	if cfg.Version == "" {
		cfg.Version = "0.1.0-test"
	}
	cfg.Registry = provider.NewRegistry(provider.NewMockAdapter())
	srv, err := server.New(cfg)
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	return srv
}

// startGitEnvHub starts a hub whose gh CLI is logged in to github.com and
// whose mock Boat adapter records sandbox exec commands.
func startGitEnvHub(t *testing.T, ctx context.Context, sandboxPeer *server.Server) (*server.Server, *client.Client, *execRecordingAdapter) {
	t.Helper()
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	restorePoll := server.SetSandboxWaitPollIntervalForTest(10 * time.Millisecond)
	t.Cleanup(restorePoll)

	hubDir := t.TempDir()
	adapter := &execRecordingAdapter{mockSandboxAdapter: newMockSandboxAdapter(t, protocol.SandboxProviderBoat, sandboxPeer)}
	secrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: hubDir, DisableKeychain: true, DisableEnv: true})
	hub := startGitEnvServer(t, server.Config{
		DataDir:         hubDir,
		Version:         "0.2.0-hub",
		Sandboxes:       sandbox.NewRegistry(secrets, adapter),
		NovadBinaryPath: stubNovadBinary(t),
		Pulls:           git.NewPullsClient(nil, git.WithGHBinary(stubGitHubCLI(t))),
	})
	cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	seedMockBoatOAuth(t, secrets, "boat_live_git_env_1234")
	return hub, cli, adapter
}

// assertLaunchExportsGitHubEnv checks that a launch lets the sandbox ask for
// the login, and doesn't hand it over, where it would outlive a sign-out.
func assertLaunchExportsGitHubEnv(t *testing.T, call protocol.SandboxExecParams) {
	t.Helper()
	if call.Env[sandboxgithub.EnvEnable] != "1" {
		t.Errorf("novad launch Env[%s] = %q, want 1", sandboxgithub.EnvEnable, call.Env[sandboxgithub.EnvEnable])
	}
	if strings.Contains(call.Command, sandboxGitEnvTestToken) {
		t.Errorf("novad launch Command must not inline the GitHub token (Docker logs Cmd in exec events)")
	}
	for k, v := range call.Env {
		if k == "GH_TOKEN" || strings.Contains(v, sandboxGitEnvTestToken) {
			t.Errorf("novad launch Env[%s] holds the GitHub token", k)
		}
	}
}

func TestSandboxCreate_BootstrapExportsGitHubGitEnv(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, cli, adapter := startGitEnvHub(t, ctx, startGitEnvServer(t, server.Config{}))

	if _, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "git-env-box"}); err != nil {
		t.Fatalf("SandboxCreate: %v", err)
	}
	launches := adapter.launchCalls()
	if len(launches) != 1 {
		t.Fatalf("expected one novad launch, got %d", len(launches))
	}
	assertLaunchExportsGitHubEnv(t, launches[0])
}

func TestSandboxCreate_GitCredentialsPreferenceOffSkipsGitHubEnv(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, cli, adapter := startGitEnvHub(t, ctx, startGitEnvServer(t, server.Config{}))
	if _, err := cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{Patch: []byte(`{"sandboxGitCredentials":false}`)}); err != nil {
		t.Fatalf("SettingsUpdate: %v", err)
	}

	if _, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "no-git-env-box"}); err != nil {
		t.Fatalf("SandboxCreate: %v", err)
	}
	launches := adapter.launchCalls()
	if len(launches) != 1 {
		t.Fatalf("expected one novad launch, got %d", len(launches))
	}
	for _, leak := range []string{"GH_TOKEN", "GIT_CONFIG_COUNT", "GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		if launches[0].Env[leak] != "" || strings.Contains(launches[0].Command, leak) {
			t.Errorf("launch with sandboxGitCredentials=false must not carry %s", leak)
		}
	}
}

func TestSandboxStart_BootstrapExportsGitHubGitEnv(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, cli, adapter := startGitEnvHub(t, ctx, startGitEnvServer(t, server.Config{}))

	sb, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "restart-box"})
	if err != nil {
		t.Fatalf("SandboxCreate: %v", err)
	}
	if _, err := cli.SandboxStop(ctx, protocol.SandboxActionParams{SandboxID: sb.Sandbox.ID}); err != nil {
		t.Fatalf("SandboxStop: %v", err)
	}
	if _, err := cli.SandboxStart(ctx, protocol.SandboxActionParams{SandboxID: sb.Sandbox.ID}); err != nil {
		t.Fatalf("SandboxStart: %v", err)
	}
	launches := adapter.launchCalls()
	if len(launches) != 2 {
		t.Fatalf("expected novad launches on create and start, got %d", len(launches))
	}
	assertLaunchExportsGitHubEnv(t, launches[1])
}

// A start gives novad the token that the hub has. With another one, a start that
// fails halfway would lock the hub out.
func TestSandboxStartKeepsTheToken(t *testing.T) {
	restorePoll := server.SetSandboxWaitPollIntervalForTest(10 * time.Millisecond)
	t.Cleanup(restorePoll)
	for _, provider := range []protocol.SandboxProviderID{protocol.SandboxProviderBoat, protocol.SandboxProviderInstaBox, protocol.SandboxProviderDocker} {
		t.Run(string(provider), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			dir := t.TempDir()
			adapter := &execRecordingAdapter{mockSandboxAdapter: newMockSandboxAdapter(t, provider, startGitEnvServer(t, server.Config{}))}
			secrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: dir, DisableKeychain: true, DisableEnv: true})
			hub := startGitEnvServer(t, server.Config{DataDir: dir, Sandboxes: sandbox.NewRegistry(secrets, adapter), NovadBinaryPath: stubNovadBinary(t)})
			cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
			seedMockBoatOAuth(t, secrets, "boat_keeps_token")
			if provider != protocol.SandboxProviderBoat {
				if err := secrets.Set(provider, map[string]string{sandbox.CredAPIKey: "made-up"}); err != nil {
					t.Fatal(err)
				}
			}
			sb, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: provider, Name: "box"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := cli.SandboxStop(ctx, protocol.SandboxActionParams{SandboxID: sb.Sandbox.ID}); err != nil {
				t.Fatal(err)
			}
			if _, err := cli.SandboxStart(ctx, protocol.SandboxActionParams{SandboxID: sb.Sandbox.ID}); err != nil {
				t.Fatal(err)
			}
			var tokens []string
			adapter.mu.Lock()
			for _, call := range adapter.calls {
				if tok := call.Env[lifecycle.EnvRemoteToken]; tok != "" {
					tokens = append(tokens, tok)
				}
			}
			adapter.mu.Unlock()
			if len(tokens) != 2 || tokens[0] != tokens[1] {
				t.Errorf("novad got %d tokens, want the same one twice", len(tokens))
			}

			// If the hub can't read its tokens, the sandbox keeps its own.
			if _, err := cli.SandboxStop(ctx, protocol.SandboxActionParams{SandboxID: sb.Sandbox.ID}); err != nil {
				t.Fatal(err)
			}
			saved := filepath.Join(dir, "host-secrets.json")
			if err := os.WriteFile(saved, []byte("{broken"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := cli.SandboxStart(ctx, protocol.SandboxActionParams{SandboxID: sb.Sandbox.ID}); err == nil {
				t.Error("the sandbox started although the hub can't read its tokens")
			}
			if n := len(adapter.launchCalls()); n != 2 {
				t.Errorf("%d launches of novad, want 2", n)
			}
			if raw, err := os.ReadFile(saved); err != nil || string(raw) != "{broken" {
				t.Errorf("the saved tokens were overwritten: %v", err)
			}
		})
	}
}

// collectSetupProgress records setup progress events from srv until the test ends.
func collectSetupProgress(t *testing.T, ctx context.Context, srv *server.Server, cli *client.Client) func() []protocol.SetupProgressDelta {
	t.Helper()
	stream, err := cli.SubscribeEvents(ctx, protocol.SubscribeEventsParams{})
	if err != nil {
		t.Fatalf("SubscribeEvents: %v", err)
	}
	t.Cleanup(func() { _ = stream.Cancel() })
	deadline := time.Now().Add(2 * time.Second)
	for srv.Engine().Hub().SubscriberCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	var mu sync.Mutex
	var got []protocol.SetupProgressDelta
	go func() {
		for {
			var ev protocol.RealtimeEvent
			if ok, _ := stream.NextContext(ctx, &ev); !ok {
				return
			}
			if ev.Delta != nil && ev.Delta.Kind == protocol.DeltaSetupProgress && ev.Delta.SetupProgress != nil {
				mu.Lock()
				got = append(got, *ev.Delta.SetupProgress)
				mu.Unlock()
			}
		}
	}()
	return func() []protocol.SetupProgressDelta {
		mu.Lock()
		defer mu.Unlock()
		return append([]protocol.SetupProgressDelta(nil), got...)
	}
}

// echoArgsGit fails every git command and echoes its argv, URL included, to stderr.
func echoArgsGit(t *testing.T) *git.Runner {
	t.Helper()
	path := filepath.Join(t.TempDir(), "git")
	testscript.Write(t, path, "#!/bin/sh\necho \"fatal: git $*\" >&2\nexit 128\n")
	return git.NewRunner(git.WithGitBinary(path))
}

func TestProjectClone_ScrubsEmbeddedURLPassword(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	const secret = "url_embedded_secret_999"
	remoteURL := "https://user:" + secret + "@github.com/Ayvu-io/ayvu.git"

	sandboxPeer := startGitEnvServer(t, server.Config{Git: echoArgsGit(t)})
	hub, cli, _ := startGitEnvHub(t, ctx, sandboxPeer)
	sb, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "scrub-box"})
	if err != nil || sb.Host == nil {
		t.Fatalf("SandboxCreate: %+v err=%v", sb, err)
	}

	local := startGitEnvServer(t, server.Config{Git: echoArgsGit(t)})
	localCli := newConnectedClient(t, local, local.Tokens().Full, protocol.ScopeFull)

	for _, tc := range []struct {
		name   string
		srv    *server.Server
		cli    *client.Client
		hostID string
	}{
		{"local", local, localCli, ""},
		{"sandbox", hub, cli, sb.Host.ID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			progress := collectSetupProgress(t, ctx, tc.srv, tc.cli)
			launchID := "scrub-" + tc.name
			_, err := tc.cli.ProjectClone(ctx, protocol.ProjectCloneParams{
				HostID:    tc.hostID,
				RemoteURL: remoteURL,
				TargetDir: filepath.Join(t.TempDir(), "ayvu"),
				LaunchID:  launchID,
			})
			if err == nil {
				t.Fatal("expected clone to fail")
			}
			if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "user") || !strings.Contains(err.Error(), "-- https://github.com/Ayvu-io/ayvu.git ") {
				t.Errorf("clone error must redact the URL password: %v", err)
			}
			deadline := time.Now().Add(3 * time.Second)
			var events []protocol.SetupProgressDelta
			for time.Now().Before(deadline) {
				if events = progress(); len(events) >= 2 {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			if len(events) < 2 {
				t.Fatalf("expected clone progress events, got %+v", events)
			}
			for _, ev := range events {
				if strings.Contains(ev.Detail, secret) || strings.Contains(ev.Error, secret) {
					t.Errorf("progress leaks the URL password: %+v", ev)
				}
			}
		})
	}
}
