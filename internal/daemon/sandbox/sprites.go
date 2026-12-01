package sandbox

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
)

const (
	// DefaultSpritesBaseURL is Fly.io's Sprites REST v1 API base URL.
	DefaultSpritesBaseURL = "https://api.sprites.dev/v1"
)

// SpritesAdapter implements Adapter, Snapshotter, and FileUploader against
// Fly.io's Sprites REST v1 API (https://api.sprites.dev/v1, Bearer <token>).
type SpritesAdapter struct {
	BaseURL    string
	HTTPClient *http.Client
}

// NewSpritesAdapter creates a SpritesAdapter pointing at DefaultSpritesBaseURL.
func NewSpritesAdapter() *SpritesAdapter {
	return &SpritesAdapter{BaseURL: DefaultSpritesBaseURL}
}

func (a *SpritesAdapter) ID() protocol.SandboxProviderID {
	return protocol.SandboxProviderSprites
}

func (a *SpritesAdapter) Info() protocol.SandboxProviderInfo {
	return protocol.SandboxProviderInfo{
		ID:          protocol.SandboxProviderSprites,
		Name:        "Fly.io Sprites",
		Description: "Persistent stateful ext4 microVMs on Fly.io with auto-hibernation, checkpoints, managed services, and *.sprites.app WSS routing.",
		DocsURL:     "https://docs.sprites.dev/",
		Available:   true,
		Capabilities: protocol.SandboxCapabilities{
			RequiresAPIKey:     true,
			SupportsBaseURL:    true,
			SupportsStopResume: true,
			SupportsSnapshots:  true,
			SupportsFork:       false,
			SupportsSSH:        false,
			SupportsPortProxy:  true,
			SupportsDesktopURL: false,
			SupportsExecStream: true,
			Sizes: []protocol.SandboxSizeSpec{
				{ID: "default", Label: "Default Sprite (Persistent ext4 microVM)", VCPU: 2, MemoryMB: 4096, Default: true},
			},
		},
		CredentialFields: []protocol.SandboxCredentialField{
			{
				Key:         CredAPIKey,
				Label:       "Sprites Token",
				Description: "Fly.io Sprites bearer token. Stored locally in 0600 config file.",
				EnvVar:      "SPRITES_TOKEN",
				Secret:      true,
				Required:    true,
				Placeholder: "spr_...",
			},
			{
				Key:         CredBaseURL,
				Label:       "API Base URL",
				Description: "Optional Sprites API base URL override.",
				EnvVar:      "SPRITES_API_URL",
				Placeholder: DefaultSpritesBaseURL,
			},
		},
	}
}

func (a *SpritesAdapter) ValidateCredentials(ctx context.Context, creds map[string]string) (protocol.SandboxCredentialStatus, error) {
	now := time.Now().UTC()
	tok := strings.TrimSpace(creds[CredAPIKey])
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultSpritesBaseURL)
	if tok == "" {
		return protocol.SandboxCredentialStatus{
			Configured: false,
			Source:     "none",
			BaseURL:    baseURL,
			Valid:      boolPtr(false),
			Error:      ErrMissingCredentials.Error(),
			CheckedAt:  timePtr(now),
		}, ErrMissingCredentials
	}

	_, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodGet, baseURL+"/sprites", a.headers(creds), nil, nil)
	if err != nil {
		return protocol.SandboxCredentialStatus{
			Configured: true,
			MaskedHint: MaskSecret(tok),
			BaseURL:    baseURL,
			Valid:      boolPtr(false),
			Error:      err.Error(),
			CheckedAt:  timePtr(now),
		}, err
	}

	return protocol.SandboxCredentialStatus{
		Configured: true,
		MaskedHint: MaskSecret(tok),
		BaseURL:    baseURL,
		Valid:      boolPtr(true),
		CheckedAt:  timePtr(now),
	}, nil
}

func (a *SpritesAdapter) Create(ctx context.Context, creds map[string]string, params protocol.SandboxCreateParams) (protocol.SandboxInstance, error) {
	if err := a.requireKey(creds); err != nil {
		return protocol.SandboxInstance{}, err
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultSpritesBaseURL)

	name := sanitizeSpriteName(params.Name)
	if name == "" {
		name = generateSpriteName()
	}

	reqBody := map[string]any{
		"name": name,
	}
	var resp spriteObject
	if _, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodPut, baseURL+"/sprites/"+url.PathEscape(name), a.headers(creds), reqBody, &resp); err != nil {
		return protocol.SandboxInstance{}, err
	}
	if resp.Name == "" {
		resp.Name = name
	}
	return a.toInstance(resp), nil
}

func (a *SpritesAdapter) List(ctx context.Context, creds map[string]string) ([]protocol.SandboxInstance, error) {
	if err := a.requireKey(creds); err != nil {
		return nil, err
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultSpritesBaseURL)

	_, raw, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodGet, baseURL+"/sprites", a.headers(creds), nil, nil)
	if err != nil {
		return nil, err
	}

	var sprites []spriteObject
	var wrapped struct {
		Sprites []spriteObject `json:"sprites"`
	}
	if err := json.Unmarshal(raw, &wrapped); err == nil && wrapped.Sprites != nil {
		sprites = wrapped.Sprites
	} else if aerr := json.Unmarshal(raw, &sprites); aerr != nil {
		return nil, fmt.Errorf("decode sprites list: %w", aerr)
	}

	out := make([]protocol.SandboxInstance, 0, len(sprites))
	for _, s := range sprites {
		out = append(out, a.toInstance(s))
	}
	return out, nil
}

func (a *SpritesAdapter) Get(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	if err := a.requireKey(creds); err != nil {
		return protocol.SandboxInstance{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return protocol.SandboxInstance{}, errors.New("sprite name is required")
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultSpritesBaseURL)

	var resp spriteObject
	if _, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodGet, baseURL+"/sprites/"+url.PathEscape(id), a.headers(creds), nil, &resp); err != nil {
		return protocol.SandboxInstance{}, err
	}
	if resp.Name == "" {
		resp.Name = id
	}
	return a.toInstance(resp), nil
}

func (a *SpritesAdapter) Start(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	if err := a.requireKey(creds); err != nil {
		return protocol.SandboxInstance{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return protocol.SandboxInstance{}, errors.New("sprite name is required")
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultSpritesBaseURL)

	// Start the managed novad service (auto-wakes the Sprite). Ignore 404 if service not registered yet.
	status, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodPost, baseURL+"/sprites/"+url.PathEscape(id)+"/services/novad/start", a.headers(creds), nil, nil)
	if err != nil && status != http.StatusNotFound {
		return protocol.SandboxInstance{}, err
	}
	inst, err := a.Get(ctx, creds, id)
	if err != nil {
		return protocol.SandboxInstance{}, err
	}
	inst.State = StateRunning
	return inst, nil
}

func (a *SpritesAdapter) Stop(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	if err := a.requireKey(creds); err != nil {
		return protocol.SandboxInstance{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return protocol.SandboxInstance{}, errors.New("sprite name is required")
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultSpritesBaseURL)

	// Stop the managed novad service so the Sprite can hibernate cleanly.
	status, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodPost, baseURL+"/sprites/"+url.PathEscape(id)+"/services/novad/stop", a.headers(creds), nil, nil)
	if err != nil && status != http.StatusNotFound {
		return protocol.SandboxInstance{}, err
	}
	return protocol.SandboxInstance{
		ID:         id,
		ProviderID: a.ID(),
		Name:       id,
		State:      StateStopped,
		Platform:   "linux",
		Arch:       "amd64",
		UpdatedAt:  time.Now().UTC(),
	}, nil
}

func (a *SpritesAdapter) Delete(ctx context.Context, creds map[string]string, id string) error {
	if err := a.requireKey(creds); err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("sprite name is required")
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultSpritesBaseURL)

	_, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodDelete, baseURL+"/sprites/"+url.PathEscape(id), a.headers(creds), nil, nil)
	return err
}

func (a *SpritesAdapter) Exec(ctx context.Context, creds map[string]string, id string, params protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
	if err := a.requireKey(creds); err != nil {
		return protocol.SandboxExecResult{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return protocol.SandboxExecResult{}, errors.New("sprite name is required")
	}

	var cmd []string
	if len(params.Argv) > 0 && strings.TrimSpace(params.Command) == "" {
		cmd = params.Argv
	} else if c := strings.TrimSpace(params.Command); c != "" {
		cmd = []string{"/bin/sh", "-lc", c}
	} else {
		return protocol.SandboxExecResult{}, errors.New("exec command is required")
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultSpritesBaseURL)

	reqBody := spriteExecRequest{
		Cmd:      cmd,
		Dir:      strings.TrimSpace(params.Cwd),
		Env:      cloneStringMap(params.Env),
		Detached: params.Detached,
	}
	var resp spriteExecResponse
	if _, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodPost, baseURL+"/sprites/"+url.PathEscape(id)+"/exec", a.headers(creds), reqBody, &resp); err != nil {
		return protocol.SandboxExecResult{}, err
	}
	return protocol.SandboxExecResult{
		ExitCode:  resp.ExitCode,
		Stdout:    resp.Stdout,
		Stderr:    resp.Stderr,
		CommandID: resp.ID,
	}, nil
}

// ConfigureNovadService registers a managed Sprites service (`PUT /sprites/{name}/services/novad`)
// so Fly Sprites automatically restarts novad whenever the Sprite wakes from hibernation.
func (a *SpritesAdapter) ConfigureNovadService(ctx context.Context, creds map[string]string, id string, port int) error {
	if err := a.requireKey(creds); err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("sprite name is required")
	}
	if port <= 0 {
		port = DefaultNovadPort
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultSpritesBaseURL)

	svcBody := spriteServiceRequest{
		Cmd:      "/bin/sh",
		Args:     []string{"-lc", fmt.Sprintf(`exec "${HOME}/.local/bin/novad" daemon --data-dir "${HOME}/.glitched-nova" --listen 0.0.0.0:%d --remote-token-file "${HOME}/.glitched-nova/remote-token"`, port)},
		HTTPPort: port,
	}
	_, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodPut, baseURL+"/sprites/"+url.PathEscape(id)+"/services/novad", a.headers(creds), svcBody, nil)
	return err
}

// Endpoint configures the managed novad service on port and returns the Sprite's
// *.sprites.app HTTPS/WSS endpoint. Because Fly's private Sprites edge uses the
// Authorization header for the Sprite token, novad auth is passed via X-Nova-Token.
func (a *SpritesAdapter) Endpoint(ctx context.Context, creds map[string]string, id string, port int) (EndpointInfo, error) {
	if err := a.requireKey(creds); err != nil {
		return EndpointInfo{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return EndpointInfo{}, errors.New("sprite name is required")
	}
	if port <= 0 {
		port = DefaultNovadPort
	}

	// Best-effort register managed novad HTTP service on the requested port.
	_ = a.ConfigureNovadService(ctx, creds, id, port)

	inst, err := a.Get(ctx, creds, id)
	if err != nil {
		return EndpointInfo{}, err
	}
	rawURL := strings.TrimSpace(inst.HTTPURL)
	if rawURL == "" {
		rawURL = fmt.Sprintf("https://%s.sprites.app", id)
	}
	rawURL = strings.TrimRight(rawURL, "/")

	return EndpointInfo{
		Transport:   EndpointHTTPSProxy,
		HTTPURL:     rawURL,
		WSURL:       httpToWSURL(rawURL),
		TokenHeader: "X-Nova-Token",
		Headers: map[string]string{
			"Authorization": "Bearer " + strings.TrimSpace(creds[CredAPIKey]),
		},
		TLSRequired: isHTTPSURL(rawURL),
	}, nil
}

// CreateSnapshot implements Snapshotter via POST /sprites/{name}/checkpoints.
func (a *SpritesAdapter) CreateSnapshot(ctx context.Context, creds map[string]string, sandboxID, name string) (protocol.SandboxSnapshot, error) {
	if err := a.requireKey(creds); err != nil {
		return protocol.SandboxSnapshot{}, err
	}
	sandboxID = strings.TrimSpace(sandboxID)
	if sandboxID == "" {
		return protocol.SandboxSnapshot{}, errors.New("sprite name is required")
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultSpritesBaseURL)

	var resp spriteCheckpoint
	if _, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodPost, baseURL+"/sprites/"+url.PathEscape(sandboxID)+"/checkpoints", a.headers(creds), map[string]string{"comment": strings.TrimSpace(name)}, &resp); err != nil {
		return protocol.SandboxSnapshot{}, err
	}
	snapName := strings.TrimSpace(resp.Comment)
	if snapName == "" {
		snapName = strings.TrimSpace(name)
	}
	if snapName == "" {
		snapName = resp.ID
	}
	return protocol.SandboxSnapshot{
		ID:         resp.ID,
		ProviderID: protocol.SandboxProviderSprites,
		SandboxID:  sandboxID,
		Name:       snapName,
		Status:     "ready",
		CreatedAt:  parseTimeRFC3339(resp.CreateTime),
	}, nil
}

// ListSnapshots implements Snapshotter by aggregating checkpoints across the user's Sprites.
func (a *SpritesAdapter) ListSnapshots(ctx context.Context, creds map[string]string) ([]protocol.SandboxSnapshot, error) {
	sprites, err := a.List(ctx, creds)
	if err != nil {
		return nil, err
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultSpritesBaseURL)
	var out []protocol.SandboxSnapshot
	for _, sp := range sprites {
		var list []spriteCheckpoint
		_, raw, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodGet, baseURL+"/sprites/"+url.PathEscape(sp.ID)+"/checkpoints", a.headers(creds), nil, nil)
		if err != nil {
			continue
		}
		var wrapped struct {
			Checkpoints []spriteCheckpoint `json:"checkpoints"`
		}
		if json.Unmarshal(raw, &wrapped) == nil && wrapped.Checkpoints != nil {
			list = wrapped.Checkpoints
		} else {
			_ = json.Unmarshal(raw, &list)
		}
		for _, cp := range list {
			name := strings.TrimSpace(cp.Comment)
			if name == "" {
				name = cp.ID
			}
			out = append(out, protocol.SandboxSnapshot{
				ID:         cp.ID,
				ProviderID: protocol.SandboxProviderSprites,
				SandboxID:  sp.ID,
				Name:       name,
				Status:     "ready",
				CreatedAt:  parseTimeRFC3339(cp.CreateTime),
			})
		}
	}
	return out, nil
}

// UploadFile implements FileUploader via PUT /sprites/{name}/fs/write?path=<remotePath>.
func (a *SpritesAdapter) UploadFile(ctx context.Context, creds map[string]string, id, remotePath string, data []byte) error {
	if err := a.requireKey(creds); err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	remotePath = strings.TrimSpace(remotePath)
	if id == "" || remotePath == "" {
		return errors.New("sprite name and remotePath are required")
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultSpritesBaseURL)

	writeURL := fmt.Sprintf("%s/sprites/%s/fs/write?path=%s", baseURL, url.PathEscape(id), url.QueryEscape(remotePath))
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, writeURL, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(creds[CredAPIKey]))
	req.Header.Set("Content-Type", "application/octet-stream")

	resp, err := pickHTTPClient(a.HTTPClient).Do(req)
	if err != nil {
		return fmt.Errorf("sprites upload file: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return parseAPIError(a.ID(), resp.StatusCode, raw)
	}
	return nil
}

func (a *SpritesAdapter) requireKey(creds map[string]string) error {
	if strings.TrimSpace(creds[CredAPIKey]) == "" {
		return ErrMissingCredentials
	}
	return nil
}

func (a *SpritesAdapter) headers(creds map[string]string) map[string]string {
	return map[string]string{
		"Authorization": "Bearer " + strings.TrimSpace(creds[CredAPIKey]),
	}
}

func (a *SpritesAdapter) toInstance(sp spriteObject) protocol.SandboxInstance {
	id := strings.TrimSpace(sp.Name)
	if id == "" {
		id = strings.TrimSpace(sp.ID)
	}
	rawURL := strings.TrimSpace(sp.URL)
	if rawURL == "" && id != "" {
		rawURL = fmt.Sprintf("https://%s.sprites.app", id)
	}
	return protocol.SandboxInstance{
		ID:         id,
		ProviderID: protocol.SandboxProviderSprites,
		Name:       id,
		State:      normalizeSpriteState(sp.Status),
		Platform:   "linux",
		Arch:       "amd64",
		WorkDir:    "/home/sprite",
		HTTPURL:    rawURL,
		WSURL:      httpToWSURL(rawURL),
		CreatedAt:  parseTimeRFC3339(sp.CreatedAt),
		UpdatedAt:  parseTimeRFC3339(sp.UpdatedAt),
	}
}

func normalizeSpriteState(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "creating", "starting", "waking":
		return StateStarting
	case "running", "warm", "active", "ready":
		return StateRunning
	case "stopping", "suspending":
		return StateStopping
	case "cold", "stopped", "sleeping", "hibernated":
		return StateStopped
	case "error", "failed":
		return StateError
	default:
		if status == "" {
			return StateRunning
		}
		return strings.ToLower(strings.TrimSpace(status))
	}
}

func sanitizeSpriteName(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	var b strings.Builder
	lastDash := false
	for i := 0; i < len(name) && b.Len() < 48; i++ {
		c := name[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			b.WriteByte(c)
			lastDash = false
		} else if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

func generateSpriteName() string {
	var raw [4]byte
	_, _ = rand.Read(raw[:])
	return "nova-" + hex.EncodeToString(raw[:])
}

// --- Sprites REST v1 wire types ---

type spriteObject struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	URL       string `json:"url"`
	Status    string `json:"status"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

type spriteExecRequest struct {
	Cmd      []string          `json:"cmd"`
	Dir      string            `json:"dir,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
	Detached bool              `json:"detached,omitempty"`
}

type spriteExecResponse struct {
	ID       string `json:"id,omitempty"`
	ExitCode int    `json:"exit_code"`
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
}

type spriteServiceRequest struct {
	Cmd      string   `json:"cmd"`
	Args     []string `json:"args,omitempty"`
	HTTPPort int      `json:"http_port,omitempty"`
}

type spriteCheckpoint struct {
	ID         string `json:"id"`
	Comment    string `json:"comment"`
	CreateTime string `json:"create_time"`
}
