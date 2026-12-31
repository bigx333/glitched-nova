// Command novad is the slim, zero-GUI headless Nova daemon and CLI binary for
// Linux servers, remote machines, and BYOA/K cloud/container sandboxes.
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
	"runtime"
	"strings"
	"syscall"
	"time"

	"glitched-nova/internal/browsermcp"
	"glitched-nova/internal/client"
	"glitched-nova/internal/cliflags"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/daemon/mcp"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/poolcli"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/sandboxgithub"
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
	if err := cliflags.Done(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)); err != nil {
		var exitErr *cliExitError
		if errors.As(err, &exitErr) {
			if exitErr.err != nil {
				fmt.Fprintf(os.Stderr, "novad: %v\n", exitErr.err)
			}
			os.Exit(exitErr.code)
		}
		fmt.Fprintf(os.Stderr, "novad: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return runDaemon(nil, stdout, stderr)
	}
	if code, ok := sandboxgithub.Run(context.Background(), args[0], args[1:], sandboxgithub.IO{Stdin: stdin, Stdout: stdout, Stderr: stderr, Environ: os.Environ()}); ok {
		if code != 0 {
			return &cliExitError{code: code}
		}
		return nil
	}
	switch args[0] {
	case "daemon":
		return runDaemon(args[1:], stdout, stderr)
	case "status":
		return runStatus(args[1:], stdout, stderr)
	case "stop":
		return runStop(args[1:], stdout, stderr)
	case "pair":
		return runPair(args[1:], stdout, stderr)
	case "pool":
		return runPool(args[1:], stdin, stdout, stderr)
	case "mcp":
		return runMCP(args[1:], stdin, stdout, stderr)
	case "browser-mcp":
		return runBrowserMCP(args[1:], stdin, stdout)
	case "version", "--version", "-v":
		fmt.Fprintf(stdout, "novad %s (build %s, protocol v%d, %s/%s)\n",
			appVersion, lifecycle.ExecutableBuildID(buildID), protocol.ProtocolVersion, runtime.GOOS, runtime.GOARCH)
		return nil
	case "help", "--help", "-h":
		printUsage(stdout)
		return nil
	default:
		if strings.HasPrefix(args[0], "-") {
			return runDaemon(args, stdout, stderr)
		}
		return fmt.Errorf("unknown subcommand %q (run `novad help` for usage)", args[0])
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintf(w, `novad %s (headless Nova daemon, protocol v%d, %s/%s)

Usage:
  novad [daemon] [flags]                                      Run headless novad server in foreground
  novad status   [--data-dir D] [--dev] [--json]              Probe running daemon status
  novad stop     [--data-dir D] [--dev]                       Stop running daemon
  novad pair     [--data-dir D] [--ttl 10m] [--dev] [--json]  Generate a one-time pairing code
  novad pool     <status|account|routing|config|bypass|token>  Manage the Claude/Codex account pool (novad pool --help)
  novad mcp         [--data-dir D] --thread T [--project P]     Run stdio MCP JSON-RPC 2.0 server
  novad browser-mcp -dir D [-thread T]                          Run stdio MCP bridge for Nova browser pane
  novad version                                               Print version, build ID, and protocol version

Daemon flags:
  --data-dir D            Override daemon data directory (~/.glitched-nova)
  --listen ADDR           Bind address (default 127.0.0.1:<port>; non-loopback requires remote token)
  --port P                Listen port (default 28480 prod / 28481 dev; 0 for ephemeral)
  --remote-token-file F   Read static bearer token from 0600 file
  --remote-token-env E    Environment variable name for static bearer token (default NOVA_REMOTE_TOKEN)
  --take-over F           For a hub: replace a daemon that doesn't take the token in F
  --end-hung              With --take-over: also end a daemon that doesn't answer
  --dev                   Run in isolated development mode (~/.glitched-nova-dev, port 28481)
`, appVersion, protocol.ProtocolVersion, runtime.GOOS, runtime.GOARCH)
}

func runPool(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return poolcli.Run(ctx, "novad", args, poolcli.Env{Stdin: stdin, Stdout: stdout, Stderr: stderr, Dial: poolcli.DialDaemon})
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
	newTokenFile    string
	endHung         bool
	dev             bool
}

func parseDaemonFlags(args []string, stdout, stderr io.Writer) (daemonFlags, error) {
	fs := flag.NewFlagSet("daemon", flag.ContinueOnError)

	var df daemonFlags
	fs.StringVar(&df.dataDir, "data-dir", "", "Override daemon data directory")
	fs.StringVar(&df.listen, "listen", "", "Listen address (default 127.0.0.1:<port>)")
	fs.IntVar(&df.port, "port", -1, "Listen port (0 for ephemeral)")
	fs.StringVar(&df.remoteTokenFile, "remote-token-file", "", "Path to 0600 file containing static remote bearer token")
	fs.StringVar(&df.remoteTokenEnv, "remote-token-env", lifecycle.EnvRemoteToken, "Env var containing static remote bearer token")
	fs.StringVar(&df.newTokenFile, "take-over", "", "Replace the running daemon, unless it takes the token in this file, which becomes the --remote-token-file")
	fs.BoolVar(&df.endHung, "end-hung", false, "With --take-over, also end a running daemon that doesn't answer")
	fs.BoolVar(&df.dev, "dev", false, "Run in isolated development mode (~/.glitched-nova-dev, port 28481)")

	if err := cliflags.Parse(fs, args, stdout, stderr, 0); err != nil {
		return daemonFlags{}, err
	}
	return df, nil
}

func listenAddrOf(df daemonFlags, paths lifecycle.Paths) string {
	if addr := strings.TrimSpace(df.listen); addr != "" {
		return addr
	}
	return fmt.Sprintf("127.0.0.1:%d", paths.Port)
}

func resolveDaemonStartup(df daemonFlags) (paths lifecycle.Paths, listenAddr string, tokens *lifecycle.TokenPair, err error) {
	paths, err = resolveCLIPaths(df.dataDir, df.port, df.dev)
	if err != nil {
		return lifecycle.Paths{}, "", nil, err
	}
	listenAddr = listenAddrOf(df, paths)

	remoteTok, tokErr := lifecycle.ReadRemoteTokenWithEnv(df.remoteTokenFile, df.remoteTokenEnv)
	// Only "nothing configured" means no remote access: a file that was named
	// and isn't there is an error.
	if tokErr != nil && !(errors.Is(tokErr, os.ErrNotExist) && strings.TrimSpace(df.remoteTokenFile) == "") {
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
	df, err := parseDaemonFlags(args, stdout, stderr)
	if err != nil {
		return err
	}
	paths, err := resolveCLIPaths(df.dataDir, df.port, df.dev)
	if err != nil {
		return err
	}
	if df.newTokenFile != "" {
		return takeOverAndServe(df, paths, stdout, stderr)
	}
	return serve(df, paths, nil, stdout, stderr, func() {})
}

// serve runs the daemon until it is stopped. It calls started once it listens.
// Without a claim it gets one first, and changes nothing if it can't.
func serve(df daemonFlags, paths lifecycle.Paths, claim *lifecycle.Claim, stdout, stderr io.Writer, started func()) error {
	defer func() { claim.Release() }()
	defer func() { _, _ = os.Unsetenv(df.remoteTokenEnv), os.Unsetenv(lifecycle.EnvRemoteToken) }() // if it fails before it does so below
	explicitListen := strings.TrimSpace(df.listen) != ""
	defaultPort := lifecycle.DefaultPort(paths.Mode)
	if claim == nil {
		fallback := !explicitListen && (df.port < 0 || df.port == defaultPort)
		var err error
		claim, err = lifecycle.ClaimDataDir(context.Background(), paths.DataDir, listenAddrOf(df, paths), fallback, lifecycle.ClaimWait)
		if errors.Is(err, lifecycle.ErrLockAlreadyHeld) {
			return &cliExitError{code: lifecycle.ExitCodeAlreadyOwned, err: fmt.Errorf("daemon already running for %s: %w", paths.DataDir, err)}
		} else if err != nil {
			return err
		}
	}
	if err := lifecycle.EnsureDataDir(paths); err != nil {
		return err
	}
	// Only now: the last one to have the lock may have changed the token.
	_, listenAddr, tokens, err := resolveDaemonStartup(df)
	if err != nil {
		return err
	}
	if envName := strings.TrimSpace(df.remoteTokenEnv); envName != "" {
		_ = os.Unsetenv(envName)
	}
	_ = os.Unsetenv(lifecycle.EnvRemoteToken)
	hostID, err := lifecycle.EnsureHostID(paths.DataDir)
	if err != nil {
		return fmt.Errorf("ensure host-id: %w", err)
	}

	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	ctx, requestStop := context.WithCancel(ctx)
	defer requestStop()

	remoteToken := ""
	if tokens != nil {
		remoteToken = tokens.Full
	}

	strictListenAddr := explicitListen || (df.port > 0 && df.port != defaultPort)

	sandboxGitHub, err := setUpSandboxGitHub(paths.DataDir)
	if err != nil {
		fmt.Fprintf(stderr, "novad: GitHub access for this sandbox is off: %v\n", err)
	}

	if home, err := os.UserHomeDir(); err == nil {
		if err := sandbox.CopyClaudeLogin(home); err != nil {
			fmt.Fprintf(stderr, "novad: Claude Code's settings from the hub were not all copied: %v\n", err)
		}
	}

	srv, err := server.New(server.Config{
		SandboxGitHub:    sandboxGitHub,
		DataDir:          paths.DataDir,
		Listener:         claim.Listener,
		SkipLock:         true, // has it, like the port
		ListenAddr:       listenAddr,
		Version:          appVersion,
		BuildID:          lifecycle.ExecutableBuildID(buildID),
		SocketPath:       paths.SocketFile,
		Tokens:           tokens,
		RemoteToken:      remoteToken,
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
	started()

	fmt.Fprintf(stdout, "novad %s listening on %s (hostId=%s, dataDir=%s, pid=%d)\n",
		appVersion, srv.URL(), hostID, paths.DataDir, os.Getpid())

	<-ctx.Done()

	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutCtx); err != nil {
		return fmt.Errorf("shutdown daemon: %w", err)
	}
	return nil
}

// setUpSandboxGitHub gives git and gh the hub's GitHub login when a hub started
// this daemon in a sandbox that it manages. It must run before anything that
// inherits the environment.
func setUpSandboxGitHub(dataDir string) (*sandboxgithub.Setup, error) {
	if os.Getenv(sandboxgithub.EnvEnable) == "" {
		return nil, nil
	}
	// A novad that someone starts inside the sandbox is not managed.
	_ = os.Unsetenv(sandboxgithub.EnvEnable)
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	dir, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	setup := &sandboxgithub.Setup{DataDir: dir, Novad: exe}
	if err := setup.Install(); err != nil {
		return nil, err
	}
	return setup, nil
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

func runStop(args []string, stdout, stderr io.Writer) error {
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

type pairOutput struct {
	Code             string    `json:"code"`
	HostID           string    `json:"hostId"`
	ExpiresAt        time.Time `json:"expiresAt"`
	LocalAddress     string    `json:"localAddress,omitempty"`
	TailscaleAddress string    `json:"tailscaleAddress,omitempty"`
}

func runPair(args []string, stdout, stderr io.Writer) error {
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
		port := extractURLPort(localAddr, paths.Port)
		if port > 0 {
			tailscaleAddr = fmt.Sprintf("http://%s:%d", strings.TrimSpace(tsRes.SelfDNSName), port)
		} else {
			tailscaleAddr = "http://" + strings.TrimSpace(tsRes.SelfDNSName)
		}
	}
	tsCancel()

	out := pairOutput{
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

func extractURLPort(rawURL string, fallback int) int {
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

func runMCP(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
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

func runBrowserMCP(args []string, stdin io.Reader, stdout io.Writer) error {
	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	return browsermcp.Main(ctx, args, stdin, stdout)
}
