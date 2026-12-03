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
			peers, selfDNS, warning, parseErr := ParseTailscaleStatusJSON(stdout.Bytes())
			if parseErr == nil {
				return protocol.HostDiscoverTailscaleResult{
					Peers:       peers,
					SelfDNSName: selfDNS,
					Warning:     warning,
				}, nil
			}
		}
		return protocol.HostDiscoverTailscaleResult{
			Peers:   []protocol.TailscalePeer{},
			Warning: "tailscale unavailable",
		}, nil
	}

	peers, selfDNS, warning, err := ParseTailscaleStatusJSON(stdout.Bytes())
	if err != nil {
		return protocol.HostDiscoverTailscaleResult{
			Peers: []protocol.TailscalePeer{},
		}, fmt.Errorf("parse tailscale status: %w", err)
	}

	totalOnline := len(peers)
	probeNova := opts.ProbeNova || opts.PairingOnly || opts.NovaOnly
	if probeNova && len(peers) > 0 {
		port := opts.Port
		if port <= 0 {
			port = DefaultRemoteNovadPort
		}
		probeTailscalePeers(ctx, peers, port, opts.HTTPClient)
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
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return []protocol.TailscalePeer{}, "", "tailscale returned empty status", nil
	}
	var payload tailscaleStatusPayload
	if err := json.Unmarshal(trimmed, &payload); err != nil {
		return nil, "", "", err
	}

	var selfDNS string
	var selfID string
	if payload.Self != nil {
		selfDNS = strings.TrimSuffix(strings.TrimSpace(payload.Self.DNSName), ".")
		selfID = strings.TrimSpace(payload.Self.ID)
	}

	state := strings.TrimSpace(payload.BackendState)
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
		return []protocol.TailscalePeer{}, selfDNS, warning, nil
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

	return peers, selfDNS, "", nil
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
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for i := range peers {
		addr := ""
		if len(peers[i].TailscaleIPs) > 0 {
			addr = peers[i].TailscaleIPs[0]
		} else if peers[i].DNSName != "" {
			addr = peers[i].DNSName
		}
		if addr == "" {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int, host string) {
			defer wg.Done()
			defer func() { <-sem }()
			probeCtx, cancel := context.WithTimeout(ctx, defaultTailscaleProbeTimeout)
			defer cancel()
			baseURL := fmt.Sprintf("http://%s:%d", formatHostForURL(host), port)
			health, _, err := probeHealthz(probeCtx, httpClient, baseURL, false)
			if err != nil || !health.Ready {
				return
			}
			peers[idx].NovaDetected = true
			peers[idx].NovaHostID = health.HostID
			peers[idx].HTTPURL = baseURL
			peers[idx].WSURL = fmt.Sprintf("ws://%s:%d/ws", formatHostForURL(host), port)
			peers[idx].Version = health.Version
			peers[idx].PairingMode = health.PairingMode
			peers[idx].PairingExpiresAt = health.PairingExpiresAt
		}(i, addr)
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
