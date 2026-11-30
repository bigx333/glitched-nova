package hosts

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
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
