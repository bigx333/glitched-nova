//go:build eval

package evals

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"glitched-nova/internal/browsermcp"
	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/mcp"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/sandboxgithub"
)

// evalEnv owns a live in-process novad Server, connected WebSocket Client, and
// temporary data directory for one real-model evaluation test.
type evalEnv struct {
	DataDir string
	Server  *server.Server
	Client  *client.Client
}

// runEvalTestMain intercepts built-in MCP stdio subcommands (`mcp`,
// `browser-mcp`) when real provider CLIs spawn os.Executable() as Nova's
// injected stdio MCP server during `go test -tags=eval`.
func runEvalTestMain(m *testing.M) int {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "mcp":
			if err := runEvalMCPSubcommand(os.Args[2:]); err != nil {
				fmt.Fprintf(os.Stderr, "evals mcp: %v\n", err)
				return 1
			}
			return 0
		case "browser-mcp":
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			if err := browsermcp.Main(ctx, os.Args[2:], os.Stdin, os.Stdout); err != nil {
				fmt.Fprintf(os.Stderr, "evals browser-mcp: %v\n", err)
				return 1
			}
			return 0
		}
	}
	return m.Run()
}

func runEvalMCPSubcommand(args []string) error {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)

	var (
		dataDir   string
		threadID  string
		threadAlt string
		projID    string
		projAlt   string
	)
	fs.StringVar(&dataDir, "data-dir", "", "Override daemon data directory")
	fs.StringVar(&threadID, "thread", "", "Calling Nova thread ID")
	fs.StringVar(&threadAlt, "thread-id", "", "Alias for --thread")
	fs.StringVar(&projID, "project", "", "Calling Nova project ID")
	fs.StringVar(&projAlt, "project-id", "", "Alias for --project")

	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(threadID) == "" {
		threadID = strings.TrimSpace(threadAlt)
	}
	if strings.TrimSpace(projID) == "" {
		projID = strings.TrimSpace(projAlt)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return mcp.RunStdioWithIO(ctx, strings.TrimSpace(dataDir), threadID, projID, os.Stdin, os.Stdout)
}

// startEvalEnv boots an in-process novad server backed by t.TempDir(), real
// CLI provider adapters (claude, codex, antigravity), and the default sandbox
// registry, then connects a full-scope WebSocket client.
func startEvalEnv(t *testing.T) *evalEnv {
	t.Helper()
	return startEvalEnvIn(t, nil)
}

// startEvalEnvIn is startEvalEnv for the novad of a sandbox, if sandboxSetup is set.
func startEvalEnvIn(t *testing.T, sandboxSetup *sandboxgithub.Setup) *evalEnv {
	t.Helper()

	dataDir := t.TempDir()
	provReg := provider.NewRegistry(
		provider.NewClaudeAdapter(provider.ClaudeConfig{}),
		provider.NewCodexAdapter(provider.CodexConfig{}),
		provider.NewAntigravityAdapter(provider.AntigravityConfig{}),
	)
	sbReg := sandbox.NewDefaultRegistry(dataDir)
	sbReg.AllowBaseEnvInTests = true

	srv, err := server.New(server.Config{
		DataDir:                 dataDir,
		ListenAddr:              "127.0.0.1:0",
		Version:                 "0.1.0-eval",
		BuildID:                 "eval",
		Registry:                provReg,
		Sandboxes:               sbReg,
		DisableCLIUpdateChecker: true,
		SandboxGitHub:           sandboxSetup,
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("server.Start: %v", err)
	}

	bootCfg := protocol.BootstrapConfig{
		HTTPURL:         srv.URL(),
		WSURL:           srv.WSURL(),
		Token:           srv.Tokens().Full,
		Scope:           protocol.ScopeFull,
		ProtocolVersion: protocol.ProtocolVersion,
	}
	cli, err := client.New(client.Options{StaticConfig: &bootCfg})
	if err != nil {
		_ = srv.Shutdown(context.Background())
		t.Fatalf("client.New: %v", err)
	}

	connCtx, connCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer connCancel()
	if err := cli.Connect(connCtx); err != nil {
		_ = cli.Close()
		_ = srv.Shutdown(context.Background())
		t.Fatalf("client.Connect: %v", err)
	}

	t.Cleanup(func() {
		_ = cli.Close()
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer shutCancel()
		_ = srv.Shutdown(shutCtx)
	})

	return &evalEnv{
		DataDir: dataDir,
		Server:  srv,
		Client:  cli,
	}
}

// initEvalGitRepo initializes a minimal temporary git repository for eval
// threads that require a real project workspace.
func initEvalGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Nova Eval",
			"GIT_AUTHOR_EMAIL=eval@nova.local",
			"GIT_COMMITTER_NAME=Nova Eval",
			"GIT_COMMITTER_EMAIL=eval@nova.local",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	runGit("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# Nova Eval Workspace\n"), 0o644); err != nil {
		t.Fatalf("write README.md: %v", err)
	}
	runGit("add", "README.md")
	runGit("commit", "-m", "chore: init eval repo")
	return dir
}

// requireProvider checks live provider.list for providerID on the local host
// and skips the test cleanly when the CLI binary is missing or unauthenticated.
func requireProvider(t *testing.T, cli *client.Client, providerID string) protocol.ProviderInfo {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	res, err := cli.ProviderList(ctx)
	if err != nil {
		t.Fatalf("provider.list failed: %v", err)
	}

	for _, p := range res.Providers {
		if p.HostID != "" && p.HostID != "local" {
			continue
		}
		if p.ID != providerID {
			continue
		}
		if !p.Available || !p.Authenticated {
			t.Skipf(
				"skipping eval: provider %q unavailable or unauthenticated (available=%t authenticated=%t binary=%q err=%q)",
				providerID, p.Available, p.Authenticated, p.BinaryPath, p.Error,
			)
		}
		return p
	}

	t.Skipf("skipping eval: provider %q not reported by provider.list", providerID)
	return protocol.ProviderInfo{}
}

// listHostProviders queries provider.list scoped to a specific hostID (e.g. a
// bootstrapped Docker sandbox host).
func listHostProviders(t *testing.T, ctx context.Context, cli *client.Client, hostID string) []protocol.ProviderInfo {
	t.Helper()
	var out protocol.ProviderListResult
	if err := cli.Call(ctx, protocol.MethodProviderList, protocol.ProviderListParams{HostID: hostID}, &out); err != nil {
		t.Fatalf("provider.list (hostId=%s): %v", hostID, err)
	}
	return out.Providers
}

// waitForTurnSettle polls thread.get and message.list until the thread's turn
// leaves working state and settles, returning the final Thread and Messages.
func waitForTurnSettle(t *testing.T, cli *client.Client, threadID string, timeout time.Duration) (protocol.Thread, []protocol.Message) {
	t.Helper()
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}

	deadline := time.Now().Add(timeout)
	// Allow brief startup grace for async auto-start turns (e.g. CaptainCreate AutoStart)
	// before treating an empty idle thread as settled.
	startGraceDeadline := time.Now().Add(15 * time.Second)
	sawActivity := false

	var (
		lastThread protocol.Thread
		lastMsgs   []protocol.Message
	)

	for time.Now().Before(deadline) {
		pollCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		th, terr := cli.ThreadGet(pollCtx, threadID)
		if terr != nil {
			cancel()
			var rpcErr *protocol.RPCError
			if errors.As(terr, &rpcErr) && rpcErr.Code == protocol.ErrCodeNotFound {
				notifSummary := fetchRecentNotificationsSummary(cli, threadID)
				t.Fatalf("thread %s disappeared while waiting for turn settle (likely failed newborn captain cleanup): %v%s",
					threadID, terr, notifSummary)
			}
			time.Sleep(500 * time.Millisecond)
			continue
		}

		msgRes, merr := cli.MessageList(pollCtx, protocol.MessageListParams{
			ThreadID: threadID,
			Limit:    200,
		})
		cancel()
		if merr != nil {
			time.Sleep(500 * time.Millisecond)
			continue
		}

		lastThread = *th
		lastMsgs = msgRes.Messages

		if th.Status == protocol.ThreadStatusWorking ||
			th.ActiveRunID != "" ||
			th.LastTurnEndedAt != nil ||
			th.LastError != "" ||
			len(lastMsgs) > 0 {
			sawActivity = true
		}

		if !sawActivity && time.Now().Before(startGraceDeadline) {
			time.Sleep(250 * time.Millisecond)
			continue
		}

		if th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != "" {
			time.Sleep(500 * time.Millisecond)
			continue
		}

		if hasStreamingAssistantMessage(lastMsgs) {
			time.Sleep(300 * time.Millisecond)
			continue
		}

		// Once activity was observed and status has left working with no active run
		// or streaming message, the turn has settled.
		return lastThread, lastMsgs
	}

	t.Fatalf(
		"timed out after %s waiting for thread %s to settle (status=%q activeRun=%q lastError=%q messages=%d)",
		timeout, threadID, lastThread.Status, lastThread.ActiveRunID, lastThread.LastError, len(lastMsgs),
	)
	return lastThread, lastMsgs
}

func hasStreamingAssistantMessage(msgs []protocol.Message) bool {
	for _, m := range msgs {
		if m.Role == protocol.RoleAssistant && strings.EqualFold(strings.TrimSpace(m.Status), "streaming") {
			return true
		}
	}
	return false
}

func fetchRecentNotificationsSummary(cli *client.Client, threadID string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := cli.SettingsNotificationList(ctx, protocol.SettingsNotifListParams{Limit: 10})
	if err != nil || res == nil || len(res.Notifications) == 0 {
		return ""
	}
	var lines []string
	for _, n := range res.Notifications {
		if threadID == "" || n.ThreadID == threadID || n.Kind == "error" {
			lines = append(lines, fmt.Sprintf("[%s] %s: %s", n.Kind, n.Title, n.Body))
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return "\nrecent notifications:\n  " + strings.Join(lines, "\n  ")
}

var providerSchemaErrorNeedles = []string{
	"invalid_argument",
	"code 400",
	"missing field",
	"function_declarations",
}

// assertNoProviderSchemaErrors fails immediately if any message contains
// provider schema-validation errors such as INVALID_ARGUMENT, code 400,
// missing field, or function_declarations.
func assertNoProviderSchemaErrors(t *testing.T, msgs []protocol.Message) {
	t.Helper()
	for _, m := range msgs {
		checkSchemaErrorText(t, fmt.Sprintf("message %s (role=%s status=%s)", m.ID, m.Role, m.Status), m.Text)
		checkSchemaErrorText(t, fmt.Sprintf("message %s reasoning", m.ID), m.Reasoning)
		for i, part := range m.Parts {
			checkSchemaErrorText(t, fmt.Sprintf("message %s part[%d] (%s)", m.ID, i, part.Type), part.Text)
		}
	}
}

func assertNoSchemaErrorString(t *testing.T, label, text string) {
	t.Helper()
	checkSchemaErrorText(t, label, text)
}

func checkSchemaErrorText(t *testing.T, label, text string) {
	t.Helper()
	if strings.TrimSpace(text) == "" {
		return
	}
	lower := strings.ToLower(text)
	for _, needle := range providerSchemaErrorNeedles {
		if strings.Contains(lower, needle) {
			t.Fatalf("detected provider schema error (%q) in %s:\n%s", needle, label, truncateEvalText(text, 1200))
		}
	}
}

func assistantResponseText(msgs []protocol.Message) string {
	var b strings.Builder
	for _, m := range msgs {
		if m.Role != protocol.RoleAssistant {
			continue
		}
		if txt := strings.TrimSpace(m.Text); txt != "" {
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(txt)
			continue
		}
		for _, p := range m.Parts {
			if p.Type == "text" {
				if txt := strings.TrimSpace(p.Text); txt != "" {
					if b.Len() > 0 {
						b.WriteByte('\n')
					}
					b.WriteString(txt)
				}
			}
		}
	}
	return strings.TrimSpace(b.String())
}

func truncateEvalText(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "...(truncated)"
}
