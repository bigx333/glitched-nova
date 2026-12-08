package git

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

const fakeRiftTag = "v0.4.2"

// isolateRiftLookup hides any rift CLI on this machine so ResolveRiftBinary("")
// only finds the Nova-managed copy.
func isolateRiftLookup(t *testing.T) {
	t.Helper()
	for _, p := range []string{"/opt/homebrew/bin/rift", "/usr/local/bin/rift"} {
		if isExecutableFile(p) {
			t.Skipf("system rift at %s would satisfy resolution", p)
		}
	}
	t.Setenv("HOME", t.TempDir())
	var keep []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if !isExecutableFile(filepath.Join(dir, "rift")) && !isExecutableFile(filepath.Join(dir, "rift.exe")) {
			keep = append(keep, dir)
		}
	}
	t.Setenv("PATH", strings.Join(keep, string(os.PathListSeparator)))
}

func tarGzWith(t *testing.T, name string, body []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	dir := filepath.Dir(name) + "/"
	if err := tw.WriteHeader(&tar.Header{Name: dir, Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Name: "README.md", Typeflag: tar.TypeReg, Mode: 0o644, Size: 2}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("hi")); err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func zipWith(t *testing.T, name string, body []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

type fakeRiftRelease struct {
	srv       *httptest.Server
	downloads atomic.Int32
	// archiveURL overrides the archive's browser_download_url when set.
	archiveURL string
}

// newFakeRiftRelease serves a GitHub "latest release" with one archive asset and
// a SHA256SUMS file whose body is sums (computed from archive when empty).
func newFakeRiftRelease(t *testing.T, assetName string, archive []byte, sums string) *fakeRiftRelease {
	t.Helper()
	if sums == "" {
		sums = fmt.Sprintf("%s  %s\n", sha256Hex(archive), assetName)
	}
	f := &fakeRiftRelease{}
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/anomalyco/rift/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("User-Agent"); got != riftUserAgent {
			t.Errorf("User-Agent = %q", got)
		}
		archiveURL := f.srv.URL + "/dl/" + assetName
		if f.archiveURL != "" {
			archiveURL = f.archiveURL
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tag_name": fakeRiftTag,
			"assets": []map[string]string{
				{"name": "rift-" + fakeRiftTag + "-x86_64-unknown-linux-musl.tar.gz", "browser_download_url": f.srv.URL + "/dl/other"},
				{"name": assetName, "browser_download_url": archiveURL},
				{"name": "SHA256SUMS", "browser_download_url": f.srv.URL + "/dl/SHA256SUMS"},
			},
		})
	})
	mux.HandleFunc("/dl/SHA256SUMS", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(sums))
	})
	mux.HandleFunc("/dl/"+assetName, func(w http.ResponseWriter, r *http.Request) {
		f.downloads.Add(1)
		_, _ = w.Write(archive)
	})
	f.srv = httptest.NewTLSServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeRiftRelease) installer(goos, goarch string, verify func(context.Context, string) error) *RiftInstaller {
	return &RiftInstaller{APIBase: f.srv.URL, GOOS: goos, GOARCH: goarch, HTTPClient: f.srv.Client(), Verify: verify}
}

func assertNoRiftFiles(t *testing.T, binDir string) {
	t.Helper()
	entries, err := os.ReadDir(binDir)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("expected empty %s, found %v", binDir, names)
	}
}

func TestInstallRift_TarGzInstallsVerifiesAndIsIdempotent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("default verifier runs a shell script")
	}
	isolateRiftLookup(t)
	dataDir := t.TempDir()
	argsLog := filepath.Join(t.TempDir(), "args.log")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s' \"$*\" > %q\n", argsLog)
	asset := "rift-" + fakeRiftTag + "-aarch64-apple-darwin.tar.gz"
	rel := newFakeRiftRelease(t, asset, tarGzWith(t, "rift-"+fakeRiftTag+"/rift", []byte(script)), "")

	wm := NewWorktreeManager(nil, dataDir, "")
	wm.SetRiftInstaller(rel.installer("darwin", "arm64", nil))
	if wm.RiftAvailable() {
		t.Fatal("rift unexpectedly available before install")
	}

	res, err := wm.InstallRift(context.Background())
	if err != nil {
		t.Fatalf("InstallRift: %v", err)
	}
	dest := filepath.Join(dataDir, "bin", "rift")
	if !res.Installed || res.AlreadyExists || res.Method != "github-release" || res.Version != fakeRiftTag || res.BinaryPath != dest || res.ManualCommand != DefaultRiftManualCommand {
		t.Fatalf("unexpected result %+v", res)
	}
	info, err := os.Stat(dest)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("installed rift is not executable: %v", info.Mode())
	}
	if got, _ := os.ReadFile(argsLog); string(got) != "--help" {
		t.Fatalf("verifier args = %q, want --help", got)
	}
	if !wm.RiftAvailable() {
		t.Fatal("RiftAvailable() = false after install")
	}
	entries, _ := os.ReadDir(filepath.Join(dataDir, "bin"))
	if len(entries) != 1 {
		t.Fatalf("expected only the rift binary in bin dir, got %d entries", len(entries))
	}

	again, err := wm.InstallRift(context.Background())
	if err != nil {
		t.Fatalf("second InstallRift: %v", err)
	}
	if !again.AlreadyExists || again.Method != "existing" || again.BinaryPath != dest {
		t.Fatalf("second result %+v", again)
	}
	if n := rel.downloads.Load(); n != 1 {
		t.Fatalf("archive downloads = %d, want 1", n)
	}
}

func TestInstallRift_ZipExtractsWindowsBinary(t *testing.T) {
	isolateRiftLookup(t)
	dataDir := t.TempDir()
	body := []byte("MZ fake windows rift")
	asset := "rift-" + fakeRiftTag + "-x86_64-pc-windows-msvc.zip"
	rel := newFakeRiftRelease(t, asset, zipWith(t, "rift-"+fakeRiftTag+"/rift.exe", body), "")

	var verified string
	wm := NewWorktreeManager(nil, dataDir, "")
	wm.SetRiftInstaller(rel.installer("windows", "amd64", func(_ context.Context, bin string) error {
		verified = bin
		return nil
	}))
	res, err := wm.InstallRift(context.Background())
	if err != nil {
		t.Fatalf("InstallRift: %v", err)
	}
	dest := filepath.Join(dataDir, "bin", "rift.exe")
	if res.BinaryPath != dest {
		t.Fatalf("BinaryPath = %q, want %q", res.BinaryPath, dest)
	}
	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("rift.exe content = %q, err %v", got, err)
	}
	if verified == "" || verified == dest {
		t.Fatalf("verifier must run on the temp binary before rename, got %q", verified)
	}
}

func TestInstallRift_RejectsBadDownloads(t *testing.T) {
	asset := "rift-" + fakeRiftTag + "-x86_64-unknown-linux-gnu.tar.gz"
	archive := tarGzWith(t, "rift", []byte("#!/bin/sh\n"))
	okVerify := func(context.Context, string) error { return nil }

	cases := []struct {
		name    string
		sums    string
		verify  func(context.Context, string) error
		wantErr string
	}{
		{name: "sha mismatch", sums: strings.Repeat("ab", 32) + "  " + asset + "\n", verify: okVerify, wantErr: "SHA-256 mismatch"},
		{name: "missing sums entry", sums: sha256Hex(archive) + "  some-other-asset.tar.gz\n", verify: okVerify, wantErr: "no entry for " + asset},
		{name: "invalid sums entry", sums: "nothex  " + asset + "\n", verify: okVerify, wantErr: "invalid SHA-256"},
		{
			name:    "smoke check fails",
			verify:  func(context.Context, string) error { return errors.New("exit status 2") },
			wantErr: "failed smoke check",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isolateRiftLookup(t)
			dataDir := t.TempDir()
			rel := newFakeRiftRelease(t, asset, archive, tc.sums)
			wm := NewWorktreeManager(nil, dataDir, "")
			wm.SetRiftInstaller(rel.installer("linux", "amd64", tc.verify))

			_, err := wm.InstallRift(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
			}
			assertNoRiftFiles(t, filepath.Join(dataDir, "bin"))
			if wm.RiftAvailable() {
				t.Fatal("RiftAvailable() = true after failed install")
			}
		})
	}
}

func TestInstallRift_RejectsHTTPSDowngradeRedirect(t *testing.T) {
	isolateRiftLookup(t)
	dataDir := t.TempDir()
	asset := "rift-" + fakeRiftTag + "-x86_64-unknown-linux-gnu.tar.gz"
	archive := tarGzWith(t, "rift", []byte("#!/bin/sh\n"))

	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(archive)
	}))
	t.Cleanup(plain.Close)

	rel := newFakeRiftRelease(t, asset, archive, "")
	rel.archiveURL = rel.srv.URL + "/redirect"
	rel.srv.Config.Handler.(*http.ServeMux).HandleFunc("/redirect", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+"/"+asset, http.StatusFound)
	})

	wm := NewWorktreeManager(nil, dataDir, "")
	wm.SetRiftInstaller(rel.installer("linux", "amd64", func(context.Context, string) error { return nil }))
	_, err := wm.InstallRift(context.Background())
	if err == nil || !strings.Contains(err.Error(), "downgrade") {
		t.Fatalf("err = %v, want redirect downgrade rejection", err)
	}
	assertNoRiftFiles(t, filepath.Join(dataDir, "bin"))
}

func TestInstallRift_UnsupportedPlatform(t *testing.T) {
	isolateRiftLookup(t)
	wm := NewWorktreeManager(nil, t.TempDir(), "")
	wm.SetRiftInstaller(&RiftInstaller{APIBase: "https://invalid.example", GOOS: "linux", GOARCH: "arm64"})
	_, err := wm.InstallRift(context.Background())
	if !errors.Is(err, ErrRiftUnsupportedPlatform) {
		t.Fatalf("err = %v, want ErrRiftUnsupportedPlatform", err)
	}
	if !strings.Contains(err.Error(), "npm install -g rift-snapshot") || !strings.Contains(err.Error(), "linux/arm64") {
		t.Fatalf("err = %q, want platform and manual command", err)
	}
}

func TestInstallRift_ConcurrentCallsDownloadOnce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("managed path name differs on windows")
	}
	isolateRiftLookup(t)
	asset := "rift-" + fakeRiftTag + "-x86_64-unknown-linux-gnu.tar.gz"
	rel := newFakeRiftRelease(t, asset, tarGzWith(t, "rift", []byte("#!/bin/sh\n")), "")
	wm := NewWorktreeManager(nil, t.TempDir(), "")
	wm.SetRiftInstaller(rel.installer("linux", "amd64", func(context.Context, string) error { return nil }))

	const callers = 4
	var wg sync.WaitGroup
	results := make([]bool, callers)
	errs := make([]error, callers)
	for i := range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := wm.InstallRift(context.Background())
			results[i], errs[i] = res.AlreadyExists, err
		}()
	}
	wg.Wait()

	fresh := 0
	for i := range callers {
		if errs[i] != nil {
			t.Fatalf("caller %d: %v", i, errs[i])
		}
		if !results[i] {
			fresh++
		}
	}
	if fresh != 1 {
		t.Fatalf("fresh installs = %d, want 1 (others AlreadyExists)", fresh)
	}
	if n := rel.downloads.Load(); n != 1 {
		t.Fatalf("archive downloads = %d, want 1", n)
	}
}

func TestInstallRift_HonorsContextWhileWaiting(t *testing.T) {
	wm := NewWorktreeManager(nil, t.TempDir(), "")
	wm.installCh <- struct{}{} // another install holds the slot
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := wm.InstallRift(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}
