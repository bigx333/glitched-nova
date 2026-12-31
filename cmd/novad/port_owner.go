package main

import (
	"encoding/hex"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// portOwner returns the process that listens where addr can't be listened on
// because of it, or 0 if that isn't clear, as for one of another user.
func portOwner(addr string) int {
	want, err := net.ResolveTCPAddr("tcp", addr)
	if err != nil {
		return 0
	}
	// For a moment, a process that novad starts has the socket too.
	for range 20 {
		sockets := listeningSockets(want.AddrPort())
		if len(sockets) == 0 {
			return 0
		}
		if pids := processesWith(sockets); len(pids) == 1 {
			return pids[0]
		} else if len(pids) == 0 {
			return 0
		}
		time.Sleep(10 * time.Millisecond)
	}
	return 0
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

func processesWith(sockets []string) (pids []int) {
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	for _, dir := range dirs {
		fds, _ := os.ReadDir(dir + "/fd")
		if slices.ContainsFunc(fds, func(fd os.DirEntry) bool {
			file, err := os.Readlink(fmt.Sprintf("%s/fd/%s", dir, fd.Name()))
			return err == nil && slices.Contains(sockets, file)
		}) {
			pid, _ := strconv.Atoi(filepath.Base(dir))
			pids = append(pids, pid)
		}
	}
	return pids
}
