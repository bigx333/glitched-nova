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

	"capy/internal/client"
	"capy/internal/daemon/lifecycle"
	"capy/internal/daemon/mcp"
	"capy/internal/daemon/server"
	"capy/internal/protocol"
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
	if len(args) == 0 {
		return false, nil
	}
	switch args[0] {
	case "daemon":
		return true, runDaemonCLI(args[1:], stdout, stderr)
	case "mcp":
		return true, runMCPCLI(args[1:], os.Stdin, stdout, stderr)
	case "status":
		return true, runStatusCLI(args[1:], stdout, stderr)
	case "stop":
		return true, runStopCLI(args[1:], stdout, stderr)
	case "pair":
		return true, runPairCLI(args[1:], stdout, stderr)
	case "version", "--version", "-v":
		fmt.Fprintf(stdout, "capy %s (build %s, protocol v%d)\n", appVersion, lifecycle.ExecutableBuildID(buildID), protocol.ProtocolVersion)
		return true, nil
	case "help", "--help", "-h":
		printUsage(stdout)
		return true, nil
	default:
		return false, nil
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintf(w, `Capy Local %s (protocol v%d)

Usage:
  capy [gui flags]                                                Launch native macOS GUI
  capy daemon [--data-dir D] [--listen ADDR] [--port P] [--dev]   Run local capyd server in foreground
              [--remote-token-file F] [--remote-token-env E]
  capy pair   [--data-dir D] [--ttl 10m] [--dev] [--json]         Generate a one-time pairing code
  capy mcp    [--data-dir D] --thread T [--project P] [--dev]     Run stdio MCP JSON-RPC 2.0 server
  capy status [--data-dir D] [--dev] [--json]                     Probe running local daemon status
  capy stop   [--data-dir D] [--dev]                              Stop running local daemon
  capy version                                                    Print version, build ID, and protocol version
`, appVersion, protocol.ProtocolVersion)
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
	fs.SetOutput(stderr)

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
	fs.BoolVar(&dev, "dev", false, "Run in isolated development mode (~/.capy-local-dev, port 27481)")
	fs.StringVar(&checkSQLitePath, "check-sqlite", "", "Verify SQLite WAL availability at path and exit")

	if err := fs.Parse(args); err != nil {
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
	if listenAddr == "" {
		listenAddr = fmt.Sprintf("127.0.0.1:%d", paths.Port)
	}

	remoteTok, tokErr := lifecycle.ReadRemoteTokenWithEnv(remoteTokenFile, remoteTokenEnv)
	if tokErr != nil && !errors.Is(tokErr, os.ErrNotExist) {
		return fmt.Errorf("read remote token: %w", tokErr)
	}
	if !lifecycle.IsLoopbackListenAddr(listenAddr) && remoteTok == "" {
		return fmt.Errorf("refusing to bind non-loopback listen address %q without remote auth (provide --remote-token-file or %s)", listenAddr, remoteTokenEnv)
	}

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
		if err := lifecycle.WriteToken(paths.TokenFile, tokens.Full); err != nil {
			return fmt.Errorf("write %s: %w", lifecycle.TokenFileName, err)
		}
		if err := lifecycle.WriteToken(paths.AgentTokenFile, tokens.Agent); err != nil {
			return fmt.Errorf("write %s: %w", lifecycle.AgentTokenFileName, err)
		}
	}

	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	srv, err := server.New(server.Config{
		DataDir:     paths.DataDir,
		ListenAddr:  listenAddr,
		Version:     appVersion,
		BuildID:     lifecycle.ExecutableBuildID(buildID),
		SocketPath:  paths.SocketFile,
		Tokens:      tokens,
		RemoteToken: remoteTok,
		OnShutdown: func() {
			stopSignals()
		},
	})
	if err != nil {
		return err
	}

	if err := srv.Start(ctx); err != nil {
		if errors.Is(err, lifecycle.ErrLockAlreadyHeld) {
			return &cliExitError{
				code: lifecycle.ExitCodeAlreadyOwned,
				err:  fmt.Errorf("daemon already running for %s: %w", paths.DataDir, err),
			}
		}
		return err
	}

	fmt.Fprintf(stdout, "capyd %s listening on %s (hostId=%s, dataDir=%s, pid=%d)\n", appVersion, srv.URL(), hostID, paths.DataDir, os.Getpid())

	<-ctx.Done()

	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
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
	fs.SetOutput(stderr)

	var (
		dataDir string
		dev     bool
		asJSON  bool
	)
	fs.StringVar(&dataDir, "data-dir", "", "Override daemon data directory")
	fs.BoolVar(&dev, "dev", false, "Probe isolated development daemon")
	fs.BoolVar(&asJSON, "json", false, "Emit structured JSON output")

	if err := fs.Parse(args); err != nil {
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
		fmt.Fprintf(stdout, "capyd running (pid=%d, port=%d, version=%s, protocol=v%d, ready=%t, activeRuns=%d, activeTerminals=%d, dataDir=%s)\n",
			out.PID, out.Port, out.Version, out.ProtocolVersion, out.Ready, out.ActiveRuns, out.ActiveTerminals, out.DataDir)
	} else {
		fmt.Fprintf(stdout, "capyd not running (dataDir=%s, port=%d): %s\n", out.DataDir, out.Port, out.Error)
	}

	if !out.Running {
		return &cliExitError{code: 1}
	}
	return nil
}

func runStopCLI(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("stop", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		dataDir string
		dev     bool
	)
	fs.StringVar(&dataDir, "data-dir", "", "Override daemon data directory")
	fs.BoolVar(&dev, "dev", false, "Stop isolated development daemon")

	if err := fs.Parse(args); err != nil {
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

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := mgr.Stop(ctx); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "capyd stopped (dataDir=%s)\n", paths.DataDir)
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
	fs.SetOutput(stderr)

	var (
		dataDir string
		dev     bool
		ttl     time.Duration
		label   string
		asJSON  bool
	)
	fs.StringVar(&dataDir, "data-dir", "", "Override daemon data directory")
	fs.BoolVar(&dev, "dev", false, "Connect to isolated development daemon (~/.capy-local-dev)")
	fs.DurationVar(&ttl, "ttl", lifecycle.DefaultPairingCodeTTL, "Pairing code validity duration (e.g. 10m)")
	fs.StringVar(&label, "label", "", "Optional label for the paired client")
	fs.BoolVar(&asJSON, "json", false, "Emit structured JSON output")

	if err := fs.Parse(args); err != nil {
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
		return fmt.Errorf("read daemon info (%s): %w (is capyd running?)", paths.DataDir, err)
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
		return fmt.Errorf("connect to capyd (%s): %w", paths.DataDir, err)
	}

	pc, err := cli.HostPairCreate(ctx, protocol.HostPairCreateParams{
		Label:      strings.TrimSpace(label),
		TTLSeconds: int(ttl.Seconds()),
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
	fs.SetOutput(stderr)

	var (
		dataDir   string
		dev       bool
		threadID  string
		threadAlt string
		projID    string
		projAlt   string
	)
	fs.StringVar(&dataDir, "data-dir", "", "Override daemon data directory")
	fs.BoolVar(&dev, "dev", false, "Connect to isolated development daemon (~/.capy-local-dev)")
	fs.StringVar(&threadID, "thread", "", "Calling Capy thread ID to pin MCP tools to")
	fs.StringVar(&threadAlt, "thread-id", "", "Alias for --thread")
	fs.StringVar(&projID, "project", "", "Calling Capy project ID")
	fs.StringVar(&projAlt, "project-id", "", "Alias for --project")

	if err := fs.Parse(args); err != nil {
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
	if _, err := db.Execute(ctx, "CREATE TABLE IF NOT EXISTS _capy_check (id INTEGER PRIMARY KEY, val TEXT)"); err != nil {
		return err
	}
	if _, err := db.Execute(ctx, "INSERT OR REPLACE INTO _capy_check (id, val) VALUES (1, 'ok')"); err != nil {
		return err
	}
	got, err := db.Query(ctx, "SELECT val FROM _capy_check WHERE id = 1")
	if err != nil {
		return err
	}
	if len(got.Values) != 1 || len(got.Values[0]) != 1 || got.Values[0][0] != "ok" {
		return fmt.Errorf("unexpected query result: %+v", got.Values)
	}
	fmt.Fprintf(stdout, "sqlite ok (WAL verified at %s)\n", dbPath)
	return nil
}
