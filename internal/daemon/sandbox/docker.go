package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/protocol"
)

const (
	// Leave time around novad's shutdown for signaling and process exit.
	dockerStopGrace   = lifecycle.ShutdownTimeout + 10*time.Second
	dockerStopSeconds = int(dockerStopGrace / time.Second)
	// A container without an init ignores the signal, and Docker waits in vain.
	dockerStopSecondsAfterNovad = 5

	dockerAPIVersion                  = "v1.47"
	defaultDockerImage                = "ubuntu:24.04"
	dockerBaseImageRepo               = "glitched-nova-sandbox"
	dockerBaseEnvRecipeVersion        = "v3"
	dockerHostAuthMountRoot           = "/run/nova-host-auth"
	dockerAntigravityLinuxAuthRelPath = ".glitched-nova/sandbox-auth/antigravity-linux"
	dockerAntigravityContainerAuthDir = "/root/.gemini/antigravity-cli"
)

var dockerForwardedHostEnvVars = []string{
	"ANTHROPIC_API_KEY",
	"OPENAI_API_KEY",
	"GEMINI_API_KEY",
	"GOOGLE_API_KEY",
	"GOOGLE_GENAI_USE_VERTEXAI",
	"GOOGLE_CLOUD_PROJECT",
	"GOOGLE_CLOUD_LOCATION",
	"CLAUDE_CODE_OAUTH_TOKEN",
}

type hostAuthBindSpec struct {
	relHostPath   string
	containerPath string
	expectDir     bool
}

var dockerHostAuthBindSpecs = []hostAuthBindSpec{
	{relHostPath: ".codex", containerPath: dockerHostAuthMountRoot + "/codex", expectDir: true},
	{relHostPath: ".claude", containerPath: dockerHostAuthMountRoot + "/claude", expectDir: true},
	{relHostPath: ".claude.json", containerPath: dockerHostAuthMountRoot + "/claude.json", expectDir: false},
	{relHostPath: ".gemini", containerPath: dockerHostAuthMountRoot + "/gemini", expectDir: true},
}

// dockerBaseToolchainPrepScript installs the base Linux development toolchain
// (git, curl, ssh, ripgrep, jq, python3), Node.js (>=20, preferring Node 22 LTS
// via NodeSource with distro fallback), and the Claude Code
// (@anthropic-ai/claude-code), Codex (@openai/codex), and Antigravity (agy)
// CLIs inside the temporary EnsureBaseImage builder container before commit.
//
// Individual agent CLI installs and --version probes emit non-fatal warnings
// on offline or restricted networks so base toolchain prep still completes,
// while standard online builds install and verify git, claude, codex, and agy.
const dockerBaseToolchainPrepScript = `set -e
export DEBIAN_FRONTEND=noninteractive
export PATH="$HOME/.local/bin:/usr/local/bin:/usr/bin:/bin:$PATH"
if command -v apt-get >/dev/null 2>&1; then
  apt-get update
  apt-get install -y --no-install-recommends \
    ca-certificates curl git openssh-client bash procps ripgrep jq python3 gnupg xz-utils
  NODE_MAJOR="$(node -p 'parseInt(process.versions.node,10)' 2>/dev/null || echo 0)"
  if [ "${NODE_MAJOR:-0}" -lt 20 ]; then
    NS_SCRIPT="/tmp/nodesource-setup-22.sh"
    if curl -fsSL https://deb.nodesource.com/setup_22.x -o "$NS_SCRIPT" && bash "$NS_SCRIPT"; then
      apt-get install -y --no-install-recommends nodejs
    else
      echo "WARN: NodeSource Node 22 setup failed, falling back to distro nodejs/npm" >&2
      apt-get install -y --no-install-recommends nodejs npm
    fi
    rm -f "$NS_SCRIPT"
  fi
  rm -rf /var/lib/apt/lists/*
fi
git --version
if command -v npm >/dev/null 2>&1; then
  npm install -g --no-audit --no-fund @anthropic-ai/claude-code || echo "WARN: failed to install @anthropic-ai/claude-code" >&2
  npm install -g --no-audit --no-fund @openai/codex || echo "WARN: failed to install @openai/codex" >&2
  npm cache clean --force >/dev/null 2>&1 || true
else
  echo "WARN: npm not found; skipping agent CLI installation" >&2
fi
if command -v claude >/dev/null 2>&1; then
  claude --version || echo "WARN: claude --version failed" >&2
else
  echo "WARN: claude binary not found after install" >&2
fi
if command -v codex >/dev/null 2>&1; then
  codex --version || echo "WARN: codex --version failed" >&2
else
  echo "WARN: codex binary not found after install" >&2
fi
if ! command -v agy >/dev/null 2>&1; then
  curl -fsSL https://antigravity.google/cli/install.sh | bash || echo "WARN: failed to install agy CLI" >&2
fi
if [ -x "$HOME/.local/bin/agy" ] && [ ! -e /usr/local/bin/agy ]; then
  ln -sf "$HOME/.local/bin/agy" /usr/local/bin/agy || true
fi
if command -v agy >/dev/null 2>&1; then
  agy --version || echo "WARN: agy --version failed" >&2
else
  echo "WARN: agy binary not found after install" >&2
fi
`

// DockerAdapter implements Adapter and FileUploader against Docker Engine API v1.47
// over a local Unix socket (Docker Desktop, OrbStack, Colima, Podman) or DOCKER_HOST
// using pure Go stdlib net/http with zero external SDK dependencies.
type DockerAdapter struct {
	SocketPath string
	HTTPClient *http.Client

	// AllowHostAuthMountsInTests opts in to mounting local host CLI auth files
	// under /run/nova-host-auth (read-only) and persistent Linux agy auth
	// under /root/.gemini/antigravity-cli (read-write) during `go test` runs
	// (requires HostHomeDir to be set).
	AllowHostAuthMountsInTests bool
	// HostHomeDir overrides os.UserHomeDir when resolving host CLI auth mounts (used in tests).
	HostHomeDir string

	buildMu    sync.Mutex
	buildLocks map[string]*sync.Mutex
}

// NewDockerAdapter creates a DockerAdapter that auto-discovers local Docker/OrbStack/Colima sockets.
func NewDockerAdapter() *DockerAdapter {
	return &DockerAdapter{}
}

func (a *DockerAdapter) ID() protocol.SandboxProviderID {
	return protocol.SandboxProviderDocker
}

func (a *DockerAdapter) Info() protocol.SandboxProviderInfo {
	return protocol.SandboxProviderInfo{
		ID:          protocol.SandboxProviderDocker,
		Name:        "Docker / OrbStack",
		Description: "Zero-cost local Linux containers via Docker Desktop, OrbStack, or Colima Unix socket.",
		DocsURL:     "https://docs.docker.com/reference/api/engine/",
		Available:   true,
		Capabilities: protocol.SandboxCapabilities{
			RequiresAPIKey:     false,
			SupportsBaseURL:    true,
			SupportsStopResume: true,
			SupportsSnapshots:  false,
			SupportsFork:       false,
			SupportsSSH:        false,
			SupportsPortProxy:  false,
			SupportsDesktopURL: false,
			SupportsExecStream: false,
			Sizes: []protocol.SandboxSizeSpec{
				{ID: "small", Label: "Small (2 vCPU · 2 GB RAM)", VCPU: 2, MemoryMB: 2048},
				{ID: "default", Label: "Default (4 vCPU · 4 GB RAM)", VCPU: 4, MemoryMB: 4096, Default: true},
				{ID: "large", Label: "Large (8 vCPU · 8 GB RAM)", VCPU: 8, MemoryMB: 8192},
			},
		},
		CredentialFields: []protocol.SandboxCredentialField{
			{
				Key:         CredSocketPath,
				Label:       "Docker Socket / Host",
				Description: "Optional Unix socket path or DOCKER_HOST override. Auto-detects OrbStack, Docker, and Colima.",
				EnvVar:      "DOCKER_HOST",
				Secret:      false,
				Required:    false,
				Placeholder: "/var/run/docker.sock",
			},
		},
	}
}

func (a *DockerAdapter) ValidateCredentials(ctx context.Context, creds map[string]string) (protocol.SandboxCredentialStatus, error) {
	now := time.Now().UTC()
	client, baseURL, socketLabel, err := a.clientFor(creds)
	if err != nil {
		return protocol.SandboxCredentialStatus{
			Configured: false,
			Source:     "none",
			Valid:      boolPtr(false),
			Error:      err.Error(),
			CheckedAt:  timePtr(now),
		}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/_ping", nil)
	if err != nil {
		return protocol.SandboxCredentialStatus{
			Configured: false,
			Source:     "socket",
			BaseURL:    socketLabel,
			Valid:      boolPtr(false),
			Error:      err.Error(),
			CheckedAt:  timePtr(now),
		}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return protocol.SandboxCredentialStatus{
			Configured: false,
			Source:     "socket",
			BaseURL:    socketLabel,
			Valid:      boolPtr(false),
			Error:      fmt.Sprintf("docker daemon unreachable (%s): %v", socketLabel, err),
			CheckedAt:  timePtr(now),
		}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		apiErr := parseAPIError(a.ID(), resp.StatusCode, body)
		return protocol.SandboxCredentialStatus{
			Configured: false,
			Source:     "socket",
			BaseURL:    socketLabel,
			Valid:      boolPtr(false),
			Error:      apiErr.Error(),
			CheckedAt:  timePtr(now),
		}, apiErr
	}

	hint := socketLabel
	var ver struct {
		Version    string `json:"Version"`
		APIVersion string `json:"ApiVersion"`
	}
	if _, _, verr := doJSONRequest(ctx, client, a.ID(), http.MethodGet, baseURL+"/"+dockerAPIVersion+"/version", nil, nil, &ver); verr == nil && ver.Version != "" {
		hint = fmt.Sprintf("Docker %s (%s)", ver.Version, socketLabel)
	}

	return protocol.SandboxCredentialStatus{
		Configured: true,
		Source:     "socket",
		MaskedHint: hint,
		BaseURL:    socketLabel,
		Valid:      boolPtr(true),
		CheckedAt:  timePtr(now),
	}, nil
}

func (a *DockerAdapter) Create(ctx context.Context, creds map[string]string, params protocol.SandboxCreateParams) (protocol.SandboxInstance, error) {
	client, baseURL, _, err := a.clientFor(creds)
	if err != nil {
		return protocol.SandboxInstance{}, err
	}

	image := strings.TrimSpace(params.Image)
	if image == "" {
		image = defaultDockerImage
	}
	portKey := fmt.Sprintf("%d/tcp", DefaultNovadPort)
	labels := mergeLabels(params.Labels, "nova.size", strings.TrimSpace(params.Size))
	if name := strings.TrimSpace(params.Name); name != "" {
		labels["nova.name"] = name
	}

	var envList []string
	seenEnv := make(map[string]struct{}, len(params.Env)+len(dockerForwardedHostEnvVars))
	for k, v := range params.Env {
		if isValidEnvKey(k) {
			envList = append(envList, k+"="+v)
			seenEnv[k] = struct{}{}
		}
	}
	for _, k := range dockerForwardedHostEnvVars {
		if _, exists := seenEnv[k]; exists {
			continue
		}
		if v := os.Getenv(k); strings.TrimSpace(v) != "" {
			envList = append(envList, k+"="+v)
			seenEnv[k] = struct{}{}
		}
	}

	hostCfg := dockerHostConfig{
		Init: true,
		PortBindings: map[string][]dockerPortBinding{
			portKey: {{HostIP: "127.0.0.1", HostPort: "0"}},
		},
	}
	if !testing.Testing() || (a.AllowHostAuthMountsInTests && strings.TrimSpace(a.HostHomeDir) != "") {
		if binds := a.resolveHostAuthBinds(); len(binds) > 0 {
			hostCfg.Binds = binds
		}
	}
	switch strings.ToLower(strings.TrimSpace(params.Size)) {
	case "small":
		hostCfg.NanoCPUs = 2_000_000_000
		hostCfg.Memory = 2 * 1024 * 1024 * 1024
	case "large":
		hostCfg.NanoCPUs = 8_000_000_000
		hostCfg.Memory = 8 * 1024 * 1024 * 1024
	}

	reqBody := dockerCreateRequest{
		Image:        image,
		Cmd:          []string{"sleep", "infinity"},
		StopTimeout:  dockerStopSeconds, // Only Stop asks novad to finish. Docker's own stops and restarts don't reach it.
		WorkingDir:   "/workspace",
		Env:          envList,
		Labels:       labels,
		ExposedPorts: map[string]struct{}{portKey: {}},
		HostConfig:   hostCfg,
	}

	baseName := sanitizeDockerContainerName(params.Name)
	candidateName := baseName
	pulled := false
	const maxNameCollisionRetries = 3
	nameRetries := 0

	ReportProgress(ctx, "create_sandbox", "Starting Docker container", "Creating container…", "running")

	var createResp struct {
		ID       string   `json:"Id"`
		Warnings []string `json:"Warnings"`
	}
	for {
		createURL := baseURL + "/" + dockerAPIVersion + "/containers/create"
		if candidateName != "" {
			createURL += "?name=" + url.QueryEscape(candidateName)
		}
		// It goes on when the caller has gone, or nobody would know of a
		// container that Docker makes meanwhile.
		createCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		status, _, createErr := doJSONRequest(createCtx, client, a.ID(), http.MethodPost, createURL, nil, reqBody, &createResp)
		cancel()
		if createErr == nil {
			break
		}
		if status == http.StatusNotFound && !pulled {
			pulled = true
			ReportProgress(ctx, "create_sandbox", "Starting Docker container", "Pulling "+image+"…", "running")
			if pullErr := a.pullImage(ctx, client, baseURL, image); pullErr != nil {
				return protocol.SandboxInstance{}, fmt.Errorf("pull docker image %s: %w", image, pullErr)
			}
			continue
		}
		if status == http.StatusConflict && baseName != "" && nameRetries < maxNameCollisionRetries {
			nameRetries++
			candidateName = appendDockerNameSuffix(baseName, randomHex(3))
			continue
		}
		return protocol.SandboxInstance{}, createErr
	}
	if strings.TrimSpace(createResp.ID) == "" {
		return protocol.SandboxInstance{}, errors.New("docker create container returned empty ID")
	}

	// Start the newly created container immediately so it has an active loopback port binding.
	ReportProgress(ctx, "create_sandbox", "Starting Docker container", "Starting container…", "running")
	// One that can't be used is in no list of Nova's that would delete it.
	discard := func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if err := a.Delete(ctx, creds, createResp.ID); err != nil {
			slog.Warn("delete the container that couldn't be started", "container", createResp.ID, "err", err)
		}
	}
	startURL := fmt.Sprintf("%s/%s/containers/%s/start", baseURL, dockerAPIVersion, url.PathEscape(createResp.ID))
	status, _, err := doJSONRequest(ctx, client, a.ID(), http.MethodPost, startURL, nil, nil, nil)
	if err != nil && status != http.StatusNotModified {
		discard()
		return protocol.SandboxInstance{}, err
	}

	inst, err := a.Get(ctx, creds, createResp.ID)
	if err != nil {
		discard()
		return protocol.SandboxInstance{}, err
	}
	ReportProgress(ctx, "create_sandbox", "Starting Docker container", "Container running", "done")
	return inst, nil
}

func (a *DockerAdapter) List(ctx context.Context, creds map[string]string) ([]protocol.SandboxInstance, error) {
	client, baseURL, _, err := a.clientFor(creds)
	if err != nil {
		return nil, err
	}

	filtersJSON, _ := json.Marshal(map[string][]string{
		"label": {LabelManaged + "=true"},
	})
	listURL := fmt.Sprintf("%s/%s/containers/json?all=true&filters=%s", baseURL, dockerAPIVersion, url.QueryEscape(string(filtersJSON)))

	var containers []dockerContainerSummary
	if _, _, err := doJSONRequest(ctx, client, a.ID(), http.MethodGet, listURL, nil, nil, &containers); err != nil {
		return nil, err
	}

	out := make([]protocol.SandboxInstance, 0, len(containers))
	for _, c := range containers {
		name := ""
		if len(c.Names) > 0 {
			name = strings.TrimPrefix(c.Names[0], "/")
		}
		if labelName := strings.TrimSpace(c.Labels["nova.name"]); labelName != "" {
			name = labelName
		}
		created := time.Unix(c.Created, 0).UTC()
		inst := protocol.SandboxInstance{
			ID:         c.ID,
			ProviderID: protocol.SandboxProviderDocker,
			Name:       name,
			State:      normalizeDockerState(c.State),
			Size:       c.Labels["nova.size"],
			Image:      c.Image,
			Platform:   "linux",
			WorkDir:    "/workspace",
			Labels:     cloneStringMap(c.Labels),
			CreatedAt:  created,
			UpdatedAt:  created,
		}
		for _, p := range c.Ports {
			if p.PrivatePort == DefaultNovadPort && p.PublicPort > 0 {
				ip := p.IP
				if ip == "" || ip == "0.0.0.0" {
					ip = "127.0.0.1"
				}
				inst.HTTPURL = fmt.Sprintf("http://%s:%d", ip, p.PublicPort)
				inst.WSURL = fmt.Sprintf("ws://%s:%d/ws", ip, p.PublicPort)
				break
			}
		}
		out = append(out, inst)
	}
	return out, nil
}

func (a *DockerAdapter) Get(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	client, baseURL, _, err := a.clientFor(creds)
	if err != nil {
		return protocol.SandboxInstance{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return protocol.SandboxInstance{}, errors.New("container ID is required")
	}

	inspectURL := fmt.Sprintf("%s/%s/containers/%s/json", baseURL, dockerAPIVersion, url.PathEscape(id))
	var info dockerContainerInspect
	if _, _, err := doJSONRequest(ctx, client, a.ID(), http.MethodGet, inspectURL, nil, nil, &info); err != nil {
		return protocol.SandboxInstance{}, err
	}

	name := strings.TrimPrefix(info.Name, "/")
	if labelName := strings.TrimSpace(info.Config.Labels["nova.name"]); labelName != "" {
		name = labelName
	}
	arch := a.resolveContainerArch(ctx, client, baseURL, info)
	inst := protocol.SandboxInstance{
		ID:         info.ID,
		ProviderID: protocol.SandboxProviderDocker,
		Name:       name,
		State:      normalizeDockerState(info.State.Status),
		Size:       info.Config.Labels["nova.size"],
		Image:      info.Config.Image,
		Platform:   "linux",
		Arch:       arch,
		WorkDir:    info.Config.WorkingDir,
		Labels:     cloneStringMap(info.Config.Labels),
		LastError:  info.State.Error,
		CreatedAt:  parseTimeRFC3339(info.Created),
		UpdatedAt:  time.Now().UTC(),
	}
	if inst.WorkDir == "" {
		inst.WorkDir = "/workspace"
	}
	if ep, epErr := extractDockerEndpoint(info, DefaultNovadPort); epErr == nil {
		inst.HTTPURL = ep.HTTPURL
		inst.WSURL = ep.WSURL
	}
	return inst, nil
}

func (a *DockerAdapter) Start(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	client, baseURL, _, err := a.clientFor(creds)
	if err != nil {
		return protocol.SandboxInstance{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return protocol.SandboxInstance{}, errors.New("container ID is required")
	}

	startURL := fmt.Sprintf("%s/%s/containers/%s/start", baseURL, dockerAPIVersion, url.PathEscape(id))
	status, _, err := doJSONRequest(ctx, client, a.ID(), http.MethodPost, startURL, nil, nil, nil)
	if err != nil && status != http.StatusNotModified {
		return protocol.SandboxInstance{}, err
	}
	return a.Get(ctx, creds, id)
}

func (a *DockerAdapter) Stop(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	client, baseURL, _, err := a.clientFor(creds)
	if err != nil {
		return protocol.SandboxInstance{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return protocol.SandboxInstance{}, errors.New("container ID is required")
	}

	// Docker's init forwards SIGTERM to sleep, not to the novad that bootstrap
	// starts separately. Ask that daemon to drain first. A broken sandbox
	// must still be stoppable if novad is missing or unresponsive. Then the
	// container ends itself, in case this hub is gone by then.
	containerURL := fmt.Sprintf("%s/%s/containers/%s", baseURL, dockerAPIVersion, url.PathEscape(id))
	wait := dockerStopSeconds
	drainCtx, cancel := context.WithTimeout(ctx, dockerStopGrace)
	var info dockerContainerInspect
	_, _, inspectErr := doJSONRequest(drainCtx, client, a.ID(), http.MethodGet, containerURL+"/json", nil, nil, &info)
	if inspectErr == nil && info.Config.Labels[LabelManaged] == "true" && info.State.Status == "running" {
		res, err := a.Exec(drainCtx, creds, info.ID, protocol.SandboxExecParams{
			Command: `"` + remoteNovadPath + `" stop --data-dir "` + remoteNovadData + `"; c=$?; (sleep 2; kill 1) >/dev/null 2>&1 & exit $c`,
		})
		if err != nil || res.ExitCode != 0 {
			slog.Warn("could not confirm novad shutdown before stopping Docker container", "container", info.ID, "exit", res.ExitCode, "err", err)
		} else {
			wait = dockerStopSecondsAfterNovad
		}
	}
	cancel()

	stopURL := fmt.Sprintf("%s/stop?t=%d", containerURL, wait)
	status, _, err := doJSONRequest(ctx, client, a.ID(), http.MethodPost, stopURL, nil, nil, nil)
	if err != nil && status != http.StatusNotModified {
		return protocol.SandboxInstance{}, err
	}
	return a.Get(ctx, creds, id)
}

func (a *DockerAdapter) Delete(ctx context.Context, creds map[string]string, id string) error {
	client, baseURL, _, err := a.clientFor(creds)
	if err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("container ID is required")
	}

	delURL := fmt.Sprintf("%s/%s/containers/%s?force=true", baseURL, dockerAPIVersion, url.PathEscape(id))
	status, _, err := doJSONRequest(ctx, client, a.ID(), http.MethodDelete, delURL, nil, nil, nil)
	if err != nil && status != http.StatusNotFound {
		return err
	}
	return nil
}

func (a *DockerAdapter) Exec(ctx context.Context, creds map[string]string, id string, params protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
	client, baseURL, _, err := a.clientFor(creds)
	if err != nil {
		return protocol.SandboxExecResult{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return protocol.SandboxExecResult{}, errors.New("container ID is required")
	}

	var cmd []string
	if len(params.Argv) > 0 && strings.TrimSpace(params.Command) == "" {
		cmd = params.Argv
	} else if c := strings.TrimSpace(params.Command); c != "" {
		cmd = []string{"/bin/sh", "-lc", c}
	} else {
		return protocol.SandboxExecResult{}, errors.New("exec command is required")
	}

	var envList []string
	for k, v := range params.Env {
		if isValidEnvKey(k) {
			envList = append(envList, k+"="+v)
		}
	}

	execCtx := ctx
	var cancel context.CancelFunc
	if params.TimeoutSeconds > 0 {
		execCtx, cancel = context.WithTimeout(ctx, time.Duration(params.TimeoutSeconds)*time.Second)
		defer cancel()
	}

	createBody := dockerExecCreateRequest{
		AttachStdout: !params.Detached,
		AttachStderr: !params.Detached,
		Tty:          false,
		WorkingDir:   strings.TrimSpace(params.Cwd),
		Env:          envList,
		Cmd:          cmd,
	}
	var createResp struct {
		ID string `json:"Id"`
	}
	createURL := fmt.Sprintf("%s/%s/containers/%s/exec", baseURL, dockerAPIVersion, url.PathEscape(id))
	if _, _, err := doJSONRequest(execCtx, client, a.ID(), http.MethodPost, createURL, nil, createBody, &createResp); err != nil {
		return protocol.SandboxExecResult{}, err
	}
	if strings.TrimSpace(createResp.ID) == "" {
		return protocol.SandboxExecResult{}, errors.New("docker exec create returned empty ID")
	}

	startBody, _ := json.Marshal(map[string]bool{
		"Detach": params.Detached,
		"Tty":    false,
	})
	startURL := fmt.Sprintf("%s/%s/exec/%s/start", baseURL, dockerAPIVersion, url.PathEscape(createResp.ID))
	startReq, err := http.NewRequestWithContext(execCtx, http.MethodPost, startURL, bytes.NewReader(startBody))
	if err != nil {
		return protocol.SandboxExecResult{}, err
	}
	startReq.Header.Set("Content-Type", "application/json")
	execClient := client
	if params.TimeoutSeconds > 0 {
		// Let execCtx's explicit TimeoutSeconds govern long-running commands (such as
		// apt-get/npm during base image prep) instead of client's default 60s HTTP timeout.
		execClient = &http.Client{Transport: pickHTTPClient(client).Transport}
	}
	startResp, err := execClient.Do(startReq)
	if err != nil {
		if errors.Is(execCtx.Err(), context.DeadlineExceeded) {
			return protocol.SandboxExecResult{ExitCode: 124, TimedOut: true, CommandID: createResp.ID}, nil
		}
		return protocol.SandboxExecResult{}, fmt.Errorf("docker exec start: %w", err)
	}
	defer startResp.Body.Close()

	rawOut, err := io.ReadAll(io.LimitReader(startResp.Body, 16<<20))
	if err != nil {
		return protocol.SandboxExecResult{}, fmt.Errorf("read docker exec output: %w", err)
	}
	if startResp.StatusCode < 200 || startResp.StatusCode >= 300 {
		return protocol.SandboxExecResult{}, parseAPIError(a.ID(), startResp.StatusCode, rawOut)
	}

	if params.Detached {
		return protocol.SandboxExecResult{
			ExitCode:  0,
			CommandID: createResp.ID,
		}, nil
	}

	stdout, stderr := demuxDockerStream(rawOut)

	var inspectResp struct {
		Running  bool `json:"Running"`
		ExitCode int  `json:"ExitCode"`
	}
	inspectURL := fmt.Sprintf("%s/%s/exec/%s/json", baseURL, dockerAPIVersion, url.PathEscape(createResp.ID))
	if _, _, err := doJSONRequest(execCtx, client, a.ID(), http.MethodGet, inspectURL, nil, nil, &inspectResp); err != nil {
		return protocol.SandboxExecResult{
			ExitCode:  0,
			Stdout:    stdout,
			Stderr:    stderr,
			CommandID: createResp.ID,
		}, nil
	}
	return protocol.SandboxExecResult{
		ExitCode:  inspectResp.ExitCode,
		Stdout:    stdout,
		Stderr:    stderr,
		CommandID: createResp.ID,
	}, nil
}

// Endpoint returns the loopback-published HTTP/WS endpoint for port inside the container.
func (a *DockerAdapter) Endpoint(ctx context.Context, creds map[string]string, id string, port int) (EndpointInfo, error) {
	client, baseURL, _, err := a.clientFor(creds)
	if err != nil {
		return EndpointInfo{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return EndpointInfo{}, errors.New("container ID is required")
	}
	if port <= 0 {
		port = DefaultNovadPort
	}

	inspectURL := fmt.Sprintf("%s/%s/containers/%s/json", baseURL, dockerAPIVersion, url.PathEscape(id))
	var info dockerContainerInspect
	if _, _, err := doJSONRequest(ctx, client, a.ID(), http.MethodGet, inspectURL, nil, nil, &info); err != nil {
		return EndpointInfo{}, err
	}
	return extractDockerEndpoint(info, port)
}

// UploadFile implements FileUploader using Docker's PUT /containers/{id}/archive
// endpoint with an in-memory tar archive (stdlib archive/tar).
func (a *DockerAdapter) UploadFile(ctx context.Context, creds map[string]string, id, remotePath string, data []byte) error {
	client, baseURL, _, err := a.clientFor(creds)
	if err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	remotePath = strings.TrimSpace(remotePath)
	if id == "" || remotePath == "" {
		return errors.New("container ID and remotePath are required")
	}

	dir := path.Dir(remotePath)
	base := path.Base(remotePath)
	if dir == "." || dir == "" {
		dir = "/"
	}

	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	if err := tw.WriteHeader(&tar.Header{
		Name: base,
		Mode: 0o644,
		Size: int64(len(data)),
	}); err != nil {
		return fmt.Errorf("write tar header: %w", err)
	}
	if _, err := tw.Write(data); err != nil {
		return fmt.Errorf("write tar body: %w", err)
	}
	if err := tw.Close(); err != nil {
		return fmt.Errorf("close tar archive: %w", err)
	}

	archiveURL := fmt.Sprintf("%s/%s/containers/%s/archive?path=%s", baseURL, dockerAPIVersion, url.PathEscape(id), url.QueryEscape(dir))
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, archiveURL, bytes.NewReader(tarBuf.Bytes()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-tar")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("docker upload archive: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return parseAPIError(a.ID(), resp.StatusCode, raw)
	}
	return nil
}

// EnsureBaseImage guarantees that a clean, credential-free Docker image tagged
// `glitched-nova-sandbox:<sanitizedBase>-<recipeVersion>-<arch>-<fingerprint>`
// exists locally with the base Linux toolchain (git, curl, Node 22, claude, codex, agy)
// and the novad + libSqlitecore.so + .novad-version bundle pre-installed.
func (a *DockerAdapter) EnsureBaseImage(
	ctx context.Context,
	creds map[string]string,
	baseImage string,
	novadPath string,
	sqlitePath string,
	fingerprint string,
) (string, error) {
	client, baseURL, _, err := a.clientFor(creds)
	if err != nil {
		return "", err
	}
	baseImage = strings.TrimSpace(baseImage)
	if baseImage == "" {
		baseImage = defaultDockerImage
	}
	novadPath = strings.TrimSpace(novadPath)
	if novadPath == "" {
		return "", errors.New("novad binary path is required to build base image")
	}
	fingerprint = strings.TrimSpace(fingerprint)
	if fingerprint == "" {
		var fpErr error
		fingerprint, fpErr = computeBundleFingerprintFiles(novadPath, sqlitePath)
		if fpErr != nil {
			return "", fmt.Errorf("compute novad bundle fingerprint: %w", fpErr)
		}
	}

	arch := a.detectDockerArch(ctx, client, baseURL, baseImage)
	tagSuffix := formatDockerBaseTagSuffix(baseImage, arch, fingerprint)
	fullTag := dockerBaseImageRepo + ":" + tagSuffix

	ReportProgress(ctx, "base_image", "Preparing Docker environment", "Checking cached base image…", "running")

	// Fast-path before taking the per-tag build lock.
	if a.imageExists(ctx, client, baseURL, fullTag) {
		ReportProgress(ctx, "base_image", "Preparing Docker environment", "Reusing cached base image", "done")
		return fullTag, nil
	}

	unlock := a.lockImageBuild(fullTag)
	defer unlock()

	// Double-check after acquiring the per-tag lock in case a concurrent caller built it.
	if a.imageExists(ctx, client, baseURL, fullTag) {
		ReportProgress(ctx, "base_image", "Preparing Docker environment", "Reusing cached base image", "done")
		return fullTag, nil
	}

	// Ensure base image is present locally.
	if !a.imageExists(ctx, client, baseURL, baseImage) {
		ReportProgress(ctx, "base_image", "Preparing Docker environment", "Pulling "+baseImage+"…", "running")
		if err := a.pullImage(ctx, client, baseURL, baseImage); err != nil {
			return "", fmt.Errorf("pull base docker image %s: %w", baseImage, err)
		}
	}

	// Create temporary builder container without Nova managed label or credentials.
	builderReq := dockerCreateRequest{
		Image:      baseImage,
		Cmd:        []string{"sleep", "infinity"},
		WorkingDir: "/workspace",
		Labels: map[string]string{
			"glitched-nova.builder": "true",
		},
	}
	var createResp struct {
		ID string `json:"Id"`
	}
	createURL := baseURL + "/" + dockerAPIVersion + "/containers/create"
	if _, _, err := doJSONRequest(ctx, client, a.ID(), http.MethodPost, createURL, nil, builderReq, &createResp); err != nil {
		return "", fmt.Errorf("create base image builder container: %w", err)
	}
	builderID := strings.TrimSpace(createResp.ID)
	if builderID == "" {
		return "", errors.New("docker create builder container returned empty ID")
	}
	defer func() {
		_ = a.Delete(context.WithoutCancel(ctx), creds, builderID)
	}()

	startURL := fmt.Sprintf("%s/%s/containers/%s/start", baseURL, dockerAPIVersion, url.PathEscape(builderID))
	if status, _, err := doJSONRequest(ctx, client, a.ID(), http.MethodPost, startURL, nil, nil, nil); err != nil && status != http.StatusNotModified {
		return "", fmt.Errorf("start base image builder container: %w", err)
	}

	builderInst := protocol.SandboxInstance{
		ID:         builderID,
		ProviderID: a.ID(),
		Arch:       arch,
	}
	ReportProgress(ctx, "base_image", "Preparing Docker environment", "Installing git, Node.js, Claude Code, Codex, and Antigravity…", "running")
	if err := a.prepareDockerBaseToolchain(ctx, creds, builderID); err != nil {
		return "", fmt.Errorf("prepare toolchain in base image builder: %w", err)
	}
	ReportProgress(ctx, "base_image", "Preparing Docker environment", "Installing novad daemon…", "running")
	if err := InstallNovadBundle(ctx, a, creds, builderInst, novadPath, sqlitePath, fingerprint); err != nil {
		return "", fmt.Errorf("install novad bundle in base image builder: %w", err)
	}

	ReportProgress(ctx, "base_image", "Preparing Docker environment", "Saving reusable base image…", "running")
	commitURL := fmt.Sprintf(
		"%s/%s/commit?container=%s&repo=%s&tag=%s",
		baseURL,
		dockerAPIVersion,
		url.QueryEscape(builderID),
		url.QueryEscape(dockerBaseImageRepo),
		url.QueryEscape(tagSuffix),
	)
	if _, _, err := doJSONRequest(ctx, client, a.ID(), http.MethodPost, commitURL, nil, nil, nil); err != nil {
		return "", fmt.Errorf("commit docker base image %s: %w", fullTag, err)
	}
	ReportProgress(ctx, "base_image", "Preparing Docker environment", "Base image ready", "done")
	return fullTag, nil
}

func (a *DockerAdapter) lockImageBuild(tag string) func() {
	a.buildMu.Lock()
	if a.buildLocks == nil {
		a.buildLocks = make(map[string]*sync.Mutex)
	}
	m, ok := a.buildLocks[tag]
	if !ok {
		m = &sync.Mutex{}
		a.buildLocks[tag] = m
	}
	a.buildMu.Unlock()
	m.Lock()
	return m.Unlock
}

func (a *DockerAdapter) imageExists(ctx context.Context, client *http.Client, baseURL, image string) bool {
	inspectURL := fmt.Sprintf("%s/%s/images/%s/json", baseURL, dockerAPIVersion, url.PathEscape(image))
	status, _, err := doJSONRequest(ctx, client, a.ID(), http.MethodGet, inspectURL, nil, nil, nil)
	return err == nil && status == http.StatusOK
}

func (a *DockerAdapter) pullImage(ctx context.Context, client *http.Client, baseURL, image string) error {
	repo, tag := splitDockerImageRef(image)
	if repo == "" {
		return errors.New("docker image reference is empty")
	}

	q := url.Values{}
	q.Set("fromImage", repo)
	if tag != "" {
		q.Set("tag", tag)
	}
	pullURL := fmt.Sprintf("%s/%s/images/create?%s", baseURL, dockerAPIVersion, q.Encode())

	// Image pulls can take minutes over slow links; use a context-bound client
	// sharing the same transport without a short fixed HTTP timeout.
	pullClient := &http.Client{Transport: pickHTTPClient(client).Transport}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, pullURL, nil)
	if err != nil {
		return fmt.Errorf("build docker pull request: %w", err)
	}
	resp, err := pullClient.Do(req)
	if err != nil {
		return fmt.Errorf("docker pull %s: %w", image, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return parseAPIError(a.ID(), resp.StatusCode, raw)
	}

	dec := json.NewDecoder(resp.Body)
	for {
		var line struct {
			Error       string `json:"error"`
			ErrorDetail *struct {
				Message string `json:"message"`
			} `json:"errorDetail"`
		}
		if err := dec.Decode(&line); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return fmt.Errorf("read docker pull stream for %s: %w", image, err)
		}
		if line.ErrorDetail != nil && strings.TrimSpace(line.ErrorDetail.Message) != "" {
			return fmt.Errorf("docker pull %s failed: %s", image, strings.TrimSpace(line.ErrorDetail.Message))
		}
		if strings.TrimSpace(line.Error) != "" {
			return fmt.Errorf("docker pull %s failed: %s", image, strings.TrimSpace(line.Error))
		}
	}
	return nil
}

func (a *DockerAdapter) resolveContainerArch(ctx context.Context, client *http.Client, baseURL string, info dockerContainerInspect) string {
	for _, ref := range []string{info.Image, info.Config.Image} {
		if arch := a.inspectImageArch(ctx, client, baseURL, ref); arch != "" {
			return arch
		}
	}
	if arch := a.inspectDaemonArch(ctx, client, baseURL); arch != "" {
		return arch
	}
	// Never return generic OS values like "linux" as CPU arch.
	if arch, ok := parseKnownLinuxArch(info.Platform); ok {
		return arch
	}
	return ""
}

func (a *DockerAdapter) detectDockerArch(ctx context.Context, client *http.Client, baseURL, image string) string {
	if arch := a.inspectImageArch(ctx, client, baseURL, image); arch != "" {
		return arch
	}
	if arch := a.inspectDaemonArch(ctx, client, baseURL); arch != "" {
		return arch
	}
	return "amd64"
}

func (a *DockerAdapter) detectDaemonArch(ctx context.Context, creds map[string]string) string {
	client, baseURL, _, err := a.clientFor(creds)
	if err != nil {
		return "amd64"
	}
	if arch := a.inspectDaemonArch(ctx, client, baseURL); arch != "" {
		return arch
	}
	return "amd64"
}

func (a *DockerAdapter) inspectImageArch(ctx context.Context, client *http.Client, baseURL, imageRef string) string {
	imageRef = strings.TrimSpace(imageRef)
	if imageRef == "" {
		return ""
	}
	var img struct {
		Architecture string `json:"Architecture"`
	}
	inspectURL := fmt.Sprintf("%s/%s/images/%s/json", baseURL, dockerAPIVersion, url.PathEscape(imageRef))
	if _, _, err := doJSONRequest(ctx, client, a.ID(), http.MethodGet, inspectURL, nil, nil, &img); err == nil && strings.TrimSpace(img.Architecture) != "" {
		return normalizeLinuxArch(img.Architecture)
	}
	return ""
}

func (a *DockerAdapter) inspectDaemonArch(ctx context.Context, client *http.Client, baseURL string) string {
	var sysInfo struct {
		Architecture string `json:"Architecture"`
	}
	infoURL := fmt.Sprintf("%s/%s/info", baseURL, dockerAPIVersion)
	if _, _, err := doJSONRequest(ctx, client, a.ID(), http.MethodGet, infoURL, nil, nil, &sysInfo); err == nil && strings.TrimSpace(sysInfo.Architecture) != "" {
		return normalizeLinuxArch(sysInfo.Architecture)
	}
	return ""
}

func splitDockerImageRef(image string) (repo, tag string) {
	image = strings.TrimSpace(image)
	if image == "" {
		return "", ""
	}
	if strings.Contains(image, "@") {
		return image, ""
	}
	lastSlash := strings.LastIndex(image, "/")
	lastColon := strings.LastIndex(image, ":")
	if lastColon > lastSlash {
		repo = strings.TrimSpace(image[:lastColon])
		tag = strings.TrimSpace(image[lastColon+1:])
		if tag == "" {
			tag = "latest"
		}
		return repo, tag
	}
	return image, "latest"
}

func (a *DockerAdapter) prepareDockerBaseToolchain(ctx context.Context, creds map[string]string, builderID string) error {
	res, err := a.Exec(ctx, creds, builderID, protocol.SandboxExecParams{
		Command:        dockerBaseToolchainPrepScript,
		TimeoutSeconds: 300,
	})
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		detail := strings.TrimSpace(firstNonEmpty(res.Stderr, res.Stdout))
		if detail == "" {
			return fmt.Errorf("toolchain prep exited with status %d", res.ExitCode)
		}
		return fmt.Errorf("toolchain prep exited with status %d: %s", res.ExitCode, detail)
	}
	if warn := extractToolchainWarnings(res.Stderr); warn != "" {
		log.Printf("sandbox: docker base image toolchain warnings: %s", warn)
	}
	return nil
}

func extractToolchainWarnings(stderr string) string {
	var warns []string
	for _, line := range strings.Split(stderr, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "WARN:") {
			warns = append(warns, trimmed)
		}
	}
	return strings.Join(warns, "; ")
}

func (a *DockerAdapter) resolveHostAuthBinds() []string {
	home := strings.TrimSpace(a.HostHomeDir)
	if home == "" {
		if testing.Testing() {
			return nil
		}
		var err error
		home, err = os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			return nil
		}
	}
	var binds []string
	for _, spec := range dockerHostAuthBindSpecs {
		hostPath := filepath.Join(home, spec.relHostPath)
		st, err := os.Stat(hostPath)
		if err != nil {
			continue
		}
		if st.IsDir() != spec.expectDir {
			continue
		}
		binds = append(binds, fmt.Sprintf("%s:%s:ro", hostPath, spec.containerPath))
	}
	// Mount a dedicated persistent Linux auth directory for Antigravity CLI (agy)
	// read-write to /root/.gemini/antigravity-cli so one-time `agy acp --login`
	// persists across Docker sandboxes without touching macOS ~/.gemini/antigravity-cli.
	agyAuthDir := filepath.Join(home, filepath.FromSlash(dockerAntigravityLinuxAuthRelPath))
	if err := os.MkdirAll(agyAuthDir, 0o700); err == nil {
		if st, statErr := os.Stat(agyAuthDir); statErr == nil && st.IsDir() {
			binds = append(binds, fmt.Sprintf("%s:%s:rw", agyAuthDir, dockerAntigravityContainerAuthDir))
		}
	}
	return binds
}

func formatDockerBaseTagSuffix(baseImage, arch, fingerprint string) string {
	sanitized := sanitizeDockerTagPart(baseImage)
	if sanitized == "" {
		sanitized = "base"
	}
	suffix := fmt.Sprintf("-%s-%s-%s", dockerBaseEnvRecipeVersion, normalizeLinuxArch(arch), fingerprint)
	const maxTagLen = 128
	if len(sanitized)+len(suffix) > maxTagLen {
		maxBase := maxTagLen - len(suffix)
		if maxBase < 1 {
			maxBase = 1
		}
		sanitized = strings.TrimRight(sanitized[:maxBase], "-.")
	}
	return sanitized + suffix
}

func sanitizeDockerTagPart(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	lastDash := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '.' || c == '_' {
			b.WriteByte(c)
			lastDash = false
		} else if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
	}
	return strings.Trim(b.String(), "-.")
}

func appendDockerNameSuffix(baseName, suffix string) string {
	const maxLen = 64
	if len(baseName)+1+len(suffix) > maxLen {
		baseName = strings.TrimRight(baseName[:maxLen-1-len(suffix)], "-.")
	}
	return baseName + "-" + suffix
}

func randomHex(numBytes int) string {
	if numBytes <= 0 {
		numBytes = 3
	}
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		now := fmt.Sprintf("%016x", time.Now().UnixNano())
		return now[len(now)-numBytes*2:]
	}
	return hex.EncodeToString(b)
}

func (a *DockerAdapter) clientFor(creds map[string]string) (client *http.Client, baseURL string, label string, err error) {
	target := firstNonEmpty(
		creds[CredSocketPath],
		creds[CredBaseURL],
		a.SocketPath,
		os.Getenv("DOCKER_HOST"),
	)
	if target == "" {
		target = discoverDockerSocket()
	}
	if target == "" {
		return nil, "", "", errors.New("no local Docker/OrbStack/Colima socket found")
	}

	if strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") {
		return pickHTTPClient(a.HTTPClient), strings.TrimRight(target, "/"), target, nil
	}
	if strings.HasPrefix(target, "tcp://") {
		httpTarget := "http://" + strings.TrimPrefix(target, "tcp://")
		return pickHTTPClient(a.HTTPClient), strings.TrimRight(httpTarget, "/"), target, nil
	}

	sockPath := strings.TrimPrefix(target, "unix://")
	if strings.HasPrefix(sockPath, "~/") {
		if home, herr := os.UserHomeDir(); herr == nil {
			sockPath = filepath.Join(home, sockPath[2:])
		}
	}

	if a.HTTPClient != nil {
		return a.HTTPClient, "http://docker", sockPath, nil
	}

	dialer := &net.Dialer{Timeout: 5 * time.Second}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", sockPath)
		},
	}
	return &http.Client{Transport: tr, Timeout: 60 * time.Second}, "http://docker", sockPath, nil
}

func discoverDockerSocket() string {
	home, _ := os.UserHomeDir()
	candidates := []string{}
	if home != "" {
		candidates = append(candidates,
			filepath.Join(home, ".orbstack", "run", "docker.sock"),
		)
	}
	candidates = append(candidates, "/var/run/docker.sock")
	if home != "" {
		candidates = append(candidates,
			filepath.Join(home, ".colima", "default", "docker.sock"),
			filepath.Join(home, ".docker", "run", "docker.sock"),
		)
	}
	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && (st.Mode()&os.ModeSocket != 0 || !st.IsDir()) {
			return p
		}
	}
	return "/var/run/docker.sock"
}

func extractDockerEndpoint(info dockerContainerInspect, port int) (EndpointInfo, error) {
	portKey := fmt.Sprintf("%d/tcp", port)
	bindings := info.NetworkSettings.Ports[portKey]
	if len(bindings) == 0 || strings.TrimSpace(bindings[0].HostPort) == "" {
		return EndpointInfo{}, fmt.Errorf("docker container %s has no published host port for %s", info.ID, portKey)
	}
	hostIP := strings.TrimSpace(bindings[0].HostIP)
	if hostIP == "" || hostIP == "0.0.0.0" || hostIP == "::" {
		hostIP = "127.0.0.1"
	}
	hostPort := strings.TrimSpace(bindings[0].HostPort)
	httpURL := fmt.Sprintf("http://%s:%s", hostIP, hostPort)
	return EndpointInfo{
		Transport: EndpointDirect,
		HTTPURL:   httpURL,
		WSURL:     fmt.Sprintf("ws://%s:%s/ws", hostIP, hostPort),
	}, nil
}

// demuxDockerStream parses Docker's non-TTY 8-byte multiplexed stream frames
// ([streamType(1), 0, 0, 0, size(4 big-endian)][payload]). If the data is not
// framed (e.g. a simplified mock or TTY stream), it returns the raw bytes as stdout.
func demuxDockerStream(raw []byte) (stdout, stderr string) {
	if len(raw) == 0 {
		return "", ""
	}
	var outBuf, errBuf bytes.Buffer
	pos := 0
	for pos+8 <= len(raw) {
		streamType := raw[pos]
		if (streamType != 1 && streamType != 2 && streamType != 0) || raw[pos+1] != 0 || raw[pos+2] != 0 || raw[pos+3] != 0 {
			if pos == 0 {
				return string(raw), ""
			}
			outBuf.Write(raw[pos:])
			return outBuf.String(), errBuf.String()
		}
		frameLen := int(binary.BigEndian.Uint32(raw[pos+4 : pos+8]))
		if frameLen < 0 || pos+8+frameLen > len(raw) {
			if pos == 0 {
				return string(raw), ""
			}
			outBuf.Write(raw[pos:])
			return outBuf.String(), errBuf.String()
		}
		payload := raw[pos+8 : pos+8+frameLen]
		switch streamType {
		case 2:
			errBuf.Write(payload)
		default:
			outBuf.Write(payload)
		}
		pos += 8 + frameLen
	}
	if pos < len(raw) {
		if pos == 0 {
			return string(raw), ""
		}
		outBuf.Write(raw[pos:])
	}
	return outBuf.String(), errBuf.String()
}

func normalizeDockerState(state string) string {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "restarting":
		return StateStarting
	case "running", "paused": // Its processes are still there, and "docker stop" ends them.
		return StateRunning
	case "removing":
		return StateStopping
	case "created", "exited", "dead":
		return StateStopped
	default:
		if state == "" {
			return StateStopped
		}
		return strings.ToLower(strings.TrimSpace(state))
	}
}

func sanitizeDockerContainerName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	var b strings.Builder
	for i := 0; i < len(name) && b.Len() < 64; i++ {
		c := name[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '.' || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('-')
		}
	}
	return strings.TrimLeft(b.String(), "-.")
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// --- Docker Engine API v1.47 wire types ---

type dockerPortBinding struct {
	HostIP   string `json:"HostIp,omitempty"`
	HostPort string `json:"HostPort,omitempty"`
}

type dockerHostConfig struct {
	Binds        []string                       `json:"Binds,omitempty"`
	PortBindings map[string][]dockerPortBinding `json:"PortBindings,omitempty"`
	Memory       int64                          `json:"Memory,omitempty"`
	NanoCPUs     int64                          `json:"NanoCpus,omitempty"`
	// Init puts an init in front of the container's program, which collects
	// the programs that lost their parent. "sleep infinity" never would.
	Init bool `json:"Init,omitempty"`
}

type dockerCreateRequest struct {
	Image        string              `json:"Image"`
	Cmd          []string            `json:"Cmd,omitempty"`
	StopTimeout  int                 `json:"StopTimeout,omitempty"`
	WorkingDir   string              `json:"WorkingDir,omitempty"`
	Env          []string            `json:"Env,omitempty"`
	Labels       map[string]string   `json:"Labels,omitempty"`
	ExposedPorts map[string]struct{} `json:"ExposedPorts,omitempty"`
	HostConfig   dockerHostConfig    `json:"HostConfig,omitempty"`
}

type dockerContainerSummary struct {
	ID      string            `json:"Id"`
	Names   []string          `json:"Names"`
	Image   string            `json:"Image"`
	Created int64             `json:"Created"`
	State   string            `json:"State"`
	Labels  map[string]string `json:"Labels"`
	Ports   []struct {
		IP          string `json:"IP"`
		PrivatePort int    `json:"PrivatePort"`
		PublicPort  int    `json:"PublicPort"`
		Type        string `json:"Type"`
	} `json:"Ports"`
}

type dockerContainerInspect struct {
	ID       string `json:"Id"`
	Name     string `json:"Name"`
	Image    string `json:"Image"`
	Created  string `json:"Created"`
	Platform string `json:"Platform"`
	State    struct {
		Status string `json:"Status"`
		Error  string `json:"Error"`
	} `json:"State"`
	Config struct {
		Image      string            `json:"Image"`
		WorkingDir string            `json:"WorkingDir"`
		Labels     map[string]string `json:"Labels"`
	} `json:"Config"`
	NetworkSettings struct {
		Ports map[string][]dockerPortBinding `json:"Ports"`
	} `json:"NetworkSettings"`
}

type dockerExecCreateRequest struct {
	AttachStdout bool     `json:"AttachStdout"`
	AttachStderr bool     `json:"AttachStderr"`
	Tty          bool     `json:"Tty"`
	WorkingDir   string   `json:"WorkingDir,omitempty"`
	Env          []string `json:"Env,omitempty"`
	Cmd          []string `json:"Cmd"`
}
