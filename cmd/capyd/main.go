// Command capyd is the slim, zero-GUI headless Capy daemon and CLI binary for
// Linux servers, remote machines, and BYOA/K cloud/container sandboxes.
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
	"runtime"
	"strings"
	"syscall"
	"time"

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

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		var exitErr *cliExitError
		if errors.As(err, &exitErr) {
			if exitErr.err != nil {
				fmt.Fprintf(os.Stderr, "capyd: %v\n", exitErr.err)
			}
			os.Exit(exitErr.code)
		}
		fmt.Fprintf(os.Stderr, "capyd: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return runDaemon(nil, stdout, stderr)
	}
	switch args[0] {
	case "daemon":
		return runDaemon(args[1:], stdout, stderr)
	case "status":
		return runStatus(args[1:], stdout, stderr)
	case "stop":
		return runStop(args[1:], stdout, stderr)
	case "mcp":
		return runMCP(args[1:], stdin, stdout, stderr)
	case "version", "--version", "-v":
		fmt.Fprintf(stdout, "capyd %s (build %s, protocol v%d, %s/%s)\n",
			appVersion, lifecycle.ExecutableBuildID(buildID), protocol.ProtocolVersion, runtime.GOOS, runtime.GOARCH)
		return nil
	case "help", "--help", "-h":
		printUsage(stdout)
		return nil
	default:
		if strings.HasPrefix(args[0], "-") {
			return runDaemon(args, stdout, stderr)
		}
		return fmt.Errorf("unknown subcommand %q (run `capyd help` for usage)", args[0])
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintf(w, `capyd %s (headless Capy daemon, protocol v%d, %s/%s)

Usage:
  capyd [daemon] [flags]                                      Run headless capyd server in foreground
  capyd status   [--data-dir D] [--dev] [--json]              Probe running daemon status
  capyd stop     [--data-dir D] [--dev]                       Stop running daemon
  capyd mcp      [--data-dir D] --thread T [--project P]      Run stdio MCP JSON-RPC 2.0 server
  capyd version                                               Print version, build ID, and protocol version

Daemon flags:
  --data-dir D            Override daemon data directory (~/.capy-local)
  --listen ADDR           Bind address (default 127.0.0.1:<port>; non-loopback requires remote token)
  --port P                Listen port (default 27480 prod / 27481 dev; 0 for ephemeral)
  --remote-token-file F   Read static bearer token from 0600 file
  --remote-token-env E    Environment variable name for static bearer token (default CAPY_REMOTE_TOKEN)
  --dev                   Run in isolated development mode (~/.capy-local-dev, port 27481)
`, appVersion, protocol.ProtocolVersion, runtime.GOOS, runtime.GOARCH)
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
		cfg.EphemeralPort = true
		cfg.Port = 0
	}
	return lifecycle.ResolvePaths(cfg)
}

type daemonFlags struct {
	dataDir         string
	listen          string
	port            int
	remoteTokenFile string
	remoteTokenEnv  string
	dev             bool
}

func parseDaemonFlags(args []string, stderr io.Writer) (daemonFlags, error) {
	fs := flag.NewFlagSet("daemon", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var df daemonFlags
	fs.StringVar(&df.dataDir, "data-dir", "", "Override daemon data directory")
	fs.StringVar(&df.listen, "listen", "", "Listen address (default 127.0.0.1:<port>)")
	fs.IntVar(&df.port, "port", -1, "Listen port (0 for ephemeral)")
	fs.StringVar(&df.remoteTokenFile, "remote-token-file", "", "Path to 0600 file containing static remote bearer token")
	fs.StringVar(&df.remoteTokenEnv, "remote-token-env", lifecycle.EnvRemoteToken, "Env var containing static remote bearer token")
	fs.BoolVar(&df.dev, "dev", false, "Run in isolated development mode (~/.capy-local-dev, port 27481)")

	if err := fs.Parse(args); err != nil {
		return daemonFlags{}, err
	}
	return df, nil
}

func resolveDaemonStartup(df daemonFlags) (paths lifecycle.Paths, listenAddr string, tokens *lifecycle.TokenPair, err error) {
	paths, err = resolveCLIPaths(df.dataDir, df.port, df.dev)
	if err != nil {
		return lifecycle.Paths{}, "", nil, err
	}
	listenAddr = strings.TrimSpace(df.listen)
	if listenAddr == "" {
		listenAddr = fmt.Sprintf("127.0.0.1:%d", paths.Port)
	}

	remoteTok, tokErr := lifecycle.ReadRemoteTokenWithEnv(df.remoteTokenFile, df.remoteTokenEnv)
	if tokErr != nil && !errors.Is(tokErr, os.ErrNotExist) {
		return lifecycle.Paths{}, "", nil, fmt.Errorf("read remote token: %w", tokErr)
	}

	if !lifecycle.IsLoopbackListenAddr(listenAddr) && remoteTok == "" {
		return lifecycle.Paths{}, "", nil, fmt.Errorf("refusing to bind non-loopback listen address %q without remote auth (provide --remote-token-file or %s)", listenAddr, df.remoteTokenEnv)
	}

	if remoteTok != "" {
		agentTok, genErr := lifecycle.GenerateToken()
		if genErr != nil {
			return lifecycle.Paths{}, "", nil, fmt.Errorf("generate agent token: %w", genErr)
		}
		tokens = &lifecycle.TokenPair{
			Full:  remoteTok,
			Agent: agentTok,
		}
	}
	return paths, listenAddr, tokens, nil
}

func runDaemon(args []string, stdout, stderr io.Writer) error {
	df, err := parseDaemonFlags(args, stderr)
	if err != nil {
		return err
	}

	paths, listenAddr, tokens, err := resolveDaemonStartup(df)
	if err != nil {
		return err
	}
	if err := lifecycle.EnsureDataDir(paths); err != nil {
		return err
	}
	hostID, err := lifecycle.EnsureHostID(paths.DataDir)
	if err != nil {
		return fmt.Errorf("ensure host-id: %w", err)
	}

	// When using a static remote token, persist ipc-token and ipc-token-agent (0600)
	// so local `capyd mcp`, `capyd status`, and `capyd stop` work against this dataDir.
	if tokens != nil {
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
		DataDir:    paths.DataDir,
		ListenAddr: listenAddr,
		Version:    appVersion,
		BuildID:    lifecycle.ExecutableBuildID(buildID),
		SocketPath: paths.SocketFile,
		Tokens:     tokens,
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

	fmt.Fprintf(stdout, "capyd %s listening on %s (hostId=%s, dataDir=%s, pid=%d)\n",
		appVersion, srv.URL(), hostID, paths.DataDir, os.Getpid())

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
	HostID          string `json:"hostId,omitempty"`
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

func runStatus(args []string, stdout, stderr io.Writer) error {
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
	hostID, _ := lifecycle.ReadHostID(paths.DataDir)
	out := statusOutput{
		HostID:          hostID,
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
		if health.HostID != "" {
			out.HostID = health.HostID
		}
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

func runStop(args []string, stdout, stderr io.Writer) error {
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

func runMCP(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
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
