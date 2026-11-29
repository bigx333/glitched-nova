package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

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
  capy daemon [--data-dir D] [--port P] [--dev]                   Run local capyd server in foreground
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
		dataDir     string
		port        int
		dev         bool
		checkSQLitePath string
	)
	fs.StringVar(&dataDir, "data-dir", "", "Override daemon data directory")
	fs.IntVar(&port, "port", -1, "Listen port on 127.0.0.1 (0 for ephemeral)")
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
	if err := lifecycle.EnsureDataDir(paths); err != nil {
		return err
	}

	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	srv, err := server.New(server.Config{
		DataDir:    paths.DataDir,
		ListenAddr: fmt.Sprintf("127.0.0.1:%d", paths.Port),
		Version:    appVersion,
		BuildID:    lifecycle.ExecutableBuildID(buildID),
		SocketPath: paths.SocketFile,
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

	fmt.Fprintf(stdout, "capyd %s listening on %s (dataDir=%s, pid=%d)\n", appVersion, srv.URL(), paths.DataDir, os.Getpid())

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
