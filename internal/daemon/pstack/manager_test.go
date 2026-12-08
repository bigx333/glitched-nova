package pstack

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/daemon/skills"
	"glitched-nova/internal/protocol"
)

type tarEntry struct {
	name     string
	body     string
	typeflag byte
	linkname string
	mode     int64
}

func buildTarGz(t *testing.T, entries []tarEntry) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)
	for _, e := range entries {
		tf := e.typeflag
		if tf == 0 {
			tf = tar.TypeReg
		}
		mode := e.mode
		if mode == 0 {
			if tf == tar.TypeDir {
				mode = 0o755
			} else {
				mode = 0o644
			}
		}
		hdr := &tar.Header{
			Name:     e.name,
			Typeflag: tf,
			Mode:     mode,
			Linkname: e.linkname,
		}
		if tf == tar.TypeReg || tf == tar.TypeRegA {
			hdr.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar WriteHeader %q: %v", e.name, err)
		}
		if tf == tar.TypeReg || tf == tar.TypeRegA {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatalf("tar Write %q: %v", e.name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar Close: %v", err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatalf("gzip Close: %v", err)
	}
	raw := buf.Bytes()
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func validPackEntries(prefix, version, sessionStart string) []tarEntry {
	p := func(rel string) string {
		if prefix == "" {
			return rel
		}
		return prefix + "/" + rel
	}
	entries := []tarEntry{
		{name: p("skills/poteto-mode/SKILL.md"), body: "---\nname: poteto-mode\n---\n# Poteto " + version + "\n"},
		{name: p("skills/setup-pstack/SKILL.md"), body: "---\nname: setup-pstack\n---\n# Setup " + version + "\n"},
		{name: p("agents/poteto-agent.md"), body: "# Poteto Agent " + version + "\n"},
	}
	if sessionStart != "" {
		entries = append(entries, tarEntry{name: p("session-start.md"), body: sessionStart})
	}
	return entries
}

func TestResolveRepo(t *testing.T) {
	t.Setenv(envPstackRepo, "")
	if got := ResolveRepo(""); got != DefaultRepo {
		t.Fatalf("ResolveRepo('') = %q, want %q", got, DefaultRepo)
	}

	t.Setenv(envPstackRepo, "envowner/envrepo")
	if got := ResolveRepo(""); got != "envowner/envrepo" {
		t.Fatalf("ResolveRepo('') with env = %q, want %q", got, "envowner/envrepo")
	}
	if got := ResolveRepo("prefowner/prefrepo"); got != "prefowner/prefrepo" {
		t.Fatalf("ResolveRepo(pref) = %q, want %q", got, "prefowner/prefrepo")
	}
}

func TestProtocolScopesForPstack(t *testing.T) {
	if got := protocol.RequiredScope(protocol.MethodProviderCapabilities); got != protocol.ScopeAgent {
		t.Fatalf("provider.capabilities scope = %q, want %q", got, protocol.ScopeAgent)
	}
	if got := protocol.RequiredScope(protocol.MethodPstackStatus); got != protocol.ScopeAgent {
		t.Fatalf("pstack.status scope = %q, want %q", got, protocol.ScopeAgent)
	}
	for _, m := range []string{
		protocol.MethodPstackCheckUpdate,
		protocol.MethodPstackInstall,
		protocol.MethodPstackUninstall,
		protocol.MethodPstackSaveModels,
		protocol.MethodPstackSetConfig,
	} {
		if got := protocol.RequiredScope(m); got != protocol.ScopeFull {
			t.Fatalf("%s scope = %q, want %q", m, got, protocol.ScopeFull)
		}
	}
}

func TestGitHubReleaseInstallAndAtomicUpdatePreservesModels(t *testing.T) {
	tarV1, shaV1 := buildTarGz(t, validPackEntries("nova-pstack-v1.0.0", "v1.0.0", ""))
	tarV2, shaV2 := buildTarGz(t, validPackEntries("nova-pstack-v1.1.0", "v1.1.0", "Custom v2 session hook"))

	var mu sync.Mutex
	curVersion := "v1.0.0"
	curTar := tarV1
	curSHA := shaV1
	curUpstream := "aaa111"

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("User-Agent"); got != "glitched-nova" {
			t.Errorf("User-Agent = %q, want glitched-nova", got)
		}
		mu.Lock()
		ver, tarBytes, sha, upstream := curVersion, curTar, curSHA, curUpstream
		mu.Unlock()

		switch r.URL.Path {
		case "/repos/acme/nova-pstack/releases/latest":
			if got := r.Header.Get("Accept"); got != "application/vnd.github+json" {
				t.Errorf("Accept = %q, want application/vnd.github+json", got)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name":     ver,
				"html_url":     srv.URL + "/releases/" + ver,
				"published_at": "2026-12-01T00:00:00Z",
				"assets": []map[string]string{
					{"name": "manifest.json", "browser_download_url": srv.URL + "/assets/manifest.json"},
					{"name": "nova-pstack-" + ver + ".tar.gz", "browser_download_url": srv.URL + "/assets/pack.tar.gz"},
				},
			})
		case "/assets/manifest.json":
			_ = json.NewEncoder(w).Encode(protocol.PstackManifest{
				Version:        ver,
				UpstreamSHA:    upstream,
				MinNovaVersion: "0.1.0",
				PublishedAt:    "2026-12-01T00:00:00Z",
				TarballURL:     srv.URL + "/assets/pack.tar.gz",
				SHA256:         sha,
				SkillCount:     2,
			})
		case "/assets/pack.tar.gz":
			w.Header().Set("Content-Type", "application/gzip")
			_, _ = w.Write(tarBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dataDir := t.TempDir()
	// Seed a staged skill overlay to verify ClearOverlays runs on install.
	overlaySentinel := filepath.Join(skills.OverlayRunsDir(dataDir), "old-run", "marker")
	if err := os.MkdirAll(filepath.Dir(overlaySentinel), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(overlaySentinel, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(dataDir,
		WithAPIBase(srv.URL),
		WithHTTPClient(srv.Client()),
		WithNovaVersion("0.2.0"),
	)

	// Before install.
	st0 := mgr.Status(true, true, "acme/nova-pstack")
	if st0.Installed || st0.SkillsDir != "" || st0.AgentsDir != "" {
		t.Fatalf("unexpected pre-install status: %+v", st0)
	}

	// CheckUpdate sees v1.0.0.
	chk, err := mgr.CheckUpdate(context.Background(), "acme/nova-pstack", false)
	if err != nil {
		t.Fatalf("CheckUpdate: %v", err)
	}
	if chk.LatestVersion != "v1.0.0" || !chk.Compatible || chk.LastCheckedAt == nil {
		t.Fatalf("unexpected CheckUpdate status: %+v", chk)
	}

	// Install v1.0.0.
	st1, err := mgr.InstallOrUpdate(context.Background(), true, true, "acme/nova-pstack", "")
	if err != nil {
		t.Fatalf("InstallOrUpdate v1: %v", err)
	}
	if !st1.Installed || st1.InstalledVersion != "v1.0.0" || st1.UpstreamSHA != "aaa111" || st1.SkillCount != 2 {
		t.Fatalf("unexpected installed status: %+v", st1)
	}
	if st1.SkillsDir == "" || st1.AgentsDir == "" {
		t.Fatalf("expected SkillsDir and AgentsDir populated, got %+v", st1)
	}
	if !strings.Contains(st1.ModelsSheet, "/setup-pstack") {
		t.Fatalf("expected default models.md to mention /setup-pstack, got %q", st1.ModelsSheet)
	}
	if _, err := os.Stat(skills.OverlayRunsDir(dataDir)); err != nil {
		t.Fatalf("expected active staged overlays at %s to stay intact during live install, err=%v", skills.OverlayRunsDir(dataDir), err)
	}

	// Customize models.md and verify it survives update.
	customModels := "# defaults: 3\n# budget: high\nfeature, refactoring: claude/claude-opus-5-5 effort=high\n"
	if err := mgr.SaveModelsSheet(customModels); err != nil {
		t.Fatalf("SaveModelsSheet: %v", err)
	}
	hashV1 := mgr.ContentHash()

	// Publish v1.1.0.
	mu.Lock()
	curVersion = "v1.1.0"
	curTar = tarV2
	curSHA = shaV2
	curUpstream = "bbb222"
	mu.Unlock()

	chk2, err := mgr.CheckUpdate(context.Background(), "acme/nova-pstack", true)
	if err != nil {
		t.Fatalf("CheckUpdate v2: %v", err)
	}
	if !chk2.UpdateAvailable || chk2.LatestVersion != "v1.1.0" {
		t.Fatalf("expected UpdateAvailable for v1.1.0, got %+v", chk2)
	}

	st2, err := mgr.InstallOrUpdate(context.Background(), true, true, "acme/nova-pstack", "")
	if err != nil {
		t.Fatalf("InstallOrUpdate v2: %v", err)
	}
	if st2.InstalledVersion != "v1.1.0" || st2.UpstreamSHA != "bbb222" || st2.UpdateAvailable {
		t.Fatalf("unexpected status after v2 update: %+v", st2)
	}
	if st2.ModelsSheet != customModels {
		t.Fatalf("models.md was not preserved across update:\ngot:  %q\nwant: %q", st2.ModelsSheet, customModels)
	}
	if mgr.ContentHash() == hashV1 {
		t.Fatalf("expected ContentHash to change after updating pack")
	}
}

func TestDirectManifestURLInstall(t *testing.T) {
	tarBytes, sha := buildTarGz(t, validPackEntries("", "2.0.0", ""))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/pstack/manifest.json":
			_ = json.NewEncoder(w).Encode(protocol.PstackManifest{
				Version:        "2.0.0",
				UpstreamSHA:    "deadbeef",
				MinNovaVersion: "0.1.0",
				TarballURL:     "./bundle-2.0.0.tar.gz", // relative URL resolved against manifest URL
				SHA256:         "sha256:" + strings.ToUpper(sha),
			})
		case "/pstack/bundle-2.0.0.tar.gz":
			_, _ = w.Write(tarBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	mgr := NewManager(t.TempDir(), WithHTTPClient(srv.Client()), WithNovaVersion("0.1.0"))
	manifestURL := srv.URL + "/pstack/manifest.json"

	st, err := mgr.InstallOrUpdate(context.Background(), true, false, manifestURL, "")
	if err != nil {
		t.Fatalf("InstallOrUpdate via direct manifest repo URL: %v", err)
	}
	if !st.Installed || st.InstalledVersion != "2.0.0" || st.SkillCount != 2 {
		t.Fatalf("unexpected status: %+v", st)
	}

	// Also test sourceOverride pointing directly to a manifest JSON URL.
	mgr2 := NewManager(t.TempDir(), WithHTTPClient(srv.Client()), WithNovaVersion("0.1.0"))
	st2, err := mgr2.InstallOrUpdate(context.Background(), true, false, "", manifestURL)
	if err != nil {
		t.Fatalf("InstallOrUpdate via sourceOverride manifest URL: %v", err)
	}
	if !st2.Installed || st2.InstalledVersion != "2.0.0" {
		t.Fatalf("unexpected status via sourceOverride: %+v", st2)
	}
}

func TestLocalTarballAndDirInstallAndIdempotentReinstall(t *testing.T) {
	dataDir := t.TempDir()
	mgr := NewManager(dataDir)

	// 1. Local .tar.gz install.
	tarBytes, _ := buildTarGz(t, validPackEntries("wrapped-v1", "1.0.0", ""))
	tarPath := filepath.Join(t.TempDir(), "pack.tar.gz")
	if err := os.WriteFile(tarPath, tarBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	st1, err := mgr.InstallOrUpdate(context.Background(), true, false, "", tarPath)
	if err != nil {
		t.Fatalf("local tar.gz install: %v", err)
	}
	if !st1.Installed || st1.SkillCount != 2 {
		t.Fatalf("unexpected local tar.gz status: %+v", st1)
	}
	customModels := "# defaults: 3\nbug-fix: codex/gpt-6.2-sol\n"
	if err := mgr.SaveModelsSheet(customModels); err != nil {
		t.Fatal(err)
	}
	hash1 := mgr.ContentHash()

	// Idempotent re-install of the same tarball preserves models.md and ContentHash.
	st1Again, err := mgr.InstallOrUpdate(context.Background(), true, false, "", tarPath)
	if err != nil {
		t.Fatalf("idempotent re-install: %v", err)
	}
	if st1Again.ModelsSheet != customModels {
		t.Fatalf("re-install overwrote models.md")
	}
	if mgr.ContentHash() != hash1 {
		t.Fatalf("expected deterministic ContentHash across idempotent re-install")
	}

	// 2. Local directory install (with a .git dir that should be skipped).
	srcDir := t.TempDir()
	for _, rel := range []string{
		"skills/poteto-mode/SKILL.md",
		"skills/arena/SKILL.md",
		"skills/swarm/SKILL.md",
		"agents/poteto-agent.md",
		".git/HEAD",
	} {
		full := filepath.Join(srcDir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("content "+rel), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	st2, err := mgr.InstallOrUpdate(context.Background(), true, false, "", srcDir)
	if err != nil {
		t.Fatalf("local dir install: %v", err)
	}
	if !st2.Installed || st2.SkillCount != 3 {
		t.Fatalf("unexpected local dir status: %+v", st2)
	}
	if st2.ModelsSheet != customModels {
		t.Fatalf("local dir install overwrote models.md")
	}
	if _, err := os.Stat(filepath.Join(mgr.PackDir(), ".git")); !os.IsNotExist(err) {
		t.Fatalf("expected .git to be skipped during local dir copy")
	}
}

func TestSHA256MismatchLeavesExistingPackIntact(t *testing.T) {
	tarV1, shaV1 := buildTarGz(t, validPackEntries("", "1.0.0", ""))
	tarV2, _ := buildTarGz(t, validPackEntries("", "1.1.0", ""))

	serveBad := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			if !serveBad {
				_ = json.NewEncoder(w).Encode(protocol.PstackManifest{
					Version:    "1.0.0",
					TarballURL: "/v1.tar.gz",
					SHA256:     shaV1,
				})
				return
			}
			_ = json.NewEncoder(w).Encode(protocol.PstackManifest{
				Version:    "1.1.0",
				TarballURL: "/v2.tar.gz",
				SHA256:     strings.Repeat("0", 64), // deliberate mismatch
			})
		case "/v1.tar.gz":
			_, _ = w.Write(tarV1)
		case "/v2.tar.gz":
			_, _ = w.Write(tarV2)
		}
	}))
	defer srv.Close()

	mgr := NewManager(t.TempDir(), WithHTTPClient(srv.Client()))
	manifestURL := srv.URL + "/manifest.json"

	if _, err := mgr.InstallOrUpdate(context.Background(), true, false, manifestURL, ""); err != nil {
		t.Fatalf("initial install v1: %v", err)
	}

	serveBad = true
	_, err := mgr.InstallOrUpdate(context.Background(), true, false, manifestURL, "")
	if err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("expected sha256 mismatch error, got %v", err)
	}

	// Verify existing v1.0.0 pack is completely intact.
	st := mgr.Status(true, false, manifestURL)
	if !st.Installed || st.InstalledVersion != "1.0.0" || st.SkillCount != 2 {
		t.Fatalf("existing pack was corrupted after sha256 mismatch: %+v", st)
	}
	skillBytes, err := os.ReadFile(filepath.Join(st.SkillsDir, "poteto-mode", "SKILL.md"))
	if err != nil || !strings.Contains(string(skillBytes), "1.0.0") {
		t.Fatalf("expected v1.0.0 SKILL.md intact, got %q err=%v", string(skillBytes), err)
	}
}

func TestMinNovaVersionCompatibility(t *testing.T) {
	tarBytes, sha := buildTarGz(t, validPackEntries("", "3.0.0", ""))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			_ = json.NewEncoder(w).Encode(protocol.PstackManifest{
				Version:        "3.0.0",
				MinNovaVersion: "0.5.0",
				TarballURL:     "/pack.tar.gz",
				SHA256:         sha,
			})
		case "/pack.tar.gz":
			_, _ = w.Write(tarBytes)
		}
	}))
	defer srv.Close()
	manifestURL := srv.URL + "/manifest.json"

	// Older Nova version is incompatible and rejected on install.
	oldMgr := NewManager(t.TempDir(), WithHTTPClient(srv.Client()), WithNovaVersion("0.4.9"))
	chk, err := oldMgr.CheckUpdate(context.Background(), manifestURL, false)
	if err != nil {
		t.Fatalf("CheckUpdate: %v", err)
	}
	if chk.Compatible {
		t.Fatalf("expected Compatible=false for Nova 0.4.9 vs min 0.5.0")
	}
	if _, err := oldMgr.InstallOrUpdate(context.Background(), true, false, manifestURL, ""); err == nil {
		t.Fatalf("expected incompatibility error on InstallOrUpdate")
	}
	if oldMgr.Status(true, false, manifestURL).Installed {
		t.Fatalf("incompatible bundle should not have been installed")
	}

	// Equal version, "dev", and "" are all compatible.
	for _, ver := range []string{"0.5.0", "0.6.0", "dev", ""} {
		m := NewManager(t.TempDir(), WithHTTPClient(srv.Client()), WithNovaVersion(ver))
		st, err := m.InstallOrUpdate(context.Background(), true, false, manifestURL, "")
		if err != nil {
			t.Fatalf("InstallOrUpdate with novaVersion=%q: %v", ver, err)
		}
		if !st.Installed || !st.Compatible {
			t.Fatalf("expected installed & compatible for novaVersion=%q, got %+v", ver, st)
		}
	}
}

func TestArchiveSecurityRejections(t *testing.T) {
	cases := []struct {
		name    string
		entries []tarEntry
	}{
		{
			name: "dotdot traversal",
			entries: []tarEntry{
				{name: "../evil.txt", body: "pwned"},
				{name: "skills/poteto-mode/SKILL.md", body: "ok"},
			},
		},
		{
			name: "nested dotdot traversal",
			entries: []tarEntry{
				{name: "skills/../../evil.txt", body: "pwned"},
				{name: "skills/poteto-mode/SKILL.md", body: "ok"},
			},
		},
		{
			name: "absolute path",
			entries: []tarEntry{
				{name: "/etc/passwd", body: "pwned"},
				{name: "skills/poteto-mode/SKILL.md", body: "ok"},
			},
		},
		{
			name: "windows drive prefix",
			entries: []tarEntry{
				{name: `C:\evil\file.txt`, body: "pwned"},
				{name: "skills/poteto-mode/SKILL.md", body: "ok"},
			},
		},
		{
			name: "symlink entry",
			entries: []tarEntry{
				{name: "skills/poteto-mode/SKILL.md", body: "ok"},
				{name: "skills/poteto-mode/link", typeflag: tar.TypeSymlink, linkname: "/etc/passwd"},
			},
		},
		{
			name: "hardlink entry",
			entries: []tarEntry{
				{name: "skills/poteto-mode/SKILL.md", body: "ok"},
				{name: "skills/poteto-mode/hard", typeflag: tar.TypeLink, linkname: "skills/poteto-mode/SKILL.md"},
			},
		},
		{
			name: "fifo entry",
			entries: []tarEntry{
				{name: "skills/poteto-mode/SKILL.md", body: "ok"},
				{name: "skills/poteto-mode/pipe", typeflag: tar.TypeFifo},
			},
		},
		{
			name: "missing skills directory",
			entries: []tarEntry{
				{name: "README.md", body: "no skills here"},
			},
		},
		{
			name: "skills dir without SKILL.md",
			entries: []tarEntry{
				{name: "skills/poteto-mode/README.md", body: "not a skill"},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tarBytes, _ := buildTarGz(t, tc.entries)
			tarPath := filepath.Join(t.TempDir(), "bad.tar.gz")
			if err := os.WriteFile(tarPath, tarBytes, 0o600); err != nil {
				t.Fatal(err)
			}
			mgr := NewManager(t.TempDir())
			if _, err := mgr.InstallOrUpdate(context.Background(), true, false, "", tarPath); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			if mgr.Status(true, false, "").Installed {
				t.Fatalf("bundle should not be installed after rejected %s", tc.name)
			}
		})
	}

	// File count limit (> 2000 files).
	t.Run("exceeds file count cap", func(t *testing.T) {
		entries := make([]tarEntry, 0, maxArchiveFiles+2)
		entries = append(entries, tarEntry{name: "skills/poteto-mode/SKILL.md", body: "ok"})
		for i := range maxArchiveFiles + 1 {
			entries = append(entries, tarEntry{name: fmt.Sprintf("extra/f-%04d.txt", i), body: "x"})
		}
		tarBytes, _ := buildTarGz(t, entries)
		tarPath := filepath.Join(t.TempDir(), "many.tar.gz")
		if err := os.WriteFile(tarPath, tarBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		mgr := NewManager(t.TempDir())
		if _, err := mgr.InstallOrUpdate(context.Background(), true, false, "", tarPath); err == nil {
			t.Fatalf("expected error for exceeding %d files", maxArchiveFiles)
		}
	})

	// Local directory containing a symlink is rejected.
	t.Run("local dir symlink rejected", func(t *testing.T) {
		srcDir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(srcDir, "skills", "poteto-mode"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(srcDir, "skills", "poteto-mode", "SKILL.md"), []byte("ok"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("/etc/hosts", filepath.Join(srcDir, "skills", "poteto-mode", "evil")); err != nil {
			t.Fatal(err)
		}
		mgr := NewManager(t.TempDir())
		if _, err := mgr.InstallOrUpdate(context.Background(), true, false, "", srcDir); err == nil {
			t.Fatalf("expected local dir with symlink to fail")
		}
	})
}

func TestUninstallPreserveAndRemoveModels(t *testing.T) {
	dataDir := t.TempDir()
	mgr := NewManager(dataDir)

	tarBytes, _ := buildTarGz(t, validPackEntries("", "1.0.0", ""))
	tarPath := filepath.Join(t.TempDir(), "pack.tar.gz")
	if err := os.WriteFile(tarPath, tarBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := mgr.InstallOrUpdate(context.Background(), true, false, "", tarPath); err != nil {
		t.Fatalf("install: %v", err)
	}
	customModels := "# defaults: 3\nfeature: claude/opus\n"
	if err := mgr.SaveModelsSheet(customModels); err != nil {
		t.Fatal(err)
	}

	// Seed overlay dir to verify Uninstall clears overlays.
	overlayFile := filepath.Join(skills.OverlayRunsDir(dataDir), "run1", "x")
	if err := os.MkdirAll(filepath.Dir(overlayFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(overlayFile, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Uninstall(false) preserves models.md.
	if err := mgr.Uninstall(false); err != nil {
		t.Fatalf("Uninstall(false): %v", err)
	}
	st := mgr.Status(true, false, "")
	if st.Installed || mgr.SkillsDir() != "" || mgr.AgentsDir() != "" {
		t.Fatalf("expected uninstalled state, got %+v", st)
	}
	if st.ModelsSheet != customModels {
		t.Fatalf("Uninstall(false) should preserve models.md, got %q", st.ModelsSheet)
	}
	if _, err := os.Stat(skills.OverlayRunsDir(dataDir)); err != nil {
		t.Fatalf("expected active staged overlays to stay intact during live Uninstall, err=%v", err)
	}

	// Re-install and Uninstall(true) removes models.md too.
	if _, err := mgr.InstallOrUpdate(context.Background(), true, false, "", tarPath); err != nil {
		t.Fatalf("re-install: %v", err)
	}
	if err := mgr.Uninstall(true); err != nil {
		t.Fatalf("Uninstall(true): %v", err)
	}
	if _, err := os.Stat(mgr.ModelsPath()); !os.IsNotExist(err) {
		t.Fatalf("expected Uninstall(true) to remove models.md, err=%v", err)
	}
}

func TestBuildSystemPromptSection(t *testing.T) {
	mgr := NewManager(t.TempDir())

	// Not installed -> "".
	if got := mgr.BuildSystemPromptSection(true, false); got != "" {
		t.Fatalf("expected empty prompt when not installed, got %q", got)
	}

	// Install pack without session-start.md (uses built-in preamble).
	tarBytes, _ := buildTarGz(t, validPackEntries("", "1.0.0", ""))
	tarPath := filepath.Join(t.TempDir(), "pack.tar.gz")
	if err := os.WriteFile(tarPath, tarBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.InstallOrUpdate(context.Background(), true, false, "", tarPath); err != nil {
		t.Fatal(err)
	}

	sheet := strings.Join([]string{
		"# user comment ignored",
		"# defaults: 3",
		"# budget: medium (high)",
		"",
		"feature, refactoring: claude/claude-opus-5-5 effort=high",
		"swarm workers: codex/gpt-6.2-sol reasoningEffort=medium",
	}, "\n") + "\n"
	if err := mgr.SaveModelsSheet(sheet); err != nil {
		t.Fatal(err)
	}

	// Disabled -> "".
	if got := mgr.BuildSystemPromptSection(false, false); got != "" {
		t.Fatalf("expected empty prompt when disabled, got %q", got)
	}

	// Subagent leaf -> "".
	if got := mgr.BuildSystemPromptSection(true, true); got != "" {
		t.Fatalf("expected empty prompt for subagent leaf, got %q", got)
	}

	// Enabled primary agent -> built-in preamble + headers + role lines.
	got := mgr.BuildSystemPromptSection(true, false)
	for _, want := range []string{
		filepath.Join(mgr.PackDir(), "skills", "poteto-mode", "SKILL.md"),
		filepath.Join(mgr.PackDir(), "agents"),
		"subagent_create",
		"provider_capabilities",
		"# defaults: 3",
		"# budget: medium (high)",
		"feature, refactoring: claude/claude-opus-5-5 effort=high",
		"swarm workers: codex/gpt-6.2-sol reasoningEffort=medium",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("BuildSystemPromptSection missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "# user comment ignored") {
		t.Fatalf("BuildSystemPromptSection should exclude plain comments:\n%s", got)
	}

	// session hook: off disables prompt injection (case-insensitive).
	for _, offSheet := range []string{
		"session hook: off\nfeature: claude/opus\n",
		"SESSION HOOK: OFF\nfeature: claude/opus\n",
		"# Session Hook: off\nfeature: claude/opus\n",
	} {
		if err := mgr.SaveModelsSheet(offSheet); err != nil {
			t.Fatal(err)
		}
		if s := mgr.BuildSystemPromptSection(true, false); s != "" {
			t.Fatalf("expected empty prompt for %q, got %q", offSheet, s)
		}
	}

	// Custom session-start.md in pack overrides built-in preamble.
	if err := mgr.SaveModelsSheet(sheet); err != nil {
		t.Fatal(err)
	}
	tarCustom, _ := buildTarGz(t, validPackEntries("", "1.1.0", "CUSTOM PACK PREAMBLE"))
	tarCustomPath := filepath.Join(t.TempDir(), "custom.tar.gz")
	if err := os.WriteFile(tarCustomPath, tarCustom, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.InstallOrUpdate(context.Background(), true, false, "", tarCustomPath); err != nil {
		t.Fatal(err)
	}
	gotCustom := mgr.BuildSystemPromptSection(true, false)
	if !strings.Contains(gotCustom, "CUSTOM PACK PREAMBLE") || !strings.Contains(gotCustom, "feature, refactoring:") {
		t.Fatalf("expected custom session-start.md + models sheet, got:\n%s", gotCustom)
	}
}

func TestUpdateCacheTTLAndForceRefresh(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		_ = json.NewEncoder(w).Encode(protocol.PstackManifest{
			Version:    fmt.Sprintf("1.%d.0", n),
			TarballURL: "/pack.tar.gz",
		})
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	dataDir := t.TempDir()
	manifestURL := srv.URL + "/manifest.json"
	mgr := NewManager(dataDir,
		WithHTTPClient(srv.Client()),
		WithNow(clock),
		WithCacheTTL(DefaultCacheTTL),
	)

	// 1st call hits network.
	st1, err := mgr.CheckUpdate(context.Background(), manifestURL, false)
	if err != nil {
		t.Fatalf("first CheckUpdate: %v", err)
	}
	if st1.LatestVersion != "1.1.0" || hits.Load() != 1 {
		t.Fatalf("first check: version=%q hits=%d", st1.LatestVersion, hits.Load())
	}

	// 2nd call within 6h hits memory cache.
	now = now.Add(3 * time.Hour)
	st2, err := mgr.CheckUpdate(context.Background(), manifestURL, false)
	if err != nil {
		t.Fatalf("cached CheckUpdate: %v", err)
	}
	if st2.LatestVersion != "1.1.0" || hits.Load() != 1 {
		t.Fatalf("expected cache hit: version=%q hits=%d", st2.LatestVersion, hits.Load())
	}

	// New Manager instance reloads persisted update-cache.json and still hits cache.
	mgrReloaded := NewManager(dataDir,
		WithHTTPClient(srv.Client()),
		WithNow(clock),
		WithCacheTTL(DefaultCacheTTL),
	)
	stReload, err := mgrReloaded.CheckUpdate(context.Background(), manifestURL, false)
	if err != nil {
		t.Fatalf("reloaded CheckUpdate: %v", err)
	}
	if stReload.LatestVersion != "1.1.0" || hits.Load() != 1 {
		t.Fatalf("expected persisted cache hit after restart: version=%q hits=%d", stReload.LatestVersion, hits.Load())
	}

	// Force bypasses cache.
	stForce, err := mgrReloaded.CheckUpdate(context.Background(), manifestURL, true)
	if err != nil {
		t.Fatalf("forced CheckUpdate: %v", err)
	}
	if stForce.LatestVersion != "1.2.0" || hits.Load() != 2 {
		t.Fatalf("expected force refresh: version=%q hits=%d", stForce.LatestVersion, hits.Load())
	}

	// Past 6h TTL triggers network refresh without force.
	now = now.Add(DefaultCacheTTL + time.Minute)
	stExpired, err := mgrReloaded.CheckUpdate(context.Background(), manifestURL, false)
	if err != nil {
		t.Fatalf("expired CheckUpdate: %v", err)
	}
	if stExpired.LatestVersion != "1.3.0" || hits.Load() != 3 {
		t.Fatalf("expected TTL refresh: version=%q hits=%d", stExpired.LatestVersion, hits.Load())
	}
}

func TestStaleDirsCleanupAndConcurrentInstalls(t *testing.T) {
	dataDir := t.TempDir()
	root := filepath.Join(dataDir, "pstack")
	// Simulate crash mid-swap: pack is absent, .prev-abc has valid skills, .stage-xyz is leftover.
	prevSkill := filepath.Join(root, ".prev-abc", "skills", "poteto-mode", "SKILL.md")
	stageLeftover := filepath.Join(root, ".stage-xyz", "partial")
	if err := os.MkdirAll(filepath.Dir(prevSkill), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(prevSkill, []byte("recovered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(stageLeftover), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stageLeftover, []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(dataDir)
	if !mgr.Status(true, false, "").Installed {
		t.Fatalf("expected .prev-abc to recover pack/ on startup")
	}
	if _, err := os.Stat(filepath.Join(root, ".stage-xyz")); !os.IsNotExist(err) {
		t.Fatalf("expected stale .stage-xyz to be removed")
	}

	// Concurrent installs + reads under -race.
	tarBytes, _ := buildTarGz(t, validPackEntries("", "1.0.0", ""))
	tarPath := filepath.Join(t.TempDir(), "pack.tar.gz")
	if err := os.WriteFile(tarPath, tarBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := mgr.InstallOrUpdate(context.Background(), true, false, "", tarPath); err != nil {
				errs <- err
			}
		}()
	}
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = mgr.Status(true, false, "")
			_ = mgr.ContentHash()
			_ = mgr.BuildSystemPromptSection(true, false)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent install error: %v", err)
	}
}

func TestInstall_AcceptsGitArchivePaxGlobalHeader(t *testing.T) {
	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)
	if err := tw.WriteHeader(&tar.Header{
		Typeflag:   tar.TypeXGlobalHeader,
		PAXRecords: map[string]string{"comment": "a4a923f85e0aeaa2e160619c4cb675d9242add15"},
	}); err != nil {
		t.Fatal(err)
	}
	for _, entry := range validPackEntries("nova-pstack-abc123/", "1.0.0", "") {
		if err := tw.WriteHeader(&tar.Header{
			Name:     entry.name,
			Typeflag: tar.TypeReg,
			Size:     int64(len(entry.body)),
			Mode:     0o644,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(entry.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatal(err)
	}

	tarPath := filepath.Join(t.TempDir(), "git-archive.tar.gz")
	if err := os.WriteFile(tarPath, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(t.TempDir())
	st, err := mgr.InstallOrUpdate(context.Background(), true, false, "", tarPath)
	if err != nil {
		t.Fatalf("expected git-archive tarball with pax_global_header to install cleanly: %v", err)
	}
	if !st.Installed || st.SkillCount < 1 {
		t.Fatalf("expected installed skills after pax_global_header tarball, got %+v", st)
	}
}

func TestRejectHTTPSDowngrade(t *testing.T) {
	if err := checkNoHTTPSDowngrade("https://example.com/manifest.json", "http://example.com/pack.tar.gz"); err == nil {
		t.Fatal("expected https->http manifest tarballUrl downgrade to fail")
	}
	if err := checkNoHTTPSDowngrade("https://example.com/manifest.json", "https://example.com/pack.tar.gz"); err != nil {
		t.Fatalf("expected https->https manifest tarballUrl to succeed: %v", err)
	}
	if err := checkNoHTTPSDowngrade("http://127.0.0.1/manifest.json", "http://127.0.0.1/pack.tar.gz"); err != nil {
		t.Fatalf("expected local http->http to succeed: %v", err)
	}
	prevReq, _ := http.NewRequest(http.MethodGet, "https://example.com/release", nil)
	nextReq, _ := http.NewRequest(http.MethodGet, "http://example.com/pack.tar.gz", nil)
	if err := rejectHTTPSDowngradeRedirect(nextReq, []*http.Request{prevReq}); err == nil {
		t.Fatal("expected https->http redirect downgrade to fail")
	}
}
