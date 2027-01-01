package sandbox

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	novaclient "glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
)

const (
	// DefaultBoatBaseURL is the verified Boat Public API v1 server URL from boat-v1.yaml.
	DefaultBoatBaseURL = "https://boat.dev/api/v1"

	// DefaultBoatTTLSeconds is the default idle auto-stop TTL for Boat sandboxes (5 min).
	// Active sandboxes renew this via KeepAlive (PATCH /sandboxes/{id}).
	DefaultBoatTTLSeconds = 300

	boatInlineFileMaxBytes = 5 * 1024 * 1024 // 5 MiB cap on PUT /sandboxes/{id}/files
	boatMaxCommandTimeout  = 600             // 1..600s cap on CommandRequest.timeoutSeconds
	boatMaxTTLSeconds      = 2592000         // 1..2592000s cap on CreateSandboxRequest.ttlSeconds
)

var (
	// BoatBaseSnapshotPollInterval controls polling cadence while waiting for
	// temporary Boat base-snapshot builders and saved snapshots.
	BoatBaseSnapshotPollInterval = 1 * time.Second
	// BoatBaseSnapshotWaitTimeout bounds how long EnsureBaseSnapshot waits for
	// the temporary builder VM to reach StateRunning.
	BoatBaseSnapshotWaitTimeout = 90 * time.Second
	// BoatBaseSnapshotReadyTimeout bounds how long EnsureBaseSnapshot waits for
	// a newly saved Boat snapshot to transition from saving to ready.
	BoatBaseSnapshotReadyTimeout = 60 * time.Second
	// BoatLifecyclePollInterval controls polling cadence for archiving/snapshot/stream waits.
	BoatLifecyclePollInterval = 2 * time.Second
	// BoatArchivingWaitTimeout bounds waiting for an archiving Boat VM before start/fork.
	BoatArchivingWaitTimeout = 2 * time.Minute
	// BoatForkSnapshotTimeout bounds waiting for a fresh Boat live snapshot before forking a running VM.
	BoatForkSnapshotTimeout = 2 * time.Minute
	// BoatStreamReadyTimeout bounds waiting for Boat desktop/browser streams to finish provisioning.
	BoatStreamReadyTimeout = 60 * time.Second
)

// BoatAdapter implements Adapter, Forker, Snapshotter, SnapshotDeleter,
// KeepAliver, FileUploader, FileReader, SSHKeyConfigurer, DesktopProvider,
// and StreamProvider against boat.dev's Public API v1
// (https://docs.boat.dev/openapi/boat-v1.yaml).
type BoatAdapter struct {
	BaseURL    string
	HTTPClient *http.Client

	snapMu    sync.Mutex
	snapLocks map[string]*sync.Mutex
}

// NewBoatAdapter creates a BoatAdapter pointing at DefaultBoatBaseURL.
func NewBoatAdapter() *BoatAdapter {
	return &BoatAdapter{BaseURL: DefaultBoatBaseURL}
}

func (a *BoatAdapter) ID() protocol.SandboxProviderID {
	return protocol.SandboxProviderBoat
}

func (a *BoatAdapter) Info() protocol.SandboxProviderInfo {
	return protocol.SandboxProviderInfo{
		ID:          protocol.SandboxProviderBoat,
		Name:        "Boat.dev",
		Description: "Full-root Ubuntu 24.04 x86_64 cloud VMs with persistent snapshots, fork, SSH, and pre-installed Claude Code, Codex, Antigravity, and Docker.",
		DocsURL:     "https://docs.boat.dev",
		Available:   true,
		Capabilities: protocol.SandboxCapabilities{
			RequiresAPIKey:     false,
			SupportsBaseURL:    true,
			SupportsStopResume: true,
			SupportsSnapshots:  true,
			SupportsFork:       true,
			SupportsSSH:        true,
			SupportsPortProxy:  true,
			SupportsDesktopURL: true,
			SupportsBrowserURL: true,
			SupportsOAuth:      true,
			SupportsExecStream: true,
			PreinstalledAgents: []string{"claude", "codex", "antigravity"},
			Sizes: []protocol.SandboxSizeSpec{
				{ID: "small", Label: "Small (2 vCPU · 4 GB RAM)", VCPU: 2, MemoryMB: 4096},
				{ID: "default", Label: "Default (4 vCPU · 8 GB RAM)", VCPU: 4, MemoryMB: 8192, Default: true},
				{ID: "large", Label: "Large (8 vCPU · 16 GB RAM)", VCPU: 8, MemoryMB: 16384},
				{ID: "xlarge", Label: "XLarge (16 vCPU · 32 GB RAM)", VCPU: 16, MemoryMB: 32768},
			},
		},
		CredentialFields: []protocol.SandboxCredentialField{
			{
				Key:         CredOrg,
				Label:       "Organization Wallet",
				Description: "Optional organization ID or name (X-Boat-Org). Leave empty for personal/active wallet.",
				EnvVar:      "BOAT_ORG",
				Placeholder: "personal",
			},
			{
				Key:         CredBaseURL,
				Label:       "API Base URL",
				Description: "Optional API base URL override.",
				EnvVar:      "BOAT_API_URL",
				Placeholder: DefaultBoatBaseURL,
			},
		},
	}
}

func (a *BoatAdapter) ValidateCredentials(ctx context.Context, creds map[string]string) (protocol.SandboxCredentialStatus, error) {
	now := time.Now().UTC()
	token := BoatBearerToken(creds)
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultBoatBaseURL)
	if token == "" {
		return protocol.SandboxCredentialStatus{
			Configured: false,
			Source:     "none",
			BaseURL:    baseURL,
			Valid:      boolPtr(false),
			Error:      ErrMissingCredentials.Error(),
			CheckedAt:  timePtr(now),
		}, ErrMissingCredentials
	}

	authMethod := "oauth"

	var resp boatMeResponse
	_, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodGet, baseURL+"/me", a.headers(creds), nil, &resp)
	if err != nil {
		return protocol.SandboxCredentialStatus{
			Configured: true,
			Source:     "oauth",
			AuthMethod: authMethod,
			MaskedHint: firstNonEmpty(creds[CredOAuthEmail], creds[CredOAuthLogin], "Boat OAuth"),
			BaseURL:    baseURL,
			Valid:      boolPtr(false),
			Error:      err.Error(),
			CheckedAt:  timePtr(now),
		}, err
	}

	login := strings.TrimSpace(resp.User.Login)
	email := strings.TrimSpace(resp.User.Email)
	hint := firstNonEmpty(email, login, "Boat OAuth")
	if login != "" && email != "" {
		hint = fmt.Sprintf("%s (%s)", login, email)
	}
	return protocol.SandboxCredentialStatus{
		Configured:   true,
		Source:       "oauth",
		AuthMethod:   authMethod,
		AccountLogin: login,
		AccountEmail: email,
		MaskedHint:   hint,
		BaseURL:      baseURL,
		Valid:        boolPtr(true),
		CheckedAt:    timePtr(now),
	}, nil
}

func (a *BoatAdapter) Create(ctx context.Context, creds map[string]string, params protocol.SandboxCreateParams) (protocol.SandboxInstance, error) {
	if err := a.requireKey(creds); err != nil {
		return protocol.SandboxInstance{}, err
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultBoatBaseURL)

	ttl := params.TTLSeconds
	if ttl <= 0 {
		ttl = DefaultBoatTTLSeconds
	}
	if ttl > boatMaxTTLSeconds {
		ttl = boatMaxTTLSeconds
	}

	// Match autopr ADR 0001 isolation defaults:
	// - noEnv: true (do not leak Boat account GitHub/agent/Boat credentials into VM)
	// - visibility: "private" (never inherit org shared default)
	// - monitoring: false (do not record command outputs containing secrets/files)
	// - snapshots: true (enable live incremental snapshots for fast/accurate forking)
	reqBody := boatCreateSandboxRequest{
		Name:       truncateBoatName(params.Name),
		Labels:     sanitizeBoatLabels(mergeLabels(params.Labels)),
		From:       strings.TrimSpace(params.SnapshotID),
		NoEnv:      true,
		Visibility: "private",
		Monitoring: boolPtr(false),
		Snapshots:  boolPtr(true),
		TTLSeconds: &ttl,
	}
	if size := strings.TrimSpace(params.Size); size != "" {
		reqBody.Type = size
	} else if reqBody.From == "" {
		reqBody.Type = "default"
	}
	if len(params.Env) > 0 {
		env := make(map[string]string, len(params.Env))
		for k, v := range params.Env {
			if isValidEnvKey(k) {
				env[k] = v
			}
		}
		if len(env) > 0 {
			reqBody.Env = env
		}
	}

	ReportProgress(ctx, "create_sandbox", "Creating cloud VM", "Requesting Boat.dev VM…", "running")

	hdrs := a.headers(creds)
	hdrs["Idempotency-Key"] = uuid.NewString()

	var resp boatCreateSandboxResponse
	_, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodPost, baseURL+"/sandboxes", hdrs, reqBody, &resp)
	if err != nil {
		if e, ok := errors.AsType[*APIError](err); ok {
			e.Size = reqBody.Type
		}
		return protocol.SandboxInstance{}, err
	}
	ReportProgress(ctx, "create_sandbox", "Creating cloud VM", "Boat.dev VM created", "done")
	return a.toInstance(resp.Sandbox), nil
}

func (a *BoatAdapter) List(ctx context.Context, creds map[string]string) ([]protocol.SandboxInstance, error) {
	if err := a.requireKey(creds); err != nil {
		return nil, err
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultBoatBaseURL)

	var out []protocol.SandboxInstance
	cursor := ""
	for page := 0; page < 20; page++ {
		u := baseURL + "/sandboxes?limit=100"
		if cursor != "" {
			u += "&cursor=" + url.QueryEscape(cursor)
		}
		var resp boatSandboxListResponse
		_, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodGet, u, a.headers(creds), nil, &resp)
		if err != nil {
			return nil, err
		}
		for _, sb := range resp.Sandboxes {
			out = append(out, a.toInstance(sb))
		}
		if resp.PageInfo == nil || !resp.PageInfo.HasMore || resp.PageInfo.NextCursor == nil || *resp.PageInfo.NextCursor == "" {
			break
		}
		cursor = *resp.PageInfo.NextCursor
	}
	return out, nil
}

func (a *BoatAdapter) Get(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	if err := a.requireKey(creds); err != nil {
		return protocol.SandboxInstance{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return protocol.SandboxInstance{}, errors.New("sandbox ID is required")
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultBoatBaseURL)

	var resp boatSandboxInfoResponse
	_, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodGet, baseURL+"/sandboxes/"+url.PathEscape(id), a.headers(creds), nil, &resp)
	if err != nil {
		return protocol.SandboxInstance{}, err
	}
	return a.toInstance(resp.Sandbox), nil
}

func (a *BoatAdapter) Start(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	inst, _, err := a.StartWithTTL(ctx, creds, id, DefaultBoatTTLSeconds)
	return inst, err
}

// StartWithTTL implements TTLStarter, resuming or renewing the Boat VM with the
// requested idle auto-stop TTL in seconds.
func (a *BoatAdapter) StartWithTTL(ctx context.Context, creds map[string]string, id string, ttlSeconds int) (protocol.SandboxInstance, bool, error) {
	return a.resume(ctx, creds, id, ttlSeconds, false)
}

// StartFresh implements FreshStarter.
func (a *BoatAdapter) StartFresh(ctx context.Context, creds map[string]string, id string, ttlSeconds int) (protocol.SandboxInstance, error) {
	inst, _, err := a.resume(ctx, creds, id, ttlSeconds, true)
	return inst, err
}

func (a *BoatAdapter) resume(ctx context.Context, creds map[string]string, id string, ttlSeconds int, fresh bool) (protocol.SandboxInstance, bool, error) {
	if err := a.requireKey(creds); err != nil {
		return protocol.SandboxInstance{}, false, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return protocol.SandboxInstance{}, false, errors.New("sandbox ID is required")
	}
	ttl := ttlSeconds
	if ttl <= 0 {
		ttl = DefaultBoatTTLSeconds
	}
	if ttl > boatMaxTTLSeconds {
		ttl = boatMaxTTLSeconds
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultBoatBaseURL)

	// Wait out any in-progress archiving state first, and avoid issuing /resume
	// on a VM that is already running or starting (matches autopr startBoatSandbox).
	// A fresh machine needs a stop that has finished, and Boat may not show yet that it began.
	cur, err := a.waitWhile(ctx, creds, id, func(inst protocol.SandboxInstance) bool {
		return isBoatArchiving(inst) || fresh && inst.State == StateRunning
	})
	if err != nil {
		return protocol.SandboxInstance{}, false, err
	}
	switch cur.State {
	case StateRunning:
		kerr := a.KeepAlive(ctx, creds, id, ttl)
		return cur, kerr == nil, nil
	case StateStarting:
		return cur, false, nil
	case StateDeleted:
		return protocol.SandboxInstance{}, false, ErrSandboxNotFound
	}

	var resp boatSandboxActionResponse
	_, _, err = doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodPost, baseURL+"/sandboxes/"+url.PathEscape(id)+"/resume", a.headers(creds), boatResumeRequest{
		TTLSeconds:   &ttl,
		NoEnv:        true,
		FreshMachine: fresh,
	}, &resp)
	if err != nil {
		if e, ok := errors.AsType[*APIError](err); ok {
			e.Size, e.Exists = cur.Size, true
		}
		return protocol.SandboxInstance{}, false, err
	}
	if resp.Sandbox != nil {
		return a.toInstance(*resp.Sandbox), true, nil
	}
	inst, gerr := a.Get(ctx, creds, id)
	return inst, gerr == nil, gerr
}

// CountsStarts implements StartCounter.
func (a *BoatAdapter) CountsStarts() {}

// Account implements AccountReader. It only reads: what an extra start does is for the
// user to choose at boat.dev.
func (a *BoatAdapter) Account(ctx context.Context, creds map[string]string) (protocol.SandboxAccount, error) {
	if err := a.requireKey(creds); err != nil {
		return protocol.SandboxAccount{}, err
	}
	var resp struct {
		Starts *struct {
			Unlimited bool `json:"unlimited"`
			Day       *struct {
				Limit     int `json:"limit"`
				Remaining int `json:"remaining"`
			} `json:"day"`
		} `json:"starts"`
		Wallet *struct {
			Balance *float64 `json:"balanceDollars"`
		} `json:"wallet"`
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultBoatBaseURL)
	if _, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodGet, baseURL+"/limits", a.headers(creds), nil, &resp); err != nil {
		return protocol.SandboxAccount{}, err
	}
	var out protocol.SandboxAccount
	if resp.Wallet != nil {
		out.WalletDollars = resp.Wallet.Balance
	}
	if s := resp.Starts; s != nil && s.Day != nil && !s.Unlimited {
		out.StartsPerDay, out.StartsLeft = s.Day.Limit, max(s.Day.Remaining, 0)
	}
	return out, nil
}

// KeepAlive implements KeepAliver via PATCH /sandboxes/{sandboxId} with ttlSeconds.
// Boat's ttlSeconds timer does not count exec commands or novad HTTP requests as
// activity, so active sandboxes must renew their deadline periodically.
func (a *BoatAdapter) KeepAlive(ctx context.Context, creds map[string]string, id string, ttlSeconds int) error {
	if err := a.requireKey(creds); err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("sandbox ID is required")
	}
	if ttlSeconds <= 0 {
		ttlSeconds = DefaultBoatTTLSeconds
	}
	if ttlSeconds > boatMaxTTLSeconds {
		ttlSeconds = boatMaxTTLSeconds
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultBoatBaseURL)
	_, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodPatch, baseURL+"/sandboxes/"+url.PathEscape(id), a.headers(creds), boatUpdateSandboxRequest{
		TTLSeconds: &ttlSeconds,
		ExtendOnly: true,
	}, nil)
	return err
}

func (a *BoatAdapter) waitUntilNotArchiving(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	return a.waitWhile(ctx, creds, id, isBoatArchiving)
}

func (a *BoatAdapter) waitWhile(ctx context.Context, creds map[string]string, id string, busy func(protocol.SandboxInstance) bool) (protocol.SandboxInstance, error) {
	cur, err := a.Get(ctx, creds, id)
	if err != nil {
		return protocol.SandboxInstance{}, err
	}
	if !busy(cur) {
		return cur, nil
	}
	timeout := BoatArchivingWaitTimeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	interval := BoatLifecyclePollInterval
	if interval <= 0 {
		interval = 2 * time.Second
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for busy(cur) {
		select {
		case <-waitCtx.Done():
			return cur, fmt.Errorf("boat sandbox %s did not finish archiving in time: %w", id, waitCtx.Err())
		case <-time.After(interval):
		}
		next, gerr := a.Get(waitCtx, creds, id)
		if gerr != nil {
			if errors.Is(gerr, ErrSandboxNotFound) || errors.Is(gerr, ErrUnauthorized) || waitCtx.Err() != nil {
				return cur, gerr
			}
			continue
		}
		cur = next
	}
	return cur, nil
}

func isBoatArchiving(inst protocol.SandboxInstance) bool {
	if inst.ProviderMeta != nil && strings.EqualFold(strings.TrimSpace(inst.ProviderMeta["rawState"]), "archiving") {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(inst.State), StateStopping)
}

func (a *BoatAdapter) Stop(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	if err := a.requireKey(creds); err != nil {
		return protocol.SandboxInstance{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return protocol.SandboxInstance{}, errors.New("sandbox ID is required")
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultBoatBaseURL)

	var resp boatSandboxActionResponse
	_, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodPost, baseURL+"/sandboxes/"+url.PathEscape(id)+"/stop", a.headers(creds), boatStopRequest{Force: false}, &resp)
	if err != nil {
		return protocol.SandboxInstance{}, err
	}
	if resp.Sandbox != nil {
		return a.toInstance(*resp.Sandbox), nil
	}
	return protocol.SandboxInstance{
		ID:         id,
		ProviderID: a.ID(),
		State:      normalizeBoatState(resp.Status),
		UpdatedAt:  time.Now().UTC(),
	}, nil
}

func (a *BoatAdapter) Delete(ctx context.Context, creds map[string]string, id string) error {
	if err := a.requireKey(creds); err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("sandbox ID is required")
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultBoatBaseURL)

	// Per boat-v1.yaml, DELETE /sandboxes/{sandboxId} requires X-Ascii-Confirm-Delete == sandboxId.
	hdrs := a.headers(creds)
	hdrs["X-Ascii-Confirm-Delete"] = id
	_, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodDelete, baseURL+"/sandboxes/"+url.PathEscape(id), hdrs, nil, nil)
	return err
}

func (a *BoatAdapter) Exec(ctx context.Context, creds map[string]string, id string, params protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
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
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultBoatBaseURL)

	reqBody := boatCommandRequest{
		Command:  cmdStr,
		Cwd:      strings.TrimSpace(params.Cwd),
		Detached: params.Detached,
	}
	// Never in the command: Boat keeps its text in the command history, in the
	// description of a systemd unit and in a file on the machine.
	for k, v := range params.Env {
		if isValidEnvKey(k) {
			if reqBody.Env == nil {
				reqBody.Env = make(map[string]string, len(params.Env))
			}
			reqBody.Env[k] = v
		}
	}
	if params.TimeoutSeconds > 0 {
		t := params.TimeoutSeconds
		if t > boatMaxCommandTimeout {
			t = boatMaxCommandTimeout
		}
		reqBody.TimeoutSeconds = t
	}

	var resp boatCommandUnionResponse
	_, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodPost, baseURL+"/sandboxes/"+url.PathEscape(id)+"/commands", a.headers(creds), reqBody, &resp)
	if err != nil {
		return protocol.SandboxExecResult{}, err
	}

	res := protocol.SandboxExecResult{
		Stdout:    resp.Stdout,
		Stderr:    resp.Stderr,
		TimedOut:  resp.TimedOut,
		CommandID: resp.CommandID,
	}
	if resp.ExitCode != nil {
		res.ExitCode = *resp.ExitCode
	}
	if resp.Type == "command.started" || (params.Detached && res.CommandID == "" && resp.ProcessID > 0) {
		if res.CommandID == "" && resp.ProcessID > 0 {
			res.CommandID = strconv.Itoa(resp.ProcessID)
		}
		res.ExitCode = 0
	}
	return res, nil
}

// Endpoint exposes port via POST /sandboxes/{sandboxId}/host. Boat answers
// ?_token= requests with a cookie-setting redirect, so Endpoint strips the
// token query parameters and sends Cookie: _port_auth=<token> instead
// (https://docs.boat.dev/hosting).
func (a *BoatAdapter) Endpoint(ctx context.Context, creds map[string]string, id string, port int) (EndpointInfo, error) {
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
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultBoatBaseURL)

	// Relay to loopback-bound novad (localhost: true) so novad stays off the VM's
	// public IP, matching autopr ADR 0002.
	reqBody := boatHostPortRequest{
		Port:      port,
		Public:    false,
		Localhost: true,
		Title:     "novad",
	}
	var resp boatHostPortResponse
	_, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodPost, baseURL+"/sandboxes/"+url.PathEscape(id)+"/host", a.headers(creds), reqBody, &resp)
	if err != nil {
		return EndpointInfo{}, err
	}
	rawURL := strings.TrimSpace(resp.URL)
	if rawURL == "" {
		return EndpointInfo{}, errors.New("boat /host response missing url")
	}

	ep := EndpointInfo{
		Transport:   EndpointHTTPSProxy,
		HTTPURL:     rawURL,
		WSURL:       httpToWSURL(rawURL),
		TLSRequired: isHTTPSURL(rawURL),
	}
	if u, perr := url.Parse(rawURL); perr == nil {
		q := u.Query()
		if tok := q.Get("_token"); tok != "" {
			q.Del("_token")
			q.Del("_generation")
			u.RawQuery = q.Encode()
			cleanURL := u.String()
			ep.HTTPURL = cleanURL
			ep.WSURL = httpToWSURL(cleanURL)
			ep.Headers = map[string]string{"Cookie": "_port_auth=" + tok}
		}
	}
	return ep, nil
}

// Fork implements Forker via POST /sandboxes/{sandboxId}/fork (+ PATCH rename if name != "").
// For running source VMs, Fork waits for Boat's snapshotVerifiedAt timestamp to
// advance to at least the fork request time so the copy never misses recent writes
// or stalls on unchanged disks. Shared organization sources are rejected because
// Boat's fork endpoint does not accept a visibility override.
func (a *BoatAdapter) Fork(ctx context.Context, creds map[string]string, id, name string) (protocol.SandboxInstance, error) {
	if err := a.requireKey(creds); err != nil {
		return protocol.SandboxInstance{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return protocol.SandboxInstance{}, errors.New("sandbox ID is required")
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultBoatBaseURL)
	requestedAt := time.Now().UTC()

	// Wait out archiving, verify source visibility, and ensure a post-request
	// snapshot verification when forking a running VM.
	source, gerr := a.waitUntilNotArchiving(ctx, creds, id)
	if gerr != nil {
		return protocol.SandboxInstance{}, gerr
	}
	if strings.EqualFold(strings.TrimSpace(source.ProviderMeta["visibility"]), "shared") {
		return protocol.SandboxInstance{}, fmt.Errorf("cannot fork shared organization boat sandbox %s: Boat fork cannot guarantee private visibility; unshare the source sandbox first", id)
	}
	if source.State == StateRunning || source.State == StateStarting {
		if serr := a.waitForFreshSnapshot(ctx, creds, source, requestedAt); serr != nil {
			return protocol.SandboxInstance{}, serr
		}
	}

	ttl := DefaultBoatTTLSeconds
	reqBody := boatForkRequest{
		NoEnv:      true,
		Monitoring: boolPtr(false),
		TTLSeconds: &ttl,
		Labels:     sanitizeBoatLabels(map[string]string{LabelManaged: "true"}),
	}
	hdrs := a.headers(creds)
	hdrs["Idempotency-Key"] = uuid.NewString()

	var resp boatSandboxActionResponse
	_, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodPost, baseURL+"/sandboxes/"+url.PathEscape(id)+"/fork", hdrs, reqBody, &resp)
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && (strings.Contains(strings.ToLower(apiErr.Code), "snapshot_data_expired") ||
			strings.Contains(strings.ToLower(apiErr.Message), "snapshot_data_expired") ||
			strings.Contains(strings.ToLower(apiErr.Body), "snapshot_data_expired")) {
			return protocol.SandboxInstance{}, fmt.Errorf("%w: %v", ErrSandboxNotFound, err)
		} else if apiErr != nil {
			apiErr.Size, apiErr.Exists = source.Size, true
		}
		return protocol.SandboxInstance{}, err
	}

	var inst protocol.SandboxInstance
	if resp.Sandbox != nil {
		inst = a.toInstance(*resp.Sandbox)
		if inst.ID == "" {
			inst.ID = strings.TrimSpace(resp.ID)
		}
	} else {
		inst = protocol.SandboxInstance{
			ID:         strings.TrimSpace(resp.ID),
			ProviderID: a.ID(),
			State:      normalizeBoatState(resp.Status),
			CreatedAt:  time.Now().UTC(),
			UpdatedAt:  time.Now().UTC(),
		}
	}
	if inst.ID == "" {
		return protocol.SandboxInstance{}, errors.New("boat /fork response missing sandbox id")
	}

	forkID := inst.ID
	deleteFork := func() {
		cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		_ = a.Delete(cleanCtx, creds, forkID)
		cancel()
	}

	// Boat's /fork response may omit the sandbox object or return a partial one
	// without visibility/team metadata. Always fetch full sandbox details whenever
	// visibility is absent so an org default can never leave a shared fork unchecked.
	if resp.Sandbox == nil || strings.TrimSpace(inst.ProviderMeta["visibility"]) == "" {
		fetched, ferr := a.Get(ctx, creds, forkID)
		if ferr != nil {
			deleteFork()
			return protocol.SandboxInstance{}, fmt.Errorf("failed to verify forked boat sandbox %s visibility: %w", forkID, ferr)
		}
		if fetched.ID == "" {
			fetched.ID = forkID
		}
		inst = fetched
	}
	isOrgFork := source.ProviderMeta["teamId"] != "" ||
		inst.ProviderMeta["teamId"] != "" ||
		strings.TrimSpace(creds[CredOrg]) != "" ||
		strings.EqualFold(strings.TrimSpace(inst.ProviderMeta["visibility"]), "shared")
	if isOrgFork && !strings.EqualFold(strings.TrimSpace(inst.ProviderMeta["visibility"]), "private") {
		if _, _, uerr := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodPost, baseURL+"/sandboxes/"+url.PathEscape(forkID)+"/unshare", a.headers(creds), map[string]any{}, nil); uerr != nil {
			deleteFork()
			return protocol.SandboxInstance{}, fmt.Errorf("failed to make forked boat sandbox %s private: %w", forkID, uerr)
		}
		verified, verr := a.Get(ctx, creds, forkID)
		if verr != nil {
			deleteFork()
			return protocol.SandboxInstance{}, fmt.Errorf("failed to confirm private visibility on forked boat sandbox %s: %w", forkID, verr)
		}
		if verified.ID == "" {
			verified.ID = forkID
		}
		if !strings.EqualFold(strings.TrimSpace(verified.ProviderMeta["visibility"]), "private") {
			deleteFork()
			return protocol.SandboxInstance{}, fmt.Errorf("forked boat organization sandbox %s did not confirm private visibility (got %q)", forkID, verified.ProviderMeta["visibility"])
		}
		inst = verified
	}

	// ForkRequest in boat-v1.yaml does not accept name; apply via PATCH /sandboxes/{id}.
	if trimmedName := truncateBoatName(name); trimmedName != "" && inst.ID != "" {
		var updated boatSandboxInfoResponse
		_, _, patchErr := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodPatch, baseURL+"/sandboxes/"+url.PathEscape(inst.ID), a.headers(creds), boatUpdateSandboxRequest{Name: trimmedName}, &updated)
		if patchErr == nil && updated.Sandbox.ID != "" {
			inst = a.toInstance(updated.Sandbox)
		} else if inst.Name == "" {
			inst.Name = trimmedName
		}
	}
	return inst, nil
}

func boatSnapshotVerifiedAt(inst protocol.SandboxInstance) time.Time {
	if inst.ProviderMeta == nil {
		return time.Time{}
	}
	if ts := parseTimeRFC3339(inst.ProviderMeta["snapshotVerifiedAt"]); !ts.IsZero() {
		return ts
	}
	return parseTimeRFC3339(inst.ProviderMeta["snapshotCompletedAt"])
}

func (a *BoatAdapter) waitForFreshSnapshot(ctx context.Context, creds map[string]string, source protocol.SandboxInstance, since time.Time) error {
	if ts := boatSnapshotVerifiedAt(source); !ts.IsZero() && !ts.Before(since) {
		return nil
	}
	timeout := BoatForkSnapshotTimeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	interval := BoatLifecyclePollInterval
	if interval <= 0 {
		interval = 2 * time.Second
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	for {
		select {
		case <-waitCtx.Done():
			return fmt.Errorf("boat did not verify snapshot for sandbox %s in time to fork with latest changes: %w", source.ID, waitCtx.Err())
		case <-time.After(interval):
		}

		cur, err := a.Get(waitCtx, creds, source.ID)
		if err != nil {
			var apiErr *APIError
			if errors.Is(err, ErrSandboxNotFound) || errors.Is(err, ErrUnauthorized) || waitCtx.Err() != nil {
				return err
			}
			if errors.As(err, &apiErr) && apiErr.StatusCode >= 400 && apiErr.StatusCode < 500 && apiErr.StatusCode != http.StatusTooManyRequests {
				return err
			}
			continue
		}
		if ts := boatSnapshotVerifiedAt(cur); !ts.IsZero() && !ts.Before(since) {
			return nil
		}
	}
}

// CreateSnapshot implements Snapshotter via POST /saved-snapshots.
func (a *BoatAdapter) CreateSnapshot(ctx context.Context, creds map[string]string, sandboxID, name string) (protocol.SandboxSnapshot, error) {
	if err := a.requireKey(creds); err != nil {
		return protocol.SandboxSnapshot{}, err
	}
	sandboxID = strings.TrimSpace(sandboxID)
	if sandboxID == "" {
		return protocol.SandboxSnapshot{}, errors.New("sandbox ID is required")
	}
	snapName := sanitizeBoatSnapshotName(name)
	if snapName == "" {
		return protocol.SandboxSnapshot{}, errors.New("snapshot name must contain at least one lowercase letter or digit")
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultBoatBaseURL)

	reqBody := boatSavedSnapshotSaveRequest{
		SandboxID: sandboxID,
		Name:      snapName,
	}
	var resp boatSavedSnapshotSavingResponse
	_, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodPost, baseURL+"/saved-snapshots", a.headers(creds), reqBody, &resp)
	if err != nil {
		return protocol.SandboxSnapshot{}, err
	}
	return a.toSnapshot(resp.Snapshot), nil
}

// ListSnapshots implements Snapshotter via GET /saved-snapshots.
func (a *BoatAdapter) ListSnapshots(ctx context.Context, creds map[string]string) ([]protocol.SandboxSnapshot, error) {
	if err := a.requireKey(creds); err != nil {
		return nil, err
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultBoatBaseURL)

	var resp boatSavedSnapshotListResponse
	_, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodGet, baseURL+"/saved-snapshots", a.headers(creds), nil, &resp)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.SandboxSnapshot, 0, len(resp.Snapshots))
	for _, s := range resp.Snapshots {
		out = append(out, a.toSnapshot(s))
	}
	return out, nil
}

// GetSnapshot retrieves a single saved snapshot by name via GET /saved-snapshots/{name}.
func (a *BoatAdapter) GetSnapshot(ctx context.Context, creds map[string]string, name string) (protocol.SandboxSnapshot, error) {
	if err := a.requireKey(creds); err != nil {
		return protocol.SandboxSnapshot{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return protocol.SandboxSnapshot{}, errors.New("snapshot name is required")
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultBoatBaseURL)

	var resp boatSavedSnapshotGetResponse
	_, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodGet, baseURL+"/saved-snapshots/"+url.PathEscape(name), a.headers(creds), nil, &resp)
	if err != nil {
		return protocol.SandboxSnapshot{}, err
	}
	return a.toSnapshot(resp.Snapshot), nil
}

// DeleteSnapshot implements SnapshotDeleter via DELETE /saved-snapshots/{name}.
// Missing snapshots (404) are treated as already deleted.
func (a *BoatAdapter) DeleteSnapshot(ctx context.Context, creds map[string]string, name string) error {
	if err := a.requireKey(creds); err != nil {
		return err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("snapshot name is required")
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultBoatBaseURL)
	_, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodDelete, baseURL+"/saved-snapshots/"+url.PathEscape(name), a.headers(creds), nil, nil)
	if errors.Is(err, ErrSandboxNotFound) {
		return nil
	}
	return err
}

// EnsureBaseSnapshot guarantees that a clean, credential-free Boat.dev saved
// snapshot named `nova-base-<fingerprint>` exists with the novad +
// libSqlitecore.so + .novad-version bundle pre-installed. Concurrent launches
// for the same fingerprint share a per-name lock so only one builder VM runs.
func (a *BoatAdapter) EnsureBaseSnapshot(
	ctx context.Context,
	creds map[string]string,
	size string,
	novadPath string,
	sqlitePath string,
	fingerprint string,
) (string, error) {
	if err := a.requireKey(creds); err != nil {
		return "", err
	}
	novadPath = strings.TrimSpace(novadPath)
	if novadPath == "" {
		return "", errors.New("novad binary path is required to build base snapshot")
	}
	fingerprint = strings.TrimSpace(fingerprint)
	if fingerprint == "" {
		var fpErr error
		fingerprint, fpErr = computeBundleFingerprintFiles(novadPath, sqlitePath)
		if fpErr != nil {
			return "", fmt.Errorf("compute novad bundle fingerprint: %w", fpErr)
		}
	}

	snapName := sanitizeBoatSnapshotName("nova-base-" + fingerprint)
	if snapName == "" {
		return "", errors.New("invalid base snapshot name")
	}

	ReportProgress(ctx, "base_snapshot", "Preparing cloud base snapshot", "Checking saved snapshots…", "running")

	// Fast-path before taking the per-snapshot build lock.
	snaps, err := a.ListSnapshots(ctx, creds)
	if err != nil {
		return "", fmt.Errorf("list boat snapshots: %w", err)
	}
	if hasReadyBoatSnapshot(snaps, snapName) {
		ReportProgress(ctx, "base_snapshot", "Preparing cloud base snapshot", "Reusing saved base snapshot", "done")
		return snapName, nil
	}

	unlock := a.lockSnapshotBuild(snapName)
	defer unlock()

	// Double-check after acquiring lock in case a concurrent caller already saved it.
	snaps, err = a.ListSnapshots(ctx, creds)
	if err != nil {
		return "", fmt.Errorf("list boat snapshots: %w", err)
	}
	if hasReadyBoatSnapshot(snaps, snapName) {
		ReportProgress(ctx, "base_snapshot", "Preparing cloud base snapshot", "Reusing saved base snapshot", "done")
		return snapName, nil
	}
	if hasSavingBoatSnapshot(snaps, snapName) {
		ReportProgress(ctx, "base_snapshot", "Preparing cloud base snapshot", "Saving reusable snapshot…", "running")
		if err := a.waitForBoatSnapshotReady(ctx, creds, snapName); err == nil {
			ReportProgress(ctx, "base_snapshot", "Preparing cloud base snapshot", "Base snapshot ready", "done")
			return snapName, nil
		}
	}

	// Slow-path: spin up a temporary credential-free builder VM, install ONLY
	// the novad bundle, save the snapshot, and always delete the builder VM.
	builderSize := strings.TrimSpace(size)
	if builderSize == "" {
		builderSize = "default"
	}
	ReportProgress(ctx, "base_snapshot", "Preparing cloud base snapshot", "Creating builder VM…", "running")
	builderCtx := withoutProgress(ctx)
	builder, err := a.Create(builderCtx, creds, protocol.SandboxCreateParams{
		Name:       "nova-base-builder-" + fingerprint,
		Size:       builderSize,
		TTLSeconds: 600,
		Labels: map[string]string{
			"nova.role": "base-snapshot-builder",
		},
	})
	if err != nil {
		return "", fmt.Errorf("create boat base-snapshot builder: %w", err)
	}
	if strings.TrimSpace(builder.ID) == "" {
		return "", errors.New("boat base-snapshot builder returned empty ID")
	}
	defer func() {
		_ = a.Delete(context.WithoutCancel(ctx), creds, builder.ID)
	}()

	readyBuilder, err := a.waitForBoatSandboxRunning(builderCtx, creds, builder)
	if err != nil {
		return "", fmt.Errorf("wait for boat base-snapshot builder %s: %w", builder.ID, err)
	}

	ReportProgress(ctx, "base_snapshot", "Preparing cloud base snapshot", "Installing novad into snapshot…", "running")
	if err := InstallNovadBundle(builderCtx, a, creds, readyBuilder, novadPath, sqlitePath, fingerprint); err != nil {
		return "", fmt.Errorf("install novad bundle in boat base-snapshot builder %s: %w", builder.ID, err)
	}

	ReportProgress(ctx, "base_snapshot", "Preparing cloud base snapshot", "Saving reusable snapshot…", "running")
	snap, err := a.CreateSnapshot(builderCtx, creds, builder.ID, snapName)
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict {
			if werr := a.waitForBoatSnapshotReady(builderCtx, creds, snapName); werr == nil {
				ReportProgress(ctx, "base_snapshot", "Preparing cloud base snapshot", "Base snapshot ready", "done")
				return snapName, nil
			}
		}
		return "", fmt.Errorf("create boat base snapshot %s: %w", snapName, err)
	}

	if !boatSnapshotReady(snap.Status) {
		if err := a.waitForBoatSnapshotReady(builderCtx, creds, snapName); err != nil {
			return "", fmt.Errorf("wait for boat base snapshot %s ready: %w", snapName, err)
		}
	}
	ReportProgress(ctx, "base_snapshot", "Preparing cloud base snapshot", "Base snapshot ready", "done")
	return snapName, nil
}

func (a *BoatAdapter) lockSnapshotBuild(snapName string) func() {
	a.snapMu.Lock()
	if a.snapLocks == nil {
		a.snapLocks = make(map[string]*sync.Mutex)
	}
	m, ok := a.snapLocks[snapName]
	if !ok {
		m = &sync.Mutex{}
		a.snapLocks[snapName] = m
	}
	a.snapMu.Unlock()
	m.Lock()
	return m.Unlock
}

func (a *BoatAdapter) waitForBoatSandboxRunning(ctx context.Context, creds map[string]string, inst protocol.SandboxInstance) (protocol.SandboxInstance, error) {
	if inst.State == StateRunning {
		return inst, nil
	}
	timeout := BoatBaseSnapshotWaitTimeout
	if timeout <= 0 {
		timeout = 90 * time.Second
	}
	interval := BoatBaseSnapshotPollInterval
	if interval <= 0 {
		interval = time.Second
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cur := inst
	for {
		switch cur.State {
		case StateRunning:
			return cur, nil
		case StateError, StateDeleted:
			if strings.TrimSpace(cur.LastError) != "" {
				return cur, fmt.Errorf("sandbox entered %s state: %s", cur.State, cur.LastError)
			}
			return cur, fmt.Errorf("sandbox entered %s state", cur.State)
		}
		select {
		case <-waitCtx.Done():
			return cur, waitCtx.Err()
		case <-time.After(interval):
		}
		next, err := a.Get(waitCtx, creds, inst.ID)
		if err != nil {
			if waitCtx.Err() != nil {
				return cur, waitCtx.Err()
			}
			continue
		}
		cur = next
	}
}

func (a *BoatAdapter) waitForBoatSnapshotReady(ctx context.Context, creds map[string]string, snapName string) error {
	timeout := BoatBaseSnapshotReadyTimeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	interval := BoatBaseSnapshotPollInterval
	if interval <= 0 {
		interval = time.Second
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	for {
		if snap, gerr := a.GetSnapshot(waitCtx, creds, snapName); gerr == nil && snap.Status != "" {
			if boatSnapshotReady(snap.Status) {
				return nil
			}
			if boatSnapshotFailed(snap.Status) {
				return fmt.Errorf("snapshot %s entered failed state %q", snapName, snap.Status)
			}
		} else if snaps, err := a.ListSnapshots(waitCtx, creds); err == nil {
			for _, s := range snaps {
				if !strings.EqualFold(strings.TrimSpace(s.Name), snapName) {
					continue
				}
				if boatSnapshotReady(s.Status) {
					return nil
				}
				if boatSnapshotFailed(s.Status) {
					return fmt.Errorf("snapshot %s entered failed state %q", snapName, s.Status)
				}
			}
		}
		select {
		case <-waitCtx.Done():
			return waitCtx.Err()
		case <-time.After(interval):
		}
	}
}

func boatSnapshotReady(status string) bool {
	return strings.EqualFold(strings.TrimSpace(status), "ready")
}

func boatSnapshotFailed(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "error", "failed", "deleted", "cancelled":
		return true
	default:
		return false
	}
}

func hasReadyBoatSnapshot(snaps []protocol.SandboxSnapshot, snapName string) bool {
	for _, s := range snaps {
		if strings.EqualFold(strings.TrimSpace(s.Name), snapName) && boatSnapshotReady(s.Status) {
			return true
		}
	}
	return false
}

func hasSavingBoatSnapshot(snaps []protocol.SandboxSnapshot, snapName string) bool {
	for _, s := range snaps {
		if strings.EqualFold(strings.TrimSpace(s.Name), snapName) && !boatSnapshotReady(s.Status) && !boatSnapshotFailed(s.Status) {
			return true
		}
	}
	return false
}

// UploadFile implements FileUploader. Files <= 5 MiB use PUT /sandboxes/{id}/files
// with base64 encoding; larger files automatically request a signed upload URL via
// POST /sandboxes/{id}/files/upload-url and PUT raw bytes without Authorization.
func (a *BoatAdapter) UploadFile(ctx context.Context, creds map[string]string, id, remotePath string, data []byte) error {
	if err := a.requireKey(creds); err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	remotePath = strings.TrimSpace(remotePath)
	if id == "" || remotePath == "" {
		return errors.New("sandbox ID and remotePath are required")
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultBoatBaseURL)

	if len(data) <= boatInlineFileMaxBytes {
		reqBody := boatFileWriteRequest{
			Path:     remotePath,
			Content:  base64.StdEncoding.EncodeToString(data),
			Encoding: "base64",
		}
		_, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodPut, baseURL+"/sandboxes/"+url.PathEscape(id)+"/files", a.headers(creds), reqBody, nil)
		return err
	}

	// Signed upload-url flow for files > 5 MiB (no size limit, no Authorization header on PUT).
	var urlResp boatFileURLResponse
	_, _, err := doJSONRequest(
		ctx, a.HTTPClient, a.ID(), http.MethodPost,
		baseURL+"/sandboxes/"+url.PathEscape(id)+"/files/upload-url",
		a.headers(creds),
		boatFileURLRequest{Path: remotePath, TTLSeconds: 300},
		&urlResp,
	)
	if err != nil {
		return err
	}
	if strings.TrimSpace(urlResp.URL) == "" {
		return errors.New("boat /files/upload-url returned empty url")
	}
	putReq, err := http.NewRequestWithContext(ctx, http.MethodPut, urlResp.URL, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("build boat signed upload request: %w", err)
	}
	putReq.Header.Set("Content-Type", "application/octet-stream")
	putResp, err := pickHTTPClient(a.HTTPClient).Do(putReq)
	if err != nil {
		return fmt.Errorf("boat signed file upload: %w", novaclient.HubRequestError(err)) // The query is a login.
	}
	defer putResp.Body.Close()
	if putResp.StatusCode < 200 || putResp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(putResp.Body, 4096))
		return parseAPIError(a.ID(), putResp.StatusCode, raw)
	}
	return nil
}

// ReadFile implements FileReader via GET /sandboxes/{sandboxId}/files?path=...&encoding=base64.
func (a *BoatAdapter) ReadFile(ctx context.Context, creds map[string]string, id, remotePath string) ([]byte, error) {
	if err := a.requireKey(creds); err != nil {
		return nil, err
	}
	id = strings.TrimSpace(id)
	remotePath = strings.TrimSpace(remotePath)
	if id == "" || remotePath == "" {
		return nil, errors.New("sandbox ID and remotePath are required")
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultBoatBaseURL)
	endpoint := baseURL + "/sandboxes/" + url.PathEscape(id) + "/files?path=" + url.QueryEscape(remotePath) + "&encoding=base64"

	var resp boatFileReadResponse
	status, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodGet, endpoint, a.headers(creds), nil, &resp)
	if err != nil {
		switch status {
		case http.StatusBadRequest, http.StatusNotFound:
			return nil, fmt.Errorf("sandbox file not found (%s): %w", remotePath, err)
		case http.StatusRequestEntityTooLarge:
			return nil, fmt.Errorf("sandbox file exceeds Boat 5 MiB direct read limit (%s): %w", remotePath, err)
		default:
			return nil, err
		}
	}
	raw, decErr := base64.StdEncoding.DecodeString(strings.TrimSpace(resp.Content))
	if decErr != nil {
		return nil, fmt.Errorf("decode boat base64 file content: %w", decErr)
	}
	return raw, nil
}

// ConfigureSSHKey implements SSHKeyConfigurer via POST /sandboxes/{sandboxId}/sshkey.
func (a *BoatAdapter) ConfigureSSHKey(ctx context.Context, creds map[string]string, id, publicKey string) (SSHEndpointInfo, error) {
	if err := a.requireKey(creds); err != nil {
		return SSHEndpointInfo{}, err
	}
	id = strings.TrimSpace(id)
	publicKey = strings.TrimSpace(publicKey)
	if id == "" || publicKey == "" {
		return SSHEndpointInfo{}, errors.New("sandbox ID and SSH public key are required")
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultBoatBaseURL)

	var resp boatSSHKeyResponse
	_, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), http.MethodPost, baseURL+"/sandboxes/"+url.PathEscape(id)+"/sshkey", a.headers(creds), boatSSHKeyRequest{Key: publicKey}, &resp)
	if err != nil {
		return SSHEndpointInfo{}, err
	}

	user := strings.TrimSpace(resp.SSHUser)
	if user == "" {
		user = "user"
	}
	info := SSHEndpointInfo{
		Host:       strings.TrimSpace(resp.MachineIP),
		Port:       22,
		User:       user,
		HostKey:    strings.TrimSpace(resp.HostKey),
		RemotePort: DefaultNovadPort,
		PublicKey:  publicKey,
		Endpoint:   strings.TrimSpace(resp.SSHEndpoint),
	}
	if info.Endpoint != "" {
		if h, p, serr := net.SplitHostPort(info.Endpoint); serr == nil {
			info.Host = h
			if pn, perr := strconv.Atoi(p); perr == nil && pn > 0 {
				info.Port = pn
			}
		}
	}
	return info, nil
}

// DesktopURL implements DesktopProvider via StreamURL(..., "desktop").
func (a *BoatAdapter) DesktopURL(ctx context.Context, creds map[string]string, id string) (string, error) {
	return a.StreamURL(ctx, creds, id, "desktop")
}

// StreamURL implements StreamProvider via POST /sandboxes/{sandboxId}/{surface}
// for "desktop" and "browser" streams. It polls while Boat reports provisioning:true
// or HTTP 503 browser_not_ready (retryable per boat-v1.yaml).
func (a *BoatAdapter) StreamURL(ctx context.Context, creds map[string]string, id, surface string) (string, error) {
	if err := a.requireKey(creds); err != nil {
		return "", err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return "", errors.New("sandbox ID is required")
	}
	surface = strings.ToLower(strings.TrimSpace(surface))
	if surface == "" {
		surface = "desktop"
	}
	if surface != "desktop" && surface != "browser" {
		return "", fmt.Errorf("unsupported boat stream surface %q (expected desktop or browser)", surface)
	}
	baseURL := resolveBaseURL(creds, a.BaseURL, DefaultBoatBaseURL)
	endpoint := baseURL + "/sandboxes/" + url.PathEscape(id) + "/" + surface

	timeout := BoatStreamReadyTimeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	interval := BoatLifecyclePollInterval
	if interval <= 0 {
		interval = 2 * time.Second
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	for {
		var resp boatStreamResponse
		status, _, err := doJSONRequest(waitCtx, a.HTTPClient, a.ID(), http.MethodPost, endpoint, a.headers(creds), map[string]any{}, &resp)
		if err != nil {
			// Per boat-v1.yaml, 503 browser_not_ready is retryable while Chrome boots.
			if status != http.StatusServiceUnavailable || waitCtx.Err() != nil {
				return "", err
			}
		} else {
			streamURL := strings.TrimSpace(resp.DesktopURL)
			if surface == "browser" {
				streamURL = strings.TrimSpace(resp.BrowserURL)
			}
			if streamURL != "" {
				return streamURL, nil
			}
			if !resp.Provisioning {
				return "", fmt.Errorf("boat /%s response returned empty stream URL", surface)
			}
		}
		select {
		case <-waitCtx.Done():
			return "", fmt.Errorf("boat did not prepare %s stream in time: %w", surface, waitCtx.Err())
		case <-time.After(interval):
		}
	}
}

func (a *BoatAdapter) requireKey(creds map[string]string) error {
	if BoatBearerToken(creds) == "" {
		return ErrMissingCredentials
	}
	return nil
}

func (a *BoatAdapter) headers(creds map[string]string) map[string]string {
	hdrs := map[string]string{
		"Authorization": "Bearer " + BoatBearerToken(creds),
	}
	if org := strings.TrimSpace(creds[CredOrg]); org != "" {
		hdrs["X-Boat-Org"] = org
	}
	return hdrs
}

func (a *BoatAdapter) toInstance(sb boatSandbox) protocol.SandboxInstance {
	meta := map[string]string{}
	if sb.IP != "" {
		meta["ip"] = sb.IP
	}
	if sb.SSHEndpoint != "" {
		meta["sshEndpoint"] = sb.SSHEndpoint
	}
	if sb.ArchiveAfter != "" {
		meta["archiveAfter"] = sb.ArchiveAfter
	}
	if sb.State != "" {
		meta["rawState"] = sb.State
	}
	if sb.SnapshotCompletedAt != "" {
		meta["snapshotCompletedAt"] = sb.SnapshotCompletedAt
	}
	if sb.SnapshotVerifiedAt != "" {
		meta["snapshotVerifiedAt"] = sb.SnapshotVerifiedAt
	}
	if sb.Visibility != "" {
		meta["visibility"] = sb.Visibility
	}
	if sb.Access != "" {
		meta["access"] = sb.Access
	}
	if sb.Team != nil && sb.Team.ID != "" {
		meta["teamId"] = sb.Team.ID
	}
	if len(meta) == 0 {
		meta = nil
	}
	return protocol.SandboxInstance{
		ID:           sb.ID,
		ProviderID:   protocol.SandboxProviderBoat,
		Name:         sb.Name,
		State:        normalizeBoatState(sb.State),
		Size:         sb.Type,
		Platform:     "linux",
		Arch:         "amd64",
		WorkDir:      "/home/user",
		DesktopURL:   sb.DesktopURL,
		HTTPURL:      sb.URL,
		Labels:       cloneStringMap(sb.Labels),
		ProviderMeta: meta,
		LastError:    sb.Error,
		CreatedAt:    parseTimeRFC3339(sb.CreatedAt),
		UpdatedAt:    parseTimeRFC3339(sb.UpdatedAt),
	}
}

func (a *BoatAdapter) toSnapshot(s boatSavedSnapshot) protocol.SandboxSnapshot {
	id := strings.TrimSpace(s.SnapshotID)
	if id == "" {
		id = s.Name
	}
	return protocol.SandboxSnapshot{
		ID:         id,
		ProviderID: protocol.SandboxProviderBoat,
		SandboxID:  s.SourceSandboxID,
		Name:       s.Name,
		SizeBytes:  s.SizeBytes,
		Status:     s.Status,
		CreatedAt:  parseTimeRFC3339(s.CreatedAt),
	}
}

func normalizeBoatState(state string) string {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "init", "provisioning", "provisioned", "cloning", "resuming", "forking":
		return StateStarting
	case "ready", "idle", "running":
		return StateRunning
	case "archiving", "stopping":
		return StateStopping
	case "archived", "stopped":
		return StateStopped
	case "cancelled":
		return StateDeleted
	case "error":
		return StateError
	default:
		if state == "" {
			return StateStarting
		}
		return strings.ToLower(strings.TrimSpace(state))
	}
}

func truncateBoatName(name string) string {
	name = strings.TrimSpace(name)
	if len(name) > 120 {
		return name[:120]
	}
	return name
}

func sanitizeBoatLabels(labels map[string]string) map[string]string {
	if len(labels) == 0 {
		return nil
	}
	out := make(map[string]string, len(labels))
	for k, v := range labels {
		k = strings.TrimSpace(k)
		if len(k) == 0 || len(k) > 63 || len(out) >= 20 {
			continue
		}
		if len(v) > 256 {
			v = v[:256]
		}
		out[k] = v
	}
	return out
}

func sanitizeBoatSnapshotName(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	var b strings.Builder
	lastDash := false
	for i := 0; i < len(name) && b.Len() < 63; i++ {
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

// --- Boat Public API v1 wire types (verified against boat-v1.yaml) ---

type boatMeResponse struct {
	OK   bool   `json:"ok"`
	Type string `json:"type"`
	User struct {
		ID            string `json:"id"`
		Login         string `json:"login"`
		Email         string `json:"email"`
		DisplayName   string `json:"displayName"`
		AccountStatus string `json:"accountStatus"`
	} `json:"user"`
}

type boatPageInfo struct {
	NextCursor *string `json:"nextCursor"`
	HasMore    bool    `json:"hasMore"`
	Limit      int     `json:"limit"`
}

type boatTeam struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type boatSandbox struct {
	ID                  string            `json:"id"`
	Name                string            `json:"name"`
	State               string            `json:"state"`
	Error               string            `json:"error"`
	Labels              map[string]string `json:"labels"`
	Type                string            `json:"type"`
	VCPU                int               `json:"vcpu"`
	MemoryGB            int               `json:"memoryGB"`
	URL                 string            `json:"url"`
	IP                  string            `json:"ip"`
	SSHEndpoint         string            `json:"sshEndpoint"`
	CreatedAt           string            `json:"createdAt"`
	UpdatedAt           string            `json:"updatedAt"`
	ArchiveAfter        string            `json:"archiveAfter"`
	TTLSeconds          *int              `json:"ttlSeconds"`
	DesktopAvailable    bool              `json:"desktopAvailable"`
	DesktopURL          string            `json:"desktopUrl"`
	SnapshotAvailable   bool              `json:"snapshotAvailable"`
	SnapshotCompletedAt string            `json:"snapshotCompletedAt"`
	SnapshotVerifiedAt  string            `json:"snapshotVerifiedAt"`
	Visibility          string            `json:"visibility"`
	Access              string            `json:"access"` // owner | use | view
	Team                *boatTeam         `json:"team"`
}

type boatCreateSandboxRequest struct {
	Type       string            `json:"type,omitempty"`
	TTLSeconds *int              `json:"ttlSeconds,omitempty"`
	Labels     map[string]string `json:"labels,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	Name       string            `json:"name,omitempty"`
	From       string            `json:"from,omitempty"`
	NoEnv      bool              `json:"noEnv,omitempty"`
	Visibility string            `json:"visibility,omitempty"`
	Monitoring *bool             `json:"monitoring,omitempty"`
	Snapshots  *bool             `json:"snapshots,omitempty"`
}

type boatResumeRequest struct {
	TTLSeconds   *int `json:"ttlSeconds,omitempty"`
	NoEnv        bool `json:"noEnv,omitempty"`
	FreshMachine bool `json:"freshMachine,omitempty"`
}

type boatCreateSandboxResponse struct {
	OK         bool        `json:"ok"`
	Type       string      `json:"type"`
	Status     string      `json:"status"`
	TTLSeconds *int        `json:"ttlSeconds"`
	Sandbox    boatSandbox `json:"sandbox"`
}

type boatSandboxListResponse struct {
	OK        bool          `json:"ok"`
	Type      string        `json:"type"`
	Sandboxes []boatSandbox `json:"sandboxes"`
	PageInfo  *boatPageInfo `json:"pageInfo,omitempty"`
}

type boatSandboxInfoResponse struct {
	OK      bool        `json:"ok"`
	Type    string      `json:"type"`
	Sandbox boatSandbox `json:"sandbox"`
}

type boatUpdateSandboxRequest struct {
	Name       string `json:"name,omitempty"`
	TTLSeconds *int   `json:"ttlSeconds,omitempty"`
	ExtendOnly bool   `json:"extendOnly,omitempty"`
}

type boatStopRequest struct {
	Force bool `json:"force,omitempty"`
}

type boatForkRequest struct {
	Labels     map[string]string `json:"labels,omitempty"`
	NoEnv      bool              `json:"noEnv,omitempty"`
	Monitoring *bool             `json:"monitoring,omitempty"`
	TTLSeconds *int              `json:"ttlSeconds,omitempty"`
}

type boatSandboxActionResponse struct {
	OK      bool         `json:"ok"`
	Type    string       `json:"type"`
	ID      string       `json:"id"`
	Status  string       `json:"status"`
	Sandbox *boatSandbox `json:"sandbox,omitempty"`
}

type boatCommandRequest struct {
	Command        string            `json:"command"`
	Cwd            string            `json:"cwd,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	TimeoutSeconds int               `json:"timeoutSeconds,omitempty"`
	Detached       bool              `json:"detached,omitempty"`
	Stream         bool              `json:"stream,omitempty"`
}

type boatCommandUnionResponse struct {
	OK        bool   `json:"ok"`
	Type      string `json:"type"`
	Success   bool   `json:"success"`
	CommandID string `json:"commandId"`
	ProcessID int    `json:"processId"`
	PID       int    `json:"pid"`
	ExitCode  *int   `json:"exitCode"`
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	TimedOut  bool   `json:"timedOut"`
}

type boatFileWriteRequest struct {
	Path     string `json:"path"`
	Content  string `json:"content"`
	Encoding string `json:"encoding,omitempty"`
}

type boatFileReadResponse struct {
	OK       bool   `json:"ok"`
	Encoding string `json:"encoding"`
	Content  string `json:"content"`
}

type boatFileURLRequest struct {
	Path       string `json:"path"`
	TTLSeconds int    `json:"ttlSeconds,omitempty"`
}

type boatFileURLResponse struct {
	OK        bool   `json:"ok"`
	Type      string `json:"type"`
	URL       string `json:"url"`
	Method    string `json:"method"`
	Path      string `json:"path"`
	ExpiresAt string `json:"expiresAt"`
}

type boatHostPortRequest struct {
	Port      int    `json:"port"`
	Public    bool   `json:"public,omitempty"`
	Localhost bool   `json:"localhost,omitempty"`
	Title     string `json:"title,omitempty"`
}

type boatHostPortResponse struct {
	OK          bool   `json:"ok"`
	Type        string `json:"type"`
	Success     bool   `json:"success"`
	Port        int    `json:"port"`
	URL         string `json:"url"`
	IsProtected bool   `json:"isProtected"`
	Access      string `json:"access"`
	Localhost   bool   `json:"localhost"`
}

type boatSSHKeyRequest struct {
	Key string `json:"key"`
}

type boatSSHKeyResponse struct {
	OK          bool   `json:"ok"`
	Type        string `json:"type"`
	Success     bool   `json:"success"`
	MachineIP   string `json:"machineIp"`
	SSHUser     string `json:"sshUser"`
	SSHEndpoint string `json:"sshEndpoint"`
	HostKey     string `json:"hostKey"`
}

type boatStreamResponse struct {
	OK           bool   `json:"ok"`
	Type         string `json:"type"`
	Success      bool   `json:"success"`
	DesktopURL   string `json:"desktopUrl"`
	BrowserURL   string `json:"browserUrl"`
	Provisioning bool   `json:"provisioning"`
}

type boatSavedSnapshotGetResponse struct {
	OK       bool              `json:"ok"`
	Type     string            `json:"type"`
	Snapshot boatSavedSnapshot `json:"snapshot"`
}

type boatSavedSnapshot struct {
	Name            string `json:"name"`
	Status          string `json:"status"`
	Error           string `json:"error,omitempty"`
	SourceSandboxID string `json:"sourceSandboxId"`
	SnapshotID      string `json:"snapshotId,omitempty"`
	Type            string `json:"type,omitempty"`
	SizeBytes       int64  `json:"sizeBytes,omitempty"`
	CreatedAt       string `json:"createdAt"`
}

type boatSavedSnapshotSaveRequest struct {
	SandboxID string `json:"sandboxId"`
	Name      string `json:"name"`
}

type boatSavedSnapshotSavingResponse struct {
	OK       bool              `json:"ok"`
	Type     string            `json:"type"`
	Status   string            `json:"status"`
	Snapshot boatSavedSnapshot `json:"snapshot"`
}

type boatSavedSnapshotListResponse struct {
	OK        bool                `json:"ok"`
	Type      string              `json:"type"`
	Snapshots []boatSavedSnapshot `json:"snapshots"`
}
