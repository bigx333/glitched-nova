package store

import (
	"context"
	"encoding/json"
	"errors"

	"glitched-nova/internal/protocol"
)

// sandboxLoginKey starts the setting with the login that a sandbox was made with.
const sandboxLoginKey = "sandbox.login."

type sandboxLogin struct {
	Account string `json:"account"` // the provider's ID of it
	Name    string `json:"name"`
}

// SandboxLogin returns the login that a sandbox was made with, or an empty
// account if that isn't known.
func (s *Store) SandboxLogin(ctx context.Context, sandboxID string) (account, name string, err error) {
	raw, err := s.GetSettingRaw(ctx, sandboxLoginKey+sandboxID)
	if errors.Is(err, ErrNotFound) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	var l sandboxLogin
	err = json.Unmarshal(raw, &l)
	return l.Account, l.Name, err
}

// SetSandboxLogin records the login that a sandbox was made with.
func (s *Store) SetSandboxLogin(ctx context.Context, sandboxID, account, name string) error {
	raw, err := json.Marshal(sandboxLogin{account, name})
	if err != nil {
		return err
	}
	return s.SetSettingRaw(ctx, sandboxLoginKey+sandboxID, raw)
}

// SandboxesWithoutLogin lists the sandboxes of a provider that have no login
// on record.
func (s *Store) SandboxesWithoutLogin(ctx context.Context, providerID protocol.SandboxProviderID) ([]string, error) {
	rows, err := s.readQuery(ctx, `SELECT id FROM sandbox_instances
		WHERE provider_id = ? AND ? || id NOT IN (SELECT key FROM settings)`, string(providerID), sandboxLoginKey)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range rows.Values {
		out = append(out, asString(r[0]))
	}
	return out, nil
}
