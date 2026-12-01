package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
)

const (
	// DefaultDaytonaBaseURL is the Daytona cloud control-plane API base URL.
	DefaultDaytonaBaseURL = "https://app.daytona.io/api"
	// DefaultDaytonaToolboxURL is the default Daytona Toolbox proxy base URL.
	DefaultDaytonaToolboxURL = "https://proxy.app.daytona.io/toolbox"
)

// DaytonaAdapter implements Adapter against Daytona's REST control plane and
// Toolbox execution proxy (https://app.daytona.io/api, Bearer <api_key>).
type DaytonaAdapter struct {
	BaseURL        string
	ToolboxBaseURL string
	HTTPClient     *http.Client
}

// NewDaytonaAdapter creates a DaytonaAdapter pointing at DefaultDaytonaBaseURL.
func NewDaytonaAdapter() *DaytonaAdapter {
	return &DaytonaAdapter{
		BaseURL:        DefaultDaytonaBaseURL,
		ToolboxBaseURL: DefaultDaytonaToolboxURL,
	}
}

func (a *DaytonaAdapter) ID() protocol.SandboxProviderID {
	return protocol.SandboxProviderDaytona
}

func (a *DaytonaAdapter) Info() protocol.SandboxProviderInfo {
	return protocol.SandboxProviderInfo{
		ID:          protocol.SandboxProviderDaytona,
		Name:        "Daytona",
		Description: "Cloud development sandboxes with REST lifecycle, Toolbox command execution, and token-gated preview URLs.",
		DocsURL:     "https://www.daytona.io/docs/",
		Available:   true,
		Capabilities: protocol.SandboxCapabilities{
			RequiresAPIKey:     true,
			SupportsBaseURL:    true,
			SupportsStopResume: true,
			SupportsSnapshots:  false,
			SupportsFork:       false,
			SupportsSSH:        true,
			SupportsPortProxy:  true,
			SupportsDesktopURL: false,
			SupportsExecStream: false,
			Sizes: []protocol.SandboxSizeSpec{
				{ID: "small", Label: "Small (1 vCPU · 2 GB RAM · 5 GB disk)", VCPU: 1, MemoryMB: 2048, DiskGB: 5},
				{ID: "default", Label: "Default (2 vCPU · 4 GB RAM · 10 GB disk)", VCPU: 2, MemoryMB: 4096, DiskGB: 10, Default: true},
				{ID: "large", Label: "Large (4 vCPU · 8 GB RAM · 20 GB disk)", VCPU: 4, MemoryMB: 8192, DiskGB: 20},
			},
		},
		CredentialFields: []protocol.SandboxCredentialField{
			{
				Key:         CredAPIKey,
				Label:       "API Key",
				Description: "Daytona API key (Bearer token). Stored locally in 0600 config file.",
				EnvVar:      "DAYTONA_API_KEY",
				Secret:      true,
				Required:    true,
				Placeholder: "dtn_...",
			},
			{
				Key:         CredBaseURL,
				Label:       "API Base URL",
				Description: "Optional self-hosted Daytona API base URL.",
				EnvVar:      "DAYTONA_API_URL",
				Placeholder: DefaultDaytonaBaseURL,
			},
		},
	}
}

func (a *DaytonaAdapter) ValidateCredentials(ctx context.Context, creds map[string]string) (protocol.SandboxCredentialStatus, error) {
	now := time.Now().UTC()
	apiKey := strings.TrimSpace(creds[CredAPIKey])
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultDaytonaBaseURL)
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

	_, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodGet, baseURL+"/sandbox", a.headers(creds), nil, nil)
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

func (a *DaytonaAdapter) Create(ctx context.Context, creds map[string]string, params protocol.SandboxCreateParams) (protocol.SandboxInstance, error) {
	if err := a.requireKey(creds); err != nil {
		return protocol.SandboxInstance{}, err
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultDaytonaBaseURL)

	reqBody := daytonaCreateRequest{
		Name:     strings.TrimSpace(params.Name),
		Snapshot: strings.TrimSpace(params.SnapshotID),
		Image:    strings.TrimSpace(params.Image),
		Labels:   mergeLabels(params.Labels, "nova.size", strings.TrimSpace(params.Size)),
		Env:      cloneStringMap(params.Env),
	}
	switch strings.ToLower(strings.TrimSpace(params.Size)) {
	case "small":
		reqBody.CPU = 1
		reqBody.Memory = 2
		reqBody.Disk = 5
	case "large":
		reqBody.CPU = 4
		reqBody.Memory = 8
		reqBody.Disk = 20
	case "default":
		reqBody.CPU = 2
		reqBody.Memory = 4
		reqBody.Disk = 10
	}
	if params.TTLSeconds > 0 {
		mins := params.TTLSeconds / 60
		if mins < 1 {
			mins = 1
		}
		reqBody.AutoStopInterval = mins
	}

	var resp daytonaSandbox
	if _, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodPost, baseURL+"/sandbox", a.headers(creds), reqBody, &resp); err != nil {
		return protocol.SandboxInstance{}, err
	}
	return a.toInstance(resp), nil
}

func (a *DaytonaAdapter) List(ctx context.Context, creds map[string]string) ([]protocol.SandboxInstance, error) {
	if err := a.requireKey(creds); err != nil {
		return nil, err
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultDaytonaBaseURL)

	_, raw, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodGet, baseURL+"/sandbox", a.headers(creds), nil, nil)
	if err != nil {
		return nil, err
	}

	var list []daytonaSandbox
	if err := json.Unmarshal(raw, &list); err != nil {
		var wrapped struct {
			Items     []daytonaSandbox `json:"items"`
			Sandboxes []daytonaSandbox `json:"sandboxes"`
		}
		if werr := json.Unmarshal(raw, &wrapped); werr != nil {
			return nil, fmt.Errorf("decode daytona sandbox list: %w", err)
		}
		if len(wrapped.Items) > 0 {
			list = wrapped.Items
		} else {
			list = wrapped.Sandboxes
		}
	}

	out := make([]protocol.SandboxInstance, 0, len(list))
	for _, sb := range list {
		out = append(out, a.toInstance(sb))
	}
	return out, nil
}

func (a *DaytonaAdapter) Get(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	if err := a.requireKey(creds); err != nil {
		return protocol.SandboxInstance{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return protocol.SandboxInstance{}, errors.New("sandbox ID is required")
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultDaytonaBaseURL)

	var resp daytonaSandbox
	if _, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodGet, baseURL+"/sandbox/"+url.PathEscape(id), a.headers(creds), nil, &resp); err != nil {
		return protocol.SandboxInstance{}, err
	}
	return a.toInstance(resp), nil
}

func (a *DaytonaAdapter) Start(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	if err := a.requireKey(creds); err != nil {
		return protocol.SandboxInstance{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return protocol.SandboxInstance{}, errors.New("sandbox ID is required")
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultDaytonaBaseURL)

	var resp daytonaSandbox
	if _, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodPost, baseURL+"/sandbox/"+url.PathEscape(id)+"/start", a.headers(creds), nil, &resp); err != nil {
		return protocol.SandboxInstance{}, err
	}
	if resp.ID != "" {
		return a.toInstance(resp), nil
	}
	return a.Get(ctx, creds, id)
}

func (a *DaytonaAdapter) Stop(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	if err := a.requireKey(creds); err != nil {
		return protocol.SandboxInstance{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return protocol.SandboxInstance{}, errors.New("sandbox ID is required")
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultDaytonaBaseURL)

	var resp daytonaSandbox
	if _, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodPost, baseURL+"/sandbox/"+url.PathEscape(id)+"/stop", a.headers(creds), nil, &resp); err != nil {
		return protocol.SandboxInstance{}, err
	}
	if resp.ID != "" {
		return a.toInstance(resp), nil
	}
	return protocol.SandboxInstance{
		ID:         id,
		ProviderID: a.ID(),
		State:      StateStopped,
		UpdatedAt:  time.Now().UTC(),
	}, nil
}

func (a *DaytonaAdapter) Delete(ctx context.Context, creds map[string]string, id string) error {
	if err := a.requireKey(creds); err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("sandbox ID is required")
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultDaytonaBaseURL)

	_, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodDelete, baseURL+"/sandbox/"+url.PathEscape(id), a.headers(creds), nil, nil)
	return err
}

func (a *DaytonaAdapter) Exec(ctx context.Context, creds map[string]string, id string, params protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
	if err := a.requireKey(creds); err != nil {
		return protocol.SandboxExecResult{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return protocol.SandboxExecResult{}, errors.New("sandbox ID is required")
	}
	cmdStr := commandStringFromExecParams(params)
	if cmdStr == "" {
		return protocol.SandboxExecResult{}, errors.New("exec command is required")
	}

	toolboxURL := a.resolveToolboxURL(ctx, creds, id)
	execURL := strings.TrimRight(toolboxURL, "/") + "/" + url.PathEscape(id) + "/process/execute"
	reqBody := daytonaExecRequest{
		Command: cmdStr,
		Cwd:     strings.TrimSpace(params.Cwd),
		Timeout: params.TimeoutSeconds,
	}

	var resp daytonaExecResponse
	if _, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodPost, execURL, a.headers(creds), reqBody, &resp); err != nil {
		return protocol.SandboxExecResult{}, err
	}
	stdout := resp.Stdout
	if stdout == "" && resp.Result != "" {
		stdout = resp.Result
	}
	return protocol.SandboxExecResult{
		ExitCode: resp.ExitCode,
		Stdout:   stdout,
		Stderr:   resp.Stderr,
	}, nil
}

// Endpoint returns Daytona's preview URL for port along with its X-Daytona-Preview-Token header.
func (a *DaytonaAdapter) Endpoint(ctx context.Context, creds map[string]string, id string, port int) (EndpointInfo, error) {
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
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultDaytonaBaseURL)

	previewURL := fmt.Sprintf("%s/sandbox/%s/ports/%d/preview-url", baseURL, url.PathEscape(id), port)
	var resp daytonaPreviewURLResponse
	if _, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodGet, previewURL, a.headers(creds), nil, &resp); err != nil {
		return EndpointInfo{}, err
	}
	rawURL := strings.TrimSpace(resp.URL)
	if rawURL == "" {
		return EndpointInfo{}, errors.New("daytona preview-url response missing url")
	}
	ep := EndpointInfo{
		Transport:   EndpointHTTPSProxy,
		HTTPURL:     rawURL,
		WSURL:       httpToWSURL(rawURL),
		TLSRequired: isHTTPSURL(rawURL),
	}
	if tok := strings.TrimSpace(resp.Token); tok != "" {
		ep.Headers = map[string]string{
			"X-Daytona-Preview-Token": tok,
		}
	}
	return ep, nil
}

func (a *DaytonaAdapter) resolveToolboxURL(ctx context.Context, creds map[string]string, id string) string {
	if v := strings.TrimSpace(creds[CredToolboxURL]); v != "" {
		return strings.TrimRight(v, "/")
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultDaytonaBaseURL)
	var resp struct {
		URL string `json:"url"`
	}
	if _, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodGet, baseURL+"/sandbox/"+url.PathEscape(id)+"/toolbox-proxy-url", a.headers(creds), nil, &resp); err == nil && strings.TrimSpace(resp.URL) != "" {
		return strings.TrimRight(resp.URL, "/")
	}
	if strings.TrimSpace(a.ToolboxBaseURL) != "" {
		return strings.TrimRight(a.ToolboxBaseURL, "/")
	}
	return DefaultDaytonaToolboxURL
}

func (a *DaytonaAdapter) requireKey(creds map[string]string) error {
	if strings.TrimSpace(creds[CredAPIKey]) == "" {
		return ErrMissingCredentials
	}
	return nil
}

func (a *DaytonaAdapter) headers(creds map[string]string) map[string]string {
	return map[string]string{
		"Authorization": "Bearer " + strings.TrimSpace(creds[CredAPIKey]),
	}
}

func (a *DaytonaAdapter) toInstance(sb daytonaSandbox) protocol.SandboxInstance {
	name := strings.TrimSpace(sb.Name)
	if name == "" {
		name = sb.ID
	}
	return protocol.SandboxInstance{
		ID:         sb.ID,
		ProviderID: protocol.SandboxProviderDaytona,
		Name:       name,
		State:      normalizeDaytonaState(sb.State),
		Size:       sb.Labels["nova.size"],
		Image:      sb.Image,
		SnapshotID: sb.Snapshot,
		Platform:   "linux",
		Arch:       "amd64",
		WorkDir:    "/home/daytona",
		Labels:     cloneStringMap(sb.Labels),
		LastError:  sb.ErrorReason,
		CreatedAt:  parseTimeRFC3339(sb.CreatedAt),
		UpdatedAt:  parseTimeRFC3339(sb.UpdatedAt),
	}
}

func normalizeDaytonaState(state string) string {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "creating", "starting", "restoring", "pending_build", "building_snapshot":
		return StateStarting
	case "started", "running":
		return StateRunning
	case "stopping", "archiving", "destroying":
		return StateStopping
	case "stopped", "archived":
		return StateStopped
	case "destroyed":
		return StateDeleted
	case "error", "build_failed":
		return StateError
	default:
		if state == "" {
			return StateStarting
		}
		return strings.ToLower(strings.TrimSpace(state))
	}
}

// --- Daytona REST wire types ---

type daytonaCreateRequest struct {
	Name             string            `json:"name,omitempty"`
	Snapshot         string            `json:"snapshot,omitempty"`
	Image            string            `json:"image,omitempty"`
	Labels           map[string]string `json:"labels,omitempty"`
	Env              map[string]string `json:"env,omitempty"`
	CPU              int               `json:"cpu,omitempty"`
	Memory           int               `json:"memory,omitempty"`
	Disk             int               `json:"disk,omitempty"`
	AutoStopInterval int               `json:"autoStopInterval,omitempty"`
}

type daytonaSandbox struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	State       string            `json:"state"`
	Image       string            `json:"image"`
	Snapshot    string            `json:"snapshot"`
	Labels      map[string]string `json:"labels"`
	ErrorReason string            `json:"errorReason"`
	CreatedAt   string            `json:"createdAt"`
	UpdatedAt   string            `json:"updatedAt"`
}

type daytonaExecRequest struct {
	Command string `json:"command"`
	Cwd     string `json:"cwd,omitempty"`
	Timeout int    `json:"timeout,omitempty"`
}

type daytonaExecResponse struct {
	ExitCode int    `json:"exitCode"`
	Result   string `json:"result"`
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
}

type daytonaPreviewURLResponse struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}
