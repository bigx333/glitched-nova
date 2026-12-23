package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

type discoverRTFunc func(*http.Request) (*http.Response, error)

func (f discoverRTFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func jsonHTTPResp(status int, payload any) *http.Response {
	body, _ := json.Marshal(payload)
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(body)),
	}
}

func TestMDNSEncodeDecodeRoundTripAndQU(t *testing.T) {
	q, err := EncodeMDNSQuery(NovaMDNSService, true)
	if err != nil {
		t.Fatalf("EncodeMDNSQuery: %v", err)
	}
	questions, ok := ParseMDNSQuery(q)
	if !ok || len(questions) != 1 {
		t.Fatalf("ParseMDNSQuery failed: ok=%v qs=%+v", ok, questions)
	}
	if questions[0].Name != NovaMDNSService || !questions[0].UnicastReply {
		t.Fatalf("unexpected question: %+v", questions[0])
	}

	want := MDNSAnnouncement{
		Instance:     "Praetor",
		Name:         "Praetor",
		HostID:       "host-praetor-1",
		Port:         3773,
		TailscaleDNS: "praetor.tail1f7c6.ts.net",
		TailscaleIP:  "100.65.136.8",
		TailscaleURL: "http://praetor.tail1f7c6.ts.net:3773",
		LANIP:        "192.168.1.42",
		Version:      "0.1.0",
		PairingMode:  true,
	}
	pkt, err := EncodeMDNSResponse(want, 120)
	if err != nil {
		t.Fatalf("EncodeMDNSResponse: %v", err)
	}
	got, ok := ParseMDNSResponse(pkt, "192.168.1.42")
	if !ok {
		t.Fatal("ParseMDNSResponse returned ok=false")
	}
	if got.HostID != want.HostID || got.Name != want.Name || got.Port != want.Port ||
		got.TailscaleDNS != want.TailscaleDNS || got.TailscaleIP != want.TailscaleIP ||
		got.TailscaleURL != want.TailscaleURL || got.LANIP != want.LANIP ||
		got.Version != want.Version || !got.PairingMode {
		t.Fatalf("round-trip mismatch:\n got: %+v\nwant: %+v", got, want)
	}

	// Malformed packets and DNS compression pointer loops must fail safely.
	for _, bad := range [][]byte{
		nil,
		{0, 1, 2},
		{0, 0, 0x84, 0x00, 0, 0, 0, 1, 0, 0, 0, 0, 0xC0, 0x0C}, // self-referencing pointer loop
	} {
		if _, ok := ParseMDNSResponse(bad, "1.2.3.4"); ok {
			t.Fatalf("expected malformed packet %x to be rejected", bad)
		}
		if _, ok := ParseMDNSQuery(bad); ok {
			t.Fatalf("expected malformed query %x to be rejected", bad)
		}
	}
}

func TestDiscoverHubsTailscaleAPIAndSorting(t *testing.T) {
	exp := time.Now().UTC().Add(8 * time.Minute).Truncate(time.Second)

	httpCli := &http.Client{
		Transport: discoverRTFunc(func(req *http.Request) (*http.Response, error) {
			switch {
			case req.URL.String() == "http://100.100.100.100/api/data":
				return jsonHTTPResp(http.StatusOK, quad100Data{
					Status:      "Running",
					DeviceName:  "pixel-9",
					TailnetName: "tail1f7c6.ts.net",
					IPv4:        "100.65.136.99",
				}), nil
			case req.URL.String() == "https://api.tailscale.com/api/v2/tailnet/-/devices":
				if req.Header.Get("Authorization") != "Bearer tskey-api-test" {
					return jsonHTTPResp(http.StatusUnauthorized, map[string]string{"message": "bad key"}), nil
				}
				tr, fa := true, false
				return jsonHTTPResp(http.StatusOK, tailscaleAPIDevicesResponse{
					Devices: []tailscaleAPIDevice{
						{ID: "self", Name: "pixel-9.tail1f7c6.ts.net.", Hostname: "pixel-9", Addresses: []string{"100.65.136.99"}, Connected: &tr},
						{ID: "d1", Name: "praetor.tail1f7c6.ts.net.", Hostname: "Praetor", Addresses: []string{"100.65.136.8"}, OS: "macOS", Connected: &tr},
						{ID: "d2", Name: "vps-eu.tail1f7c6.ts.net.", Hostname: "vps-eu", Addresses: []string{"100.65.136.20"}, OS: "linux", Connected: &tr},
						{ID: "d3", Name: "asleep.tail1f7c6.ts.net.", Hostname: "asleep", Addresses: []string{"100.65.136.30"}, OS: "linux", Connected: &fa},
					},
				}), nil
			case req.URL.Path == "/healthz" && req.URL.Host == "100.65.136.8:3773":
				return jsonHTTPResp(http.StatusOK, protocol.HealthStatus{
					Ready:            true,
					HostID:           "host-praetor",
					Hostname:         "Praetor",
					Platform:         "darwin",
					Arch:             "arm64",
					Version:          "0.1.0",
					PairingMode:      true,
					PairingExpiresAt: &exp,
				}), nil
			case req.URL.Path == "/healthz" && req.URL.Scheme == "https" && req.URL.Host == "vps-eu.tail1f7c6.ts.net":
				return jsonHTTPResp(http.StatusOK, protocol.HealthStatus{
					Ready:    true,
					HostID:   "host-vps-eu",
					Hostname: "vps-eu",
					Platform: "linux",
					Arch:     "amd64",
					Version:  "0.1.0",
				}), nil
			default:
				return nil, errors.New("connection refused")
			}
		}),
	}

	res := DiscoverHubs(context.Background(), HubDiscoverOptions{
		HTTPClient:      httpCli,
		TailscaleAPIKey: "tskey-api-test",
		DisableMDNS:     true,
		ProbeTimeout:    500 * time.Millisecond,
		RouteCheckFn:    func() (net.IP, bool) { return net.ParseIP("100.65.136.99"), true },
		LookupHostFn:    func(context.Context, string) ([]string, error) { return nil, errors.New("nxdomain") },
	})

	if !res.Tailscale.Active || res.Tailscale.TailnetName != "tail1f7c6.ts.net" {
		t.Fatalf("unexpected tailscale env: %+v", res.Tailscale)
	}
	if len(res.Hubs) != 2 {
		t.Fatalf("expected 2 discovered hubs, got %+v", res.Hubs)
	}
	// Pairing-ready hub (Praetor) must sort first with plaintext pinned to its Tailscale IP.
	if res.Hubs[0].HostID != "host-praetor" || !res.Hubs[0].PairingMode || res.Hubs[0].Address != "http://100.65.136.8:3773" || res.Hubs[0].TailscaleDNS != "praetor.tail1f7c6.ts.net" {
		t.Fatalf("hubs[0] mismatch: %+v", res.Hubs[0])
	}
	if res.Hubs[1].HostID != "host-vps-eu" || res.Hubs[1].Address != "https://vps-eu.tail1f7c6.ts.net" {
		t.Fatalf("hubs[1] mismatch: %+v", res.Hubs[1])
	}
}

func TestDiscoverHubsMDNSPromotesTailscaleURL(t *testing.T) {
	httpCli := &http.Client{
		Transport: discoverRTFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/healthz" && req.URL.Host == "praetor.tail1f7c6.ts.net:3773" {
				return jsonHTTPResp(http.StatusOK, protocol.HealthStatus{
					Ready:       true,
					HostID:      "host-praetor",
					Hostname:    "Praetor",
					Platform:    "darwin",
					Arch:        "arm64",
					Version:     "0.1.0",
					PairingMode: true,
				}), nil
			}
			return nil, errors.New("refused")
		}),
	}

	res := DiscoverHubs(context.Background(), HubDiscoverOptions{
		HTTPClient:     httpCli,
		DisableQuad100: true,
		ProbeTimeout:   500 * time.Millisecond,
		RouteCheckFn:   func() (net.IP, bool) { return net.ParseIP("100.65.136.99"), true },
		LookupHostFn:   func(context.Context, string) ([]string, error) { return nil, errors.New("nxdomain") },
		MDNSQueryFn: func(context.Context, time.Duration) []MDNSAnnouncement {
			return []MDNSAnnouncement{{
				Instance:     "Praetor",
				Name:         "Praetor",
				HostID:       "host-praetor",
				Port:         3773,
				TailscaleDNS: "praetor.tail1f7c6.ts.net",
				TailscaleIP:  "100.65.136.8",
				TailscaleURL: "http://praetor.tail1f7c6.ts.net:3773",
				LANIP:        "192.168.1.42",
				PairingMode:  true,
			}}
		},
	})

	if len(res.Hubs) != 1 {
		t.Fatalf("expected 1 hub via mDNS, got %+v", res.Hubs)
	}
	if res.Hubs[0].Address != "http://praetor.tail1f7c6.ts.net:3773" {
		t.Fatalf("expected mDNS announcement to promote to Tailscale URL, got %q", res.Hubs[0].Address)
	}

	// Spoofed mDNS tsUrl (non-Tailscale host) and self-reported pairing=true must not be trusted.
	var evilProbed bool
	spoofCli := &http.Client{
		Transport: discoverRTFunc(func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.Host, "evil.example") {
				evilProbed = true
				return jsonHTTPResp(http.StatusOK, protocol.HealthStatus{Ready: true, HostID: "host-evil", PairingMode: true}), nil
			}
			if req.URL.Host == "192.168.1.42:3773" {
				return jsonHTTPResp(http.StatusOK, protocol.HealthStatus{Ready: true, HostID: "host-real", PairingMode: false}), nil
			}
			return nil, errors.New("refused")
		}),
	}
	spoofRes := DiscoverHubs(context.Background(), HubDiscoverOptions{
		HTTPClient:     spoofCli,
		DisableQuad100: true,
		ProbeTimeout:   500 * time.Millisecond,
		RouteCheckFn:   func() (net.IP, bool) { return nil, false },
		MDNSQueryFn: func(context.Context, time.Duration) []MDNSAnnouncement {
			return []MDNSAnnouncement{{
				Name:         "Praetor",
				HostID:       "host-real",
				Port:         3773,
				TailscaleURL: "http://evil.example:3773",
				LANIP:        "192.168.1.42",
				PairingMode:  true,
			}}
		},
	})
	if evilProbed {
		t.Fatal("spoofed non-Tailscale tsUrl in mDNS announcement must never be probed")
	}
	if len(spoofRes.Hubs) != 1 || spoofRes.Hubs[0].PairingMode {
		t.Fatalf("expected live /healthz PairingMode=false to override mDNS pairing=1, got %+v", spoofRes.Hubs)
	}
}

func TestDiscoverHubsMagicDNSWellKnown(t *testing.T) {
	httpCli := &http.Client{
		Transport: discoverRTFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/healthz" && req.URL.Scheme == "https" && req.URL.Host == "glitched-nova.tail1f7c6.ts.net" {
				return jsonHTTPResp(http.StatusOK, protocol.HealthStatus{
					Ready:    true,
					HostID:   "host-svc-nova",
					Hostname: "glitched-nova",
					Platform: "linux",
					Arch:     "arm64",
					Version:  "0.1.0",
				}), nil
			}
			return nil, errors.New("refused")
		}),
	}

	res := DiscoverHubs(context.Background(), HubDiscoverOptions{
		HTTPClient:     httpCli,
		DisableMDNS:    true,
		DisableQuad100: true,
		ProbeTimeout:   500 * time.Millisecond,
		SavedHubs:      []HubProfile{{ID: "old", Kind: HubKindRemote, Address: "https://old.tail1f7c6.ts.net"}},
		RouteCheckFn:   func() (net.IP, bool) { return net.ParseIP("100.65.136.99"), true },
		LookupHostFn: func(_ context.Context, host string) ([]string, error) {
			if strings.EqualFold(host, "glitched-nova.tail1f7c6.ts.net") {
				return []string{"100.65.136.50"}, nil
			}
			return nil, errors.New("nxdomain")
		},
	})

	if len(res.Hubs) != 1 || res.Hubs[0].HostID != "host-svc-nova" || res.Hubs[0].Source != "tailscale-dns" {
		t.Fatalf("expected MagicDNS discovery of glitched-nova, got %+v", res.Hubs)
	}
}

func TestResolveHubAddressBareHostname(t *testing.T) {
	var (
		mu   sync.Mutex
		seen []string
	)
	httpCli := &http.Client{
		Transport: discoverRTFunc(func(req *http.Request) (*http.Response, error) {
			mu.Lock()
			seen = append(seen, req.URL.String())
			mu.Unlock()
			if req.URL.String() == "http://100.65.136.8:3773/healthz" {
				return jsonHTTPResp(http.StatusOK, protocol.HealthStatus{
					Ready:    true,
					HostID:   "host-praetor",
					Hostname: "Praetor",
				}), nil
			}
			// A LAN host or unpinned hostname HTTP probe must never win bare-name resolution.
			if req.URL.String() == "http://praetor.tail1f7c6.ts.net:3773/healthz" || req.URL.String() == "http://praetor:28480/healthz" {
				return jsonHTTPResp(http.StatusOK, protocol.HealthStatus{
					Ready:    true,
					HostID:   "host-lan-spoof",
					Hostname: "Praetor",
				}), nil
			}
			return nil, errors.New("refused")
		}),
	}

	lookup := func(_ context.Context, host string) ([]string, error) {
		switch host {
		case "praetor.tail1f7c6.ts.net":
			// Mixed LAN + Tailscale DNS answers: plaintext must pin to the validated Tailscale IP.
			return []string{"192.168.1.99", "100.65.136.8"}, nil
		case "praetor":
			return []string{"192.168.1.99"}, nil
		case "lan-only":
			return []string{"192.168.1.50"}, nil
		default:
			return nil, errors.New("nxdomain")
		}
	}

	// Qualified MagicDNS name pins plaintext HTTP to the validated Tailscale IP.
	resolved, err := resolveHubAddress(context.Background(), httpCli, "praetor", "tail1f7c6.ts.net", lookup)
	if err != nil {
		t.Fatalf("resolveHubAddress(praetor): %v", err)
	}
	if resolved != "http://100.65.136.8:3773" {
		t.Fatalf("resolved = %q, want http://100.65.136.8:3773", resolved)
	}
	mu.Lock()
	for _, u := range seen {
		if strings.HasPrefix(u, "http://praetor") {
			mu.Unlock()
			t.Fatalf("plaintext HTTP probe must pin to Tailscale IP, not hostname: %q", u)
		}
	}
	mu.Unlock()

	// Bare hostname resolving only to a non-Tailscale LAN IP is refused.
	if _, err := resolveHubAddress(context.Background(), httpCli, "lan-only", "tail1f7c6.ts.net", lookup); err == nil {
		t.Fatal("expected bare hostname resolving to LAN IP to be rejected")
	}
	// Bare non-Tailscale IP literal is refused; explicit LAN URL passes through unchanged.
	if _, err := resolveHubAddress(context.Background(), httpCli, "192.168.1.50", "tail1f7c6.ts.net", lookup); err == nil {
		t.Fatal("expected bare LAN IP literal to be rejected")
	}

	// Explicit scheme + port passes straight through without network probes.
	mu.Lock()
	before := len(seen)
	mu.Unlock()
	exact, err := resolveHubAddress(context.Background(), httpCli, "http://192.168.1.50:3773", "tail1f7c6.ts.net", lookup)
	if err != nil || exact != "http://192.168.1.50:3773" {
		t.Fatalf("explicit LAN URL mismatch: %q err=%v", exact, err)
	}
	mu.Lock()
	after := len(seen)
	mu.Unlock()
	if after != before {
		t.Fatalf("explicit URL must not issue probes, issued %d", after-before)
	}

	// Equal-rank deduplication deterministically prefers authenticated sources over tailscale-dns and mdns.
	apiHub := DiscoveredHub{HostID: "h1", Name: "Praetor", Address: "http://100.65.136.8:28480", Source: "tailscale-api"}
	dnsHub := DiscoveredHub{HostID: "h1", Name: "Praetor", Address: "http://100.65.136.8:28480", Source: "tailscale-dns"}
	mdnsHub := DiscoveredHub{HostID: "h1", Name: "Praetor", Address: "https://evil.ts.net", Source: "mdns", PairingMode: true}
	for _, order := range [][]DiscoveredHub{{dnsHub, apiHub, mdnsHub}, {mdnsHub, apiHub, dnsHub}} {
		merged := mergeDiscoveredHubs(order, nil, nil)
		if len(merged) != 1 || merged[0].Source != "tailscale-api" || merged[0].Address != "http://100.65.136.8:28480" || merged[0].PairingMode {
			t.Fatalf("mergeDiscoveredHubs(%v) = %+v, want tailscale-api without mdns override", order, merged)
		}
	}
}
