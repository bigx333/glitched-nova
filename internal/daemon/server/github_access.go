package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/sandboxgithub"
	"path/filepath"
)

const (
	githubWatchTick = 5 * time.Second
	// githubRecheck is how old the state may get while a sandbox is connected
	// and gh's settings are unchanged. gh may raise a keychain prompt, so it is
	// not asked often.
	githubRecheck = 5 * time.Minute
	// githubRetry is the same without a login, except after a timeout.
	githubRetry = 30 * time.Second
	// githubStatusAge is how old a state an app may be shown.
	githubStatusAge  = time.Minute
	githubWatchHold  = 25 * time.Second
	githubLookupTime = 20 * time.Second
)

var githubOff = protocol.SandboxGitHubAccess{
	State:   protocol.GitHubAccessOff,
	Message: "GitHub access for sandboxes is turned off in Nova.",
	Fix:     `Turn on "Forward GitHub credentials to sandboxes" in Settings > Machines & sandboxes.`,
}

// githubAccess is the hub's side: it looks the login up when a sandbox needs
// it, and tells sandboxes and apps when its state changes. It keeps no token.
type githubAccess struct {
	pulls    *git.PullsClient
	enabled  func(context.Context) bool
	onChange func()

	mu      sync.Mutex
	cur     sandboxgithub.Reply // Without a token.
	rev     int64
	changed chan struct{}
	flight  *githubLookup
	hosts   map[string]int // Sandboxes that follow the state.
}

type githubLookup struct {
	done  chan struct{}
	reply sandboxgithub.Reply
}

func newGitHubAccess(pulls *git.PullsClient, enabled func(context.Context) bool, onChange func()) *githubAccess {
	// Revisions of an earlier run of the hub must not look current.
	return &githubAccess{pulls: pulls, enabled: enabled, onChange: onChange, rev: time.Now().UnixNano(), changed: make(chan struct{}), hosts: map[string]int{}}
}

// lookup asks gh now. Callers at the same time share one answer.
func (g *githubAccess) lookup(ctx context.Context) sandboxgithub.Reply {
	if !g.enabled(ctx) {
		return g.record(sandboxgithub.Reply{Access: githubOff})
	}
	g.mu.Lock()
	f := g.flight
	if f == nil {
		f = &githubLookup{done: make(chan struct{})}
		g.flight = f
		go func() {
			// One caller giving up must not fail the others.
			fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), githubLookupTime)
			defer cancel()
			f.reply = g.ask(fctx)
			g.mu.Lock()
			g.flight = nil
			g.mu.Unlock()
			close(f.done)
		}()
	}
	g.mu.Unlock()
	select {
	case <-f.done:
	case <-ctx.Done():
		return sandboxgithub.Reply{Access: protocol.SandboxGitHubAccess{State: protocol.GitHubAccessTimeout, Message: "The GitHub login was not found in time.", Fix: "Try again."}}
	}
	reply := g.record(f.reply)
	// The preference may have been turned off meanwhile.
	if !g.enabled(ctx) {
		return g.record(sandboxgithub.Reply{Access: githubOff})
	}
	return reply
}

func (g *githubAccess) ask(ctx context.Context) sandboxgithub.Reply {
	login, err := g.pulls.GitHubLogin(ctx)
	if err == nil && login.Token != "" {
		return sandboxgithub.Reply{
			Access: protocol.SandboxGitHubAccess{State: protocol.GitHubAccessReady, Account: login.Account},
			Name:   login.Name, Email: login.Email, Token: login.Token,
		}
	}
	var known *git.GitHubLoginError
	if errors.As(err, &known) {
		return sandboxgithub.Reply{Access: protocol.SandboxGitHubAccess{State: known.State, Message: known.Message, Fix: known.Fix}}
	}
	// The text of an unknown error could hold anything.
	return sandboxgithub.Reply{Access: protocol.SandboxGitHubAccess{
		State: protocol.GitHubAccessError, Message: "The GitHub login could not be read.", Fix: `Check that "gh auth status" works in a terminal on the hub, the machine where the main Nova daemon runs.`,
	}}
}

// record remembers what r says, without its token, and returns r.
func (g *githubAccess) record(r sandboxgithub.Reply) sandboxgithub.Reply {
	r.Access.CheckedAt = time.Now().UTC()
	g.mu.Lock()
	same := g.cur.Access.Same(r.Access) && g.cur.Name == r.Name && g.cur.Email == r.Email
	if !same {
		g.rev++
		close(g.changed)
		g.changed = make(chan struct{})
	}
	r.Rev = strconv.FormatInt(g.rev, 10)
	g.cur = r
	g.cur.Token = ""
	g.mu.Unlock()
	if !same && g.onChange != nil {
		g.onChange()
	}
	return r
}

func (g *githubAccess) current() (sandboxgithub.Reply, <-chan struct{}) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.cur, g.changed
}

// status returns the state for an app, asking again if it is old or fresh is set.
func (g *githubAccess) status(ctx context.Context, fresh bool) protocol.SandboxGitHubAccess {
	cur, _ := g.current()
	if !fresh && cur.Access.State != "" && time.Since(cur.Access.CheckedAt) < githubStatusAge {
		return cur.Access
	}
	return g.lookup(ctx).Access
}

// preferenceChanged makes sandboxes follow the preference at once.
func (g *githubAccess) preferenceChanged(on bool) {
	if !on {
		g.record(sandboxgithub.Reply{Access: githubOff})
		return
	}
	go g.lookup(context.Background())
}

// watch notices changes of the login while sandboxes are connected.
func (g *githubAccess) watch(ctx context.Context) {
	t := time.NewTicker(githubWatchTick)
	defer t.Stop()
	last := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		g.mu.Lock()
		followed, cur := len(g.hosts) > 0, g.cur.Access
		g.mu.Unlock()
		if !followed {
			continue
		}
		stamp := g.pulls.GitHubLoginStamp()
		age := time.Since(cur.CheckedAt)
		waiting := cur.State != protocol.GitHubAccessReady && cur.State != protocol.GitHubAccessTimeout
		if stamp != last || age >= githubRecheck || waiting && age >= githubRetry {
			last = stamp
			g.lookup(ctx)
		}
	}
}

func (g *githubAccess) follow(hostID string) (stop func()) {
	g.mu.Lock()
	g.hosts[hostID]++
	g.mu.Unlock()
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.hosts[hostID]--; g.hosts[hostID] <= 0 {
			delete(g.hosts, hostID)
		}
	}
}

// serve answers a sandbox that this hub manages.
func (g *githubAccess) serve(w http.ResponseWriter, r *http.Request, hostID string) {
	var reply sandboxgithub.Reply
	switch r.URL.Path {
	case sandboxgithub.RelayLoginPath:
		reply = g.lookup(r.Context())
	case sandboxgithub.RelayWatchPath:
		defer g.follow(hostID)()
		cur, changed := g.current()
		if cur.Access.State == "" {
			g.lookup(r.Context())
			cur, changed = g.current()
		}
		if cur.Rev == r.URL.Query().Get("rev") {
			hold := time.NewTimer(githubWatchHold)
			defer hold.Stop()
			select {
			case <-changed:
			case <-hold.C:
			case <-r.Context().Done():
				return
			}
			cur, _ = g.current()
		}
		reply = cur
	default:
		http.NotFound(w, r)
		return
	}
	writeGitHubReply(w, reply)
}

func writeGitHubReply(w http.ResponseWriter, reply sandboxgithub.Reply) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(reply)
}

func (s *Server) wireGitHubAccess() {
	s.github = newGitHubAccess(s.pulls, func(ctx context.Context) bool {
		prefs, err := s.store.GetPreferences(context.WithoutCancel(ctx))
		return err == nil && prefs.SandboxGitCredentialsEnabled()
	}, func() {
		if !s.shutting.Load() {
			s.engine.EmitHint(context.Background(), protocol.TableSandboxes, protocol.HintUpdate, "github", protocol.HintScopes{})
		}
	})
	s.pool.SetRelayHandler(sandboxgithub.RelayPrefix, func(w http.ResponseWriter, r *http.Request, hostID string) {
		if !s.managesSandbox(r.Context(), hostID) {
			http.Error(w, "not a managed sandbox", http.StatusForbidden)
			return
		}
		s.github.serve(w, r, hostID)
	})
	s.pool.SetRelayHandler(hubRPCPrefix, s.serveHubRPC)
	s.readAgentSettings = func() provider.AgentSettings { return provider.ReadAgentSettings(os.Getenv) }
	s.fromHub.loadRules(filepath.Join(s.cfg.DataDir, "hub-rules.json"))
	s.engine.SetHubSettings(s.agentSettings)
	s.engine.SetHubChoices(func(own protocol.AppPreferences) protocol.AppPreferences { return s.fromHub.current().Nova.Over(own) })
	s.engine.SetExtraRedactions(s.githubTokens.values)
}

// sandboxOnRecord checks that the machine matches a provider record. A
// machine that was paired, or added as a sandbox by hand, has no such record.
func (s *Server) sandboxOnRecord(ctx context.Context, hostID string) (protocol.Host, bool) {
	host, err := s.store.GetHost(ctx, hostID)
	if err != nil || host.Kind != protocol.HostKindSandbox || host.Sandbox == nil || host.Sandbox.SandboxID == "" {
		return host, false
	}
	sb, err := s.store.GetSandbox(ctx, host.Sandbox.SandboxID)
	return host, err == nil && sb.HostID == hostID && sb.ProviderID == host.Sandbox.ProviderID
}

func (s *Server) managesSandbox(ctx context.Context, hostID string) bool {
	host, ok := s.sandboxOnRecord(ctx, hostID)
	return ok && managedSandbox(host)
}
