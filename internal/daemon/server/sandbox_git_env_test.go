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
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

const sandboxGitEnvTestToken = "gho_test_sandbox_token"

// execRecordingAdapter records every command the hub runs inside a sandbox.
type execRecordingAdapter struct {
	*mockSandboxAdapter
	mu   sync.Mutex
	cmds []string
}

func (a *execRecordingAdapter) Exec(ctx context.Context, creds map[string]string, id string, params protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
	a.mu.Lock()
	a.cmds = append(a.cmds, params.Command)
	a.mu.Unlock()
	return a.mockSandboxAdapter.Exec(ctx, creds, id, params)
}

// launchCommands returns the recorded novad launch commands, oldest first.
func (a *execRecordingAdapter) launchCommands() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []string
	for _, c := range a.cmds {
		if strings.Contains(c, `nohup "$NOVAD_BIN" daemon`) {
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
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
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
func startGitEnvHub(t *testing.T, ctx context.Context, sandboxPeer *server.Server) (*client.Client, *execRecordingAdapter) {
	t.Helper()
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	restorePoll := server.SetSandboxWaitPollIntervalForTest(10 * time.Millisecond)
	t.Cleanup(restorePoll)

	hubDir := t.TempDir()
	adapter := &execRecordingAdapter{mockSandboxAdapter: newMockSandboxAdapter(protocol.SandboxProviderBoat, sandboxPeer)}
	secrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: hubDir, DisableKeychain: true, DisableEnv: true})
	hub := startGitEnvServer(t, server.Config{
		DataDir:         hubDir,
		Version:         "0.2.0-hub",
		Sandboxes:       sandbox.NewRegistry(secrets, adapter),
		NovadBinaryPath: stubNovadBinary(t),
		Pulls:           git.NewPullsClient(nil, git.WithGHBinary(stubGitHubCLI(t))),
	})
	cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	if _, err := cli.SandboxSetCredentials(ctx, protocol.SandboxSetCredentialsParams{
		ProviderID: protocol.SandboxProviderBoat,
		APIKey:     "boat_live_git_env_1234",
	}); err != nil {
		t.Fatalf("SandboxSetCredentials: %v", err)
	}
	return cli, adapter
}

var wantSandboxGitEnv = []string{
	"GH_TOKEN='" + sandboxGitEnvTestToken + "'",
	"GIT_CONFIG_COUNT='4'",
	"GIT_CONFIG_KEY_0='credential.helper'",
	"GIT_CONFIG_KEY_1='credential.helper'",
	"GIT_CONFIG_KEY_2='url.https://github.com/.insteadOf'",
	"GIT_CONFIG_VALUE_2='git@github.com:'",
	"GIT_CONFIG_VALUE_3='ssh://git@github.com/'",
	"GIT_AUTHOR_NAME='octocat'",
	"GIT_AUTHOR_EMAIL='42+octocat@users.noreply.github.com'",
	"GIT_COMMITTER_NAME='octocat'",
	"GIT_COMMITTER_EMAIL='42+octocat@users.noreply.github.com'",
}

func assertLaunchExportsGitHubEnv(t *testing.T, launch string) {
	t.Helper()
	nohup := strings.Index(launch, `nohup "$NOVAD_BIN"`)
	var missing []string
	for _, want := range wantSandboxGitEnv {
		if i := strings.Index(launch, want); i < 0 || i > nohup {
			missing = append(missing, want)
		}
	}
	if len(missing) > 0 {
		t.Errorf("novad launch command must export before nohup novad:\n  %s\nlaunch tail:\n%s", strings.Join(missing, "\n  "), launch[max(0, nohup-600):])
	}
}

func TestSandboxCreate_BootstrapExportsGitHubGitEnv(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cli, adapter := startGitEnvHub(t, ctx, startGitEnvServer(t, server.Config{}))

	if _, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "git-env-box"}); err != nil {
		t.Fatalf("SandboxCreate: %v", err)
	}
	launches := adapter.launchCommands()
	if len(launches) != 1 {
		t.Fatalf("expected one novad launch, got %d", len(launches))
	}
	assertLaunchExportsGitHubEnv(t, launches[0])
}
