package sandbox

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// Registry manages registered BYOA/K sandbox provider adapters and coordinates
// credential resolution from SecretStore with provider lifecycle operations.
type Registry struct {
	mu       sync.RWMutex
	adapters map[protocol.SandboxProviderID]Adapter
	order    []protocol.SandboxProviderID
	secrets  *SecretStore

	// AllowBaseEnvInTests opts in to opportunistic base image / snapshot
	// preparation in Registry.Create during `go test` runs.
	AllowBaseEnvInTests bool
}

// NewRegistry creates a Registry backed by secrets. When adapters are omitted,
// all 5 built-in adapters (boat, docker, daytona, sprites, e2b) are registered.
func NewRegistry(secrets *SecretStore, adapters ...Adapter) *Registry {
	if secrets == nil {
		secrets = NewSecretStore("")
	}
	r := &Registry{
		adapters: make(map[protocol.SandboxProviderID]Adapter),
		secrets:  secrets,
	}
	if len(adapters) == 0 {
		adapters = []Adapter{
			NewBoatAdapter(),
			NewDockerAdapter(),
			NewDaytonaAdapter(),
			NewSpritesAdapter(),
			NewE2BAdapter(),
		}
	}
	for _, a := range adapters {
		if a != nil {
			r.Register(a)
		}
	}
	return r
}

// NewDefaultRegistry creates a Registry with a default SecretStore for dataDir
// and all 5 built-in sandbox adapters registered.
func NewDefaultRegistry(dataDir string) *Registry {
	return NewRegistry(NewSecretStore(dataDir))
}

// Register adds or replaces an adapter in the registry.
func (r *Registry) Register(adapter Adapter) {
	if adapter == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	id := adapter.ID()
	if _, exists := r.adapters[id]; !exists {
		r.order = append(r.order, id)
	}
	r.adapters[id] = adapter
}

// Secrets returns the registry's BYOA/K SecretStore.
func (r *Registry) Secrets() *SecretStore {
	return r.secrets
}

// Adapter returns the registered Adapter for providerID.
func (r *Registry) Adapter(providerID protocol.SandboxProviderID) (Adapter, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	a, ok := r.adapters[providerID]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrProviderNotFound, providerID)
	}
	return a, nil
}

// ListProviders returns metadata for all registered providers merged with their
// redacted SecretStore credential status (never returning raw API keys).
func (r *Registry) ListProviders(ctx context.Context) []protocol.SandboxProviderInfo {
	r.mu.RLock()
	adapters := make([]Adapter, 0, len(r.order))
	for _, id := range r.order {
		if a, ok := r.adapters[id]; ok {
			adapters = append(adapters, a)
		}
	}
	r.mu.RUnlock()

	out := make([]protocol.SandboxProviderInfo, 0, len(adapters))
	for _, a := range adapters {
		info := a.Info()
		status := r.secrets.Status(a.ID())

		// For zero-account local providers (Docker/OrbStack/Colima), probe socket
		// reachability quickly when no explicit credentials are set.
		if !info.Capabilities.RequiresAPIKey && !status.Configured {
			probeCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
			creds, _ := r.secrets.Get(a.ID())
			if probed, err := a.ValidateCredentials(probeCtx, creds); err == nil {
				status = probed
			} else {
				status = probed
				info.Available = false
			}
			cancel()
		}

		info.Credentials = status
		out = append(out, info)
	}
	return out
}

// SetCredentials stores credentials for params.ProviderID and returns the updated
// redacted credential status.
func (r *Registry) SetCredentials(_ context.Context, params protocol.SandboxSetCredentialsParams) (protocol.SandboxCredentialStatus, error) {
	if _, err := r.Adapter(params.ProviderID); err != nil {
		return protocol.SandboxCredentialStatus{}, err
	}
	creds := CredsFromSetParams(params)
	if err := r.secrets.Set(params.ProviderID, creds); err != nil {
		return protocol.SandboxCredentialStatus{}, err
	}
	return r.secrets.Status(params.ProviderID), nil
}

// DeleteCredentials removes stored credentials for providerID.
func (r *Registry) DeleteCredentials(providerID protocol.SandboxProviderID) error {
	if _, err := r.Adapter(providerID); err != nil {
		return err
	}
	return r.secrets.Delete(providerID)
}

// TestCredentials validates supplied credentials (or currently stored credentials
// if none are supplied in params) against the provider without persisting them.
func (r *Registry) TestCredentials(ctx context.Context, params protocol.SandboxTestCredentialsParams) (protocol.SandboxCredentialStatus, error) {
	a, err := r.Adapter(params.ProviderID)
	if err != nil {
		return protocol.SandboxCredentialStatus{}, err
	}
	creds := CredsFromTestParams(params)
	source := "input"
	if len(creds) == 0 {
		stored, gerr := r.secrets.Get(params.ProviderID)
		if gerr != nil {
			return protocol.SandboxCredentialStatus{}, gerr
		}
		creds = stored
		source = r.secrets.Status(params.ProviderID).Source
	}
	status, verr := a.ValidateCredentials(ctx, creds)
	if status.Source == "" {
		status.Source = source
	}
	return status, verr
}

// List returns sandboxes for providerID, or across all configured providers when providerID is empty.
func (r *Registry) List(ctx context.Context, providerID protocol.SandboxProviderID) ([]protocol.SandboxInstance, error) {
	if strings.TrimSpace(string(providerID)) != "" {
		a, creds, err := r.adapterAndCreds(providerID)
		if err != nil {
			return nil, err
		}
		return a.List(ctx, creds)
	}

	r.mu.RLock()
	adapters := make([]Adapter, 0, len(r.order))
	for _, id := range r.order {
		if a, ok := r.adapters[id]; ok {
			adapters = append(adapters, a)
		}
	}
	r.mu.RUnlock()

	var out []protocol.SandboxInstance
	for _, a := range adapters {
		info := a.Info()
		creds, err := r.secrets.Get(a.ID())
		if err != nil {
			continue
		}
		if info.Capabilities.RequiresAPIKey && strings.TrimSpace(creds[CredAPIKey]) == "" {
			continue
		}
		items, lerr := a.List(ctx, creds)
		if lerr != nil {
			continue
		}
		out = append(out, items...)
	}
	return out, nil
}

// Get fetches a single sandbox instance by provider and ID.
func (r *Registry) Get(ctx context.Context, providerID protocol.SandboxProviderID, id string) (protocol.SandboxInstance, error) {
	a, creds, err := r.adapterAndCreds(providerID)
	if err != nil {
		return protocol.SandboxInstance{}, err
	}
	return a.Get(ctx, creds, id)
}

// Create provisions a new sandbox using the selected provider adapter.
// When bootstrap is enabled and no custom image/snapshot is requested, Create
// opportunistically prepares or reuses a credential-free pre-baked Docker base
// image or Boat.dev saved snapshot; any preparation failure logs and falls back
// cleanly to a standard create.
func (r *Registry) Create(ctx context.Context, params protocol.SandboxCreateParams) (protocol.SandboxInstance, error) {
	a, creds, err := r.adapterAndCreds(params.ProviderID)
	if err != nil {
		return protocol.SandboxInstance{}, err
	}
	params = r.prepareBaseEnv(ctx, a, creds, params)
	return a.Create(ctx, creds, params)
}

func (r *Registry) prepareBaseEnv(
	ctx context.Context,
	a Adapter,
	creds map[string]string,
	params protocol.SandboxCreateParams,
) protocol.SandboxCreateParams {
	if params.SkipBootstrap {
		return params
	}
	if testing.Testing() && !r.AllowBaseEnvInTests {
		return params
	}

	allowDownload := !testing.Testing()
	switch adapter := a.(type) {
	case *DockerAdapter:
		if strings.TrimSpace(params.Image) != "" {
			return params
		}
		arch := adapter.detectDaemonArch(ctx, creds)
		novadPath, sqlitePath, fingerprint, err := resolveLocalNovadBundle(ctx, arch, allowDownload)
		if err != nil {
			log.Printf("sandbox: skipping docker base image prep: %v", err)
			return params
		}
		baseTag, err := adapter.EnsureBaseImage(ctx, creds, defaultDockerImage, novadPath, sqlitePath, fingerprint)
		if err != nil {
			log.Printf("sandbox: docker base image prep failed (falling back to %s): %v", defaultDockerImage, err)
			ReportProgress(ctx, "base_image", "Preparing Docker environment", "Falling back to "+defaultDockerImage, "done")
			return params
		}
		params.Image = baseTag
		return params

	case *BoatAdapter:
		if strings.TrimSpace(params.SnapshotID) != "" {
			return params
		}
		novadPath, sqlitePath, fingerprint, err := resolveLocalNovadBundle(ctx, "amd64", allowDownload)
		if err != nil {
			log.Printf("sandbox: skipping boat base snapshot prep: %v", err)
			return params
		}
		snapName, err := adapter.EnsureBaseSnapshot(ctx, creds, params.Size, novadPath, sqlitePath, fingerprint)
		if err != nil {
			log.Printf("sandbox: boat base snapshot prep failed (falling back to fresh VM): %v", err)
			ReportProgress(ctx, "base_snapshot", "Preparing cloud base snapshot", "Falling back to fresh VM", "done")
			return params
		}
		params.SnapshotID = snapName
		return params
	}
	return params
}

// Start starts or resumes a sandbox.
func (r *Registry) Start(ctx context.Context, providerID protocol.SandboxProviderID, id string) (protocol.SandboxInstance, error) {
	a, creds, err := r.adapterAndCreds(providerID)
	if err != nil {
		return protocol.SandboxInstance{}, err
	}
	return a.Start(ctx, creds, id)
}

// Stop stops/archives/pauses a sandbox.
func (r *Registry) Stop(ctx context.Context, providerID protocol.SandboxProviderID, id string) (protocol.SandboxInstance, error) {
	a, creds, err := r.adapterAndCreds(providerID)
	if err != nil {
		return protocol.SandboxInstance{}, err
	}
	return a.Stop(ctx, creds, id)
}

// Delete permanently removes a sandbox.
func (r *Registry) Delete(ctx context.Context, providerID protocol.SandboxProviderID, id string) error {
	a, creds, err := r.adapterAndCreds(providerID)
	if err != nil {
		return err
	}
	return a.Delete(ctx, creds, id)
}

// Fork clones an existing sandbox when the provider implements Forker.
func (r *Registry) Fork(ctx context.Context, providerID protocol.SandboxProviderID, id, name string) (protocol.SandboxInstance, error) {
	a, creds, err := r.adapterAndCreds(providerID)
	if err != nil {
		return protocol.SandboxInstance{}, err
	}
	forker, ok := a.(Forker)
	if !ok {
		return protocol.SandboxInstance{}, fmt.Errorf("%w: %s does not support fork", ErrNotSupported, providerID)
	}
	return forker.Fork(ctx, creds, id, name)
}

// CreateSnapshot saves a named snapshot when the provider implements Snapshotter.
func (r *Registry) CreateSnapshot(ctx context.Context, providerID protocol.SandboxProviderID, sandboxID, name string) (protocol.SandboxSnapshot, error) {
	a, creds, err := r.adapterAndCreds(providerID)
	if err != nil {
		return protocol.SandboxSnapshot{}, err
	}
	snapper, ok := a.(Snapshotter)
	if !ok {
		return protocol.SandboxSnapshot{}, fmt.Errorf("%w: %s does not support snapshots", ErrNotSupported, providerID)
	}
	return snapper.CreateSnapshot(ctx, creds, sandboxID, name)
}

// ListSnapshots lists saved snapshots for providerID (or across all snapshot-capable configured providers).
func (r *Registry) ListSnapshots(ctx context.Context, providerID protocol.SandboxProviderID) ([]protocol.SandboxSnapshot, error) {
	if strings.TrimSpace(string(providerID)) != "" {
		a, creds, err := r.adapterAndCreds(providerID)
		if err != nil {
			return nil, err
		}
		snapper, ok := a.(Snapshotter)
		if !ok {
			return nil, fmt.Errorf("%w: %s does not support snapshots", ErrNotSupported, providerID)
		}
		return snapper.ListSnapshots(ctx, creds)
	}

	r.mu.RLock()
	adapters := make([]Adapter, 0, len(r.order))
	for _, id := range r.order {
		if a, ok := r.adapters[id]; ok {
			adapters = append(adapters, a)
		}
	}
	r.mu.RUnlock()

	var out []protocol.SandboxSnapshot
	for _, a := range adapters {
		snapper, ok := a.(Snapshotter)
		if !ok {
			continue
		}
		creds, err := r.secrets.Get(a.ID())
		if err != nil {
			continue
		}
		if a.Info().Capabilities.RequiresAPIKey && strings.TrimSpace(creds[CredAPIKey]) == "" {
			continue
		}
		snaps, serr := snapper.ListSnapshots(ctx, creds)
		if serr != nil {
			continue
		}
		out = append(out, snaps...)
	}
	return out, nil
}

// Exec executes a command inside a sandbox.
func (r *Registry) Exec(ctx context.Context, providerID protocol.SandboxProviderID, id string, params protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
	a, creds, err := r.adapterAndCreds(providerID)
	if err != nil {
		return protocol.SandboxExecResult{}, err
	}
	return a.Exec(ctx, creds, id, params)
}

// EnsureEndpoint resolves the HTTP/WS or SSH connection endpoint for port on the sandbox.
func (r *Registry) EnsureEndpoint(ctx context.Context, providerID protocol.SandboxProviderID, id string, port int) (EndpointInfo, error) {
	a, creds, err := r.adapterAndCreds(providerID)
	if err != nil {
		return EndpointInfo{}, err
	}
	return a.Endpoint(ctx, creds, id, port)
}

func (r *Registry) adapterAndCreds(providerID protocol.SandboxProviderID) (Adapter, map[string]string, error) {
	a, err := r.Adapter(providerID)
	if err != nil {
		return nil, nil, err
	}
	creds, err := r.secrets.Get(providerID)
	if err != nil {
		return nil, nil, err
	}
	if a.Info().Capabilities.RequiresAPIKey && strings.TrimSpace(creds[CredAPIKey]) == "" {
		return nil, nil, fmt.Errorf("%w for %s", ErrMissingCredentials, providerID)
	}
	return a, creds, nil
}
