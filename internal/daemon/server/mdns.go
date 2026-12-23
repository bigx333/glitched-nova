package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/lifecycle"
)

const (
	mdnsMulticastIP    = "224.0.0.251"
	mdnsMulticastPort  = 5353
	mdnsResponseTTL    = 120
	envDisableTSListen = "NOVA_DISABLE_TAILSCALE_LISTEN"
)

type tsCompanionCtxKey struct{}

func (s *Server) shouldAutoBindTailscale(port int) bool {
	if s.cfg.DisableTailscaleListener || s.cfg.StrictListenAddr {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv(envDisableTSListen))) {
	case "1", "true", "yes", "on":
		return false
	}
	return port == lifecycle.DefaultProdPort || port == lifecycle.DefaultDevPort
}

// validateTailscaleBindAddr ensures the companion listener only ever binds to a
// concrete Tailscale CGNAT IPv4 (100.64.0.0/10) or Tailscale ULA IPv6
// (fd7a:115c:a1e0::/48) address, rejecting wildcard, loopback, and LAN hosts.
func validateTailscaleBindAddr(addr string) error {
	host, portStr, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return fmt.Errorf("invalid tailscale bind address %q: %w", addr, err)
	}
	if port, err := strconv.Atoi(portStr); err != nil || port < 0 || port > 65535 {
		return fmt.Errorf("invalid tailscale bind port %q", portStr)
	}
	ip := net.ParseIP(strings.TrimSpace(host))
	if ip == nil || ip.IsUnspecified() || ip.IsLoopback() || !isTailscaleAddrIP(ip) {
		return fmt.Errorf("refusing non-tailscale bind address %q", addr)
	}
	return nil
}

func isTailscaleAddrIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		return v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127
	}
	v6 := ip.To16()
	return len(v6) == 16 && v6[0] == 0xfd && v6[1] == 0x7a && v6[2] == 0x11 && v6[3] == 0x5c && v6[4] == 0xa1 && v6[5] == 0xe0
}

// runTailscaleCompanion watches for an active local Tailscale instance and
// binds a companion TCP listener strictly on <tailscale-ip>:<port> (never
// 0.0.0.0 or LAN), serving the same authenticated HTTP/WS server and
// advertising the Tailscale URL via local mDNS so phones auto-discover the Mac
// simply by opening Glitched Nova.app. When Tailscale disconnects, the
// companion listener and mDNS advertiser are detached cleanly.
func (s *Server) runTailscaleCompanion(ctx context.Context, port int) {
	defer s.serveWG.Done()
	if port <= 0 {
		return
	}

	var (
		boundIP    string
		mdnsCancel context.CancelFunc
	)
	stopMDNS := func() {
		if mdnsCancel != nil {
			mdnsCancel()
			mdnsCancel = nil
		}
	}
	defer func() {
		stopMDNS()
		s.detachTailscaleListener()
	}()

	reconcile := func() {
		tsDNS, tsIP := detectDaemonTailscaleSelf(ctx)
		if tsIP == "" {
			if boundIP != "" {
				stopMDNS()
				s.detachTailscaleListener()
				boundIP = ""
				fmt.Fprintf(os.Stderr, "novad: tailscale disconnected; closed companion listener\n")
			}
			return
		}
		if tsIP == boundIP {
			return
		}
		if boundIP != "" {
			stopMDNS()
			s.detachTailscaleListener()
			boundIP = ""
		}
		target := net.JoinHostPort(tsIP, strconv.Itoa(port))
		if err := s.attachTailscaleListener(target); err != nil {
			return
		}
		boundIP = tsIP
		if tsDNS != "" {
			fmt.Fprintf(os.Stderr, "novad: tailscale listener ready on http://%s (%s)\n", target, tsDNS)
		} else {
			fmt.Fprintf(os.Stderr, "novad: tailscale listener ready on http://%s\n", target)
		}
		stopMDNS()
		mCtx, mCancel := context.WithCancel(ctx)
		mdnsCancel = mCancel
		s.serveWG.Add(1)
		go s.runMDNSAdvertiser(mCtx, port, false)
	}

	reconcile()

	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			reconcile()
		}
	}
}

// attachTailscaleListener validates addr is a concrete Tailscale IP before
// binding a companion TCP listener and attaching it to s.httpServer.
func (s *Server) attachTailscaleListener(addr string) error {
	if err := validateTailscaleBindAddr(addr); err != nil {
		return err
	}
	return s.attachCompanionListener(addr)
}

func (s *Server) attachCompanionListener(addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.shutting.Load() || s.httpServer == nil {
		s.mu.Unlock()
		_ = ln.Close()
		return errors.New("server shutting down")
	}
	prevSrv := s.tsHTTPServer
	prevLn := s.tsListener
	var tsSrv *http.Server
	tsSrv = &http.Server{
		Handler:           s.httpServer.Handler,
		ReadHeaderTimeout: s.httpServer.ReadHeaderTimeout,
		ConnContext: func(ctx context.Context, _ net.Conn) context.Context {
			return context.WithValue(ctx, tsCompanionCtxKey{}, tsSrv)
		},
	}
	s.tsListener = ln
	s.tsHTTPServer = tsSrv
	s.tsAddr = ln.Addr().String()
	s.mu.Unlock()

	if prevSrv != nil {
		s.closeCompanionWSConns(prevSrv)
		_ = prevSrv.Close()
	} else if prevLn != nil {
		_ = prevLn.Close()
	}

	s.serveWG.Add(1)
	go func() {
		defer s.serveWG.Done()
		_ = tsSrv.Serve(ln)
	}()
	return nil
}

func (s *Server) detachTailscaleListener() {
	s.mu.Lock()
	prevSrv := s.tsHTTPServer
	prevLn := s.tsListener
	s.tsHTTPServer = nil
	s.tsListener = nil
	s.tsAddr = ""
	s.mu.Unlock()
	if prevSrv != nil {
		s.closeCompanionWSConns(prevSrv)
		_ = prevSrv.Close()
	} else if prevLn != nil {
		_ = prevLn.Close()
	}
}

func (s *Server) closeCompanionWSConns(srv *http.Server) {
	if srv == nil {
		return
	}
	s.connsMu.Lock()
	var toClose []*wsConn
	for c := range s.conns {
		if c.companionSrv == srv {
			toClose = append(toClose, c)
		}
	}
	s.connsMu.Unlock()
	for _, c := range toClose {
		c.closeNow()
	}
}

// runMDNSAdvertiser listens for local mDNS PTR queries for
// _glitched-nova._tcp.local. and replies (unicast when RFC 6762 QU=1 is set)
// with this daemon's Tailscale DNS/IP, optional LAN IP, port, hostId, and live
// pairing status so nearby mobile devices automatically discover and pair over Tailscale.
func (s *Server) runMDNSAdvertiser(ctx context.Context, port int, includeLAN bool) {
	defer s.serveWG.Done()
	if port <= 0 {
		return
	}

	mcastAddr := &net.UDPAddr{IP: net.ParseIP(mdnsMulticastIP), Port: mdnsMulticastPort}
	conn, err := net.ListenMulticastUDP("udp4", nil, mcastAddr)
	if err != nil {
		return
	}
	defer conn.Close()

	var (
		metaMu      sync.RWMutex
		cachedTSDNS string
		cachedTSIP  string
		cachedLANIP string
		lastRefresh time.Time
	)

	refreshNetMeta := func(force bool) (tsDNS, tsIP, lanIP string) {
		metaMu.RLock()
		if !force && !lastRefresh.IsZero() && time.Since(lastRefresh) < 10*time.Second {
			tsDNS, tsIP, lanIP = cachedTSDNS, cachedTSIP, cachedLANIP
			metaMu.RUnlock()
			return
		}
		metaMu.RUnlock()

		tsDNS, tsIP = detectDaemonTailscaleSelf(ctx)
		if includeLAN {
			lanIP = detectDaemonLANIPv4()
		}

		metaMu.Lock()
		cachedTSDNS, cachedTSIP, cachedLANIP = tsDNS, tsIP, lanIP
		lastRefresh = time.Now()
		metaMu.Unlock()
		return tsDNS, tsIP, lanIP
	}

	// Prime network metadata asynchronously so first query replies immediately.
	go refreshNetMeta(true)

	hostname, _ := os.Hostname()
	hostname = strings.TrimSpace(hostname)
	if hostname == "" {
		hostname = s.hostID
	}

	buildAnnouncement := func() (client.MDNSAnnouncement, bool) {
		tsDNS, tsIP, lanIP := refreshNetMeta(false)
		if !includeLAN && tsIP == "" {
			return client.MDNSAnnouncement{}, false
		}
		pairing, _ := s.activePairingStatus(time.Now().UTC())
		tsURL := ""
		if tsDNS != "" {
			tsURL = fmt.Sprintf("http://%s:%d", tsDNS, port)
		} else if tsIP != "" {
			tsURL = fmt.Sprintf("http://%s:%d", tsIP, port)
		}
		return client.MDNSAnnouncement{
			Instance:     hostname,
			Name:         hostname,
			HostID:       s.hostID,
			Port:         port,
			TailscaleDNS: tsDNS,
			TailscaleIP:  tsIP,
			TailscaleURL: tsURL,
			LANIP:        lanIP,
			Version:      s.cfg.Version,
			PairingMode:  pairing,
		}, true
	}

	serveMDNSConn(ctx, conn, mcastAddr, buildAnnouncement)
}

func serveMDNSConn(ctx context.Context, conn *net.UDPConn, mcastAddr *net.UDPAddr, build func() (client.MDNSAnnouncement, bool)) {
	go func() {
		<-ctx.Done()
		_ = conn.SetReadDeadline(time.Now())
		_ = conn.Close()
	}()

	buf := make([]byte, 4096)
	for {
		n, src, err := conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			continue
		}
		questions, ok := client.ParseMDNSQuery(buf[:n])
		if !ok {
			continue
		}
		wantReply := false
		wantUnicast := false
		for _, q := range questions {
			if q.Name == client.NovaMDNSService || q.Name == "_services._dns-sd._udp.local." {
				wantReply = true
				if q.UnicastReply {
					wantUnicast = true
				}
			}
		}
		if !wantReply {
			continue
		}
		ann, ok := build()
		if !ok {
			continue
		}
		resp, err := client.EncodeMDNSResponse(ann, mdnsResponseTTL)
		if err != nil {
			continue
		}
		if wantUnicast && src != nil {
			_, _ = conn.WriteToUDP(resp, src)
		} else if mcastAddr != nil {
			_, _ = conn.WriteToUDP(resp, mcastAddr)
		}
	}
}

// detectDaemonTailscaleSelf queries the local authenticated Tailscale daemon
// via `tailscale status --json` and returns a validated Tailscale IPv4 and
// MagicDNS name, failing closed (empty strings) when Tailscale is unavailable,
// logged out, or stopped.
func detectDaemonTailscaleSelf(ctx context.Context) (dnsName, ipv4 string) {
	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	res, err := hosts.DiscoverTailscaleDetailed(probeCtx, hosts.TailscaleDiscoverOptions{
		Timeout: 2 * time.Second,
	})
	if err != nil || strings.TrimSpace(res.Warning) != "" {
		return "", ""
	}
	for _, raw := range res.SelfIPs {
		ip := net.ParseIP(strings.TrimSpace(raw))
		if ip == nil {
			continue
		}
		if v4 := ip.To4(); v4 != nil && isTailscaleAddrIP(v4) {
			ipv4 = v4.String()
			break
		}
	}
	if ipv4 == "" {
		return "", ""
	}
	if dns := strings.TrimSuffix(strings.TrimSpace(res.SelfDNSName), "."); strings.HasSuffix(strings.ToLower(dns), ".ts.net") {
		dnsName = dns
	}
	return dnsName, ipv4
}

func detectDaemonLANIPv4() string {
	conn, err := net.DialTimeout("udp4", "8.8.8.8:80", 300*time.Millisecond)
	if err != nil {
		return ""
	}
	defer conn.Close()
	ua, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok || ua.IP == nil {
		return ""
	}
	v4 := ua.IP.To4()
	if v4 == nil || v4.IsLoopback() || isTailscaleAddrIP(v4) {
		return ""
	}
	return v4.String()
}
