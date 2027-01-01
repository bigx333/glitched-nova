package sandbox

import (
	"context"
	"errors"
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
	mu         sync.RWMutex
	adapters   map[protocol.SandboxProviderID]Adapter
	order      []protocol.SandboxProviderID
	secrets    *SecretStore
	boatOAuth  *BoatOAuthManager
	lastLogins sync.Map // knownLogin by provider

	// credsChanges counts the saves and removals of each provider's login, so
	// that a slow check can't undo a later one. credsMu guards it and the write.
	credsMu      sync.Mutex
	credsChanges map[protocol.SandboxProviderID]int

	// Logins keeps which login each sandbox was made with. Nil skips the check.
	Logins LoginRecords

	// GetPreferences supplies the hub's choices for new sandboxes, if any.
	GetPreferences func(context.Context) (protocol.AppPreferences, error)

	// AllowBaseEnvInTests opts in to opportunistic base image / snapshot
	// preparation in Registry.Create during `go test` runs.
	AllowBaseEnvInTests bool
}

// NewRegistry creates a Registry backed by secrets. When adapters are omitted,
// the built-in adapters (boat, docker) are registered.
func NewRegistry(secrets *SecretStore, adapters ...Adapter) *Registry {
	if secrets == nil {
		secrets = NewSecretStore("")
	}
	r := &Registry{
		adapters:  make(map[protocol.SandboxProviderID]Adapter),
		secrets:   secrets,
		boatOAuth: NewBoatOAuthManager(secrets),

		credsChanges: map[protocol.SandboxProviderID]int{},
	}
	if len(adapters) == 0 {
		adapters = []Adapter{
			NewBoatAdapter(),
			NewDockerAdapter(),
			NewInstaBoxAdapter(),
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
// and the built-in sandbox adapters (boat, docker) registered.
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

// BoatOAuth returns the registry's Boat.dev OAuth2 + PKCE manager.
func (r *Registry) BoatOAuth() *BoatOAuthManager {
	return r.boatOAuth
}

// ResolvedCreds returns provider credentials with Boat OAuth tokens refreshed
// automatically when near expiry.
func (r *Registry) ResolvedCreds(ctx context.Context, providerID protocol.SandboxProviderID) (map[string]string, error) {
	_, creds, err := r.adapterAndCreds(ctx, providerID)
	return creds, err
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
		if !info.Capabilities.RequiresAPIKey && !info.Capabilities.SupportsOAuth && !status.Configured {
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

		if a.ID() == protocol.SandboxProviderBoat && r.boatOAuth != nil {
			bst := r.boatOAuth.Status()
			status.OAuthPending = bst.Pending
			status.OAuthFlowID = bst.FlowID
			if !bst.Pending && !status.Configured {
				status.OAuthError = bst.LastError
			}
		}

		info.Credentials = status
		out = append(out, info)
	}
	return out
}

// SetCredentials stores credentials or provider settings for params.ProviderID
// and returns the updated redacted credential status. It asks the provider first, and
// stores none that it refuses. If it can't be asked, the status says so in Error.
func (r *Registry) SetCredentials(ctx context.Context, params protocol.SandboxSetCredentialsParams) (protocol.SandboxCredentialStatus, error) {
	a, err := r.Adapter(params.ProviderID)
	if err != nil {
		return protocol.SandboxCredentialStatus{}, err
	}
	creds := CredsFromSetParams(params)
	if params.ProviderID == protocol.SandboxProviderInstaBox {
		if strings.TrimSpace(params.APIKey) == "" {
			return protocol.SandboxCredentialStatus{}, ErrMissingCredentials
		}
		creds = map[string]string{CredAPIKey: strings.TrimSpace(params.APIKey)}
	}
	if params.ProviderID == protocol.SandboxProviderBoat {
		// Boat uses OAuth/claim auth exclusively; never persist static API keys.
		// Serialize against token rotation and flow registration so origin
		// changes atomically invalidate pending/in-flight flows and sessions.
		delete(creds, CredAPIKey)
		applyBoat := func(cancelFlows func()) error {
			existing, _ := r.secrets.Get(protocol.SandboxProviderBoat)
			merged := cloneStringMap(existing)
			if merged == nil {
				merged = make(map[string]string, len(creds))
			}
			delete(merged, CredAPIKey)
			if strings.TrimSpace(params.BaseURL) != "" {
				merged[CredBaseURL] = strings.TrimSpace(params.BaseURL)
			} else {
				delete(merged, CredBaseURL)
			}
			if boatOriginFromBaseURL(existing[CredBaseURL]) != boatOriginFromBaseURL(merged[CredBaseURL]) {
				if cancelFlows != nil {
					cancelFlows()
				}
				for _, k := range []string{
					CredAccessToken,
					CredRefreshToken,
					CredTokenExpiresAt,
					CredIdentityAssertion,
					CredAssertionExpiresAt,
					CredOAuthScope,
					CredOAuthLogin,
					CredOAuthEmail,
					CredOAuthRevoked,
					CredAuthMethod,
				} {
					delete(merged, k)
				}
			}
			// An organization that isn't mentioned stays: it pays.
			if org, ok := params.Extra[CredOrg]; ok {
				if org = strings.TrimSpace(org); org != "" {
					merged[CredOrg] = org
				} else {
					delete(merged, CredOrg)
				}
			}
			for k, v := range creds {
				if k == CredOAuthClientID || k == CredOAuthClientSecret {
					merged[k] = v
				}
			}
			return r.secrets.Set(params.ProviderID, merged)
		}
		var serr error
		if r.boatOAuth != nil {
			serr = r.boatOAuth.WithCredsLock(applyBoat)
		} else {
			serr = applyBoat(nil)
		}
		if serr != nil {
			return protocol.SandboxCredentialStatus{}, serr
		}
		return r.secrets.Status(params.ProviderID), nil
	}
	r.credsMu.Lock()
	r.credsChanges[params.ProviderID]++
	change := r.credsChanges[params.ProviderID]
	r.credsMu.Unlock()
	var checked protocol.SandboxCredentialStatus
	var unchecked error
	if len(creds) > 0 { // Without any, the provider's defaults apply.
		checkCtx, cancel := context.WithTimeout(ctx, credentialCheckTime)
		defer cancel()
		checked, unchecked = a.ValidateCredentials(checkCtx, creds)
		if err := ctx.Err(); err != nil { // Nobody would see that it wasn't checked.
			return protocol.SandboxCredentialStatus{}, err
		}
		if errors.Is(unchecked, ErrUnauthorized) {
			return protocol.SandboxCredentialStatus{}, fmt.Errorf("%s refused it, so it was not saved: %w", a.Info().Name, unchecked)
		}
	}
	r.credsMu.Lock()
	defer r.credsMu.Unlock()
	if r.credsChanges[params.ProviderID] != change {
		return protocol.SandboxCredentialStatus{}, errors.New("it was changed again during the check, so this one was not saved")
	}
	if err := r.secrets.Set(params.ProviderID, creds); err != nil {
		return protocol.SandboxCredentialStatus{}, err
	}
	status := r.secrets.Status(params.ProviderID)
	if unchecked != nil {
		status.Error = fmt.Sprintf("Not checked, as %s gave no clear answer: %v", a.Info().Name, unchecked)
	} else if len(creds) > 0 {
		status.Valid, status.CheckedAt = checked.Valid, checked.CheckedAt
	}
	return status, nil
}

// credentialCheckTime is how long a provider may take to check what the user saves.
const credentialCheckTime = 10 * time.Second

// DeleteCredentials removes stored credentials for providerID.
func (r *Registry) DeleteCredentials(providerID protocol.SandboxProviderID) error {
	if _, err := r.Adapter(providerID); err != nil {
		return err
	}
	if providerID == protocol.SandboxProviderBoat && r.boatOAuth != nil {
		// A renewal under way would store new tokens afterwards.
		return r.boatOAuth.WithCredsLock(func(cancelFlows func()) error {
			cancelFlows()
			return r.secrets.Delete(providerID)
		})
	}
	r.credsMu.Lock()
	defer r.credsMu.Unlock()
	r.credsChanges[providerID]++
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
	if params.ProviderID == protocol.SandboxProviderBoat {
		delete(creds, CredAPIKey)
		stored, gerr := r.secrets.Get(params.ProviderID)
		if gerr != nil {
			return protocol.SandboxCredentialStatus{}, gerr
		}
		if r.boatOAuth != nil && usesBoatOAuth(stored) {
			if fresh, ferr := r.boatOAuth.EnsureFreshCreds(ctx, stored); ferr == nil {
				stored = fresh
			} else {
				return protocol.SandboxCredentialStatus{
					Configured: false,
					Source:     "oauth",
					AuthMethod: "oauth",
					Revoked:    errors.Is(ferr, ErrBoatOAuthRevoked),
					Valid:      boolPtr(false),
					Error:      ferr.Error(),
				}, ferr
			}
		}
		tokenOrigin := boatOriginFromBaseURL(stored[CredBaseURL])
		merged := cloneStringMap(stored)
		if merged == nil {
			merged = make(map[string]string, len(creds))
		}
		for k, v := range creds {
			merged[k] = v
		}
		destOrigin := boatOriginFromBaseURL(merged[CredBaseURL])
		if destOrigin != tokenOrigin {
			err := fmt.Errorf("boat API origin changed (%s -> %s); sign in again for the new origin", tokenOrigin, destOrigin)
			return protocol.SandboxCredentialStatus{
				Configured: false,
				Source:     "none",
				BaseURL:    strings.TrimSpace(merged[CredBaseURL]),
				Valid:      boolPtr(false),
				Error:      err.Error(),
			}, err
		}
		creds = merged
		source = "oauth"
	} else if len(creds) == 0 {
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
		a, creds, err := r.adapterAndCreds(ctx, providerID)
		if err != nil {
			return nil, err
		}
		items, err := a.List(ctx, creds)
		r.recordLogins(ctx, a, creds, items)
		return items, err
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
		_, creds, err := r.adapterAndCreds(ctx, a.ID())
		if err != nil {
			continue
		}
		items, lerr := a.List(ctx, creds)
		if lerr != nil {
			continue
		}
		r.recordLogins(ctx, a, creds, items)
		out = append(out, items...)
	}
	return out, nil
}

// Get fetches a single sandbox instance by provider and ID.
func (r *Registry) Get(ctx context.Context, providerID protocol.SandboxProviderID, id string) (protocol.SandboxInstance, error) {
	a, creds, err := r.adapterAndCreds(ctx, providerID)
	if err != nil {
		return protocol.SandboxInstance{}, err
	}
	inst, err := a.Get(ctx, creds, id)
	return inst, r.checkLogin(ctx, a, creds, id, inst, err)
}

// NeedsAccount reports whether a provider can't be used without signing in. An
// unknown one can't be used at all.
func (r *Registry) NeedsAccount(id protocol.SandboxProviderID) bool {
	a, err := r.Adapter(id)
	if err != nil {
		return true
	}
	can := a.Info().Capabilities
	return can.RequiresAPIKey || can.SupportsOAuth
}

// Create provisions a new sandbox using the selected provider adapter.
// When bootstrap is enabled and no custom image/snapshot is requested, Create
// opportunistically prepares or reuses a credential-free pre-baked Docker base
// image or Boat.dev saved snapshot; any preparation failure logs and falls back
// cleanly to a standard create.
func (r *Registry) Create(ctx context.Context, params protocol.SandboxCreateParams) (protocol.SandboxInstance, error) {
	a, creds, err := r.adapterAndCreds(ctx, params.ProviderID)
	if err != nil {
		return protocol.SandboxInstance{}, err
	}
	params = r.prepareBaseEnv(ctx, a, creds, params)
	// The hub's size is for the user's sandbox. Boat may have needed a
	// temporary machine of its own to build the base snapshot first.
	if strings.TrimSpace(params.Size) == "" && r.GetPreferences != nil {
		prefs, err := r.GetPreferences(ctx)
		if err != nil {
			return protocol.SandboxInstance{}, err
		}
		params.Size = prefs.PreferredSandboxSize(a.Info())
	}
	return r.makeWithLogin(ctx, a, creds, func() (protocol.SandboxInstance, error) {
		inst, err := a.Create(ctx, creds, params)
		return inst, noRoom(err)
	})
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
	inst, _, err := r.StartWithTTL(ctx, providerID, id, 0)
	return inst, err
}

// StartWithTTL starts or resumes a sandbox, passing ttlSeconds when the
// provider implements TTLStarter and ttlSeconds > 0. ttlApplied reports whether
// the provider accepted ttlSeconds directly.
func (r *Registry) StartWithTTL(ctx context.Context, providerID protocol.SandboxProviderID, id string, ttlSeconds int) (protocol.SandboxInstance, bool, error) {
	a, creds, err := r.forSandbox(ctx, providerID, id)
	if err != nil {
		return protocol.SandboxInstance{}, false, err
	}
	if ttlSeconds > 0 {
		if ts, ok := a.(TTLStarter); ok {
			inst, applied, err := ts.StartWithTTL(ctx, creds, id, ttlSeconds)
			if err != nil {
				err = r.checkLogin(ctx, a, creds, id, inst, err)
			}
			return inst, applied, err
		}
	}
	inst, err := a.Start(ctx, creds, id)
	if err != nil {
		err = r.checkLogin(ctx, a, creds, id, inst, err)
	}
	return inst, false, err
}

// StartFresh starts a sandbox that was just stopped, without its old processes.
func (r *Registry) StartFresh(ctx context.Context, providerID protocol.SandboxProviderID, id string, ttlSeconds int) (protocol.SandboxInstance, error) {
	a, creds, err := r.forSandbox(ctx, providerID, id)
	if err != nil {
		return protocol.SandboxInstance{}, err
	}
	fs, ok := a.(FreshStarter)
	if !ok {
		return protocol.SandboxInstance{}, fmt.Errorf("%s can't start a sandbox without its old processes", providerID)
	}
	inst, err := fs.StartFresh(ctx, creds, id, ttlSeconds)
	if err != nil {
		err = r.checkLogin(ctx, a, creds, id, inst, err)
	}
	return inst, err
}

// CountsStarts reports whether the provider implements StartCounter.
func (r *Registry) CountsStarts(providerID protocol.SandboxProviderID) bool {
	a, err := r.Adapter(providerID)
	_, ok := a.(StartCounter)
	return err == nil && ok
}

// Account asks the provider what the account has left or uses. It is empty if the
// provider doesn't implement AccountReader.
func (r *Registry) Account(ctx context.Context, providerID protocol.SandboxProviderID) (protocol.SandboxAccount, error) {
	a, err := r.Adapter(providerID)
	if err != nil {
		return protocol.SandboxAccount{}, err
	}
	reader, ok := a.(AccountReader)
	if !ok {
		return protocol.SandboxAccount{}, nil
	}
	_, creds, err := r.adapterAndCreds(ctx, providerID)
	if err != nil {
		return protocol.SandboxAccount{}, err
	}
	return reader.Account(ctx, creds)
}

// KeepAlive extends the idle auto-stop TTL for providers implementing KeepAliver.
func (r *Registry) KeepAlive(ctx context.Context, providerID protocol.SandboxProviderID, id string, ttlSeconds int) error {
	a, creds, err := r.forSandbox(ctx, providerID, id)
	if err != nil {
		return err
	}
	ka, ok := a.(KeepAliver)
	if !ok {
		return nil
	}
	return ka.KeepAlive(ctx, creds, id, ttlSeconds)
}

// Stop stops/archives/pauses a sandbox.
func (r *Registry) Stop(ctx context.Context, providerID protocol.SandboxProviderID, id string) (protocol.SandboxInstance, error) {
	a, creds, err := r.forSandbox(ctx, providerID, id)
	if err != nil {
		return protocol.SandboxInstance{}, err
	}
	return a.Stop(ctx, creds, id)
}

// Delete permanently removes a sandbox.
func (r *Registry) Delete(ctx context.Context, providerID protocol.SandboxProviderID, id string) error {
	a, creds, err := r.forSandbox(ctx, providerID, id)
	if err != nil {
		return err
	}
	if err := a.Delete(ctx, creds, id); err != nil {
		return r.checkLogin(ctx, a, creds, id, protocol.SandboxInstance{}, err)
	}
	return nil
}

// Fork clones an existing sandbox when the provider implements Forker.
func (r *Registry) Fork(ctx context.Context, providerID protocol.SandboxProviderID, id, name string) (protocol.SandboxInstance, error) {
	a, creds, err := r.forSandbox(ctx, providerID, id)
	if err != nil {
		return protocol.SandboxInstance{}, err
	}
	forker, ok := a.(Forker)
	if !ok {
		return protocol.SandboxInstance{}, fmt.Errorf("%w: %s does not support fork", ErrNotSupported, providerID)
	}
	return r.makeWithLogin(ctx, a, creds, func() (protocol.SandboxInstance, error) {
		return forker.Fork(ctx, creds, id, name)
	})
}

// CreateSnapshot saves a named snapshot when the provider implements Snapshotter.
func (r *Registry) CreateSnapshot(ctx context.Context, providerID protocol.SandboxProviderID, sandboxID, name string) (protocol.SandboxSnapshot, error) {
	a, creds, err := r.forSandbox(ctx, providerID, sandboxID)
	if err != nil {
		return protocol.SandboxSnapshot{}, err
	}
	snapper, ok := a.(Snapshotter)
	if !ok {
		return protocol.SandboxSnapshot{}, fmt.Errorf("%w: %s does not support snapshots", ErrNotSupported, providerID)
	}
	return snapper.CreateSnapshot(ctx, creds, sandboxID, name)
}

// DeleteSnapshot removes a saved snapshot by name when the provider implements SnapshotDeleter.
func (r *Registry) DeleteSnapshot(ctx context.Context, providerID protocol.SandboxProviderID, name string) error {
	a, creds, err := r.adapterAndCreds(ctx, providerID)
	if err != nil {
		return err
	}
	del, ok := a.(SnapshotDeleter)
	if !ok {
		return fmt.Errorf("%w: %s does not support snapshot deletion", ErrNotSupported, providerID)
	}
	return del.DeleteSnapshot(ctx, creds, name)
}

// StreamURL returns a live desktop or browser streaming URL when supported.
func (r *Registry) StreamURL(ctx context.Context, providerID protocol.SandboxProviderID, id, surface string) (string, error) {
	a, creds, err := r.forSandbox(ctx, providerID, id)
	if err != nil {
		return "", err
	}
	if sp, ok := a.(StreamProvider); ok {
		return sp.StreamURL(ctx, creds, id, surface)
	}
	if surface == "" || surface == "desktop" {
		if dp, ok := a.(DesktopProvider); ok {
			return dp.DesktopURL(ctx, creds, id)
		}
	}
	return "", fmt.Errorf("%w: %s does not support %s streams", ErrNotSupported, providerID, surface)
}

// ReadFile reads a file directly from a sandbox when the provider implements FileReader.
func (r *Registry) ReadFile(ctx context.Context, providerID protocol.SandboxProviderID, id, remotePath string) ([]byte, error) {
	a, creds, err := r.forSandbox(ctx, providerID, id)
	if err != nil {
		return nil, err
	}
	fr, ok := a.(FileReader)
	if !ok {
		return nil, fmt.Errorf("%w: %s does not support direct file reads", ErrNotSupported, providerID)
	}
	return fr.ReadFile(ctx, creds, id, remotePath)
}

// ListSnapshots lists saved snapshots for providerID (or across all snapshot-capable configured providers).
func (r *Registry) ListSnapshots(ctx context.Context, providerID protocol.SandboxProviderID) ([]protocol.SandboxSnapshot, error) {
	if strings.TrimSpace(string(providerID)) != "" {
		a, creds, err := r.adapterAndCreds(ctx, providerID)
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
		_, creds, err := r.adapterAndCreds(ctx, a.ID())
		if err != nil {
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
	a, creds, err := r.forSandbox(ctx, providerID, id)
	if err != nil {
		return protocol.SandboxExecResult{}, err
	}
	return a.Exec(ctx, creds, id, params)
}

// EnsureEndpoint resolves the HTTP/WS or SSH connection endpoint for port on the sandbox.
func (r *Registry) EnsureEndpoint(ctx context.Context, providerID protocol.SandboxProviderID, id string, port int) (EndpointInfo, error) {
	a, creds, err := r.forSandbox(ctx, providerID, id)
	if err != nil {
		return EndpointInfo{}, err
	}
	return a.Endpoint(ctx, creds, id, port)
}

func (r *Registry) adapterAndCreds(ctx context.Context, providerID protocol.SandboxProviderID) (Adapter, map[string]string, error) {
	a, err := r.Adapter(providerID)
	if err != nil {
		return nil, nil, err
	}
	creds, err := r.secrets.Get(providerID)
	if err != nil {
		return nil, nil, err
	}
	if providerID == protocol.SandboxProviderBoat && r.boatOAuth != nil && usesBoatOAuth(creds) {
		fresh, ferr := r.boatOAuth.EnsureFreshCreds(ctx, creds)
		if ferr != nil {
			return nil, nil, ferr
		}
		creds = fresh
	}
	if a.Info().Capabilities.RequiresAPIKey || a.Info().Capabilities.SupportsOAuth {
		hasCred := strings.TrimSpace(creds[CredAPIKey]) != ""
		if providerID == protocol.SandboxProviderBoat {
			hasCred = BoatBearerToken(creds) != ""
		}
		if !hasCred {
			return nil, nil, fmt.Errorf("%w for %s", ErrMissingCredentials, providerID)
		}
	}
	return a, creds, nil
}
