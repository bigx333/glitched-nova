package server_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// startsAdapter tells with which settings its sessions start.
type startsAdapter struct {
	*provider.MockAdapter
	starts chan provider.SessionRequest
}

func newStartsAdapter(id string) *startsAdapter {
	a := &startsAdapter{provider.NewMockAdapter(), make(chan provider.SessionRequest, 16)}
	a.SetDriverID(id)
	return a
}

func (a *startsAdapter) StartSession(ctx context.Context, req provider.SessionRequest, ctrl *provider.TurnControl) (provider.Session, error) {
	a.starts <- req
	return a.MockAdapter.StartSession(ctx, req, ctrl)
}

// settingsBox is a sandbox and its hub, whose user has settings files in dir.
type settingsBox struct {
	hub, box      *server.Server
	cli, boxCLI   *client.Client
	made          *protocol.SandboxCreateResult
	claude, codex *startsAdapter
	dir           string
}

func (b *settingsBox) set(t *testing.T, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(b.dir, name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func newSettingsBox(t *testing.T, before func(hub *server.Server)) *settingsBox {
	t.Helper()
	b := &settingsBox{claude: newStartsAdapter(provider.ClaudeDriverID), codex: newStartsAdapter(provider.CodexDriverID), dir: t.TempDir()}
	t.Setenv("CLAUDE_CONFIG_DIR", b.dir)
	t.Setenv("CODEX_HOME", b.dir)
	t.Setenv("CLAUDE_CODE_AUTO_COMPACT_WINDOW", "")
	t.Setenv("DISABLE_AUTO_COMPACT", "")
	b.box = startTestSandbox(t, b.claude, b.codex)
	b.boxCLI = newConnectedClient(t, b.box, b.box.Tokens().Full, protocol.ScopeFull)
	dir := t.TempDir()
	secrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: dir, DisableKeychain: true, DisableEnv: true})
	b.hub = startGitEnvServer(t, server.Config{DataDir: dir, Sandboxes: sandbox.NewRegistry(secrets, newMockSandboxAdapter(t, protocol.SandboxProviderDocker, b.box)), SkipSandboxBootstrap: true})
	if before != nil {
		before(b.hub)
	}
	b.cli = newConnectedClient(t, b.hub, b.hub.Tokens().Full, protocol.ScopeFull)
	if _, err := b.cli.SandboxSetCredentials(t.Context(), protocol.SandboxSetCredentialsParams{ProviderID: protocol.SandboxProviderDocker, APIKey: "docker_mock_settings"}); err != nil {
		t.Fatal(err)
	}
	return b
}

func (b *settingsBox) connect(t *testing.T) {
	t.Helper()
	made, err := b.cli.SandboxCreate(t.Context(), protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderDocker, Name: "box"})
	if err != nil {
		t.Fatal(err)
	}
	b.made = made
	if _, err := b.cli.HostConnect(t.Context(), made.Host.ID); err != nil {
		t.Fatal(err)
	}
	if !b.box.AccountPool().RelayAttached() {
		t.Fatal("the hub is not connected")
	}
}

func (b *settingsBox) thread(t *testing.T, providerID string) string {
	t.Helper()
	th, err := b.boxCLI.ThreadCreate(t.Context(), protocol.ThreadCreateParams{Title: "T", ProviderID: providerID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	return th.ID
}

// turn runs one turn with send and returns the settings of the session that it
// started, or "" if the one before went on.
func (b *settingsBox) turn(t *testing.T, a *startsAdapter, id string, send func(context.Context, protocol.MessageSendParams) error) string {
	t.Helper()
	runs := func() (n int) {
		list, err := b.box.Store().ListRuns(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range list {
			if r.Status == protocol.RunStatusCompleted {
				n++
			}
		}
		return n
	}
	before := runs()
	if err := send(t.Context(), protocol.MessageSendParams{ThreadID: id, Text: "go"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 30*time.Second, func() bool { return runs() > before }, "the turn never ended")
	select {
	case req := <-a.starts:
		return req.Hub.Signature(a.DriverID())
	default:
		return ""
	}
}

func (b *settingsBox) here(ctx context.Context, p protocol.MessageSendParams) error {
	_, err := b.boxCLI.MessageSend(ctx, p)
	return err
}

func (b *settingsBox) viaHub(ctx context.Context, p protocol.MessageSendParams) error {
	_, err := b.hub.Hosts().ProxyRPC(ctx, b.made.Host.ID, protocol.MethodMessageSend, p)
	return err
}

// What the user sets for the agents on the hub holds on its sandbox from the next
// turn on, also if the sandbox was asleep or the hub is away meanwhile.
func TestAgentSettingsOfTheHubHoldOnItsSandbox(t *testing.T) {
	b := newSettingsBox(t, nil)
	b.set(t, "settings.json", `{"modelSettings":{"claude-opus-5-5":{"autoCompactWindow":400000}},"env":{"TOKEN":"SECRET"},"apiKeyHelper":"SECRET","hooks":{"Stop":[{"hooks":[{"type":"command","command":"SECRET"}]}]}}`)
	b.set(t, "config.toml", "web_search = \"disabled\"\nnotify = [\"SECRET\"]\n[mcp_servers.x]\ncommand = \"SECRET\"\n")
	b.connect(t)
	raw, err := b.box.RawHubSettings(t.Context())
	if err != nil || strings.Contains(raw, "SECRET") || !strings.Contains(raw, "400000") {
		t.Errorf("the hub sent %s, %v", raw, err)
	}

	claude, codex := b.thread(t, provider.ClaudeDriverID), b.thread(t, provider.CodexDriverID)
	const at400k = `{"modelWindows":{"claude-opus-5-5":400000}}`
	if got := b.turn(t, b.claude, claude, b.here); got != at400k {
		t.Errorf("Claude Code starts with %s", got)
	}
	if got := b.turn(t, b.codex, codex, b.here); got != `{"web_search":"disabled"}` {
		t.Errorf("Codex starts with %s", got)
	}
	if got := b.turn(t, b.claude, claude, b.here); got != "" {
		t.Errorf("a turn without a change started another session, with %s", got)
	}

	// While the sandbox sleeps.
	if _, err := b.cli.SandboxStop(t.Context(), protocol.SandboxActionParams{SandboxID: b.made.Sandbox.ID}); err != nil {
		t.Fatal(err)
	}
	b.set(t, "settings.json", `{"autoCompactWindow":300000}`)
	if _, err := b.hub.Store().UpdatePreferences(t.Context(), []byte(`{"compactBeforeExpire":false}`)); err != nil {
		t.Fatal(err)
	}
	const at300k = `{"autoCompactWindow":300000}`
	if got := b.turn(t, b.claude, claude, b.viaHub); got != at300k {
		t.Errorf("after waking up, Claude Code starts with %s", got)
	}
	if b.box.Engine().IdleCompactionEnabled() {
		t.Error("the sandbox still compacts idle threads")
	}
	if _, err := b.boxCLI.SettingsUpdate(t.Context(), protocol.SettingsUpdateParams{Patch: []byte(`{"keepAwake":false}`)}); err != nil || b.box.Engine().IdleCompactionEnabled() {
		t.Errorf("another preference of the sandbox undid that: %v", err)
	}

	// While the hub is away, what it said last goes on holding.
	if _, err := b.cli.HostDisconnect(t.Context(), b.made.Host.ID); err != nil {
		t.Fatal(err)
	}
	b.set(t, "settings.json", `{"autoCompactWindow":200000}`)
	started := time.Now()
	if got := b.turn(t, b.claude, b.thread(t, provider.ClaudeDriverID), b.here); got != at300k {
		t.Errorf("without the hub, Claude Code starts with %s", got)
	}
	t.Logf("a turn without the hub took %s", time.Since(started))
	if _, err := b.cli.HostConnect(t.Context(), b.made.Host.ID); err != nil {
		t.Fatal(err)
	}
	if got := b.turn(t, b.claude, claude, b.here); got != `{"autoCompactWindow":200000}` {
		t.Errorf("once the hub is back, Claude Code starts with %s", got)
	}
}

// A hub that is away, says nothing, is too old or didn't make this machine doesn't
// keep an agent from starting.
func TestAgentsStartWithoutSettingsOfTheHub(t *testing.T) {
	for name, tc := range map[string]struct {
		hub     func(*server.Server)
		connect bool
	}{
		"away":        {nil, false},
		"silent":      {(*server.Server).StallHubSettings, true},
		"not its hub": {(*server.Server).DisownSandboxes, true},
	} {
		t.Run(name, func(t *testing.T) {
			b := newSettingsBox(t, tc.hub)
			b.set(t, "settings.json", `{"autoCompactWindow":300000}`)
			if tc.connect {
				b.connect(t)
			}
			started := time.Now()
			if got := b.turn(t, b.claude, b.thread(t, provider.ClaudeDriverID), b.here); got != "" || time.Since(started) > 20*time.Second {
				t.Errorf("Claude Code starts with %q after %s", got, time.Since(started))
			}
		})
	}
}

// A connected machine that isn't a sandbox has settings of its own.
func TestAMachineOfTheUserKeepsItsSettings(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"autoCompactWindow":300000}`), 0o600); err != nil {
		t.Fatal(err)
	}
	claude := newStartsAdapter(provider.ClaudeDriverID)
	srv := startTestServer(t, claude)
	b := &settingsBox{box: srv, boxCLI: newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)}
	if got := b.turn(t, claude, b.thread(t, provider.ClaudeDriverID), b.here); got != "" {
		t.Errorf("it starts with %s", got)
	}
}
