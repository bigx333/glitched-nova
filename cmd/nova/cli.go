//go:build !android && !ios

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/browsermcp"
	"glitched-nova/internal/client"
	"glitched-nova/internal/cliflags"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/daemon/mcp"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/poolcli"
	"glitched-nova/internal/protocol"
)

var (
	appVersion = "0.1.0-dev"
	buildID    = "local"
)

type cliExitError struct {
	code int
	err  error
}

func (e *cliExitError) Error() string {
	if e.err != nil {
		return e.err.Error()
	}
	return fmt.Sprintf("exit status %d", e.code)
}

func (e *cliExitError) Unwrap() error { return e.err }

// dispatchCLI inspects args[1:] and runs headless CLI subcommands BEFORE any
// MyGo AppKit initialization. Returns (true, err) when a CLI subcommand was
// handled, or (false, nil) to continue into GUI mode.
func dispatchCLI(args []string, stdout, stderr io.Writer) (bool, error) {
	handled, err := runCommand(args, stdout, stderr)
	return handled, cliflags.Done(err)
}

func runCommand(args []string, stdout, stderr io.Writer) (bool, error) {
	if len(args) == 0 {
		return false, nil
	}
	switch args[0] {
	case "daemon":
		return true, runDaemonCLI(args[1:], stdout, stderr)
	case "mcp":
		return true, runMCPCLI(args[1:], os.Stdin, stdout, stderr)
	case "browser-mcp":
		return true, runBrowserMCPCLI(args[1:], os.Stdin, stdout, stderr)
	case "status":
		return true, runStatusCLI(args[1:], stdout, stderr)
	case "stop":
		return true, runStopCLI(args[1:], stdout, stderr)
	case "pair":
		return true, runPairCLI(args[1:], stdout, stderr)
	case "hub":
		return true, runHubCLI(args[1:], stdout, stderr)
	case "pool":
		return true, runPoolCLI("nova", args[1:], stdout, stderr)
	case "version", "--version", "-v":
		fmt.Fprintf(stdout, "nova %s (build %s, protocol v%d)\n", appVersion, lifecycle.ExecutableBuildID(buildID), protocol.ProtocolVersion)
		return true, nil
	case "help", "--help", "-h":
		printUsage(stdout)
		return true, nil
	default:
		// Flags and links are for the app; any other word is a command that
		// doesn't exist, and opening a window is no answer to that.
		if strings.HasPrefix(args[0], "-") || strings.Contains(args[0], "://") {
			return false, nil
		}
		return true, fmt.Errorf("unknown command %q (run `nova help` for usage)", args[0])
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintf(w, `Glitched Nova %s (protocol v%d)

Usage:
  nova [gui flags]                                                Launch native macOS GUI
       [--hub URL] [--hub-pair CODE] [--hub-token-env E] [--hub-token-file F]
  nova daemon [--data-dir D] [--listen ADDR] [--port P] [--dev]   Run local novad server in foreground
              [--remote-token-file F] [--remote-token-env E]
  nova hub    <list|add|use|remove> [flags]                       Manage saved local & remote hubs
  nova pair   [--data-dir D] [--ttl 10m] [--dev] [--json]         Generate a one-time pairing code
  nova mcp         [--data-dir D] --thread T [--project P] [--dev] Run stdio MCP JSON-RPC 2.0 server
  nova browser-mcp -dir D [-thread T]                              Run stdio MCP bridge for Nova browser pane
  nova status [--data-dir D] [--dev] [--json]                     Probe running local daemon status
  nova pool   <status|account|routing|config|bypass|token> [...]   Manage the Claude/Codex account pool (nova pool --help)
  nova stop   [--data-dir D] [--dev]                              Stop running local daemon
  nova version                                                    Print version, build ID, and protocol version
`, appVersion, protocol.ProtocolVersion)
}

func runPoolCLI(bin string, args []string, stdout, stderr io.Writer) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return poolcli.Run(ctx, bin, args, poolcli.Env{Stdin: os.Stdin, Stdout: stdout, Stderr: stderr, Dial: poolcli.DialDaemon})
}

func resolveCLIPaths(dataDir string, port int, dev bool) (lifecycle.Paths, error) {
	mode := lifecycle.ModeProd
	if dev {
		mode = lifecycle.ModeDev
	}
	cfg := lifecycle.PathConfig{
		Mode:    mode,
		DataDir: dataDir,
	}
	if port == 0 {
		cfg.EphemeralPort = true
		cfg.Port = 0
	} else if port > 0 {
		cfg.Port = port
	} else if strings.TrimSpace(dataDir) != "" || strings.TrimSpace(os.Getenv(lifecycle.EnvDataDir)) != "" {
		// Isolated custom data directories without an explicit port default to an
		// OS-assigned ephemeral port so they never collide with a running prod/dev daemon.
		cfg.EphemeralPort = true
		cfg.Port = 0
	}
	return lifecycle.ResolvePaths(cfg)
}

func runDaemonCLI(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("daemon", flag.ContinueOnError)

	var (
		dataDir         string
		listen          string
		port            int
		remoteTokenFile string
		remoteTokenEnv  string
		dev             bool
		checkSQLitePath string
	)
	fs.StringVar(&dataDir, "data-dir", "", "Override daemon data directory")
	fs.StringVar(&listen, "listen", "", "Listen address (default 127.0.0.1:<port>; non-loopback requires remote token)")
	fs.IntVar(&port, "port", -1, "Listen port on 127.0.0.1 (0 for ephemeral)")
	fs.StringVar(&remoteTokenFile, "remote-token-file", "", "Path to 0600 file containing static remote bearer token")
	fs.StringVar(&remoteTokenEnv, "remote-token-env", lifecycle.EnvRemoteToken, "Env var containing static remote bearer token")
	fs.BoolVar(&dev, "dev", false, "Run in isolated development mode (~/.glitched-nova-dev, port 28481)")
	fs.StringVar(&checkSQLitePath, "check-sqlite", "", "Verify SQLite WAL availability at path and exit")

	if err := cliflags.Parse(fs, args, stdout, stderr, 0); err != nil {
		return err
	}

	if checkSQLitePath != "" {
		return checkSQLite(checkSQLitePath, stdout)
	}

	paths, err := resolveCLIPaths(dataDir, port, dev)
	if err != nil {
		return err
	}

	listenAddr := strings.TrimSpace(listen)
	explicitListen := listenAddr != ""
	if listenAddr == "" {
		listenAddr = fmt.Sprintf("127.0.0.1:%d", paths.Port)
	}
	defaultPort := lifecycle.DefaultPort(paths.Mode)
	allowEphemeralFallback := !explicitListen && (port < 0 || port == defaultPort)
	strictListenAddr := explicitListen || (port > 0 && port != defaultPort)

	remoteTok, tokErr := lifecycle.ReadRemoteTokenWithEnv(remoteTokenFile, remoteTokenEnv)
	// Only "nothing configured" means no remote access: a file that was named
	// and isn't there is an error.
	if tokErr != nil && !(errors.Is(tokErr, os.ErrNotExist) && strings.TrimSpace(remoteTokenFile) == "") {
		return fmt.Errorf("read remote token: %w", tokErr)
	}
	if !lifecycle.IsLoopbackListenAddr(listenAddr) && remoteTok == "" {
		return fmt.Errorf("refusing to bind non-loopback listen address %q without remote auth (provide --remote-token-file or %s)", listenAddr, remoteTokenEnv)
	}
	if envName := strings.TrimSpace(remoteTokenEnv); envName != "" {
		_ = os.Unsetenv(envName)
	}
	_ = os.Unsetenv(lifecycle.EnvRemoteToken)

	claim, err := lifecycle.ClaimDataDir(context.Background(), paths.DataDir, listenAddr, allowEphemeralFallback, lifecycle.ClaimWait)
	if errors.Is(err, lifecycle.ErrLockAlreadyHeld) {
		return &cliExitError{code: lifecycle.ExitCodeAlreadyOwned, err: fmt.Errorf("daemon already running for %s: %w", paths.DataDir, err)}
	} else if err != nil {
		return err
	}
	defer claim.Release()
	if err := lifecycle.EnsureDataDir(paths); err != nil {
		return err
	}
	hostID, err := lifecycle.EnsureHostID(paths.DataDir)
	if err != nil {
		return fmt.Errorf("ensure host-id: %w", err)
	}

	var tokens *lifecycle.TokenPair
	if remoteTok != "" {
		agentTok, genErr := lifecycle.GenerateToken()
		if genErr != nil {
			return fmt.Errorf("generate agent token: %w", genErr)
		}
		tokens = &lifecycle.TokenPair{Full: remoteTok, Agent: agentTok}
	}

	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	ctx, requestStop := context.WithCancel(ctx)
	defer requestStop()

	srv, err := server.New(server.Config{
		Listener:         claim.Listener,
		SkipLock:         true, // has it, like the port
		DataDir:          paths.DataDir,
		ListenAddr:       listenAddr,
		Version:          appVersion,
		BuildID:          lifecycle.ExecutableBuildID(buildID),
		SocketPath:       paths.SocketFile,
		Tokens:           tokens,
		RemoteToken:      remoteTok,
		StrictListenAddr: strictListenAddr,
		// Signals stay caught: a stop also sends SIGTERM, which would end the
		// daemon in the middle of its shutdown.
		OnShutdown: requestStop,
	})
	if err != nil {
		return err
	}

	if err := srv.Start(ctx); err != nil {
		return err
	}

	fmt.Fprintf(stdout, "novad %s listening on %s (hostId=%s, dataDir=%s, pid=%d)\n", appVersion, srv.URL(), hostID, paths.DataDir, os.Getpid())

	<-ctx.Done()

	shutCtx, cancel := context.WithTimeout(context.Background(), lifecycle.ShutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutCtx); err != nil {
		return fmt.Errorf("shutdown daemon: %w", err)
	}
	return nil
}

type statusOutput struct {
	Running         bool   `json:"running"`
	Ready           bool   `json:"ready"`
	PID             int    `json:"pid,omitempty"`
	Port            int    `json:"port,omitempty"`
	HTTPURL         string `json:"httpUrl,omitempty"`
	WSURL           string `json:"wsUrl,omitempty"`
	DataDir         string `json:"dataDir"`
	Version         string `json:"version,omitempty"`
	ProtocolVersion int    `json:"protocolVersion"`
	ActiveRuns      int    `json:"activeRuns"`
	ActiveTerminals int    `json:"activeTerminals"`
	UptimeSeconds   int64  `json:"uptimeSeconds,omitempty"`
	Error           string `json:"error,omitempty"`
}

func runStatusCLI(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)

	var (
		dataDir string
		dev     bool
		asJSON  bool
	)
	fs.StringVar(&dataDir, "data-dir", "", "Override daemon data directory")
	fs.BoolVar(&dev, "dev", false, "Probe isolated development daemon")
	fs.BoolVar(&asJSON, "json", false, "Emit structured JSON output")

	if err := cliflags.Parse(fs, args, stdout, stderr, 0); err != nil {
		return err
	}

	paths, err := resolveCLIPaths(dataDir, -1, dev)
	if err != nil {
		return err
	}

	mgr, err := lifecycle.NewDaemonManager(lifecycle.ManagerOptions{Paths: paths})
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	health, info, probeErr := mgr.Probe(ctx)
	out := statusOutput{
		DataDir:         paths.DataDir,
		Port:            info.Port,
		HTTPURL:         info.HTTPURL,
		WSURL:           info.WSURL,
		ProtocolVersion: protocol.ProtocolVersion,
	}
	if out.Port == 0 {
		out.Port = paths.Port
	}
	if probeErr == nil && health != nil {
		out.Running = true
		out.Ready = health.Ready
		out.PID = health.PID
		if out.PID == 0 {
			out.PID = info.PID
		}
		out.Version = health.Version
		if health.ProtocolVersion > 0 {
			out.ProtocolVersion = health.ProtocolVersion
		}
		out.ActiveRuns = health.ActiveRuns
		out.ActiveTerminals = health.ActiveTerminals
		out.UptimeSeconds = health.UptimeSeconds
	} else if probeErr != nil {
		out.Error = probeErr.Error()
	}

	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out)
	} else if out.Running {
		fmt.Fprintf(stdout, "novad running (pid=%d, port=%d, version=%s, protocol=v%d, ready=%t, activeRuns=%d, activeTerminals=%d, dataDir=%s)\n",
			out.PID, out.Port, out.Version, out.ProtocolVersion, out.Ready, out.ActiveRuns, out.ActiveTerminals, out.DataDir)
	} else {
		fmt.Fprintf(stdout, "novad not running (dataDir=%s, port=%d): %s\n", out.DataDir, out.Port, out.Error)
	}

	if !out.Running {
		return &cliExitError{code: 1}
	}
	return nil
}

func runStopCLI(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("stop", flag.ContinueOnError)

	var (
		dataDir string
		dev     bool
	)
	fs.StringVar(&dataDir, "data-dir", "", "Override daemon data directory")
	fs.BoolVar(&dev, "dev", false, "Stop isolated development daemon")

	if err := cliflags.Parse(fs, args, stdout, stderr, 0); err != nil {
		return err
	}

	paths, err := resolveCLIPaths(dataDir, -1, dev)
	if err != nil {
		return err
	}

	mgr, err := lifecycle.NewDaemonManager(lifecycle.ManagerOptions{Paths: paths})
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*lifecycle.DefaultStopWait)
	defer cancel()

	if err := mgr.Stop(ctx); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "novad stopped (dataDir=%s)\n", paths.DataDir)
	return nil
}

type pairCLIOutput struct {
	Code             string    `json:"code"`
	HostID           string    `json:"hostId"`
	ExpiresAt        time.Time `json:"expiresAt"`
	LocalAddress     string    `json:"localAddress,omitempty"`
	TailscaleAddress string    `json:"tailscaleAddress,omitempty"`
}

func runPairCLI(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("pair", flag.ContinueOnError)

	var (
		dataDir string
		dev     bool
		ttl     time.Duration
		label   string
		asJSON  bool
	)
	fs.StringVar(&dataDir, "data-dir", "", "Override daemon data directory")
	fs.BoolVar(&dev, "dev", false, "Connect to isolated development daemon (~/.glitched-nova-dev)")
	fs.DurationVar(&ttl, "ttl", lifecycle.DefaultPairingCodeTTL, "Pairing code validity duration (e.g. 10m)")
	fs.StringVar(&label, "label", "", "Optional label for the paired client")
	fs.BoolVar(&asJSON, "json", false, "Emit structured JSON output")

	if err := cliflags.Parse(fs, args, stdout, stderr, 0); err != nil {
		return err
	}
	if ttl <= 0 {
		ttl = lifecycle.DefaultPairingCodeTTL
	}

	paths, err := resolveCLIPaths(dataDir, -1, dev)
	if err != nil {
		return err
	}

	info, err := lifecycle.ReadDaemonInfo(paths.DataDir)
	if err != nil {
		return fmt.Errorf("read daemon info (%s): %w (is novad running?)", paths.DataDir, err)
	}
	tok, err := lifecycle.ReadToken(paths.TokenFile)
	if err != nil {
		return fmt.Errorf("read daemon token (%s): %w", paths.TokenFile, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	bootCfg := protocol.BootstrapConfig{
		HTTPURL:         info.HTTPURL,
		WSURL:           info.WSURL,
		Token:           tok,
		Scope:           protocol.ScopeFull,
		ProtocolVersion: protocol.ProtocolVersion,
	}
	cli, err := client.New(client.Options{
		StaticConfig: &bootCfg,
	})
	if err != nil {
		return fmt.Errorf("init daemon client: %w", err)
	}
	defer func() { _ = cli.Close() }()

	if err := cli.Connect(ctx); err != nil {
		return fmt.Errorf("connect to novad (%s): %w", paths.DataDir, err)
	}

	pc, err := cli.HostPairCreate(ctx, protocol.HostPairCreateParams{
		Label:      strings.TrimSpace(label),
		TTLSeconds: max(1, int(ttl.Seconds())), // the daemon takes 0 for "not given"
	})
	if err != nil {
		return fmt.Errorf("create pairing code: %w", err)
	}

	localAddr := strings.TrimSpace(pc.HTTPURL)
	if localAddr == "" {
		if info, ierr := cli.DaemonInfo(ctx); ierr == nil && info != nil {
			localAddr = strings.TrimSpace(info.HTTPURL)
		}
	}

	tailscaleAddr := ""
	tsCtx, tsCancel := context.WithTimeout(ctx, 2*time.Second)
	if tsRes, terr := cli.HostDiscoverTailscale(tsCtx, protocol.HostDiscoverTailscaleParams{}); terr == nil && tsRes != nil && strings.TrimSpace(tsRes.SelfDNSName) != "" {
		port := extractCLIURLPort(localAddr, paths.Port)
		if port > 0 {
			tailscaleAddr = fmt.Sprintf("http://%s:%d", strings.TrimSpace(tsRes.SelfDNSName), port)
		} else {
			tailscaleAddr = "http://" + strings.TrimSpace(tsRes.SelfDNSName)
		}
	}
	tsCancel()

	out := pairCLIOutput{
		Code:             pc.Code,
		HostID:           pc.HostID,
		ExpiresAt:        pc.ExpiresAt,
		LocalAddress:     localAddr,
		TailscaleAddress: tailscaleAddr,
	}

	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	}

	fmt.Fprintf(stdout, "Pairing code: %s\n", out.Code)
	fmt.Fprintf(stdout, "Expires at:   %s (%s)\n", out.ExpiresAt.Format(time.RFC3339), ttl.Round(time.Second))
	if out.HostID != "" {
		fmt.Fprintf(stdout, "Host ID:      %s\n", out.HostID)
	}
	if out.LocalAddress != "" {
		fmt.Fprintf(stdout, "Local addr:   %s\n", out.LocalAddress)
	}
	if out.TailscaleAddress != "" {
		fmt.Fprintf(stdout, "Tailscale:    %s\n", out.TailscaleAddress)
	}
	return nil
}

func extractCLIURLPort(rawURL string, fallback int) int {
	if u, err := url.Parse(strings.TrimSpace(rawURL)); err == nil && u.Host != "" {
		if _, pStr, serr := net.SplitHostPort(u.Host); serr == nil {
			var p int
			if _, ferr := fmt.Sscanf(pStr, "%d", &p); ferr == nil && p > 0 {
				return p
			}
		}
	}
	return fallback
}

func runMCPCLI(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)

	var (
		dataDir   string
		dev       bool
		threadID  string
		threadAlt string
		projID    string
		projAlt   string
	)
	fs.StringVar(&dataDir, "data-dir", "", "Override daemon data directory")
	fs.BoolVar(&dev, "dev", false, "Connect to isolated development daemon (~/.glitched-nova-dev)")
	fs.StringVar(&threadID, "thread", "", "Calling Nova thread ID to pin MCP tools to")
	fs.StringVar(&threadAlt, "thread-id", "", "Alias for --thread")
	fs.StringVar(&projID, "project", "", "Calling Nova project ID")
	fs.StringVar(&projAlt, "project-id", "", "Alias for --project")

	if err := cliflags.Parse(fs, args, stdout, stderr, 0); err != nil {
		return err
	}

	resolvedDir := strings.TrimSpace(dataDir)
	if resolvedDir == "" {
		paths, err := resolveCLIPaths("", -1, dev)
		if err != nil {
			return err
		}
		resolvedDir = paths.DataDir
	}
	if strings.TrimSpace(threadID) == "" {
		threadID = strings.TrimSpace(threadAlt)
	}
	if strings.TrimSpace(projID) == "" {
		projID = strings.TrimSpace(projAlt)
	}

	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	return mcp.RunStdioWithIO(ctx, resolvedDir, threadID, projID, stdin, stdout)
}

func runBrowserMCPCLI(args []string, stdin io.Reader, stdout, _ io.Writer) error {
	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	return browsermcp.Main(ctx, args, stdin, stdout)
}

func checkSQLite(dbPath string, stdout io.Writer) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return err
	}
	db, err := sqlite.Open(ctx, dbPath, sqlite.OpenOptions{BusyTimeout: 5 * time.Second})
	if err != nil {
		return err
	}
	defer db.Close()
	rows, err := db.Query(ctx, "PRAGMA journal_mode = WAL")
	if err != nil {
		return err
	}
	if len(rows.Values) != 1 || len(rows.Values[0]) != 1 || !strings.EqualFold(fmt.Sprint(rows.Values[0][0]), "wal") {
		return fmt.Errorf("unexpected journal_mode: %+v", rows.Values)
	}
	if _, err := db.Execute(ctx, "CREATE TABLE IF NOT EXISTS _nova_check (id INTEGER PRIMARY KEY, val TEXT)"); err != nil {
		return err
	}
	if _, err := db.Execute(ctx, "INSERT OR REPLACE INTO _nova_check (id, val) VALUES (1, 'ok')"); err != nil {
		return err
	}
	got, err := db.Query(ctx, "SELECT val FROM _nova_check WHERE id = 1")
	if err != nil {
		return err
	}
	if len(got.Values) != 1 || len(got.Values[0]) != 1 || got.Values[0][0] != "ok" {
		return fmt.Errorf("unexpected query result: %+v", got.Values)
	}
	fmt.Fprintf(stdout, "sqlite ok (WAL verified at %s)\n", dbPath)
	return nil
}

type hubCLIItem struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Kind        client.HubKind `json:"kind"`
	Address     string         `json:"address,omitempty"`
	TokenHeader string         `json:"tokenHeader,omitempty"`
	HostID      string         `json:"hostId,omitempty"`
	Hostname    string         `json:"hostname,omitempty"`
	Platform    string         `json:"platform,omitempty"`
	Arch        string         `json:"arch,omitempty"`
	Version     string         `json:"version,omitempty"`
	Active      bool           `json:"active"`
}

type hubCLIListOutput struct {
	ActiveHubID string       `json:"activeHubId"`
	Hubs        []hubCLIItem `json:"hubs"`
}

func printHubUsage(w io.Writer) {
	fmt.Fprintf(w, `Usage:
  nova hub list   [--data-dir D] [--dev] [--json]
  nova hub add    [--data-dir D] [--dev] --address URL [--pair CODE | --token-env E | --token-file F]
                  [--token-header H] [--name N] [--use] [--json]
  nova hub use    [--data-dir D] [--dev] [--json] <local|id|name>
  nova hub remove [--data-dir D] [--dev] [--json] <id|name>
`)
}

func runHubCLI(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		printHubUsage(stdout)
		return nil
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "list", "ls":
		return runHubListCLI(rest, stdout, stderr)
	case "add":
		return runHubAddCLI(rest, stdout, stderr)
	case "use", "switch":
		return runHubUseCLI(rest, stdout, stderr)
	case "remove", "rm", "delete":
		return runHubRemoveCLI(rest, stdout, stderr)
	default:
		printHubUsage(stderr)
		return fmt.Errorf("unknown hub subcommand %q", sub)
	}
}

// reorderFlagsBeforePositionals allows flags like --data-dir and --json to appear
// either before or after positional arguments such as <id|name>.
func reorderFlagsBeforePositionals(args []string, valueFlags map[string]bool) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			flags = append(flags, a)
			if !strings.Contains(a, "=") {
				name := strings.TrimLeft(a, "-")
				if valueFlags[name] && i+1 < len(args) {
					i++
					flags = append(flags, args[i])
				}
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(flags, pos...)
}

func openCLIHubStore(dataDir string, dev bool) (*client.HubStore, lifecycle.Paths, error) {
	paths, err := resolveCLIPaths(dataDir, -1, dev)
	if err != nil {
		return nil, lifecycle.Paths{}, err
	}
	store := client.NewHubStore(paths.DataDir, newHubSecretStore(paths.DataDir, true))
	return store, paths, nil
}

func runHubListCLI(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("hub list", flag.ContinueOnError)

	var (
		dataDir string
		dev     bool
		asJSON  bool
	)
	fs.StringVar(&dataDir, "data-dir", "", "Override Nova data directory")
	fs.BoolVar(&dev, "dev", false, "Use isolated development data directory (~/.glitched-nova-dev)")
	fs.BoolVar(&asJSON, "json", false, "Emit structured JSON output")

	if err := cliflags.Parse(fs, reorderFlagsBeforePositionals(args, map[string]bool{"data-dir": true}), stdout, stderr, 0); err != nil {
		return err
	}

	store, _, err := openCLIHubStore(dataDir, dev)
	if err != nil {
		return err
	}
	profiles, activeID, err := store.List()
	if err != nil {
		return err
	}

	items := make([]hubCLIItem, 0, len(profiles))
	for _, p := range profiles {
		items = append(items, hubCLIItem{
			ID:          p.ID,
			Name:        p.Name,
			Kind:        p.Kind,
			Address:     p.Address,
			TokenHeader: p.TokenHeader,
			HostID:      p.HostID,
			Hostname:    p.Hostname,
			Platform:    p.Platform,
			Arch:        p.Arch,
			Version:     p.Version,
			Active:      p.ID == activeID,
		})
	}

	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(hubCLIListOutput{
			ActiveHubID: activeID,
			Hubs:        items,
		})
	}

	for _, item := range items {
		marker := " "
		if item.Active {
			marker = "*"
		}
		addr := item.Address
		if addr == "" {
			addr = "local daemon"
		}
		meta := strings.Trim(item.Platform+"/"+item.Arch, "/")
		if meta != "" {
			meta = " [" + meta + "]"
		}
		fmt.Fprintf(stdout, "%s %-18s %-8s %s (%s)%s\n", marker, item.Name, item.Kind, addr, item.ID, meta)
	}
	return nil
}

func runHubAddCLI(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("hub add", flag.ContinueOnError)

	var (
		dataDir     string
		dev         bool
		address     string
		pairCode    string
		tokenEnv    string
		tokenFile   string
		tokenHeader string
		name        string
		activate    bool
		asJSON      bool
	)
	fs.StringVar(&dataDir, "data-dir", "", "Override Nova data directory")
	fs.BoolVar(&dev, "dev", false, "Use isolated development data directory (~/.glitched-nova-dev)")
	fs.StringVar(&address, "address", "", "Remote hub URL (e.g. https://my-hub.tailnet:3773)")
	fs.StringVar(&pairCode, "pair", "", "One-time pairing code generated on the hub (NOVA-XXXX-XXXX)")
	fs.StringVar(&tokenEnv, "token-env", "", "Environment variable containing remote hub bearer token")
	fs.StringVar(&tokenFile, "token-file", "", "Path to 0600 file containing remote hub bearer token")
	fs.StringVar(&tokenHeader, "token-header", "", "Custom HTTP header for remote hub token")
	fs.StringVar(&name, "name", "", "Display name for the saved hub profile")
	fs.BoolVar(&activate, "use", false, "Set this hub as the active default hub")
	fs.BoolVar(&asJSON, "json", false, "Emit structured JSON output")

	valFlags := map[string]bool{
		"data-dir":     true,
		"address":      true,
		"pair":         true,
		"token-env":    true,
		"token-file":   true,
		"token-header": true,
		"name":         true,
	}
	if err := cliflags.Parse(fs, reorderFlagsBeforePositionals(args, valFlags), stdout, stderr, 1); err != nil {
		return err
	}

	if strings.TrimSpace(address) == "" && fs.NArg() > 0 {
		address = fs.Arg(0)
	}
	httpBase, _, err := client.NormalizeHubAddress(address)
	if err != nil {
		return err
	}

	store, _, err := openCLIHubStore(dataDir, dev)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var (
		token string
		prof  client.HubProfile
	)
	if strings.TrimSpace(pairCode) != "" {
		redeemed, health, err := client.RedeemPairingCode(ctx, nil, httpBase, pairCode, defaultHubClientLabel())
		if err != nil {
			return fmt.Errorf("redeem pairing code: %w", err)
		}
		token = redeemed.Token
		hostname := nonEmptyStr(redeemed.Name, hostFromAddress(httpBase))
		prof = client.HubProfile{
			Name:        nonEmptyStr(name, hostname),
			Kind:        client.HubKindRemote,
			Address:     httpBase,
			TokenHeader: strings.TrimSpace(tokenHeader),
			HostID:      nonEmptyStr(redeemed.HostID, health.HostID),
			Hostname:    hostname,
			Platform:    nonEmptyStr(redeemed.Platform, health.Platform),
			Arch:        nonEmptyStr(redeemed.Arch, health.Arch),
			Version:     nonEmptyStr(redeemed.Version, health.Version),
		}
	} else {
		switch {
		case strings.TrimSpace(tokenFile) != "":
			token, err = lifecycle.ReadToken(tokenFile)
			if err != nil {
				return fmt.Errorf("read --token-file: %w", err)
			}
		case strings.TrimSpace(tokenEnv) != "":
			token = strings.TrimSpace(os.Getenv(strings.TrimSpace(tokenEnv)))
			if token == "" {
				return fmt.Errorf("environment variable %s is empty", tokenEnv)
			}
		default:
			token = strings.TrimSpace(os.Getenv(envHubToken))
		}
		if token == "" {
			return errors.New("provide --pair, --token-file, --token-env, or NOVA_HUB_TOKEN")
		}
		health, info, err := client.TestHubAuth(ctx, nil, httpBase, token, tokenHeader, "")
		if err != nil {
			return fmt.Errorf("verify remote hub auth: %w", err)
		}
		hostname := hostFromAddress(httpBase)
		prof = client.HubProfile{
			Name:        nonEmptyStr(name, hostname),
			Kind:        client.HubKindRemote,
			Address:     httpBase,
			TokenHeader: strings.TrimSpace(tokenHeader),
			HostID:      nonEmptyStr(info.HostID, health.HostID),
			Hostname:    hostname,
			Platform:    nonEmptyStr(info.Platform, health.Platform),
			Arch:        nonEmptyStr(info.Arch, health.Arch),
			Version:     nonEmptyStr(info.Version, health.Version),
		}
	}

	// Deduplicate by pinned HostID or normalized address.
	if existing, _, lerr := store.List(); lerr == nil {
		for _, p := range existing {
			if p.Kind != client.HubKindRemote {
				continue
			}
			if (prof.HostID != "" && p.HostID == prof.HostID) || strings.EqualFold(p.Address, httpBase) {
				prof.ID = p.ID
				if strings.TrimSpace(name) == "" && p.Name != "" {
					prof.Name = p.Name
				}
				break
			}
		}
	}

	saved, err := store.Save(prof, token)
	if err != nil {
		return err
	}
	if activate {
		if err := store.SetActive(saved.ID); err != nil {
			return err
		}
	} else if _, activeID, err := store.List(); err == nil {
		// Adding the hub in use again, say with a new token, leaves it in use.
		activate = activeID == saved.ID
	}

	item := hubCLIItem{
		ID:          saved.ID,
		Name:        saved.Name,
		Kind:        saved.Kind,
		Address:     saved.Address,
		TokenHeader: saved.TokenHeader,
		HostID:      saved.HostID,
		Hostname:    saved.Hostname,
		Platform:    saved.Platform,
		Arch:        saved.Arch,
		Version:     saved.Version,
		Active:      activate,
	}
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(item)
	}
	suffix := ""
	if activate {
		suffix = " (active)"
	}
	fmt.Fprintf(stdout, "Added hub %s (%s) -> %s%s\n", saved.Name, saved.ID, saved.Address, suffix)
	return nil
}

// errTooManyHubWords stops a name with a space that isn't quoted from meaning
// the hub that has its first word for a name.
func errTooManyHubWords(words []string) error {
	return fmt.Errorf("one hub at a time: quote a name with spaces, as in %q", strings.Join(words, " "))
}

func runHubUseCLI(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("hub use", flag.ContinueOnError)

	var (
		dataDir string
		dev     bool
		asJSON  bool
	)
	fs.StringVar(&dataDir, "data-dir", "", "Override Nova data directory")
	fs.BoolVar(&dev, "dev", false, "Use isolated development data directory (~/.glitched-nova-dev)")
	fs.BoolVar(&asJSON, "json", false, "Emit structured JSON output")

	if err := cliflags.Parse(fs, reorderFlagsBeforePositionals(args, map[string]bool{"data-dir": true}), stdout, stderr, len(args)); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: nova hub use <local|id|name>")
	}
	if fs.NArg() > 1 {
		return errTooManyHubWords(fs.Args())
	}
	selector := strings.TrimSpace(fs.Arg(0))

	store, _, err := openCLIHubStore(dataDir, dev)
	if err != nil {
		return err
	}
	prof, ok, err := store.Resolve(selector)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("hub %q not found: %w", selector, client.ErrHubNotFound)
	}
	if err := store.SetActive(prof.ID); err != nil {
		return err
	}

	item := hubCLIItem{
		ID:          prof.ID,
		Name:        prof.Name,
		Kind:        prof.Kind,
		Address:     prof.Address,
		TokenHeader: prof.TokenHeader,
		HostID:      prof.HostID,
		Hostname:    prof.Hostname,
		Platform:    prof.Platform,
		Arch:        prof.Arch,
		Version:     prof.Version,
		Active:      true,
	}
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(item)
	}
	fmt.Fprintf(stdout, "Active hub set to %s (%s)\n", prof.Name, prof.ID)
	return nil
}

func runHubRemoveCLI(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("hub remove", flag.ContinueOnError)

	var (
		dataDir string
		dev     bool
		asJSON  bool
	)
	fs.StringVar(&dataDir, "data-dir", "", "Override Nova data directory")
	fs.BoolVar(&dev, "dev", false, "Use isolated development data directory (~/.glitched-nova-dev)")
	fs.BoolVar(&asJSON, "json", false, "Emit structured JSON output")

	if err := cliflags.Parse(fs, reorderFlagsBeforePositionals(args, map[string]bool{"data-dir": true}), stdout, stderr, len(args)); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: nova hub remove <id|name>")
	}
	if fs.NArg() > 1 {
		return errTooManyHubWords(fs.Args())
	}
	selector := strings.TrimSpace(fs.Arg(0))

	store, paths, err := openCLIHubStore(dataDir, dev)
	if err != nil {
		return err
	}
	prof, ok, err := store.Resolve(selector)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("hub %q not found: %w", selector, client.ErrHubNotFound)
	}
	if err := store.Delete(prof.ID); err != nil {
		return err
	}
	if err := client.RemoveProviderCache(filepath.Join(paths.DataDir, client.ClientModelsCacheFileName), prof.ID); err != nil {
		return err
	}
	if err := client.RemoveClientCacheForHub(filepath.Join(paths.DataDir, client.ClientCacheFileName), prof.ID); err != nil {
		return err
	}
	if err := removeDraftsForHub(filepath.Join(paths.DataDir, clientDraftsFileName), prof.ID); err != nil {
		return err
	}
	if err := removeUnsentForHub(paths.DataDir, prof.ID); err != nil {
		return err
	}

	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]any{
			"removed": true,
			"id":      prof.ID,
			"name":    prof.Name,
		})
	}
	fmt.Fprintf(stdout, "Removed hub %s (%s)\n", prof.Name, prof.ID)
	return nil
}
