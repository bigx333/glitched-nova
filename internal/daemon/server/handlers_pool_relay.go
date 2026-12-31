package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/coder/websocket"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/accountpool"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/protocol"
)

const (
	poolRelayMinBackoff = time.Second
	// Shorter than the wait a relayed request allows for a reconnect.
	poolRelayMaxBackoff = 15 * time.Second
	poolRelayStableFor  = time.Minute

	poolRelayUpgradeLimit = 5 * time.Second
)

// servePoolRelay lends this daemon's account pool to a connected sandbox.
// Sandboxes have no provider login of their own and cannot dial back here, so
// the pool is served over a connection this side opens and keeps open.
func (s *Server) servePoolRelay(ctx context.Context, host protocol.Host, cli *client.Client, ready func(), problem func(string)) {
	if host.Kind != protocol.HostKindSandbox {
		return
	}
	backoff := poolRelayMinBackoff
	logged, refusal := false, ""
	for ctx.Err() == nil {
		started := time.Now()
		err := s.servePoolRelayOnce(ctx, host.ID, cli, func() { problem(""); ready() })
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) >= poolRelayStableFor {
			backoff, logged = poolRelayMinBackoff, false
		}
		if refused, ok := errors.AsType[*accountpool.RelayRefusedError](err); ok {
			problem(refused.Error())
			ready() // Waiting longer won't help.
			if refusal != refused.Error() {
				refusal = refused.Error()
				fmt.Fprintf(os.Stderr, "novad: %s refused this novad (%s) as its hub: %s\n", host.ID, s.asHub(), refusal)
			}
		} else if err != nil && !logged {
			logged = true
			fmt.Fprintf(os.Stderr, "novad: account pool relay to %s failed: %s\n", host.ID, client.WithoutURLSecrets(err.Error()))
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, poolRelayMaxBackoff)
	}
}

func (s *Server) servePoolRelayOnce(ctx context.Context, hostID string, cli *client.Client, attached func()) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ws, err := cli.DialPathWith(ctx, accountpool.RelayPath, s.asHub().Header())
	if err != nil {
		if answer, ok := errors.AsType[*client.DialRefusedError](err); ok {
			return cmp.Or(accountpool.RelayRefusal(answer.Response), err)
		}
		return err
	}
	s.issueTakeovers.Store(hostID, &issueTakeover{}) // before it can ask for issues
	return s.pool.ServeRelay(ctx, accountpool.RelayConn(ctx, ws), hostID, func() {
		go s.greetIssuesOf(ctx, hostID)
		_ = s.retryWaiting(s.bgCtx, hostID, "") // The machine is online.
		attached()
	})
}

// asHub is what this novad says of itself to the machines that it is the hub of.
func (s *Server) asHub() accountpool.RelayHub {
	return accountpool.RelayHub{Process: s.process, Version: cmp.Or(sandbox.HubCommit(), s.cfg.Version)}
}

// handlePoolRelay accepts the pool owner's relay. Whoever holds it sees and
// answers this daemon's model traffic, so it needs a full-scope token, and
// can't push out another hub that is there.
func (s *Server) handlePoolRelay(w http.ResponseWriter, r *http.Request) {
	if !isAllowedOrigin(r.Header.Get("Origin")) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	who, ok := s.authenticateBearer(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if who.scope != protocol.ScopeFull {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	ctx, done, ok := s.whileSignedIn(context.WithoutCancel(r.Context()), who)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	defer done()
	waiting, stop := context.WithCancel(r.Context())
	defer stop()
	defer context.AfterFunc(ctx, stop)()
	admission, err := s.pool.AdmitRelay(waiting, accountpool.RelayHubFrom(r.Header))
	if err == nil {
		defer admission.Release()
	}
	if ctx.Err() != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if err != nil {
		if refused, ok := errors.AsType[*accountpool.RelayRefusedError](err); ok {
			refused.WriteTo(w)
		}
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(poolRelayUpgradeLimit)) // Until the upgrade is done.
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true, // Origin was explicitly validated above.
	})
	if err != nil {
		return
	}
	admission.Attached = func() { go s.greetHub(ctx) }
	_ = s.pool.AttachRelay(ctx, accountpool.RelayConn(ctx, ws), admission)
}
