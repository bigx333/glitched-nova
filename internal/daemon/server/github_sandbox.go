package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"sync"
	"time"

	"glitched-nova/internal/daemon/accountpool"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/sandboxgithub"
)

// The sandbox's side of githubAccess.

const (
	// sandboxGitHubReconnect is how long git waits for a hub that is away.
	sandboxGitHubReconnect = 3 * time.Second
	// sandboxGitHubTimeout is longer than the hub's githubLookupTime.
	sandboxGitHubTimeout = 25 * time.Second
	maxIssuedTokens      = 8
)

// issuedTokens are the last logins that this sandbox got, which are kept out of
// transcripts. They are only in memory.
type issuedTokens struct {
	mu  sync.Mutex
	all []string
}

func (t *issuedTokens) add(token string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if token == "" || slices.Contains(t.all, token) {
		return
	}
	t.all = append(t.all, token)
	if len(t.all) > maxIssuedTokens {
		t.all = slices.Clone(t.all[1:])
	}
}

// values returns what to redact by name, with the form that git sends.
func (t *issuedTokens) values() map[string]string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.all) == 0 {
		return nil
	}
	out := make(map[string]string, 2*len(t.all))
	for i, token := range t.all {
		n := strconv.Itoa(i)
		out["GH_TOKEN#nova"+n] = token
		out["GH_TOKEN#nova-basic"+n] = base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	}
	return out
}

func (s *Server) askHubGitHub(ctx context.Context, wait time.Duration, path string) sandboxgithub.Reply {
	fail := func(state protocol.GitHubAccessState, message, fix string) sandboxgithub.Reply {
		return sandboxgithub.Reply{Access: protocol.SandboxGitHubAccess{State: state, Message: message, Fix: fix, CheckedAt: time.Now().UTC()}}
	}
	gone := fail(protocol.GitHubAccessDisconnected, "The hub, the machine where the main Nova daemon runs, is not connected to this sandbox.", "Check that the Nova daemon runs on the hub, that the hub is online, and that it shows this sandbox as connected.")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, accountpool.RelayBaseURL+path, nil)
	if err != nil {
		return gone
	}
	resp, err := s.pool.RelayClient(wait).Do(req)
	if err != nil {
		return gone
	}
	defer resp.Body.Close()
	var r sandboxgithub.Reply
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return fail(protocol.GitHubAccessUnsupported, s.hubTooOld("The hub, the machine where the main Nova daemon runs, is too old to share its GitHub login."), "Update the Nova daemon on the hub.")
	case resp.StatusCode == http.StatusForbidden:
		return fail(protocol.GitHubAccessUnsupported, "This machine is not a sandbox that Nova manages, so it gets no GitHub login.", `Run "gh auth login" on it.`)
	case resp.StatusCode != http.StatusOK, json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&r) != nil:
		return gone
	}
	return r
}

// handleSandboxGitHubLogin gives the hub's login to git and gh in this sandbox.
// It only answers programs on this machine that can read novad's own tokens.
func (s *Server) handleSandboxGitHubLogin(w http.ResponseWriter, r *http.Request) {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() || r.Header.Get("Origin") != "" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	tokens := s.Tokens()
	auth := r.Header.Get("Authorization")
	if !lifecycle.ValidateBearer(auth, tokens.Agent) && !lifecycle.ValidateBearer(auth, tokens.Full) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), sandboxGitHubTimeout)
	defer cancel()
	reply := s.askHubGitHub(ctx, sandboxGitHubReconnect, sandboxgithub.RelayLoginPath)
	s.githubTokens.add(reply.Token)
	writeGitHubReply(w, reply)
}

// followHubGitHub keeps this sandbox's git config in step with the hub's login.
func (s *Server) followHubGitHub(ctx context.Context) {
	rev := ""
	logged := false
	for ctx.Err() == nil {
		if err := s.pool.WaitRelay(ctx); err != nil {
			return
		}
		wctx, cancel := context.WithTimeout(ctx, githubWatchHold+sandboxGitHubTimeout)
		reply := s.askHubGitHub(wctx, 0, sandboxgithub.RelayWatchPath+"?rev="+url.QueryEscape(rev))
		cancel()
		if ctx.Err() != nil {
			return
		}
		if reply.Access.State != protocol.GitHubAccessDisconnected {
			if err := s.cfg.SandboxGitHub.WriteGitConfig(reply); err != nil && !logged {
				logged = true
				fmt.Fprintf(os.Stderr, "novad: write GitHub git config: %v\n", err)
			}
		}
		if reply.Rev != "" {
			rev = reply.Rev
			continue
		}
		// No answer, a hub that is too old, or one that has yet to save the
		// record of a new sandbox.
		pause := time.Second
		if reply.Access.State == protocol.GitHubAccessUnsupported {
			pause = 5 * time.Second
		}
		select {
		case <-ctx.Done():
		case <-time.After(pause):
		}
	}
}
