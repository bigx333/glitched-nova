package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
)

const (
	dockerAPIVersion   = "v1.47"
	defaultDockerImage = "ubuntu:24.04"
)

// DockerAdapter implements Adapter and FileUploader against Docker Engine API v1.47
// over a local Unix socket (Docker Desktop, OrbStack, Colima, Podman) or DOCKER_HOST
// using pure Go stdlib net/http with zero external SDK dependencies.
type DockerAdapter struct {
	SocketPath string
	HTTPClient *http.Client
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
	for k, v := range params.Env {
		if isValidEnvKey(k) {
			envList = append(envList, k+"="+v)
		}
	}

	hostCfg := dockerHostConfig{
		PortBindings: map[string][]dockerPortBinding{
			portKey: {{HostIP: "127.0.0.1", HostPort: "0"}},
		},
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
		WorkingDir:   "/workspace",
		Env:          envList,
		Labels:       labels,
		ExposedPorts: map[string]struct{}{portKey: {}},
		HostConfig:   hostCfg,
	}

	createURL := baseURL + "/" + dockerAPIVersion + "/containers/create"
	if name := sanitizeDockerContainerName(params.Name); name != "" {
		createURL += "?name=" + url.QueryEscape(name)
	}

	var createResp struct {
		ID       string   `json:"Id"`
		Warnings []string `json:"Warnings"`
	}
	if _, _, err := doJSONRequest(ctx, client, a.ID(), http.MethodPost, createURL, nil, reqBody, &createResp); err != nil {
		return protocol.SandboxInstance{}, err
	}
	if strings.TrimSpace(createResp.ID) == "" {
		return protocol.SandboxInstance{}, errors.New("docker create container returned empty ID")
	}

	// Start the newly created container immediately so it has an active loopback port binding.
	startURL := fmt.Sprintf("%s/%s/containers/%s/start", baseURL, dockerAPIVersion, url.PathEscape(createResp.ID))
	status, raw, err := doJSONRequest(ctx, client, a.ID(), http.MethodPost, startURL, nil, nil, nil)
	if err != nil && status != http.StatusNotModified {
		_ = raw
		return protocol.SandboxInstance{}, err
	}

	return a.Get(ctx, creds, createResp.ID)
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
	inst := protocol.SandboxInstance{
		ID:         info.ID,
		ProviderID: protocol.SandboxProviderDocker,
		Name:       name,
		State:      normalizeDockerState(info.State.Status),
		Size:       info.Config.Labels["nova.size"],
		Image:      info.Config.Image,
		Platform:   "linux",
		Arch:       info.Platform,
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

	stopURL := fmt.Sprintf("%s/%s/containers/%s/stop?t=5", baseURL, dockerAPIVersion, url.PathEscape(id))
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
	startResp, err := client.Do(startReq)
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
	case "created", "restarting":
		return StateStarting
	case "running":
		return StateRunning
	case "removing":
		return StateStopping
	case "paused", "exited", "dead":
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
	PortBindings map[string][]dockerPortBinding `json:"PortBindings,omitempty"`
	Memory       int64                          `json:"Memory,omitempty"`
	NanoCPUs     int64                          `json:"NanoCpus,omitempty"`
}

type dockerCreateRequest struct {
	Image        string              `json:"Image"`
	Cmd          []string            `json:"Cmd,omitempty"`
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
