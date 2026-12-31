package main

import (
	"encoding/hex"
	"fmt"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
)

// listensOn reports whether process pid has a socket that is in the way of addr.
func listensOn(pid int, addr string) bool {
	want, err := net.ResolveTCPAddr("tcp", addr)
	if err != nil {
		return false
	}
	dir := fmt.Sprintf("/proc/%d/fd", pid)
	fds, _ := os.ReadDir(dir)
	var has []string
	for _, fd := range fds {
		if file, err := os.Readlink(dir + "/" + fd.Name()); err == nil && strings.HasPrefix(file, "socket:") {
			has = append(has, file)
		}
	}
	// Read last, so that one that was closed meanwhile doesn't count.
	return slices.ContainsFunc(listeningSockets(want.AddrPort()), func(s string) bool { return slices.Contains(has, s) })
}

// listeningSockets returns "socket:[inode]" of those in the way of addr.
func listeningSockets(addr netip.AddrPort) (sockets []string) {
	want := addr.Addr().Unmap()
	for _, table := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		data, _ := os.ReadFile(table)
		for line := range strings.Lines(string(data)) {
			f := strings.Fields(line) // 1 is the local address, 3 the state, 9 the inode
			if len(f) < 10 || f[3] != "0A" {
				continue
			}
			ip, port, ok := procAddr(f[1])
			if ok && port == addr.Port() && (ip == want || ip.IsUnspecified() || !want.IsValid() || want.IsUnspecified()) {
				sockets = append(sockets, "socket:["+f[9]+"]")
			}
		}
	}
	return sockets
}

// procAddr reads "0100007F:6B58": an address in 32-bit words of this machine's
// byte order (little-endian on all that novad runs on), and a port.
func procAddr(s string) (ip netip.Addr, port uint16, ok bool) {
	host, p, _ := strings.Cut(s, ":")
	raw, err := hex.DecodeString(host)
	n, perr := strconv.ParseUint(p, 16, 16)
	if err != nil || perr != nil || len(raw)%4 != 0 {
		return ip, 0, false
	}
	for word := range slices.Chunk(raw, 4) {
		slices.Reverse(word)
	}
	ip, ok = netip.AddrFromSlice(raw)
	return ip.Unmap(), uint16(n), ok
}
