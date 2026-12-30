// Package preview shows the servers that run on a thread's machine: what the
// desktop's pane and the phone's page have in common.
package preview

import (
	"context"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// Ports lists the ports that the servers of a thread listen on, on the machine
// hostID, or where the thread is by now for "".
func Ports(ctx context.Context, hub state.Backend, hostID, threadID, folder string) ([]protocol.ListeningPort, error) {
	var res protocol.PortsListResult
	err := hub.Call(ctx, protocol.MethodPortsList, protocol.PortsListParams{HostID: hostID, WorktreePath: folder, ThreadID: threadID}, &res)
	return res.Ports, err
}

// PortLabel names a port in the list.
func PortLabel(p protocol.ListeningPort) string {
	return strings.TrimSpace(":" + strconv.Itoa(p.Port) + " " + p.Command)
}

// TypedPort is the port that the user wrote, as 3000 or :3000, or 0.
func TypedPort(text string) int {
	port, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), ":")))
	if err != nil || port < 1 || port > 65535 {
		return 0
	}
	return port
}

// Server is a port of another machine that is carried over to this one.
type Server struct {
	URL  func(page url.URL) string // of a page of it, here
	Stop func()
}

// Open carries a port over. hostID is as the hub knows it, "" for the hub's own
// machine.
type Open func(ctx context.Context, hostID string, port int) (Server, error)

// Machine holds the servers of one other machine that are carried over. It is
// for the UI thread alone; nil is one without servers.
type Machine struct {
	HostID  string
	Post    func(fn func()) // runs fn on the UI thread
	servers map[int]Server  // by the port there
	asked   int             // how often a server was to be shown; the last one counts
	closed  bool
}

// Show tells shown the address of the server at port, once it is carried over,
// or why it can't be. customURL gives its scheme and page. After another Show,
// or Close, shown isn't called any more.
func (m *Machine) Show(open Open, port int, customURL string, shown func(address string, err error)) {
	page := url.URL{Scheme: "http", Path: "/"}
	if u, err := url.Parse(strings.TrimSpace(customURL)); err == nil && IsWeb(customURL) {
		page.Scheme, page.Path, page.RawPath, page.RawQuery = u.Scheme, u.Path, u.RawPath, u.RawQuery
		page.Fragment, page.RawFragment = u.Fragment, u.RawFragment
	}
	m.asked++
	ask := m.asked
	if s, ok := m.servers[port]; ok {
		shown(s.URL(page), nil)
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		s, err := open(ctx, m.HostID, port)
		m.Post(func() {
			if err == nil {
				if m.closed || m.Has(port) {
					s.Stop()
				} else {
					if m.servers == nil {
						m.servers = make(map[int]Server)
					}
					m.servers[port] = s
				}
			}
			switch {
			case m.closed || ask != m.asked:
			case err != nil:
				shown("", err)
			default:
				shown(m.servers[port].URL(page), nil)
			}
		})
	}()
}

// Has says whether the server at port is carried over already.
func (m *Machine) Has(port int) bool {
	if m == nil {
		return false
	}
	_, ok := m.servers[port]
	return ok
}

// Close ends what is carried over.
func (m *Machine) Close() {
	if m == nil {
		return
	}
	m.closed = true
	for _, s := range m.servers {
		s.Stop()
	}
	m.servers = nil
}

// IsWeb says whether raw is the address of a web page.
func IsWeb(raw string) bool {
	lower := strings.ToLower(strings.TrimSpace(raw))
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

// LoopbackPort is the port of a server's address that means the machine it is
// read on; 0 for any other.
func LoopbackPort(raw string) int {
	u, err := url.Parse(raw)
	if err != nil || !IsWeb(raw) {
		return 0
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if ip := net.ParseIP(host); host != "localhost" && !strings.HasSuffix(host, ".localhost") && (ip == nil || !(ip.IsLoopback() || ip.IsUnspecified())) {
		return 0
	}
	if u.Port() != "" {
		return TypedPort(u.Port())
	}
	return map[string]int{"http": 80, "https": 443}[u.Scheme]
}
