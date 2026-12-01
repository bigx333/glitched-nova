package sandbox

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/protocol"
)

const (
	// DefaultE2BBaseURL is the E2B control-plane API base URL.
	DefaultE2BBaseURL = "https://api.e2b.app"
	// DefaultE2BEnvdBaseURL is the E2B envd Connect-RPC gateway base URL.
	DefaultE2BEnvdBaseURL = "https://sandbox.e2b.app"
	// DefaultE2BDomain is the default E2B exposed-port domain suffix.
	DefaultE2BDomain = "e2b.app"
	// DefaultE2BTemplate is the default E2B sandbox template ID.
	DefaultE2BTemplate = "base"
)

type e2bSandboxSession struct {
	EnvdAccessToken    string
	TrafficAccessToken string
	Domain             string
}

// E2BAdapter implements Adapter against E2B's REST v2 control plane
// (https://api.e2b.app, X-API-Key: <key>) and envd Connect-RPC command execution.
type E2BAdapter struct {
	BaseURL     string
	EnvdBaseURL string
	HTTPClient  *http.Client

	mu       sync.RWMutex
	sessions map[string]e2bSandboxSession
}

// NewE2BAdapter creates an E2BAdapter pointing at DefaultE2BBaseURL.
func NewE2BAdapter() *E2BAdapter {
	return &E2BAdapter{
		BaseURL:     DefaultE2BBaseURL,
		EnvdBaseURL: DefaultE2BEnvdBaseURL,
	}
}

func (a *E2BAdapter) ID() protocol.SandboxProviderID {
	return protocol.SandboxProviderE2B
}

func (a *E2BAdapter) Info() protocol.SandboxProviderInfo {
	return protocol.SandboxProviderInfo{
		ID:          protocol.SandboxProviderE2B,
		Name:        "E2B",
		Description: "Firecracker microVM sandboxes with pause/connect memory snapshots, exposed HTTPS/WSS ports, and envd Connect-RPC execution.",
		DocsURL:     "https://e2b.dev/docs",
		Available:   true,
		Capabilities: protocol.SandboxCapabilities{
			RequiresAPIKey:     true,
			SupportsBaseURL:    true,
			SupportsStopResume: true,
			SupportsSnapshots:  false,
			SupportsFork:       false,
			SupportsSSH:        false,
			SupportsPortProxy:  true,
			SupportsDesktopURL: false,
			SupportsExecStream: true,
			Sizes: []protocol.SandboxSizeSpec{
				{ID: "default", Label: "Default (2 vCPU · 2 GB RAM)", VCPU: 2, MemoryMB: 2048, Default: true},
				{ID: "large", Label: "Large (4 vCPU · 4 GB RAM)", VCPU: 4, MemoryMB: 4096},
			},
		},
		CredentialFields: []protocol.SandboxCredentialField{
			{
				Key:         CredAPIKey,
				Label:       "API Key",
				Description: "E2B API key (e2b_..., sent via X-API-Key). Stored locally in 0600 config file.",
				EnvVar:      "E2B_API_KEY",
				Secret:      true,
				Required:    true,
				Placeholder: "e2b_...",
			},
			{
				Key:         CredBaseURL,
				Label:       "API Base URL",
				Description: "Optional self-hosted E2B control-plane base URL.",
				EnvVar:      "E2B_API_URL",
				Placeholder: DefaultE2BBaseURL,
			},
		},
	}
}

func (a *E2BAdapter) ValidateCredentials(ctx context.Context, creds map[string]string) (protocol.SandboxCredentialStatus, error) {
	now := time.Now().UTC()
	apiKey := strings.TrimSpace(creds[CredAPIKey])
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultE2BBaseURL)
	if apiKey == "" {
		return protocol.SandboxCredentialStatus{
			Configured: false,
			Source:     "none",
			BaseURL:    baseURL,
			Valid:      boolPtr(false),
			Error:      ErrMissingCredentials.Error(),
			CheckedAt:  timePtr(now),
		}, ErrMissingCredentials
	}

	_, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodGet, baseURL+"/v2/sandboxes", a.headers(creds), nil, nil)
	if err != nil {
		return protocol.SandboxCredentialStatus{
			Configured: true,
			MaskedHint: MaskSecret(apiKey),
			BaseURL:    baseURL,
			Valid:      boolPtr(false),
			Error:      err.Error(),
			CheckedAt:  timePtr(now),
		}, err
	}

	return protocol.SandboxCredentialStatus{
		Configured: true,
		MaskedHint: MaskSecret(apiKey),
		BaseURL:    baseURL,
		Valid:      boolPtr(true),
		CheckedAt:  timePtr(now),
	}, nil
}

func (a *E2BAdapter) Create(ctx context.Context, creds map[string]string, params protocol.SandboxCreateParams) (protocol.SandboxInstance, error) {
	if err := a.requireKey(creds); err != nil {
		return protocol.SandboxInstance{}, err
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultE2BBaseURL)

	templateID := firstNonEmpty(params.Image, params.SnapshotID, DefaultE2BTemplate)
	timeout := params.TTLSeconds
	if timeout <= 0 {
		timeout = 300
	}
	meta := mergeLabels(params.Labels, "nova.size", strings.TrimSpace(params.Size))
	if name := strings.TrimSpace(params.Name); name != "" {
		meta["nova.name"] = name
	}

	reqBody := e2bCreateRequest{
		TemplateID: templateID,
		Timeout:    timeout,
		Metadata:   meta,
		EnvVars:    cloneStringMap(params.Env),
	}

	var resp e2bSandbox
	if _, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodPost, baseURL+"/v2/sandboxes", a.headers(creds), reqBody, &resp); err != nil {
		return protocol.SandboxInstance{}, err
	}
	a.rememberSession(resp)
	return a.toInstance(resp), nil
}

func (a *E2BAdapter) List(ctx context.Context, creds map[string]string) ([]protocol.SandboxInstance, error) {
	if err := a.requireKey(creds); err != nil {
		return nil, err
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultE2BBaseURL)

	var list []e2bSandbox
	if _, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodGet, baseURL+"/v2/sandboxes", a.headers(creds), nil, &list); err != nil {
		return nil, err
	}
	out := make([]protocol.SandboxInstance, 0, len(list))
	for _, sb := range list {
		a.rememberSession(sb)
		out = append(out, a.toInstance(sb))
	}
	return out, nil
}

func (a *E2BAdapter) Get(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	if err := a.requireKey(creds); err != nil {
		return protocol.SandboxInstance{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return protocol.SandboxInstance{}, errors.New("sandbox ID is required")
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultE2BBaseURL)

	var direct e2bSandbox
	status, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodGet, baseURL+"/v2/sandboxes/"+url.PathEscape(id), a.headers(creds), nil, &direct)
	if err == nil && direct.SandboxID != "" {
		a.rememberSession(direct)
		return a.toInstance(direct), nil
	}
	if status == http.StatusNotFound || status == http.StatusMethodNotAllowed {
		list, lerr := a.List(ctx, creds)
		if lerr != nil {
			return protocol.SandboxInstance{}, lerr
		}
		for _, sb := range list {
			if sb.ID == id {
				return sb, nil
			}
		}
		return protocol.SandboxInstance{}, fmt.Errorf("%w: %s", ErrSandboxNotFound, id)
	}
	return protocol.SandboxInstance{}, err
}

func (a *E2BAdapter) Start(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	if err := a.requireKey(creds); err != nil {
		return protocol.SandboxInstance{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return protocol.SandboxInstance{}, errors.New("sandbox ID is required")
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultE2BBaseURL)

	var resp e2bSandbox
	if _, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodPost, baseURL+"/v2/sandboxes/"+url.PathEscape(id)+"/connect", a.headers(creds), map[string]int{"timeout": 300}, &resp); err != nil {
		return protocol.SandboxInstance{}, err
	}
	if resp.SandboxID == "" {
		resp.SandboxID = id
	}
	if resp.State == "" {
		resp.State = "running"
	}
	a.rememberSession(resp)
	return a.toInstance(resp), nil
}

func (a *E2BAdapter) Stop(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	if err := a.requireKey(creds); err != nil {
		return protocol.SandboxInstance{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return protocol.SandboxInstance{}, errors.New("sandbox ID is required")
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultE2BBaseURL)

	_, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodPost, baseURL+"/sandboxes/"+url.PathEscape(id)+"/pause", a.headers(creds), map[string]any{"memory": true}, nil)
	if err != nil {
		return protocol.SandboxInstance{}, err
	}
	return protocol.SandboxInstance{
		ID:         id,
		ProviderID: a.ID(),
		State:      StateStopped,
		Platform:   "linux",
		Arch:       "amd64",
		UpdatedAt:  time.Now().UTC(),
	}, nil
}

func (a *E2BAdapter) Delete(ctx context.Context, creds map[string]string, id string) error {
	if err := a.requireKey(creds); err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("sandbox ID is required")
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultE2BBaseURL)

	_, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodDelete, baseURL+"/sandboxes/"+url.PathEscape(id), a.headers(creds), nil, nil)
	if err == nil {
		a.forgetSession(id)
	}
	return err
}

// Exec runs a command inside the E2B sandbox via Connect-RPC (`application/connect+json`)
// against envd's `/process.Process/Start` endpoint using standard 5-byte Connect framing.
func (a *E2BAdapter) Exec(ctx context.Context, creds map[string]string, id string, params protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
	if err := a.requireKey(creds); err != nil {
		return protocol.SandboxExecResult{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return protocol.SandboxExecResult{}, errors.New("sandbox ID is required")
	}

	var procCmd string
	var procArgs []string
	if len(params.Argv) > 0 && strings.TrimSpace(params.Command) == "" {
		procCmd = params.Argv[0]
		procArgs = params.Argv[1:]
	} else if c := strings.TrimSpace(params.Command); c != "" {
		procCmd = "/bin/sh"
		procArgs = []string{"-lc", c}
	} else {
		return protocol.SandboxExecResult{}, errors.New("exec command is required")
	}

	envdBase := firstNonEmpty(creds[CredEnvdURL], a.EnvdBaseURL, DefaultE2BEnvdBaseURL)
	envdURL := strings.TrimRight(envdBase, "/") + "/process.Process/Start"

	payloadObj := e2bEnvdStartRequest{
		Process: e2bEnvdProcessConfig{
			Cmd:  procCmd,
			Args: procArgs,
			Cwd:  strings.TrimSpace(params.Cwd),
			Envs: cloneStringMap(params.Env),
		},
	}
	jsonPayload, err := json.Marshal(payloadObj)
	if err != nil {
		return protocol.SandboxExecResult{}, fmt.Errorf("marshal e2b envd request: %w", err)
	}
	framedReq := encodeConnectFrame(0x00, jsonPayload)

	execCtx := ctx
	var cancel context.CancelFunc
	if params.TimeoutSeconds > 0 {
		execCtx, cancel = context.WithTimeout(ctx, time.Duration(params.TimeoutSeconds)*time.Second)
		defer cancel()
	}

	req, err := http.NewRequestWithContext(execCtx, http.MethodPost, envdURL, bytes.NewReader(framedReq))
	if err != nil {
		return protocol.SandboxExecResult{}, err
	}
	req.Header.Set("Content-Type", "application/connect+json")
	req.Header.Set("Connect-Protocol-Version", "1")
	req.Header.Set("E2b-Sandbox-Id", id)
	if sess := a.getSession(id); sess.EnvdAccessToken != "" {
		req.Header.Set("X-Access-Token", sess.EnvdAccessToken)
	}

	resp, err := pickHTTPClient(a.HTTPClient).Do(req)
	if err != nil {
		if errors.Is(execCtx.Err(), context.DeadlineExceeded) {
			return protocol.SandboxExecResult{ExitCode: 124, TimedOut: true}, nil
		}
		return protocol.SandboxExecResult{}, fmt.Errorf("e2b envd exec: %w", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return protocol.SandboxExecResult{}, fmt.Errorf("read e2b envd response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return protocol.SandboxExecResult{}, parseAPIError(a.ID(), resp.StatusCode, raw)
	}

	return decodeE2BConnectFrames(raw)
}

// Endpoint returns E2B's exposed port URL (`https://<port>-<id>.e2b.app`) and WSS URL,
// including `e2b-traffic-access-token` header when traffic auth is enabled on the sandbox.
func (a *E2BAdapter) Endpoint(_ context.Context, creds map[string]string, id string, port int) (EndpointInfo, error) {
	if err := a.requireKey(creds); err != nil {
		return EndpointInfo{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return EndpointInfo{}, errors.New("sandbox ID is required")
	}
	if port <= 0 {
		port = DefaultNovadPort
	}

	sess := a.getSession(id)
	domain := strings.TrimSpace(sess.Domain)
	if domain == "" {
		domain = DefaultE2BDomain
	}
	httpURL := fmt.Sprintf("https://%d-%s.%s", port, id, domain)
	ep := EndpointInfo{
		Transport:   EndpointHTTPSProxy,
		HTTPURL:     httpURL,
		WSURL:       fmt.Sprintf("wss://%d-%s.%s/ws", port, id, domain),
		TLSRequired: true,
	}
	if sess.TrafficAccessToken != "" {
		ep.Headers = map[string]string{
			"e2b-traffic-access-token": sess.TrafficAccessToken,
		}
	}
	return ep, nil
}

func (a *E2BAdapter) requireKey(creds map[string]string) error {
	if strings.TrimSpace(creds[CredAPIKey]) == "" {
		return ErrMissingCredentials
	}
	return nil
}

func (a *E2BAdapter) headers(creds map[string]string) map[string]string {
	return map[string]string{
		"X-API-Key": strings.TrimSpace(creds[CredAPIKey]),
	}
}

func (a *E2BAdapter) rememberSession(sb e2bSandbox) {
	if sb.SandboxID == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sessions == nil {
		a.sessions = make(map[string]e2bSandboxSession)
	}
	cur := a.sessions[sb.SandboxID]
	if sb.EnvdAccessToken != "" {
		cur.EnvdAccessToken = sb.EnvdAccessToken
	}
	if sb.TrafficAccessToken != "" {
		cur.TrafficAccessToken = sb.TrafficAccessToken
	}
	if sb.Domain != "" {
		cur.Domain = sb.Domain
	}
	a.sessions[sb.SandboxID] = cur
}

func (a *E2BAdapter) getSession(id string) e2bSandboxSession {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.sessions == nil {
		return e2bSandboxSession{}
	}
	return a.sessions[id]
}

func (a *E2BAdapter) forgetSession(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.sessions, id)
}

func (a *E2BAdapter) toInstance(sb e2bSandbox) protocol.SandboxInstance {
	name := strings.TrimSpace(sb.Metadata["nova.name"])
	if name == "" {
		name = strings.TrimSpace(sb.Alias)
	}
	if name == "" {
		name = sb.SandboxID
	}
	meta := map[string]string{}
	if sb.Domain != "" {
		meta["domain"] = sb.Domain
	}
	if sb.ClientID != "" {
		meta["clientId"] = sb.ClientID
	}
	if len(meta) == 0 {
		meta = nil
	}
	return protocol.SandboxInstance{
		ID:           sb.SandboxID,
		ProviderID:   protocol.SandboxProviderE2B,
		Name:         name,
		State:        normalizeE2BState(sb.State),
		Size:         sb.Metadata["nova.size"],
		Image:        sb.TemplateID,
		Platform:     "linux",
		Arch:         "amd64",
		WorkDir:      "/home/user",
		Labels:       cloneStringMap(sb.Metadata),
		ProviderMeta: meta,
		CreatedAt:    parseTimeRFC3339(sb.StartedAt),
		UpdatedAt:    time.Now().UTC(),
	}
}

func normalizeE2BState(state string) string {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "starting", "creating":
		return StateStarting
	case "running", "":
		return StateRunning
	case "pausing", "stopping":
		return StateStopping
	case "paused", "stopped":
		return StateStopped
	case "error", "failed":
		return StateError
	default:
		return strings.ToLower(strings.TrimSpace(state))
	}
}

// encodeConnectFrame wraps payload in Connect-RPC's 5-byte envelope
// (1-byte flags + 4-byte big-endian length + payload).
func encodeConnectFrame(flags byte, payload []byte) []byte {
	frame := make([]byte, 5+len(payload))
	frame[0] = flags
	binary.BigEndian.PutUint32(frame[1:5], uint32(len(payload)))
	copy(frame[5:], payload)
	return frame
}

func decodeE2BConnectFrames(raw []byte) (protocol.SandboxExecResult, error) {
	var stdoutBuf, stderrBuf bytes.Buffer
	var exitCode int
	var cmdID string

	pos := 0
	for pos+5 <= len(raw) {
		flags := raw[pos]
		frameLen := int(binary.BigEndian.Uint32(raw[pos+1 : pos+5]))
		pos += 5
		if frameLen < 0 || pos+frameLen > len(raw) {
			return protocol.SandboxExecResult{}, errors.New("truncated e2b Connect-RPC response frame")
		}
		payload := raw[pos : pos+frameLen]
		pos += frameLen

		// Flag bit 0x02 marks Connect-RPC EndStreamResponse trailer JSON.
		if flags&0x02 != 0 {
			var endFrame struct {
				Error *struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"error,omitempty"`
			}
			if json.Unmarshal(payload, &endFrame) == nil && endFrame.Error != nil && endFrame.Error.Message != "" {
				return protocol.SandboxExecResult{}, &APIError{
					Provider:   protocol.SandboxProviderE2B,
					StatusCode: http.StatusInternalServerError,
					Code:       endFrame.Error.Code,
					Message:    endFrame.Error.Message,
				}
			}
			continue
		}

		var msg e2bEnvdStartEvent
		if err := json.Unmarshal(payload, &msg); err != nil {
			continue
		}
		if msg.Event.Start != nil && msg.Event.Start.PID > 0 {
			cmdID = fmt.Sprintf("%d", msg.Event.Start.PID)
		}
		if msg.Event.Data != nil {
			if msg.Event.Data.Stdout != "" {
				if dec, derr := base64.StdEncoding.DecodeString(msg.Event.Data.Stdout); derr == nil {
					stdoutBuf.Write(dec)
				} else {
					stdoutBuf.WriteString(msg.Event.Data.Stdout)
				}
			}
			if msg.Event.Data.Stderr != "" {
				if dec, derr := base64.StdEncoding.DecodeString(msg.Event.Data.Stderr); derr == nil {
					stderrBuf.Write(dec)
				} else {
					stderrBuf.WriteString(msg.Event.Data.Stderr)
				}
			}
		}
		if msg.Event.End != nil {
			exitCode = msg.Event.End.ExitCode
			if msg.Event.End.Error != "" && stderrBuf.Len() == 0 {
				stderrBuf.WriteString(msg.Event.End.Error)
			}
		}
	}

	return protocol.SandboxExecResult{
		ExitCode:  exitCode,
		Stdout:    stdoutBuf.String(),
		Stderr:    stderrBuf.String(),
		CommandID: cmdID,
	}, nil
}

// --- E2B REST v2 & envd Connect-RPC wire types ---

type e2bCreateRequest struct {
	TemplateID string            `json:"templateID"`
	Timeout    int               `json:"timeout,omitempty"`
	Metadata   map[string]string `json:"metadata,omitempty"`
	EnvVars    map[string]string `json:"envVars,omitempty"`
}

type e2bSandbox struct {
	SandboxID          string            `json:"sandboxID"`
	TemplateID         string            `json:"templateID"`
	Alias              string            `json:"alias,omitempty"`
	ClientID           string            `json:"clientID,omitempty"`
	State              string            `json:"state,omitempty"`
	Domain             string            `json:"domain,omitempty"`
	EnvdAccessToken    string            `json:"envdAccessToken,omitempty"`
	TrafficAccessToken string            `json:"trafficAccessToken,omitempty"`
	Metadata           map[string]string `json:"metadata,omitempty"`
	StartedAt          string            `json:"startedAt,omitempty"`
	EndAt              string            `json:"endAt,omitempty"`
}

type e2bEnvdProcessConfig struct {
	Cmd  string            `json:"cmd"`
	Args []string          `json:"args,omitempty"`
	Cwd  string            `json:"cwd,omitempty"`
	Envs map[string]string `json:"envs,omitempty"`
}

type e2bEnvdStartRequest struct {
	Process e2bEnvdProcessConfig `json:"process"`
}

type e2bEnvdStartEvent struct {
	Event struct {
		Start *struct {
			PID int `json:"pid"`
		} `json:"start,omitempty"`
		Data *struct {
			Stdout string `json:"stdout,omitempty"`
			Stderr string `json:"stderr,omitempty"`
		} `json:"data,omitempty"`
		End *struct {
			ExitCode int    `json:"exitCode"`
			Error    string `json:"error,omitempty"`
		} `json:"end,omitempty"`
	} `json:"event"`
}
