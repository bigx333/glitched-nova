package hosts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func stubTailscaleHooks(
	t *testing.T,
	goos string,
	lookPath func(string) (string, error),
	userHome func() (string, error),
	candidates func(string, string) []string,
) {
	t.Helper()
	origLookPath := tailscaleLookPath
	origGOOS := tailscaleGOOS
	origUserHome := tailscaleUserHome
	origCandidates := tailscaleCandidates
	t.Cleanup(func() {
		tailscaleLookPath = origLookPath
		tailscaleGOOS = origGOOS
		tailscaleUserHome = origUserHome
		tailscaleCandidates = origCandidates
	})
	if goos != "" {
		tailscaleGOOS = goos
	}
	tailscaleLookPath = lookPath
	tailscaleUserHome = userHome
	tailscaleCandidates = candidates
}

func TestDefaultTailscaleCandidatesOrder(t *testing.T) {
	gotDarwin := defaultTailscaleCandidates("darwin", "/Users/alice")
	wantDarwin := []string{
		"/Applications/Tailscale.app/Contents/MacOS/Tailscale",
		filepath.Join("/Users/alice", "Applications", "Tailscale.app", "Contents", "MacOS", "Tailscale"),
		"/opt/homebrew/bin/tailscale",
		"/usr/local/bin/tailscale",
	}
	if !reflect.DeepEqual(gotDarwin, wantDarwin) {
		t.Fatalf("darwin candidates mismatch:\ngot:  %#v\nwant: %#v", gotDarwin, wantDarwin)
	}

	gotDarwinNoHome := defaultTailscaleCandidates("darwin", "")
	wantDarwinNoHome := []string{
		"/Applications/Tailscale.app/Contents/MacOS/Tailscale",
		"/opt/homebrew/bin/tailscale",
		"/usr/local/bin/tailscale",
	}
	if !reflect.DeepEqual(gotDarwinNoHome, wantDarwinNoHome) {
		t.Fatalf("darwin (no home) candidates mismatch:\ngot:  %#v\nwant: %#v", gotDarwinNoHome, wantDarwinNoHome)
	}

	gotLinux := defaultTailscaleCandidates("linux", "/home/alice")
	wantLinux := []string{
		"/usr/bin/tailscale",
		"/usr/local/bin/tailscale",
	}
	if !reflect.DeepEqual(gotLinux, wantLinux) {
		t.Fatalf("linux candidates mismatch:\ngot:  %#v\nwant: %#v", gotLinux, wantLinux)
	}
}

func TestResolveTailscaleBinaryExplicitOverride(t *testing.T) {
	lookPathCalled := false
	stubTailscaleHooks(
		t,
		"darwin",
		func(string) (string, error) {
			lookPathCalled = true
			return "/usr/bin/tailscale", nil
		},
		func() (string, error) { return "", nil },
		func(string, string) []string { return nil },
	)

	bin, ok := resolveTailscaleBinary(" /custom/tailscale ")
	if !ok || bin != "/custom/tailscale" {
		t.Fatalf("expected explicit binary, got (%q, %v)", bin, ok)
	}
	if lookPathCalled {
		t.Fatalf("expected explicit binary to bypass LookPath")
	}
}

func TestResolveTailscaleBinaryFromPATH(t *testing.T) {
	candidatesCalled := false
	stubTailscaleHooks(
		t,
		"darwin",
		func(name string) (string, error) {
			if name != "tailscale" {
				t.Fatalf("unexpected LookPath binary %q", name)
			}
			return "/opt/homebrew/bin/tailscale", nil
		},
		func() (string, error) { return "/Users/alice", nil },
		func(string, string) []string {
			candidatesCalled = true
			return nil
		},
	)

	bin, ok := resolveTailscaleBinary("")
	if !ok || bin != "/opt/homebrew/bin/tailscale" {
		t.Fatalf("expected PATH binary, got (%q, %v)", bin, ok)
	}
	if candidatesCalled {
		t.Fatalf("expected PATH resolution to short-circuit fallback candidates")
	}
}

func TestResolveTailscaleBinaryFallbackMacOSAppBundle(t *testing.T) {
	tmp := t.TempDir()

	// Create a non-executable decoy first to ensure mode bits are verified.
	nonExec := filepath.Join(tmp, "non-exec-tailscale")
	if err := os.WriteFile(nonExec, []byte("#!/bin/sh\nexit 0\n"), 0o644); err != nil {
		t.Fatalf("write non-exec file: %v", err)
	}
	// Create a directory decoy to ensure directories are skipped.
	dirDecoy := filepath.Join(tmp, "dir-tailscale")
	if err := os.MkdirAll(dirDecoy, 0o755); err != nil {
		t.Fatalf("mkdir decoy: %v", err)
	}
	// Create a mock macOS Tailscale.app bundle binary.
	mockAppBin := filepath.Join(tmp, "Applications", "Tailscale.app", "Contents", "MacOS", "Tailscale")
	if err := os.MkdirAll(filepath.Dir(mockAppBin), 0o755); err != nil {
		t.Fatalf("mkdir app bundle: %v", err)
	}
	if err := os.WriteFile(mockAppBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write mock Tailscale.app binary: %v", err)
	}

	stubTailscaleHooks(
		t,
		"darwin",
		func(string) (string, error) { return "", exec.ErrNotFound },
		func() (string, error) { return tmp, nil },
		func(goos, home string) []string {
			return []string{
				filepath.Join(tmp, "missing", "Tailscale"),
				nonExec,
				dirDecoy,
				filepath.Join(home, "Applications", "Tailscale.app", "Contents", "MacOS", "Tailscale"),
			}
		},
	)

	bin, ok := resolveTailscaleBinary("")
	if !ok || bin != mockAppBin {
		t.Fatalf("expected fallback to %q, got (%q, %v)", mockAppBin, bin, ok)
	}
}

func TestResolveTailscaleBinaryFallbackSymlink(t *testing.T) {
	tmp := t.TempDir()
	target := filepath.Join(tmp, "Tailscale.app", "Contents", "MacOS", "Tailscale")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}
	if err := os.WriteFile(target, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write target: %v", err)
	}
	link := filepath.Join(tmp, "homebrew-tailscale")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	stubTailscaleHooks(
		t,
		"darwin",
		func(string) (string, error) { return "", exec.ErrNotFound },
		func() (string, error) { return tmp, nil },
		func(string, string) []string { return []string{link} },
	)

	bin, ok := resolveTailscaleBinary("")
	if !ok || bin != link {
		t.Fatalf("expected symlink fallback %q, got (%q, %v)", link, bin, ok)
	}
}

func TestDiscoverTailscaleDetailedFallbackMacOSAppBundle(t *testing.T) {
	tmp := t.TempDir()
	emptyPathDir := filepath.Join(tmp, "empty-path")
	if err := os.MkdirAll(emptyPathDir, 0o755); err != nil {
		t.Fatalf("mkdir empty PATH dir: %v", err)
	}
	t.Setenv("PATH", emptyPathDir)

	mockAppBin := filepath.Join(tmp, "Applications", "Tailscale.app", "Contents", "MacOS", "Tailscale")
	if err := os.MkdirAll(filepath.Dir(mockAppBin), 0o755); err != nil {
		t.Fatalf("mkdir mock Tailscale.app: %v", err)
	}
	script := `#!/bin/sh
if [ "$1" = "status" ] && [ "$2" = "--json" ]; then
  printf '%s\n' '{"BackendState":"Running","Self":{"ID":"self-mac","HostName":"macbook","DNSName":"macbook.tail1234.ts.net.","TailscaleIPs":["100.64.0.1"],"OS":"macos","Online":true},"Peer":{"peer-linux":{"ID":"node-linux","HostName":"gpu-box","DNSName":"gpu-box.tail1234.ts.net.","TailscaleIPs":["100.64.0.22"],"OS":"linux","Online":true}}}'
  exit 0
fi
exit 2
`
	if err := os.WriteFile(mockAppBin, []byte(script), 0o755); err != nil {
		t.Fatalf("write mock Tailscale.app binary: %v", err)
	}

	// Keep real exec.LookPath so this verifies PATH lookup genuinely misses,
	// while injecting candidates pointing to our temp macOS Tailscale.app bundle.
	stubTailscaleHooks(
		t,
		"darwin",
		exec.LookPath,
		func() (string, error) { return tmp, nil },
		func(goos, home string) []string {
			return []string{
				filepath.Join(home, "Applications", "Tailscale.app", "Contents", "MacOS", "Tailscale"),
			}
		},
	)

	res, err := DiscoverTailscaleDetailed(context.Background(), TailscaleDiscoverOptions{})
	if err != nil {
		t.Fatalf("DiscoverTailscaleDetailed via Tailscale.app fallback: %v", err)
	}
	if res.Warning != "" {
		t.Fatalf("unexpected warning: %q", res.Warning)
	}
	if res.SelfDNSName != "macbook.tail1234.ts.net" {
		t.Fatalf("unexpected SelfDNSName: %q", res.SelfDNSName)
	}
	if len(res.Peers) != 1 || res.Peers[0].HostName != "gpu-box" || res.Peers[0].DNSName != "gpu-box.tail1234.ts.net" {
		t.Fatalf("unexpected peers: %+v", res.Peers)
	}
}

func TestDiscoverTailscaleDetailedNotInstalledWarning(t *testing.T) {
	stubTailscaleHooks(
		t,
		"darwin",
		func(string) (string, error) { return "", exec.ErrNotFound },
		func() (string, error) { return t.TempDir(), nil },
		func(string, string) []string {
			return []string{filepath.Join(t.TempDir(), "does-not-exist")}
		},
	)

	res, err := DiscoverTailscaleDetailed(context.Background(), TailscaleDiscoverOptions{})
	if err != nil {
		t.Fatalf("DiscoverTailscaleDetailed missing binary should not error: %v", err)
	}
	if len(res.Peers) != 0 {
		t.Fatalf("expected 0 peers, got %+v", res.Peers)
	}
	wantWarning := "Tailscale not installed (checked PATH and Tailscale.app)"
	if res.Warning != wantWarning {
		t.Fatalf("warning mismatch: got %q, want %q", res.Warning, wantWarning)
	}
}

func TestDefaultRemoteNovadPort(t *testing.T) {
	if DefaultRemoteNovadPort != 28480 {
		t.Fatalf("DefaultRemoteNovadPort = %d, want 28480", DefaultRemoteNovadPort)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestDiscoverTailscalePairingModeFilteringAndSorting(t *testing.T) {
	tmp := t.TempDir()
	mockBin := filepath.Join(tmp, "tailscale")
	script := `#!/bin/sh
if [ "$1" = "status" ] && [ "$2" = "--json" ]; then
  cat <<'JSON'
{
  "BackendState": "Running",
  "Self": {"ID":"self-mac","HostName":"macbook","DNSName":"macbook.tail1234.ts.net.","TailscaleIPs":["100.64.0.1"],"OS":"macos","Online":true},
  "Peer": {
    "p-plain-z": {"ID":"p-plain-z","HostName":"zeta-nas","DNSName":"zeta-nas.tail1234.ts.net.","TailscaleIPs":["100.64.0.10"],"OS":"linux","Online":true},
    "p-nova-b": {"ID":"p-nova-b","HostName":"beta-nova","DNSName":"beta-nova.tail1234.ts.net.","TailscaleIPs":["100.64.0.11"],"OS":"linux","Online":true},
    "p-pair-z": {"ID":"p-pair-z","HostName":"zulu-pair","DNSName":"zulu-pair.tail1234.ts.net.","TailscaleIPs":["100.64.0.12"],"OS":"linux","Online":true},
    "p-pair-a": {"ID":"p-pair-a","HostName":"alpha-pair","DNSName":"alpha-pair.tail1234.ts.net.","TailscaleIPs":["100.64.0.13"],"OS":"macos","Online":true},
    "p-nova-a": {"ID":"p-nova-a","HostName":"alpha-nova","DNSName":"alpha-nova.tail1234.ts.net.","TailscaleIPs":["100.64.0.14"],"OS":"linux","Online":true},
    "p-offline": {"ID":"p-offline","HostName":"sleeping-box","DNSName":"sleeping-box.tail1234.ts.net.","TailscaleIPs":["100.64.0.15"],"OS":"linux","Online":false}
  }
}
JSON
  exit 0
fi
exit 2
`
	if err := os.WriteFile(mockBin, []byte(script), 0o755); err != nil {
		t.Fatalf("write mock tailscale binary: %v", err)
	}

	expA := time.Now().UTC().Add(8 * time.Minute).Truncate(time.Second)
	expZ := time.Now().UTC().Add(5 * time.Minute).Truncate(time.Second)

	httpCli := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path != "/healthz" {
				return nil, errors.New("unexpected path: " + req.URL.Path)
			}
			var status protocol.HealthStatus
			switch req.URL.Host {
			case "100.64.0.11:28480":
				status = protocol.HealthStatus{Ready: true, HostID: "host-beta-nova", Version: "0.3.0", PairingMode: false}
			case "100.64.0.14:28480":
				status = protocol.HealthStatus{Ready: true, HostID: "host-alpha-nova", Version: "0.3.0", PairingMode: false}
			case "100.64.0.12:28480":
				status = protocol.HealthStatus{Ready: true, HostID: "host-zulu-pair", Version: "0.3.1", PairingMode: true, PairingExpiresAt: &expZ}
			case "100.64.0.13:28480":
				status = protocol.HealthStatus{Ready: true, HostID: "host-alpha-pair", Version: "0.3.2", PairingMode: true, PairingExpiresAt: &expA}
			default:
				return nil, errors.New("connection refused")
			}
			body, _ := json.Marshal(status)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(bytes.NewReader(body)),
			}, nil
		}),
	}

	// 1. PairingOnly: true (implies ProbeNova: true) filters out non-pairing & non-Nova peers.
	pairRes, err := DiscoverTailscaleDetailed(context.Background(), TailscaleDiscoverOptions{
		Binary:      mockBin,
		PairingOnly: true,
		HTTPClient:  httpCli,
	})
	if err != nil {
		t.Fatalf("DiscoverTailscaleDetailed(PairingOnly): %v", err)
	}
	if pairRes.TotalOnlinePeers != 5 || pairRes.NovaPeersCount != 4 || pairRes.PairingPeersCount != 2 {
		t.Fatalf("counts = (total=%d, nova=%d, pairing=%d), want (5, 4, 2)",
			pairRes.TotalOnlinePeers, pairRes.NovaPeersCount, pairRes.PairingPeersCount)
	}
	if len(pairRes.Peers) != 2 {
		t.Fatalf("PairingOnly peers = %+v, want 2", pairRes.Peers)
	}
	if pairRes.Peers[0].HostName != "alpha-pair" || !pairRes.Peers[0].PairingMode || pairRes.Peers[0].PairingExpiresAt == nil || !pairRes.Peers[0].PairingExpiresAt.Equal(expA) {
		t.Fatalf("peers[0] mismatch: %+v", pairRes.Peers[0])
	}
	if pairRes.Peers[1].HostName != "zulu-pair" || !pairRes.Peers[1].PairingMode || pairRes.Peers[1].PairingExpiresAt == nil || !pairRes.Peers[1].PairingExpiresAt.Equal(expZ) {
		t.Fatalf("peers[1] mismatch: %+v", pairRes.Peers[1])
	}

	// 2. NovaOnly: true returns only NovaDetected peers, pairing peers first, then other novad peers alphabetically.
	novaRes, err := DiscoverTailscaleDetailed(context.Background(), TailscaleDiscoverOptions{
		Binary:     mockBin,
		NovaOnly:   true,
		HTTPClient: httpCli,
	})
	if err != nil {
		t.Fatalf("DiscoverTailscaleDetailed(NovaOnly): %v", err)
	}
	if novaRes.TotalOnlinePeers != 5 || novaRes.NovaPeersCount != 4 || novaRes.PairingPeersCount != 2 {
		t.Fatalf("NovaOnly counts mismatch: %+v", novaRes)
	}
	wantNovaOrder := []string{"alpha-pair", "zulu-pair", "alpha-nova", "beta-nova"}
	gotNovaOrder := make([]string, len(novaRes.Peers))
	for i, p := range novaRes.Peers {
		gotNovaOrder[i] = p.HostName
	}
	if !reflect.DeepEqual(gotNovaOrder, wantNovaOrder) {
		t.Fatalf("NovaOnly order = %v, want %v", gotNovaOrder, wantNovaOrder)
	}

	// 3. ProbeNova: true (all online peers) sorts pairing peers first, then novad peers, then plain peers.
	allRes, err := DiscoverTailscaleDetailed(context.Background(), TailscaleDiscoverOptions{
		Binary:     mockBin,
		ProbeNova:  true,
		HTTPClient: httpCli,
	})
	if err != nil {
		t.Fatalf("DiscoverTailscaleDetailed(ProbeNova): %v", err)
	}
	wantAllOrder := []string{"alpha-pair", "zulu-pair", "alpha-nova", "beta-nova", "zeta-nas"}
	gotAllOrder := make([]string, len(allRes.Peers))
	for i, p := range allRes.Peers {
		gotAllOrder[i] = p.HostName
	}
	if !reflect.DeepEqual(gotAllOrder, wantAllOrder) {
		t.Fatalf("ProbeNova all order = %v, want %v", gotAllOrder, wantAllOrder)
	}
	if allRes.Peers[4].NovaDetected || allRes.Peers[4].PairingMode {
		t.Fatalf("expected non-nova peer to have NovaDetected=false, PairingMode=false: %+v", allRes.Peers[4])
	}
}

func TestDiscoverTailscaleProbesPort3773AndHTTPS(t *testing.T) {
	tmp := t.TempDir()
	mockBin := filepath.Join(tmp, "tailscale")
	script := `#!/bin/sh
if [ "$1" = "status" ] && [ "$2" = "--json" ]; then
  cat <<'JSON'
{
  "BackendState": "Running",
  "Self": {"ID":"self","HostName":"phone","DNSName":"phone.tail1234.ts.net.","TailscaleIPs":["100.64.0.1"],"OS":"android","Online":true},
  "Peer": {
    "p-remote": {"ID":"p-remote","HostName":"praetor","DNSName":"praetor.tail1234.ts.net.","TailscaleIPs":["100.64.0.21"],"OS":"macos","Online":true},
    "p-serve":  {"ID":"p-serve","HostName":"vps-serve","DNSName":"vps-serve.tail1234.ts.net.","TailscaleIPs":["100.64.0.22"],"OS":"linux","Online":true}
  }
}
JSON
  exit 0
fi
exit 2
`
	if err := os.WriteFile(mockBin, []byte(script), 0o755); err != nil {
		t.Fatalf("write mock tailscale binary: %v", err)
	}

	httpCli := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			var status protocol.HealthStatus
			switch {
			case req.URL.Scheme == "http" && req.URL.Host == "100.64.0.21:3773":
				status = protocol.HealthStatus{Ready: true, HostID: "host-praetor", Version: "0.1.0", PairingMode: true}
			case req.URL.Scheme == "https" && req.URL.Host == "vps-serve.tail1234.ts.net":
				status = protocol.HealthStatus{Ready: true, HostID: "host-vps-serve", Version: "0.1.0"}
			case req.URL.Host == "100.64.0.22:28480" || req.URL.Host == "100.64.0.22:3773":
				// Simulate filtered ports hanging until context cancel; concurrent probing must still find HTTPS.
				<-req.Context().Done()
				return nil, req.Context().Err()
			default:
				return nil, errors.New("connection refused")
			}
			body, _ := json.Marshal(status)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(bytes.NewReader(body)),
			}, nil
		}),
	}

	probeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	res, err := DiscoverTailscaleDetailed(probeCtx, TailscaleDiscoverOptions{
		Binary:     mockBin,
		NovaOnly:   true,
		HTTPClient: httpCli,
	})
	if err != nil {
		t.Fatalf("DiscoverTailscaleDetailed: %v", err)
	}
	if len(res.SelfIPs) != 1 || res.SelfIPs[0] != "100.64.0.1" {
		t.Fatalf("expected SelfIPs=[100.64.0.1], got %+v", res.SelfIPs)
	}
	if len(res.Peers) != 2 {
		t.Fatalf("expected 2 discovered peers (3773 + https despite hanging filtered ports), got %+v", res.Peers)
	}
	if res.Peers[0].HTTPURL != "http://100.64.0.21:3773" || !res.Peers[0].PairingMode {
		t.Fatalf("peers[0] = %+v, want port 3773 pairing peer", res.Peers[0])
	}
	if res.Peers[1].HTTPURL != "https://vps-serve.tail1234.ts.net" || res.Peers[1].WSURL != "wss://vps-serve.tail1234.ts.net/ws" {
		t.Fatalf("peers[1] = %+v, want https serve peer", res.Peers[1])
	}
}
