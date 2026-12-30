package server

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/coder/websocket"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/accountpool"
	"glitched-nova/internal/protocol"
)

const (
	poolRelayMinBackoff = time.Second
	// Shorter than the wait a relayed request allows for a reconnect.
	poolRelayMaxBackoff = 15 * time.Second
	poolRelayStableFor  = time.Minute
)

// servePoolRelay lends this daemon's account pool to a connected sandbox.
// Sandboxes have no provider login of their own and cannot dial back here, so
// the pool is served over a connection this side opens and keeps open.
func (s *Server) servePoolRelay(ctx context.Context, host protocol.Host, cli *client.Client, ready func()) {
	if host.Kind != protocol.HostKindSandbox {
		return
	}
	backoff := poolRelayMinBackoff
	logged := false
	for ctx.Err() == nil {
		started := time.Now()
		err := s.servePoolRelayOnce(ctx, host.ID, cli, ready)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) >= poolRelayStableFor {
			backoff, logged = poolRelayMinBackoff, false
		}
		if err != nil && !logged {
			logged = true
			fmt.Fprintf(os.Stderr, "novad: account pool relay to %s failed: %v\n", host.ID, err)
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
	ws, err := cli.DialPath(ctx, accountpool.RelayPath)
	if err != nil {
		return err
	}
	s.issueTakeovers.Store(hostID, &issueTakeover{}) // before it can ask for issues
	return s.pool.ServeRelay(ctx, accountpool.RelayConn(ctx, ws), hostID, func() {
		go s.greetIssuesOf(ctx, hostID)
		s.goCleanup(func() { // The machine is online: also try what failed before.
			if err := s.markWaiting(s.bgCtx, hostID, "", ""); err != nil {
				slog.Error("messages waiting for a machine", "host", hostID, "err", err)
			}
		})
		attached()
	})
}

// handlePoolRelay accepts the pool owner's relay. Whoever holds it sees and
// answers this daemon's model traffic, so it needs a full-scope token.
func (s *Server) handlePoolRelay(w http.ResponseWriter, r *http.Request) {
	if !isAllowedOrigin(r.Header.Get("Origin")) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	scope, ok := s.authenticateBearer(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if scope != protocol.ScopeFull {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true, // Origin was explicitly validated above.
	})
	if err != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	defer cancel()
	go s.greetHub(ctx)
	_ = s.pool.AttachRelay(ctx, accountpool.RelayConn(ctx, ws))
}
