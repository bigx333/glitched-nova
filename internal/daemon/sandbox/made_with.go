package sandbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"glitched-nova/internal/protocol"
)

// ErrOtherLogin says that a sandbox belongs to another login of its provider
// than the one that is signed in. Whether it still exists is unknown.
var ErrOtherLogin = errors.New("sandbox of another login")

// LoginRecords keeps which login each sandbox was made with.
type LoginRecords interface {
	// SandboxLogin returns an empty account for a sandbox that has no login yet.
	SandboxLogin(ctx context.Context, sandboxID string) (account, name string, err error)
	SetSandboxLogin(ctx context.Context, sandboxID, account, name string) error
	SandboxesWithoutLogin(ctx context.Context, providerID protocol.SandboxProviderID) ([]string, error)
}

// loginNamer is implemented by adapters whose login can change to one that
// doesn't see the sandboxes of the one before.
type loginNamer interface {
	Login(ctx context.Context, creds map[string]string) (account, name string, err error)
}

type knownLogin struct{ token, account, name string }

// login returns whose creds these are. The account is empty if that makes no
// difference to the provider.
func (r *Registry) login(ctx context.Context, a Adapter, creds map[string]string) (account, name string, err error) {
	namer, ok := a.(loginNamer)
	if !ok || r.Logins == nil {
		return "", "", nil
	}
	token := strings.Join([]string{creds[CredBaseURL], BoatBearerToken(creds), creds[CredAPIKey]}, " ")
	if known, ok := r.lastLogins.Load(a.ID()); ok && known.(knownLogin).token == token {
		return known.(knownLogin).account, known.(knownLogin).name, nil
	}
	account, name, err = namer.Login(ctx, creds)
	if err != nil {
		return "", "", fmt.Errorf("ask %s who is signed in: %w", a.Info().Name, err)
	}
	r.lastLogins.Store(a.ID(), knownLogin{token, account, name})
	return account, name, nil
}

// forSandbox is adapterAndCreds for work on one sandbox. It refuses with
// ErrOtherLogin if the login may not use that one. Members of an organization
// may use each other's, so for a sandbox of another login the provider decides.
func (r *Registry) forSandbox(ctx context.Context, providerID protocol.SandboxProviderID, id string) (Adapter, map[string]string, error) {
	a, creds, err := r.adapterAndCreds(ctx, providerID)
	if err != nil {
		return nil, nil, err
	}
	account, _, err := r.login(ctx, a, creds)
	if err != nil {
		return nil, nil, err
	}
	if account == "" {
		return a, creds, nil
	}
	made, madeName, err := r.Logins.SandboxLogin(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	if made != account {
		inst, err := a.Get(ctx, creds, id)
		if err = r.checkLogin(ctx, a, creds, id, inst, err); err != nil {
			return nil, nil, err
		}
		if inst.ProviderMeta["access"] == "view" {
			return nil, nil, otherLogin(a.ID(), madeName)
		}
	}
	return a, creds, nil
}

// checkLogin looks at what the provider answered about a sandbox. Not found
// counts only for the login that the sandbox was made with. One without a login
// gets this one if it sees it as its own, not as one that others share with it.
func (r *Registry) checkLogin(ctx context.Context, a Adapter, creds map[string]string, id string, inst protocol.SandboxInstance, answer error) error {
	if answer != nil && !errors.Is(answer, ErrSandboxNotFound) {
		return answer
	}
	account, name, err := r.login(ctx, a, creds)
	if err != nil && answer != nil {
		return err
	}
	if account == "" {
		return answer
	}
	made, madeName, err := r.Logins.SandboxLogin(ctx, id)
	switch {
	case err != nil && answer != nil:
		return err
	case err != nil || made == account:
		return answer
	case answer != nil:
		return otherLogin(a.ID(), madeName)
	case inst.ProviderMeta["access"] == "owner":
		r.setLogin(ctx, id, account, name)
	}
	return nil
}

func (r *Registry) setLogin(ctx context.Context, id, account, name string) {
	if err := r.Logins.SetSandboxLogin(context.WithoutCancel(ctx), id, account, name); err != nil {
		slog.Error("record the login of a sandbox", "sandbox", id, "err", err)
	}
}

// makeWithLogin records the login of the sandbox that create makes.
func (r *Registry) makeWithLogin(ctx context.Context, a Adapter, creds map[string]string, create func() (protocol.SandboxInstance, error)) (protocol.SandboxInstance, error) {
	account, name, err := r.login(ctx, a, creds)
	if err != nil {
		return protocol.SandboxInstance{}, err
	}
	inst, err := create()
	if err == nil && account != "" {
		r.setLogin(ctx, inst.ID, account, name)
	}
	return inst, err
}

// recordLogins gives Nova's sandboxes that have no login yet the one that listed them.
func (r *Registry) recordLogins(ctx context.Context, a Adapter, creds map[string]string, seen []protocol.SandboxInstance) {
	if r.Logins == nil || len(seen) == 0 {
		return
	}
	without, _ := r.Logins.SandboxesWithoutLogin(ctx, a.ID())
	for _, inst := range seen {
		if slices.Contains(without, inst.ID) {
			_ = r.checkLogin(ctx, a, creds, inst.ID, inst, nil)
		}
	}
}

func otherLogin(provider protocol.SandboxProviderID, name string) error {
	how := provider.HowToSignIn(name)
	if name == "" {
		return fmt.Errorf("%w: the login that is signed in can't use it. %s in Settings > Machines & sandboxes", ErrOtherLogin, strings.ToUpper(how[:1])+how[1:])
	}
	return fmt.Errorf("%w: %s in Settings > Machines & sandboxes to use it", ErrOtherLogin, how)
}

// Login implements loginNamer.
func (a *BoatAdapter) Login(ctx context.Context, creds map[string]string) (account, name string, err error) {
	var me boatMeResponse
	if _, _, err := doJSONRequest(ctx, a.HTTPClient, a.ID(), "GET", resolveBaseURL(creds, a.BaseURL, DefaultBoatBaseURL)+"/me", a.headers(creds), nil, &me); err != nil {
		return "", "", err
	}
	name = firstNonEmpty(me.User.Login, me.User.Email)
	if account = firstNonEmpty(me.User.ID, name); account == "" { // Boat need not send the ID.
		return "", "", errors.New("the answer names no account")
	}
	return account, name, nil
}
