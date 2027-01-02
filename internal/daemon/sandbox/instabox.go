package sandbox

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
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
		BaseURL: cmp.Or(os.Getenv("NOVA_TEST_INSTABOX_URL"), "https://api.instabox.sh/v1"),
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
			SupportsFork: true, SupportsDesktopURL: true, SupportsBrowserURL: true,
			Sizes: instaBoxSizes(),
		},
		CredentialFields: []protocol.SandboxCredentialField{
			{Key: CredAPIKey, Label: "API key", Description: "Needs the scopes machines:read, machines:write and machines:delete. Desktop and Browser only work with the personal key of the machine's maker.", EnvVar: "INSTABOX_API_KEY", Secret: true, Required: true, Placeholder: "ibk_…"},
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
		explainInstaBoxError(apiErr, raw, key, path)
	}
	if err == nil && out != nil && len(bytes.TrimSpace(raw)) == 0 {
		return errors.New("empty InstaBox response")
	}
	return err
}

// explainInstaBoxError keeps InstaBox's own words, as they say which limit or setting
// is in the way. Those about a command, a file or a port could repeat its secrets.
func explainInstaBoxError(e *APIError, raw []byte, key, path string) {
	var body struct {
		Error struct {
			RequiredScopes []string
			RetryAt        time.Time
		}
	}
	_ = json.Unmarshal(raw, &body)
	if at := body.Error.RetryAt; !at.IsZero() { // More exact than the Retry-After header, which ends at an hour.
		e.RetryAt = at
		if soon := time.Now().Add(5 * time.Second); at.Before(soon) { // The hub's clock may be ahead.
			e.RetryAt = soon
		}
	}
	e.Body = ""
	clean := func(text string) string {
		text = strings.Join(strings.Fields(strings.ReplaceAll(text, key, "…")), " ")
		if r := []rune(text); len(r) > 400 {
			text = string(r[:400]) + "…"
		}
		return text
	}
	if e.Code = clean(e.Code); strings.Contains(e.Code, " ") || strings.Contains(e.Code, "…") {
		e.Code = ""
	}
	path, _, _ = strings.Cut(path, "?")
	secret := strings.HasSuffix(path, "/exec") || strings.HasSuffix(path, "/files") || strings.HasSuffix(path, "/ports")
	switch e.Message = clean(e.Message); {
	case e.Code == "missing_scope" && len(body.Error.RequiredScopes) > 0:
		e.Message = "The InstaBox API key may not do this. Save a key that also has the scope " + clean(strings.Join(body.Error.RequiredScopes, " or ")) + " in Settings > Machines & sandboxes."
	case secret || e.Message == "":
		e.Message = http.StatusText(e.StatusCode)
	}
}

// DeleteFailed reports whether err says that InstaBox has not deleted a machine and
// won't do so later.
func DeleteFailed(err error) bool {
	if _, ok := errors.AsType[*instaBoxFailure](err); ok {
		return true
	}
	e, ok := errors.AsType[*APIError](err)
	return ok && e.Provider == protocol.SandboxProviderInstaBox && e.StatusCode >= 400 && e.StatusCode < 500 && e.StatusCode != http.StatusRequestTimeout
}

// Login implements loginNamer. Each key belongs to one workspace, and InstaBox says
// "not found" about the machines of any other.
func (a *InstaBoxAdapter) Login(ctx context.Context, creds map[string]string) (account, name string, err error) {
	var list struct{ Orgs []struct{ ID, Name string } }
	if err := a.request(ctx, creds, http.MethodGet, "/orgs", nil, nil, &list); err != nil {
		return "", "", err
	}
	if len(list.Orgs) != 1 || list.Orgs[0].ID == "" {
		return "", "", errors.New("the answer doesn't name the one workspace of the API key")
	}
	return list.Orgs[0].ID, cmp.Or(list.Orgs[0].Name, list.Orgs[0].ID), nil
}

// Account implements AccountReader.
func (a *InstaBoxAdapter) Account(ctx context.Context, creds map[string]string) (protocol.SandboxAccount, error) {
	var usage struct {
		AllocatedDiskGiB *int                       // older servers don't say
		Limits           struct{ MaxStoredGiB int } // 0 is no limit
	}
	if err := a.request(ctx, creds, http.MethodGet, "/usage", nil, nil, &usage); err != nil || usage.AllocatedDiskGiB == nil {
		return protocol.SandboxAccount{}, err
	}
	return protocol.SandboxAccount{DiskGiB: *usage.AllocatedDiskGiB, DiskLimitGiB: usage.Limits.MaxStoredGiB}, nil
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
	ID, Name, State string
	Template        struct{ ID string }
	Spec            struct{ VCPUs, MemMiB int }
	Runtime         *struct{ Ready bool }
	Metadata        map[string]string
	LastError       struct{ Code string }
	OperationID     string
	// AutoSuspendAfterSeconds of being idle, InstaBox pauses it. 0 is never.
	AutoSuspendAfterSeconds int
	CreatedAt, UpdatedAt    time.Time
}

func (m instaBoxMachine) instance() (protocol.SandboxInstance, error) {
	if !instaBoxID.MatchString(m.ID) {
		return protocol.SandboxInstance{}, errors.New("invalid InstaBox machine ID")
	}
	inst := protocol.SandboxInstance{
		ID: m.ID, Name: m.Name, ProviderID: protocol.SandboxProviderInstaBox,
		Platform: "linux", Arch: "amd64", WorkDir: "/data/home", Labels: m.Metadata, Image: m.Template.ID,
		CreatedAt: m.CreatedAt, UpdatedAt: m.UpdatedAt, LastError: m.LastError.Code,
		// A key only sees the machines of its own workspace.
		ProviderMeta: map[string]string{"access": "owner", instaBoxState: m.State},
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

// instaBoxState is the key in ProviderMeta of the state as InstaBox calls it.
const instaBoxState = "rawState"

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
	m, err := a.machine(ctx, creds, id)
	if err != nil {
		return protocol.SandboxInstance{}, err
	}
	return m.instance()
}

func (a *InstaBoxAdapter) machine(ctx context.Context, creds map[string]string, id string) (m instaBoxMachine, err error) {
	if !instaBoxID.MatchString(id) {
		return m, errors.New("invalid InstaBox machine ID")
	}
	if err = a.request(ctx, creds, http.MethodGet, "/machines/"+id, nil, nil, &m); err == nil && m.ID != id {
		err = errors.New("unexpected InstaBox machine ID")
	}
	return m, err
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
		return protocol.SandboxInstance{}, fmt.Errorf("%w: a new InstaBox machine from a snapshot", ErrNotSupported)
	}
	body["templateId"] = cmp.Or(strings.TrimSpace(p.Image), "agent-browser")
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
	inst.Name, inst.Labels, inst.Size = name, labels, p.Size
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

// instaBoxOperationWait is how long a call waits for a change to end.
const instaBoxOperationWait = 2 * time.Minute

// errInstaBoxPending says that a change was accepted and hasn't ended yet.
var errInstaBoxPending = errors.New("InstaBox is still working on it")

// act asks for a change of a machine and waits up to wait for its end.
func (a *InstaBoxAdapter) act(ctx context.Context, creds map[string]string, id, action string, wait time.Duration) (protocol.SandboxInstance, error) {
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
	var op instaBoxOperation
	if err := a.request(ctx, creds, method, path, headers, nil, &op); err != nil {
		return empty, err
	}
	for deadline := time.Now().Add(wait); ; {
		if op.MachineID != id {
			return empty, errors.New("unexpected InstaBox operation target")
		}
		switch op.State {
		case "failed":
			return empty, &instaBoxFailure{action, op.Error.Code}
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
			left := time.Until(deadline)
			if left < time.Second {
				return empty, errInstaBoxPending
			}
			var next instaBoxOperation
			path := fmt.Sprintf("/operations/%s?wait=%ds", url.PathEscape(op.ID), int(min(left, 25*time.Second)/time.Second))
			if err := a.request(ctx, creds, http.MethodGet, path, nil, nil, &next); err != nil {
				if _, answered := errors.AsType[*APIError](err); answered { // That is no answer about the machine.
					err = fmt.Errorf("%w (%v)", errInstaBoxPending, err)
				}
				return empty, err
			}
			if next.State == op.State { // Also if the server doesn't wait.
				select {
				case <-time.After(instaBoxPoll):
				case <-ctx.Done():
					return empty, ctx.Err()
				}
			}
			op = next
		default:
			return empty, errors.New("unknown InstaBox operation state")
		}
	}
}

var instaBoxPoll = 500 * time.Millisecond

type instaBoxFailure struct{ action, code string }

func (e *instaBoxFailure) Error() string {
	return fmt.Sprintf("InstaBox %s failed (%s)", e.action, e.code)
}

// settled returns a machine once no change that Nova would collide with is under way.
func (a *InstaBoxAdapter) settled(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	ctx, cancel := context.WithTimeout(ctx, instaBoxOperationWait)
	defer cancel()
	for {
		inst, err := a.Get(ctx, creds, id)
		if err != nil || inst.State != StateStopping {
			return inst, err
		}
		select {
		case <-time.After(instaBoxPoll):
		case <-ctx.Done():
			return inst, fmt.Errorf("InstaBox is still pausing the machine: %w", ctx.Err())
		}
	}
}

// Start goes on with a paused machine, with its programs, or boots a stopped one.
func (a *InstaBoxAdapter) Start(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	inst, err := a.settled(ctx, creds, id)
	switch {
	case err != nil || inst.State == StateRunning || inst.State == StateStarting:
		return inst, err
	case inst.State == StateDeleted:
		return inst, ErrSandboxNotFound
	}
	started, err := a.act(ctx, creds, id, "start", instaBoxOperationWait)
	var failure *instaBoxFailure
	if errors.As(err, &failure) && failure.code == "restore_failed" {
		// Its memory is lost and its files are there. The next start boots it.
		started, err = a.act(ctx, creds, id, "start", instaBoxOperationWait)
	}
	if errors.Is(err, errInstaBoxPending) {
		inst.State = StateStarting
		return inst, nil
	}
	return started, err
}

// StartFresh implements FreshStarter. Stop only pauses, so the old programs come back
// first. Dropping them while paused would also drop what they haven't written yet.
func (a *InstaBoxAdapter) StartFresh(ctx context.Context, creds map[string]string, id string, _ int) (protocol.SandboxInstance, error) {
	inst, err := a.settled(ctx, creds, id)
	if err != nil {
		return inst, err
	}
	if inst.ProviderMeta[instaBoxState] == "suspended" {
		if inst, err = a.Start(ctx, creds, id); err != nil {
			return inst, err
		}
	}
	if inst.State == StateRunning || inst.State == StateStarting {
		if _, err := a.act(ctx, creds, id, "stop", instaBoxOperationWait); err != nil {
			return inst, err
		}
	}
	return a.Start(ctx, creds, id)
}

// instaBoxStopWait is shorter than what a stop by the hub may take.
const instaBoxStopWait = 10 * time.Second

// Stop pauses a machine: its programs go on when it starts again. Unlike one that
// paused itself, it doesn't wake when something asks for one of its ports.
func (a *InstaBoxAdapter) Stop(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	inst, err := a.act(ctx, creds, id, "suspend", instaBoxStopWait)
	var apiErr *APIError
	if err == nil || !errors.Is(err, errInstaBoxPending) && !(errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict) {
		return inst, err
	}
	// It takes longer, or another change came first.
	now, gerr := a.Get(ctx, creds, id)
	if gerr == nil && (now.State == StateStopping || now.State == StateStopped) {
		return now, nil
	}
	return now, cmp.Or(gerr, err)
}

// maxInstaBoxLease is the longest time for which InstaBox keeps a machine awake.
const maxInstaBoxLease = 3600

// MaxLease is the longest time that one KeepAlive gives a machine, or 0 for no limit.
func MaxLease(id protocol.SandboxProviderID) time.Duration {
	if id == protocol.SandboxProviderInstaBox {
		return maxInstaBoxLease * time.Second
	}
	return 0
}

// KeepAlive implements KeepAliver: without more work, the machine pauses itself after
// ttlSeconds. InstaBox does that only some time after the last work or lease, so the
// lease is that much shorter. Taking one would wake a machine, so this asks first.
func (a *InstaBoxAdapter) KeepAlive(ctx context.Context, creds map[string]string, id string, ttlSeconds int) error {
	m, err := a.machine(ctx, creds, id)
	if err != nil {
		return err
	}
	if inst, err := m.instance(); err != nil {
		return err
	} else if inst.State != StateRunning {
		return fmt.Errorf("the InstaBox machine is %s", inst.State)
	}
	path := "/machines/" + id + "/activity-leases/nova"
	lease := min(max(ttlSeconds-m.AutoSuspendAfterSeconds, 30), maxInstaBoxLease)
	take := func() (ends time.Time, err error) {
		var got struct{ ExpiresAt time.Time }
		err = a.request(ctx, creds, http.MethodPut, path, nil, map[string]int{"ttlSeconds": lease}, &got)
		return got.ExpiresAt, err
	}
	ends, err := take()
	if err != nil || lease == maxInstaBoxLease || time.Until(ends) < time.Duration(lease)*time.Second+time.Minute {
		return err
	}
	// The longer one from before still holds. InstaBox's docs don't say whether it may.
	if err = a.request(ctx, creds, http.MethodDelete, path, nil, nil, nil); err == nil {
		_, err = take()
	}
	return err
}

func (a *InstaBoxAdapter) Delete(ctx context.Context, creds map[string]string, id string) error {
	_, err := a.act(ctx, creds, id, "delete", instaBoxOperationWait)
	return err
}
