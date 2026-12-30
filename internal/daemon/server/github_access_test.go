package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/sandboxgithub"
	"glitched-nova/internal/testscript"
)

// The test binary stands in for novad in the sandbox's gh and git helper.
func init() {
	if len(os.Args) > 1 {
		if code, ok := sandboxgithub.Run(context.Background(), os.Args[1], os.Args[2:], sandboxgithub.IO{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, Environ: os.Environ()}); ok {
			os.Exit(code)
		}
	}
}

// githubBox is a sandbox daemon connected to a hub with a fake gh.
type githubBox struct {
	hub, box       *server.Server
	cli            *client.Client
	hostID         string
	login          string // What the hub's gh is signed in with: TOKEN ACCOUNT.
	env            []string
	hubDir, boxDir string
}

func (g *githubBox) signIn(t *testing.T, login string) {
	t.Helper()
	if err := os.WriteFile(g.login, []byte(login), 0o600); err != nil {
		t.Fatal(err)
	}
}

// newGitHubBox starts the hub signed in with login, and the sandbox.
func newGitHubBox(t *testing.T, ctx context.Context, login string) *githubBox {
	t.Helper()
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_CONFIG_DIR", t.TempDir())
	t.Cleanup(server.SetSandboxWaitPollIntervalForTest(10 * time.Millisecond))
	g := &githubBox{hubDir: t.TempDir(), boxDir: t.TempDir(), login: filepath.Join(t.TempDir(), "login")}
	g.signIn(t, login)

	bin := t.TempDir()
	hubGH := filepath.Join(bin, "hub-gh")
	script := `#!/bin/sh
read token account < '` + g.login + `'
case "$*" in
  "auth token --hostname github.com") [ -n "$token" ] && echo "$token" && exit 0; echo "no oauth token found for github.com" >&2 ;;
  "api --hostname github.com user") echo "{\"login\":\"$account\",\"id\":42,\"email\":null}"; exit 0 ;;
esac
exit 1
`
	testscript.Write(t, hubGH, script)
	testscript.Write(t, filepath.Join(bin, "gh"), "#!/bin/sh\necho \"token=$GH_TOKEN\"\n")

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	setup := &sandboxgithub.Setup{DataDir: g.boxDir, Novad: exe, Machine: os.DevNull}
	if err := setup.Prepare(); err != nil {
		t.Fatal(err)
	}
	g.box = startGitEnvServer(t, server.Config{DataDir: g.boxDir, SandboxGitHub: setup})
	home := t.TempDir()
	base := map[string]string{"HOME": home, "PATH": bin + ":" + os.Getenv("PATH"), "GIT_TERMINAL_PROMPT": "0"}
	for k, v := range setup.Env(func(k string) string { return base[k] }) {
		base[k] = v
	}
	for k, v := range base {
		g.env = append(g.env, k+"="+v)
	}

	secrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: g.hubDir, DisableKeychain: true, DisableEnv: true})
	g.hub = startGitEnvServer(t, server.Config{
		DataDir:         g.hubDir,
		Sandboxes:       sandbox.NewRegistry(secrets, newMockSandboxAdapter(t, protocol.SandboxProviderBoat, g.box)),
		NovadBinaryPath: stubNovadBinary(t),
		Pulls:           git.NewPullsClient(nil, git.WithGHBinary(hubGH)),
	})
	seedMockBoatOAuth(t, secrets, "boat_github_1234")
	g.cli = newConnectedClient(t, g.hub, g.hub.Tokens().Full, protocol.ScopeFull)
	created, err := g.cli.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "box"})
	if err != nil || created.Host == nil {
		t.Fatalf("SandboxCreate: %+v, %v", created, err)
	}
	g.hostID = created.Host.ID
	if !slices.Contains(created.Host.Capabilities, protocol.CapabilitySandboxGitHub) {
		t.Errorf("the sandbox does not say that it follows the login: %v", created.Host.Capabilities)
	}
	return g
}

// run runs a command in the sandbox and returns all it printed.
func (g *githubBox) run(t *testing.T, stdin, name string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Env, cmd.Dir, cmd.Stdin = g.env, g.boxDir, strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (g *githubBox) wantToken(t *testing.T, token string) {
	t.Helper()
	if out, err := g.run(t, "protocol=https\nhost=github.com\n\n", "git", "credential", "fill"); err != nil || !strings.Contains(out, "password="+token+"\n") {
		t.Errorf("git: %v %q, want %s", err, out, token)
	}
	if out, err := g.run(t, "", "/bin/sh", "-c", "gh pr list"); err != nil || strings.TrimSpace(out) != "token="+token {
		t.Errorf("gh: %v %q, want %s", err, out, token)
	}
}

func (g *githubBox) wantNone(t *testing.T, reason string) {
	t.Helper()
	started := time.Now()
	if out, err := g.run(t, "protocol=https\nhost=github.com\n\n", "git", "credential", "fill"); err == nil || !strings.Contains(out, reason) {
		t.Errorf("git: %v %q, want %q", err, out, reason)
	}
	if out, _ := g.run(t, "", "/bin/sh", "-c", "gh pr list"); !strings.Contains(out, reason) || strings.Contains(out, "gho_") {
		t.Errorf("gh: %q, want %q", out, reason)
	}
	if took := time.Since(started); took > 25*time.Second {
		t.Errorf("failing took %s", took)
	}
}

func (g *githubBox) gitConfig(t *testing.T, key string) string {
	out, _ := g.run(t, "", "git", "config", "--get", key)
	return strings.TrimSpace(out)
}

func setSandboxGitHub(t *testing.T, ctx context.Context, cli *client.Client, on bool) {
	t.Helper()
	if _, err := cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{Patch: fmt.Appendf(nil, `{"sandboxGitCredentials":%t}`, on)}); err != nil {
		t.Fatal(err)
	}
}

// The sandbox and its environment stay the same while the login on the hub is
// added, changed, removed, turned off, and out of reach.
func TestSandboxFollowsHubGitHubLogin(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	g := newGitHubBox(t, ctx, "")

	g.wantNone(t, "isn't signed in to github.com")
	if a, err := g.cli.SandboxGitHubAccess(ctx, protocol.SandboxGitHubAccessParams{}); err != nil || a.State != protocol.GitHubAccessSignedOut || a.Fix == "" {
		t.Errorf("access while signed out = %+v, %v", a, err)
	}

	g.signIn(t, "gho_first octocat")
	g.wantToken(t, "gho_first")
	eventually(t, 15*time.Second, func() bool { return g.gitConfig(t, "user.name") == "octocat" }, "identity of the first login")
	if got := g.gitConfig(t, "user.email"); got != "42+octocat@users.noreply.github.com" {
		t.Errorf("user.email = %q", got)
	}
	if a, err := g.cli.SandboxGitHubAccess(ctx, protocol.SandboxGitHubAccessParams{}); err != nil || a.State != protocol.GitHubAccessReady || a.Account != "octocat" {
		t.Errorf("access = %+v, %v", a, err)
	}

	g.signIn(t, "gho_second hubot")
	g.wantToken(t, "gho_second")
	eventually(t, 15*time.Second, func() bool { return g.gitConfig(t, "user.name") == "hubot" }, "identity of the second login")

	setSandboxGitHub(t, ctx, g.cli, false)
	if out, _ := g.run(t, "", "/bin/sh", "-c", "gh pr list"); strings.Contains(out, "gho_") || !strings.Contains(out, "turned off") {
		t.Errorf("gh with the preference off: %q", out)
	}
	eventually(t, 15*time.Second, func() bool { return g.gitConfig(t, "user.name") == "" }, "git config without Nova")
	if out, err := g.run(t, "protocol=https\nhost=github.com\n\n", "git", "credential", "fill"); err == nil || strings.Contains(out, "gho_") {
		t.Errorf("git with the preference off: %v %q", err, out)
	}
	setSandboxGitHub(t, ctx, g.cli, true)
	eventually(t, 15*time.Second, func() bool { return g.gitConfig(t, "user.name") == "hubot" }, "git config again")
	g.wantToken(t, "gho_second")

	g.signIn(t, "")
	g.wantNone(t, "isn't signed in to github.com")
	g.signIn(t, "gho_second hubot")
	g.wantToken(t, "gho_second")

	if out, err := g.run(t, "protocol=https\nhost=gitlab.com\n\n", "git", "credential", "fill"); err == nil || strings.Contains(out, "gho_") {
		t.Errorf("another host: %v %q", err, out)
	}

	if _, err := g.cli.HostDisconnect(ctx, g.hostID); err != nil {
		t.Fatal(err)
	}
	g.wantNone(t, "is not connected")
	if _, err := g.cli.HostConnect(ctx, g.hostID); err != nil {
		t.Fatal(err)
	}
	g.wantToken(t, "gho_second")

	for _, dir := range []string{g.hubDir, g.boxDir} {
		_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				if b, _ := os.ReadFile(path); strings.Contains(string(b), "gho_") {
					t.Errorf("the login was written to %s", path)
				}
			}
			return nil
		})
	}
}

func getStatus(t *testing.T, url, token string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	c := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestGitHubLoginRoutesAreGuarded(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	g := newGitHubBox(t, ctx, "gho_guarded octocat")
	for token, want := range map[string]int{"": http.StatusUnauthorized, "nope": http.StatusUnauthorized, g.box.Tokens().Agent: http.StatusOK} {
		if code, _ := getStatus(t, g.box.URL()+sandboxgithub.LocalLoginPath, token); code != want {
			t.Errorf("sandbox answered %d, want %d", code, want)
		}
	}
	// The hub has no such route: only its own connection to a sandbox has it.
	if code, body := getStatus(t, g.hub.URL()+sandboxgithub.LocalLoginPath, g.hub.Tokens().Full); code != http.StatusNotFound || strings.Contains(body, "gho_") {
		t.Errorf("hub answered %d %q", code, body)
	}
	raw, err := json.Marshal(mustAccess(t, ctx, g.cli))
	if err != nil || strings.Contains(string(raw), "gho_") {
		t.Errorf("access holds the token: %s, %v", raw, err)
	}
}

func mustAccess(t *testing.T, ctx context.Context, cli *client.Client) *protocol.SandboxGitHubAccess {
	t.Helper()
	a, err := cli.SandboxGitHubAccess(ctx, protocol.SandboxGitHubAccessParams{Refresh: true})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// A machine that was added by hand gets no login, even if it is called a sandbox.
func TestUnmanagedHostGetsNoGitHubLogin(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	g := newGitHubBox(t, ctx, "gho_managed octocat")
	g.wantToken(t, "gho_managed")

	exe, _ := os.Executable()
	dir := t.TempDir()
	setup := &sandboxgithub.Setup{DataDir: dir, Novad: exe}
	if err := setup.Prepare(); err != nil {
		t.Fatal(err)
	}
	other := startGitEnvServer(t, server.Config{DataDir: dir, SandboxGitHub: setup})
	h, err := g.cli.HostAdd(ctx, protocol.HostAddParams{
		Name: "fake", Kind: protocol.HostKindSandbox, Transport: protocol.HostTransportDirect,
		HTTPURL: other.URL(), WSURL: other.WSURL(), Token: other.Tokens().Full,
		Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: "not-made-here"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.cli.HostConnect(ctx, h.ID); err != nil {
		t.Fatal(err)
	}
	_, body := getStatus(t, other.URL()+sandboxgithub.LocalLoginPath, other.Tokens().Agent)
	if strings.Contains(body, "gho_") || !strings.Contains(body, "not a sandbox that Nova manages") {
		t.Errorf("an unmanaged host got %s", body)
	}
}

// Nor does one that is added under the ID of a sandbox that was removed. The
// sandbox itself is found again with the next list.
func TestHostOfARemovedSandboxGetsNoGitHubLogin(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	g := newGitHubBox(t, ctx, "gho_managed octocat")
	g.wantToken(t, "gho_managed")
	host, err := g.hub.Store().GetHost(ctx, g.hostID)
	if err != nil {
		t.Fatal(err)
	}
	remove := func() {
		t.Helper()
		if _, err := g.cli.HostRemove(ctx, protocol.HostRemoveParams{ID: g.hostID, AllowHistoryLoss: true}); err != nil {
			t.Fatal(err)
		}
		if res, err := g.cli.SandboxList(ctx, protocol.SandboxListParams{}); err != nil || len(res.Sandboxes) != 0 {
			t.Errorf("sandboxes after the removal: %+v, %v", res, err)
		}
	}
	remove()
	if _, err := g.cli.HostAdd(ctx, protocol.HostAddParams{
		ID: g.hostID, Name: host.Name, Kind: host.Kind, Transport: host.Transport,
		HTTPURL: g.box.URL(), WSURL: g.box.WSURL(), Token: g.box.Tokens().Full, Sandbox: host.Sandbox,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.cli.HostConnect(ctx, g.hostID); err != nil {
		t.Fatal(err)
	}
	g.wantNone(t, "not a sandbox that Nova manages")
	if _, err := g.hub.Store().GetSandbox(ctx, host.Sandbox.SandboxID); err == nil {
		t.Error("connecting made it a sandbox of the hub")
	}

	remove()
	if res, err := g.cli.SandboxList(ctx, protocol.SandboxListParams{Refresh: true}); err != nil || len(res.Sandboxes) != 1 || res.Sandboxes[0].HostID != g.hostID {
		t.Errorf("sandboxes that the provider lists: %+v, %v", res, err)
	}
	if _, err := g.hub.Store().GetHost(ctx, g.hostID); err != nil {
		t.Errorf("its host: %v", err)
	}
}

// What an agent prints of a borrowed login stays out of its transcript.
func TestBorrowedLoginStaysOutOfTranscripts(t *testing.T) {
	ctx := t.Context()
	const token = "gho_0123456789abcdefghij"
	srv := startTestServer(t, provider.NewMockAdapter(provider.MockTurnScript{
		TextChunks: []string{"it is " + token[:9], token[9:] + " indeed"},
		Tools: []provider.MockToolScript{{
			Kind: protocol.TurnItemCommand, ToolName: "sh", Title: "gh auth token", InputSummary: "sh", OutputChunks: []string{token + "\n"},
		}},
	}))
	srv.Engine().SetExtraRedactions(func() map[string]string { return map[string]string{"GH_TOKEN": token} })
	user := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	th, err := user.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := user.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "go"}); err != nil {
		t.Fatal(err)
	}
	var raw string
	eventually(t, 15*time.Second, func() bool {
		res, err := user.MessageList(ctx, protocol.MessageListParams{ThreadID: th.ID})
		if err != nil {
			return false
		}
		b, _ := json.Marshal(res)
		raw = string(b)
		return strings.Contains(raw, "indeed")
	}, "the turn never ended")
	if strings.Contains(raw, "0123456789") || !strings.Contains(raw, "GH_TOKEN") {
		t.Errorf("transcript: %s", raw)
	}
}
