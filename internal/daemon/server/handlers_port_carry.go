package server

import (
	"context"
	"net"
	"net/http"
	"strconv"

	"github.com/coder/websocket"

	"glitched-nova/internal/portcarry"
	"glitched-nova/internal/protocol"
)

// handlePortCarry joins the caller with a server that listens on this machine,
// or on a host that this hub knows (263). Only the user's own apps may: with
// the same token they can open a shell there.
func (s *Server) handlePortCarry(w http.ResponseWriter, r *http.Request) {
	if !isAllowedOrigin(r.Header.Get("Origin")) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	who, subprotocol, ok := s.authenticateWS(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if who.scope != protocol.ScopeFull {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	port, err := strconv.Atoi(r.PathValue("port"))
	if err != nil || port < 1 || port > 65535 {
		http.Error(w, "bad port", http.StatusBadRequest)
		return
	}
	ctx, done, ok := s.whileSignedIn(context.WithoutCancel(r.Context()), who)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	defer done()
	defer context.AfterFunc(s.bgCtx, done)()
	there, err := s.dialPort(ctx, r.PathValue("host"), port)
	if err != nil {
		http.Error(w, "nothing answers at that port", http.StatusBadGateway)
		return
	}
	defer there.Close()
	defer context.AfterFunc(ctx, func() { _ = there.Close() })() // Join may wait for a server that reads nothing.
	opts := &websocket.AcceptOptions{InsecureSkipVerify: true}   // Origin was explicitly validated above.
	if subprotocol != "" {
		opts.Subprotocols = []string{subprotocol}
	}
	ws, err := websocket.Accept(w, r, opts)
	if err != nil {
		return
	}
	portcarry.Join(portcarry.Conn(ctx, ws), there)
}

func (s *Server) dialPort(ctx context.Context, hostID string, port int) (net.Conn, error) {
	if !s.isRemoteHost(hostID) {
		return portcarry.DialLocal(ctx, port)
	}
	leave, err := s.enterSandbox(ctx, hostID, "ports.carry")
	if err != nil {
		return nil, err
	}
	defer leave()
	peer, err := s.hosts.PeerClient(ctx, hostID)
	if err != nil {
		return nil, err
	}
	ws, err := peer.DialPath(ctx, portcarry.Path("", port))
	if err != nil {
		return nil, err
	}
	return portcarry.Conn(ctx, ws), nil
}
