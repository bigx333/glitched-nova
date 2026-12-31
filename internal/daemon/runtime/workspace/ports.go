package workspace

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
)

const defaultPortProbeTimeout = 250 * time.Millisecond

// PortScanner discovers locally listening TCP ports and tags those belonging
// to the active workspace CWD or PTY process subtrees.
type PortScanner struct {
	lsofBin string
	psBin   string
	procDir string // read where there is no lsof, as in a sandbox
}

// NewPortScanner creates a PortScanner using system `lsof` and `ps`.
func NewPortScanner() *PortScanner {
	return &PortScanner{
		lsofBin: "lsof",
		psBin:   "ps",
		procDir: "/proc",
	}
}

// List discovers active localhost/wildcard listening TCP ports on macOS/Unix
// via `lsof -nP -iTCP -sTCP:LISTEN -F pcPn`, enriches them with process CWDs
// and parent-PID matching against worktreePath and ptyPIDs.
func (s *PortScanner) List(ctx context.Context, worktreePath string, ptyPIDs []int) ([]protocol.ListeningPort, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	scanCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	if _, err := exec.LookPath(s.lsofBin); err != nil {
		ports, cwds, ppids := scanProc(s.procDir)
		return markWorkspacePorts(ports, cwds, ppids, worktreePath, ptyPIDs), nil
	}
	out, err := exec.CommandContext(scanCtx, s.lsofBin, "-nP", "-iTCP", "-sTCP:LISTEN", "-F", "pcPn").Output()
	if err != nil {
		// lsof returns exit code 1 when no listening sockets match.
		if len(out) == 0 {
			return nil, nil
		}
	}

	ports := ParseLsofListenOutput(string(out))
	if len(ports) == 0 {
		return nil, nil
	}

	// Collect unique PIDs to query CWDs in one lsof batch.
	pidSet := make(map[int]struct{}, len(ports))
	pidStrings := make([]string, 0, len(ports))
	for _, p := range ports {
		if p.PID > 0 {
			if _, ok := pidSet[p.PID]; !ok {
				pidSet[p.PID] = struct{}{}
				pidStrings = append(pidStrings, strconv.Itoa(p.PID))
			}
		}
	}
	cwds := s.lookupCWDs(scanCtx, pidStrings)
	ppids := s.lookupParentPIDs(scanCtx)

	return markWorkspacePorts(ports, cwds, ppids, worktreePath, ptyPIDs), nil
}

// markWorkspacePorts adds each port's folder, marks the ones that belong to the
// workspace and puts those first.
func markWorkspacePorts(ports []protocol.ListeningPort, cwds map[int]string, ppids map[int]int, worktreePath string, ptyPIDs []int) []protocol.ListeningPort {
	ports = slices.DeleteFunc(ports, func(p protocol.ListeningPort) bool { return isNova(p) })
	ptySet := make(map[int]bool, len(ptyPIDs))
	for _, pid := range ptyPIDs {
		if pid > 0 {
			ptySet[pid] = true
		}
	}
	canonWorktree := ""
	if strings.TrimSpace(worktreePath) != "" {
		canonWorktree = canonicalEval(worktreePath)
	}

	for i := range ports {
		if cwd, ok := cwds[ports[i].PID]; ok {
			ports[i].Cwd = cwd
		}
		if isDescendantOfAny(ports[i].PID, ptySet, ppids) {
			ports[i].Workspace = true
		} else if canonWorktree != "" && ports[i].Cwd != "" && isContained(canonWorktree, canonicalEval(ports[i].Cwd)) {
			ports[i].Workspace = true
		}
	}

	sort.Slice(ports, func(i, j int) bool {
		if ports[i].Workspace != ports[j].Workspace {
			return ports[i].Workspace
		}
		return ports[i].Port < ports[j].Port
	})
	return ports
}

// isNova reports whether a Nova itself listens there, this one or another. There
// is no page to preview.
func isNova(p protocol.ListeningPort) bool {
	return p.PID != 0 && p.PID == os.Getpid() || p.Command == "novad" || p.Command == "nova"
}

// Probe performs a fast 250ms TCP dial check against 127.0.0.1:<port>.
func (s *PortScanner) Probe(ctx context.Context, port int) (protocol.PortsProbeResult, error) {
	if port <= 0 || port > 65535 {
		return protocol.PortsProbeResult{}, fmt.Errorf("ports: invalid port %d", port)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	d := net.Dialer{Timeout: defaultPortProbeTimeout}
	conn, err := d.DialContext(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", port))
	url := fmt.Sprintf("http://127.0.0.1:%d", port)
	if err != nil {
		return protocol.PortsProbeResult{Reachable: false, URL: url}, nil
	}
	_ = conn.Close()
	return protocol.PortsProbeResult{Reachable: true, URL: url}, nil
}

// ParseLsofListenOutput parses `lsof -nP -iTCP -sTCP:LISTEN -F pcPn` output
// into deduplicated localhost ListeningPort entries.
func ParseLsofListenOutput(raw string) []protocol.ListeningPort {
	var (
		curPID  int
		curCmd  string
		seen    = make(map[int]bool)
		results []protocol.ListeningPort
	)

	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if len(line) < 2 {
			continue
		}
		tag := line[0]
		val := line[1:]
		switch tag {
		case 'p':
			curPID, _ = strconv.Atoi(val)
			curCmd = ""
		case 'c':
			curCmd = val
		case 'n':
			host, port, ok := parseLsofAddress(val)
			if !ok || port <= 0 || seen[port] {
				continue
			}
			if !isLocalhostListenHost(host) {
				continue
			}
			seen[port] = true
			displayHost := "127.0.0.1"
			if host == "::1" || host == "[::1]" {
				displayHost = "localhost"
			}
			results = append(results, protocol.ListeningPort{
				Port:    port,
				Host:    displayHost,
				URL:     fmt.Sprintf("http://%s:%d", displayHost, port),
				PID:     curPID,
				Command: curCmd,
			})
		}
	}
	return results
}

func parseLsofAddress(addr string) (host string, port int, ok bool) {
	// Strip optional trailing " (LISTEN)".
	if idx := strings.Index(addr, " "); idx > 0 {
		addr = addr[:idx]
	}
	lastColon := strings.LastIndexByte(addr, ':')
	if lastColon < 0 || lastColon == len(addr)-1 {
		return "", 0, false
	}
	host = strings.Trim(addr[:lastColon], "[]")
	p, err := strconv.Atoi(addr[lastColon+1:])
	if err != nil || p <= 0 || p > 65535 {
		return "", 0, false
	}
	return host, p, true
}

func isLocalhostListenHost(host string) bool {
	switch host {
	case "", "*", "0.0.0.0", "::", "127.0.0.1", "::1", "localhost":
		return true
	default:
		return strings.HasPrefix(host, "127.")
	}
}

func (s *PortScanner) lookupCWDs(ctx context.Context, pids []string) map[int]string {
	out := make(map[int]string, len(pids))
	if len(pids) == 0 {
		return out
	}
	raw, err := exec.CommandContext(ctx, s.lsofBin, "-a", "-p", strings.Join(pids, ","), "-d", "cwd", "-F", "pn").Output()
	if err != nil && len(raw) == 0 {
		return out
	}
	var curPID int
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if len(line) < 2 {
			continue
		}
		switch line[0] {
		case 'p':
			curPID, _ = strconv.Atoi(line[1:])
		case 'n':
			if curPID > 0 && strings.HasPrefix(line[1:], "/") {
				out[curPID] = filepath.Clean(line[1:])
			}
		}
	}
	return out
}

func (s *PortScanner) lookupParentPIDs(ctx context.Context) map[int]int {
	out := make(map[int]int)
	raw, err := exec.CommandContext(ctx, s.psBin, "-eo", "pid=,ppid=").Output()
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		pid, err1 := strconv.Atoi(fields[0])
		ppid, err2 := strconv.Atoi(fields[1])
		if err1 == nil && err2 == nil {
			out[pid] = ppid
		}
	}
	return out
}

func isDescendantOfAny(pid int, targets map[int]bool, ppids map[int]int) bool {
	if len(targets) == 0 || pid <= 0 {
		return false
	}
	cur := pid
	for depth := 0; depth < 32 && cur > 1; depth++ {
		if targets[cur] {
			return true
		}
		parent, ok := ppids[cur]
		if !ok || parent == cur {
			break
		}
		cur = parent
	}
	return false
}
