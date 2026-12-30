package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

// InstaBoxAdapter uses the API described at https://api.instabox.sh/v1/openapi.json.
type InstaBoxAdapter struct {
	BaseURL    string
	HTTPClient *http.Client
}

func NewInstaBoxAdapter() *InstaBoxAdapter {
	return &InstaBoxAdapter{
		BaseURL: "https://api.instabox.sh/v1",
		HTTPClient: &http.Client{
			Timeout: 11 * time.Minute,
			// Never forward an API key or an upload to a redirect target.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func (*InstaBoxAdapter) ID() protocol.SandboxProviderID { return protocol.SandboxProviderInstaBox }

func instaBoxSizes() []protocol.SandboxSizeSpec {
	return []protocol.SandboxSizeSpec{
		{ID: "small", Label: "Small", VCPU: 2, MemoryMB: 4096},
		{ID: "default", Label: "Default", VCPU: 4, MemoryMB: 8192, Default: true},
		{ID: "large", Label: "Large", VCPU: 8, MemoryMB: 16384},
		{ID: "xlarge", Label: "XLarge", VCPU: 16, MemoryMB: 32768},
	}
}

func (a *InstaBoxAdapter) Info() protocol.SandboxProviderInfo {
	return protocol.SandboxProviderInfo{
		ID: a.ID(), Name: "InstaBox", Available: true,
		Description: "Create Linux machines with an InstaBox API key. Use the default size on the free plan.",
		DocsURL:     "https://instabox.sh/docs",
		Capabilities: protocol.SandboxCapabilities{
			RequiresAPIKey: true, SupportsStopResume: true, SupportsPortProxy: true,
			SupportsSnapshots: true, SupportsFork: true, SupportsDesktopURL: true, SupportsBrowserURL: true, SupportsSSH: true,
			Sizes: instaBoxSizes(),
		},
		CredentialFields: []protocol.SandboxCredentialField{
			{Key: CredAPIKey, Label: "API key", EnvVar: "INSTABOX_API_KEY", Secret: true, Required: true, Placeholder: "ibk_…"},
		},
	}
}

// Only use canonical IDs. Names are reusable and must never target a different
// machine after a delete and recreate.
var instaBoxID = regexp.MustCompile(`^m_[a-z2-7]{26}$`)
var instaBoxNameSeparator = regexp.MustCompile(`[^a-z0-9]+`)

func (a *InstaBoxAdapter) request(ctx context.Context, creds map[string]string, method, path string, headers map[string]string, body, out any) error {
	key := strings.TrimSpace(creds[CredAPIKey])
	if key == "" {
		return ErrMissingCredentials
	}
	if headers == nil {
		headers = make(map[string]string)
	}
	headers["X-API-Key"] = key
	_, raw, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), method, a.BaseURL+path, headers, body, out)
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		// A provider response may echo a command, credentials or environment.
		apiErr.Body = ""
		apiErr.Message = http.StatusText(apiErr.StatusCode)
		if strings.Contains(apiErr.Code, key) || strings.ContainsAny(apiErr.Code, " \r\n") {
			apiErr.Code = ""
		}
	}
	if err == nil && out != nil && len(bytes.TrimSpace(raw)) == 0 {
		return errors.New("empty InstaBox response")
	}
	return err
}

func (a *InstaBoxAdapter) ValidateCredentials(ctx context.Context, creds map[string]string) (protocol.SandboxCredentialStatus, error) {
	status := protocol.SandboxCredentialStatus{AuthMethod: "api_key", MaskedHint: MaskSecret(creds[CredAPIKey]), CheckedAt: timePtr(time.Now().UTC())}
	var page instaBoxPage
	err := a.request(ctx, creds, http.MethodGet, "/machines?limit=1", nil, nil, &page)
	if err == nil && page.Machines == nil {
		err = errors.New("invalid InstaBox machine list")
	}
	status.Valid = boolPtr(err == nil)
	status.Configured = err == nil
	if err != nil {
		status.Error = err.Error()
	}
	return status, err
}

type instaBoxMachine struct {
	ID, Name, State      string
	Template             struct{ ID string }
	Spec                 struct{ VCPUs, MemMiB int }
	Runtime              *struct{ Ready bool }
	Metadata             map[string]string
	LastError            struct{ Code string }
	CreatedAt, UpdatedAt time.Time
}

func (m instaBoxMachine) instance() (protocol.SandboxInstance, error) {
	if !instaBoxID.MatchString(m.ID) {
		return protocol.SandboxInstance{}, errors.New("invalid InstaBox machine ID")
	}
	inst := protocol.SandboxInstance{
		ID: m.ID, Name: m.Name, ProviderID: protocol.SandboxProviderInstaBox,
		Platform: "linux", WorkDir: "/data/home", Labels: m.Metadata, Image: m.Template.ID,
		CreatedAt: m.CreatedAt, UpdatedAt: m.UpdatedAt, LastError: m.LastError.Code,
	}
	for _, size := range instaBoxSizes() {
		if m.Spec.VCPUs == size.VCPU && m.Spec.MemMiB == size.MemoryMB {
			inst.Size = size.ID
		}
	}
	switch m.State {
	case "creating", "starting", "resuming":
		inst.State = StateStarting
	case "running":
		inst.State = StateRunning
		if m.Runtime != nil && !m.Runtime.Ready {
			inst.State = StateStarting
		}
	case "stopping", "suspending", "deleting":
		inst.State = StateStopping
	case "stopped", "suspended":
		inst.State = StateStopped
	case "deleted":
		inst.State = StateDeleted
	case "error":
		inst.State = StateError
	default:
		return protocol.SandboxInstance{}, errors.New("unknown InstaBox machine state")
	}
	return inst, nil
}

type instaBoxPage struct {
	Machines   []instaBoxMachine
	NextCursor string
}

func (a *InstaBoxAdapter) List(ctx context.Context, creds map[string]string) ([]protocol.SandboxInstance, error) {
	var instances []protocol.SandboxInstance
	seen := make(map[string]bool)
	const managed = "/machines?limit=100&metadata=" + LabelManaged + ":true"
	path := managed
	for {
		var page instaBoxPage
		if err := a.request(ctx, creds, http.MethodGet, path, nil, nil, &page); err != nil {
			return nil, err
		}
		if page.Machines == nil {
			return nil, errors.New("invalid InstaBox machine list")
		}
		for _, m := range page.Machines {
			inst, err := m.instance()
			if err != nil {
				return nil, err
			}
			instances = append(instances, inst)
		}
		if page.NextCursor == "" {
			return instances, nil
		}
		if seen[page.NextCursor] {
			return nil, errors.New("repeated InstaBox cursor")
		}
		seen[page.NextCursor] = true
		path = managed + "&cursor=" + url.QueryEscape(page.NextCursor)
	}
}

func (a *InstaBoxAdapter) Get(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	if !instaBoxID.MatchString(id) {
		return protocol.SandboxInstance{}, errors.New("invalid InstaBox machine ID")
	}
	var m instaBoxMachine
	if err := a.request(ctx, creds, http.MethodGet, "/machines/"+id, nil, nil, &m); err != nil {
		return protocol.SandboxInstance{}, err
	}
	if m.ID != id {
		return protocol.SandboxInstance{}, errors.New("unexpected InstaBox machine ID")
	}
	return m.instance()
}

type instaBoxOperation struct {
	ID, MachineID, State string
	Machine              *instaBoxMachine
	Error                struct{ Code string }
}

func (a *InstaBoxAdapter) Create(ctx context.Context, creds map[string]string, p protocol.SandboxCreateParams) (protocol.SandboxInstance, error) {
	name := strings.Trim(instaBoxNameSeparator.ReplaceAllString(strings.ToLower(p.Name), "-"), "-")
	// Retry reuses Nova's LaunchID after deleting the failed attempt's VM.
	// Give each create attempt its own key so the API cannot replay that deleted VM.
	requestID := uuid.NewString()
	if p.Ephemeral && name != "" {
		name = strings.TrimRight(name[:min(len(name), 54)], "-") + "-" + requestID[:8]
	}
	if len(name) > 63 || p.Name != "" && name == "" {
		return protocol.SandboxInstance{}, errors.New("InstaBox names need letters or digits and at most 63 characters")
	}
	labels := mergeLabels(p.Labels)
	body := map[string]any{"name": name, "metadata": labels}
	if p.SnapshotID != "" {
		if !ibSnapshotID.MatchString(p.SnapshotID) {
			return protocol.SandboxInstance{}, errors.New("invalid InstaBox snapshot ID")
		}
		if p.Image != "" {
			return protocol.SandboxInstance{}, errors.New("choose an InstaBox template or snapshot")
		}
		body["snapshotId"] = p.SnapshotID
	} else {
		template := strings.TrimSpace(p.Image)
		if template == "" {
			template = "agent-browser"
		}
		body["templateId"] = template
	}
	if len(p.Env) > 0 {
		body["env"] = p.Env
	}
	if p.Size != "" && p.Size != "default" {
		for _, size := range instaBoxSizes() {
			if size.ID == p.Size {
				body["vcpus"], body["memMiB"] = size.VCPU, size.MemoryMB
			}
		}
		if body["vcpus"] == nil {
			return protocol.SandboxInstance{}, errors.New("invalid InstaBox size")
		}
	}
	inst, err := a.createMachine(ctx, creds, "/machines", requestID, body)
	inst.Name, inst.Labels, inst.Size, inst.SnapshotID = name, labels, p.Size, p.SnapshotID
	return inst, err
}

func (a *InstaBoxAdapter) createMachine(ctx context.Context, creds map[string]string, path, requestID string, body map[string]any) (protocol.SandboxInstance, error) {
	var op instaBoxOperation
	if err := a.request(ctx, creds, http.MethodPost, path, map[string]string{"Idempotency-Key": requestID}, body, &op); err != nil {
		return protocol.SandboxInstance{}, err
	}
	if !instaBoxID.MatchString(op.MachineID) {
		return protocol.SandboxInstance{}, errors.New("invalid InstaBox create response")
	}
	// Register the ID immediately so Nova can track and clean up the VM even
	// when its existing waitForSandboxRunning loop times out or is cancelled.
	if op.State == "failed" {
		return protocol.SandboxInstance{}, fmt.Errorf("InstaBox create failed (%s)", op.Error.Code)
	}
	return protocol.SandboxInstance{ID: op.MachineID, ProviderID: a.ID(), State: StateStarting}, nil
}

func (a *InstaBoxAdapter) action(ctx context.Context, creds map[string]string, id, action string) (protocol.SandboxInstance, error) {
	var empty protocol.SandboxInstance
	if !instaBoxID.MatchString(id) {
		return empty, errors.New("invalid InstaBox machine ID")
	}
	method, path := http.MethodPost, "/machines/"+id+"/"+action
	headers := map[string]string{"Idempotency-Key": uuid.NewString()}
	if action == "delete" {
		method, path = http.MethodDelete, "/machines/"+id
		headers["X-Confirm-Delete"] = id
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var op instaBoxOperation
	if err := a.request(ctx, creds, method, path, headers, nil, &op); err != nil {
		return empty, err
	}
	for {
		if op.MachineID != id {
			return empty, errors.New("unexpected InstaBox operation target")
		}
		switch op.State {
		case "failed":
			return empty, fmt.Errorf("InstaBox %s failed (%s)", action, op.Error.Code)
		case "succeeded":
			if action == "delete" {
				return empty, nil
			}
			if op.Machine != nil && op.Machine.ID == id {
				return op.Machine.instance()
			}
			return a.Get(ctx, creds, id)
		case "queued", "running":
			if op.ID == "" || op.ID == "." || op.ID == ".." {
				return empty, errors.New("invalid InstaBox operation ID")
			}
			var next instaBoxOperation
			if err := a.request(ctx, creds, http.MethodGet, "/operations/"+url.PathEscape(op.ID)+"?wait=25s", nil, nil, &next); err != nil {
				return empty, err
			}
			op = next
		default:
			return empty, errors.New("unknown InstaBox operation state")
		}
	}
}

func (a *InstaBoxAdapter) Start(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	// /start also resumes suspended machines. /wake only undoes idle pauses.
	return a.action(ctx, creds, id, "start")
}

func (a *InstaBoxAdapter) Stop(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	return a.action(ctx, creds, id, "stop")
}

func (a *InstaBoxAdapter) Delete(ctx context.Context, creds map[string]string, id string) error {
	_, err := a.action(ctx, creds, id, "delete")
	return err
}
