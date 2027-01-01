// Package sandbox implements BYOA/K cloud and container sandbox provider adapters,
// atomic 0600 file credential storage, headless Linux novad bootstrapping, and
// a unified provider registry for Nova multi-host orchestration.
package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	novaclient "glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
)

const (
	// DefaultNovadPort is the default TCP port novad listens on inside sandboxes.
	DefaultNovadPort = 27480

	// LabelManaged marks sandboxes created or managed by Nova.
	LabelManaged = "glitched-nova.sandbox"

	// Normalized sandbox lifecycle states matching protocol.SandboxInstance.State.
	StateStarting = "starting"
	StateRunning  = "running"
	StateStopping = "stopping"
	StateStopped  = "stopped"
	StateError    = "error"
	StateDeleted  = "deleted"

	// Canonical keys in credential maps passed to adapters and SecretStore.
	CredAPIKey            = "api_key"
	CredBaseURL           = "base_url"
	CredOrg               = "org"
	CredSocketPath        = "socket_path"
	CredAuthMethod        = "auth_method" // "api_key" | "oauth"
	CredAccessToken       = "access_token"
	CredRefreshToken      = "refresh_token"
	CredTokenExpiresAt    = "token_expires_at" // RFC3339 timestamp
	CredOAuthScope        = "oauth_scope"
	CredOAuthLogin        = "oauth_login"
	CredOAuthEmail        = "oauth_email"
	CredOAuthClientID      = "oauth_client_id"
	CredOAuthClientSecret  = "oauth_client_secret"
	CredOAuthRevoked       = "oauth_revoked"
	CredIdentityAssertion  = "oauth_identity_assertion"
	CredAssertionExpiresAt = "oauth_assertion_expires_at" // RFC3339 timestamp
)

var (
	// ErrProviderNotFound indicates an unknown sandbox provider ID.
	ErrProviderNotFound = errors.New("sandbox provider not found")
	// ErrNotSupported indicates an optional capability is not supported by an adapter.
	ErrNotSupported = errors.New("sandbox operation not supported by provider")
	// ErrMissingCredentials indicates required provider credentials are not configured.
	ErrMissingCredentials = errors.New("sandbox provider credentials not configured")
	// ErrSandboxNotFound indicates the requested sandbox does not exist.
	ErrSandboxNotFound = errors.New("sandbox not found")
	// ErrUnauthorized indicates the provider rejected the supplied credentials.
	ErrUnauthorized = errors.New("sandbox provider authentication failed")
)

// EndpointTransport describes how HostManager connects to novad inside a sandbox.
type EndpointTransport string

const (
	EndpointDirect     EndpointTransport = "direct"      // e.g. Docker loopback port 127.0.0.1:<port>
	EndpointHTTPSProxy EndpointTransport = "https_proxy" // e.g. Boat *.on.boat.dev
	EndpointSSHTunnel  EndpointTransport = "ssh_tunnel"  // e.g. Boat /sshkey -> ssh -N -L
)

// SSHEndpointInfo describes an SSH target for tunneling to a loopback-bound novad.
type SSHEndpointInfo struct {
	Host           string `json:"host"`
	Port           int    `json:"port"`
	User           string `json:"user"`
	HostKey        string `json:"hostKey,omitempty"`
	RemotePort     int    `json:"remotePort"`
	PrivateKeyPath string `json:"privateKeyPath,omitempty"`
	PublicKey      string `json:"publicKey,omitempty"`
	Endpoint       string `json:"endpoint,omitempty"`
}

// EndpointInfo describes how HostManager reaches a novad HTTP + WebSocket server
// running inside a sandbox.
type EndpointInfo struct {
	Transport   EndpointTransport `json:"transport"`
	HTTPURL     string            `json:"httpUrl,omitempty"`
	WSURL       string            `json:"wsUrl,omitempty"`
	TokenHeader string            `json:"tokenHeader,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	QueryParams map[string]string `json:"queryParams,omitempty"`
	TLSRequired bool              `json:"tlsRequired,omitempty"`
	SSH         *SSHEndpointInfo  `json:"ssh,omitempty"`
	ExpiresAt   *time.Time        `json:"expiresAt,omitempty"`
	NovadID     string            `json:"-"` // Who novad is there, after a setup. Read in the sandbox.
}

// Adapter is the core interface implemented by every BYOA/K sandbox backend.
type Adapter interface {
	ID() protocol.SandboxProviderID
	Info() protocol.SandboxProviderInfo
	ValidateCredentials(ctx context.Context, creds map[string]string) (protocol.SandboxCredentialStatus, error)
	Create(ctx context.Context, creds map[string]string, params protocol.SandboxCreateParams) (protocol.SandboxInstance, error)
	List(ctx context.Context, creds map[string]string) ([]protocol.SandboxInstance, error)
	Get(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error)
	Start(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error)
	Stop(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error)
	Delete(ctx context.Context, creds map[string]string, id string) error
	Exec(ctx context.Context, creds map[string]string, id string, params protocol.SandboxExecParams) (protocol.SandboxExecResult, error)
	Endpoint(ctx context.Context, creds map[string]string, id string, port int) (EndpointInfo, error)
}

// Forker is an optional interface for providers supporting sandbox cloning/forking.
type Forker interface {
	Fork(ctx context.Context, creds map[string]string, id, name string) (protocol.SandboxInstance, error)
}

// Snapshotter is an optional interface for providers supporting saved disk snapshots.
type Snapshotter interface {
	CreateSnapshot(ctx context.Context, creds map[string]string, sandboxID, name string) (protocol.SandboxSnapshot, error)
	ListSnapshots(ctx context.Context, creds map[string]string) ([]protocol.SandboxSnapshot, error)
}

// SnapshotDeleter is an optional interface for providers supporting deleting saved snapshots.
type SnapshotDeleter interface {
	DeleteSnapshot(ctx context.Context, creds map[string]string, name string) error
}

// KeepAliver is an optional interface for providers whose idle auto-stop timer
// must be explicitly renewed while long-running work or terminals are active.
type KeepAliver interface {
	KeepAlive(ctx context.Context, creds map[string]string, id string, ttlSeconds int) error
}

// AccountReader is an optional interface for providers that tell what the account has
// left or uses.
type AccountReader interface {
	Account(ctx context.Context, creds map[string]string) (protocol.SandboxAccount, error)
}

// StartCounter is an optional interface for providers that allow only so many starts
// a day, or charge for them. Their sandboxes stay up longer, by StartsLeft in Account.
type StartCounter interface {
	AccountReader
	CountsStarts()
}

// TTLStarter is an optional interface for providers whose start/resume
// operation accepts an initial idle auto-stop TTL in seconds. ttlApplied
// reports whether the provider actually accepted ttlSeconds.
type TTLStarter interface {
	StartWithTTL(ctx context.Context, creds map[string]string, id string, ttlSeconds int) (inst protocol.SandboxInstance, ttlApplied bool, err error)
}

// FreshStarter is an optional interface for providers that keep the processes of a
// sandbox across a stop. StartFresh starts one that was just stopped without them, and
// with its files. The provider may still bring back the old machine, see BootID.
type FreshStarter interface {
	StartFresh(ctx context.Context, creds map[string]string, id string, ttlSeconds int) (protocol.SandboxInstance, error)
}

// FileUploader is an optional interface for providers supporting direct file upload.
type FileUploader interface {
	UploadFile(ctx context.Context, creds map[string]string, id, remotePath string, data []byte) error
}

// FileReader is an optional interface for providers supporting direct file download.
type FileReader interface {
	ReadFile(ctx context.Context, creds map[string]string, id, remotePath string) ([]byte, error)
}

// SSHKeyConfigurer is an optional interface for providers supporting SSH key injection.
type SSHKeyConfigurer interface {
	ConfigureSSHKey(ctx context.Context, creds map[string]string, id, publicKey string) (SSHEndpointInfo, error)
}

// DesktopProvider is an optional interface for providers offering a virtual desktop stream URL.
type DesktopProvider interface {
	DesktopURL(ctx context.Context, creds map[string]string, id string) (string, error)
}

// StreamProvider is an optional interface for providers offering interactive
// stream URLs ("desktop" and "browser").
type StreamProvider interface {
	StreamURL(ctx context.Context, creds map[string]string, id, surface string) (string, error)
}

// APIError captures a structured HTTP error response from a sandbox provider API.
type APIError struct {
	Provider   protocol.SandboxProviderID
	StatusCode int
	Code       string
	Message    string
	Body       string
	// Window is which limit on starts a "rate_limited" is about, in the provider's word.
	Window string
	// RetryAt is when the provider takes the same request again, if it says so.
	RetryAt time.Time
	// For a size that the plan doesn't include: the one asked for, or that the sandbox has
	// if Exists, and the price of the plan that has it. Each may be missing.
	Size        string
	Exists      bool
	PlanDollars int
}

func (e *APIError) Error() string {
	if e.Code != "" && e.Message != "" {
		return fmt.Sprintf("%s API error (%d %s): %s", e.Provider, e.StatusCode, e.Code, e.Message)
	}
	if e.Message != "" {
		return fmt.Sprintf("%s API error (%d): %s", e.Provider, e.StatusCode, e.Message)
	}
	if e.Body != "" {
		return fmt.Sprintf("%s API error (%d): %s", e.Provider, e.StatusCode, e.Body)
	}
	return fmt.Sprintf("%s API error (%d)", e.Provider, e.StatusCode)
}

func (e *APIError) Unwrap() error {
	if e.needsBiggerPlan() {
		return nil // The login is fine.
	}
	switch e.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return ErrUnauthorized
	case http.StatusNotFound:
		return ErrSandboxNotFound
	default:
		return nil
	}
}

func defaultHTTPClient() *http.Client {
	return &http.Client{Timeout: 60 * time.Second}
}

func pickHTTPClient(c *http.Client) *http.Client {
	if c != nil {
		return c
	}
	return defaultHTTPClient()
}

func resolveBaseURL(creds map[string]string, override, fallback string) string {
	if v := strings.TrimSpace(creds[CredBaseURL]); v != "" {
		return strings.TrimRight(v, "/")
	}
	if v := strings.TrimSpace(override); v != "" {
		return strings.TrimRight(v, "/")
	}
	return strings.TrimRight(fallback, "/")
}

func doJSONRequest(
	ctx context.Context,
	client *http.Client,
	provider protocol.SandboxProviderID,
	method, fullURL string,
	headers map[string]string,
	reqBody any,
	respOut any,
) (int, []byte, error) {
	var bodyReader io.Reader
	if reqBody != nil {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return 0, nil, fmt.Errorf("marshal %s request: %w", provider, err)
		}
		bodyReader = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
	if err != nil {
		return 0, nil, fmt.Errorf("build %s request: %w", provider, novaclient.HubRequestError(err))
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		if strings.TrimSpace(v) != "" {
			req.Header.Set(k, v)
		}
	}

	resp, err := pickHTTPClient(client).Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("%s %s %s: %w", provider, method, redactURLForError(fullURL), novaclient.HubRequestError(err)) // That has the URL again.
	}
	defer resp.Body.Close()

	// Limit response body reads to 16 MiB to guard against runaway responses.
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return resp.StatusCode, nil, fmt.Errorf("read %s response: %w", provider, err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, raw, withRetryAt(parseAPIError(provider, resp.StatusCode, raw), resp.Header.Get("Retry-After"))
	}

	if respOut != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, respOut); err != nil {
			return resp.StatusCode, raw, fmt.Errorf("decode %s response: %w", provider, err)
		}
	}
	return resp.StatusCode, raw, nil
}

func parseAPIError(provider protocol.SandboxProviderID, status int, raw []byte) error {
	apiErr := &APIError{
		Provider:   provider,
		StatusCode: status,
	}
	var envelope struct {
		Code    string  `json:"code"`
		Message string  `json:"message"`
		Window  string  `json:"window"` // Boat
		Error   any     `json:"error"`
		Plan    float64 `json:"requiredPlanDollars"`
	}
	if err := json.Unmarshal(raw, &envelope); err == nil {
		apiErr.PlanDollars = int(envelope.Plan)
		apiErr.Code = strings.TrimSpace(envelope.Code)
		apiErr.Message = strings.TrimSpace(envelope.Message)
		apiErr.Window = strings.TrimSpace(envelope.Window)
		switch v := envelope.Error.(type) {
		case string:
			if v = strings.TrimSpace(v); apiErr.Message == "" {
				apiErr.Message = v
			} else if apiErr.Code == "" {
				apiErr.Code = v // {"error": "rate_limited", "message": "…"}
			}
		case map[string]any:
			if r, ok := v["reason"].(string); ok && apiErr.Window == "" { // InstaBox
				apiErr.Window = strings.TrimSpace(r)
			}
			if apiErr.Code == "" {
				if c, ok := v["code"].(string); ok {
					apiErr.Code = strings.TrimSpace(c)
				}
			}
			if apiErr.Message == "" {
				if m, ok := v["message"].(string); ok {
					apiErr.Message = strings.TrimSpace(m)
				}
			}
		}
	}
	if apiErr.Message == "" {
		trimmed := strings.TrimSpace(string(raw))
		if len(trimmed) > 512 {
			trimmed = trimmed[:512] + "..."
		}
		apiErr.Body = trimmed
	}
	return apiErr
}

// What Boat says with a 429.
const (
	tooManyStarts = "rate_limited"
	trialIsUsedUp = "trial_compute_limit_reached" // That doesn't pass.
)

const diskIsGone = "snapshot_data_expired" // Boat's 409 when it has deleted a stopped sandbox's disk

func (e *APIError) needsBiggerPlan() bool {
	return e.Code == "machine_class_plan_required" || e.Code == "trial_machine_class_not_allowed"
}

// IsFinal reports whether Explain has all there is to say of a refusal that no wait solves.
func (e *APIError) IsFinal() bool { return e.Code == diskIsGone || e.needsBiggerPlan() }

func (e *APIError) explainPlan(name string) string {
	size := ""
	if e.Size != "" {
		size = fmt.Sprintf(" %q", e.Size)
	}
	plan := "a bigger plan"
	if e.PlanDollars > 0 {
		plan = fmt.Sprintf("the $%d plan or a bigger one", e.PlanDollars)
	}
	if !e.Exists {
		return fmt.Sprintf("Your %s plan doesn't include the sandbox size%s. Choose a smaller size, or move to %s.", name, size, plan)
	}
	// It can also hold more than fits its own size.
	if size != "" {
		size = " It has the size" + size + "."
	}
	return fmt.Sprintf("Your %s plan doesn't include the size that this sandbox needs.%s Move to %s, then try again. Its files are kept.", name, size, plan)
}

// maxRetryAfter is the longest wait in seconds that a provider can ask for.
const maxRetryAfter = 31 * 24 * 60 * 60

// withRetryAt adds to a refusal for a limit when the provider takes the request
// again. Without a word about it, that is in a minute.
func withRetryAt(err error, retryAfter string) error {
	e, ok := errors.AsType[*APIError](err)
	if !ok || e.StatusCode != http.StatusTooManyRequests || e.Code == trialIsUsedUp {
		return err
	}
	wait, perr := strconv.ParseInt(strings.TrimSpace(retryAfter), 10, 64)
	if perr != nil || wait < 0 {
		wait = 60
	}
	least := int64(1)
	if e.Code != tooManyStarts { // Nobody knows when a place is free.
		least = 30
	}
	e.RetryAt = time.Now().Add(time.Duration(min(max(wait, least), maxRetryAfter)) * time.Second)
	return err
}

func redactURLForError(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	u.RawQuery = ""
	u.User = nil
	return u.String()
}

func httpToWSURL(rawHTTPURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawHTTPURL))
	if err != nil || u.Scheme == "" {
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	}
	p := strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(p, "/ws") {
		u.Path = p + "/ws"
	}
	return u.String()
}

func isHTTPSURL(rawURL string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(rawURL)), "https://")
}

func mergeLabels(userLabels map[string]string, extras ...string) map[string]string {
	out := make(map[string]string, len(userLabels)+1+len(extras)/2)
	for k, v := range userLabels {
		if strings.TrimSpace(k) != "" {
			out[k] = v
		}
	}
	out[LabelManaged] = "true"
	for i := 0; i+1 < len(extras); i += 2 {
		if strings.TrimSpace(extras[i]) != "" && strings.TrimSpace(extras[i+1]) != "" {
			out[extras[i]] = extras[i+1]
		}
	}
	return out
}

func commandStringFromExecParams(params protocol.SandboxExecParams) string {
	cmd := strings.TrimSpace(params.Command)
	if cmd == "" && len(params.Argv) > 0 {
		parts := make([]string, len(params.Argv))
		for i, arg := range params.Argv {
			parts[i] = shellQuote(arg)
		}
		cmd = strings.Join(parts, " ")
	}
	return cmd
}

func isValidEnvKey(key string) bool {
	if key == "" {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		if i == 0 {
			if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_') {
				return false
			}
		} else {
			if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_') {
				return false
			}
		}
	}
	return true
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func parseTimeRFC3339(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC()
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC()
	}
	return time.Time{}
}

func boolPtr(v bool) *bool { return &v }

func timePtr(t time.Time) *time.Time { return &t }

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// Explain says in words why the provider refused, or "" when only its own
// message can tell. A time in it is a protocol.UTCMinute. retry
// reports whether the same request may work later.
func (e *APIError) Explain() (text string, retry bool) {
	why := e.Message
	if why == "" {
		why = e.Error()
	}
	name := protocol.SandboxProviderShortName(e.Provider)
	code := strings.ToLower(e.Code)
	switch {
	case code == diskIsGone:
		return fmt.Sprintf("%s has deleted the saved disk of this sandbox, so it can't start again. The chats that the hub knows are kept. Start a new sandbox to go on.", name), false
	case e.needsBiggerPlan():
		return e.explainPlan(name), false
	case e.StatusCode == http.StatusPaymentRequired:
		return fmt.Sprintf("%s refused because of billing or credit: %s", name, why), false
	case code == tooManyStarts && !e.RetryAt.IsZero():
		return fmt.Sprintf("%s allows no more starts until %s.", name, protocol.UTCMinute(e.RetryAt)), true
	case code == "machine_cooldown" && !e.RetryAt.IsZero(): // InstaBox, after the longest run
		return fmt.Sprintf("%s lets this machine rest until %s: %s.", name, protocol.UTCMinute(e.RetryAt), strings.TrimSuffix(why, ".")), true
	case strings.Contains(code, "limit") || strings.Contains(code, "quota") || e.StatusCode == http.StatusTooManyRequests:
		return fmt.Sprintf("%s refused because a limit is reached: %s", name, why), e.StatusCode == http.StatusTooManyRequests && code != trialIsUsedUp
	case e.StatusCode >= 500:
		return fmt.Sprintf("%s has a problem right now (%d): %s", name, e.StatusCode, why), true
	}
	return "", false
}
