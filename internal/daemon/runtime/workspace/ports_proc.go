package workspace

import (
	"encoding/hex"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"glitched-nova/internal/protocol"
)

// scanProc finds the listening TCP ports in Linux's /proc, with the folder of
// each program that listens and the parent of every process.
func scanProc(dir string) (ports []protocol.ListeningPort, cwds map[int]string, ppids map[int]int) {
	cwds, ppids = map[int]string{}, map[int]int{}
	byInode := map[string]int{} // socket -> index in ports
	seen := map[int]bool{}
	for _, name := range []string{"tcp", "tcp6"} {
		raw, err := os.ReadFile(filepath.Join(dir, "net", name))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(raw), "\n") {
			f := strings.Fields(line)
			if len(f) < 10 || f[3] != "0A" { // 0A: listening
				continue
			}
			host, port, ok := parseProcAddress(f[1])
			if !ok || seen[port] || !isLocalhostListenHost(host) {
				continue
			}
			seen[port] = true
			byInode[f[9]] = len(ports)
			ports = append(ports, listeningPort(host, port))
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ports, cwds, ppids
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		proc := filepath.Join(dir, e.Name())
		comm := ""
		if stat, err := os.ReadFile(filepath.Join(proc, "stat")); err == nil {
			// "PID (name) state PPID …", and the name may hold anything.
			text := string(stat)
			if open, end := strings.IndexByte(text, '('), strings.LastIndexByte(text, ')'); open >= 0 && end > open {
				comm = text[open+1 : end]
				if rest := strings.Fields(text[end+1:]); len(rest) > 1 {
					ppids[pid], _ = strconv.Atoi(rest[1])
				}
			}
		}
		fds, _ := os.ReadDir(filepath.Join(proc, "fd"))
		for _, fd := range fds {
			link, err := os.Readlink(filepath.Join(proc, "fd", fd.Name()))
			if err != nil || !strings.HasPrefix(link, "socket:[") {
				continue
			}
			i, ok := byInode[strings.TrimSuffix(strings.TrimPrefix(link, "socket:["), "]")]
			if !ok || ports[i].PID != 0 && ppids[pid] == ports[i].PID {
				continue // a child that inherited the socket
			}
			ports[i].PID, ports[i].Command = pid, comm
			if cwd, err := os.Readlink(filepath.Join(proc, "cwd")); err == nil {
				cwds[pid] = cwd
			}
		}
	}
	return ports, cwds, ppids
}

// parseProcAddress reads "0100007F:0C33": the address in 32-bit words of the
// machine's byte order, which is little-endian wherever Nova runs.
func parseProcAddress(s string) (host string, port int, ok bool) {
	addr, portHex, found := strings.Cut(s, ":")
	raw, err := hex.DecodeString(addr)
	p, perr := strconv.ParseUint(portHex, 16, 16)
	if !found || err != nil || perr != nil || p == 0 || (len(raw) != net.IPv4len && len(raw) != net.IPv6len) {
		return "", 0, false
	}
	for i := 0; i < len(raw); i += 4 {
		raw[i], raw[i+1], raw[i+2], raw[i+3] = raw[i+3], raw[i+2], raw[i+1], raw[i]
	}
	return net.IP(raw).String(), int(p), true
}

func listeningPort(host string, port int) protocol.ListeningPort {
	shown := "127.0.0.1"
	if host == "::1" {
		shown = "localhost"
	}
	return protocol.ListeningPort{Port: port, Host: shown, URL: "http://" + net.JoinHostPort(shown, strconv.Itoa(port))}
}
