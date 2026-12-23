package hosts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/protocol"
)

const (
	// DefaultTailscaleTimeout bounds `tailscale status --json` execution.
	DefaultTailscaleTimeout = 5 * time.Second
	// defaultTailscaleProbeTimeout bounds each peer's /healthz probe when ProbeNova is true.
	defaultTailscaleProbeTimeout = 1500 * time.Millisecond
	// tailscaleNotInstalledWarning is returned when no Tailscale CLI binary can be located.
	tailscaleNotInstalledWarning = "Tailscale not installed (checked PATH and Tailscale.app)"
)

var (
	tailscaleLookPath   = exec.LookPath
	tailscaleGOOS       = runtime.GOOS
	tailscaleUserHome   = os.UserHomeDir
	tailscaleCandidates = defaultTailscaleCandidates
)

// TailscaleDiscoverOptions configures Tailscale peer discovery and optional novad probing.
type TailscaleDiscoverOptions struct {
	// Binary overrides the `tailscale` CLI executable (defaults to PATH and platform fallbacks).
	Binary string
	// Timeout overrides DefaultTailscaleTimeout (5s).
	Timeout time.Duration
	// ProbeNova probes each online peer's /healthz endpoint on Port.
	ProbeNova bool
	// PairingOnly returns only Tailscale peers running novad with PairingMode == true (implies ProbeNova).
	PairingOnly bool
	// NovaOnly returns only Tailscale peers where NovaDetected == true (implies ProbeNova).
	NovaOnly bool
	// Port is the novad HTTP port to probe when ProbeNova is true (defaults to 28480).
	Port int
	// HTTPClient is used for /healthz probes when ProbeNova is true.
	HTTPClient *http.Client
}

type tailscaleStatusPayload struct {
	BackendState string                         `json:"BackendState"`
	Self         *tailscalePeerPayload          `json:"Self"`
	Peer         map[string]tailscalePeerPayload `json:"Peer"`
}

type tailscalePeerPayload struct {
	ID           string   `json:"ID"`
	HostName     string   `json:"HostName"`
	DNSName      string   `json:"DNSName"`
	TailscaleIPs []string `json:"TailscaleIPs"`
	OS           string   `json:"OS"`
	Online       bool     `json:"Online"`
}

// DiscoverTailscale executes `tailscale status --json` with a 5-second timeout and
// returns online Tailscale peers (DNSName, TailscaleIPs, OS, HostName).
// When the tailscale CLI is absent, stopped, or logged out, it returns an empty
// slice and nil error so callers degrade gracefully without failing.
func DiscoverTailscale(ctx context.Context) ([]protocol.TailscalePeer, error) {
	res, err := DiscoverTailscaleDetailed(ctx, TailscaleDiscoverOptions{})
	if err != nil {
		return nil, err
	}
	if res.Peers == nil {
		return []protocol.TailscalePeer{}, nil
	}
	return res.Peers, nil
}

// resolveTailscaleBinary locates the Tailscale CLI binary.
// Resolution order:
//  1. explicit non-empty override
//  2. `tailscale` on PATH
//  3. platform-specific fallback executable paths (e.g. Tailscale.app on macOS)
func resolveTailscaleBinary(explicit string) (string, bool) {
	if bin := strings.TrimSpace(explicit); bin != "" {
		return bin, true
	}
	if tailscaleLookPath != nil {
		if path, err := tailscaleLookPath("tailscale"); err == nil && strings.TrimSpace(path) != "" {
			return path, true
		}
	}
	var home string
	if tailscaleUserHome != nil {
		if h, err := tailscaleUserHome(); err == nil {
			home = strings.TrimSpace(h)
		}
	}
	if tailscaleCandidates != nil {
		for _, candidate := range tailscaleCandidates(tailscaleGOOS, home) {
			if isExecutableFile(candidate) {
				return candidate, true
			}
		}
	}
	return "", false
}

func defaultTailscaleCandidates(goos, home string) []string {
	switch goos {
	case "darwin":
		candidates := []string{
			"/Applications/Tailscale.app/Contents/MacOS/Tailscale",
		}
		if strings.TrimSpace(home) != "" {
			candidates = append(candidates, filepath.Join(home, "Applications", "Tailscale.app", "Contents", "MacOS", "Tailscale"))
		}
		candidates = append(candidates,
			"/opt/homebrew/bin/tailscale",
			"/usr/local/bin/tailscale",
		)
		return candidates
	case "linux":
		return []string{
			"/usr/bin/tailscale",
			"/usr/local/bin/tailscale",
		}
	default:
		return nil
	}
}

func isExecutableFile(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	return info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}

// DiscoverTailscaleDetailed runs `tailscale status --json`, classifies common
// non-fatal states (absent CLI, logged out, daemon stopped) into Result.Warning
// without leaking raw stderr, and optionally probes online peers for running novad.
func DiscoverTailscaleDetailed(ctx context.Context, opts TailscaleDiscoverOptions) (protocol.HostDiscoverTailscaleResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	bin, ok := resolveTailscaleBinary(opts.Binary)
	if !ok {
		return protocol.HostDiscoverTailscaleResult{
			Peers:   []protocol.TailscalePeer{},
			Warning: tailscaleNotInstalledWarning,
		}, nil
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTailscaleTimeout
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, bin, "status", "--json")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return protocol.HostDiscoverTailscaleResult{
				Peers:   []protocol.TailscalePeer{},
				Warning: tailscaleNotInstalledWarning,
			}, nil
		}
		// Classify stderr safely without leaking raw stderr (which may contain auth URLs/keys).
		if warning, nonFatal := classifyTailscaleStderr(stderr.String()); nonFatal {
			return protocol.HostDiscoverTailscaleResult{
				Peers:   []protocol.TailscalePeer{},
				Warning: warning,
			}, nil
		}
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return protocol.HostDiscoverTailscaleResult{
				Peers:   []protocol.TailscalePeer{},
				Warning: "tailscale status timed out",
			}, nil
		}
		// Some versions still emit valid JSON with BackendState != Running on non-zero exit.
		if bytes.HasPrefix(bytes.TrimSpace(stdout.Bytes()), []byte("{")) {
			peers, selfDNS, selfIPs, warning, parseErr := parseTailscaleStatusJSON(stdout.Bytes())
			if parseErr == nil {
				return protocol.HostDiscoverTailscaleResult{
					Peers:       peers,
					SelfDNSName: selfDNS,
					SelfIPs:     selfIPs,
					Warning:     warning,
				}, nil
			}
		}
		return protocol.HostDiscoverTailscaleResult{
			Peers:   []protocol.TailscalePeer{},
			Warning: "tailscale unavailable",
		}, nil
	}

	peers, selfDNS, selfIPs, warning, err := parseTailscaleStatusJSON(stdout.Bytes())
	if err != nil {
		return protocol.HostDiscoverTailscaleResult{
			Peers: []protocol.TailscalePeer{},
		}, fmt.Errorf("parse tailscale status: %w", err)
	}

	totalOnline := len(peers)
	probeNova := opts.ProbeNova || opts.PairingOnly || opts.NovaOnly
	if probeNova && len(peers) > 0 {
		probeTailscalePeers(ctx, peers, opts.Port, opts.HTTPClient)
	}

	novaCount := 0
	pairingCount := 0
	for _, p := range peers {
		if p.NovaDetected {
			novaCount++
			if p.PairingMode {
				pairingCount++
			}
		}
	}

	sortTailscalePeers(peers)

	if opts.PairingOnly {
		filtered := make([]protocol.TailscalePeer, 0, pairingCount)
		for _, p := range peers {
			if p.NovaDetected && p.PairingMode {
				filtered = append(filtered, p)
			}
		}
		peers = filtered
	} else if opts.NovaOnly {
		filtered := make([]protocol.TailscalePeer, 0, novaCount)
		for _, p := range peers {
			if p.NovaDetected {
				filtered = append(filtered, p)
			}
		}
		peers = filtered
	}

	return protocol.HostDiscoverTailscaleResult{
		Peers:             peers,
		SelfDNSName:       selfDNS,
		SelfIPs:           selfIPs,
		Warning:           warning,
		TotalOnlinePeers:  totalOnline,
		NovaPeersCount:    novaCount,
		PairingPeersCount: pairingCount,
	}, nil
}

// ParseTailscaleStatusJSON parses the JSON output of `tailscale status --json`,
// returning online peers sorted deterministically, the local machine's DNSName,
// and an optional non-fatal warning when Tailscale is logged out or stopped.
func ParseTailscaleStatusJSON(data []byte) ([]protocol.TailscalePeer, string, string, error) {
	peers, selfDNS, _, warning, err := parseTailscaleStatusJSON(data)
	return peers, selfDNS, warning, err
}

func parseTailscaleStatusJSON(data []byte) ([]protocol.TailscalePeer, string, []string, string, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return []protocol.TailscalePeer{}, "", nil, "tailscale returned empty status", nil
	}
	var payload tailscaleStatusPayload
	if err := json.Unmarshal(trimmed, &payload); err != nil {
		return nil, "", nil, "", err
	}

	state := strings.TrimSpace(payload.BackendState)
	var selfDNS string
	var selfID string
	var selfIPs []string
	if payload.Self != nil {
		selfDNS = strings.TrimSuffix(strings.TrimSpace(payload.Self.DNSName), ".")
		selfID = strings.TrimSpace(payload.Self.ID)
		if strings.EqualFold(state, "Running") {
			for _, ip := range payload.Self.TailscaleIPs {
				if s := strings.TrimSpace(ip); s != "" {
					selfIPs = append(selfIPs, s)
				}
			}
		}
	}

	if state != "" && !strings.EqualFold(state, "Running") {
		warning := "tailscale state: " + state
		switch strings.ToLower(state) {
		case "needslogin", "needsmachineauth":
			warning = "tailscale is not logged in"
		case "stopped":
			warning = "tailscale is stopped"
		case "nostate":
			warning = "tailscale daemon is not initialized"
		}
		return []protocol.TailscalePeer{}, selfDNS, nil, warning, nil
	}

	peers := make([]protocol.TailscalePeer, 0, len(payload.Peer))
	for key, p := range payload.Peer {
		if !p.Online {
			continue
		}
		id := strings.TrimSpace(p.ID)
		if id == "" {
			id = strings.TrimSpace(key)
		}
		if selfID != "" && id == selfID {
			continue
		}
		ips := make([]string, 0, len(p.TailscaleIPs))
		for _, ip := range p.TailscaleIPs {
			if s := strings.TrimSpace(ip); s != "" {
				ips = append(ips, s)
			}
		}
		dnsName := strings.TrimSuffix(strings.TrimSpace(p.DNSName), ".")
		hostName := strings.TrimSpace(p.HostName)
		if hostName == "" && dnsName != "" {
			hostName, _, _ = strings.Cut(dnsName, ".")
		}
		peers = append(peers, protocol.TailscalePeer{
			ID:           id,
			HostName:     hostName,
			DNSName:      dnsName,
			TailscaleIPs: ips,
			OS:           strings.TrimSpace(p.OS),
			Online:       true,
		})
	}

	sort.Slice(peers, func(i, j int) bool {
		if peers[i].HostName != peers[j].HostName {
			return strings.ToLower(peers[i].HostName) < strings.ToLower(peers[j].HostName)
		}
		if peers[i].DNSName != peers[j].DNSName {
			return strings.ToLower(peers[i].DNSName) < strings.ToLower(peers[j].DNSName)
		}
		return peers[i].ID < peers[j].ID
	})

	return peers, selfDNS, selfIPs, "", nil
}

func classifyTailscaleStderr(stderr string) (string, bool) {
	lower := strings.ToLower(stderr)
	switch {
	case strings.Contains(lower, "logged out") || strings.Contains(lower, "needs login") || strings.Contains(lower, "not logged in"):
		return "tailscale is not logged in", true
	case strings.Contains(lower, "failed to connect to local tailscaled") ||
		strings.Contains(lower, "is tailscaled running") ||
		strings.Contains(lower, "tailscale is stopped"):
		return "tailscale daemon is not running", true
	case strings.Contains(lower, "permission denied") || strings.Contains(lower, "access denied"):
		return "tailscale permission denied", true
	default:
		return "", false
	}
}

func probeTailscalePeers(ctx context.Context, peers []protocol.TailscalePeer, port int, httpClient *http.Client) {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultTailscaleProbeTimeout}
	}
	// Bound the total probing pass so one filtered peer cannot exhaust the
	// caller's RPC deadline and discard healthy discoveries.
	scanBudget := 2200 * time.Millisecond
	if dl, ok := ctx.Deadline(); ok {
		if rem := time.Until(dl) - 300*time.Millisecond; rem > 0 && rem < scanBudget {
			scanBudget = rem
		}
	}
	scanCtx, scanCancel := context.WithTimeout(ctx, scanBudget)
	defer scanCancel()

	type probeTarget struct {
		httpURL  string
		wsURL    string
		priority int
	}
	targetsForPeer := func(p protocol.TailscalePeer) []probeTarget {
		addr := ""
		if len(p.TailscaleIPs) > 0 {
			addr = p.TailscaleIPs[0]
		} else if p.DNSName != "" {
			addr = p.DNSName
		}
		if addr == "" {
			return nil
		}
		host := formatHostForURL(addr)
		if port > 0 {
			return []probeTarget{{
				httpURL:  fmt.Sprintf("http://%s:%d", host, port),
				wsURL:    fmt.Sprintf("ws://%s:%d/ws", host, port),
				priority: 0,
			}}
		}
		targets := []probeTarget{
			{httpURL: fmt.Sprintf("http://%s:%d", host, DefaultRemoteNovadPort), wsURL: fmt.Sprintf("ws://%s:%d/ws", host, DefaultRemoteNovadPort), priority: 0},
			{httpURL: fmt.Sprintf("http://%s:%d", host, 3773), wsURL: fmt.Sprintf("ws://%s:%d/ws", host, 3773), priority: 1},
		}
		if dns := strings.TrimSuffix(strings.TrimSpace(p.DNSName), "."); dns != "" {
			targets = append(targets, probeTarget{
				httpURL:  "https://" + dns,
				wsURL:    "wss://" + dns + "/ws",
				priority: 2,
			})
		}
		return targets
	}

	var wg sync.WaitGroup
	sem := make(chan struct{}, 16)
	for i := range peers {
		targets := targetsForPeer(peers[i])
		if len(targets) == 0 {
			continue
		}
		wg.Add(1)
		go func(idx int, cands []probeTarget) {
			defer wg.Done()
			type hit struct {
				target probeTarget
				health protocol.HealthStatus
			}
			var (
				hitMu sync.Mutex
				best  *hit
				inner sync.WaitGroup
			)
			for _, cand := range cands {
				c := cand
				inner.Add(1)
				go func() {
					defer inner.Done()
					select {
					case sem <- struct{}{}:
						defer func() { <-sem }()
					case <-scanCtx.Done():
						return
					}
					probeCtx, cancel := context.WithTimeout(scanCtx, defaultTailscaleProbeTimeout)
					health, _, err := probeHealthz(probeCtx, httpClient, c.httpURL, false)
					cancel()
					if err != nil || !health.Ready {
						return
					}
					hitMu.Lock()
					if best == nil || c.priority < best.target.priority {
						best = &hit{target: c, health: health}
					}
					hitMu.Unlock()
				}()
			}
			inner.Wait()
			if best == nil {
				return
			}
			peers[idx].NovaDetected = true
			peers[idx].NovaHostID = best.health.HostID
			peers[idx].HTTPURL = best.target.httpURL
			peers[idx].WSURL = best.target.wsURL
			peers[idx].Version = best.health.Version
			peers[idx].PairingMode = best.health.PairingMode
			peers[idx].PairingExpiresAt = best.health.PairingExpiresAt
		}(i, targets)
	}
	wg.Wait()
}

func sortTailscalePeers(peers []protocol.TailscalePeer) {
	tier := func(p protocol.TailscalePeer) int {
		if p.NovaDetected && p.PairingMode {
			return 0
		}
		if p.NovaDetected {
			return 1
		}
		return 2
	}
	sort.Slice(peers, func(i, j int) bool {
		ti, tj := tier(peers[i]), tier(peers[j])
		if ti != tj {
			return ti < tj
		}
		hi, hj := strings.ToLower(peers[i].HostName), strings.ToLower(peers[j].HostName)
		if hi != hj {
			return hi < hj
		}
		di, dj := strings.ToLower(peers[i].DNSName), strings.ToLower(peers[j].DNSName)
		if di != dj {
			return di < dj
		}
		return peers[i].ID < peers[j].ID
	})
}

func formatHostForURL(host string) string {
	// Wrap bare IPv6 literals in brackets.
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		return "[" + host + "]"
	}
	return host
}
