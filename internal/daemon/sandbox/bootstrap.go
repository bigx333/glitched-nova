package sandbox

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	novaclient "glitched-nova/internal/client"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/protocol"
)

// DataDirName is the folder of novad's data in the home folder of a sandbox.
const DataDirName = ".glitched-nova"

const (
	remoteNovadDir       = "$HOME/.local/bin"
	remoteNovadPath      = "$HOME/.local/bin/novad"
	remoteSqlitecorePath = "$HOME/.local/bin/libSqlitecore.so"
	remoteNovadVersion   = "$HOME/.local/bin/.novad-version"
	remoteNovadData      = "$HOME/" + DataDirName
	remoteUploadTarGz    = "/tmp/novad-bootstrap.tar.gz"
	base64ChunkLength    = 48 * 1024 // stays safely below POSIX ARG_MAX

	sqlitecoreMaxDownloadBytes = 64 << 20 // 64 MiB safety cap

	// remoteNovadLaunchPath guarantees novad and its child agent CLIs find tools
	// in ~/.local/bin, /usr/local/bin, /usr/bin, and /bin across Docker and cloud VMs.
	remoteNovadLaunchPath = `$HOME/.local/bin:/usr/local/bin:/usr/bin:/bin:$PATH`

	// hostAuthSyncShellSnippet copies only CLI auth/settings files needed for
	// authentication (omitting codex config.toml which often references host-OS
	// absolute paths like model_catalog_json that fail on Linux, and omitting
	// transcripts/caches) from a read-only /run/nova-host-auth mount into $HOME
	// with 0600 permissions when not already present, and ensures headless agy
	// uses GEMINI_API_KEY ("modelProvider":"gemini") when set, without modifying
	// the mount or logging any secret values. Claude Code's settings files can have
	// a login too: novad copies that part itself, see CopyClaudeLogin.
	hostAuthSyncShellSnippet = `if [ -d /run/nova-host-auth ]; then ` +
		`if [ -d /run/nova-host-auth/codex ]; then ` +
		`mkdir -p "$HOME/.codex" && chmod 700 "$HOME/.codex"; ` +
		`for f in auth.json credentials.json; do ` +
		`if [ -f "/run/nova-host-auth/codex/$f" ] && [ ! -e "$HOME/.codex/$f" ]; then ` +
		`(cp "/run/nova-host-auth/codex/$f" "$HOME/.codex/$f" && chmod 600 "$HOME/.codex/$f") || true; ` +
		`fi; done; fi; ` +
		`if [ -d /run/nova-host-auth/claude ]; then ` +
		`mkdir -p "$HOME/.claude" && chmod 700 "$HOME/.claude"; ` +
		`for f in .credentials.json credentials.json; do ` +
		`if [ -f "/run/nova-host-auth/claude/$f" ] && [ ! -e "$HOME/.claude/$f" ]; then ` +
		`(cp "/run/nova-host-auth/claude/$f" "$HOME/.claude/$f" && chmod 600 "$HOME/.claude/$f") || true; ` +
		`fi; done; fi; ` +
		`if [ -d /run/nova-host-auth/gemini ]; then ` +
		`mkdir -p "$HOME/.gemini" && chmod 700 "$HOME/.gemini"; ` +
		`for f in oauth_creds.json settings.json google_accounts.json credentials.json; do ` +
		`if [ -f "/run/nova-host-auth/gemini/$f" ] && [ ! -e "$HOME/.gemini/$f" ]; then ` +
		`(cp "/run/nova-host-auth/gemini/$f" "$HOME/.gemini/$f" && chmod 600 "$HOME/.gemini/$f") || true; ` +
		`fi; done; fi; ` +
		`fi; ` +
		`if [ -n "${GEMINI_API_KEY:-}" ]; then ` +
		`mkdir -p "$HOME/.gemini/antigravity-cli" && chmod 700 "$HOME/.gemini/antigravity-cli"; ` +
		`( { command -v node >/dev/null 2>&1 && node -e 'const fs=require("fs");const p=process.argv[1];let d={};if(fs.existsSync(p)){const raw=fs.readFileSync(p,"utf8").trim();if(raw){const parsed=JSON.parse(raw);if(!parsed||typeof parsed!=="object"||Array.isArray(parsed))process.exit(1);d=parsed;}}d.modelProvider="gemini";fs.writeFileSync(p,JSON.stringify(d)+"\n",{mode:0o600});' -- "$HOME/.gemini/antigravity-cli/settings.json" 2>/dev/null; } || { [ -e "$HOME/.gemini/antigravity-cli/settings.json" ] || printf '%s\n' '{"modelProvider":"gemini"}' > "$HOME/.gemini/antigravity-cli/settings.json"; } ) && [ -f "$HOME/.gemini/antigravity-cli/settings.json" ] && chmod 600 "$HOME/.gemini/antigravity-cli/settings.json" || true; ` +
		`fi`
)

type sqlitecoreReleaseSpec struct {
	URL    string
	SHA256 string
}

var (
	// BootstrapHealthTimeout bounds how long BootstrapNovad waits for /healthz.
	BootstrapHealthTimeout = 45 * time.Second
	// BootstrapPollInterval is the delay between /healthz polls during bootstrap.
	BootstrapPollInterval = 250 * time.Millisecond

	// sqlitecoreReleases pins the official prebuilt MyGo v0.10.0 Sqlitecore
	// Linux shared libraries and their verified SHA-256 digests.
	sqlitecoreReleases = map[string]sqlitecoreReleaseSpec{
		"amd64": {
			URL:    "https://github.com/egoist/mygo/releases/download/native-sqlitecore/Sqlitecore-linux-amd64-81aad721b6fd.so",
			SHA256: "81aad721b6fd3673bca25436d9521b2896e4b01e75fa6d41af1b52cd1485fd33",
		},
		"arm64": {
			URL:    "https://github.com/egoist/mygo/releases/download/native-sqlitecore/Sqlitecore-linux-arm64-2a0725d65873.so",
			SHA256: "2a0725d6587388fefe3f04b28f9eafbd66b2f67aa6d413f89aee32238d1ff4ef",
		},
	}

	// sqlitecoreTempSearchDirs lists fallback temp directories searched for
	// pre-downloaded libSqlitecore-linux-<arch>.so files.
	sqlitecoreTempSearchDirs = []string{"/tmp/nova-sqlitecore"}

	sqlitecoreHTTPClient = &http.Client{Timeout: 60 * time.Second}
)

// BootstrapNovad uploads (when needed) and launches the headless Linux novad
// binary (along with libSqlitecore.so for MyGo FFI) inside a running sandbox,
// waits until /healthz reports ready, and returns the EndpointInfo HostManager
// uses to connect to novad.
func BootstrapNovad(
	ctx context.Context,
	adapter Adapter,
	creds map[string]string,
	inst protocol.SandboxInstance,
	novadBinaryPath string,
	remoteToken string,
	port int,
) (EndpointInfo, error) {
	return BootstrapNovadWithEnv(ctx, adapter, creds, inst, novadBinaryPath, remoteToken, port, nil)
}

// BootstrapNovadWithEnv is BootstrapNovad plus launchEnv, passed via
// SandboxExecParams.Env, which adapters hand to the provider apart from the
// command: its text stays readable on the machine and in the provider's logs.
// launchEnv never reaches the installed bundle, so snapshots stay
// credential-free, and launchEnv["GH_TOKEN"] is scrubbed from errors.
func BootstrapNovadWithEnv(
	ctx context.Context,
	adapter Adapter,
	creds map[string]string,
	inst protocol.SandboxInstance,
	novadBinaryPath string,
	remoteToken string,
	port int,
	launchEnv map[string]string,
) (EndpointInfo, error) {
	ghToken := launchEnv["GH_TOKEN"]
	if ghToken == "" {
		return bootstrapNovad(ctx, adapter, creds, inst, novadBinaryPath, remoteToken, port, launchEnv)
	}
	scrub := func(s string) string { return strings.ReplaceAll(s, ghToken, "[REDACTED]") }
	if fn, ok := ctx.Value(progressKey{}).(ProgressFunc); ok && fn != nil {
		ctx = WithProgress(ctx, func(step, label, detail, phase string) {
			fn(step, label, scrub(detail), phase)
		})
	}
	ep, err := bootstrapNovad(ctx, adapter, creds, inst, novadBinaryPath, remoteToken, port, launchEnv)
	if err != nil && strings.Contains(err.Error(), ghToken) {
		err = errors.New(scrub(err.Error()))
	}
	return ep, err
}

// NovadID reads in a sandbox who its novad is. Unlike an answer from its address,
// this can't be from another program.
func NovadID(exec func(protocol.SandboxExecParams) (protocol.SandboxExecResult, error)) (string, error) {
	res, err := exec(protocol.SandboxExecParams{Command: novadIDCommand, TimeoutSeconds: 10})
	if err != nil {
		return "", err
	}
	return novadID(res)
}

const novadIDCommand = "cat " + remoteNovadData + "/" + lifecycle.HostIDFileName

func novadID(res protocol.SandboxExecResult) (string, error) {
	id, err := uuid.Parse(strings.TrimSpace(res.Stdout))
	if err != nil || res.ExitCode != 0 || res.TimedOut {
		return "", fmt.Errorf("no ID (exit %d): %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return id.String(), nil
}

// OldNovadLeft reports whether a setup from before novad had its port first
// failed in this sandbox, and left the older novad running: the setup replaced
// the tokens, but no novad wrote daemon.json after that, as each one does last.
// The older one works on with a database of the newer version, and its agents
// can't reach it.
func OldNovadLeft(exec func(protocol.SandboxExecParams) (protocol.SandboxExecResult, error)) (bool, error) {
	const yes, no = "nova-old-novad-left", "nova-setup-complete"
	res, err := exec(protocol.SandboxExecParams{
		Command:        fmt.Sprintf(`cd %s && if [ -f daemon.json ] && [ remote-token -nt daemon.json ]; then echo %s; else echo %s; fi`, remoteNovadData, yes, no),
		TimeoutSeconds: 10,
	})
	switch out := strings.TrimSpace(res.Stdout); {
	case err != nil:
		return false, err
	case out == yes || out == no:
		return out == yes, nil
	default:
		return false, fmt.Errorf("no clear answer (exit %d): %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
}

// stageCommand writes the token that it has in its environment to the file staged.
func stageCommand(staged string) string {
	return fmt.Sprintf(`umask 077 && mkdir -p %[2]s && chmod 700 %[2]s && `+
		`{ [ -n "$%[1]s" ] || { echo "%[1]s did not reach the sandbox" | tee -a %[2]s/novad.log >&2; exit 1; }; } && `+
		`mkdir -p %[2]s/novad-starts && { find %[2]s/novad-starts -type f ! -name '%[5]s*' -mmin +10 -exec rm -f {} + || :; } && printf '%%s' "$%[1]s" > %[4]s && chmod 600 %[4]s && echo %[3]s`,
		lifecycle.EnvRemoteToken, remoteNovadData, tokenStaged, staged, lifecycle.LockFileName)
}

func launchCommand(listenAddr, staged string) string {
	return fmt.Sprintf(
		`export PATH="%s" IS_SANDBOX=1 && `+
			// 077 is for the files with secrets only: novad and every program
			// that it starts inherit the mask of this shell.
			`umask 022 && `+
			`{ (umask 077; %s); NOVAD_BIN=%s; [ -x "$NOVAD_BIN" ] || NOVAD_BIN="$(command -v novad 2>/dev/null || echo %s)"; `+
			`NOVAD_DIR="$(dirname "$NOVAD_BIN")"; `+
			`if [ -f "$NOVAD_DIR/libSqlitecore.so" ]; then export MYGO_NATIVE_SQLITECORE="$NOVAD_DIR/libSqlitecore.so" LD_LIBRARY_PATH="$NOVAD_DIR${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}"; fi; `+
			`nohup "$NOVAD_BIN" daemon --data-dir %s --listen %s --remote-token-file %s/remote-token --take-over %s >>%s/novad.log 2>&1 </dev/null & }`,
		remoteNovadLaunchPath,
		hostAuthSyncShellSnippet,
		remoteNovadPath,
		remoteNovadPath,
		remoteNovadData,
		shellQuote(listenAddr),
		remoteNovadData,
		staged,
		remoteNovadData,
	)
}

// resultCommand waits for what the new novad says about its start.
func resultCommand(staged string) string {
	return fmt.Sprintf(`f=%s.result; i=0; while [ ! -e "$f" ] && [ $i -lt 450 ]; do i=$((i+1)); sleep 0.2; done; cat "$f" && rm -f "$f"`, staged)
}

// tokenStaged is how the command that writes novad's token confirms it.
const tokenStaged = "nova-token-staged"

func bootstrapNovad(
	ctx context.Context,
	adapter Adapter,
	creds map[string]string,
	inst protocol.SandboxInstance,
	novadBinaryPath string,
	remoteToken string,
	port int,
	launchEnv map[string]string,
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

	ReportProgress(ctx, "bootstrap_novad", "Setting up sandbox daemon", "Checking novad installation…", "running")

	// 1. Resolve target Linux CPU architecture (probing uname -m when inst.Arch
	// is empty or generic like "linux").
	arch := detectSandboxArch(ctx, adapter, creds, inst)

	// 2. Resolve local Linux novad binary and matching libSqlitecore.so.
	explicitBin := strings.TrimSpace(novadBinaryPath) != "" || strings.TrimSpace(os.Getenv("NOVA_LINUX_NOVAD_BIN")) != ""
	binPath := strings.TrimSpace(novadBinaryPath)
	if binPath == "" {
		builtPath, err := BuildOrCacheLinuxNovad(ctx, "", "", arch)
		if err != nil {
			err = fmt.Errorf("resolve headless Linux novad binary: %w", err)
			ReportProgress(ctx, "bootstrap_novad", "Setting up sandbox daemon", err.Error(), "error")
			return EndpointInfo{}, err
		}
		binPath = builtPath
	}

	allowDownload := !(testing.Testing() && explicitBin)
	sqlitePath, err := resolveLinuxSqlitecoreForNovad(ctx, "", arch, binPath, allowDownload)
	if err != nil {
		if !allowDownload && errors.Is(err, os.ErrNotExist) {
			sqlitePath = ""
		} else {
			err = fmt.Errorf("resolve Linux libSqlitecore.so (%s): %w", arch, err)
			ReportProgress(ctx, "bootstrap_novad", "Setting up sandbox daemon", err.Error(), "error")
			return EndpointInfo{}, err
		}
	}

	fingerprint, err := computeBundleFingerprintFiles(binPath, sqlitePath)
	if err != nil {
		err = fmt.Errorf("fingerprint novad bundle: %w", err)
		ReportProgress(ctx, "bootstrap_novad", "Setting up sandbox daemon", err.Error(), "error")
		return EndpointInfo{}, err
	}

	// Choose bind address: 127.0.0.1:<port> for Boat.dev (relayed over
	// localhost: true hosted port so novad stays off the VM's public IP) and
	// SSH-only tunnels; 0.0.0.0:<port> for Docker port-forwarded containers.
	caps := adapter.Info().Capabilities
	listenAddr := fmt.Sprintf("0.0.0.0:%d", port)
	if adapter.ID() == protocol.SandboxProviderBoat || (caps.SupportsSSH && !caps.SupportsPortProxy && adapter.ID() != protocol.SandboxProviderDocker) {
		listenAddr = fmt.Sprintf("127.0.0.1:%d", port)
	}

	execEnv := make(map[string]string, len(launchEnv))
	for k, v := range launchEnv {
		if isValidEnvKey(k) {
			execEnv[k] = v
		}
	}
	// Each attempt has a file of its own for its token.
	staged := remoteNovadData + "/novad-starts/" + uuid.NewString()
	const stepProbe, stepStage, stepLaunch, stepResult, stepID = 0, 1, 2, 3, 4
	steps := []protocol.SandboxExecParams{
		stepProbe:  {Command: buildVersionProbeCommand(fingerprint, sqlitePath != ""), TimeoutSeconds: 15},
		stepStage:  {Command: stageCommand(staged), Env: map[string]string{lifecycle.EnvRemoteToken: remoteToken}, TimeoutSeconds: 15},
		stepLaunch: {Command: launchCommand(listenAddr, staged), Env: execEnv, TimeoutSeconds: 30, Detached: true},
		stepResult: {Command: resultCommand(staged), TimeoutSeconds: 100},
		stepID:     {Command: novadIDCommand, TimeoutSeconds: 10},
	}
	exec := func(p protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
		return adapter.Exec(ctx, creds, inst.ID, p)
	}
	// InstaBox takes about 2 seconds for each command, so there the first step that is
	// asked for brings along all after it. They stop where the setup below does.
	done := make(map[int]protocol.SandboxExecResult)
	run := func(step int) (protocol.SandboxExecResult, error) {
		if adapter.ID() != protocol.SandboxProviderInstaBox {
			return exec(steps[step])
		}
		if _, ok := done[step]; !ok {
			results, err := execTogether(exec, steps[step:])
			if err != nil {
				return protocol.SandboxExecResult{}, fmt.Errorf("the command for the whole setup: %w", err)
			}
			for i, res := range results {
				done[step+i] = res
			}
		}
		return done[step], nil
	}

	// 3. Probe remote sandbox for matching .novad-version + executable novad
	// (+ libSqlitecore.so when bundled). Skip upload completely on cache hit.
	probeRes, err := run(stepProbe)
	if err == nil && (probeRes.TimedOut || probeRes.ExitCode != 0 && probeRes.ExitCode != 1) {
		err = fmt.Errorf("no clear answer (exit %d): %s", probeRes.ExitCode, strings.TrimSpace(probeRes.Stderr))
	}
	if err != nil {
		err = fmt.Errorf("check the novad inside sandbox: %w", err) // An install could replace a good one.
		ReportProgress(ctx, "bootstrap_novad", "Setting up sandbox daemon", err.Error(), "error")
		return EndpointInfo{}, err
	}
	installed := probeRes.ExitCode == 0

	if !installed {
		ReportProgress(ctx, "bootstrap_novad", "Setting up sandbox daemon", "Uploading novad + SQLite runtime…", "running")
		if err := InstallNovadBundle(ctx, adapter, creds, inst, binPath, sqlitePath, fingerprint); err != nil {
			ReportProgress(ctx, "bootstrap_novad", "Setting up sandbox daemon", err.Error(), "error")
			return EndpointInfo{}, err
		}
	} else {
		ReportProgress(ctx, "bootstrap_novad", "Setting up sandbox daemon", "Reusing pre-installed novad", "running")
	}

	// 4. Export PATH and IS_SANDBOX=1 (so Claude Code permits bypassPermissions when
	// running as root inside isolated containers/VMs), write 0600 remote-token file,
	// copy any read-only host auth credential files into $HOME (0600), and launch
	// novad detached with the launch environment and MYGO_NATIVE_SQLITECORE pointing to
	// the sibling libSqlitecore.so.
	ReportProgress(ctx, "bootstrap_novad", "Setting up sandbox daemon", "Starting novad daemon…", "running")
	// The token is staged first, by a command that is waited for and confirms
	// it: a detached one can't say that it failed. The new novad makes it the
	// active one after it has stopped the old one, or keeps that one if it takes
	// this token (see takeOver in cmd/novad). Each attempt removes what is left of
	// those that must have ended.
	tokenRes, err := run(stepStage)
	if err == nil && (tokenRes.ExitCode != 0 || strings.TrimSpace(tokenRes.Stdout) != tokenStaged) {
		err = fmt.Errorf("not confirmed (exit %d): %s", tokenRes.ExitCode, strings.TrimSpace(tokenRes.Stderr))
	}
	if err != nil {
		err = fmt.Errorf("write novad's token inside sandbox: %w", err)
		ReportProgress(ctx, "bootstrap_novad", "Setting up sandbox daemon", err.Error(), "error")
		return EndpointInfo{}, err
	}
	startRes, err := run(stepLaunch)
	if err != nil {
		err = fmt.Errorf("start novad inside sandbox: %w", err)
	} else if startRes.TimedOut || startRes.ExitCode != 0 {
		err = fmt.Errorf("start novad failed (exit %d, timed out: %v): %s", startRes.ExitCode, startRes.TimedOut, strings.TrimSpace(startRes.Stderr))
	}
	if err != nil {
		// No novad removes the token then. One that did start changes nothing
		// without it, and says so.
		rmCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		_, _ = adapter.Exec(rmCtx, creds, inst.ID, protocol.SandboxExecParams{Command: "rm -f " + staged, TimeoutSeconds: 15})
		cancel()
		ReportProgress(ctx, "bootstrap_novad", "Setting up sandbox daemon", err.Error(), "error")
		return EndpointInfo{}, err
	}

	// The result comes once a novad that takes the token listens. Until then, the
	// old one may answer below although it is about to be stopped.
	result, err := run(stepResult)
	if out := strings.TrimSpace(result.Stdout); err == nil && (result.TimedOut || result.ExitCode != 0 || out != "kept" && out != "replaced") {
		if out == "" {
			out = "no result; novad.log tail: " + readRemoteNovadLogTail(ctx, adapter, creds, inst.ID)
		}
		err = errors.New(out)
	}
	if err != nil {
		err = fmt.Errorf("start novad inside sandbox: %w", err)
		ReportProgress(ctx, "bootstrap_novad", "Setting up sandbox daemon", err.Error(), "error")
		return EndpointInfo{}, err
	}

	// 5. Resolve sandbox endpoint (loopback port, provider HTTPS/WSS proxy, or SSH tunnel).
	ep, err := adapter.Endpoint(ctx, creds, inst.ID, port)
	if err != nil {
		err = fmt.Errorf("resolve sandbox endpoint for port %d: %w", port, err)
		ReportProgress(ctx, "bootstrap_novad", "Setting up sandbox daemon", err.Error(), "error")
		return EndpointInfo{}, err
	}
	if id, ok := done[stepID]; ok {
		ep.NovadID, _ = novadID(id) // Without it, the caller asks again.
	}
	ReportProgress(ctx, "bootstrap_novad", "Setting up sandbox daemon", "novad started", "done")

	// 6. Wait for novad /healthz readiness.
	ReportProgress(ctx, "wait_healthz", "Waiting for daemon readiness", "Polling /healthz…", "running")
	if err := waitForNovadHealth(ctx, adapter, creds, inst.ID, ep, port, remoteToken); err != nil {
		err = fmt.Errorf("wait for novad /healthz: %w", err)
		ReportProgress(ctx, "wait_healthz", "Waiting for daemon readiness", err.Error(), "error")
		return EndpointInfo{}, err
	}
	ReportProgress(ctx, "wait_healthz", "Waiting for daemon readiness", "Daemon ready", "done")

	return ep, nil
}

// InstallNovadBundle packs novad, optional libSqlitecore.so, and .novad-version
// into a single .tar.gz archive, uploads it to the sandbox, and extracts it
// atomically into $HOME/.local/bin/. It installs ONLY the binaries and version
// marker and NEVER writes remote-token or any credentials, making it safe for
// building reusable pre-baked base images and snapshots.
func InstallNovadBundle(
	ctx context.Context,
	adapter Adapter,
	creds map[string]string,
	inst protocol.SandboxInstance,
	novadPath string,
	sqlitePath string,
	fingerprint string,
) error {
	if adapter == nil {
		return errors.New("sandbox adapter is nil")
	}
	if strings.TrimSpace(inst.ID) == "" {
		return errors.New("sandbox instance ID is required")
	}
	novadPath = strings.TrimSpace(novadPath)
	if novadPath == "" {
		return errors.New("novad binary path is required")
	}

	rawNovad, err := os.ReadFile(novadPath)
	if err != nil {
		return fmt.Errorf("read novad binary %s: %w", novadPath, err)
	}
	if len(rawNovad) == 0 {
		return fmt.Errorf("novad binary %s is empty", novadPath)
	}

	var rawSqlite []byte
	sqlitePath = strings.TrimSpace(sqlitePath)
	if sqlitePath != "" {
		rawSqlite, err = os.ReadFile(sqlitePath)
		if err != nil {
			return fmt.Errorf("read libSqlitecore.so %s: %w", sqlitePath, err)
		}
		if len(rawSqlite) == 0 {
			return fmt.Errorf("libSqlitecore.so %s is empty", sqlitePath)
		}
	}

	fingerprint = strings.TrimSpace(fingerprint)
	if fingerprint == "" {
		fingerprint = computeBundleFingerprint(rawNovad, rawSqlite)
	}

	archiveData, err := packNovadBundleTarGz(rawNovad, rawSqlite, fingerprint)
	if err != nil {
		return fmt.Errorf("pack novad bundle archive: %w", err)
	}

	if err := uploadBootstrapArchive(ctx, adapter, creds, inst.ID, remoteUploadTarGz, archiveData); err != nil {
		return fmt.Errorf("upload novad bundle: %w", err)
	}

	installCmd := fmt.Sprintf(
		`mkdir -p %s && TMPDIR_NOVAD="%s/.novad-install.$$" && rm -rf "$TMPDIR_NOVAD" && mkdir -p "$TMPDIR_NOVAD" && `+
			`(tar -xzf %s -C "$TMPDIR_NOVAD" && chmod 0755 "$TMPDIR_NOVAD/novad" && mv -f "$TMPDIR_NOVAD/novad" %s && `+
			`([ ! -f "$TMPDIR_NOVAD/libSqlitecore.so" ] || (chmod 0755 "$TMPDIR_NOVAD/libSqlitecore.so" && mv -f "$TMPDIR_NOVAD/libSqlitecore.so" %s)) && `+
			`chmod 0644 "$TMPDIR_NOVAD/.novad-version" && mv -f "$TMPDIR_NOVAD/.novad-version" %s); `+
			`RC=$?; rm -rf "$TMPDIR_NOVAD" %s %s; exit $RC`,
		remoteNovadDir,
		remoteNovadDir,
		shellQuote(remoteUploadTarGz),
		remoteNovadPath,
		remoteSqlitecorePath,
		remoteNovadVersion,
		shellQuote(remoteUploadTarGz),
		shellQuote(remoteUploadTarGz+".b64"),
	)
	installRes, err := adapter.Exec(ctx, creds, inst.ID, protocol.SandboxExecParams{
		Command:        installCmd,
		TimeoutSeconds: 60,
	})
	if err != nil {
		return fmt.Errorf("install novad bundle: %w", err)
	}
	if installRes.ExitCode != 0 {
		return fmt.Errorf("install novad bundle failed (exit %d): %s", installRes.ExitCode, strings.TrimSpace(installRes.Stderr))
	}
	return nil
}

// ResolveLinuxSqlitecore resolves the Linux libSqlitecore.so shared library
// required by MyGo's SQLite FFI plugin, checking env override, bundled app
// resources, sibling of NOVA_LINUX_NOVAD_BIN, persistent cache, explicit/temp
// cache, and falling back to a SHA-256 verified download from the pinned MyGo
// release URL.
func ResolveLinuxSqlitecore(ctx context.Context, cacheDir, arch string) (string, error) {
	return resolveLinuxSqlitecoreForNovad(ctx, cacheDir, arch, "", true)
}

func resolveLinuxSqlitecoreForNovad(ctx context.Context, cacheDir, arch, novadPath string, allowDownload bool) (string, error) {
	arch = normalizeLinuxArch(arch)
	libName := fmt.Sprintf("libSqlitecore-linux-%s.so", arch)

	// 1. Explicit env override.
	if envLib := strings.TrimSpace(os.Getenv("NOVA_LINUX_SQLITECORE_LIB")); fileExistsNonEmpty(envLib) {
		return envLib, nil
	}

	// 2. Bundled app resources relative to os.Executable().
	if exePath, err := os.Executable(); err == nil && exePath != "" {
		exeDir := filepath.Dir(exePath)
		for _, candidate := range []string{
			filepath.Join(exeDir, "..", "Resources", libName),
			filepath.Join(exeDir, libName),
		} {
			cleaned := filepath.Clean(candidate)
			if fileExistsNonEmpty(cleaned) {
				return cleaned, nil
			}
		}
	}

	// 3. Sibling of resolved novad binary (or NOVA_LINUX_NOVAD_BIN).
	refNovad := strings.TrimSpace(novadPath)
	if refNovad == "" {
		refNovad = strings.TrimSpace(os.Getenv("NOVA_LINUX_NOVAD_BIN"))
	}
	if refNovad != "" {
		novadDir := filepath.Dir(refNovad)
		for _, candidate := range []string{
			filepath.Join(novadDir, libName),
			filepath.Join(novadDir, "libSqlitecore.so"),
		} {
			cleaned := filepath.Clean(candidate)
			if fileExistsNonEmpty(cleaned) {
				return cleaned, nil
			}
		}
	}

	persistentCacheDir := ""
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		persistentCacheDir = filepath.Join(home, ".glitched-nova", "bin")
	}
	trimmedCacheDir := strings.TrimSpace(cacheDir)
	tempCacheDir := filepath.Join(os.TempDir(), "nova-bootstrap-cache")

	if trimmedCacheDir != "" {
		// 5a. Explicit cacheDir.
		candidate := filepath.Join(trimmedCacheDir, libName)
		if fileExistsNonEmpty(candidate) {
			return candidate, nil
		}
	} else {
		// 4. Persistent cache (~/.glitched-nova/bin/libSqlitecore-linux-<arch>.so).
		if persistentCacheDir != "" {
			candidate := filepath.Join(persistentCacheDir, libName)
			if fileExistsNonEmpty(candidate) {
				return candidate, nil
			}
		}
		// 5b. Pre-downloaded temp dirs (e.g. /tmp/nova-sqlitecore) and temp bootstrap cache.
		for _, dir := range sqlitecoreTempSearchDirs {
			if strings.TrimSpace(dir) == "" {
				continue
			}
			candidate := filepath.Join(dir, libName)
			if fileExistsNonEmpty(candidate) {
				return candidate, nil
			}
		}
		candidate := filepath.Join(tempCacheDir, libName)
		if fileExistsNonEmpty(candidate) {
			return candidate, nil
		}
	}

	if !allowDownload {
		return "", fmt.Errorf("libSqlitecore.so for linux/%s not found locally: %w", arch, os.ErrNotExist)
	}

	// 6. Fallback HTTP download with strict SHA-256 verification and atomic rename.
	spec, ok := sqlitecoreReleases[arch]
	if !ok || strings.TrimSpace(spec.URL) == "" {
		return "", fmt.Errorf("no prebuilt libSqlitecore.so release configured for linux/%s", arch)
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
		return "", fmt.Errorf("create sqlitecore cache dir: %w", err)
	}

	outPath := filepath.Join(targetDir, libName)
	if err := downloadVerifiedFile(ctx, sqlitecoreHTTPClient, spec.URL, spec.SHA256, outPath, 0o755); err != nil {
		return "", fmt.Errorf("download libSqlitecore.so for linux/%s: %w", arch, err)
	}
	return outPath, nil
}

func downloadVerifiedFile(ctx context.Context, client *http.Client, rawURL, expectedSHA256, destPath string, perm os.FileMode) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	resp, err := pickHTTPClient(client).Do(req)
	if err != nil {
		return novaclient.HubRequestError(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d from %s", resp.StatusCode, redactURLForError(rawURL))
	}

	tmpFile, err := os.CreateTemp(filepath.Dir(destPath), filepath.Base(destPath)+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmpFile, h), io.LimitReader(resp.Body, sqlitecoreMaxDownloadBytes+1))
	closeErr := tmpFile.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if n == 0 {
		return errors.New("downloaded file is empty")
	}
	if n > sqlitecoreMaxDownloadBytes {
		return fmt.Errorf("downloaded file exceeds %d byte limit", sqlitecoreMaxDownloadBytes)
	}

	want := strings.ToLower(strings.TrimSpace(expectedSHA256))
	got := hex.EncodeToString(h.Sum(nil))
	if want != "" && got != want {
		return fmt.Errorf("sha256 mismatch: got %s, want %s", got, want)
	}
	if err := os.Chmod(tmpPath, perm); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func buildVersionProbeCommand(fingerprint string, requireSqlite bool) string {
	if requireSqlite {
		return fmt.Sprintf(
			`[ -x %s ] && [ -f %s ] && [ -f %s ] && [ "$(cat %s)" = %s ]`,
			remoteNovadPath,
			remoteSqlitecorePath,
			remoteNovadVersion,
			remoteNovadVersion,
			shellQuote(fingerprint),
		)
	}
	return fmt.Sprintf(
		`[ -x %s ] && [ -f %s ] && [ "$(cat %s)" = %s ]`,
		remoteNovadPath,
		remoteNovadVersion,
		remoteNovadVersion,
		shellQuote(fingerprint),
	)
}

func detectSandboxArch(ctx context.Context, adapter Adapter, creds map[string]string, inst protocol.SandboxInstance) string {
	if arch, ok := parseKnownLinuxArch(inst.Arch); ok {
		return arch
	}
	if adapter != nil && strings.TrimSpace(inst.ID) != "" {
		res, err := adapter.Exec(ctx, creds, inst.ID, protocol.SandboxExecParams{
			Command:        "uname -m",
			TimeoutSeconds: 10,
		})
		if err == nil && res.ExitCode == 0 {
			if arch, ok := parseKnownLinuxArch(res.Stdout); ok {
				return arch
			}
		}
	}
	return "amd64"
}

func computeBundleFingerprint(novadBytes, sqliteBytes []byte) string {
	h := sha256.New()
	_, _ = h.Write(novadBytes)
	if len(sqliteBytes) > 0 {
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(sqliteBytes)
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

func computeBundleFingerprintFiles(novadPath, sqlitePath string) (string, error) {
	h := sha256.New()
	if err := hashFileInto(h, novadPath); err != nil {
		return "", fmt.Errorf("hash novad binary %s: %w", novadPath, err)
	}
	if strings.TrimSpace(sqlitePath) != "" {
		_, _ = h.Write([]byte{0})
		if err := hashFileInto(h, sqlitePath); err != nil {
			return "", fmt.Errorf("hash libSqlitecore.so %s: %w", sqlitePath, err)
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:12], nil
}

func hashFileInto(w io.Writer, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	n, err := io.Copy(w, f)
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("file %s is empty", path)
	}
	return nil
}

func packNovadBundleTarGz(novadBytes, sqliteBytes []byte, fingerprint string) ([]byte, error) {
	var buf bytes.Buffer
	gz, err := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	if err != nil {
		return nil, err
	}
	tw := tar.NewWriter(gz)
	writeEntry := func(name string, mode int64, data []byte) error {
		if err := tw.WriteHeader(&tar.Header{
			Name:     name,
			Mode:     mode,
			Size:     int64(len(data)),
			Typeflag: tar.TypeReg,
		}); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	if err := writeEntry("novad", 0o755, novadBytes); err != nil {
		_ = tw.Close()
		_ = gz.Close()
		return nil, err
	}
	if len(sqliteBytes) > 0 {
		if err := writeEntry("libSqlitecore.so", 0o755, sqliteBytes); err != nil {
			_ = tw.Close()
			_ = gz.Close()
			return nil, err
		}
	}
	if err := writeEntry(".novad-version", 0o644, []byte(fingerprint)); err != nil {
		_ = tw.Close()
		_ = gz.Close()
		return nil, err
	}
	if err := tw.Close(); err != nil {
		_ = gz.Close()
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func resolveLocalNovadBundle(ctx context.Context, arch string, allowDownload bool) (novadPath, sqlitePath, fingerprint string, err error) {
	arch = normalizeLinuxArch(arch)
	novadPath, err = BuildOrCacheLinuxNovad(ctx, "", "", arch)
	if err != nil {
		return "", "", "", err
	}
	sqlitePath, err = resolveLinuxSqlitecoreForNovad(ctx, "", arch, novadPath, allowDownload)
	if err != nil {
		if !allowDownload && errors.Is(err, os.ErrNotExist) {
			sqlitePath = ""
		} else {
			return "", "", "", err
		}
	}
	fingerprint, err = computeBundleFingerprintFiles(novadPath, sqlitePath)
	if err != nil {
		return "", "", "", err
	}
	return novadPath, sqlitePath, fingerprint, nil
}

// novadCacheMu keeps launches at the same time from building into the same cache.
// novadBuiltHere holds what this process has put there.
var (
	novadCacheMu   sync.Mutex
	novadBuiltHere = map[string]bool{}
)

// hubCommit is the Git commit this program was built from, or "" if that isn't
// known or there were uncommitted changes. It is a variable for tests.
var hubCommit = func() string {
	info, _ := debug.ReadBuildInfo()
	return cleanCommit(info)
}

// HubCommit is the Git commit this novad was built from, or "" if that isn't known.
func HubCommit() string { return hubCommit() }

func cleanCommit(info *debug.BuildInfo) (commit string) {
	if info == nil {
		return ""
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" {
			commit = s.Value
		} else if s.Key == "vcs.modified" && s.Value != "false" {
			return ""
		}
	}
	return commit
}

func novadCommit(path string) string {
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		return ""
	}
	return cleanCommit(info)
}

// BuildOrCacheLinuxNovad resolves a static headless Linux novad binary: the one
// in NOVA_LINUX_NOVAD_BIN, one that is bundled with the app, one in cacheDir if
// the caller names a folder, or else one of the same version as this hub from the
// cache or its source.
func BuildOrCacheLinuxNovad(ctx context.Context, repoDir, cacheDir, arch string) (string, error) {
	arch = normalizeLinuxArch(arch)
	binName := fmt.Sprintf("novad-linux-%s", arch)

	// 1. Explicit env override.
	if envBin := strings.TrimSpace(os.Getenv("NOVA_LINUX_NOVAD_BIN")); fileExistsNonEmpty(envBin) {
		return envBin, nil
	}

	// 2. Bundled app resources relative to os.Executable(), or a novad beside it if
	// that is of the same version.
	commit := hubCommit()
	fits := func(path string) bool { return commit != "" && novadCommit(path) == commit }
	if exePath, err := os.Executable(); err == nil && exePath != "" {
		exeDir := filepath.Dir(exePath)
		if bundled := filepath.Join(exeDir, "..", "Resources", binName); fileExistsNonEmpty(bundled) {
			return bundled, nil
		}
		if beside := filepath.Join(exeDir, binName); fits(beside) {
			return beside, nil
		}
	}

	// 3. The cache. Other hubs of this user may share it, so each version has a file
	// of its own, and so has each process that doesn't know its version.
	novadCacheMu.Lock()
	defer novadCacheMu.Unlock()
	outPath := filepath.Join(strings.TrimSpace(cacheDir), binName)
	if strings.TrimSpace(cacheDir) != "" {
		if fileExistsNonEmpty(outPath) {
			return outPath, nil
		}
	} else {
		name := binName + "-" + cmp.Or(commit, fmt.Sprintf("process-%d", os.Getpid()))
		dirs := novadCacheDirs()
		for _, dir := range dirs {
			path := filepath.Join(dir, name)
			if fits(path) || (commit == "" && novadBuiltHere[path] && fileExistsNonEmpty(path)) {
				return path, nil
			}
		}
		for _, dir := range dirs {
			outPath = filepath.Join(dir, name)
			_ = os.MkdirAll(dir, 0o700)
			if probe, err := os.MkdirTemp(dir, ".novad-build-"); err == nil {
				_ = os.Remove(probe)
				break
			}
		}
	}

	// 4. The source.
	if err := buildLinuxNovad(ctx, repoDir, commit, arch, outPath); err != nil {
		version := "its own version"
		if commit != "" {
			version = "commit " + commit
		}
		return "", fmt.Errorf("the hub has no Linux novad of %s to put on a VM, and can't build it: %w. Build one from the hub's source with \"CGO_ENABLED=0 GOOS=linux GOARCH=%s go build ./cmd/novad\" and set NOVA_LINUX_NOVAD_BIN to it", version, err, arch)
	}
	novadBuiltHere[outPath] = true
	return outPath, nil
}

// novadCacheDirs are the home folder's, and the temp folder's in case that one
// can't be written to.
func novadCacheDirs() (dirs []string) {
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		dirs = append(dirs, filepath.Join(home, ".glitched-nova", "bin"))
	}
	return append(dirs, filepath.Join(os.TempDir(), "nova-bootstrap-cache"))
}

// buildLinuxNovad cross-compiles novad from a commit of the source, or from the
// source as it is now if commit is empty.
func buildLinuxNovad(ctx context.Context, repoDir, commit, arch, outPath string) error {
	goBin, err := findGoBinary()
	if err != nil {
		return err
	}
	dir, err := findNovaModuleRoot(repoDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o700); err != nil {
		return fmt.Errorf("create novad cache dir: %w", err)
	}
	tmp, err := os.MkdirTemp(filepath.Dir(outPath), ".novad-build-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	args := []string{"build", "-ldflags=-s -w", "-o", filepath.Join(tmp, "novad")}
	if commit != "" {
		// The source may have moved on since this hub was built.
		root, src := dir, filepath.Join(tmp, "src")
		git := func(ctx context.Context, args ...string) error {
			out, err := exec.CommandContext(ctx, "git", append([]string{"-C", root, "-c", "core.hooksPath=" + os.DevNull}, args...)...).CombinedOutput()
			if err != nil {
				return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
			}
			return nil
		}
		defer func() { _ = git(context.WithoutCancel(ctx), "worktree", "remove", "--force", src) }()
		if err := git(ctx, "worktree", "add", "--detach", src, commit); err != nil {
			return fmt.Errorf("check out that commit from %s: %w", root, err)
		}
		dir, args = src, append(args, "-buildvcs=true")
	}
	cmd := exec.CommandContext(ctx, goBin, append(args, "./cmd/novad")...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("cross-compile linux/%s novad: %w: %s", arch, err, strings.TrimSpace(string(output)))
	}
	if err := os.Rename(filepath.Join(tmp, "novad"), outPath); err != nil {
		return fmt.Errorf("finalize cached novad binary: %w", err)
	}
	return nil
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
	remoteToken string,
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

	client := novaclient.StayOnHub(&http.Client{Timeout: 5 * time.Second})
	var lastErr error

	for {
		if ep.HTTPURL != "" && ep.Transport != EndpointSSHTunnel {
			err := probeHTTPHealthz(deadlineCtx, client, ep)
			if err == nil {
				// The hub has just set it up, so it can prove that it knows the token.
				err = proveRemoteToken(deadlineCtx, client, ep, remoteToken)
			}
			if err == nil || errors.Is(err, errOldBinary) {
				return err // It won't get newer.
			}
			lastErr = mergeProbeErr(deadlineCtx, lastErr, err)
		} else {
			res, err := adapter.Exec(deadlineCtx, creds, sandboxID, protocol.SandboxExecParams{
				// Another start can have replaced novad and its token meanwhile. The
				// file says which one it uses, so the token isn't sent to the port.
				Command: fmt.Sprintf(`[ "$(cat %s/remote-token)" = "$%s" ] || { echo "novad has another token" >&2; exit 1; }; `+
					`curl -fsS http://127.0.0.1:%[3]d/healthz 2>/dev/null || wget -qO- http://127.0.0.1:%[3]d/healthz`, remoteNovadData, lifecycle.EnvRemoteToken, port),
				Env:            map[string]string{lifecycle.EnvRemoteToken: remoteToken},
				TimeoutSeconds: 5,
			})
			if err == nil && res.ExitCode == 0 && healthBodyReady([]byte(res.Stdout)) {
				return nil
			}
			if err != nil {
				lastErr = mergeProbeErr(deadlineCtx, lastErr, err)
			} else {
				lastErr = fmt.Errorf("in-sandbox /healthz exit=%d stderr=%s", res.ExitCode, strings.TrimSpace(res.Stderr))
			}
		}

		select {
		case <-deadlineCtx.Done():
			if u, ok := errors.AsType[unreached](lastErr); ok {
				slog.Warn("novad not reached", "sandbox", sandboxID, "err", novaclient.HubRequestError(u.error))
			}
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

func mergeProbeErr(deadlineCtx context.Context, prev, next error) error {
	if prev != nil && deadlineCtx.Err() != nil && errors.Is(next, deadlineCtx.Err()) {
		return prev
	}
	return next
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
	status, body, err := askNovad(ctx, client, ep, http.MethodGet, "/healthz", "")
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("GET /healthz returned status %d", status)
	}
	if !healthBodyReady(body) {
		return fmt.Errorf("GET /healthz reported not ready")
	}
	return nil
}

// proveRemoteToken has a novad that the hub has just set up prove that it knows the
// token. That can be the one from before, if its token stays the same.
func proveRemoteToken(ctx context.Context, client *http.Client, ep EndpointInfo, remoteToken string) error {
	ep, _ = ep.withoutLogin()
	base, err := ep.base()
	if err != nil {
		return err
	}
	_, err = lifecycle.AskLoginProof(ctx, client, base.String(), ep.Headers, remoteToken)
	if errors.Is(err, lifecycle.ErrLoginUnknown) {
		return errTokenRefused
	} else if errors.Is(err, lifecycle.ErrNoLoginProof) {
		return errOldBinary
	} else if _, failed := errors.AsType[*url.Error](err); failed {
		return unreached{err}
	}
	return err
}

// withoutLogin is ep without another login for novad, which would answer for the
// token. held says that there was one, or one for the provider's proxy: then that can
// be what was refused.
func (ep EndpointInfo) withoutLogin() (_ EndpointInfo, held bool) {
	ep.Headers = maps.Clone(ep.Headers)
	maps.DeleteFunc(ep.Headers, func(k, _ string) bool {
		isToken := protocol.IsNovadLogin(k, ep.TokenHeader)
		held = held || isToken || strings.EqualFold(strings.TrimSpace(k), "Authorization")
		return isToken
	})
	return ep, held
}

var errTokenRefused = errors.New("novad refused the token")

// errOldBinary is a novad that the hub has just set up. Only a binary that somebody
// chose can be older than the hub.
var errOldBinary = errors.New("the novad binary for sandboxes is older than this hub and can't prove that it knows its login. Set NOVA_LINUX_NOVAD_BIN to one of the hub's version, or unset it")

// AcceptsToken sends the token to a novad at ep that is too old for a proof, and asks
// for a ticket with it. It is false only if novad refused the token; any other failure
// is an error. client has to reach ep.
func AcceptsToken(ctx context.Context, client *http.Client, ep EndpointInfo, remoteToken string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ep, held := ep.withoutLogin()
	direct := *client
	direct.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	status, body, err := askNovad(ctx, &direct, ep, http.MethodPost, "/api/ws-ticket", remoteToken)
	if err != nil {
		return false, err
	}
	// The text is from every novad so far. The provider's proxy can send a 401 too.
	if status == http.StatusUnauthorized && !held && strings.TrimSpace(string(body)) == "unauthorized" {
		return false, nil
	}
	var reply struct {
		Ticket string `json:"ticket"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &reply) != nil || reply.Ticket == "" {
		return false, fmt.Errorf("novad did not accept its new token (status %d)", status)
	}
	return true, nil
}

// unreached is a request to a new novad that didn't get through. The error of a
// start has it, and agents read that, so it doesn't say where the novad is.
type unreached struct{ error }

func (e unreached) Error() string {
	return "novad can't be reached: " + novaclient.WhyUnreached(e.error)
}
func (e unreached) Unwrap() error { return e.error }

// errBadEndpoint stands for the parser's error, which has the whole address, and
// that can hold a login.
var errBadEndpoint = errors.New("the provider gave an address that can't be used")

// base is the address of novad, with what the provider wants in the query.
func (ep EndpointInfo) base() (*url.URL, error) {
	u, err := url.Parse(ep.HTTPURL)
	if err != nil {
		return nil, errBadEndpoint
	}
	q := u.Query()
	for k, v := range ep.QueryParams {
		if q.Get(k) == "" {
			q.Set(k, v)
		}
	}
	u.RawQuery = q.Encode()
	u.Path, u.RawPath = strings.TrimRight(u.Path, "/"), ""
	return u, nil
}

func askNovad(ctx context.Context, client *http.Client, ep EndpointInfo, method, path, remoteToken string) (int, []byte, error) {
	u, err := ep.base()
	if err != nil {
		return 0, nil, err
	}
	u.Path += path

	req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
	if err != nil {
		return 0, nil, errBadEndpoint
	}
	for k, v := range ep.Headers {
		if strings.TrimSpace(v) != "" {
			req.Header.Set(k, v)
		}
	}
	if remoteToken != "" { // as the hub connects afterwards
		if ep.TokenHeader != "" && !strings.EqualFold(ep.TokenHeader, "Authorization") {
			req.Header.Set(ep.TokenHeader, remoteToken)
		} else {
			req.Header.Set("Authorization", "Bearer "+remoteToken)
		}
	}

	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, unreached{err}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, body, err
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

func parseKnownLinuxArch(arch string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(arch)) {
	case "arm64", "aarch64":
		return "arm64", true
	case "amd64", "x86_64", "x64":
		return "amd64", true
	default:
		return "", false
	}
}

func normalizeLinuxArch(arch string) string {
	if a, ok := parseKnownLinuxArch(arch); ok {
		return a
	}
	return "amd64"
}
