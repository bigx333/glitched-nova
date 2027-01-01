package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/atomicfile"
	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/sandboxgithub"
)

const (
	hostSecretsFileName = "host-secrets.json"
	maxPairingCodeTTL   = 15 * time.Minute
)

var sandboxWaitPollInterval = 1500 * time.Millisecond

type hostSecretEntry struct {
	Token        string            `json:"token,omitempty"`
	ExtraHeaders map[string]string `json:"extraHeaders,omitempty"`
	TokenHeader  string            `json:"tokenHeader,omitempty"`
	// Renewed says that Token was never part of a command. Before #382 every
	// sandbox's token was in its start command, which providers record.
	Renewed bool `json:"renewed,omitempty"`
	// Next replaces Token once the sandbox accepts it. Until then it may have either.
	Next string `json:"next,omitempty"`
	// Proves says that the novad there has proven that it knows its login, or that
	// the hub set it up, so that it can. From then on it gets no login without.
	Proves bool `json:"proves,omitempty"`
}

// hostSecretStore persists paired remote host bearer tokens and edge headers
// in a 0600 atomic JSON file inside dataDir so credentials survive restarts.
type hostSecretStore struct {
	mu         sync.RWMutex
	dataDir    string
	tokenSaves map[string]uint64 // by host, see tokenSaved
}

func newHostSecretStore(dataDir string) *hostSecretStore {
	return &hostSecretStore{dataDir: strings.TrimSpace(dataDir)}
}

func (hs *hostSecretStore) filePath() string {
	if hs == nil || hs.dataDir == "" {
		return ""
	}
	return filepath.Join(hs.dataDir, hostSecretsFileName)
}

func (hs *hostSecretStore) readLocked() (map[string]hostSecretEntry, error) {
	path := hs.filePath()
	if path == "" {
		return map[string]hostSecretEntry{}, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]hostSecretEntry{}, nil
		}
		return nil, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return map[string]hostSecretEntry{}, nil
	}
	var out map[string]hostSecretEntry
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = map[string]hostSecretEntry{}
	}
	return out, nil
}

func (hs *hostSecretStore) writeLocked(data map[string]hostSecretEntry) error {
	path := hs.filePath()
	if path == "" {
		return nil
	}
	if len(data) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	raw, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return atomicfile.Write(path, raw, 0o600)
}

func (hs *hostSecretStore) Lookup(hostID string) (string, map[string]string, string, error) {
	hostID = strings.TrimSpace(hostID)
	if hostID == "" {
		return "", nil, "", os.ErrNotExist
	}
	hs.mu.RLock()
	defer hs.mu.RUnlock()
	data, err := hs.readLocked()
	if err != nil {
		return "", nil, "", err
	}
	entry, ok := data[hostID]
	if !ok {
		return "", nil, "", os.ErrNotExist
	}
	var extra map[string]string
	if len(entry.ExtraHeaders) > 0 {
		extra = make(map[string]string, len(entry.ExtraHeaders))
		for k, v := range entry.ExtraHeaders {
			extra[k] = v
		}
	}
	return entry.Token, extra, entry.TokenHeader, nil
}

// update changes the entry of hostID, unless the saved ones can't be read:
// writing then would lose the tokens of all other hosts.
func (hs *hostSecretStore) update(hostID string, change func(*hostSecretEntry)) error {
	hostID = strings.TrimSpace(hostID)
	if hostID == "" {
		return nil
	}
	hs.mu.Lock()
	defer hs.mu.Unlock()
	return hs.updateLocked(hostID, change)
}

func (hs *hostSecretStore) updateLocked(hostID string, change func(*hostSecretEntry)) error {
	data, err := hs.readLocked()
	if err != nil {
		return fmt.Errorf("read the hub's saved tokens: %w", err)
	}
	entry := data[hostID]
	change(&entry)
	data[hostID] = entry
	return hs.writeLocked(data)
}

// setToken changes the token to one that was in no command of a sandbox.
func (e *hostSecretEntry) setToken(token string) {
	if token = strings.TrimSpace(token); token != e.Token {
		e.Token, e.Renewed, e.Proves = token, token != "", false
	}
}

// updateToken is update for a change of the token. It counts the ones that were
// written, and returns the number of this one.
func (hs *hostSecretStore) updateToken(hostID string, change func(*hostSecretEntry)) (uint64, error) {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	if err := hs.updateLocked(hostID, change); err != nil {
		return 0, err
	}
	return hs.tokenSaved(hostID), nil
}

func (hs *hostSecretStore) Save(hostID, token string, extraHeaders map[string]string, tokenHeader string) error {
	hostID = strings.TrimSpace(hostID)
	if hostID == "" {
		return nil
	}
	_, err := hs.updateToken(hostID, func(e *hostSecretEntry) {
		e.setToken(token)
		e.ExtraHeaders, e.TokenHeader = maps.Clone(extraHeaders), strings.TrimSpace(tokenHeader)
	})
	return err
}

// saveToken is Save without a change of the headers. undo brings the old token
// back, unless one was saved since, even the same, and says whether it did.
func (hs *hostSecretStore) saveToken(hostID, token string) (undo func() (bool, error), err error) {
	hostID = strings.TrimSpace(hostID)
	var old hostSecretEntry
	mine, err := hs.updateToken(hostID, func(e *hostSecretEntry) {
		old = *e
		e.setToken(token)
	})
	return func() (bool, error) {
		hs.mu.Lock()
		defer hs.mu.Unlock()
		if hs.tokenSaves[hostID] != mine {
			return false, nil
		}
		data, err := hs.readLocked()
		if err != nil {
			return false, err
		}
		entry := data[hostID]
		if entry.Token != old.Token { // Else a proof can have come since.
			entry.Token, entry.Renewed, entry.Proves = old.Token, old.Renewed, old.Proves
		}
		data[hostID] = entry
		if entry.Token == "" && entry.Next == "" && len(entry.ExtraHeaders) == 0 && entry.TokenHeader == "" {
			delete(data, hostID)
		}
		err = hs.writeLocked(data)
		return err == nil, err
	}, err
}

// tokenSaved counts the saves of a host's token. The caller holds mu.
func (hs *hostSecretStore) tokenSaved(hostID string) uint64 {
	if hs.tokenSaves == nil {
		hs.tokenSaves = map[string]uint64{}
	}
	hs.tokenSaves[hostID]++
	return hs.tokenSaves[hostID]
}

// saveEndpoint is Save without a change of the token.
func (hs *hostSecretStore) saveEndpoint(hostID string, extraHeaders map[string]string, tokenHeader string) error {
	return hs.update(hostID, func(e *hostSecretEntry) {
		e.ExtraHeaders, e.TokenHeader = maps.Clone(extraHeaders), strings.TrimSpace(tokenHeader)
	})
}

// saveSetup is saveEndpoint for a sandbox where the hub has just set novad up.
func (hs *hostSecretStore) saveSetup(hostID string, ep sandbox.EndpointInfo) error {
	return hs.update(hostID, func(e *hostSecretEntry) {
		e.ExtraHeaders, e.TokenHeader, e.Proves = maps.Clone(ep.Headers), strings.TrimSpace(ep.TokenHeader), true
	})
}

// loginProven notes that a host knows token.
func (hs *hostSecretStore) loginProven(hostID, token string) error {
	return hs.accepted(hostID, token, hosts.Proven)
}

// accepted notes that a host takes token, if that is one of its logins: then the old
// one goes. Without a proof, this fails for a host that has given one before, and if
// token isn't one of its logins any more.
func (hs *hostSecretStore) accepted(hostID, token string, how hosts.Clearance) error {
	hostID = strings.TrimSpace(hostID)
	hs.mu.Lock()
	defer hs.mu.Unlock()
	data, err := hs.readLocked()
	entry := data[hostID]
	proven, known := how == hosts.Proven, token != "" && (token == entry.Token || token == entry.Next)
	switch {
	case err != nil:
		return err
	case !proven && entry.Proves:
		return hosts.ErrNotProven
	case !proven && !known:
		return hosts.ErrHostChanged
	case !known || token == entry.Token && (entry.Proves || !proven):
		return nil
	}
	err = hs.updateLocked(hostID, func(e *hostSecretEntry) {
		if e.Proves = proven; token != e.Token {
			e.Token, e.Next, e.Renewed = token, "", true
		}
	})
	if err == nil && token != entry.Token {
		hs.tokenSaved(hostID)
	}
	return err
}

// bootstrapToken is the token that a bootstrap gives to a sandbox: a new one, on
// disk before this returns, if the saved one was in a command or there is none.
// All bootstraps get the same from then on, so a slow one brings no old one back.
func (hs *hostSecretStore) bootstrapToken(hostID string) (string, error) {
	fresh, err := lifecycle.GenerateToken()
	if err != nil {
		return "", err
	}
	var token string
	err = hs.update(hostID, func(e *hostSecretEntry) {
		if e.Next == "" && (e.Token == "" || !e.Renewed) {
			e.Next = fresh
		}
		token = cmp.Or(e.Next, e.Token)
	})
	return token, err
}

// logins returns the saved token of a host, the one that is to replace it, if any,
// and whether the host gets neither before it has proven that it knows one.
func (hs *hostSecretStore) logins(hostID string) (saved, next string, proves bool, err error) {
	hs.mu.RLock()
	defer hs.mu.RUnlock()
	data, err := hs.readLocked()
	entry := data[strings.TrimSpace(hostID)]
	return entry.Token, entry.Next, entry.Proves, err
}

// settleSandboxToken finds out which of a host's tokens an old novad takes, and
// returns that. The old one first: a late start can replace it with the next one, but
// not back.
func (s *Server) settleSandboxToken(ctx context.Context, hostID string, at protocol.BootstrapConfig, saved, next string, still func(func() error) error) (string, error) {
	ep := sandbox.EndpointInfo{HTTPURL: at.HTTPURL, Headers: at.ExtraHeaders, TokenHeader: at.TokenHeader}
	for _, token := range []string{saved, next} {
		if token == "" {
			continue // Asking without a login says nothing about the other token.
		}
		if err := still(nil); err != nil {
			return "", err
		}
		if accepted, err := sandbox.AcceptsToken(ctx, s.hosts.HTTPClient(), ep, token); err != nil {
			return "", err
		} else if accepted {
			return token, still(func() error { return s.hostSecrets.accepted(hostID, token, hosts.OldNovad) })
		}
	}
	return "", hosts.ErrTokenRefused
}

func (hs *hostSecretStore) Delete(hostID string) error {
	hostID = strings.TrimSpace(hostID)
	if hostID == "" {
		return nil
	}
	hs.mu.Lock()
	defer hs.mu.Unlock()
	data, err := hs.readLocked()
	if err != nil {
		return err
	}
	if _, ok := data[hostID]; !ok {
		return nil
	}
	delete(data, hostID)
	if err := hs.writeLocked(data); err != nil {
		return err
	}
	hs.tokenSaved(hostID)
	return nil
}

// --- 27. host.* ---

func (s *Server) handleHostRPC(ctx context.Context, req protocol.Request) (any, error) {
	if s.hosts == nil {
		return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, "host manager unavailable", false)
	}

	switch req.Method {
	case protocol.MethodHostList:
		p, err := decodeParams[protocol.HostListParams](req.Params)
		if err != nil {
			return nil, err
		}
		if p.ForCrew {
			// viaHub answers for agents on a VM.
			res := protocol.HostListResult{Hosts: []protocol.Host{}}
			captainID := s.crewCaptainOf(ctx, s.agentSelf(ctx))
			if captainID == "" {
				return res, nil
			}
			captain, err := s.captain(ctx, captainID)
			if errors.Is(err, store.ErrNotFound) {
				return res, nil
			} else if err != nil {
				return nil, err
			}
			res.Hosts, err = s.machinesForAgent(ctx, captain, p.Kind)
			return res, err
		}
		list, err := s.hosts.ListHosts(ctx, p)
		if err != nil {
			return nil, err
		}
		deleted, err := s.store.ListDeletedMachines(ctx)
		if err != nil {
			return nil, err
		}
		for i, h := range list {
			if h.Sandbox != nil && s.sandboxGate.settingUp(h.ID) {
				meta := *h.Sandbox
				meta.SettingUp = true
				list[i].Sandbox = &meta
			}
		}
		return protocol.HostListResult{Hosts: list, Deleted: deleted}, nil

	case protocol.MethodHostForgetDeleted:
		p, err := decodeParams[protocol.IDParams](req.Params)
		if err != nil {
			return nil, err
		}
		if err := s.forgetDeletedMachine(ctx, p.ID); err != nil {
			return nil, err
		}
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodHostGet:
		p, err := decodeParams[protocol.HostGetParams](req.Params)
		if err != nil {
			return nil, err
		}
		return s.hosts.GetHost(ctx, p)

	case protocol.MethodHostAdd:
		p, err := decodeParams[protocol.HostAddParams](req.Params)
		if err != nil {
			return nil, err
		}
		if p.Sandbox != nil {
			p.Sandbox.ForkedFrom = "" // Only sandbox.fork says so.
			p.Sandbox.Managed = false
		}
		h, err := s.hosts.AddHost(ctx, p)
		if err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableHosts, protocol.HintInsert, h.ID, protocol.HintScopes{HostID: h.ID})
		return h, nil

	case protocol.MethodHostUpdate:
		p, err := decodeParams[protocol.HostUpdateParams](req.Params)
		if err != nil {
			return nil, err
		}
		h, err := s.hosts.UpdateHost(ctx, p)
		if err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableHosts, protocol.HintUpdate, h.ID, protocol.HintScopes{HostID: h.ID})
		return h, nil

	case protocol.MethodHostRemove:
		p, err := decodeParams[protocol.HostRemoveParams](req.Params)
		if err != nil {
			return nil, err
		}
		existing, gerr := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: p.ID})
		if gerr == nil {
			if existing.Kind == protocol.HostKindSandbox {
				if err := s.errIfCaptainsLinked(ctx, existing, p.KeepChats); err != nil {
					return nil, err
				}
			}
			if p.KeepChats && existing.Sandbox != nil {
				if err := s.removeSandboxOfOtherLogin(ctx, existing); err != nil {
					return nil, err
				}
				return protocol.OKResult{OK: true}, nil
			}
			if p.DeleteSandbox && existing.Sandbox != nil && existing.Sandbox.SandboxID != "" {
				if err := s.deleteSandboxKeepingChats(ctx, existing, p.Agreed, p.Confirm, p.AllowHistoryLoss); err != nil {
					return nil, err
				}
				return protocol.OKResult{OK: true}, nil
			}
			if existing.Kind == protocol.HostKindSandbox {
				if err := s.errIfCopiesWouldGo(ctx, existing, p.AllowHistoryLoss); err != nil {
					return nil, err
				}
			}
		}
		if err := s.hosts.RemoveHost(ctx, p.ID); err != nil {
			return nil, err
		}
		s.forgetRemoteHost(p.ID)
		if existing.Sandbox != nil {
			s.engine.EmitHint(ctx, protocol.TableSandboxes, protocol.HintDelete, existing.Sandbox.SandboxID, protocol.HintScopes{HostID: p.ID})
		}
		s.engine.EmitHint(ctx, protocol.TableHosts, protocol.HintDelete, p.ID, protocol.HintScopes{HostID: p.ID})
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodHostTest:
		p, err := decodeParams[protocol.HostTestParams](req.Params)
		if err != nil {
			return nil, err
		}
		res, err := s.hosts.TestHost(ctx, p)
		if err != nil {
			if errors.Is(err, hosts.ErrHostNotFound) {
				return nil, err
			}
			if res.Error == "" {
				res.Error = err.Error()
			}
			res.OK = false
			return res, nil
		}
		return res, nil

	case protocol.MethodHostConnect:
		p, err := decodeParams[protocol.IDParams](req.Params)
		if err != nil {
			return nil, err
		}
		h, err := s.connectByUser(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		if h.Sandbox != nil && !h.Sandbox.Managed {
			s.noteSandboxUse(ctx, h.ID)
			h.Sandbox.Managed = true
		}
		s.engine.EmitHint(ctx, protocol.TableHosts, protocol.HintUpdate, h.ID, protocol.HintScopes{HostID: h.ID})
		return h, nil

	case protocol.MethodHostDisconnect:
		p, err := decodeParams[protocol.IDParams](req.Params)
		if err != nil {
			return nil, err
		}
		s.endReconnect(p.ID)
		h, err := s.hosts.Disconnect(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableHosts, protocol.HintUpdate, h.ID, protocol.HintScopes{HostID: h.ID})
		return h, nil

	case protocol.MethodHostPairCreate:
		p, err := decodeParams[protocol.HostPairCreateParams](req.Params)
		if err != nil {
			return nil, err
		}
		ttl := lifecycle.DefaultPairingCodeTTL
		if p.TTLSeconds > 0 {
			maxTTLSeconds := int(maxPairingCodeTTL / time.Second)
			if p.TTLSeconds > maxTTLSeconds {
				return nil, fmt.Errorf("%w: ttlSeconds must not exceed %d", store.ErrInvalidInput, maxTTLSeconds)
			}
			ttl = time.Duration(p.TTLSeconds) * time.Second
		}
		gen, err := lifecycle.GeneratePairingCode(ttl)
		if err != nil {
			return nil, err
		}
		s.mu.RLock()
		httpURL := s.httpURL
		wsURL := s.wsURL
		s.mu.RUnlock()

		pc, err := s.store.CreatePairingCode(ctx, protocol.HostPairCode{
			Code:      gen.Code,
			HostID:    s.hostID,
			Label:     strings.TrimSpace(p.Label),
			HTTPURL:   httpURL,
			WSURL:     wsURL,
			CreatedAt: gen.CreatedAt,
			ExpiresAt: gen.ExpiresAt,
		})
		if err != nil {
			return nil, err
		}
		s.setPairingExpiry(pc.ExpiresAt)
		s.engine.EmitHint(ctx, protocol.TableHosts, protocol.HintUpdate, "local", protocol.HintScopes{HostID: "local"})
		return pc, nil

	case protocol.MethodHostPairRevoke:
		revoked, err := s.store.RevokeActivePairingCodes(ctx, time.Now().UTC())
		if err != nil {
			return nil, err
		}
		s.clearPairingExpiry()
		s.engine.EmitHint(ctx, protocol.TableHosts, protocol.HintUpdate, "local", protocol.HintScopes{HostID: "local"})
		return protocol.HostPairRevokeResult{OK: true, Revoked: revoked}, nil

	case protocol.MethodHostPairRedeem:
		// Support both local redemption ({code, label}) and hub-side remote redemption
		// when optional address/httpUrl is supplied in raw JSON params.
		var ext struct {
			protocol.HostPairRedeemParams
			Address string `json:"address,omitempty"`
			HTTPURL string `json:"httpUrl,omitempty"`
			Name    string `json:"name,omitempty"`
		}
		if err := protocol.UnmarshalParams(req.Params, &ext); err != nil {
			return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, fmt.Sprintf("invalid params: %v", err), false)
		}
		if addr := firstString(ext.HTTPURL, ext.Address); addr != "" {
			h, tok, err := s.hosts.PairRedeem(ctx, addr, ext.Code, firstString(ext.Name, ext.Label))
			if err != nil {
				return nil, err
			}
			s.engine.EmitHint(ctx, protocol.TableHosts, protocol.HintInsert, h.ID, protocol.HintScopes{HostID: h.ID})
			return protocol.HostPairRedeemResult{
				HostID:          h.ID,
				Name:            h.Name,
				HTTPURL:         h.HTTPURL,
				WSURL:           h.WSURL,
				Token:           tok,
				Platform:        h.Platform,
				Arch:            h.Arch,
				Version:         h.Version,
				ProtocolVersion: h.ProtocolVersion,
				Capabilities:    h.Capabilities,
			}, nil
		}
		return s.redeemPairingCode(ctx, ext.HostPairRedeemParams)

	case protocol.MethodHostDiscoverTailscale:
		p, err := decodeParams[protocol.HostDiscoverTailscaleParams](req.Params)
		if err != nil {
			return nil, err
		}
		return s.hosts.DiscoverTailscale(ctx, p)
	}
	return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, req.Method, false)
}

func (s *Server) redeemPairingCode(ctx context.Context, p protocol.HostPairRedeemParams) (protocol.HostPairRedeemResult, error) {
	normCode := lifecycle.NormalizePairingCode(p.Code)
	if normCode == "" {
		return protocol.HostPairRedeemResult{}, fmt.Errorf("%w: pairing code is required", store.ErrInvalidInput)
	}
	pc, err := s.store.RedeemPairingCode(ctx, normCode)
	if err != nil {
		return protocol.HostPairRedeemResult{}, err
	}
	s.refreshPairingStatus(ctx)
	s.resetPairConsecFailures()
	s.engine.EmitHint(ctx, protocol.TableHosts, protocol.HintUpdate, "local", protocol.HintScopes{HostID: "local"})
	rawTok, err := lifecycle.GenerateToken()
	if err != nil {
		return protocol.HostPairRedeemResult{}, fmt.Errorf("generate remote token: %w", err)
	}
	label := firstString(p.Label, pc.Label, "paired-host")
	if _, err := s.store.CreateRemoteToken(ctx, label, rawTok, protocol.ScopeFull); err != nil {
		return protocol.HostPairRedeemResult{}, fmt.Errorf("create remote token: %w", err)
	}

	name := ""
	if s.hosts != nil {
		name = s.hosts.LocalHost().Name
	}
	if name == "" {
		name, _ = os.Hostname()
	}
	if name == "" {
		name = s.hostID
	}

	return protocol.HostPairRedeemResult{
		HostID:          s.hostID,
		Name:            name,
		Token:           rawTok,
		Platform:        runtime.GOOS,
		Arch:            runtime.GOARCH,
		Version:         s.cfg.Version,
		ProtocolVersion: protocol.ProtocolVersion,
		Capabilities:    s.capabilities(),
	}, nil
}

// --- 28. sandbox.* ---

func (s *Server) handleSandboxRPC(ctx context.Context, req protocol.Request) (any, error) {
	if s.sandboxes == nil {
		return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, "sandbox registry unavailable", false)
	}

	switch req.Method {
	case protocol.MethodSandboxProviders:
		return protocol.SandboxProvidersResult{
			Providers: s.sandboxes.ListProviders(ctx),
		}, nil

	case protocol.MethodSandboxSetCredentials:
		p, err := decodeParams[protocol.SandboxSetCredentialsParams](req.Params)
		if err != nil {
			return nil, err
		}
		st, err := s.sandboxes.SetCredentials(ctx, p)
		if err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableSandboxes, protocol.HintUpdate, string(p.ProviderID), protocol.HintScopes{})
		return st, nil

	case protocol.MethodSandboxDeleteCredentials:
		p, err := decodeParams[protocol.SandboxDeleteCredentialsParams](req.Params)
		if err != nil {
			return nil, err
		}
		if err := s.sandboxes.DeleteCredentials(p.ProviderID); err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableSandboxes, protocol.HintUpdate, string(p.ProviderID), protocol.HintScopes{})
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodSandboxTestCredentials:
		p, err := decodeParams[protocol.SandboxTestCredentialsParams](req.Params)
		if err != nil {
			return nil, err
		}
		st, err := s.sandboxes.TestCredentials(ctx, p)
		if err != nil {
			if errors.Is(err, sandbox.ErrProviderNotFound) {
				return nil, err
			}
			if st.Error == "" {
				st.Error = err.Error()
			}
			return st, nil
		}
		return st, nil

	case protocol.MethodSandboxAccount:
		p, err := decodeParams[protocol.SandboxAccountParams](req.Params)
		if err != nil {
			return nil, err
		}
		return s.sandboxAccount(ctx, p.ProviderID)

	case protocol.MethodSandboxGitHubAccess:
		p, err := decodeParams[protocol.SandboxGitHubAccessParams](req.Params)
		if err != nil {
			return nil, err
		}
		return s.github.status(ctx, p.Refresh), nil

	case protocol.MethodSandboxList:
		p, err := decodeParams[protocol.SandboxListParams](req.Params)
		if err != nil {
			return nil, err
		}
		since := s.store.SandboxRemovals()
		persisted, err := s.store.ListSandboxes(ctx, p.ProviderID)
		if err != nil {
			return nil, err
		}
		if p.Refresh {
			if live, lerr := s.sandboxes.List(ctx, p.ProviderID); lerr == nil {
				byID := make(map[string]protocol.SandboxInstance, len(persisted))
				for _, sb := range persisted {
					byID[sb.ID] = sb
				}
				for _, inst := range live {
					prev, known := byID[inst.ID]
					if known {
						delete(byID, inst.ID)
						// A provider listing contains Boat's machine URL, not
						// the authenticated novad endpoint. Reconcile managed
						// hosts through the same path as idle expiry and send.
						if inst.ProviderID == protocol.SandboxProviderBoat && prev.HostID != "" {
							if h, err := s.store.GetHost(ctx, prev.HostID); err == nil && h.Sandbox != nil {
								s.reconcileBoatState(ctx, h, &inst)
								continue
							}
						}
						if inst.HostID == "" {
							inst.HostID = prev.HostID
						}
						if inst.Name == "" {
							inst.Name = prev.Name
						}
						if inst.LastError == "" && inst.State == prev.State {
							inst.LastError = prev.LastError
						}
					}
					if inst.HostID == "" {
						inst.HostID = sandboxHostID(inst.ProviderID, inst.ID)
					}
					if _, removed := s.deletedMachine(inst.HostID); removed {
						continue // It was taken out of Nova while another login was signed in.
					}
					// The list can be older than a delete.
					if saved, uerr := s.store.AddSandbox(ctx, inst, since); uerr == nil {
						if !known {
							_ = s.store.OpenReplicas(ctx, saved, since) // Its history may have been removed.
						}
						s.syncSandboxHostRecord(ctx, saved, nil, false, 0, false)
					}
				}
				// Providers can omit deleted machines from the list. Confirm each
				// absence explicitly before treating the machine as deleted.
				for _, sb := range byID {
					if sb.HostID == "" || sb.State == sandbox.StateDeleted {
						continue
					}
					if h, err := s.store.GetHost(ctx, sb.HostID); err == nil && h.Sandbox != nil {
						if sb.ProviderID == protocol.SandboxProviderBoat {
							s.reconcileBoatState(ctx, h, nil)
						} else {
							s.checkSandboxGone(ctx, h)
						}
					}
				}
				if refreshed, rerr := s.store.ListSandboxes(ctx, p.ProviderID); rerr == nil {
					persisted = refreshed
				}
			}
		}
		return protocol.SandboxListResult{Sandboxes: persisted}, nil

	case protocol.MethodSandboxCreate:
		p, err := decodeParams[protocol.SandboxCreateParams](req.Params)
		if err != nil {
			return nil, err
		}
		since := s.store.SandboxRemovals()
		createParams := p
		if s.cfg.SkipSandboxBootstrap {
			createParams.SkipBootstrap = true
		}
		if p.ProviderID == protocol.SandboxProviderBoat && createParams.TTLSeconds <= 0 {
			createParams.TTLSeconds = s.effectiveBoatTTLSeconds(ctx, &protocol.HostSandboxMeta{
				ProviderID:           protocol.SandboxProviderBoat,
				AutoStopIdleMs:       p.AutoStopIdleMs,
				AutoStopIdleExplicit: p.AutoStopIdleMs != 0,
			})
		}
		progressCtx := ctx
		if strings.TrimSpace(p.LaunchID) != "" {
			progressCtx = sandbox.WithProgress(ctx, func(step, label, detail, phase string) {
				errMsg := ""
				if phase == "error" {
					errMsg = detail
				}
				s.emitSetupProgress(p.LaunchID, step, label, detail, phase, errMsg)
			})
		}
		inst, err := s.sandboxes.Create(progressCtx, createParams)
		if err != nil {
			s.emitSetupProgress(p.LaunchID, "create_sandbox", sandboxCreateStepLabel(p.ProviderID), "", "error", err.Error())
			return nil, err
		}
		if inst.ProviderID == "" {
			inst.ProviderID = p.ProviderID
		}
		if inst.HostID == "" {
			inst.HostID = sandboxHostID(inst.ProviderID, inst.ID)
		}
		if strings.TrimSpace(inst.Name) == "" {
			inst.Name = firstString(p.Name, fmt.Sprintf("%s-%s", inst.ProviderID, inst.ID))
		}
		launchID, _ := ctx.Value(launchContextKey{}).(string) // p.LaunchID may be one that the app runs.
		s.launches.claimHost(launchID, inst.HostID)           // Before anyone can find it.

		autoStopIdleMs := p.AutoStopIdleMs

		persistCreateAndHint := func(persistCtx context.Context, sb protocol.SandboxInstance, ep *sandbox.EndpointInfo, hasToken bool) (protocol.SandboxInstance, *protocol.Host, error) {
			if ep != nil {
				if ep.HTTPURL != "" {
					sb.HTTPURL = ep.HTTPURL
				}
				if ep.WSURL != "" {
					sb.WSURL = ep.WSURL
				}
			}
			savedSB, uerr := s.store.AddSandbox(persistCtx, sb, since)
			if uerr != nil {
				return sb, nil, uerr
			}
			savedSB.Managed = true
			savedHost := s.syncSandboxHostRecord(persistCtx, savedSB, ep, p.Ephemeral, autoStopIdleMs, hasToken)
			if p.Ephemeral {
				s.freshSandboxes.Store(savedSB.HostID, launchID)
			}
			s.engine.EmitHint(persistCtx, protocol.TableSandboxes, protocol.HintInsert, savedSB.ID, protocol.HintScopes{HostID: savedSB.HostID})
			if savedHost != nil {
				s.engine.EmitHint(persistCtx, protocol.TableHosts, protocol.HintInsert, savedHost.ID, protocol.HintScopes{HostID: savedHost.ID})
			}
			return savedSB, savedHost, nil
		}

		cleanupEphemeral := func(sb protocol.SandboxInstance) {
			sb.ProviderID = protocol.SandboxProviderID(firstString(string(sb.ProviderID), string(inst.ProviderID)))
			sb.ID = firstString(sb.ID, inst.ID)
			sb.HostID = firstString(sb.HostID, inst.HostID)
			sb.Name = firstString(sb.Name, inst.Name)
			block := s.launches.blockOf(launchID)
			if launchID == "" { // It isn't listed yet.
				block = s.sandboxGate.block(sb.HostID, "", time.Now().Add(sandboxCleanupLimit))
				defer block.end()
			}
			_ = s.destroyFailedSetup(ctx, failedSetupHost(sb, true, autoStopIdleMs), block) // Listed with the error.
		}

		handleCreateFailure := func(sb protocol.SandboxInstance, cause error, rpcMsg string) (any, error) {
			if p.Ephemeral {
				cleanupEphemeral(sb)
			} else {
				sb.LastError = cause.Error()
				_, _, _ = persistCreateAndHint(context.WithoutCancel(ctx), sb, nil, false)
			}
			return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, rpcMsg, true)
		}

		var ep *sandbox.EndpointInfo
		hasToken := false
		if !p.SkipBootstrap && !s.cfg.SkipSandboxBootstrap {
			readyInst, werr := s.waitForSandboxRunning(progressCtx, inst.ProviderID, inst, 90*time.Second)
			if werr != nil {
				return handleCreateFailure(readyInst, werr, fmt.Sprintf("sandbox %s failed to reach running state: %v", readyInst.ID, werr))
			}
			inst = readyInst

			adapter, aerr := s.sandboxes.Adapter(inst.ProviderID)
			if aerr == nil && adapter == nil {
				aerr = fmt.Errorf("sandbox adapter %s unavailable", inst.ProviderID)
			}
			if aerr != nil {
				s.emitSetupProgress(p.LaunchID, "bootstrap_novad", "Setting up sandbox daemon", "", "error", aerr.Error())
				return handleCreateFailure(inst, aerr, fmt.Sprintf("sandbox %s started, but failed to set up novad: %v", inst.ID, aerr))
			}
			creds, cerr := s.sandboxes.ResolvedCreds(progressCtx, inst.ProviderID)
			if cerr != nil {
				s.emitSetupProgress(p.LaunchID, "bootstrap_novad", "Setting up sandbox daemon", "", "error", cerr.Error())
				return handleCreateFailure(inst, cerr, fmt.Sprintf("sandbox %s started, but failed to resolve credentials: %v", inst.ID, cerr))
			}
			remoteTok, terr := s.newSandboxToken(ctx, inst.HostID)
			if terr != nil {
				s.emitSetupProgress(p.LaunchID, "bootstrap_novad", "Setting up sandbox daemon", "", "error", terr.Error())
				return handleCreateFailure(inst, terr, fmt.Sprintf("sandbox %s started, but failed to set up novad: %v", inst.ID, terr))
			}
			bootEP, berr := sandbox.BootstrapNovadWithEnv(progressCtx, adapter, creds, inst, s.cfg.NovadBinaryPath, remoteTok, sandbox.DefaultNovadPort, s.sandboxBootstrapEnv())
			if berr != nil {
				return handleCreateFailure(inst, berr, fmt.Sprintf("sandbox %s started, but failed to set up novad: %v", inst.ID, berr))
			}
			if serr := s.hostSecrets.saveSetup(inst.HostID, bootEP); serr != nil {
				return handleCreateFailure(inst, serr, fmt.Sprintf("sandbox %s started, but failed to save its address: %v", inst.ID, serr))
			}
			ep = &bootEP
			hasToken = true
		}
		if ep == nil {
			if resolvedEP, eperr := s.sandboxes.EnsureEndpoint(ctx, inst.ProviderID, inst.ID, sandbox.DefaultNovadPort); eperr == nil {
				ep = &resolvedEP
				if len(resolvedEP.Headers) > 0 || resolvedEP.TokenHeader != "" {
					_ = s.hostSecrets.saveEndpoint(inst.HostID, resolvedEP.Headers, resolvedEP.TokenHeader)
				}
			}
		}

		savedSB, savedHost, err := persistCreateAndHint(ctx, inst, ep, hasToken)
		if err != nil {
			if p.Ephemeral {
				cleanupEphemeral(inst)
			}
			return nil, err
		}
		// Eagerly connect freshly bootstrapped sandbox hosts (best-effort) so they
		// transition immediately to online, start realtime event fan-in, and appear
		// in onlineRemoteHosts for captain.list / thread.list.
		if hasToken && savedHost != nil && s.hosts != nil {
			s.emitSetupProgress(p.LaunchID, "connect_host", "Connecting to sandbox", "Opening RPC & event stream…", "running", "")
			connectCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			if connected, cerr := s.hosts.Connect(connectCtx, savedHost.ID); cerr == nil {
				savedHost = &connected
				s.emitSetupProgress(p.LaunchID, "connect_host", "Connecting to sandbox", "Connected", "done", "")
			} else {
				s.emitSetupProgress(p.LaunchID, "connect_host", "Connecting to sandbox", cerr.Error(), "error", cerr.Error())
			}
			cancel()
		}
		if savedHost != nil {
			s.touchSandboxActivity(savedHost.ID, time.Now().UTC())
		}
		return protocol.SandboxCreateResult{
			Sandbox: savedSB,
			Host:    savedHost,
		}, nil

	case protocol.MethodSandboxStart:
		p, err := decodeParams[protocol.SandboxActionParams](req.Params)
		if err != nil {
			return nil, err
		}
		ctx = byUser(ctx)
		since := s.store.SandboxRemovals()
		providerID, sandboxID, existing, err := s.resolveSandboxTarget(ctx, p.ProviderID, p.SandboxID, p.HostID)
		if err != nil {
			return nil, err
		}
		if providerID == protocol.SandboxProviderBoat && existing.HostID != "" &&
			(existing.State == sandbox.StateStopped || existing.State == sandbox.StateStopping || existing.State == sandbox.StateStarting) {
			if h, err := s.store.GetHost(ctx, existing.HostID); err == nil && h.HasToken && h.Sandbox != nil {
				// Manual Wake and a message in flight share the same connection,
				// bootstrap and host status events.
				if _, err := s.hosts.Connect(ctx, h.ID); err != nil {
					return nil, err
				}
				s.noteSandboxUse(ctx, h.ID)
				return s.store.GetSandbox(ctx, sandboxID)
			}
		}
		var unlockLifecycle func()
		if s.sandboxLifecycleLocks != nil && sandboxID != "" {
			unlockLifecycle = s.sandboxLifecycleLocks.Lock(sandboxID)
			// Refresh existing sandbox state under the lock in case a concurrent
			// start/wake/reconcile updated it while we waited.
			if refreshed, ok := s.sandboxRecord(ctx, providerID, sandboxID, existing.HostID); ok {
				existing = refreshed
			}
		}
		releaseLifecycle := func() {
			if unlockLifecycle != nil {
				unlockLifecycle()
				unlockLifecycle = nil
			}
		}
		defer releaseLifecycle()
		var hostMeta *protocol.HostSandboxMeta
		if existing.HostID != "" {
			if h, herr := s.store.GetHost(ctx, existing.HostID); herr == nil {
				if h.Kind == protocol.HostKindMachine {
					return nil, refuse(protocol.ErrCodeConflict, "%s is a machine of its own, not sandbox %s.", s.machineName(ctx, h.ID), sandboxID)
				}
				hostMeta = h.Sandbox
			}
		}
		inst, boatTTL, ttlApplied, err := s.startSandbox(ctx, providerID, sandboxID, hostMeta)
		if err != nil {
			return nil, err
		}
		if inst.ProviderID == "" {
			inst.ProviderID = providerID
		}
		if inst.HostID == "" {
			inst.HostID = firstString(existing.HostID, sandboxHostID(providerID, sandboxID))
		}
		if inst.Name == "" {
			inst.Name = existing.Name
		}
		if inst.State == "" {
			inst.State = sandbox.StateRunning
		}

		persistStartAndHint := func(persistCtx context.Context, sb protocol.SandboxInstance, ep *sandbox.EndpointInfo, hasToken bool) (protocol.SandboxInstance, error) {
			if ep != nil {
				if ep.HTTPURL != "" {
					sb.HTTPURL = ep.HTTPURL
				}
				if ep.WSURL != "" {
					sb.WSURL = ep.WSURL
				}
			}
			savedSB, uerr := s.store.AddSandbox(persistCtx, sb, since)
			if uerr != nil {
				return sb, uerr
			}
			emptyCache := []protocol.Thread{}
			savedHost := s.syncSandboxHostRecordWithCache(persistCtx, savedSB, ep, false, 0, hasToken, &emptyCache)
			s.engine.EmitHint(persistCtx, protocol.TableSandboxes, protocol.HintUpdate, savedSB.ID, protocol.HintScopes{HostID: savedSB.HostID})
			if savedHost != nil {
				s.engine.EmitHint(persistCtx, protocol.TableHosts, protocol.HintUpdate, savedHost.ID, protocol.HintScopes{HostID: savedHost.ID})
			}
			if ep != nil && savedHost == nil {
				return savedSB, protocol.NewRPCError(protocol.ErrCodeUnavailable, fmt.Sprintf("sandbox %s started, but failed to save its address", savedSB.ID), true)
			} else if ep != nil && s.hosts != nil {
				s.hosts.ReplaceIdentity(*savedHost, ep.NovadID)
			}
			return savedSB, nil
		}

		readyInst, werr := s.waitForSandboxRunning(ctx, providerID, inst, 90*time.Second)
		if werr != nil {
			readyInst.LastError = werr.Error()
			_, _ = persistStartAndHint(context.WithoutCancel(ctx), readyInst, nil, false)
			return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, fmt.Sprintf("sandbox %s failed to reach running state: %v", readyInst.ID, werr), true)
		}
		if inst, err = s.startFreshIfHung(ctx, hostMeta, readyInst, boatTTL); err != nil {
			return nil, err
		}
		renewedBoatTTL := ttlApplied
		if providerID == protocol.SandboxProviderBoat && !renewedBoatTTL && boatTTL > 0 {
			kaCtx, kaCancel := context.WithTimeout(ctx, 5*time.Second)
			if kerr := s.sandboxes.KeepAlive(kaCtx, protocol.SandboxProviderBoat, inst.ID, boatTTL); kerr == nil {
				renewedBoatTTL = true
			}
			kaCancel()
		}

		var ep *sandbox.EndpointInfo
		hasToken := false
		alreadyHealthy := false
		if existing.State == sandbox.StateRunning && inst.State == sandbox.StateRunning &&
			inst.HostID != "" && s.hosts != nil {
			if providerID == protocol.SandboxProviderBoat && hostMeta != nil {
				needed, err := s.needsNovad(ctx, protocol.Host{ID: inst.HostID, Kind: protocol.HostKindSandbox, Sandbox: hostMeta}, s.execIn(ctx, hostMeta), true)
				if err != nil {
					return nil, err
				}
				alreadyHealthy = !needed
				if now, ok := s.sandboxRecord(ctx, providerID, sandboxID, inst.HostID); ok {
					existing = now // The look can have found another address.
				}
			} else {
				probeCtx, probeCancel := context.WithTimeout(ctx, 4*time.Second)
				health, herr := s.hosts.ProbeHostHealth(probeCtx, inst.HostID)
				probeCancel()
				if herr == nil && s.mayStay(hostMeta, health) {
					locked, _ := s.lockedOut(ctx, inst.HostID) // An unclear answer is no reason to restart it.
					alreadyHealthy = !locked
				}
			}
			if alreadyHealthy {
				hasToken = true
				// Preserve the saved novad proxy URLs instead of overwriting them
				// with the provider's machine URL returned by Start/Get.
				if existing.HTTPURL != "" {
					inst.HTTPURL = existing.HTTPURL
				}
				if existing.WSURL != "" {
					inst.WSURL = existing.WSURL
				}
			}
		}
		if !s.cfg.SkipSandboxBootstrap && !alreadyHealthy {
			if adapter, aerr := s.sandboxes.Adapter(inst.ProviderID); aerr == nil && adapter != nil {
				creds, cerr := s.sandboxes.ResolvedCreds(ctx, inst.ProviderID)
				if cerr != nil {
					inst.LastError = cerr.Error()
					_, _ = persistStartAndHint(context.WithoutCancel(ctx), inst, nil, false)
					return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, fmt.Sprintf("sandbox %s started, but failed to resolve credentials: %v", inst.ID, cerr), true)
				}
				remoteTok, terr := s.hostSecrets.bootstrapToken(inst.HostID)
				if terr != nil {
					inst.LastError = terr.Error()
					_, _ = persistStartAndHint(context.WithoutCancel(ctx), inst, nil, false)
					return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, fmt.Sprintf("sandbox %s started, but failed to set up novad: %v", inst.ID, terr), true)
				}
				bootEP, berr := sandbox.BootstrapNovadWithEnv(ctx, adapter, creds, inst, s.cfg.NovadBinaryPath, remoteTok, sandbox.DefaultNovadPort, s.sandboxBootstrapEnv())
				if berr != nil {
					inst.LastError = berr.Error()
					_, _ = persistStartAndHint(context.WithoutCancel(ctx), inst, nil, false)
					s.noteSetupFailed(ctx, inst.HostID)
					return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, fmt.Sprintf("sandbox %s started, but failed to set up novad: %v", inst.ID, berr), true)
				}
				ep = &bootEP
				hasToken = true
				ep.NovadID = s.novadIDAfterSetup(inst.HostID, s.execIn(ctx, &protocol.HostSandboxMeta{ProviderID: inst.ProviderID, SandboxID: inst.ID}))
				if serr := s.hostSecrets.saveSetup(inst.HostID, bootEP); serr != nil {
					inst.LastError = serr.Error()
					_, _ = persistStartAndHint(context.WithoutCancel(ctx), inst, nil, false)
					return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, fmt.Sprintf("sandbox %s started, but failed to save its address: %v", inst.ID, serr), true)
				}
			}
		}
		if ep == nil && !alreadyHealthy {
			if resolvedEP, eperr := s.sandboxes.EnsureEndpoint(ctx, providerID, sandboxID, sandbox.DefaultNovadPort); eperr == nil {
				ep = &resolvedEP
				if len(resolvedEP.Headers) > 0 || resolvedEP.TokenHeader != "" {
					_ = s.hostSecrets.saveEndpoint(inst.HostID, resolvedEP.Headers, resolvedEP.TokenHeader)
				}
			}
		}

		savedSB, err := persistStartAndHint(ctx, inst, ep, hasToken)
		if err != nil {
			return nil, err
		}
		// Release sandboxLifecycleLocks BEFORE calling s.hosts.Connect so we never
		// hold sandboxLifecycleLocks while acquiring hosts.Manager's outer lockHost.
		releaseLifecycle()
		var connectErr error
		if hasToken && savedSB.HostID != "" && s.hosts != nil {
			connectCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			_, connectErr = s.hosts.Connect(connectCtx, savedSB.HostID)
			cancel()
		}
		if savedSB.HostID != "" {
			now := time.Now().UTC()
			s.touchSandboxActivity(savedSB.HostID, now)
			if providerID == protocol.SandboxProviderBoat && renewedBoatTTL && boatTTL > 0 {
				s.markSandboxActivityRenewed(savedSB.HostID, now, boatTTL)
			}
		}
		if connectErr != nil {
			return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, fmt.Sprintf("sandbox %s runs, but the hub can't connect to it: %v", savedSB.ID, connectErr), true)
		}
		s.noteSandboxUse(ctx, savedSB.HostID)
		return savedSB, nil

	case protocol.MethodSandboxStop:
		p, err := decodeParams[protocol.SandboxActionParams](req.Params)
		if err != nil {
			return nil, err
		}
		since := s.store.SandboxRemovals()
		providerID, sandboxID, existing, err := s.resolveSandboxTarget(ctx, p.ProviderID, p.SandboxID, p.HostID)
		if err != nil {
			return nil, err
		}
		hostID := firstString(existing.HostID, sandboxHostID(providerID, sandboxID))
		s.endReconnect(hostID)
		if providerID == protocol.SandboxProviderBoat && s.hosts != nil {
			if h, herr := s.store.GetHost(ctx, hostID); herr == nil && h.Sandbox != nil && h.Sandbox.SandboxID == sandboxID && h.Sandbox.ProviderID == providerID {
				cached, ok := s.snapshotRemoteThreadsForHost(ctx, hostID)
				if !ok {
					cached = s.knownBoatThreads(hostID)
				}
				if err := s.sleepSandboxHost(byUser(ctx), h, cached); err != nil {
					return nil, err
				}
				return protocol.OKResult{OK: true}, nil
			}
		}
		var cachedPtr *[]protocol.Thread
		if hostID != "" {
			if snapped, ok := s.snapshotRemoteThreadsForHost(ctx, hostID); ok {
				cachedPtr = &snapped
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// A stop that has begun finishes, whether or not the caller still waits.
		// Otherwise the sandbox could run on without its novad.
		ctx = context.WithoutCancel(ctx)
		stopCtx, cancel := context.WithTimeout(ctx, sandboxStopTimeout(providerID))
		defer cancel()
		if hostID != "" && s.hosts != nil {
			_, _ = s.hosts.Disconnect(stopCtx, hostID)
		}
		inst, err := s.sandboxes.Stop(stopCtx, providerID, sandboxID)
		if err != nil {
			s.reconnectRunningSandbox(hostID)
			return nil, err
		}
		if inst.ProviderID == "" {
			inst.ProviderID = providerID
		}
		if inst.HostID == "" {
			inst.HostID = firstString(hostID, sandboxHostID(providerID, sandboxID))
		}
		if inst.Name == "" {
			inst.Name = existing.Name
		}
		if inst.State == "" {
			inst.State = sandbox.StateStopped
		}

		savedSB, err := s.store.AddSandbox(ctx, inst, since)
		if err != nil {
			return nil, err
		}
		savedHost := s.syncSandboxHostRecordWithCache(ctx, savedSB, nil, false, 0, false, cachedPtr)
		if cachedPtr != nil && savedSB.HostID != "" {
			for _, th := range *cachedPtr {
				if th.ID != "" {
					th.HostID = savedSB.HostID
					s.rememberRemoteThreadInfo(th, savedSB.HostID)
				}
			}
		}
		s.engine.EmitHint(ctx, protocol.TableSandboxes, protocol.HintUpdate, savedSB.ID, protocol.HintScopes{HostID: savedSB.HostID})
		if savedHost != nil {
			s.engine.EmitHint(ctx, protocol.TableHosts, protocol.HintUpdate, savedHost.ID, protocol.HintScopes{HostID: savedHost.ID})
		}
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodSandboxDelete, protocol.MethodSandboxDeletePreview:
		p, err := decodeParams[protocol.SandboxDeleteParams](req.Params)
		if err != nil {
			return nil, err
		}
		providerID, sandboxID, existing, err := s.resolveSandboxTarget(ctx, p.ProviderID, p.SandboxID, p.HostID)
		if err != nil {
			return nil, err
		}
		hostID := firstString(existing.HostID, p.HostID)
		if hostID == "" && providerID != "" && sandboxID != "" {
			hostID = sandboxHostID(providerID, sandboxID)
		}
		host := s.sandboxHost(ctx, providerID, sandboxID, hostID, existing.Name)
		if _, gone := s.deletedMachine(hostID); hostID != "" && !gone {
			if err := s.errIfCaptainsLinked(ctx, host, req.Method == protocol.MethodSandboxDeletePreview); err != nil {
				return nil, err
			}
		}
		if req.Method == protocol.MethodSandboxDeletePreview {
			gone := s.checkSandboxGone(ctx, host)
			onlyRemove := gone || s.isOfOtherLogin(ctx, host)
			preview := s.copySandboxChats(ctx, host, nil, true) // It may yet turn out to be gone.
			if gone || preview.Copy == protocol.SandboxCopyGone { // The copy may find out first.
				preview.OnlyRemove, preview.Copy = true, protocol.SandboxCopyGone
			} else if preview.OnlyRemove = onlyRemove; onlyRemove {
				_, preview.MadeWith, _ = s.store.SandboxLogin(ctx, sandboxID)
			}
			return preview.SandboxDeletePreview, nil
		}
		if err := s.deleteSandboxKeepingChats(ctx, host, p.Agreed, p.Confirm, p.AllowHistoryLoss); err != nil {
			return nil, err
		}
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodSandboxFork:
		p, err := decodeParams[protocol.SandboxForkParams](req.Params)
		if err != nil {
			return nil, err
		}
		since := s.store.SandboxRemovals()
		providerID, sandboxID, existing, err := s.resolveSandboxTarget(ctx, p.ProviderID, p.SandboxID, p.HostID)
		if err != nil {
			return nil, err
		}
		inst, err := s.sandboxes.Fork(ctx, providerID, sandboxID, p.Name)
		if err != nil {
			return nil, err
		}
		if inst.ProviderID == "" {
			inst.ProviderID = providerID
		}
		if inst.HostID == "" {
			inst.HostID = sandboxHostID(inst.ProviderID, inst.ID)
		}
		if inst.Name == "" {
			inst.Name = firstString(p.Name, fmt.Sprintf("%s-fork-%s", existing.Name, inst.ID))
		}

		deleteFailedFork := func() {
			block := s.sandboxGate.block(inst.HostID, "", time.Now().Add(sandboxCleanupLimit))
			defer block.end()
			_ = s.destroyFailedSetup(ctx, failedSetupHost(inst, false, 0), block) // Listed with the error.
		}

		// Wait until the forked sandbox reaches running state; delete it on boot
		// failure so failed forks never leave orphaned billable VMs (autopr pattern).
		if !s.cfg.SkipSandboxBootstrap && inst.State != sandbox.StateRunning {
			readyFork, werr := s.waitForSandboxRunning(ctx, inst.ProviderID, inst, 90*time.Second)
			if werr != nil {
				deleteFailedFork()
				return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, fmt.Sprintf("forked sandbox %s failed to boot: %v", inst.ID, werr), true)
			}
			inst = readyFork
		}

		var ep *sandbox.EndpointInfo
		hasToken := false
		if !s.cfg.SkipSandboxBootstrap {
			// Boat forks restore disk state only — novad is not running on the copy
			// and needs a fresh host token + bootstrap before the fork is usable.
			adapter, aerr := s.sandboxes.Adapter(inst.ProviderID)
			if aerr != nil || adapter == nil {
				deleteFailedFork()
				return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, fmt.Sprintf("forked sandbox %s adapter unavailable: %v", inst.ID, aerr), true)
			}
			creds, cerr := s.sandboxes.ResolvedCreds(ctx, inst.ProviderID)
			if cerr != nil {
				deleteFailedFork()
				return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, fmt.Sprintf("forked sandbox %s failed to resolve credentials: %v", inst.ID, cerr), true)
			}
			remoteTok, terr := s.newSandboxToken(ctx, inst.HostID)
			if terr != nil {
				deleteFailedFork()
				return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, fmt.Sprintf("forked sandbox %s failed to save its token: %v", inst.ID, terr), true)
			}
			bootEP, berr := sandbox.BootstrapNovadWithEnv(ctx, adapter, creds, inst, s.cfg.NovadBinaryPath, remoteTok, sandbox.DefaultNovadPort, s.sandboxBootstrapEnv())
			if berr != nil {
				deleteFailedFork()
				return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, fmt.Sprintf("forked sandbox %s failed to bootstrap novad: %v", inst.ID, berr), true)
			}
			ep = &bootEP
			if bootEP.HTTPURL != "" {
				inst.HTTPURL = bootEP.HTTPURL
			}
			if bootEP.WSURL != "" {
				inst.WSURL = bootEP.WSURL
			}
			if serr := s.hostSecrets.saveSetup(inst.HostID, bootEP); serr != nil {
				deleteFailedFork()
				return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, fmt.Sprintf("forked sandbox %s failed to save its address: %v", inst.ID, serr), true)
			}
			hasToken = true
		} else {
			if resolvedEP, eperr := s.sandboxes.EnsureEndpoint(ctx, inst.ProviderID, inst.ID, sandbox.DefaultNovadPort); eperr == nil {
				ep = &resolvedEP
				if resolvedEP.HTTPURL != "" {
					inst.HTTPURL = resolvedEP.HTTPURL
				}
				if resolvedEP.WSURL != "" {
					inst.WSURL = resolvedEP.WSURL
				}
			}
			if existing.HostID != "" {
				if tok, eh, th, lerr := s.hostSecrets.Lookup(existing.HostID); lerr == nil && tok != "" {
					if ep != nil && len(ep.Headers) > 0 {
						eh = ep.Headers
					}
					if ep != nil && ep.TokenHeader != "" {
						th = ep.TokenHeader
					}
					hasToken = s.hostSecrets.Save(inst.HostID, tok, eh, th) == nil
				}
			}
		}

		savedSB, err := s.store.AddSandbox(ctx, inst, since)
		if err != nil {
			return nil, err
		}
		savedSB.ForkedFrom = cmp.Or(existing.HostID, sandboxHostID(providerID, sandboxID))
		savedHost := s.syncSandboxHostRecord(ctx, savedSB, ep, false, 0, hasToken)
		s.engine.EmitHint(ctx, protocol.TableSandboxes, protocol.HintInsert, savedSB.ID, protocol.HintScopes{HostID: savedSB.HostID})
		if savedHost != nil {
			s.engine.EmitHint(ctx, protocol.TableHosts, protocol.HintInsert, savedHost.ID, protocol.HintScopes{HostID: savedHost.ID})
		}
		if hasToken && savedHost != nil && s.hosts != nil {
			connectCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			if connected, cerr := s.hosts.Connect(connectCtx, savedHost.ID); cerr == nil {
				savedHost = &connected
			}
			cancel()
		}
		if savedHost != nil {
			s.touchSandboxActivity(savedHost.ID, time.Now().UTC())
		}
		return protocol.SandboxCreateResult{
			Sandbox: savedSB,
			Host:    savedHost,
		}, nil

	case protocol.MethodSandboxSnapshotCreate:
		p, err := decodeParams[protocol.SandboxSnapshotCreateParams](req.Params)
		if err != nil {
			return nil, err
		}
		providerID, sandboxID, existing, err := s.sandboxForUse(ctx, p.ProviderID, p.SandboxID, p.HostID)
		if err != nil {
			return nil, err
		}
		snap, err := s.sandboxes.CreateSnapshot(ctx, providerID, sandboxID, p.Name)
		if err == nil {
			s.noteSandboxUse(ctx, existing.HostID)
		}
		return snap, err

	case protocol.MethodSandboxSnapshotList:
		p, err := decodeParams[protocol.SandboxSnapshotListParams](req.Params)
		if err != nil {
			return nil, err
		}
		snaps, err := s.sandboxes.ListSnapshots(ctx, p.ProviderID)
		if err != nil {
			return nil, err
		}
		return protocol.SandboxSnapshotListResult{Snapshots: snaps}, nil

	case protocol.MethodSandboxSnapshotDelete:
		p, err := decodeParams[protocol.SandboxSnapshotDeleteParams](req.Params)
		if err != nil {
			return nil, err
		}
		providerID := p.ProviderID
		if providerID == "" {
			providerID = protocol.SandboxProviderBoat
		}
		if err := s.sandboxes.DeleteSnapshot(ctx, providerID, p.Name); err != nil {
			return nil, err
		}
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodSandboxStreamURL:
		p, err := decodeParams[protocol.SandboxStreamURLParams](req.Params)
		if err != nil {
			return nil, err
		}
		providerID, sandboxID, existing, err := s.sandboxForUse(ctx, p.ProviderID, p.SandboxID, p.HostID)
		if err != nil {
			return nil, err
		}
		surface := strings.ToLower(strings.TrimSpace(p.Surface))
		if surface == "" {
			surface = "desktop"
		}
		adapter, err := s.sandboxes.Adapter(providerID)
		if err != nil {
			return nil, err
		}
		caps := adapter.Info().Capabilities
		if !(surface == "desktop" && caps.SupportsDesktopURL || surface == "browser" && caps.SupportsBrowserURL) {
			return nil, fmt.Errorf("%w: %s does not support %s streams", sandbox.ErrNotSupported, providerID, surface)
		}
		if strings.EqualFold(strings.TrimSpace(existing.State), sandbox.StateStopped) {
			var hostMeta *protocol.HostSandboxMeta
			if existing.HostID != "" {
				if h, herr := s.store.GetHost(ctx, existing.HostID); herr == nil {
					hostMeta = h.Sandbox
				}
			}
			if started, boatTTL, ttlApplied, serr := s.startSandbox(ctx, providerID, sandboxID, hostMeta); serr == nil {
				_, _ = s.waitForSandboxRunning(ctx, providerID, started, 90*time.Second)
				if providerID == protocol.SandboxProviderBoat && boatTTL > 0 {
					renewed := ttlApplied
					if !renewed {
						kaCtx, kaCancel := context.WithTimeout(ctx, 5*time.Second)
						if kerr := s.sandboxes.KeepAlive(kaCtx, protocol.SandboxProviderBoat, started.ID, boatTTL); kerr == nil {
							renewed = true
						}
						kaCancel()
					}
					if renewed && existing.HostID != "" {
						s.markSandboxActivityRenewed(existing.HostID, time.Now().UTC(), boatTTL)
					}
				}
			}
		}
		streamURL, err := s.sandboxes.StreamURL(ctx, providerID, sandboxID, surface)
		if err != nil {
			return nil, err
		}
		if existing.HostID != "" {
			s.noteSandboxUse(ctx, existing.HostID)
			s.touchSandboxActivity(existing.HostID, time.Now().UTC())
		}
		return protocol.SandboxStreamURLResult{
			URL:       streamURL,
			Surface:   surface,
			SandboxID: sandboxID,
		}, nil

	case protocol.MethodSandboxOAuthStart:
		p, err := decodeParams[protocol.SandboxOAuthStartParams](req.Params)
		if err != nil {
			return nil, err
		}
		providerID := p.ProviderID
		if providerID == "" {
			providerID = protocol.SandboxProviderBoat
		}
		if providerID != protocol.SandboxProviderBoat {
			return nil, fmt.Errorf("%w: %s does not support OAuth sign-in", sandbox.ErrNotSupported, providerID)
		}
		oauth := s.sandboxes.BoatOAuth()
		if oauth == nil {
			return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, "boat oauth manager unavailable", false)
		}
		st, err := oauth.StartFlow(ctx, sandbox.BoatOAuthStartOptions{
			Mode:         p.Mode,
			Email:        p.Email,
			ClientID:     p.ClientID,
			ClientSecret: p.ClientSecret,
			BaseURL:      p.BaseURL,
			Org:          p.Org,
			RedirectURI:  p.RedirectURI,
		})
		if err != nil {
			return nil, err
		}
		return boatOAuthStatusResult(providerID, st), nil

	case protocol.MethodSandboxOAuthComplete:
		p, err := decodeParams[protocol.SandboxOAuthCompleteParams](req.Params)
		if err != nil {
			return nil, err
		}
		providerID := p.ProviderID
		if providerID == "" {
			providerID = protocol.SandboxProviderBoat
		}
		if providerID != protocol.SandboxProviderBoat {
			return nil, fmt.Errorf("%w: %s does not support OAuth sign-in", sandbox.ErrNotSupported, providerID)
		}
		oauth := s.sandboxes.BoatOAuth()
		if oauth == nil {
			return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, "boat oauth manager unavailable", false)
		}
		st, err := oauth.CompleteFlow(ctx, sandbox.BoatOAuthCompleteRequest{
			State:            p.State,
			Code:             p.Code,
			Error:            p.Error,
			ErrorDescription: p.ErrorDescription,
		})
		if err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableSandboxes, protocol.HintUpdate, string(providerID), protocol.HintScopes{})
		return boatOAuthStatusResult(providerID, st), nil

	case protocol.MethodSandboxOAuthStatus:
		var p protocol.SandboxOAuthStatusParams
		if len(req.Params) > 0 {
			var err error
			p, err = decodeParams[protocol.SandboxOAuthStatusParams](req.Params)
			if err != nil {
				return nil, err
			}
		}
		providerID := p.ProviderID
		if providerID == "" {
			providerID = protocol.SandboxProviderBoat
		}
		if providerID != protocol.SandboxProviderBoat {
			return nil, fmt.Errorf("%w: %s does not support OAuth sign-in", sandbox.ErrNotSupported, providerID)
		}
		oauth := s.sandboxes.BoatOAuth()
		if oauth == nil {
			return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, "boat oauth manager unavailable", false)
		}
		return boatOAuthStatusResult(providerID, oauth.Status()), nil

	case protocol.MethodSandboxOAuthDisconnect:
		var p protocol.SandboxOAuthDisconnectParams
		if len(req.Params) > 0 {
			var err error
			p, err = decodeParams[protocol.SandboxOAuthDisconnectParams](req.Params)
			if err != nil {
				return nil, err
			}
		}
		providerID := p.ProviderID
		if providerID == "" {
			providerID = protocol.SandboxProviderBoat
		}
		if providerID != protocol.SandboxProviderBoat {
			return nil, fmt.Errorf("%w: %s does not support OAuth sign-in", sandbox.ErrNotSupported, providerID)
		}
		oauth := s.sandboxes.BoatOAuth()
		if oauth == nil {
			return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, "boat oauth manager unavailable", false)
		}
		if err := oauth.Disconnect(ctx); err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableSandboxes, protocol.HintUpdate, string(providerID), protocol.HintScopes{})
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodSandboxExec:
		p, err := decodeParams[protocol.SandboxExecParams](req.Params)
		if err != nil {
			return nil, err
		}
		providerID, sandboxID, existing, err := s.sandboxForUse(ctx, p.ProviderID, p.SandboxID, p.HostID)
		if err != nil {
			return nil, err
		}
		hostID := sandboxHostID(providerID, sandboxID) // Of the sandbox that runs it, whatever p.HostID is.
		leave, err := s.enterSandbox(ctx, hostID, req.Method)
		if err != nil {
			return nil, err
		}
		defer leave()
		result, err := s.sandboxes.Exec(ctx, providerID, sandboxID, p)
		if err == nil {
			s.noteSandboxUse(ctx, existing.HostID)
		}
		return result, err
	}
	return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, req.Method, false)
}

// lockedOut reports whether a sandbox's novad refuses every token that the hub
// has for it. An error says that it isn't clear.
func (s *Server) lockedOut(ctx context.Context, hostID string) (bool, error) {
	if _, _, _, err := s.hostSecrets.logins(hostID); err != nil {
		return true, nil // The bootstrap reports it before it changes anything.
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	err := s.hosts.CheckLogin(ctx, hostID)
	if errors.Is(err, hosts.ErrTokenRefused) {
		return true, nil
	}
	return false, err
}

// newSandboxToken is bootstrapToken for a sandbox that has no host record yet.
func (s *Server) newSandboxToken(ctx context.Context, hostID string) (token string, err error) {
	s.hosts.WithHostLock(ctx, hostID, func(func()) { token, err = s.hostSecrets.bootstrapToken(hostID) })
	return token, err
}

// sandboxBootstrapEnv tells the novad of a managed sandbox to ask this hub for
// the GitHub login when git or gh needs it. The login itself is not passed: it
// would outlive a sign-out, and the preference being turned off.
func (s *Server) sandboxBootstrapEnv() map[string]string {
	return map[string]string{sandboxgithub.EnvEnable: "1"}
}

func boatOAuthStatusResult(providerID protocol.SandboxProviderID, st sandbox.BoatOAuthStatus) protocol.SandboxOAuthStatusResult {
	return protocol.SandboxOAuthStatusResult{
		ProviderID:       providerID,
		ClientConfigured: st.ClientConfigured,
		Connected:        st.Connected,
		Revoked:          st.Revoked,
		Pending:          st.Pending,
		FlowID:           st.FlowID,
		Mode:             st.Mode,
		AuthURL:          st.AuthURL,
		VerificationURI:  st.VerificationURI,
		UserCode:         st.UserCode,
		CodeExpiresAt:    st.CodeExpiresAt,
		IntervalSeconds:  st.IntervalSeconds,
		RedirectURI:      st.RedirectURI,
		Login:            st.Login,
		Email:            st.Email,
		ExpiresAt:        st.ExpiresAt,
		LastError:        st.LastError,
	}
}

func (s *Server) emitSetupProgress(launchID, step, label, detail, phase, errMsg string) {
	launchID = strings.TrimSpace(launchID)
	if launchID == "" || s.engine == nil {
		return
	}
	if s.launches.setStep(launchID, step, label, detail, phase, errMsg) {
		return // clients follow the launch record
	}
	s.engine.PublishRealtime(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Kind:      protocol.DeltaSetupProgress,
			Timestamp: time.Now().UTC(),
			SetupProgress: &protocol.SetupProgressDelta{
				LaunchID: launchID,
				Step:     step,
				Label:    label,
				Detail:   detail,
				Phase:    phase,
				Error:    errMsg,
			},
		},
	})
}

func sandboxCreateStepLabel(providerID protocol.SandboxProviderID) string {
	switch providerID {
	case protocol.SandboxProviderDocker:
		return "Starting Docker container"
	case protocol.SandboxProviderBoat:
		return "Creating cloud VM"
	default:
		return "Creating sandbox"
	}
}

func sandboxHostID(providerID protocol.SandboxProviderID, sandboxID string) string {
	return fmt.Sprintf("sbx_%s_%s", strings.TrimSpace(string(providerID)), strings.TrimSpace(sandboxID))
}

func (s *Server) waitForSandboxRunning(
	ctx context.Context,
	providerID protocol.SandboxProviderID,
	inst protocol.SandboxInstance,
	timeout time.Duration,
) (protocol.SandboxInstance, error) {
	checkState := func(cur protocol.SandboxInstance) (bool, error) {
		state := strings.ToLower(strings.TrimSpace(cur.State))
		switch state {
		case sandbox.StateRunning:
			return true, nil
		case sandbox.StateDeleted, "destroyed":
			return false, fmt.Errorf("sandbox %s entered %s state: %w", cur.ID, state, sandbox.ErrSandboxNotFound)
		case "failed", sandbox.StateError:
			if msg := strings.TrimSpace(cur.LastError); msg != "" {
				return false, fmt.Errorf("sandbox %s entered %s state: %s", cur.ID, state, msg)
			}
			return false, fmt.Errorf("sandbox %s entered %s state", cur.ID, state)
		default:
			return false, nil
		}
	}

	if ready, err := checkState(inst); ready || err != nil {
		if err != nil {
			sandbox.ReportProgress(ctx, "wait_running", "Waiting for sandbox to boot", err.Error(), "error")
		} else {
			sandbox.ReportProgress(ctx, "wait_running", "Waiting for sandbox to boot", "Sandbox running", "done")
		}
		return inst, err
	}

	initDetail := "Waiting for sandbox…"
	if st := strings.TrimSpace(inst.State); st != "" {
		initDetail = fmt.Sprintf("State: %s…", st)
	}
	sandbox.ReportProgress(ctx, "wait_running", "Waiting for sandbox to boot", initDetail, "running")

	if timeout <= 0 {
		timeout = 90 * time.Second
	}
	interval := sandboxWaitPollInterval
	if interval <= 0 {
		interval = 1500 * time.Millisecond
	}

	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	origProviderID := inst.ProviderID
	if origProviderID == "" {
		origProviderID = providerID
	}
	origHostID := inst.HostID
	origName := inst.Name

	cur := inst
	var lastErr error
	for {
		select {
		case <-waitCtx.Done():
			var err error
			if lastErr != nil {
				err = fmt.Errorf("timed out waiting for sandbox %s to reach running state (state=%q, last error: %w): %w", cur.ID, cur.State, lastErr, waitCtx.Err())
			} else {
				err = fmt.Errorf("timed out waiting for sandbox %s to reach running state (state=%q): %w", cur.ID, cur.State, waitCtx.Err())
			}
			sandbox.ReportProgress(ctx, "wait_running", "Waiting for sandbox to boot", err.Error(), "error")
			return cur, err
		case <-time.After(interval):
		}

		polled, err := s.sandboxes.Get(waitCtx, providerID, cur.ID)
		if err != nil {
			if _, temporary := whyNotReached(err); !temporary {
				if isSandboxNotFound(err) {
					cur.State = sandbox.StateDeleted
				}
				nfErr := fmt.Errorf("sandbox %s failed while starting: %w", cur.ID, err)
				sandbox.ReportProgress(ctx, "wait_running", "Waiting for sandbox to boot", nfErr.Error(), "error")
				return cur, nfErr
			}
			lastErr = err
			continue
		}
		lastErr = nil
		if polled.ProviderID == "" {
			polled.ProviderID = origProviderID
		}
		if polled.HostID == "" {
			polled.HostID = origHostID
		}
		if strings.TrimSpace(polled.Name) == "" {
			polled.Name = origName
		}
		cur = polled
		if ready, err := checkState(cur); ready || err != nil {
			if err != nil {
				sandbox.ReportProgress(ctx, "wait_running", "Waiting for sandbox to boot", err.Error(), "error")
			} else {
				sandbox.ReportProgress(ctx, "wait_running", "Waiting for sandbox to boot", "Sandbox running", "done")
			}
			return cur, err
		}
		state := strings.TrimSpace(cur.State)
		if state == "" {
			state = "starting"
		}
		sandbox.ReportProgress(ctx, "wait_running", "Waiting for sandbox to boot", fmt.Sprintf("State: %s…", state), "running")
	}
}

// sandboxRecord returns the record of a sandbox if it is the one on hostID, or
// any if that is "". Two providers or hosts can have the same sandbox ID. A
// record without a host, from an older hub, is of the host that says so.
func (s *Server) sandboxRecord(ctx context.Context, providerID protocol.SandboxProviderID, sandboxID, hostID string) (protocol.SandboxInstance, bool) {
	sb, err := s.store.GetSandbox(ctx, sandboxID)
	if err == nil && sb.HostID == "" && hostID != "" {
		h, herr := s.store.GetHost(ctx, hostID)
		of := protocol.Host{ID: hostID, Sandbox: &protocol.HostSandboxMeta{ProviderID: sb.ProviderID, SandboxID: sb.ID}}
		if store.SameMachine(h, of) || (errors.Is(herr, store.ErrNotFound) && hostID == sandboxHostID(sb.ProviderID, sb.ID)) {
			sb.HostID = hostID
		}
	}
	if err != nil || (providerID != "" && providerID != sb.ProviderID) || (hostID != "" && hostID != sb.HostID) {
		return protocol.SandboxInstance{}, false
	}
	return sb, true
}

func (s *Server) resolveSandboxTarget(
	ctx context.Context,
	providerID protocol.SandboxProviderID,
	sandboxID, hostID string,
) (protocol.SandboxProviderID, string, protocol.SandboxInstance, error) {
	sandboxID = strings.TrimSpace(sandboxID)
	hostID = strings.TrimSpace(hostID)

	if sb, ok := s.sandboxRecord(ctx, providerID, sandboxID, hostID); ok {
		return sb.ProviderID, sb.ID, sb, nil
	}
	if hostID != "" {
		h, err := s.store.GetHost(ctx, hostID)
		ofHost := err == nil && h.Sandbox != nil && (providerID == "" || providerID == h.Sandbox.ProviderID)
		if ofHost && sandboxID != "" && sandboxID != h.Sandbox.SandboxID {
			// Docker takes a container's name or a short ID too.
			inst, err := s.sandboxes.Get(ctx, h.Sandbox.ProviderID, sandboxID)
			if err != nil && !errors.Is(err, sandbox.ErrSandboxNotFound) {
				return "", "", protocol.SandboxInstance{}, err
			}
			ofHost = err == nil && inst.ID == h.Sandbox.SandboxID
		}
		if ofHost {
			providerID, sandboxID = h.Sandbox.ProviderID, h.Sandbox.SandboxID
			if sb, ok := s.sandboxRecord(ctx, providerID, sandboxID, hostID); ok {
				return providerID, sb.ID, sb, nil
			}
			return providerID, sandboxID, protocol.SandboxInstance{
				ID:         sandboxID,
				ProviderID: providerID,
				HostID:     h.ID,
				Name:       h.Name,
			}, nil
		}
		if all, err := s.store.ListSandboxes(ctx, providerID); err == nil && sandboxID == "" {
			for _, sb := range all {
				if sb.HostID == hostID {
					return sb.ProviderID, sb.ID, sb, nil
				}
			}
		}
	}
	if _, ok := s.sandboxRecord(ctx, providerID, sandboxID, ""); ok {
		return "", "", protocol.SandboxInstance{}, refuse(protocol.ErrCodeNotFound, "The sandbox %s belongs to another machine than %q.", sandboxID, hostID)
	}
	if providerID == "" || sandboxID == "" {
		return "", "", protocol.SandboxInstance{}, protocol.NewRPCError(
			protocol.ErrCodeInvalidRequest,
			"sandboxId (or hostId) and providerId are required",
			false,
		)
	}
	if providerID == protocol.SandboxProviderDocker {
		// Docker takes a container's name or a short ID too, but the hub's records,
		// host IDs and locks go by the full ID.
		usual := sandboxHostID(providerID, sandboxID)
		h, herr := s.store.GetHost(ctx, usual)
		of := protocol.Host{ID: usual, Sandbox: &protocol.HostSandboxMeta{ProviderID: providerID, SandboxID: sandboxID}}
		onlyHost := hostID == "" && herr == nil && store.SameMachine(h, of)
		inst, err := s.sandboxes.Get(ctx, providerID, sandboxID)
		gone := isSandboxNotFound(err) || (err == nil && inst.ID == "")
		switch {
		case gone && !onlyHost:
			// Not to be asked for again: another container can take the name.
			return "", "", protocol.SandboxInstance{}, sandbox.ErrSandboxNotFound
		case err != nil && !gone:
			return "", "", protocol.SandboxInstance{}, err
		case !gone && inst.ID != sandboxID:
			return s.resolveSandboxTarget(ctx, providerID, inst.ID, hostID)
		case onlyHost:
			return s.resolveSandboxTarget(ctx, providerID, sandboxID, usual)
		case (hostID != "" && hostID != usual) || !errors.Is(herr, store.ErrNotFound): // Of another machine.
			return "", "", protocol.SandboxInstance{}, refuse(protocol.ErrCodeNotFound, "The sandbox %s is not on the machine %q.", sandboxID, firstString(hostID, usual))
		}
	}
	// Not the caller's host ID, which could be another machine's.
	return providerID, sandboxID, protocol.SandboxInstance{
		ID:         sandboxID,
		ProviderID: providerID,
		HostID:     sandboxHostID(providerID, sandboxID),
	}, nil
}

// sandboxForUse makes the same machine record as a refresh when an explicit
// provider action arrives first. Use the provider's full ID, never the caller's
// host ID or a Docker alias. The action itself can still fail.
func (s *Server) sandboxForUse(ctx context.Context, provider protocol.SandboxProviderID, id, hostID string) (protocol.SandboxProviderID, string, protocol.SandboxInstance, error) {
	since := s.store.SandboxRemovals()
	provider, id, sb, err := s.resolveSandboxTarget(ctx, provider, id, hostID)
	if err != nil {
		return "", "", sb, err
	}
	// Without a provider record resolveSandboxTarget returns just an identity.
	if sb.State == "" {
		inst, err := s.sandboxes.Get(ctx, provider, id)
		if err != nil {
			return "", "", sb, err
		}
		inst.ID = strings.TrimSpace(inst.ID)
		if inst.ID == "" {
			return "", "", sb, sandbox.ErrSandboxNotFound
		}
		if inst.ID != id {
			// A name may refer to a machine we already know by its full ID.
			id, sb.HostID = inst.ID, ""
			if known, ok := s.sandboxRecord(ctx, provider, id, ""); ok {
				sb.HostID = known.HostID
			}
		}
		inst.ProviderID, inst.HostID = provider, sb.HostID
		sb = inst
	}
	if sb.HostID == "" {
		sb.HostID = sandboxHostID(provider, id)
	}
	if h, err := s.store.GetHost(ctx, sb.HostID); err == nil {
		if h.Sandbox == nil || h.Sandbox.ProviderID != provider || h.Sandbox.SandboxID != id {
			return "", "", sb, store.ErrNotFound
		}
		return provider, id, sb, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return "", "", sb, err
	}
	saved, err := s.store.AddSandbox(ctx, sb, since)
	if err != nil {
		return "", "", sb, err
	}
	if s.syncSandboxHostRecord(ctx, saved, nil, false, 0, false) == nil {
		return "", "", sb, store.ErrNotFound
	}
	return provider, id, saved, nil
}

func (s *Server) syncSandboxHostRecord(
	ctx context.Context,
	sb protocol.SandboxInstance,
	ep *sandbox.EndpointInfo,
	ephemeral bool,
	autoStopIdleMs int64,
	hasToken bool,
) *protocol.Host {
	return s.syncSandboxHostRecordWithCache(ctx, sb, ep, ephemeral, autoStopIdleMs, hasToken, nil)
}

func (s *Server) syncSandboxHostRecordWithCache(
	ctx context.Context,
	sb protocol.SandboxInstance,
	ep *sandbox.EndpointInfo,
	ephemeral bool,
	autoStopIdleMs int64,
	hasToken bool,
	cachedThreads *[]protocol.Thread,
) *protocol.Host {
	hostID := firstString(sb.HostID, sandboxHostID(sb.ProviderID, sb.ID))
	existing, err := s.store.GetHost(ctx, hostID)
	isNew := err != nil
	if !isNew && existing.Kind == protocol.HostKindMachine {
		return nil // Never make another machine a sandbox.
	}

	wasAsleep := runsNothing(existing) // Before h changes the same Sandbox.
	h := existing
	if isNew {
		h = protocol.Host{
			ID:        hostID,
			Name:      firstString(sb.Name, fmt.Sprintf("%s-%s", sb.ProviderID, sb.ID)),
			Kind:      protocol.HostKindSandbox,
			Transport: protocol.HostTransportSandbox,
			Enabled:   true,
			HasToken:  hasToken,
		}
	}
	if h.Name == "" {
		h.Name = firstString(sb.Name, hostID)
	}
	h.Kind = protocol.HostKindSandbox
	if h.Transport == "" {
		h.Transport = protocol.HostTransportSandbox
	}
	if hasToken {
		h.HasToken = true
	}
	if sb.Platform != "" {
		h.Platform = sb.Platform
	}
	if sb.Arch != "" {
		h.Arch = sb.Arch
	}
	if sb.HTTPURL != "" {
		h.HTTPURL = sb.HTTPURL
	}
	if sb.WSURL != "" {
		h.WSURL = sb.WSURL
	}
	if ep != nil {
		applySandboxEndpointToHost(&h, *ep)
	}

	meta := h.Sandbox
	if meta == nil {
		meta = &protocol.HostSandboxMeta{}
	}
	meta.ProviderID = sb.ProviderID
	meta.SandboxID = sb.ID
	meta.Managed = meta.Managed || sb.Managed || sb.ForkedFrom != "" || sb.Labels[sandbox.LabelManaged] == "true"
	if ep != nil {
		meta.NeedsBootstrap, meta.SetupFailed = false, false
	}
	if ep != nil || hasToken {
		meta.StoppedByUser = false
	}
	if sb.ProviderID == protocol.SandboxProviderBoat && sb.State == sandbox.StateRunning {
		if ep != nil || hasToken {
			meta.NeedsBootstrap = false
		} else if meta.SandboxState == sandbox.StateStopped || meta.SandboxState == sandbox.StateStopping || meta.SandboxState == sandbox.StateStarting {
			// An external resume does not restore Nova's port or start novad.
			meta.NeedsBootstrap = true
			h.Status, h.LastError = protocol.HostStatusOffline, ""
		}
	}
	meta.SandboxState = sb.State
	if sb.Size != "" {
		meta.Size = sb.Size
	}
	if sb.Image != "" {
		meta.Image = sb.Image
	}
	if sb.SnapshotID != "" {
		meta.SnapshotID = sb.SnapshotID
	}
	meta.ForkedFrom = cmp.Or(sb.ForkedFrom, meta.ForkedFrom)
	if sb.DesktopURL != "" {
		meta.DesktopURL = sb.DesktopURL
	}
	if ephemeral {
		meta.Ephemeral = true
	}
	if autoStopIdleMs != 0 {
		meta.AutoStopIdleMs = autoStopIdleMs
		meta.AutoStopIdleExplicit = true
	}
	if cachedThreads != nil {
		if len(*cachedThreads) == 0 {
			meta.CachedThreads = nil
		} else {
			meta.CachedThreads = append([]protocol.Thread(nil), (*cachedThreads)...)
		}
	}
	h.Sandbox = meta

	switch strings.ToLower(strings.TrimSpace(sb.State)) {
	case sandbox.StateStopped:
		h.Status = protocol.HostStatusStopped
		h.LastError = ""
	case sandbox.StateStopping:
		h.Status = protocol.HostStatusOffline
		h.LastError = ""
	case sandbox.StateDeleted:
		h.Status = protocol.HostStatusOffline
		if h.LastError == "" {
			h.LastError = "sandbox deleted on provider"
		}
	case sandbox.StateStarting:
		h.Status = protocol.HostStatusProvisioning
	case sandbox.StateError:
		h.Status = protocol.HostStatusError
		h.LastError = sb.LastError
	default:
		if isNew || h.Status == "" || h.Status == protocol.HostStatusStopped || h.Status == protocol.HostStatusProvisioning {
			h.Status = protocol.HostStatusOffline
		}
	}

	saved, uerr := s.store.SaveSandboxHost(ctx, h, sb.ID)
	if uerr != nil {
		return nil
	}
	if !isNew && !wasAsleep && runsNothing(saved) {
		// What its threads do changed with it, and it can't say so itself.
		s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, "", protocol.HintScopes{HostID: hostID})
	}
	return &saved
}

func applySandboxEndpointToHost(h *protocol.Host, ep sandbox.EndpointInfo) {
	if h == nil {
		return
	}
	if ep.HTTPURL != "" {
		h.HTTPURL = ep.HTTPURL
	}
	if ep.WSURL != "" {
		h.WSURL = ep.WSURL
	}
	if ep.TLSRequired {
		h.TLSRequired = true
	}
	if ep.TokenHeader != "" {
		h.TokenHeader = ep.TokenHeader
	}
	if len(ep.Headers) > 0 {
		if h.ExtraHeaders == nil {
			h.ExtraHeaders = make(map[string]string, len(ep.Headers))
		}
		for k, v := range ep.Headers {
			h.ExtraHeaders[k] = v
		}
	}
	if ep.Transport == sandbox.EndpointSSHTunnel && ep.SSH != nil {
		h.Transport = protocol.HostTransportSSH
		target := ep.SSH.Host
		if ep.SSH.User != "" && !strings.Contains(target, "@") {
			target = ep.SSH.User + "@" + target
		}
		h.SSH = &protocol.HostSSHConfig{
			Target:          target,
			Port:            ep.SSH.Port,
			IdentityFile:    ep.SSH.PrivateKeyPath,
			RemotePort:      ep.SSH.RemotePort,
			KeepRemoteAlive: true,
		}
	}
}

// noteSetupFailed has the next use of a sandbox set novad up again, also if an
// older one still runs there and answers.
func (s *Server) noteSetupFailed(ctx context.Context, hostID string) {
	err := s.changeSandboxMeta(context.WithoutCancel(ctx), hostID, func(sb *protocol.HostSandboxMeta) {
		sb.NeedsBootstrap, sb.SetupFailed = true, true
	})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		slog.Error("note that a sandbox needs its setup again", "host", hostID, "err", err)
	}
}

func (s *Server) changeSandboxMeta(ctx context.Context, hostID string, change func(*protocol.HostSandboxMeta)) error {
	_, err := s.store.ChangeHost(ctx, hostID, func(h *protocol.Host) (func() error, error) {
		if h.Sandbox != nil {
			change(h.Sandbox)
		}
		return nil, nil
	})
	return err
}

// setUpNovad starts novad in a sandbox that runs, and saves how to reach it.
func (s *Server) setUpNovad(ctx context.Context, hostID string, inst protocol.SandboxInstance) (sandbox.EndpointInfo, error) {
	adapter, err := s.sandboxes.Adapter(inst.ProviderID)
	if err == nil && adapter == nil {
		err = fmt.Errorf("sandbox adapter %s unavailable", inst.ProviderID)
	}
	if err != nil {
		return sandbox.EndpointInfo{}, fmt.Errorf("failed to set up novad: %w", err)
	}
	creds, err := s.sandboxes.ResolvedCreds(ctx, inst.ProviderID)
	if err != nil {
		return sandbox.EndpointInfo{}, fmt.Errorf("failed to resolve credentials: %w", err)
	}
	token, err := s.hostSecrets.bootstrapToken(hostID)
	if err != nil {
		return sandbox.EndpointInfo{}, fmt.Errorf("failed to set up novad: %w", err)
	}
	ep, err := sandbox.BootstrapNovadWithEnv(ctx, adapter, creds, inst, s.cfg.NovadBinaryPath, token, sandbox.DefaultNovadPort, s.sandboxBootstrapEnv())
	if err != nil {
		s.noteSetupFailed(ctx, hostID)
		return sandbox.EndpointInfo{}, fmt.Errorf("failed to set up novad: %w", err)
	}
	ep.NovadID = s.novadIDAfterSetup(hostID, s.execIn(ctx, &protocol.HostSandboxMeta{ProviderID: inst.ProviderID, SandboxID: inst.ID}))
	if err := s.hostSecrets.saveSetup(hostID, ep); err != nil {
		return sandbox.EndpointInfo{}, fmt.Errorf("failed to save its address: %w", err)
	}
	return ep, nil
}

// novadIDAfterSetup returns who the novad is that the hub has just set up. If that
// can't be read, the hub keeps to the one that it knows, which it mostly still is.
func (s *Server) novadIDAfterSetup(hostID string, exec sandboxExec) string {
	id, err := sandbox.NovadID(exec)
	if err != nil {
		slog.Warn("read who novad is after a setup", "host", hostID, "err", client.WithoutURLSecrets(err.Error()))
	}
	return id
}

// mayStay reports whether a novad that answers can be used as it is. After a
// setup that failed, it is an older one. That one is replaced once it is idle,
// see findOldNovads.
func (s *Server) mayStay(sb *protocol.HostSandboxMeta, health protocol.HealthStatus) bool {
	return sb == nil || !sb.SetupFailed || health.ActiveRuns > 0 || health.ActiveTerminals > 0
}

// wakeSandboxHost is wired into hosts.Manager.Config.SandboxWaker so connecting
// or proxying to a stopped sandbox host automatically starts the sandbox,
// re-bootstraps novad when needed, and resolves its fresh novad endpoint. It
// saves that itself, so Connect has nothing left to change in the host's record.
func (s *Server) wakeSandboxHost(ctx context.Context, host protocol.Host) (func(*protocol.Host), error) {
	if s.sandboxes == nil {
		return nil, errors.New("sandbox registry unavailable")
	}
	if host.Sandbox == nil || host.Sandbox.ProviderID == "" || host.Sandbox.SandboxID == "" {
		return nil, errors.New("host is missing sandbox metadata")
	}
	if s.sandboxLifecycleLocks != nil {
		unlock := s.sandboxLifecycleLocks.Lock(host.Sandbox.SandboxID)
		defer unlock()
	}
	// A start can have set it up while this waited.
	now, err := s.store.GetHost(ctx, host.ID)
	if err != nil {
		return nil, err
	}
	if now.Sandbox != nil && now.Sandbox.SandboxID == host.Sandbox.SandboxID {
		if hosts.NeedsWake(host) && now.Sandbox.SandboxState == sandbox.StateRunning && !now.Sandbox.NeedsBootstrap {
			return func(*protocol.Host) {}, nil
		}
		host.Sandbox = now.Sandbox
	}
	// After the user's stop and start the new novad comes, whatever the old one does.
	mayReplace := s.cfg.SkipSandboxBootstrap || host.Sandbox.ProviderID != protocol.SandboxProviderBoat || s.mayStartFresh(ctx, host.Sandbox)
	if host.Sandbox.NeedsBootstrap && host.Sandbox.SandboxState == sandbox.StateRunning && !s.mayStartFresh(ctx, host.Sandbox) {
		checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		inst, err := s.sandboxes.Get(checkCtx, host.Sandbox.ProviderID, host.Sandbox.SandboxID)
		cancel()
		if err != nil && !isSandboxNotFound(err) { // The start below finds out that it is gone.
			return nil, err
		}
		if err == nil && inst.State == sandbox.StateRunning {
			if needed, err := s.needsNovad(ctx, host, s.execIn(ctx, host.Sandbox), true); err != nil || !needed {
				return func(*protocol.Host) {}, err
			}
			mayReplace = true
		}
	}
	inst, boatTTL, ttlApplied, err := s.startSandbox(ctx, host.Sandbox.ProviderID, host.Sandbox.SandboxID, host.Sandbox)
	if isSandboxNotFound(err) {
		s.noteSandboxGone(ctx, host)
		return nil, cmp.Or(s.errIfMachineDeleted(host.ID), err)
	}
	if err != nil {
		return nil, err
	}
	inst.HostID = host.ID
	if inst.ProviderID == "" {
		inst.ProviderID = host.Sandbox.ProviderID
	}
	if inst.Name == "" {
		inst.Name = host.Name
	}
	if inst.State == "" {
		inst.State = sandbox.StateRunning
	}
	inst, err = s.waitForSandboxRunning(ctx, host.Sandbox.ProviderID, inst, 90*time.Second)
	if err == nil {
		inst, err = s.startFreshIfHung(ctx, host.Sandbox, inst, boatTTL)
	}
	if err != nil {
		return nil, err
	}
	resumedAt := time.Now().UTC()

	needed := !s.cfg.SkipSandboxBootstrap
	if !mayReplace {
		// Boat keeps the processes, and the novad there can be of an older hub. If it
		// works, it is used as it is, and replaced once it is done, see findOldNovads.
		s.noteSetupFailed(ctx, host.ID)
		host.Sandbox.NeedsBootstrap, host.Sandbox.SetupFailed = true, true
		if needed, err = s.needsNovad(ctx, host, s.execIn(ctx, host.Sandbox), true); err != nil {
			return nil, err
		}
	}
	var ep sandbox.EndpointInfo
	hasEP := false
	if needed {
		if ep, err = s.setUpNovad(ctx, host.ID, inst); err != nil {
			return nil, fmt.Errorf("sandbox %s started, but %w", inst.ID, err)
		}
		hasEP = true
	}
	if !needed && !s.cfg.SkipSandboxBootstrap { // needsNovad has found it there.
		at, err := s.store.GetSandbox(ctx, inst.ID)
		if err != nil {
			return nil, err
		}
		inst.HTTPURL, inst.WSURL = at.HTTPURL, at.WSURL
	} else if !hasEP {
		resolvedEP, eperr := s.sandboxes.EnsureEndpoint(ctx, host.Sandbox.ProviderID, host.Sandbox.SandboxID, sandbox.DefaultNovadPort)
		if eperr != nil {
			return nil, eperr
		}
		ep = resolvedEP
		if s.hostSecrets != nil && (len(resolvedEP.Headers) > 0 || resolvedEP.TokenHeader != "") {
			_ = s.hostSecrets.saveEndpoint(host.ID, resolvedEP.Headers, resolvedEP.TokenHeader)
		}
	}

	if ep.HTTPURL != "" {
		inst.HTTPURL = ep.HTTPURL
	}
	if ep.WSURL != "" {
		inst.WSURL = ep.WSURL
	}
	if _, err := s.store.UpdateSandbox(ctx, inst); err != nil {
		return nil, err
	}

	at := time.Now().UTC()
	s.touchSandboxActivity(host.ID, at)
	if inst.ProviderID == protocol.SandboxProviderBoat && boatTTL > 0 {
		if !ttlApplied {
			kaCtx, kaCancel := context.WithTimeout(ctx, 5*time.Second)
			if kerr := s.sandboxes.KeepAlive(kaCtx, protocol.SandboxProviderBoat, inst.ID, boatTTL); kerr == nil {
				s.markSandboxActivityRenewed(host.ID, at, boatTTL)
			}
			kaCancel()
		} else {
			renewAt := at
			if at.Sub(resumedAt) >= 5*time.Second {
				renewAt = resumedAt
			}
			s.markSandboxActivityRenewed(host.ID, renewAt, boatTTL)
		}
	}

	s.engine.EmitHint(ctx, protocol.TableSandboxes, protocol.HintUpdate, inst.ID, protocol.HintScopes{HostID: host.ID})
	// Still with the lifecycle lock: a setup that fails after this one marks the
	// machine again, and nothing may take that mark away.
	saved, err := s.store.ChangeHost(ctx, host.ID, func(h *protocol.Host) (func() error, error) {
		applySandboxEndpointToHost(h, ep)
		h.HasToken = h.HasToken || hasEP
		h.Status = protocol.HostStatusConnecting
		if h.Sandbox != nil {
			// Who looked at it meanwhile could not know that novad was starting.
			h.Sandbox.SandboxState, h.Sandbox.NeedsBootstrap = inst.State, h.Sandbox.NeedsBootstrap && !hasEP
			h.Sandbox.SetupFailed, h.Sandbox.StoppedByUser = h.Sandbox.SetupFailed && !hasEP, false
		}
		return nil, nil
	})
	if err == nil {
		s.hosts.ReplaceIdentity(saved, ep.NovadID)
	} else if errors.Is(err, store.ErrNotFound) {
		err = nil // It was deleted meanwhile, which Connect finds out.
	}
	return func(*protocol.Host) {}, err
}

func isEphemeralSandboxHost(h protocol.Host) bool {
	return h.Kind == protocol.HostKindSandbox && h.Sandbox != nil && h.Sandbox.Ephemeral
}

func sandboxLinkedCaptainsConflictError(caps []protocol.Thread) error {
	if len(caps) == 1 {
		capTitle := strings.TrimSpace(caps[0].Title)
		if capTitle == "" {
			capTitle = caps[0].ID
		}
		msg := fmt.Sprintf("sandbox is linked to active Captain %q — delete the Captain to remove this sandbox", capTitle)
		return protocol.NewRPCError(protocol.ErrCodeConflict, msg, false)
	}
	names := make([]string, 0, len(caps))
	for _, c := range caps {
		name := strings.TrimSpace(c.Title)
		if name == "" {
			name = c.ID
		}
		names = append(names, name)
	}
	msg := fmt.Sprintf("sandbox is linked to %d active Captains (%s) — delete them to remove this sandbox", len(caps), strings.Join(names, ", "))
	return protocol.NewRPCError(protocol.ErrCodeConflict, msg, false)
}

// activeCaptainsOnHost returns non-archived Captains running on a remote host.
// When the host is stopped or unreachable, it falls back to cached remote
// Captain metadata (both in-memory and persisted Host.Sandbox.CachedThreads)
// so stopping a sandbox or restarting the daemon cannot bypass the deletion lock.
func (s *Server) activeCaptainsOnHost(ctx context.Context, hostID string) []protocol.Thread {
	hostID = strings.TrimSpace(hostID)
	if hostID == "" || !s.isRemoteHost(hostID) {
		return nil
	}
	var hostRecord *protocol.Host
	if s.hosts != nil {
		if h, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: hostID}); err == nil {
			hostCopy := h
			hostRecord = &hostCopy
			if h.Status == protocol.HostStatusStopped || (h.Sandbox != nil && (h.Sandbox.SandboxState == sandbox.StateStopped || h.Sandbox.SandboxState == sandbox.StateStopping)) {
				return s.cachedActiveCaptainsForHostRecord(hostID, hostRecord)
			}
		}
	}
	checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var capRes protocol.CaptainListResult
	if err := s.proxyTypedRPC(checkCtx, hostID, protocol.MethodCaptainList, nil, &capRes); err == nil {
		active := make([]protocol.Thread, 0, len(capRes.Captains))
		for _, th := range capRes.Captains {
			if th.Archived {
				continue
			}
			if th.Kind == "" {
				th.Kind = protocol.ThreadKindCaptain
			}
			th.HostID = hostID
			s.rememberRemoteThreadInfo(th, hostID)
			active = append(active, th)
		}
		s.reconcileCachedCaptainsForHost(hostID, active)
		return active
	}
	return s.cachedActiveCaptainsForHostRecord(hostID, hostRecord)
}

func (s *Server) cachedActiveCaptainsForHostRecord(hostID string, hostRecord *protocol.Host) []protocol.Thread {
	mem := s.cachedActiveCaptainsOnHost(hostID)
	if hostRecord == nil || hostRecord.Sandbox == nil || len(hostRecord.Sandbox.CachedThreads) == 0 {
		return mem
	}
	byID := make(map[string]protocol.Thread, len(mem)+len(hostRecord.Sandbox.CachedThreads))
	for _, th := range mem {
		if th.ID != "" {
			byID[th.ID] = th
		}
	}
	for _, th := range hostRecord.Sandbox.CachedThreads {
		if th.ID == "" || th.Archived || th.Kind != protocol.ThreadKindCaptain {
			continue
		}
		th.HostID = hostID
		byID[th.ID] = th
	}
	out := make([]protocol.Thread, 0, len(byID))
	for _, th := range byID {
		out = append(out, th)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Title != out[j].Title {
			return out[i].Title < out[j].Title
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (s *Server) cachedActiveCaptainsOnHost(hostID string) []protocol.Thread {
	if hostID == "" {
		return nil
	}
	s.remoteIndexMu.RLock()
	var out []protocol.Thread
	for id, meta := range s.remoteThreadMeta {
		if meta.HostID != hostID || meta.Kind != protocol.ThreadKindCaptain || meta.Archived {
			continue
		}
		out = append(out, protocol.Thread{
			ID:     id,
			HostID: hostID,
			Kind:   protocol.ThreadKindCaptain,
			Title:  meta.Title,
		})
	}
	s.remoteIndexMu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Title != out[j].Title {
			return out[i].Title < out[j].Title
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (s *Server) reconcileCachedCaptainsForHost(hostID string, active []protocol.Thread) {
	if hostID == "" {
		return
	}
	activeIDs := make(map[string]struct{}, len(active))
	for _, th := range active {
		if th.ID != "" {
			activeIDs[th.ID] = struct{}{}
		}
	}
	s.remoteIndexMu.Lock()
	for id, meta := range s.remoteThreadMeta {
		if meta.HostID == hostID && meta.Kind == protocol.ThreadKindCaptain {
			if _, ok := activeIDs[id]; !ok {
				delete(s.remoteThreadMeta, id)
				delete(s.remoteThreads, id)
				delete(s.listedThreads, id)
			}
		}
	}
	s.remoteIndexMu.Unlock()
}

// goesWithParent reports whether th is a subagent that ends with its parent.
// Crew threads are of the same kind and don't.
func goesWithParent(th protocol.Thread) bool {
	return th.Kind == protocol.ThreadKindSubagent && th.ParentThreadID != "" && th.CaptainID == ""
}

func (s *Server) remainingThreadsOnHost(ctx context.Context, hostID, deletedThreadID string) (int, error) {
	var list protocol.ThreadListResult
	err := s.proxyTypedRPC(ctx, hostID, protocol.MethodThreadList, protocol.ThreadListParams{
		HostID:          hosts.LocalHostIDAlias,
		IncludeArchived: true,
		IncludeSubagent: true,
	}, &list)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, th := range list.Threads {
		if th.ID != "" && th.ID != deletedThreadID {
			count++
		}
	}
	return count, nil
}

// maybeTeardownEmptyEphemeralSandbox cleans up after a launch: its Captain never
// started, so the sandbox made for it holds no work. A sandbox that becomes
// empty in any other way is left to the user, who may still want its files.
func (s *Server) maybeTeardownEmptyEphemeralSandbox(hostID, deletedThreadID string) {
	if hostID == "" || s.shutting.Load() || s.hosts == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	host, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: hostID})
	if err != nil || !isEphemeralSandboxHost(host) {
		return
	}
	// Nothing can start there from here on. What did before is on the sandbox, or
	// has made it no longer fresh.
	block := s.sandboxGate.block(hostID, "", time.Now().Add(sandboxCleanupLimit))
	defer block.end()
	left, err := s.remainingThreadsOnHost(ctx, hostID, deletedThreadID)
	if _, fresh := s.freshSandboxes.Load(hostID); err != nil || left > 0 || !fresh || s.knowsOtherThreads(ctx, hostID, deletedThreadID) || s.otherCrewOn(ctx, hostID, deletedThreadID, true) {
		return
	}
	if err := s.destroyUnusedSandbox(ctx, host, nil, block); err != nil { // Listed with the error.
		slog.Warn("delete a sandbox whose Captain did not start", "sandbox", host.Sandbox.SandboxID, "err", err)
	}
}

func (s *Server) maybeStopIdleEphemeralSandbox(ctx context.Context, hostID string) {
	if hostID == "" || s.hosts == nil || s.sandboxes == nil {
		return
	}
	host, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: hostID})
	if err != nil || !isEphemeralSandboxHost(host) {
		return
	}
	var list protocol.ThreadListResult
	if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodThreadList, protocol.ThreadListParams{
		HostID:          hosts.LocalHostIDAlias,
		IncludeArchived: false,
		IncludeSubagent: true,
	}, &list); err != nil {
		return
	}
	if !slices.ContainsFunc(list.Threads, func(th protocol.Thread) bool { return !goesWithParent(th) }) && !s.otherCrewOn(ctx, hostID, "", false) {
		s.stopEphemeralSandboxHost(ctx, host)
	}
}

func (s *Server) stopEphemeralSandboxHost(ctx context.Context, host protocol.Host) {
	if !isEphemeralSandboxHost(host) || s.sandboxes == nil {
		return
	}
	cachedThreads, _ := s.snapshotRemoteThreadsForHost(ctx, host.ID)
	_ = s.sleepSandboxHost(ctx, host, cachedThreads)
}

// sleepSandboxHost disconnects a sandbox host, stops its underlying container/VM,
// persists its stopped status while preserving Ephemeral and AutoStopIdleMs,
// optionally saves a snapshot of CachedThreads, re-registers cached thread routing,
// and emits TableSandboxes and TableHosts hints.
func (s *Server) sleepSandboxHost(ctx context.Context, host protocol.Host, cachedThreads []protocol.Thread) error {
	return s.sleepSandboxHostIfIdle(ctx, host, cachedThreads, nil, nil)
}

// checkSandboxEnded reports whether the sandbox of h is gone, or has stopped
// without this hub, which it then notes: the hub may have ended during its stop.
func (s *Server) checkSandboxEnded(ctx context.Context, h protocol.Host) bool {
	state, err := s.checkSandboxState(ctx, h)
	if isSandboxNotFound(err) {
		return true
	}
	if state != sandbox.StateStopped || runsNothing(h) {
		return false
	}
	stillStopped := func(ctx context.Context) bool {
		state, err := s.sandboxProviderState(ctx, h)
		return err == nil && state == sandbox.StateStopped
	}
	_, err = s.hosts.DisconnectIfIdleAndRun(ctx, h.ID, stillStopped, nil, func() error {
		defer s.sandboxLifecycleLocks.Lock(h.Sandbox.SandboxID)()
		if !stillStopped(ctx) {
			return nil // The user has started it meanwhile.
		}
		sb, err := s.store.GetSandbox(ctx, h.Sandbox.SandboxID)
		if err != nil {
			return err
		}
		sb.State = sandbox.StateStopped
		if sb, err = s.store.UpdateSandbox(ctx, sb); err != nil {
			return err
		}
		s.syncSandboxHostRecord(ctx, sb, nil, false, 0, false)
		s.forgetSandboxActivity(h.ID)
		scope := protocol.HintScopes{HostID: h.ID}
		s.engine.EmitHint(ctx, protocol.TableSandboxes, protocol.HintUpdate, sb.ID, scope)
		s.engine.EmitHint(ctx, protocol.TableHosts, protocol.HintUpdate, h.ID, scope)
		return nil
	})
	if err != nil {
		slog.Warn("note that a sandbox has stopped", "host", h.ID, "err", err)
	}
	return true
}

func sandboxStopTimeout(providerID protocol.SandboxProviderID) time.Duration {
	if providerID == protocol.SandboxProviderDocker {
		return protocol.DockerSandboxStopTimeout
	}
	return 30 * time.Second
}

func (s *Server) sleepSandboxHostIfIdle(
	ctx context.Context,
	host protocol.Host,
	cachedThreads []protocol.Thread,
	checkIdle func(context.Context) bool,
	stillIdle func() bool,
) error {
	if host.Kind != protocol.HostKindSandbox || host.Sandbox == nil || s.sandboxes == nil {
		return nil
	}
	providerID := host.Sandbox.ProviderID
	sandboxID := host.Sandbox.SandboxID
	hostID := host.ID
	if providerID == "" || sandboxID == "" {
		return nil
	}

	explicitStop := checkIdle == nil && stillIdle == nil
	var inFlight *sandboxSleepInFlight
	for {
		s.sandboxSleepMu.Lock()
		existing, exists := s.sandboxSleeps[sandboxID]
		if !exists {
			inFlight = &sandboxSleepInFlight{done: make(chan struct{})}
			s.sandboxSleeps[sandboxID] = inFlight
			s.sandboxSleepMu.Unlock()
			break
		}
		s.sandboxSleepMu.Unlock()
		select {
		case <-existing.done:
			if existing.err != nil {
				return existing.err
			}
			if explicitStop && existing.stopped {
				return s.noteStoppedByUser(ctx, sandboxID, hostID)
			} else if !explicitStop {
				return nil
			}
			// Joined an idle-stop attempt that skipped stopping because activity
			// resumed; proceed to perform this explicit Stop request.
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	var sleepErr error
	stopped := true
	defer func() {
		inFlight.err = sleepErr
		inFlight.stopped = stopped && sleepErr == nil
		s.sandboxSleepMu.Lock()
		if s.sandboxSleeps[sandboxID] == inFlight {
			delete(s.sandboxSleeps, sandboxID)
		}
		s.sandboxSleepMu.Unlock()
		close(inFlight.done)
	}()

	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sandboxStopTimeout(providerID))
	defer cancel()

	var cachePtr *[]protocol.Thread
	var savedSB protocol.SandboxInstance
	var savedHost *protocol.Host
	stopAndPersist := func() error {
		if s.sandboxLifecycleLocks != nil {
			unlock := s.sandboxLifecycleLocks.Lock(sandboxID)
			defer unlock()
		}
		inst, err := s.sandboxes.Stop(stopCtx, providerID, sandboxID)
		if err != nil {
			return err
		}
		existing, _ := s.sandboxRecord(stopCtx, providerID, sandboxID, hostID)
		if inst.ProviderID == "" {
			inst.ProviderID = providerID
		}
		if inst.HostID == "" {
			inst.HostID = firstString(hostID, sandboxHostID(providerID, sandboxID))
		}
		if inst.Name == "" {
			inst.Name = firstString(existing.Name, host.Name)
		}
		if providerID == protocol.SandboxProviderBoat {
			// Keep the novad endpoint for a health probe after an external resume.
			inst.HTTPURL, inst.WSURL = host.HTTPURL, host.WSURL
		}
		if inst.State == "" || (inst.State != sandbox.StateStopping && inst.State != sandbox.StateDeleted) {
			inst.State = sandbox.StateStopped
		}

		savedSB, err = s.store.UpdateSandbox(stopCtx, inst)
		if err != nil {
			return err
		}

		if cachedThreads != nil {
			normalized := make([]protocol.Thread, len(cachedThreads))
			for i, th := range cachedThreads {
				if th.HostID == "" {
					th.HostID = savedSB.HostID
				}
				normalized[i] = th
			}
			cachePtr = &normalized
		}
		savedHost = s.syncSandboxHostRecordWithCache(
			stopCtx,
			savedSB,
			nil,
			host.Sandbox.Ephemeral,
			0,
			false,
			cachePtr,
		)
		s.forgetSandboxActivity(hostID)
		if ctx.Value(byUserKey{}) != nil {
			return s.changeSandboxMeta(stopCtx, hostID, func(sb *protocol.HostSandboxMeta) { sb.StoppedByUser = true })
		}
		return nil
	}

	// Disconnect, stop, and persist the stopped state under the host's connect
	// lock. Otherwise a request routed to the host mid-sleep reconnects to the
	// still-running container and persists it as online, and the next reaper pass
	// stops it a second time.
	var err error
	if hostID != "" && s.hosts != nil {
		if checkIdle != nil || stillIdle != nil {
			stopped, err = s.hosts.DisconnectIfIdleAndRun(stopCtx, hostID, checkIdle, stillIdle, stopAndPersist)
		} else {
			err = s.hosts.DisconnectAndRun(stopCtx, hostID, stopAndPersist)
		}
	} else {
		err = stopAndPersist()
	}
	if !stopped {
		return nil
	}
	if err != nil {
		sleepErr = err
		s.reconnectRunningSandbox(hostID)
		return err
	}
	if cachePtr != nil && savedSB.HostID != "" {
		for _, th := range *cachePtr {
			if th.ID != "" {
				s.rememberRemoteThreadInfo(th, savedSB.HostID)
			}
		}
	}
	s.engine.EmitHint(stopCtx, protocol.TableSandboxes, protocol.HintUpdate, savedSB.ID, protocol.HintScopes{HostID: savedSB.HostID})
	if savedHost != nil {
		s.engine.EmitHint(stopCtx, protocol.TableHosts, protocol.HintUpdate, savedHost.ID, protocol.HintScopes{HostID: savedHost.ID})
	}
	return nil
}

// reconnectRunningSandbox connects again to a sandbox that couldn't be stopped.
// It runs on, and would show as offline with its threads out of reach. The stop may
// have ended a connection that was just being made again, so it tries more than once,
// until endReconnect.
func (s *Server) reconnectRunningSandbox(hostID string) {
	if s.hosts == nil || hostID == "" {
		return
	}
	ctx, cancel := context.WithCancel(hosts.WithoutWaking(s.bgCtx, hostID))
	if before, ok := s.reconnects.Swap(hostID, cancel); ok {
		before.(context.CancelFunc)()
	}
	s.goCleanup(func() {
		defer cancel()
		for _, pause := range append([]time.Duration{0}, waitingPauses...) {
			select {
			case <-ctx.Done():
				return
			case <-time.After(pause):
			}
			if s.reconnectIfRunning(ctx, hostID) {
				return
			}
		}
	})
}

// endReconnect ends the tries of reconnectRunningSandbox: the user stops or disconnects it.
func (s *Server) endReconnect(hostID string) {
	if cancel, ok := s.reconnects.LoadAndDelete(hostID); ok {
		cancel.(context.CancelFunc)()
	}
}

// reconnectIfRunning reports whether hostID is connected, or need not be.
func (s *Server) reconnectIfRunning(ctx context.Context, hostID string) bool {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	h, err := s.store.GetHost(ctx, hostID)
	if err != nil || h.Sandbox == nil {
		return true
	}
	if state, err := s.sandboxProviderState(ctx, h); isSandboxNotFound(err) || err == nil && state != sandbox.StateRunning {
		return true
	}
	if _, err := s.hosts.Connect(ctx, hostID); err != nil {
		slog.Warn("reconnect sandbox after a failed stop", "host", hostID, "err", client.WithoutURLSecrets(err.Error()))
		return errors.Is(err, errMachineAsleep) || errors.Is(err, hosts.ErrHostDisabled) || errors.Is(err, hosts.ErrHostNotFound)
	}
	s.engine.EmitHint(ctx, protocol.TableHosts, protocol.HintUpdate, hostID, protocol.HintScopes{HostID: hostID})
	return true
}

// --- Sandbox Activity Tracking, Idle Auto-Sleep Reaper & Sleeping Thread Cache ---

const defaultSandboxIdleCheckInterval = 30 * time.Second

func (s *Server) touchSandboxActivity(hostID string, at time.Time) {
	hostID = strings.TrimSpace(hostID)
	if hostID == "" || !s.isRemoteHost(hostID) {
		return
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	s.sandboxActivityMu.Lock()
	if s.sandboxLastActivity == nil {
		s.sandboxLastActivity = make(map[string]time.Time)
	}
	if prev, ok := s.sandboxLastActivity[hostID]; !ok || at.After(prev) {
		s.sandboxLastActivity[hostID] = at
	}
	if s.sandboxActivityVer == nil {
		s.sandboxActivityVer = make(map[string]uint64)
	}
	s.sandboxActivityVer[hostID]++
	s.sandboxActivityMu.Unlock()
}

func (s *Server) touchSandboxActivityForMethod(hostID, method string) {
	if hosts.IsPassiveRemoteMethod(method) {
		return
	}
	s.touchSandboxActivity(hostID, time.Now().UTC())
}

func (s *Server) onRemoteProxyActivity(hostID, method string) {
	s.touchSandboxActivityForMethod(hostID, method)
}

func (s *Server) touchSandboxBusy(hostID string, at time.Time) {
	hostID = strings.TrimSpace(hostID)
	if hostID == "" || !s.isRemoteHost(hostID) {
		return
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	s.sandboxActivityMu.Lock()
	if s.sandboxLastBusy == nil {
		s.sandboxLastBusy = make(map[string]time.Time)
	}
	if prev, ok := s.sandboxLastBusy[hostID]; !ok || at.After(prev) {
		s.sandboxLastBusy[hostID] = at
	}
	if s.sandboxActivityVer == nil {
		s.sandboxActivityVer = make(map[string]uint64)
	}
	s.sandboxActivityVer[hostID]++
	s.sandboxActivityMu.Unlock()
}

func (s *Server) sandboxActivityVersion(hostID string) uint64 {
	hostID = strings.TrimSpace(hostID)
	if hostID == "" {
		return 0
	}
	s.sandboxActivityMu.Lock()
	ver := s.sandboxActivityVer[hostID]
	s.sandboxActivityMu.Unlock()
	return ver
}

func (s *Server) forgetSandboxActivity(hostID string) {
	hostID = strings.TrimSpace(hostID)
	if hostID == "" {
		return
	}
	s.sandboxActivityMu.Lock()
	delete(s.sandboxLastActivity, hostID)
	delete(s.sandboxLastBusy, hostID)
	delete(s.sandboxLastRenewed, hostID)
	s.sandboxActivityMu.Unlock()
}

type sandboxRenewal struct {
	at  time.Time
	ttl int
}

// effectiveSandboxAutoStop resolves a sandbox's idle auto-sleep threshold and
// whether auto-sleep is disabled.
//
// Provenance rules:
//   - Records with AutoStopIdleExplicit, any negative AutoStopIdleMs, or any
//     non-zero Boat AutoStopIdleMs (Boat never copied the global preference)
//     preserve their per-sandbox override.
//   - Positive legacy Docker records without AutoStopIdleExplicit inherited the
//     global preference on creation and now follow the live Sandbox auto-sleep
//     preference.
func effectiveSandboxAutoStop(meta *protocol.HostSandboxMeta, prefs protocol.AppPreferences, prefsOK bool) (threshold time.Duration, disabled bool, explicit bool) {
	if meta == nil {
		return 0, false, false
	}
	explicit = meta.AutoStopIdleExplicit ||
		meta.AutoStopIdleMs < 0 ||
		(meta.ProviderID == protocol.SandboxProviderBoat && meta.AutoStopIdleMs != 0)
	if explicit {
		if meta.AutoStopIdleMs < 0 {
			return 0, true, true
		}
		if meta.AutoStopIdleMs > 0 {
			return time.Duration(meta.AutoStopIdleMs) * time.Millisecond, false, true
		}
		return 0, false, true
	}
	if (meta.ProviderID == protocol.SandboxProviderDocker || meta.ProviderID == protocol.SandboxProviderBoat) && prefsOK {
		ms := prefs.EffectiveSandboxAutoSleepIdleMs()
		if ms <= 0 {
			return 0, true, false
		}
		return time.Duration(ms) * time.Millisecond, false, false
	}
	return 0, false, false
}

func (s *Server) effectiveBoatTTLSeconds(ctx context.Context, meta *protocol.HostSandboxMeta) int {
	var prefs protocol.AppPreferences
	prefsOK := false
	if s.store != nil {
		if p, err := s.store.GetPreferences(ctx); err == nil {
			prefs, prefsOK = p, true
		}
	}
	if meta == nil {
		meta = &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat}
	}
	// Longer than the hub may wait, which stops it: few starts may be left by then.
	threshold, _, _ := s.sandboxIdleTime(meta, prefs, prefsOK, idleWithFewStarts)
	if threshold > 0 {
		return max(int(threshold/time.Second), 1)
	}
	return sandbox.DefaultBoatTTLSeconds
}

func (s *Server) startSandbox(ctx context.Context, providerID protocol.SandboxProviderID, sandboxID string, meta *protocol.HostSandboxMeta) (protocol.SandboxInstance, int, bool, error) {
	ttl := 0
	if providerID == protocol.SandboxProviderBoat {
		ttl = s.effectiveBoatTTLSeconds(ctx, meta)
	}
	inst, ttlApplied, err := s.sandboxes.StartWithTTL(ctx, providerID, sandboxID, ttl)
	return inst, ttl, ttlApplied, err
}

func (s *Server) sandboxPrefRaisedTime() time.Time {
	s.sandboxActivityMu.Lock()
	ts := s.sandboxPrefRaisedAt
	s.sandboxActivityMu.Unlock()
	return ts
}

func (s *Server) sandboxPrefRaisedVersion() uint64 {
	s.sandboxActivityMu.Lock()
	ver := s.sandboxPrefRaisedVer
	s.sandboxActivityMu.Unlock()
	return ver
}

func (s *Server) bumpSandboxPrefRaisedVersion() {
	s.sandboxActivityMu.Lock()
	s.sandboxPrefRaisedVer++
	s.sandboxActivityMu.Unlock()
}

func patchTouchesSandboxAutoSleep(patch json.RawMessage) bool {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(patch, &raw); err != nil {
		return false
	}
	for k := range raw {
		if strings.EqualFold(k, "sandboxAutoSleepMinutes") || strings.EqualFold(k, "dockerAutoSleepMinutes") {
			return true
		}
	}
	return false
}

func (s *Server) onSandboxAutoSleepChanged(_ context.Context, prev, next protocol.AppPreferences) {
	oldMins := prev.EffectiveSandboxAutoSleepMinutes()
	newMins := next.EffectiveSandboxAutoSleepMinutes()
	if oldMins == newMins {
		return
	}
	if newMins == 0 || (oldMins > 0 && newMins > oldMins) {
		s.sandboxActivityMu.Lock()
		s.sandboxPrefRaisedAt = time.Now().UTC()
		s.sandboxPrefRaisedVer++
		s.sandboxActivityMu.Unlock()
	}
}

func (s *Server) sandboxRenewed(hostID string) sandboxRenewal {
	hostID = strings.TrimSpace(hostID)
	if hostID == "" {
		return sandboxRenewal{}
	}
	s.sandboxActivityMu.Lock()
	r := s.sandboxLastRenewed[hostID]
	s.sandboxActivityMu.Unlock()
	return r
}

func (s *Server) markSandboxActivityRenewed(hostID string, at time.Time, ttl int) {
	hostID = strings.TrimSpace(hostID)
	if hostID == "" || at.IsZero() {
		return
	}
	s.sandboxActivityMu.Lock()
	if s.sandboxLastRenewed == nil {
		s.sandboxLastRenewed = make(map[string]sandboxRenewal)
	}
	prev := s.sandboxLastRenewed[hostID]
	if prev.at.IsZero() || at.After(prev.at) || ttl != prev.ttl {
		if prev.at.After(at) {
			at = prev.at
		}
		s.sandboxLastRenewed[hostID] = sandboxRenewal{at: at, ttl: ttl}
	}
	s.sandboxActivityMu.Unlock()
}

func (s *Server) explicitSandboxActivityTime(hostID string) time.Time {
	hostID = strings.TrimSpace(hostID)
	if hostID == "" {
		return time.Time{}
	}
	s.sandboxActivityMu.Lock()
	ts := s.sandboxLastActivity[hostID]
	s.sandboxActivityMu.Unlock()
	return ts
}

func (s *Server) sandboxActivityTime(hostID string, updatedAt, createdAt time.Time) time.Time {
	hostID = strings.TrimSpace(hostID)
	if hostID != "" {
		s.sandboxActivityMu.Lock()
		ts := s.sandboxLastActivity[hostID]
		busyTS := s.sandboxLastBusy[hostID]
		s.sandboxActivityMu.Unlock()
		if busyTS.After(ts) {
			ts = busyTS
		}
		if !ts.IsZero() {
			return ts
		}
	}
	if !updatedAt.IsZero() {
		return updatedAt
	}
	if !createdAt.IsZero() {
		return createdAt
	}
	return time.Time{}
}

// sandboxLoop runs pass now and then until ctx ends. Each loop is on its own:
// what holds one up, such as a machine that takes long to stop, holds up no other.
func (s *Server) sandboxLoop(ctx context.Context, pass func(ctx context.Context, now time.Time)) {
	interval := s.cfg.SandboxIdleCheckInterval
	if interval <= 0 {
		interval = defaultSandboxIdleCheckInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			pass(ctx, now.UTC())
		}
	}
}

func (s *Server) reapIdleSandboxesOnce(ctx context.Context, now time.Time) {
	if s.hosts == nil || s.sandboxes == nil || s.store == nil || s.shutting.Load() {
		return
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	allHosts, err := s.hosts.ListHosts(ctx, protocol.HostListParams{})
	if err != nil || len(allHosts) == 0 {
		return
	}
	prefs, prefsErr := s.store.GetPreferences(ctx)

	var boatStates map[string]string
	var listedBoat bool
	for _, h := range allHosts {
		if ctx.Err() != nil || s.shutting.Load() {
			return
		}
		if !managedSandbox(h) {
			continue
		}
		sbState := strings.ToLower(strings.TrimSpace(h.Sandbox.SandboxState))
		if sbState == sandbox.StateDeleted {
			continue
		}
		boatProbedIdle := false
		if h.Sandbox.ProviderID == protocol.SandboxProviderBoat {
			// Boat archives VMs independently of Nova. Poll the account once per
			// pass and confirm changes under the host lock before applying them.
			if boatStates == nil {
				boatStates = make(map[string]string)
				checkCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
				items, err := s.sandboxes.List(checkCtx, protocol.SandboxProviderBoat)
				cancel()
				listedBoat = err == nil
				for _, item := range items {
					boatStates[item.ID] = item.State
				}
			}
			observed := boatStates[h.Sandbox.SandboxID]
			// An omitted machine may have been deleted. Only a direct lookup
			// can confirm that, and a failed listing tells us nothing.
			if (listedBoat && observed != sbState) || sbState == sandbox.StateStopping || sbState == sandbox.StateStarting {
				s.reconcileBoatState(ctx, h, nil)
				continue
			}
			if sbState != sandbox.StateRunning || h.Status == protocol.HostStatusStopped {
				continue
			}
			probeCtx, probeCancel := context.WithTimeout(ctx, 4*time.Second)
			health, herr := s.hosts.ProbeHostHealth(probeCtx, h.ID)
			probeCancel()
			if herr != nil && s.reconcileBoatState(ctx, h, nil) != sandbox.StateRunning {
				continue
			}

			liveBusy := herr == nil && (health.ActiveRuns > 0 || health.ActiveTerminals > 0)
			if liveBusy {
				s.touchSandboxBusy(h.ID, now)
				continue
			}
			if herr != nil {
				// Require a confirmed idle health probe before Nova stops a Boat VM.
				continue
			}
			boatProbedIdle = true
		} else if h.Status != protocol.HostStatusOnline && h.Status != protocol.HostStatusProvisioning && s.checkSandboxEnded(ctx, h) {
			continue
		} else if sbState == sandbox.StateStopped || sbState == sandbox.StateStopping || h.Status == protocol.HostStatusProvisioning || h.Status == protocol.HostStatusStopped {
			continue
		}

		s.sleepIfIdle(ctx, h, prefs, prefsErr == nil, idleWithStarts, boatProbedIdle, now)
	}
}

// sleepIfIdle stops h if it has been idle for its time, which is unchosen where
// starts count and the user has chosen none. healthy says that novad there has just
// said that it has no runs or terminals.
func (s *Server) sleepIfIdle(ctx context.Context, h protocol.Host, prefs protocol.AppPreferences, prefsOK bool, unchosen time.Duration, healthy bool, now time.Time) {
	threshold, autoSleepDisabled, explicitAutoStop := s.sandboxIdleTime(h.Sandbox, prefs, prefsOK, unchosen)
	if autoSleepDisabled || threshold <= 0 {
		return
	}

	activityVer := s.sandboxActivityVersion(h.ID)
	lastActive := s.sandboxActivityTime(h.ID, h.UpdatedAt, h.CreatedAt)
	if lastActive.IsZero() {
		s.touchSandboxActivity(h.ID, now)
		return
	}
	idle := now.Sub(lastActive)
	if idle < threshold {
		return
	}
	// Only now is it worth a question to the provider.
	if longer, _, _ := s.sandboxIdleTime(h.Sandbox, prefs, prefsOK, idleWithFewStarts); unchosen == idleWithStarts && idle < longer && s.fewStartsLeft(ctx, h.Sandbox.ProviderID) {
		return
	}
	if m, err := s.store.WakingMessage(ctx, h.ID); err != nil || m != nil {
		return // It is about to get it. One that wakes nothing can wait longer.
	}

	// Safety check: NEVER sleep a sandbox while runs or terminals are active.
	// Always probe live /healthz first so cached peer ActiveRuns/ActiveTerminals
	// counts refresh once a run or terminal exits. Record sampled busy counts
	// separately from explicit user activity so they do not drive Boat TTL renewal.
	probeCtx, probeCancel := context.WithTimeout(ctx, 5*time.Second)
	var herr error
	if !healthy {
		var health protocol.HealthStatus
		health, herr = s.hosts.ProbeHostHealth(probeCtx, h.ID)
		if herr == nil {
			if health.ActiveRuns > 0 || health.ActiveTerminals > 0 {
				probeCancel()
				s.touchSandboxBusy(h.ID, now)
				return
			}
		} else if s.checkSandboxGone(ctx, h) {
			probeCancel()
			return
		} else if h.ActiveRuns > 0 || h.ActiveTerminals > 0 {
			probeCancel()
			s.touchSandboxBusy(h.ID, now)
			return
		}
	}

	// Fetch remote threads without waking and without touching sandbox activity.
	var cachedThreads []protocol.Thread
	cli := s.hosts.ConnectedPeerClient(h.ID)
	if cli == nil && herr == nil {
		// Container is live (healthz responded) and not stopped; inspect threads without waking.
		if c, cerr := s.hosts.NoWakePeerClient(probeCtx, h.ID); cerr == nil {
			cli = c
		}
	}
	busy := false
	snapped := false
	if cli != nil {
		if res, lerr := cli.ThreadList(probeCtx, protocol.ThreadListParams{
			HostID:          hosts.LocalHostIDAlias,
			IncludeArchived: true,
			IncludeSubagent: true,
		}); lerr == nil && res != nil {
			snapped = true
			cachedThreads = make([]protocol.Thread, 0, len(res.Threads))
			for _, th := range res.Threads {
				if th.AtWork() || th.Status == protocol.ThreadStatusWaiting {
					busy = true
					break
				}
				th.HostID = h.ID
				cachedThreads = append(cachedThreads, th)
			}
		}
	}
	probeCancel()
	if !snapped && h.Sandbox.ProviderID == protocol.SandboxProviderBoat {
		cachedThreads = s.knownBoatThreads(h.ID)
	}

	if busy {
		s.touchSandboxBusy(h.ID, now)
		return
	}
	if snapped && cli != nil && len(cachedThreads) > 0 {
		s.cacheRemoteThreadHistories(ctx, h.ID, cli, cachedThreads)
	}

	// Revalidate idleness and live auto-sleep preferences under the host lock
	// before disconnecting so a concurrent active RPC, newly started run, or
	// updated Sandbox auto-sleep preference cannot stop a live sandbox.
	checkedThreshold := threshold
	checkedExplicit := explicitAutoStop
	checkedPrefVer := s.sandboxPrefRaisedVersion()
	stillIdle := func() bool {
		if s.sandboxActivityVersion(h.ID) != activityVer {
			return false
		}
		latest := s.sandboxActivityTime(h.ID, h.UpdatedAt, h.CreatedAt)
		if latest.After(lastActive) || now.Sub(latest) < checkedThreshold {
			return false
		}
		if !checkedExplicit && s.sandboxPrefRaisedVersion() != checkedPrefVer {
			return false
		}
		return true
	}
	revalidateSettings := func(lockCtx context.Context) bool {
		s.sandboxPrefMu.Lock()
		prefVer := s.sandboxPrefRaisedVersion()
		freshPrefs, freshPrefsErr := s.store.GetPreferences(lockCtx)
		s.sandboxPrefMu.Unlock()
		meta := h.Sandbox
		if freshHost, freshHostErr := s.store.GetHost(lockCtx, h.ID); freshHostErr == nil && freshHost.Sandbox != nil {
			freshState := strings.ToLower(strings.TrimSpace(freshHost.Sandbox.SandboxState))
			if freshHost.Status == protocol.HostStatusStopped ||
				freshState == sandbox.StateStopped ||
				freshState == sandbox.StateStopping ||
				freshState == sandbox.StateDeleted {
				return false
			}
			meta = freshHost.Sandbox
		}
		freshThreshold, freshDisabled, freshExplicit := s.sandboxIdleTime(meta, freshPrefs, freshPrefsErr == nil, unchosen)
		if freshDisabled || freshThreshold <= 0 {
			return false
		}
		checkedThreshold = freshThreshold
		checkedExplicit = freshExplicit
		checkedPrefVer = prefVer
		return stillIdle()
	}
	recheckIdle := func(lockCtx context.Context) bool {
		if !revalidateSettings(lockCtx) {
			return false
		}
		reProbeCtx, reProbeCancel := context.WithTimeout(lockCtx, 3*time.Second)
		reHealth, reErr := s.hosts.ProbeHostHealth(reProbeCtx, h.ID)
		reProbeCancel()
		if reErr == nil {
			if reHealth.ActiveRuns > 0 || reHealth.ActiveTerminals > 0 {
				s.touchSandboxBusy(h.ID, now)
				return false
			}
			return revalidateSettings(lockCtx)
		}
		if h.Sandbox.ProviderID == protocol.SandboxProviderBoat {
			return false
		}
		return revalidateSettings(lockCtx)
	}
	s.sandboxActivityMu.Lock()
	hook := s.beforeIdleStopForTest
	s.sandboxActivityMu.Unlock()
	if hook != nil {
		hook(h.ID)
	}
	_ = s.sleepSandboxHostIfIdle(ctx, h, cachedThreads, recheckIdle, stillIdle)
}

func (s *Server) snapshotRemoteThreadsForHost(ctx context.Context, hostID string) ([]protocol.Thread, bool) {
	hostID = strings.TrimSpace(hostID)
	if hostID == "" || s.hosts == nil || !s.isRemoteHost(hostID) {
		return nil, false
	}
	cli := s.hosts.ConnectedPeerClient(hostID)
	if cli == nil {
		return nil, false
	}
	snapCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := cli.ThreadList(snapCtx, protocol.ThreadListParams{
		HostID:          hosts.LocalHostIDAlias,
		IncludeArchived: true,
		IncludeSubagent: true,
	})
	if err != nil || res == nil {
		return nil, false
	}
	out := make([]protocol.Thread, 0, len(res.Threads))
	for _, th := range res.Threads {
		th.HostID = hostID
		out = append(out, th)
	}
	s.cacheRemoteThreadHistories(ctx, hostID, cli, out)
	return out, true
}

func (s *Server) rehydrateCachedSandboxThreads(ctx context.Context) {
	if s.store == nil {
		return
	}
	all, err := s.store.ListHosts(ctx, true)
	if err != nil {
		return
	}
	for _, h := range all {
		if h.IsLocal || h.Kind != protocol.HostKindSandbox || h.Sandbox == nil {
			continue
		}
		for _, th := range h.Sandbox.CachedThreads {
			if th.ID == "" {
				continue
			}
			th.HostID = h.ID
			s.rememberRemoteThreadInfo(th, h.ID)
		}
	}
}

// cachedThreadsForStoppedSandboxes lists the threads of sandboxes that can't be
// asked now: those asleep, and those that no longer exist.
func (s *Server) cachedThreadsForStoppedSandboxes(ctx context.Context) []protocol.Thread {
	return s.threadsAsleep(ctx, s.machines(ctx))
}

// threadsAsleep is cachedThreadsForStoppedSandboxes by the state in all.
func (s *Server) threadsAsleep(ctx context.Context, all []protocol.Host) []protocol.Thread {
	if all == nil {
		return nil
	}
	var out []protocol.Thread
	for _, h := range all {
		if h.IsLocal || !h.Enabled || h.Kind != protocol.HostKindSandbox || h.Sandbox == nil {
			continue
		}
		if _, gone := s.deletedMachine(h.ID); gone {
			continue
		}
		isStopped := h.Status == protocol.HostStatusStopped ||
			strings.EqualFold(strings.TrimSpace(h.Sandbox.SandboxState), sandbox.StateStopped)
		cached := h.Sandbox.CachedThreads
		if h.Sandbox.ProviderID == protocol.SandboxProviderBoat && h.Status != protocol.HostStatusOnline && h.Sandbox.SandboxState != sandbox.StateDeleted {
			// A websocket can disappear before the next provider check.
			if len(cached) == 0 {
				cached = s.knownBoatThreads(h.ID)
			}
		} else if !isStopped {
			continue
		}
		for _, th := range cached {
			if th.ID == "" {
				continue
			}
			th.HostID = h.ID
			if s.rememberRemoteThreadInfo(th, h.ID) {
				out = append(out, th)
			}
		}
	}
	s.noteAnswers(ctx, out)
	return append(out, s.keptThreads(ctx)...)
}

func (s *Server) isHostStoppedSandbox(ctx context.Context, hostID string) bool {
	hostID = strings.TrimSpace(hostID)
	if hostID == "" || s.hosts == nil || !s.isRemoteHost(hostID) {
		return false
	}
	h, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: hostID})
	if err != nil || h.Kind != protocol.HostKindSandbox {
		return false
	}
	if h.Status == protocol.HostStatusStopped {
		return true
	}
	return h.Sandbox != nil && (h.Sandbox.SandboxState == sandbox.StateStopped || h.Sandbox.SandboxState == sandbox.StateStopping)
}

// --- Transparent Multi-Host Routing & Aggregation Helpers ---

func (s *Server) isRemoteHost(hostID string) bool {
	return s.hosts != nil && !s.hosts.IsLocalHost(hostID)
}

// onlineRemoteHosts returns the hosts to ask for the request of ctx.
func (s *Server) onlineRemoteHosts(ctx context.Context) []protocol.Host {
	return s.toAsk(ctx, s.machines(ctx))
}

// machines returns the hosts as they are now.
func (s *Server) machines(ctx context.Context) []protocol.Host {
	if s.hosts == nil {
		return nil
	}
	all, err := s.hosts.ListHosts(ctx, protocol.HostListParams{})
	if err != nil {
		return nil
	}
	return all
}

// toAsk returns those of all that are online, to ask them for the request of ctx.
func (s *Server) toAsk(ctx context.Context, all []protocol.Host) []protocol.Host {
	var out []protocol.Host
	for _, h := range all {
		if h.IsLocal || !h.Enabled || h.Status != protocol.HostStatusOnline {
			continue
		}
		out = append(out, h)
	}
	return s.notAskedYet(ctx, out)
}

func (s *Server) isRemoteCaptainCached(threadID string) bool {
	if threadID == "" {
		return false
	}
	s.remoteIndexMu.RLock()
	meta, ok := s.remoteThreadMeta[threadID]
	s.remoteIndexMu.RUnlock()
	return ok && meta.Kind == protocol.ThreadKindCaptain
}

// forgetRemoteThread drops a thread of a host, but not one of the same ID on
// another: a fork of a sandbox has the same threads.
func (s *Server) forgetRemoteThread(hostID, threadID string) {
	if threadID == "" {
		return
	}
	s.remoteIndexMu.Lock()
	if owner := s.remoteThreads[threadID]; owner == "" || owner == hostID {
		delete(s.remoteThreads, threadID)
		delete(s.remoteThreadMeta, threadID)
		delete(s.listedThreads, threadID)
	}
	delete(s.disputedThreads, threadID)
	delete(s.threadRoutes, threadID)
	for id, owner := range s.remoteVisuals {
		if owner.threadID == threadID && owner.hostID == hostID {
			delete(s.remoteVisuals, id)
		}
	}
	s.remoteIndexMu.Unlock()
	if s.store != nil {
		delCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = s.store.DeleteRemoteThreadHistoryCache(delCtx, hostID, threadID)
		cancel()
	}
}

// forgetRemoteHost drops what the hub knows of a host. The chats of a deleted
// sandbox stay; those of a machine that was only removed are still on it.
func (s *Server) forgetRemoteHost(hostID string) {
	if hostID == "" {
		return
	}
	_ = s.store.DeleteCrewLinksOn(context.Background(), hostID)
	s.forgetCaptainsOn(context.Background(), hostID)
	s.remoteIndexMu.Lock()
	for id, hid := range s.remoteThreads {
		if hid == hostID {
			delete(s.remoteThreads, id)
		}
	}
	maps.DeleteFunc(s.threadRoutes, func(_, way string) bool { return way == hostID })
	maps.DeleteFunc(s.listedThreads, func(_ string, l listedThread) bool { return l.hostID == hostID })
	maps.DeleteFunc(s.wholeLists, func(p protocol.ThreadListParams, _ uint64) bool { return p.HostID == hostID })
	for id, meta := range s.remoteThreadMeta {
		if meta.HostID == hostID {
			delete(s.remoteThreadMeta, id)
		}
	}
	for id, hid := range s.remoteProjects {
		if hid == hostID {
			delete(s.remoteProjects, id)
		}
	}
	for id, hid := range s.remoteTerms {
		if hid == hostID {
			delete(s.remoteTerms, id)
		}
	}
	for id, hid := range s.remoteReqs {
		if hid == hostID {
			delete(s.remoteReqs, id)
		}
	}
	for id, hid := range s.remoteDriveVolumes {
		if hid == hostID {
			delete(s.remoteDriveVolumes, id)
		}
	}
	for id, hid := range s.remoteArtifacts {
		if hid == hostID {
			delete(s.remoteArtifacts, id)
		}
	}
	s.remoteIndexMu.Unlock()
	s.forgetSandboxActivity(hostID)
	if _, gone := s.deletedMachine(hostID); s.store != nil && !gone {
		delCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = s.store.DeleteRemoteThreadHistoryCacheForHost(delCtx, hostID)
		cancel()
	}
}

func (s *Server) rememberRemoteProject(projectID, hostID string) {
	if projectID == "" || !s.isRemoteHost(hostID) {
		return
	}
	s.remoteIndexMu.Lock()
	s.remoteProjects[projectID] = hostID
	s.remoteIndexMu.Unlock()
}

func (s *Server) rememberRemoteTerminal(terminalID, hostID string) {
	if terminalID == "" || !s.isRemoteHost(hostID) {
		return
	}
	s.remoteIndexMu.Lock()
	s.remoteTerms[terminalID] = hostID
	s.remoteIndexMu.Unlock()
}

func (s *Server) forgetRemoteTerminal(terminalID string) {
	if terminalID == "" {
		return
	}
	s.remoteIndexMu.Lock()
	delete(s.remoteTerms, terminalID)
	s.remoteIndexMu.Unlock()
}

func (s *Server) rememberRemoteRequest(reqID, hostID string) {
	if reqID == "" || !s.isRemoteHost(hostID) {
		return
	}
	s.remoteIndexMu.Lock()
	s.remoteReqs[reqID] = hostID
	s.remoteIndexMu.Unlock()
}

func (s *Server) rememberRemoteDriveVolume(volumeID, hostID string) {
	if volumeID == "" || !s.isRemoteHost(hostID) {
		return
	}
	s.remoteIndexMu.Lock()
	s.remoteDriveVolumes[volumeID] = hostID
	s.remoteIndexMu.Unlock()
}

func (s *Server) resolveDriveScopeHost(ctx context.Context, scope protocol.DriveVolumeScope, scopeID string) string {
	scopeID = strings.TrimSpace(scopeID)
	if scopeID == "" || s.hosts == nil {
		return ""
	}
	switch scope {
	case protocol.DriveScopeCaptain, protocol.DriveScopeThread:
		return s.resolveThreadHost(ctx, scopeID)
	case protocol.DriveScopeProject:
		return s.resolveProjectHost(ctx, scopeID)
	case "":
		if hid := s.resolveThreadHost(ctx, scopeID); hid != "" {
			return hid
		}
		return s.resolveProjectHost(ctx, scopeID)
	default:
		return ""
	}
}

func (s *Server) resolveDriveVolumeHost(ctx context.Context, volumeID string) string {
	volumeID = strings.TrimSpace(volumeID)
	if volumeID == "" || s.hosts == nil {
		return ""
	}
	if s.drive != nil {
		if _, err := s.drive.GetVolume(ctx, volumeID); err == nil {
			return ""
		}
	}
	if cached := s.knownRoute(ctx, s.remoteDriveVolumes, volumeID); cached != "" {
		return cached
	}
	for _, h := range s.onlineRemoteHosts(ctx) {
		var remote protocol.DriveVolumeListResult
		if err := s.proxyTypedRPC(ctx, h.ID, protocol.MethodDriveVolumeList, protocol.DriveVolumeListParams{}, &remote); err != nil {
			continue
		}
		for _, vol := range remote.Volumes {
			s.rememberRemoteDriveVolume(vol.ID, h.ID)
			if vol.ID == volumeID {
				return h.ID
			}
		}
	}
	return ""
}

func (s *Server) resolveThreadHost(ctx context.Context, threadID string) string {
	threadID = strings.TrimSpace(threadID)
	if threadID == "" || s.hosts == nil {
		return ""
	}
	if t, ok := targetIn(ctx, threadID); ok {
		return t.HostID
	}
	if t, err := s.store.GetThread(ctx, threadID); err == nil {
		if t.Subagent != nil && t.Subagent.Status != protocol.SubagentStatusDraft && s.isRemoteHost(t.HostID) {
			return t.HostID
		}
		return ""
	}
	// Before the cache, which holds what machines say of themselves.
	if link, err := s.store.LastCrewLink(ctx, threadID); err == nil && !link.Leaving {
		return link.HostID
	}
	if captain, err := s.store.RemoteCaptain(ctx, threadID); err == nil {
		return captain.HostID
	}
	s.remoteIndexMu.RLock()
	owner := s.remoteThreads[threadID]
	s.remoteIndexMu.RUnlock()
	if owner == "" {
		var err error
		if owner, err = s.store.RecordedThreadHost(ctx, threadID); err != nil {
			return ""
		}
		if owner != "" {
			s.rememberRemoteThread(threadID, owner)
		}
	}
	if owner != "" {
		return s.unlessPassed(ctx, owner)
	}
	if way := s.knownRoute(ctx, s.threadRoutes, threadID); way != "" {
		return way
	}
	if hostID := s.findThread(ctx, threadID); hostID != "" {
		return hostID
	}
	for _, th := range s.cachedThreadsForStoppedSandboxes(ctx) {
		if th.ID == threadID && th.HostID != "" {
			return th.HostID
		}
	}
	return ""
}

func (s *Server) resolveProjectHost(ctx context.Context, projectID string) string {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" || s.hosts == nil {
		return ""
	}
	if _, err := s.store.GetProject(ctx, projectID); err == nil {
		return ""
	}
	if cached := s.knownRoute(ctx, s.remoteProjects, projectID); cached != "" {
		return cached
	}
	for _, h := range s.onlineRemoteHosts(ctx) {
		cli, err := s.hosts.NoWakePeerClient(ctx, h.ID)
		if err != nil || cli == nil {
			continue
		}
		if _, err := cli.ProjectGet(ctx, projectID); err == nil {
			s.rememberRemoteProject(projectID, h.ID)
			return h.ID
		}
	}
	return ""
}

func (s *Server) resolveTerminalHost(ctx context.Context, terminalID string) string {
	terminalID = strings.TrimSpace(terminalID)
	if terminalID == "" || s.hosts == nil {
		return ""
	}
	if s.pty != nil {
		for _, sess := range s.pty.List("") {
			if sess.ID == terminalID {
				return ""
			}
		}
	}
	if cached := s.knownRoute(ctx, s.remoteTerms, terminalID); cached != "" {
		return cached
	}
	for _, h := range s.onlineRemoteHosts(ctx) {
		cli, err := s.hosts.NoWakePeerClient(ctx, h.ID)
		if err != nil || cli == nil {
			continue
		}
		if res, err := cli.TerminalList(ctx, protocol.TerminalListParams{}); err == nil && res != nil {
			for _, sess := range res.Sessions {
				s.rememberRemoteTerminal(sess.ID, h.ID)
				if sess.ID == terminalID {
					return h.ID
				}
			}
		}
	}
	return ""
}

func (s *Server) resolveWorktreeHost(ctx context.Context, worktreeID string) string {
	worktreeID = strings.TrimSpace(worktreeID)
	if worktreeID == "" || s.hosts == nil {
		return ""
	}
	if _, err := s.store.GetWorktree(ctx, worktreeID); err == nil {
		return ""
	}
	for _, h := range s.onlineRemoteHosts(ctx) {
		cli, err := s.hosts.NoWakePeerClient(ctx, h.ID)
		if err != nil || cli == nil {
			continue
		}
		if res, err := cli.WorktreeList(ctx, protocol.WorktreeListParams{IncludeArchived: true}); err == nil && res != nil {
			for _, wt := range res.Worktrees {
				if wt.ID == worktreeID {
					return h.ID
				}
			}
		}
	}
	return ""
}

func (s *Server) resolveRequestHost(ctx context.Context, requestID string) string {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" || s.hosts == nil {
		return ""
	}
	if _, err := s.store.GetRuntimeRequest(ctx, requestID); err == nil {
		return ""
	}
	if cached := s.knownRoute(ctx, s.remoteReqs, requestID); cached != "" {
		return cached
	}
	for _, h := range s.onlineRemoteHosts(ctx) {
		cli, err := s.hosts.NoWakePeerClient(ctx, h.ID)
		if err != nil || cli == nil {
			continue
		}
		if _, err := cli.RequestGet(ctx, requestID); err == nil {
			s.rememberRemoteRequest(requestID, h.ID)
			return h.ID
		}
	}
	return ""
}

// answerHost returns the machine that an answer goes to, or "" for this one, and
// the request there if the answer doesn't name its thread. It refuses an answer
// whose thread and machine don't belong together.
func (s *Server) answerHost(ctx context.Context, p protocol.RequestResolveParams) (string, protocol.RuntimeRequest, error) {
	var there protocol.RuntimeRequest
	if p.ThreadID == "" {
		return s.onlyHostWithRequest(ctx, p.ID)
	}
	hostID := s.resolveThreadHost(ctx, p.ThreadID)
	if p.HostID != "" && (s.isRemoteHost(p.HostID) != (hostID != "") || hostID != "" && p.HostID != hostID) {
		return "", there, refuse(protocol.ErrCodeConflict, "The thread that asks isn't on the machine this answer is for. Nothing was answered.")
	}
	return hostID, there, nil // sendAnswer or the engine compares the thread
}

// onlyHostWithRequest finds a request and its machine by the ID alone, which is
// all that older apps send. It never guesses: it refuses an ID that requests of
// several threads have, and one that may be in use on a machine it can't ask.
func (s *Server) onlyHostWithRequest(ctx context.Context, requestID string) (string, protocol.RuntimeRequest, error) {
	const again = "Nothing was answered. Update the Nova app, or answer in the thread on its own machine."
	var hostID string
	var only protocol.RuntimeRequest
	several := false
	// Hubs also answer for their own machines, so one request can come twice.
	found := func(on string, req protocol.RuntimeRequest) {
		if only.ID == "" {
			hostID, only = on, req
		} else if req.ThreadID != only.ThreadID {
			several = true
		}
	}
	if req, err := s.store.GetRuntimeRequest(ctx, requestID); err == nil {
		found("", req)
	}
	unasked := false
	// A hub that the answer passed must not send it back there.
	ctx = client.WithRoute(ctx, client.Route{Passed: client.RouteOf(ctx).Passed, Search: true})
	if s.hosts != nil {
		all, err := s.hosts.ListHosts(ctx, protocol.HostListParams{})
		unasked = err != nil
		for _, h := range all {
			if h.IsLocal || !h.Enabled {
				continue
			}
			if h.Status != protocol.HostStatusOnline {
				unasked = true
				continue
			}
			var there protocol.RuntimeRequest
			var rpcErr *protocol.RPCError
			err := s.proxyTypedRPC(ctx, h.ID, protocol.MethodRequestGet, protocol.IDParams{ID: requestID}, &there)
			if err == nil {
				found(h.ID, there)
			} else if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeNotFound {
				unasked = true
			}
		}
	}
	switch {
	case several:
		return "", only, refuse(protocol.ErrCodeConflict, "Several machines have a request with this ID. %s", again)
	case unasked && protocol.CountedRequestID(requestID):
		return "", only, refuse(protocol.ErrCodeConflict, "A machine that can't be asked now may have a request with this ID too. %s", again)
	}
	return hostID, only, nil
}

// stripHostIDFromRaw removes "hostId" from a JSON object payload before
// forwarding an RPC to its target peer daemon so the peer executes locally.
func stripHostIDFromRaw(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return raw
	}
	if _, exists := obj["hostId"]; !exists {
		return raw
	}
	delete(obj, "hostId")
	cleaned, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return cleaned
}

func (s *Server) proxyRawRPC(ctx context.Context, hostID, method string, rawParams json.RawMessage) (json.RawMessage, error) {
	raw, err := s.hosts.ProxyRPC(ctx, hostID, method, stripHostIDFromRaw(rawParams))
	if err == nil {
		s.touchSandboxActivityForMethod(hostID, method)
	}
	return raw, err
}

// threadAnywhere reads a thread of this machine or of the host that has it.
func (s *Server) threadAnywhere(ctx context.Context, id string) (protocol.Thread, error) {
	hostID := s.resolveThreadHost(ctx, id)
	if hostID == "" {
		return s.store.GetThread(ctx, id)
	}
	var remote protocol.Thread
	err := s.proxyTypedRPC(ctx, hostID, protocol.MethodThreadGet, protocol.IDParams{ID: id}, &remote)
	remote.HostID = hostID
	return remote, err
}

func (s *Server) proxyTypedRPC(ctx context.Context, hostID, method string, params any, out any) error {
	raw, err := s.hosts.ProxyRPC(ctx, hostID, method, params)
	if err != nil {
		return err
	}
	s.touchSandboxActivityForMethod(hostID, method)
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode proxied %s response from %s: %w", method, hostID, err)
		}
	}
	return nil
}

func isActiveRemoteRealtimeDelta(kind protocol.DeltaKind) bool {
	switch kind {
	case protocol.DeltaRunStart,
		protocol.DeltaRunEnd,
		protocol.DeltaTurnStart,
		protocol.DeltaTurnEnd,
		protocol.DeltaTextDelta,
		protocol.DeltaReasoningDelta,
		protocol.DeltaToolActivity,
		protocol.DeltaCommandOutput,
		protocol.DeltaRuntimeRequest,
		protocol.DeltaTerminalData,
		protocol.DeltaTerminalExit,
		protocol.DeltaAutomationRun:
		return true
	default:
		return false
	}
}

func isActiveRemoteRealtimeHint(hint *protocol.HintEvent) bool {
	if hint == nil || hint.Op == protocol.HintDelete || hint.HostIsBack { // The hub sends that one itself.
		return false
	}
	switch hint.Table {
	case protocol.TableThreads,
		protocol.TableRuns,
		protocol.TableMessages,
		protocol.TableTurnItems,
		protocol.TableRuntimeRequests,
		protocol.TableQueuedMessages:
		return true
	default:
		return false
	}
}

// publishRemoteRealtime forwards peer host hints and deltas into the local Hub's
// EventPubSub after clearing the remote daemon's SQLite sequence number so peer
// events are never dropped against the Hub's local highWaterSeq (and never
// skew Hub clients' local LastEventSeq cursors).
func (s *Server) publishRemoteRealtime(ev protocol.RealtimeEvent) {
	if s.engine == nil {
		return
	}
	if (ev.Hint != nil && ev.Hint.Table == protocol.TableLaunches) || (ev.Delta != nil && ev.Delta.Kind == protocol.DeltaLaunch) {
		return // another hub's launches belong to its own clients
	}
	if ev.Delta != nil && ev.Delta.Kind == protocol.DeltaSetupProgress && ev.Delta.SetupProgress != nil {
		sp := ev.Delta.SetupProgress
		if s.launches.setStep(sp.LaunchID, sp.Step, sp.Label, sp.Detail, sp.Phase, sp.Error) {
			return
		}
	}
	var deletedHostID, deletedThreadID string
	if ev.Hint != nil {
		cp := *ev.Hint
		cp.Seq = 0
		ev.Hint = &cp
		s.noteRemoteVisualHint(cp)
		if cp.HostIsBack {
			s.endRemoteHistoryBackoff(cp.Scopes.HostID)
			s.pushOpenRequests(cp.Scopes.HostID)
		}
		if cp.Table == protocol.TableThreads && cp.Op == protocol.HintDelete {
			deletedThreadID = strings.TrimSpace(cp.EntityID)
			deletedHostID = strings.TrimSpace(cp.Scopes.HostID)
			if deletedThreadID != "" {
				s.store.CloseReplica(deletedHostID, deletedThreadID)
				if !cp.NeverStarted {
					s.freshSandboxes.Delete(deletedHostID)
				}
				s.forgetRemoteThread(deletedHostID, deletedThreadID)
				cp = s.threadGone(context.Background(), cp)
			}
		} else {
			if isActiveRemoteRealtimeHint(&cp) && s.isRemoteHost(cp.Scopes.HostID) {
				s.touchSandboxActivity(cp.Scopes.HostID, time.Now().UTC())
			}
			if cp.Table == protocol.TableMessages && s.isRemoteHost(cp.Scopes.HostID) && strings.TrimSpace(cp.Scopes.ThreadID) != "" {
				s.scheduleRemoteHistorySync(cp.Scopes.HostID, cp.Scopes.ThreadID)
			}
		}
	}
	if ev.Delta != nil {
		cp := *ev.Delta
		cp.Seq = 0
		ev.Delta = &cp
		if isActiveRemoteRealtimeDelta(cp.Kind) && s.isRemoteHost(cp.HostID) {
			s.touchSandboxActivity(cp.HostID, time.Now().UTC())
		}
		if cp.Kind == protocol.DeltaTurnEnd && s.isRemoteHost(cp.HostID) && strings.TrimSpace(cp.ThreadID) != "" {
			s.scheduleRemoteHistorySync(cp.HostID, cp.ThreadID)
		}
		if cp.Kind == protocol.DeltaNotification && cp.Notification != nil && s.store != nil && s.isRemoteHost(cp.HostID) {
			persistCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_, _ = s.store.CreateNotification(persistCtx, cp.Notification.Notification)
			cancel()
		}
	}
	s.engine.Hub().PublishRelayed(ev)
	if deletedHostID != "" && ev.Hint.NeverStarted && s.isRemoteHost(deletedHostID) {
		if _, fresh := s.freshSandboxes.Load(deletedHostID); fresh {
			s.goCleanup(func() {
				s.maybeTeardownEmptyEphemeralSandbox(deletedHostID, deletedThreadID)
			})
		}
	}
}

func (s *Server) proxyRemoteStream(ctx context.Context, hostID, method string, params any, stampRealtime bool, emit func(any) error) error {
	stream, err := s.hosts.ProxyStream(ctx, hostID, method, params)
	if err != nil {
		return err
	}
	defer func() { _ = stream.Cancel() }()
	s.touchSandboxActivityForMethod(hostID, method)

	for {
		if stampRealtime {
			var ev protocol.RealtimeEvent
			ok, err := stream.NextContext(ctx, &ev)
			if !ok {
				return err
			}
			if ev.Hint != nil && ev.Hint.Scopes.HostID == "" {
				ev.Hint.Scopes.HostID = hostID
			}
			if ev.Delta != nil && ev.Delta.HostID == "" {
				ev.Delta.HostID = hostID
			}
			if !hosts.IsPassiveRemoteMethod(method) {
				if (ev.Delta != nil && isActiveRemoteRealtimeDelta(ev.Delta.Kind)) || isActiveRemoteRealtimeHint(ev.Hint) {
					s.touchSandboxActivity(hostID, time.Now().UTC())
				}
			}
			if err := emit(ev); err != nil {
				return err
			}
			continue
		}

		var raw json.RawMessage
		ok, err := stream.NextContext(ctx, &raw)
		if !ok {
			return err
		}
		s.touchSandboxActivityForMethod(hostID, method)
		if err := emit(raw); err != nil {
			return err
		}
		// The host stops when too much is unacknowledged, and the viewer
		// acknowledges to the hub alone. emit waits for the viewer. An error
		// means that the host is gone; what it sent before is still to come.
		if hasOutputWindow(method) {
			_ = stream.Ack(1)
		}
	}
}
