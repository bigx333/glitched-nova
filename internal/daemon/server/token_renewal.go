package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/protocol"
)

// Before #382, the start command of a sandbox's novad held its token, and
// commands are kept on the machine. So the hub gives each of those sandboxes a
// new token once, when it connects. Neither side can lock the other out:
//
//  1. The sandbox stores the new token beside the one that it has (POST).
//  2. The hub saves the new one and connects with it.
//  3. Then the sandbox drops the other one (PUT).
const (
	remoteTokenPath    = "/api/remote-token"
	renewedTokenLabel  = "renewed by the hub"
	renewalTimeout     = 5 * time.Second
	renewalUnconfirmed = "unconfirmed" // the sandbox still takes the old one too
	renewalDone        = "done"        // also for a token that was never in a command
)

// --- The sandbox's side ---

func (s *Server) handleRemoteToken(w http.ResponseWriter, r *http.Request) {
	if scope, ok := s.authenticateBearer(r); !ok || scope != protocol.ScopeFull {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	s.renewalMu.Lock()
	defer s.renewalMu.Unlock()
	// Only a token that the hub's bootstrap put in this file can be renewed.
	file := filepath.Join(s.cfg.DataDir, lifecycle.RemoteTokenFileName)
	if tok, err := lifecycle.ReadRemoteToken(file); err != nil || tok != s.Tokens().Full {
		http.NotFound(w, r)
		return
	}
	var err error
	if r.Method == http.MethodPost {
		var body struct {
			Token string `json:"token"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body) != nil || len(strings.TrimSpace(body.Token)) < 32 {
			http.Error(w, "bad token", http.StatusBadRequest)
			return
		}
		// One that the hub never saved is of no use to anybody.
		if err = s.revokeRenewedTokens(r.Context()); err == nil {
			_, err = s.store.CreateRemoteToken(r.Context(), renewedTokenLabel, body.Token, protocol.ScopeFull)
		}
	} else {
		err = s.keepOnlyToken(r, file)
	}
	if err != nil {
		slog.Warn("renew the token of this sandbox", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// keepOnlyToken makes the token of the request the only one of the hub.
func (s *Server) keepOnlyToken(r *http.Request, file string) error {
	pair := s.Tokens()
	for _, header := range []string{"X-Nova-Token", "Authorization"} {
		tok := extractRawAuthToken(r.Header.Get(header))
		rec, ok, err := s.store.ValidateRemoteToken(r.Context(), tok)
		if err != nil {
			return err
		}
		if !ok || rec.Label != renewedTokenLabel {
			continue
		}
		pair.Full = tok
		// The file first: a novad that starts again reads its token there.
		if err := lifecycle.WriteRemoteToken(file, tok); err != nil {
			return err
		}
		if err := lifecycle.WriteTokens(s.cfg.DataDir, pair); err != nil {
			return err
		}
		s.mu.Lock()
		s.tokens, s.remoteToken = pair, tok
		s.mu.Unlock()
		return s.revokeRenewedTokens(r.Context())
	}
	if lifecycle.ValidateBearer(r.Header.Get("X-Nova-Token"), pair.Full) || lifecycle.ValidateBearer(r.Header.Get("Authorization"), pair.Full) {
		return s.revokeRenewedTokens(r.Context()) // It is the only one already, as after a new bootstrap.
	}
	return errors.New("the request has a token of another client")
}

func (s *Server) revokeRenewedTokens(ctx context.Context) error {
	all, err := s.store.ListRemoteTokens(ctx, false)
	if err != nil {
		return err
	}
	for _, rec := range all {
		if rec.Label == renewedTokenLabel {
			if err := s.store.RevokeRemoteToken(ctx, rec.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// --- The hub's side ---

// renewSandboxToken returns the token to connect to a sandbox with, and what to
// do once that has worked. If anything fails, the hub goes on with the token
// that it has, and tries again the next time it connects.
func (s *Server) renewSandboxToken(ctx context.Context, hostID string, cfg protocol.BootstrapConfig) (string, func(context.Context)) {
	nothing := func(context.Context) {}
	failed := func(err error) { slog.Warn("renew the token of a sandbox", "host", hostID, "err", err) }
	token, state, err := s.hostSecrets.renewal(hostID)
	if err != nil || token == "" || token != cfg.Token || state == renewalDone {
		return cfg.Token, nothing
	}
	if state != renewalUnconfirmed {
		next, err := lifecycle.GenerateToken()
		if err != nil {
			failed(err)
			return cfg.Token, nothing
		}
		if err := askToRenew(ctx, http.MethodPost, cfg, next); err != nil {
			if !errors.Is(err, errNoRenewal) {
				failed(err)
			}
			return cfg.Token, nothing
		}
		if err := s.hostSecrets.setRenewal(hostID, token, next, renewalUnconfirmed); err != nil {
			failed(err)
			return cfg.Token, nothing
		}
		cfg.Token = next
	}
	return cfg.Token, func(ctx context.Context) {
		err := askToRenew(ctx, http.MethodPut, cfg, "")
		if err == nil {
			err = s.hostSecrets.setRenewal(hostID, cfg.Token, cfg.Token, renewalDone)
		}
		if err != nil {
			failed(err)
		}
	}
}

// errNoRenewal is the answer of an older novad, or of one that the bootstrap
// didn't start.
var errNoRenewal = errors.New("this novad can't renew its token")

func askToRenew(ctx context.Context, method string, cfg protocol.BootstrapConfig, next string) error {
	ctx, cancel := context.WithTimeout(ctx, renewalTimeout)
	defer cancel()
	body, err := json.Marshal(map[string]string{"token": next})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(cfg.HTTPURL, "/")+remoteTokenPath, bytes.NewReader(body))
	if err != nil {
		return err
	}
	for k, v := range cfg.ExtraHeaders {
		req.Header.Set(k, v)
	}
	if cfg.TokenHeader == "" || strings.EqualFold(cfg.TokenHeader, "Authorization") {
		req.Header.Set("Authorization", "Bearer "+cfg.Token)
	} else {
		req.Header.Set(cfg.TokenHeader, cfg.Token)
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNoContent:
		return nil
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		return errNoRenewal
	}
	return fmt.Errorf("the sandbox answered with status %d", resp.StatusCode)
}

func (hs *hostSecretStore) renewal(hostID string) (token, state string, err error) {
	hs.mu.RLock()
	defer hs.mu.RUnlock()
	data, err := hs.readLocked()
	return data[hostID].Token, data[hostID].Renewal, err
}

// setRenewal replaces the token old, unless something else has done so.
func (hs *hostSecretStore) setRenewal(hostID, old, token, state string) error {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	data, err := hs.readLocked()
	if err != nil {
		return err
	}
	entry := data[hostID]
	if entry.Token != old {
		return errors.New("the hub's saved token has changed")
	}
	entry.Token, entry.Renewal = token, state
	data[hostID] = entry
	return hs.writeLocked(data)
}
