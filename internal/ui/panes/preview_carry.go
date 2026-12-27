package panes

import (
	"context"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"glitched-nova/internal/ui/state"
)

// PortCarrier is a backend that can carry the port of a server on another
// machine over to this one. hostID is as the hub knows it, "" for the hub's
// own machine. It answers on port here until stop.
type PortCarrier interface {
	CarryPort(ctx context.Context, hostID string, port int) (here int, stop func(), err error)
}

type carried struct {
	here int
	stop func()
}

// carryOver shows the server at port of the other machine, once its port is
// carried over. customURL gives its scheme and page.
func (ps *servicePreviewState) carryOver(st *state.AppState, port int, customURL string) {
	at := url.URL{Scheme: "http", Path: "/"}
	if u, err := url.Parse(strings.TrimSpace(customURL)); err == nil && isWebURL(customURL) {
		at.Scheme, at.Path, at.RawQuery, at.Fragment = u.Scheme, u.Path, u.RawQuery, u.Fragment
	}
	show := func(here int) {
		at.Host = "127.0.0.1:" + strconv.Itoa(here)
		ps.activeURL.Set(at.String())
		ps.load(st, at.String())
	}
	ps.carryErr.Set("")
	if c, ok := ps.carried[port]; ok {
		show(c.here)
		return
	}
	ps.activeURL.Set("")
	var backend any
	if st != nil {
		backend = st.Backend
	}
	pc, ok := backend.(PortCarrier)
	if !ok {
		ps.carryErr.Set("Nova isn't connected to that machine.")
		return
	}
	hostID, machine := ps.hostID, ps.elsewhere.Peek()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		here, stop, err := pc.CarryPort(ctx, hostID, port)
		ps.post(st, func() {
			current := !ps.closed && ps.hostID == hostID && ps.elsewhere.Peek() == machine
			if err != nil {
				if current && ps.activePort.Peek() == port {
					ps.carryErr.Set(err.Error())
				}
				return
			}
			if _, twice := ps.carried[port]; !current || twice {
				stop()
			} else {
				if ps.carried == nil {
					ps.carried = make(map[int]carried)
				}
				ps.carried[port] = carried{here, stop}
			}
			if c, ok := ps.carried[port]; ok && current && ps.activePort.Peek() == port {
				show(c.here)
			}
		})
	}()
}

// dropCarried ends what is carried over.
func (ps *servicePreviewState) dropCarried() {
	for _, c := range ps.carried {
		c.stop()
	}
	ps.carried = nil
}

// loopbackPort is the port of a server's address that means the machine it is
// read on; 0 for any other.
func loopbackPort(raw string) int {
	u, err := url.Parse(raw)
	if err != nil || !isWebURL(raw) {
		return 0
	}
	host := strings.ToLower(u.Hostname())
	if ip := net.ParseIP(host); host != "localhost" && !strings.HasSuffix(host, ".localhost") && (ip == nil || !(ip.IsLoopback() || ip.IsUnspecified())) {
		return 0
	}
	if p, err := strconv.Atoi(u.Port()); err == nil {
		return p
	}
	return map[string]int{"http": 80, "https": 443}[u.Scheme]
}
