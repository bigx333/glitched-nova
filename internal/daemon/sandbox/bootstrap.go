package sandbox

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/protocol"
)

const (
	remoteNovadDir    = "$HOME/.local/bin"
	remoteNovadPath   = "$HOME/.local/bin/novad"
	remoteNovadData   = "$HOME/.glitched-nova"
	remoteUploadGz    = "/tmp/novad-bootstrap.gz"
	base64ChunkLength = 48 * 1024 // stays safely below POSIX ARG_MAX
)

var (
	// BootstrapHealthTimeout bounds how long BootstrapNovad waits for /healthz.
	BootstrapHealthTimeout = 45 * time.Second
	// BootstrapPollInterval is the delay between /healthz polls during bootstrap.
	BootstrapPollInterval = 250 * time.Millisecond
)

// BootstrapNovad uploads (when needed) and launches the headless Linux novad
// binary inside a running sandbox, waits until /healthz reports ready, and
// returns the EndpointInfo HostManager uses to connect to novad.
func BootstrapNovad(
	ctx context.Context,
	adapter Adapter,
	creds map[string]string,
	inst protocol.SandboxInstance,
	novadBinaryPath string,
	remoteToken string,
	port int,
) (EndpointInfo, error) {
	if adapter == nil {
		return EndpointInfo{}, errors.New("sandbox adapter is nil")
	}
	if strings.TrimSpace(inst.ID) == "" {
		return EndpointInfo{}, errors.New("sandbox instance ID is required")
	}
	remoteToken = strings.TrimSpace(remoteToken)
	if remoteToken == "" {
		return EndpointInfo{}, errors.New("remote token is required to bootstrap novad")
	}
	if port <= 0 {
		port = DefaultNovadPort
	}

	// 1. Check whether novad is already installed on the sandbox.
	installed := false
	probeRes, probeErr := adapter.Exec(ctx, creds, inst.ID, protocol.SandboxExecParams{
		Command:        `command -v novad >/dev/null 2>&1 || [ -x "$HOME/.local/bin/novad" ]`,
		TimeoutSeconds: 15,
	})
	if probeErr == nil && probeRes.ExitCode == 0 {
		installed = true
	}

	// 2. Upload gzipped Linux novad binary if missing (or explicit binary path was provided).
	binPath := strings.TrimSpace(novadBinaryPath)
	if !installed || binPath != "" {
		if binPath == "" {
			arch := normalizeLinuxArch(inst.Arch)
			builtPath, err := BuildOrCacheLinuxNovad(ctx, "", "", arch)
			if err != nil {
				return EndpointInfo{}, fmt.Errorf("resolve headless Linux novad binary: %w", err)
			}
			binPath = builtPath
		}

		rawBin, err := os.ReadFile(binPath)
		if err != nil {
			return EndpointInfo{}, fmt.Errorf("read novad binary %s: %w", binPath, err)
		}
		if len(rawBin) == 0 {
			return EndpointInfo{}, fmt.Errorf("novad binary %s is empty", binPath)
		}

		gzData, err := gzipBytes(rawBin)
		if err != nil {
			return EndpointInfo{}, fmt.Errorf("compress novad binary: %w", err)
		}

		if err := uploadBootstrapArchive(ctx, adapter, creds, inst.ID, remoteUploadGz, gzData); err != nil {
			return EndpointInfo{}, fmt.Errorf("upload novad binary: %w", err)
		}

		installCmd := fmt.Sprintf(
			`mkdir -p %s %s && gzip -dc %s > %s.tmp && chmod 0755 %s.tmp && mv %s.tmp %s && rm -f %s %s.b64`,
			remoteNovadDir,
			remoteNovadData,
			shellQuote(remoteUploadGz),
			remoteNovadPath,
			remoteNovadPath,
			remoteNovadPath,
			remoteNovadPath,
			shellQuote(remoteUploadGz),
			shellQuote(remoteUploadGz),
		)
		installRes, err := adapter.Exec(ctx, creds, inst.ID, protocol.SandboxExecParams{
			Command:        installCmd,
			TimeoutSeconds: 60,
		})
		if err != nil {
			return EndpointInfo{}, fmt.Errorf("install novad binary: %w", err)
		}
		if installRes.ExitCode != 0 {
			return EndpointInfo{}, fmt.Errorf("install novad failed (exit %d): %s", installRes.ExitCode, strings.TrimSpace(installRes.Stderr))
		}
	}

	// 3. Choose bind address: 0.0.0.0:<port> when exposed via provider HTTP/WSS proxy or
	// Docker port forwarding; 127.0.0.1:<port> when reached strictly via SSH loopback tunnel.
	caps := adapter.Info().Capabilities
	listenAddr := fmt.Sprintf("0.0.0.0:%d", port)
	if caps.SupportsSSH && !caps.SupportsPortProxy && adapter.ID() != protocol.SandboxProviderDocker {
		listenAddr = fmt.Sprintf("127.0.0.1:%d", port)
	}

	// 4. Write 0600 remote-token file and launch novad detached with NOVA_REMOTE_TOKEN.
	// Using a 0600 token file avoids leaking the token in process argument lists while
	// also setting NOVA_REMOTE_TOKEN in the exec env for adapters/tests that inspect Env.
	tokenB64 := base64.StdEncoding.EncodeToString([]byte(remoteToken))
	launchCmd := fmt.Sprintf(
		`mkdir -p %s && umask 077 && printf '%%s' %s | base64 -d > %s/remote-token && chmod 600 %s/remote-token && `+
			`NOVAD_BIN="$(command -v novad 2>/dev/null || echo %s)" && `+
			`(pkill -f '[n]ovad daemon' 2>/dev/null || true) && `+
			`nohup "$NOVAD_BIN" daemon --data-dir %s --listen %s --remote-token-file %s/remote-token >%s/novad.log 2>&1 </dev/null &`,
		remoteNovadData,
		shellQuote(tokenB64),
		remoteNovadData,
		remoteNovadData,
		remoteNovadPath,
		remoteNovadData,
		shellQuote(listenAddr),
		remoteNovadData,
		remoteNovadData,
	)
	startRes, err := adapter.Exec(ctx, creds, inst.ID, protocol.SandboxExecParams{
		Command: launchCmd,
		Env: map[string]string{
			lifecycle.EnvRemoteToken: remoteToken,
		},
		TimeoutSeconds: 30,
		Detached:       true,
	})
	if err != nil {
		return EndpointInfo{}, fmt.Errorf("start novad inside sandbox: %w", err)
	}
	if startRes.ExitCode != 0 {
		return EndpointInfo{}, fmt.Errorf("start novad failed (exit %d): %s", startRes.ExitCode, strings.TrimSpace(startRes.Stderr))
	}

	// 5. Resolve sandbox endpoint (loopback port, provider HTTPS/WSS proxy, or SSH tunnel).
	ep, err := adapter.Endpoint(ctx, creds, inst.ID, port)
	if err != nil {
		return EndpointInfo{}, fmt.Errorf("resolve sandbox endpoint for port %d: %w", port, err)
	}

	// 6. Wait for novad /healthz readiness.
	if err := waitForNovadHealth(ctx, adapter, creds, inst.ID, ep, port); err != nil {
		return EndpointInfo{}, fmt.Errorf("wait for novad /healthz: %w", err)
	}

	return ep, nil
}

// BuildOrCacheLinuxNovad resolves a prebuilt static headless Linux novad binary
// (from NOVA_LINUX_NOVAD_BIN, bundled app Resources, persistent cache, or cacheDir)
// or cross-compiles one using `GOOS=linux GOARCH=<arch> CGO_ENABLED=0 go build`.
func BuildOrCacheLinuxNovad(ctx context.Context, repoDir, cacheDir, arch string) (string, error) {
	arch = normalizeLinuxArch(arch)
	binName := fmt.Sprintf("novad-linux-%s", arch)

	// 1. Explicit env override.
	if envBin := strings.TrimSpace(os.Getenv("NOVA_LINUX_NOVAD_BIN")); fileExistsNonEmpty(envBin) {
		return envBin, nil
	}

	// 2. Bundled app resources relative to os.Executable().
	if exePath, err := os.Executable(); err == nil && exePath != "" {
		exeDir := filepath.Dir(exePath)
		for _, candidate := range []string{
			filepath.Join(exeDir, "..", "Resources", binName),
			filepath.Join(exeDir, binName),
		} {
			cleaned := filepath.Clean(candidate)
			if fileExistsNonEmpty(cleaned) {
				return cleaned, nil
			}
		}
	}

	// 3. Persistent cache (~/.glitched-nova/bin/novad-linux-<arch>) when cacheDir == "".
	persistentCacheDir := ""
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		persistentCacheDir = filepath.Join(home, ".glitched-nova", "bin")
	}
	trimmedCacheDir := strings.TrimSpace(cacheDir)
	if trimmedCacheDir == "" && persistentCacheDir != "" {
		candidate := filepath.Join(persistentCacheDir, binName)
		if fileExistsNonEmpty(candidate) {
			return candidate, nil
		}
	}

	// 4. Explicit cacheDir or temp bootstrap cache.
	tempCacheDir := filepath.Join(os.TempDir(), "nova-bootstrap-cache")
	if trimmedCacheDir != "" {
		candidate := filepath.Join(trimmedCacheDir, binName)
		if fileExistsNonEmpty(candidate) {
			return candidate, nil
		}
	} else {
		candidate := filepath.Join(tempCacheDir, binName)
		if fileExistsNonEmpty(candidate) {
			return candidate, nil
		}
	}

	// Fallback: cross-compile from source into persistent cache (or explicit cacheDir).
	goBin, err := findGoBinary()
	if err != nil {
		return "", err
	}
	modRoot, err := findNovaModuleRoot(repoDir)
	if err != nil {
		return "", err
	}

	targetDir := trimmedCacheDir
	if targetDir == "" {
		if persistentCacheDir != "" {
			if mkErr := os.MkdirAll(persistentCacheDir, 0o700); mkErr == nil {
				targetDir = persistentCacheDir
			}
		}
		if targetDir == "" {
			targetDir = tempCacheDir
		}
	}
	if err := os.MkdirAll(targetDir, 0o700); err != nil {
		return "", fmt.Errorf("create novad cache dir: %w", err)
	}

	outPath := filepath.Join(targetDir, binName)
	tmpPath := outPath + ".tmp"
	cmd := exec.CommandContext(ctx, goBin, "build", "-ldflags=-s -w", "-o", tmpPath, "./cmd/novad")
	cmd.Dir = modRoot
	cmd.Env = append(os.Environ(),
		"CGO_ENABLED=0",
		"GOOS=linux",
		"GOARCH="+arch,
	)
	output, err := cmd.CombinedOutput()
	if err != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("cross-compile linux/%s novad: %w: %s", arch, err, strings.TrimSpace(string(output)))
	}
	if err := os.Rename(tmpPath, outPath); err != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("finalize cached novad binary: %w", err)
	}
	return outPath, nil
}

func fileExistsNonEmpty(p string) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && !st.IsDir() && st.Size() > 0
}

func findGoBinary() (string, error) {
	if p, err := exec.LookPath("go"); err == nil && p != "" {
		return p, nil
	}
	for _, candidate := range []string{
		"/opt/homebrew/bin/go",
		"/usr/local/go/bin/go",
		"/usr/local/bin/go",
	} {
		if fileExistsNonEmpty(candidate) {
			return candidate, nil
		}
	}
	return "", errors.New("go toolchain not found in PATH or standard locations; set NOVA_LINUX_NOVAD_BIN to a prebuilt Linux novad binary")
}

func isNovaModuleRoot(dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	if !fileExistsNonEmpty(filepath.Join(dir, "go.mod")) {
		return false
	}
	st, err := os.Stat(filepath.Join(dir, "cmd", "novad"))
	return err == nil && st.IsDir()
}

func findNovaModuleRoot(repoDir string) (string, error) {
	var starts []string
	if d := strings.TrimSpace(repoDir); d != "" {
		starts = append(starts, d)
	}
	if d := strings.TrimSpace(os.Getenv("NOVA_REPO_DIR")); d != "" {
		starts = append(starts, d)
	}
	if cwd, err := os.Getwd(); err == nil && cwd != "" {
		starts = append(starts, cwd)
	}
	if exePath, err := os.Executable(); err == nil && exePath != "" {
		starts = append(starts, filepath.Dir(exePath))
	}

	seen := make(map[string]struct{})
	for _, start := range starts {
		dir, err := filepath.Abs(start)
		if err != nil {
			dir = filepath.Clean(start)
		}
		for {
			if _, ok := seen[dir]; ok {
				break
			}
			seen[dir] = struct{}{}
			if isNovaModuleRoot(dir) {
				return dir, nil
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	return "", errors.New("could not locate glitched-nova Go module root (go.mod + cmd/novad); set NOVA_LINUX_NOVAD_BIN or NOVA_REPO_DIR")
}

func uploadBootstrapArchive(
	ctx context.Context,
	adapter Adapter,
	creds map[string]string,
	sandboxID, remotePath string,
	data []byte,
) error {
	if uploader, ok := adapter.(FileUploader); ok {
		if err := uploader.UploadFile(ctx, creds, sandboxID, remotePath, data); err == nil {
			return nil
		}
	}

	// Fallback: chunked base64 upload via Exec.
	encoded := base64.StdEncoding.EncodeToString(data)
	b64Path := remotePath + ".b64"
	initRes, err := adapter.Exec(ctx, creds, sandboxID, protocol.SandboxExecParams{
		Command:        fmt.Sprintf("rm -f %s %s && : > %s", shellQuote(remotePath), shellQuote(b64Path), shellQuote(b64Path)),
		TimeoutSeconds: 15,
	})
	if err != nil {
		return err
	}
	if initRes.ExitCode != 0 {
		return fmt.Errorf("prepare base64 upload failed (exit %d): %s", initRes.ExitCode, strings.TrimSpace(initRes.Stderr))
	}

	for offset := 0; offset < len(encoded); offset += base64ChunkLength {
		end := offset + base64ChunkLength
		if end > len(encoded) {
			end = len(encoded)
		}
		chunk := encoded[offset:end]
		res, err := adapter.Exec(ctx, creds, sandboxID, protocol.SandboxExecParams{
			Command:        fmt.Sprintf("printf '%%s' %s >> %s", shellQuote(chunk), shellQuote(b64Path)),
			TimeoutSeconds: 30,
		})
		if err != nil {
			return err
		}
		if res.ExitCode != 0 {
			return fmt.Errorf("write upload chunk failed (exit %d): %s", res.ExitCode, strings.TrimSpace(res.Stderr))
		}
	}

	decRes, err := adapter.Exec(ctx, creds, sandboxID, protocol.SandboxExecParams{
		Command:        fmt.Sprintf("base64 -d %s > %s && rm -f %s", shellQuote(b64Path), shellQuote(remotePath), shellQuote(b64Path)),
		TimeoutSeconds: 30,
	})
	if err != nil {
		return err
	}
	if decRes.ExitCode != 0 {
		return fmt.Errorf("decode uploaded archive failed (exit %d): %s", decRes.ExitCode, strings.TrimSpace(decRes.Stderr))
	}
	return nil
}

func waitForNovadHealth(
	ctx context.Context,
	adapter Adapter,
	creds map[string]string,
	sandboxID string,
	ep EndpointInfo,
	port int,
) error {
	timeout := BootstrapHealthTimeout
	if timeout <= 0 {
		timeout = 45 * time.Second
	}
	interval := BootstrapPollInterval
	if interval <= 0 {
		interval = 250 * time.Millisecond
	}

	deadlineCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	client := &http.Client{Timeout: 5 * time.Second}
	var lastErr error

	for {
		if ep.HTTPURL != "" && ep.Transport != EndpointSSHTunnel {
			err := probeHTTPHealthz(deadlineCtx, client, ep)
			if err == nil {
				return nil
			}
			lastErr = err
		} else {
			res, err := adapter.Exec(deadlineCtx, creds, sandboxID, protocol.SandboxExecParams{
				Command: fmt.Sprintf(
					`curl -fsS http://127.0.0.1:%d/healthz 2>/dev/null || wget -qO- http://127.0.0.1:%d/healthz`,
					port, port,
				),
				TimeoutSeconds: 5,
			})
			if err == nil && res.ExitCode == 0 && healthBodyReady([]byte(res.Stdout)) {
				return nil
			}
			if err != nil {
				lastErr = err
			} else {
				lastErr = fmt.Errorf("in-sandbox /healthz exit=%d stderr=%s", res.ExitCode, strings.TrimSpace(res.Stderr))
			}
		}

		select {
		case <-deadlineCtx.Done():
			logTail := ""
			if errors.Is(deadlineCtx.Err(), context.DeadlineExceeded) {
				logTail = readRemoteNovadLogTail(ctx, adapter, creds, sandboxID)
			}
			if lastErr != nil && logTail != "" {
				return fmt.Errorf("%w (last error: %v; novad.log tail: %s)", deadlineCtx.Err(), lastErr, logTail)
			}
			if lastErr != nil {
				return fmt.Errorf("%w (last error: %v)", deadlineCtx.Err(), lastErr)
			}
			if logTail != "" {
				return fmt.Errorf("%w (novad.log tail: %s)", deadlineCtx.Err(), logTail)
			}
			return deadlineCtx.Err()
		case <-time.After(interval):
		}
	}
}

func readRemoteNovadLogTail(ctx context.Context, adapter Adapter, creds map[string]string, sandboxID string) string {
	if adapter == nil {
		return ""
	}
	logCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	res, err := adapter.Exec(logCtx, creds, sandboxID, protocol.SandboxExecParams{
		Command:        fmt.Sprintf(`tail -n 20 %s/novad.log 2>/dev/null || true`, remoteNovadData),
		TimeoutSeconds: 5,
	})
	if err != nil {
		return ""
	}
	out := strings.TrimSpace(res.Stdout)
	if out == "" {
		out = strings.TrimSpace(res.Stderr)
	}
	return out
}

func probeHTTPHealthz(ctx context.Context, client *http.Client, ep EndpointInfo) error {
	u, err := url.Parse(ep.HTTPURL)
	if err != nil {
		return fmt.Errorf("invalid endpoint HTTPURL: %w", err)
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/healthz"
	q := u.Query()
	for k, v := range ep.QueryParams {
		if q.Get(k) == "" {
			q.Set(k, v)
		}
	}
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	for k, v := range ep.Headers {
		if strings.TrimSpace(v) != "" {
			req.Header.Set(k, v)
		}
	}

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET /healthz returned status %d", resp.StatusCode)
	}
	if !healthBodyReady(body) {
		return fmt.Errorf("GET /healthz reported not ready")
	}
	return nil
}

func healthBodyReady(body []byte) bool {
	if len(bytes.TrimSpace(body)) == 0 {
		return true
	}
	var status protocol.HealthStatus
	if err := json.Unmarshal(body, &status); err == nil {
		// Accept either explicit ready=true or minimal {"ok":true} stubs.
		if status.Ready {
			return true
		}
		var raw map[string]any
		if json.Unmarshal(body, &raw) == nil {
			if _, hasReady := raw["ready"]; hasReady {
				return false
			}
			if okVal, hasOK := raw["ok"].(bool); hasOK {
				return okVal
			}
		}
	}
	return true
}

func gzipBytes(raw []byte) ([]byte, error) {
	var buf bytes.Buffer
	gz, err := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	if err != nil {
		return nil, err
	}
	if _, err := gz.Write(raw); err != nil {
		_ = gz.Close()
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func normalizeLinuxArch(arch string) string {
	switch strings.ToLower(strings.TrimSpace(arch)) {
	case "arm64", "aarch64":
		return "arm64"
	default:
		return "amd64"
	}
}
