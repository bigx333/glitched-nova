package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	quad100DNSAddr       = "100.100.100.100:53"
	quad100APIDataURL    = "http://100.100.100.100/api/data"
	tailscaleAPIBaseURL  = "https://api.tailscale.com"
	defaultDiscoverProbe = 1500 * time.Millisecond
)

// DefaultDiscoveryPorts are the standard novad ports probed during automatic
// discovery (28480 default desktop/prod port, 3773 from start.sh --remote).
var DefaultDiscoveryPorts = []int{28480, 3773}

// WellKnownTailscaleHostnames are MagicDNS machine/service names probed
// automatically when Tailscale is active on the device.
var WellKnownTailscaleHostnames = []string{"glitched-nova", "novad", "nova", "nova-hub"}

// TailscaleEnv summarizes Tailscale connectivity observed on the current device
// using Android-safe routing checks and optional Quad100 metadata.
type TailscaleEnv struct {
	Active      bool
	SelfIPv4    string
	DeviceName  string
	TailnetName string // MagicDNS suffix, e.g. "tail1f7c6.ts.net"
}

// DiscoveredHub describes a live novad hub found on Tailscale or the local network.
type DiscoveredHub struct {
	Name             string     `json:"name"`
	Address          string     `json:"address"`
	HostID           string     `json:"hostId"`
	Hostname         string     `json:"hostname,omitempty"`
	Platform         string     `json:"platform,omitempty"`
	Arch             string     `json:"arch,omitempty"`
	Version          string     `json:"version,omitempty"`
	Source           string     `json:"source"` // "tailscale-api" | "tailscale-dns" | "tailscale-hub" | "mdns" | "saved"
	TailscaleDNS     string     `json:"tailscaleDns,omitempty"`
	TailscaleIP      string     `json:"tailscaleIp,omitempty"`
	LatencyMs        int64      `json:"latencyMs,omitempty"`
	PairingMode      bool       `json:"pairingMode,omitempty"`
	PairingExpiresAt *time.Time `json:"pairingExpiresAt,omitempty"`
	SavedHubID       string     `json:"savedHubId,omitempty"`
}

// HubDiscoverOptions configures automatic novad hub discovery.
type HubDiscoverOptions struct {
	HTTPClient      *http.Client
	TailscaleAPIKey string
	SavedHubs       []HubProfile
	// ExtraCandidates lets callers inject already-discovered peers (e.g. from a
	// connected hub's host.discoverTailscale RPC) to be merged and deduplicated.
	ExtraCandidates []DiscoveredHub
	DisableMDNS     bool
	DisableQuad100  bool
	MDNSTimeout     time.Duration
	ProbeTimeout    time.Duration
	// Test overrides (defaults used when empty/nil).
	Quad100URL      string
	TailscaleAPIURL string
	MDNSQueryFn     func(ctx context.Context, timeout time.Duration) []MDNSAnnouncement
	RouteCheckFn    func() (net.IP, bool)
	LookupHostFn    func(ctx context.Context, host string) ([]string, error)
}

// HubDiscoverResult aggregates all hubs discovered across Tailscale and LAN.
type HubDiscoverResult struct {
	Hubs            []DiscoveredHub
	Tailscale       TailscaleEnv
	HasTailscaleKey bool
	Warning         string
}

type quad100Data struct {
	Status      string `json:"Status"`
	DeviceName  string `json:"DeviceName"`
	TailnetName string `json:"TailnetName"`
	IPv4        string `json:"IPv4"`
}

type tailscaleAPIDevicesResponse struct {
	Devices []tailscaleAPIDevice `json:"devices"`
}

type tailscaleAPIDevice struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Hostname      string   `json:"hostname"`
	Addresses     []string `json:"addresses"`
	OS            string   `json:"os"`
	Connected     *bool    `json:"connectedToControl"`
	LastSeen      string   `json:"lastSeen"`
	ClientVersion string   `json:"clientVersion"`
}

// DetectTailscaleEnv checks whether Tailscale is active on this device without
// relying on net.Interfaces() (which Android 11+ SELinux restricts via RTM_GETLINK).
func DetectTailscaleEnv(ctx context.Context, opts HubDiscoverOptions) TailscaleEnv {
	var env TailscaleEnv

	routeFn := opts.RouteCheckFn
	if routeFn == nil {
		routeFn = defaultTailscaleRouteIP
	}
	if ip, ok := routeFn(); ok && isTailscaleIP(ip) {
		env.Active = true
		env.SelfIPv4 = ip.String()
	}

	if !opts.DisableQuad100 {
		qURL := strings.TrimSpace(opts.Quad100URL)
		if qURL == "" {
			qURL = quad100APIDataURL
		}
		if q, ok := fetchQuad100Data(ctx, opts.HTTPClient, qURL); ok {
			qIP := net.ParseIP(strings.TrimSpace(q.IPv4))
			qTailnet := strings.TrimSuffix(strings.TrimSpace(q.TailnetName), ".")
			validTSIP := isTailscaleIP(qIP)
			validTailnet := strings.HasSuffix(strings.ToLower(qTailnet), ".ts.net") && !strings.ContainsAny(qTailnet, "/@:?# \t\r\n")
			if strings.EqualFold(q.Status, "Running") && (validTSIP || validTailnet) {
				env.Active = true
			}
			if validTSIP {
				env.SelfIPv4 = qIP.String()
			}
			env.DeviceName = strings.TrimSpace(q.DeviceName)
			if validTailnet {
				env.TailnetName = qTailnet
			}
		}
	}

	if env.TailnetName == "" {
		env.TailnetName = inferTailnetSuffix(opts.SavedHubs)
	}
	return env
}

// DiscoverHubs automatically discovers live novad hubs across Tailscale and the
// local Wi-Fi network (promoting LAN mDNS discoveries to their Tailscale URL
// when Tailscale is active), returning hubs deduplicated by hostId and sorted
// with pairing-ready Tailscale hubs first.
func DiscoverHubs(ctx context.Context, opts HubDiscoverOptions) HubDiscoverResult {
	if ctx == nil {
		ctx = context.Background()
	}
	probeTimeout := opts.ProbeTimeout
	if probeTimeout <= 0 {
		probeTimeout = defaultDiscoverProbe
	}
	mdnsTimeout := opts.MDNSTimeout
	if mdnsTimeout <= 0 {
		mdnsTimeout = 1200 * time.Millisecond
	}
	httpCli := opts.HTTPClient
	if httpCli == nil {
		httpCli = &http.Client{Timeout: probeTimeout + 500*time.Millisecond}
	}
	lookupFn := opts.LookupHostFn
	if lookupFn == nil {
		lookupFn = net.DefaultResolver.LookupHost
	}

	env := DetectTailscaleEnv(ctx, opts)
	tsAPIKey := strings.TrimSpace(opts.TailscaleAPIKey)
	res := HubDiscoverResult{
		Tailscale:       env,
		HasTailscaleKey: tsAPIKey != "",
	}

	var (
		mu       sync.Mutex
		found    []DiscoveredHub
		warnings []string
		wg       sync.WaitGroup
	)
	addFound := func(h DiscoveredHub) {
		if strings.TrimSpace(h.Address) == "" || strings.TrimSpace(h.HostID) == "" {
			return
		}
		mu.Lock()
		found = append(found, h)
		mu.Unlock()
	}
	addWarning := func(w string) {
		w = strings.TrimSpace(w)
		if w == "" {
			return
		}
		mu.Lock()
		warnings = append(warnings, w)
		mu.Unlock()
	}

	// Merge any caller-supplied candidates (e.g. from connected-hub RPC).
	for _, extra := range opts.ExtraCandidates {
		addFound(extra)
	}

	// 1. LAN mDNS (_glitched-nova._tcp.local.) -> prefers advertised Tailscale URL.
	if !opts.DisableMDNS {
		wg.Add(1)
		go func() {
			defer wg.Done()
			qFn := opts.MDNSQueryFn
			if qFn == nil {
				qFn = QueryMDNS
			}
			anns := qFn(ctx, mdnsTimeout)
			var inner sync.WaitGroup
			for _, ann := range anns {
				a := ann
				inner.Add(1)
				go func() {
					defer inner.Done()
					if hub, ok := verifyMDNSAnnouncement(ctx, httpCli, probeTimeout, env, a); ok {
						addFound(hub)
					}
				}()
			}
			inner.Wait()
		}()
	}

	// 2. Tailscale MagicDNS well-known names / Tailscale Services (works over 5G).
	if env.Active || env.TailnetName != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			names := buildMagicDNSCandidates(env.TailnetName)
			var inner sync.WaitGroup
			sem := make(chan struct{}, 6)
			for _, host := range names {
				h := host
				inner.Add(1)
				sem <- struct{}{}
				go func() {
					defer inner.Done()
					defer func() { <-sem }()
					dnsCtx, dnsCancel := context.WithTimeout(ctx, 600*time.Millisecond)
					ips, err := lookupFn(dnsCtx, h)
					dnsCancel()
					if err != nil || len(ips) == 0 {
						return
					}
					tsIP := firstTailscaleIPString(ips)
					if tsIP == "" {
						return
					}
					if hub, ok := probeHostEndpoints(ctx, httpCli, probeTimeout, h, tsIP, "", "tailscale-dns"); ok {
						addFound(hub)
					}
				}()
			}
			inner.Wait()
		}()
	}

	// 3. Optional Tailscale API full-tailnet scan (works over 5G for arbitrary hostnames).
	if tsAPIKey != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			apiBase := strings.TrimSpace(opts.TailscaleAPIURL)
			if apiBase == "" {
				apiBase = tailscaleAPIBaseURL
			}
			devices, err := fetchTailscaleAPIDevices(ctx, httpCli, apiBase, tsAPIKey)
			if err != nil {
				addWarning(err.Error())
				return
			}
			var inner sync.WaitGroup
			sem := make(chan struct{}, 12)
			for _, dev := range devices {
				d := dev
				if d.Connected != nil && !*d.Connected {
					continue
				}
				tsIP := firstTailscaleIPString(d.Addresses)
				dnsName := strings.TrimSuffix(strings.TrimSpace(d.Name), ".")
				if tsIP != "" && env.SelfIPv4 != "" && tsIP == env.SelfIPv4 {
					continue
				}
				if tsIP == "" && dnsName == "" {
					continue
				}
				inner.Add(1)
				sem <- struct{}{}
				go func() {
					defer inner.Done()
					defer func() { <-sem }()
					if hub, ok := probeHostEndpoints(ctx, httpCli, probeTimeout, dnsName, tsIP, d.Hostname, "tailscale-api"); ok {
						addFound(hub)
					}
				}()
			}
			inner.Wait()
		}()
	}

	// 4. Saved remote hubs: verify reachability and fresh pairing status.
	for _, prof := range opts.SavedHubs {
		p := prof
		if p.Kind != HubKindRemote || strings.TrimSpace(p.Address) == "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			pCtx, cancel := context.WithTimeout(ctx, probeTimeout)
			defer cancel()
			start := time.Now()
			health, err := ProbeHub(pCtx, httpCli, p.Address, p.HostID)
			if err != nil || !health.Ready {
				return
			}
			host := hostFromURL(p.Address)
			tsDNS, tsIP := classifyTailscaleHost(host)
			addFound(DiscoveredHub{
				Name:             firstNonEmpty(p.Name, health.Hostname, p.Hostname, host),
				Address:          p.Address,
				HostID:           health.HostID,
				Hostname:         firstNonEmpty(health.Hostname, p.Hostname, host),
				Platform:         firstNonEmpty(health.Platform, p.Platform),
				Arch:             firstNonEmpty(health.Arch, p.Arch),
				Version:          firstNonEmpty(health.Version, p.Version),
				Source:           "saved",
				TailscaleDNS:     tsDNS,
				TailscaleIP:      tsIP,
				LatencyMs:        max(int64(1), time.Since(start).Milliseconds()),
				PairingMode:      health.PairingMode,
				PairingExpiresAt: health.PairingExpiresAt,
				SavedHubID:       p.ID,
			})
		}()
	}

	wg.Wait()

	savedByHostID := make(map[string]HubProfile, len(opts.SavedHubs))
	savedByAddr := make(map[string]HubProfile, len(opts.SavedHubs))
	for _, p := range opts.SavedHubs {
		if p.Kind != HubKindRemote {
			continue
		}
		if p.HostID != "" {
			savedByHostID[p.HostID] = p
		}
		if norm, _, err := NormalizeHubAddress(p.Address); err == nil {
			savedByAddr[strings.ToLower(norm)] = p
		}
	}

	res.Hubs = mergeDiscoveredHubs(found, savedByHostID, savedByAddr)
	if len(warnings) > 0 {
		res.Warning = strings.Join(warnings, "; ")
	}
	return res
}

// ResolveHubAddress turns a user-entered hub address or bare Tailscale machine
// name (e.g. "praetor" or "praetor.tail1f7c6.ts.net") into a normalized HTTP
// base URL. Full URLs with a scheme or explicit host:port pass straight through
// to NormalizeHubAddress without extra network probes so intentional LAN
// connections continue to work. Bare names require resolving to a Tailscale IP.
func ResolveHubAddress(ctx context.Context, httpClient *http.Client, raw, tailnetSuffix string) (string, error) {
	return resolveHubAddress(ctx, httpClient, raw, tailnetSuffix, nil)
}

func resolveHubAddress(ctx context.Context, httpClient *http.Client, raw, tailnetSuffix string, lookupFn func(context.Context, string) ([]string, error)) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("client: hub address is required")
	}
	// Explicit scheme, explicit host:port, or path -> preserve caller's exact target.
	if strings.Contains(trimmed, "://") || hasExplicitPort(trimmed) || strings.Contains(trimmed, "/") {
		httpBase, _, err := NormalizeHubAddress(trimmed)
		return httpBase, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultDiscoverProbe + 500*time.Millisecond}
	}
	if lookupFn == nil {
		lookupFn = net.DefaultResolver.LookupHost
	}

	// Bare IP literal: only auto-probe if it is a Tailscale IP.
	if ip := net.ParseIP(trimmed); ip != nil {
		if !isTailscaleIP(ip) {
			return "", fmt.Errorf("client: non-Tailscale address %q requires an explicit URL (e.g. http://%s:28480)", trimmed, formatHostBracketed(trimmed))
		}
		if hub, ok := probeHostEndpoints(ctx, httpClient, defaultDiscoverProbe, "", ip.String(), trimmed, "tailscale-dns"); ok {
			return hub.Address, nil
		}
		return "", fmt.Errorf("client: no novad hub responded on Tailscale IP %s", ip.String())
	}

	// Prefer the qualified MagicDNS name before the bare hostname so a local
	// LAN DNS entry cannot hijack credentials intended for a Tailscale machine.
	var candidates []string
	suffix := strings.TrimPrefix(strings.TrimSuffix(strings.TrimSpace(tailnetSuffix), "."), ".")
	if suffix != "" && !strings.Contains(trimmed, ".") {
		candidates = append(candidates, trimmed+"."+suffix)
	}
	candidates = append(candidates, trimmed)

	for _, host := range candidates {
		dnsCtx, dnsCancel := context.WithTimeout(ctx, 800*time.Millisecond)
		ips, err := lookupFn(dnsCtx, host)
		dnsCancel()
		if err != nil || len(ips) == 0 {
			continue
		}
		tsIP := firstTailscaleIPString(ips)
		if tsIP == "" {
			// Refuse automatic bare-name probing against non-Tailscale IPs.
			continue
		}
		if hub, ok := probeHostEndpoints(ctx, httpClient, defaultDiscoverProbe, host, tsIP, trimmed, "tailscale-dns"); ok {
			return hub.Address, nil
		}
	}
	return "", fmt.Errorf("client: could not find %q on Tailscale (enter a full URL like http://host:port for LAN connections)", trimmed)
}

func verifyMDNSAnnouncement(ctx context.Context, httpCli *http.Client, timeout time.Duration, env TailscaleEnv, ann MDNSAnnouncement) (DiscoveredHub, bool) {
	var cands []string
	add := func(u string) {
		u = strings.TrimSpace(u)
		if u == "" {
			return
		}
		for _, ex := range cands {
			if ex == u {
				return
			}
		}
		cands = append(cands, u)
	}

	validTSDNS := validateAdvertisedTailscaleDNS(ann.TailscaleDNS)
	validTSIP := ""
	if ip := net.ParseIP(strings.TrimSpace(ann.TailscaleIP)); isTailscaleIP(ip) {
		validTSIP = ip.String()
	}

	// Validate advertised Tailscale destinations strictly so a spoofed mDNS
	// packet cannot redirect probes/credentials to an arbitrary host or path.
	if tsURL, ok := validateAdvertisedTailscaleURL(ann.TailscaleURL); ok {
		add(tsURL)
	}
	if validTSDNS != "" && ann.Port > 0 && ann.Port <= 65535 {
		add(fmt.Sprintf("http://%s:%d", validTSDNS, ann.Port))
	}
	if validTSIP != "" && ann.Port > 0 && ann.Port <= 65535 {
		add(fmt.Sprintf("http://%s:%d", formatHostBracketed(validTSIP), ann.Port))
	}
	if lanIP := net.ParseIP(strings.TrimSpace(ann.LANIP)); lanIP != nil && (lanIP.IsPrivate() || lanIP.IsLinkLocalUnicast()) && ann.Port > 0 && ann.Port <= 65535 {
		add(fmt.Sprintf("http://%s:%d", formatHostBracketed(lanIP.String()), ann.Port))
	}

	for _, candURL := range cands {
		pCtx, cancel := context.WithTimeout(ctx, timeout)
		start := time.Now()
		health, err := ProbeHub(pCtx, httpCli, candURL, "")
		cancel()
		if err != nil || !health.Ready {
			continue
		}
		if ann.HostID != "" && health.HostID != ann.HostID {
			continue
		}
		name := firstNonEmpty(health.Hostname, ann.Name, shortHostName(validTSDNS), ann.LANIP)
		return DiscoveredHub{
			Name:             name,
			Address:          candURL,
			HostID:           health.HostID,
			Hostname:         firstNonEmpty(health.Hostname, ann.Name),
			Platform:         health.Platform,
			Arch:             health.Arch,
			Version:          firstNonEmpty(health.Version, ann.Version),
			Source:           "mdns",
			TailscaleDNS:     validTSDNS,
			TailscaleIP:      validTSIP,
			LatencyMs:        max(int64(1), time.Since(start).Milliseconds()),
			PairingMode:      health.PairingMode,
			PairingExpiresAt: health.PairingExpiresAt,
		}, true
	}
	return DiscoveredHub{}, false
}

func validateAdvertisedTailscaleDNS(raw string) string {
	dns := strings.TrimSuffix(strings.TrimSpace(raw), ".")
	if dns == "" || strings.ContainsAny(dns, "/@:?#\\ \t\r\n") {
		return ""
	}
	if !strings.HasSuffix(strings.ToLower(dns), ".ts.net") {
		return ""
	}
	return dns
}

func validateAdvertisedTailscaleURL(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	if u.Path != "" && u.Path != "/" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	host := strings.TrimSuffix(strings.TrimSpace(u.Hostname()), ".")
	if host == "" {
		return "", false
	}
	tsDNS, tsIP := classifyTailscaleHost(host)
	if tsDNS == "" && tsIP == "" {
		return "", false
	}
	norm, _, err := NormalizeHubAddress(trimmed)
	if err != nil {
		return "", false
	}
	return norm, true
}

// probeHostEndpoints concurrently probes HTTPS (443 via Tailscale Serve,
// TLS-verified on .ts.net) and standard novad HTTP ports pinned strictly to
// the validated Tailscale IP so plaintext credentials can never be diverted by
// mixed DNS answers or DNS rebinding.
func probeHostEndpoints(ctx context.Context, httpCli *http.Client, timeout time.Duration, dnsName, tsIP, fallbackName, source string) (DiscoveredHub, bool) {
	type target struct {
		url      string
		priority int
	}
	var targets []target
	dnsName = strings.TrimSuffix(strings.TrimSpace(dnsName), ".")
	tsIP = strings.TrimSpace(tsIP)

	preferredHost := dnsName
	if preferredHost == "" {
		preferredHost = tsIP
	}
	if preferredHost == "" {
		return DiscoveredHub{}, false
	}

	if dnsName != "" && net.ParseIP(dnsName) == nil && strings.HasSuffix(strings.ToLower(dnsName), ".ts.net") {
		targets = append(targets, target{url: "https://" + dnsName, priority: 0})
	}
	if tsIP != "" {
		for i, port := range DefaultDiscoveryPorts {
			targets = append(targets, target{
				url:      fmt.Sprintf("http://%s:%d", formatHostBracketed(tsIP), port),
				priority: i + 1,
			})
		}
	}
	if len(targets) == 0 {
		return DiscoveredHub{}, false
	}

	type result struct {
		hub      DiscoveredHub
		priority int
	}
	var (
		mu   sync.Mutex
		best *result
		wg   sync.WaitGroup
	)
	for _, t := range targets {
		tgt := t
		wg.Add(1)
		go func() {
			defer wg.Done()
			pCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			start := time.Now()
			health, err := ProbeHub(pCtx, httpCli, tgt.url, "")
			if err != nil || !health.Ready {
				return
			}
			hub := DiscoveredHub{
				Name:             firstNonEmpty(health.Hostname, fallbackName, shortHostName(dnsName), preferredHost),
				Address:          tgt.url,
				HostID:           health.HostID,
				Hostname:         firstNonEmpty(health.Hostname, fallbackName, shortHostName(dnsName)),
				Platform:         health.Platform,
				Arch:             health.Arch,
				Version:          health.Version,
				Source:           source,
				TailscaleDNS:     dnsName,
				TailscaleIP:      tsIP,
				LatencyMs:        max(int64(1), time.Since(start).Milliseconds()),
				PairingMode:      health.PairingMode,
				PairingExpiresAt: health.PairingExpiresAt,
			}
			mu.Lock()
			if best == nil || tgt.priority < best.priority {
				best = &result{hub: hub, priority: tgt.priority}
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	if best == nil {
		return DiscoveredHub{}, false
	}
	return best.hub, true
}

func fetchQuad100Data(ctx context.Context, httpCli *http.Client, endpoint string) (quad100Data, bool) {
	qCtx, cancel := context.WithTimeout(ctx, 600*time.Millisecond)
	defer cancel()
	if httpCli == nil {
		httpCli = &http.Client{Timeout: 800 * time.Millisecond}
	}
	req, err := http.NewRequestWithContext(qCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return quad100Data{}, false
	}
	resp, err := httpCli.Do(req)
	if err != nil {
		return quad100Data{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return quad100Data{}, false
	}
	var out quad100Data
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256<<10)).Decode(&out); err != nil {
		return quad100Data{}, false
	}
	return out, true
}

func fetchTailscaleAPIDevices(ctx context.Context, httpCli *http.Client, apiBase, apiKey string) ([]tailscaleAPIDevice, error) {
	apiCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	endpoint := strings.TrimRight(apiBase, "/") + "/api/v2/tailnet/-/devices"
	req, err := http.NewRequestWithContext(apiCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(apiKey))
	req.Header.Set("Accept", "application/json")

	resp, err := httpCli.Do(req)
	if err != nil {
		return nil, fmt.Errorf("tailscale API unreachable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, errors.New("tailscale API key rejected (check token or scopes)")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("tailscale API returned HTTP %d", resp.StatusCode)
	}
	var payload tailscaleAPIDevicesResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&payload); err != nil {
		return nil, fmt.Errorf("decode tailscale devices: %w", err)
	}
	return payload.Devices, nil
}

func buildMagicDNSCandidates(tailnetSuffix string) []string {
	suffix := strings.TrimPrefix(strings.TrimSuffix(strings.TrimSpace(tailnetSuffix), "."), ".")
	seen := make(map[string]bool)
	var out []string
	add := func(h string) {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" || seen[h] {
			return
		}
		seen[h] = true
		out = append(out, h)
	}
	for _, base := range WellKnownTailscaleHostnames {
		if suffix != "" {
			add(base + "." + suffix)
		}
		add(base)
	}
	return out
}

func mergeDiscoveredHubs(in []DiscoveredHub, savedByHostID, savedByAddr map[string]HubProfile) []DiscoveredHub {
	byID := make(map[string]DiscoveredHub, len(in))
	for _, h := range in {
		if saved, ok := savedByHostID[h.HostID]; ok {
			h.SavedHubID = saved.ID
			if h.Name == "" {
				h.Name = saved.Name
			}
		} else if norm, _, err := NormalizeHubAddress(h.Address); err == nil {
			if saved, ok := savedByAddr[strings.ToLower(norm)]; ok {
				h.SavedHubID = saved.ID
			}
		}

		cur, exists := byID[h.HostID]
		if !exists {
			byID[h.HostID] = h
			continue
		}
		// Never let unauthenticated mDNS override a trusted source or spoof its
		// pairing state when deduplicating by HostID.
		ht, ct := hubSourceTrustRank(h.Source), hubSourceTrustRank(cur.Source)
		if ht < 2 && ct == 2 {
			byID[h.HostID] = h
			continue
		}
		if ht == 2 && ct < 2 {
			continue
		}
		// Merge metadata while choosing the higher-ranked address, breaking
		// equal-rank ties deterministically in favor of authenticated sources.
		rh, rc := hubAddressRank(h), hubAddressRank(cur)
		if rh < rc || (rh == rc && ht < ct) {
			best := h
			if best.TailscaleDNS == "" {
				best.TailscaleDNS = cur.TailscaleDNS
			}
			if best.TailscaleIP == "" {
				best.TailscaleIP = cur.TailscaleIP
			}
			if best.SavedHubID == "" {
				best.SavedHubID = cur.SavedHubID
			}
			best.PairingMode = best.PairingMode || cur.PairingMode
			if best.PairingExpiresAt == nil {
				best.PairingExpiresAt = cur.PairingExpiresAt
			}
			byID[h.HostID] = best
		} else {
			if cur.TailscaleDNS == "" {
				cur.TailscaleDNS = h.TailscaleDNS
			}
			if cur.TailscaleIP == "" {
				cur.TailscaleIP = h.TailscaleIP
			}
			if cur.SavedHubID == "" {
				cur.SavedHubID = h.SavedHubID
			}
			cur.PairingMode = cur.PairingMode || h.PairingMode
			if cur.PairingExpiresAt == nil {
				cur.PairingExpiresAt = h.PairingExpiresAt
			}
			byID[h.HostID] = cur
		}
	}

	out := make([]DiscoveredHub, 0, len(byID))
	for _, h := range byID {
		out = append(out, h)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].PairingMode != out[j].PairingMode {
			return out[i].PairingMode
		}
		ri, rj := hubAddressRank(out[i]), hubAddressRank(out[j])
		if ri != rj {
			return ri < rj
		}
		if out[i].LatencyMs != out[j].LatencyMs {
			return out[i].LatencyMs < out[j].LatencyMs
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

// hubSourceTrustRank orders discovery source trust (lower is more trusted):
// 0 = authenticated/saved sources, 1 = DNS-verified Tailscale, 2 = unauthenticated LAN mDNS.
func hubSourceTrustRank(src string) int {
	switch src {
	case "tailscale-api", "tailscale-hub", "saved":
		return 0
	case "tailscale-dns":
		return 1
	default:
		return 2
	}
}

// hubAddressRank orders preferred endpoints for the same hub:
// 0 = HTTPS Tailscale, 1 = HTTP Tailscale MagicDNS, 2 = HTTP Tailscale IP, 3 = HTTPS other, 4 = LAN/other.
func hubAddressRank(h DiscoveredHub) int {
	isHTTPS := strings.HasPrefix(strings.ToLower(h.Address), "https://")
	host := hostFromURL(h.Address)
	tsDNS, tsIP := classifyTailscaleHost(host)
	isTS := tsDNS != "" || tsIP != ""
	switch {
	case isHTTPS && isTS:
		return 0
	case isTS && tsDNS != "":
		return 1
	case isTS:
		return 2
	case isHTTPS:
		return 3
	default:
		return 4
	}
}

func defaultTailscaleRouteIP() (net.IP, bool) {
	conn, err := net.DialTimeout("udp4", quad100DNSAddr, 300*time.Millisecond)
	if err != nil {
		return nil, false
	}
	defer conn.Close()
	ua, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok || ua.IP == nil {
		return nil, false
	}
	if !isTailscaleIP(ua.IP) {
		return nil, false
	}
	return ua.IP, true
}

// isTailscaleIP reports whether ip is in Tailscale's 100.64.0.0/10 CGNAT range
// or fd7a:115c:a1e0::/48 ULA prefix.
func isTailscaleIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		return v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127
	}
	v6 := ip.To16()
	return len(v6) == 16 && v6[0] == 0xfd && v6[1] == 0x7a && v6[2] == 0x11 && v6[3] == 0x5c && v6[4] == 0xa1 && v6[5] == 0xe0
}

func firstTailscaleIPString(addrs []string) string {
	var v6Fallback string
	for _, raw := range addrs {
		ip := net.ParseIP(strings.TrimSpace(raw))
		if !isTailscaleIP(ip) {
			continue
		}
		if ip.To4() != nil {
			return ip.String()
		}
		if v6Fallback == "" {
			v6Fallback = ip.String()
		}
	}
	return v6Fallback
}

func inferTailnetSuffix(hubs []HubProfile) string {
	for _, h := range hubs {
		host := strings.ToLower(strings.TrimSuffix(hostFromURL(h.Address), "."))
		if strings.HasSuffix(host, ".ts.net") {
			if _, rest, ok := strings.Cut(host, "."); ok && strings.HasSuffix(rest, ".ts.net") {
				return rest
			}
		}
	}
	return ""
}

func classifyTailscaleHost(host string) (tsDNS, tsIP string) {
	host = strings.TrimSuffix(strings.TrimSpace(host), ".")
	if host == "" {
		return "", ""
	}
	if ip := net.ParseIP(host); ip != nil {
		if isTailscaleIP(ip) {
			return "", ip.String()
		}
		return "", ""
	}
	if strings.HasSuffix(strings.ToLower(host), ".ts.net") {
		return host, ""
	}
	return "", ""
}

func hostFromURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return u.Hostname()
}

func shortHostName(dns string) string {
	dns = strings.TrimSuffix(strings.TrimSpace(dns), ".")
	if head, _, ok := strings.Cut(dns, "."); ok && head != "" {
		return head
	}
	return dns
}

func formatHostBracketed(host string) string {
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		return "[" + host + "]"
	}
	return host
}

func hasExplicitPort(raw string) bool {
	if strings.HasPrefix(raw, "[") {
		_, port, err := net.SplitHostPort(raw)
		return err == nil && port != ""
	}
	// Bare IPv6 without brackets has multiple colons, not host:port.
	if strings.Count(raw, ":") != 1 {
		return false
	}
	_, port, err := net.SplitHostPort(raw)
	return err == nil && port != ""
}
