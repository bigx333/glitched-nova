package server_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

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
	claude, codex := newStartsAdapter(provider.ClaudeDriverID), newStartsAdapter(provider.CodexDriverID)
	b := newSettingsBoxOn(t, startTestSandbox(t, claude, codex), before)
	b.claude, b.codex = claude, codex
	return b
}

func newSettingsBoxOn(t *testing.T, box *server.Server, before func(hub *server.Server)) *settingsBox {
	t.Helper()
	b := &settingsBox{box: box, dir: t.TempDir()}
	t.Setenv("CLAUDE_CONFIG_DIR", b.dir)
	t.Setenv("CODEX_HOME", b.dir)
	t.Setenv("CLAUDE_CODE_AUTO_COMPACT_WINDOW", "")
	t.Setenv("DISABLE_AUTO_COMPACT", "")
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
	model := "mock-fast"
	if providerID == provider.ClaudeDriverID {
		model = "claude-opus-5-5"
	}
	th, err := b.boxCLI.ThreadCreate(t.Context(), protocol.ThreadCreateParams{Title: "T", ProviderID: providerID, ModelID: model})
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
	b.set(t, "settings.json", `{"modelSettings":{"claude-opus-5-5":{"autoCompactWindow":400000},"SECRET":{"autoCompactWindow":400000}},"env":{"TOKEN":"SECRET"},"apiKeyHelper":"SECRET","hooks":{"Stop":[{"hooks":[{"type":"command","command":"SECRET"}]}]}}`)
	b.set(t, "config.toml", "web_search = \"disabled\"\nnotify = [\"SECRET\"]\n[mcp_servers.x]\ncommand = \"SECRET\"\n")
	b.connect(t)
	raw, err := b.box.RawHubSettings(t.Context(), "claude-opus-5-5", "claude-opus-6")
	if err != nil || strings.Contains(raw, "SECRET") || strings.Contains(raw, "opus") || !strings.Contains(raw, "[400000,null]") {
		t.Errorf("the hub sent %s, %v", raw, err)
	}

	claude, codex := b.thread(t, provider.ClaudeDriverID), b.thread(t, provider.CodexDriverID)
	const at400k = `{"modelSettings":{"claude-opus-5-5":{"autoCompactWindow":400000}}}`
	if got := b.turn(t, b.claude, claude, b.here); got != at400k {
		t.Errorf("Claude Code starts with %s", got)
	}
	if got := b.turn(t, b.codex, codex, b.here); got != `{"web_search":"disabled"}` {
		t.Errorf("Codex starts with %s", got)
	}
	if got := b.turn(t, b.claude, claude, b.here); got != "" {
		t.Errorf("a turn without a change started another session, with %s", got)
	}

	if n := b.box.AgentSettings(t.Context(), provider.ClaudeDriverID, "").Nova; n == nil || !*n.WrittenTitles {
		t.Errorf("Nova's own choices on the hub are %+v", n)
	}

	// While the sandbox sleeps.
	if _, err := b.cli.SandboxStop(t.Context(), protocol.SandboxActionParams{SandboxID: b.made.Sandbox.ID}); err != nil {
		t.Fatal(err)
	}
	b.set(t, "settings.json", `{"autoCompactWindow":300000}`)
	if _, err := b.hub.Store().UpdatePreferences(t.Context(), []byte(`{"compactBeforeExpire":false,"autoResumeAfterLimit":false}`)); err != nil {
		t.Fatal(err)
	}
	const at300k = `{"autoCompactWindow":300000}`
	if got := b.turn(t, b.claude, claude, b.viaHub); got != at300k {
		t.Errorf("after waking up, Claude Code starts with %s", got)
	}
	if b.box.Engine().IdleCompactionEnabled() {
		t.Error("the sandbox still compacts idle threads")
	}
	if prefs, err := b.box.Store().GetPreferences(t.Context()); err != nil || prefs.AutoResumeAfterLimitEnabled() {
		t.Errorf("the sandbox still continues chats after a usage limit, %v", err)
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
	if n := b.box.AgentSettings(t.Context(), provider.ClaudeDriverID, "").Nova; n == nil || *n.WrittenTitles || *n.CompactBeforeExpire {
		t.Errorf("without the hub, Nova's own choices are %+v", n)
	}
	t.Logf("a turn without the hub took %s", time.Since(started))
	if _, err := b.cli.HostConnect(t.Context(), b.made.Host.ID); err != nil {
		t.Fatal(err)
	}
	if got := b.turn(t, b.claude, claude, b.here); got != `{"autoCompactWindow":200000}` {
		t.Errorf("once the hub is back, Claude Code starts with %s", got)
	}
}

// The user's own switches and texts hold for agents on a sandbox too, which keeps
// none of the texts. One that may have a secret in it stays on the hub, which says so.
func TestNovasOwnSettingsHoldOnASandbox(t *testing.T) {
	b := newSettingsBox(t, nil)
	set := func(cli *client.Client, patch string) *protocol.AppPreferences {
		t.Helper()
		prefs, err := cli.SettingsUpdate(t.Context(), protocol.SettingsUpdateParams{Patch: []byte(patch)})
		if err != nil {
			t.Fatal(err)
		}
		return prefs
	}
	set(b.boxCLI, `{"globalInstructions":"OWN TEXT","crewPrompt":"OWN CREW"}`)
	b.connect(t)
	// prompt is what an agent on the sandbox starts with.
	prompt := func() string {
		t.Helper()
		id := b.thread(t, provider.ClaudeDriverID)
		if _, err := b.boxCLI.MessageSend(t.Context(), protocol.MessageSendParams{ThreadID: id, Text: "go"}); err != nil {
			t.Fatal(err)
		}
		select {
		case req := <-b.claude.starts:
			return req.SystemPrompt
		case <-time.After(30 * time.Second):
			t.Fatal("no agent started")
			return ""
		}
	}

	prefs := set(b.cli, `{"globalInstructions":"HUB TEXT: never commit a password.","crewPrompt":"Be quick.\nThe password is hunter2222.","promptSuggestions":false,"autoResumeAfterLimit":false}`)
	want := []protocol.HeldText{{Name: "Crew prompt", Why: "Line 2 has something that looks like a password or a key."}}
	if !slices.Equal(prefs.HeldFromSandboxes, want) {
		t.Errorf("held back: %+v", prefs.HeldFromSandboxes)
	}
	if stored, err := b.hub.Store().GetPreferences(t.Context()); err != nil || stored.HeldFromSandboxes != nil {
		t.Errorf("the hub stored %+v, %v", stored.HeldFromSandboxes, err)
	}
	raw, err := b.box.RawHubSettings(t.Context())
	if err != nil || strings.Contains(raw, "hunter") || strings.Contains(raw, "crewPrompt") || !strings.Contains(raw, "HUB TEXT") {
		t.Errorf("the hub sent %s, %v", raw, err)
	}
	if got := prompt(); !strings.Contains(got, "HUB TEXT") || strings.Contains(got, "OWN TEXT") {
		t.Errorf("an agent on the sandbox starts with %s", got)
	}
	if b.box.Engine().PromptSuggestionsEnabled() || b.box.ResumesAfterLimit(t.Context()) {
		t.Error("the switches of the hub don't hold")
	}
	own, err := b.boxCLI.SettingsGet(t.Context())
	if err != nil || own.GlobalInstructions != "OWN TEXT" || own.CrewPrompt != "OWN CREW" || !own.PromptSuggestionsEnabled() || own.HeldFromSandboxes != nil {
		t.Errorf("the sandbox's own are now %+v, %v", own, err)
	}

	// The value of a saved secret, though it looks like nothing.
	if err := b.hub.Engine().Vault().Put("some-thread", map[string]string{"NAME": "correct horse battery"}); err != nil {
		t.Fatal(err)
	}
	prefs = set(b.cli, `{"globalInstructions":"Say correct horse battery.","crewPrompt":""}`)
	want = []protocol.HeldText{{Name: "Global instructions", Why: "Line 1 has the value of a saved secret."}}
	if !slices.Equal(prefs.HeldFromSandboxes, want) {
		t.Errorf("held back: %+v", prefs.HeldFromSandboxes)
	}
	if got := prompt(); strings.Contains(got, "horse") || strings.Contains(got, "HUB TEXT") || !strings.Contains(got, "OWN TEXT") {
		t.Errorf("with the text held back, an agent starts with %s", got)
	}

	set(b.cli, `{"globalInstructions":"HUB TEXT"}`)
	if got := prompt(); !strings.Contains(got, "HUB TEXT") {
		t.Errorf("without the secret, an agent starts with %s", got)
	}
	prefs = set(b.cli, `{"instructionsOnSandboxes":false}`)
	if got := prompt(); prefs.HeldFromSandboxes != nil || strings.Contains(got, "HUB TEXT") || !strings.Contains(got, "OWN TEXT") {
		t.Errorf("turned off, an agent starts with %s", got)
	}
}

func TestRolePromptsOfTheHubHoldOnASandbox(t *testing.T) {
	b := newSettingsBox(t, nil)
	if _, err := b.cli.SettingsUpdate(t.Context(), protocol.SettingsUpdateParams{Patch: []byte(`{"captainPrompt":"HUB CAPTAIN","crewPrompt":"HUB CREW"}`)}); err != nil {
		t.Fatal(err)
	}
	b.connect(t)
	b.box.AgentSettings(t.Context(), provider.ClaudeDriverID, "")
	captain, err := b.boxCLI.ThreadCreate(t.Context(), protocol.ThreadCreateParams{Title: "C", Kind: protocol.ThreadKindCaptain, ProviderID: provider.ClaudeDriverID, ModelID: "claude-opus-5-5"})
	if err != nil {
		t.Fatal(err)
	}
	crew, err := b.box.Store().CreateThread(t.Context(), protocol.ThreadCreateParams{Title: "W", CaptainID: captain.ID, ProviderID: provider.ClaudeDriverID, ModelID: "claude-opus-5-5"})
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{captain.ID: "HUB CAPTAIN", crew.ID: "HUB CREW"} {
		if got, err := b.box.Engine().BuildContextPreview(t.Context(), id); err != nil || !strings.Contains(got.SystemPrompt, want) {
			t.Errorf("no %s in %s, %v", want, got.SystemPrompt, err)
		}
	}
}

// The user turns resuming on at the hub after a run has begun.
func TestResumingAfterALimitGoesByTheHubOnceARunFailed(t *testing.T) {
	usedUp := provider.RateLimitUpdate{ProviderID: provider.MockDriverID, Windows: []protocol.RateLimitWindow{{
		ID: "five_hour", Kind: protocol.RateLimitSession, UsedPercent: new(100.0), ResetsAt: new(time.Now().Add(4 * time.Second)), Status: protocol.RateLimitStatusRejected,
	}}}
	mock := provider.NewMockAdapter(provider.MockTurnScript{Error: limitHitError, Limits: &usedUp}, provider.MockTurnScript{TextChunks: []string{"resumed"}})
	b := newSettingsBoxOn(t, startTestSandbox(t, mock), nil)
	set := func(patch string) {
		t.Helper()
		if _, err := b.cli.SettingsUpdate(t.Context(), protocol.SettingsUpdateParams{Patch: []byte(patch)}); err != nil {
			t.Fatal(err)
		}
	}
	set(`{"autoResumeAfterLimit":false}`)
	b.connect(t)
	b.box.Engine().SetLimitGrace(50 * time.Millisecond)
	id := b.thread(t, provider.MockDriverID)
	if err := b.here(t.Context(), protocol.MessageSendParams{ThreadID: id, Text: "go"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, func() bool {
		runs, err := b.box.Store().ListRuns(t.Context(), id)
		return err == nil && len(runs) == 1 && runs[0].Status == protocol.RunStatusFailed
	}, "the run never failed")
	if b.box.ResumesAfterLimit(t.Context()) {
		t.Fatal("the sandbox didn't hear that it is off")
	}
	set(`{"autoResumeAfterLimit":true}`)
	eventually(t, 10*time.Second, func() bool {
		runs, err := b.box.Store().ListRuns(t.Context(), id)
		return err == nil && len(runs) == 2
	}, "the thread didn't go on")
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
			} else if err := b.box.Store().SetPoolProviderRoutingEnabled(t.Context(), protocol.PoolProviderClaude, false); err != nil {
				t.Fatal(err) // Or else the run waits for the hub's accounts, see TestFirstRunWaitsForTheHubsAccounts.
			}
			started := time.Now()
			if got := b.turn(t, b.claude, b.thread(t, provider.ClaudeDriverID), b.here); got != "" || time.Since(started) > 20*time.Second {
				t.Errorf("Claude Code starts with %q after %s", got, time.Since(started))
			}
			// The hub's user may have turned off what costs something.
			n := b.box.AgentSettings(t.Context(), provider.ClaudeDriverID, "opus").Nova
			if off := n != nil && n.WrittenTitles != nil && !*n.WrittenTitles; !off {
				t.Error("written titles are on")
			}
		})
	}
}

// aliasAdapter doesn't get to know its models.
type aliasAdapter struct{ *startsAdapter }

func (a aliasAdapter) Models(ctx context.Context) ([]protocol.ModelInfo, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// The model behind an alias is only waited for on a hub's sandbox, and leaves time
// to ask the hub.
func TestAnAliasHoldsUpAStartOnlyForTheHub(t *testing.T) {
	a := aliasAdapter{newStartsAdapter(provider.ClaudeDriverID)}
	own, box := startTestServer(t, a), startTestSandbox(t, a)
	ask := func(srv *server.Server) (string, time.Duration) {
		started := time.Now()
		got := srv.AgentSettings(t.Context(), provider.ClaudeDriverID, "opus")
		return got.Signature(provider.ClaudeDriverID), time.Since(started)
	}
	if got, took := ask(own); got != "" || took > 500*time.Millisecond {
		t.Errorf("a machine without a hub got %q after %s", got, took)
	}
	b := newSettingsBoxOn(t, box, nil)
	b.set(t, "settings.json", `{"modelSettings":{"opus":{"autoCompactWindow":300000}}}`)
	b.connect(t)
	if got, took := ask(box); got != `{"modelSettings":{"opus":{"autoCompactWindow":300000}}}` || took < 500*time.Millisecond || took > 2500*time.Millisecond {
		t.Errorf("a sandbox got %q after %s", got, took)
	}
}

// The hub says that it is off now, but the sandbox can't store that.
func TestNothingResumesByASettingThatIsOld(t *testing.T) {
	reset := time.Now().Add(3 * time.Second)
	usedUp := provider.RateLimitUpdate{ProviderID: provider.MockDriverID, Windows: []protocol.RateLimitWindow{{
		ID: "five_hour", Kind: protocol.RateLimitSession, UsedPercent: new(100.0), ResetsAt: &reset, Status: protocol.RateLimitStatusRejected,
	}}}
	mock := provider.NewMockAdapter(provider.MockTurnScript{Error: limitHitError, Limits: &usedUp}, provider.MockTurnScript{TextChunks: []string{"resumed"}})
	b := newSettingsBoxOn(t, startTestSandbox(t, mock), nil)
	b.connect(t)
	b.box.Engine().SetLimitGrace(50 * time.Millisecond)
	id := b.thread(t, provider.MockDriverID)
	if err := b.here(t.Context(), protocol.MessageSendParams{ThreadID: id, Text: "go"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, func() bool {
		th, err := b.box.Store().GetThread(t.Context(), id)
		return err == nil && th.LastRunLimit != nil && th.LastRunLimit.Then == protocol.LimitContinues
	}, "the run doesn't wait for the reset")
	if _, err := b.box.Store().WriteTx(t.Context(), []sqlite.Statement{{SQL: `CREATE TRIGGER full BEFORE UPDATE ON settings BEGIN SELECT RAISE(ABORT, 'the disk is full'); END`}, {SQL: `CREATE TRIGGER full2 BEFORE INSERT ON settings BEGIN SELECT RAISE(ABORT, 'the disk is full'); END`}}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.cli.SettingsUpdate(t.Context(), protocol.SettingsUpdateParams{Patch: []byte(`{"autoResumeAfterLimit":false}`)}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Until(reset) + time.Second)
	if runs, err := b.box.Store().ListRuns(t.Context(), id); err != nil || len(runs) != 1 {
		t.Errorf("%d runs, want 1, %v", len(runs), err)
	}
}
