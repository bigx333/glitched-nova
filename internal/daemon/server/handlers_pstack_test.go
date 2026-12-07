package server_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/pstack"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/daemon/skills"
	"glitched-nova/internal/protocol"
)

func buildPstackTarball(t *testing.T, files map[string]string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		hdr := &tar.Header{
			Name: name,
			Mode: 0o644,
			Size: int64(len(content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar WriteHeader %s: %v", name, err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatalf("tar Write %s: %v", name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar Close: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip Close: %v", err)
	}
	raw := buf.Bytes()
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func TestServer_PstackRPCsSkillListContextPreviewAndProviderCapabilities(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	tmp := t.TempDir()
	dataDir := filepath.Join(tmp, "data")
	projDir := filepath.Join(tmp, "proj")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Pre-populate a user skill in <dataDir>/skills that shadows a pstack skill of the same name.
	shadowDir := filepath.Join(dataDir, "skills", "shared-skill")
	if err := os.MkdirAll(shadowDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shadowDir, "SKILL.md"), []byte("---\nname: shared-skill\ndescription: user override\n---\n\nUser body.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Build local .tar.gz bundle (v1.0.0) and an HTTP manifest/tarball server for v1.1.0 updates.
	v1Files := map[string]string{
		"manifest.json":                          `{"version":"1.0.0","upstreamSha":"sha-v1","minNovaVersion":"0.1.0"}`,
		"session-start.md":                       "## Managed Pstack v1\nFollow poteto-mode.",
		"skills/poteto-mode/SKILL.md":            "---\nname: poteto-mode\ndescription: Entry workflow\n---\n\nEntry body v1.\n",
		"skills/principle-leaf/SKILL.md":         "---\nname: principle-leaf\ndescription: Leaf principle\ndisable-model-invocation: true\n---\n\nLeaf body.\n",
		"skills/shared-skill/SKILL.md":           "---\nname: shared-skill\ndescription: pstack shadowed\n---\n\nShadowed pstack body.\n",
		"agents/poteto-agent.md":                 "# Poteto agent persona\n",
	}
	v1Bytes, _ := buildPstackTarball(t, v1Files)
	localTarball := filepath.Join(tmp, "pstack-v1.tar.gz")
	if err := os.WriteFile(localTarball, v1Bytes, 0o644); err != nil {
		t.Fatal(err)
	}

	v2Files := map[string]string{
		"manifest.json":               `{"version":"1.1.0","upstreamSha":"sha-v2","minNovaVersion":"0.1.0"}`,
		"session-start.md":            "## Managed Pstack v2\nUpdated preamble.",
		"skills/poteto-mode/SKILL.md": "---\nname: poteto-mode\ndescription: Entry workflow v2\n---\n\nEntry body v2.\n",
	}
	v2Bytes, v2SHA := buildPstackTarball(t, v2Files)

	var serveV2 atomic.Bool
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			w.Header().Set("Content-Type", "application/json")
			if serveV2.Load() {
				_ = json.NewEncoder(w).Encode(protocol.PstackManifest{
					Version:        "1.1.0",
					UpstreamSHA:    "sha-v2",
					MinNovaVersion: "0.1.0",
					TarballURL:     "/pstack-v2.tar.gz",
					SHA256:         v2SHA,
				})
				return
			}
			_ = json.NewEncoder(w).Encode(protocol.PstackManifest{
				Version:        "1.0.0",
				UpstreamSHA:    "sha-v1",
				MinNovaVersion: "0.1.0",
				TarballURL:     "/pstack-v1.tar.gz",
			})
		case "/pstack-v2.tar.gz":
			w.Header().Set("Content-Type", "application/gzip")
			_, _ = w.Write(v2Bytes)
		case "/pstack-v1.tar.gz":
			w.Header().Set("Content-Type", "application/gzip")
			_, _ = w.Write(v1Bytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer httpSrv.Close()

	mockAdapter := provider.NewMockAdapter()
	reg := provider.NewRegistry(mockAdapter)
	pstackMgr := pstack.NewManager(
		dataDir,
		pstack.WithNovaVersion("1.0.0"),
		pstack.WithHTTPClient(httpSrv.Client()),
		pstack.WithCacheTTL(10*time.Millisecond),
	)

	srv, err := server.New(server.Config{
		DataDir:                      dataDir,
		Version:                      "1.0.0",
		ListenAddr:                   "127.0.0.1:0",
		Registry:                     reg,
		Pstack:                       pstackMgr,
		SkipLock:                     true,
		SkipWriteFiles:               true,
		DisableCLIUpdateChecker:      true,
		PstackAutoUpdateInitialDelay: 40 * time.Millisecond,
		PstackAutoUpdateInterval:     40 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	defer srv.Shutdown(context.Background())

	fullCli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	agentCli := newConnectedClient(t, srv, srv.Tokens().Agent, protocol.ScopeAgent)

	// 1. Initial pstack.status reports uninstalled and disabled.
	var st protocol.PstackStatus
	if err := fullCli.Call(ctx, protocol.MethodPstackStatus, nil, &st); err != nil {
		t.Fatalf("pstack.status: %v", err)
	}
	if st.Installed || st.Enabled {
		t.Fatalf("expected uninstalled & disabled initially, got %+v", st)
	}

	// 2. ScopeAgent can call provider.capabilities and pstack.status, but NOT mutating pstack RPCs.
	var agentCaps protocol.ProviderCapabilitiesResult
	if err := agentCli.Call(ctx, protocol.MethodProviderCapabilities, protocol.ProviderCapabilitiesParams{}, &agentCaps); err != nil {
		t.Fatalf("ScopeAgent provider.capabilities: %v", err)
	}
	if len(agentCaps.Providers) != 1 || agentCaps.Providers[0].ID != mockAdapter.DriverID() {
		t.Fatalf("unexpected provider.capabilities result: %+v", agentCaps.Providers)
	}
	p0 := agentCaps.Providers[0]
	if !p0.Available || !p0.Authenticated || len(p0.Models) == 0 || !p0.Capabilities.Streaming {
		t.Fatalf("expected populated capabilities summary, got %+v", p0)
	}
	var refreshedCaps protocol.ProviderCapabilitiesResult
	if err := fullCli.Call(ctx, protocol.MethodProviderCapabilities, protocol.ProviderCapabilitiesParams{Refresh: true}, &refreshedCaps); err != nil {
		t.Fatalf("provider.capabilities(refresh=true): %v", err)
	}
	if len(refreshedCaps.Providers) != 1 || len(refreshedCaps.Providers[0].Models) == 0 {
		t.Fatalf("unexpected refreshed provider.capabilities: %+v", refreshedCaps.Providers)
	}

	var agentSt protocol.PstackStatus
	if err := agentCli.Call(ctx, protocol.MethodPstackStatus, nil, &agentSt); err != nil {
		t.Fatalf("ScopeAgent pstack.status: %v", err)
	}
	for _, forbidden := range []struct {
		method string
		params any
	}{
		{protocol.MethodPstackInstall, protocol.PstackInstallParams{Source: localTarball}},
		{protocol.MethodPstackSetConfig, protocol.PstackSetConfigParams{}},
		{protocol.MethodPstackSaveModels, protocol.PstackSaveModelsParams{Content: "test"}},
		{protocol.MethodPstackUninstall, protocol.PstackUninstallParams{}},
	} {
		var discard json.RawMessage
		if err := agentCli.Call(ctx, forbidden.method, forbidden.params, &discard); err == nil {
			t.Fatalf("expected ScopeAgent to be denied for %s", forbidden.method)
		}
	}

	// 3. Install pstack from local .tar.gz tarball.
	var installedSt protocol.PstackStatus
	if err := fullCli.Call(ctx, protocol.MethodPstackInstall, protocol.PstackInstallParams{Source: localTarball}, &installedSt); err != nil {
		t.Fatalf("pstack.install(local tarball): %v", err)
	}
	if !installedSt.Installed || installedSt.InstalledVersion != "1.0.0" || installedSt.SkillCount != 3 || !installedSt.Compatible {
		t.Fatalf("unexpected installed status: %+v", installedSt)
	}

	// Create a project and thread to inspect BuildContextPreview via thread.contextPreview.
	proj, err := fullCli.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "App", RootPath: projDir})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}
	thread, err := fullCli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID:  proj.ID,
		Title:      "Main",
		ProviderID: mockAdapter.DriverID(),
		ModelID:    "mock-fast",
	})
	if err != nil {
		t.Fatalf("ThreadCreate: %v", err)
	}

	// While PstackEnabled=false, skill.list MUST NOT return pstack skills and contextPreview MUST NOT include pstack preamble.
	listDisabled, err := fullCli.SkillList(ctx, protocol.SkillListParams{ProjectID: proj.ID})
	if err != nil {
		t.Fatalf("SkillList(disabled): %v", err)
	}
	for _, sk := range listDisabled.Skills {
		if sk.Scope == "pstack" || sk.Name == "poteto-mode" {
			t.Fatalf("unexpected pstack skill while disabled: %+v", sk)
		}
	}
	var previewDisabled protocol.ThreadContextPreviewResult
	if err := fullCli.Call(ctx, protocol.MethodThreadContextPreview, protocol.IDParams{ID: thread.ID}, &previewDisabled); err != nil {
		t.Fatalf("contextPreview(disabled): %v", err)
	}
	if strings.Contains(previewDisabled.SystemPrompt, "Managed Pstack v1") {
		t.Fatalf("unexpected pstack preamble while disabled")
	}

	// 4. Enable pstack via pstack.setConfig -> skill.list + contextPreview reflect pstack, shadowing respected.
	enabled := true
	manifestURL := httpSrv.URL + "/manifest.json"
	var cfgSt protocol.PstackStatus
	if err := fullCli.Call(ctx, protocol.MethodPstackSetConfig, protocol.PstackSetConfigParams{
		Enabled: &enabled,
		Repo:    &manifestURL,
	}, &cfgSt); err != nil {
		t.Fatalf("pstack.setConfig(enable): %v", err)
	}
	if !cfgSt.Enabled || cfgSt.Repo != manifestURL {
		t.Fatalf("unexpected config status: %+v", cfgSt)
	}

	listEnabled, err := fullCli.SkillList(ctx, protocol.SkillListParams{ProjectID: proj.ID})
	if err != nil {
		t.Fatalf("SkillList(enabled): %v", err)
	}
	byName := make(map[string]protocol.Skill, len(listEnabled.Skills))
	for _, sk := range listEnabled.Skills {
		byName[sk.Name] = sk
	}
	if sk, ok := byName["poteto-mode"]; !ok || sk.Scope != "pstack" || !sk.Enabled || sk.DisableModelInvocation {
		t.Fatalf("expected poteto-mode in pstack scope, got ok=%v sk=%+v", ok, sk)
	}
	if sk, ok := byName["principle-leaf"]; !ok || sk.Scope != "pstack" || !sk.Enabled || !sk.DisableModelInvocation {
		t.Fatalf("expected principle-leaf with DisableModelInvocation=true, got ok=%v sk=%+v", ok, sk)
	}
	if sk, ok := byName["shared-skill"]; !ok || sk.Scope == "pstack" || sk.Description != "user override" {
		t.Fatalf("expected shared-skill to remain shadowed by user override, got ok=%v sk=%+v", ok, sk)
	}

	var previewEnabled protocol.ThreadContextPreviewResult
	if err := fullCli.Call(ctx, protocol.MethodThreadContextPreview, protocol.IDParams{ID: thread.ID}, &previewEnabled); err != nil {
		t.Fatalf("contextPreview(enabled): %v", err)
	}
	if !strings.Contains(previewEnabled.SystemPrompt, "Managed Pstack v1") {
		t.Fatalf("expected pstack preamble in contextPreview when enabled, got:\n%s", previewEnabled.SystemPrompt)
	}

	// Stage a dummy overlay and verify disabling pstack clears overlays and hides pstack skills/prompt.
	dummyOverlay := filepath.Join(skills.OverlayRunsDir(dataDir), "dummy-overlay")
	if err := os.MkdirAll(dummyOverlay, 0o755); err != nil {
		t.Fatal(err)
	}
	disabled := false
	if err := fullCli.Call(ctx, protocol.MethodPstackSetConfig, protocol.PstackSetConfigParams{Enabled: &disabled}, &cfgSt); err != nil {
		t.Fatalf("pstack.setConfig(disable): %v", err)
	}
	if cfgSt.Enabled {
		t.Fatalf("expected Enabled=false")
	}
	if _, err := os.Stat(skills.OverlayRunsDir(dataDir)); !os.IsNotExist(err) {
		t.Fatalf("expected ClearOverlays when toggling PstackEnabled, stat err=%v", err)
	}
	listReDisabled, err := fullCli.SkillList(ctx, protocol.SkillListParams{ProjectID: proj.ID})
	if err != nil {
		t.Fatalf("SkillList(re-disabled): %v", err)
	}
	for _, sk := range listReDisabled.Skills {
		if sk.Scope == "pstack" {
			t.Fatalf("unexpected pstack skill after disable: %+v", sk)
		}
	}

	// 5. Re-enable and test pstack.saveModels.
	if err := fullCli.Call(ctx, protocol.MethodPstackSetConfig, protocol.PstackSetConfigParams{Enabled: &enabled}, &cfgSt); err != nil {
		t.Fatalf("pstack.setConfig(re-enable): %v", err)
	}
	customSheet := "# defaults: 3\nfeature, refactoring: claude/claude-opus-4-6 effort=high\n"
	var modelsSt protocol.PstackStatus
	if err := fullCli.Call(ctx, protocol.MethodPstackSaveModels, protocol.PstackSaveModelsParams{Content: customSheet}, &modelsSt); err != nil {
		t.Fatalf("pstack.saveModels: %v", err)
	}
	if modelsSt.ModelsSheet != customSheet {
		t.Fatalf("expected updated models sheet, got %q", modelsSt.ModelsSheet)
	}
	var previewWithSheet protocol.ThreadContextPreviewResult
	if err := fullCli.Call(ctx, protocol.MethodThreadContextPreview, protocol.IDParams{ID: thread.ID}, &previewWithSheet); err != nil {
		t.Fatalf("contextPreview(models sheet): %v", err)
	}
	if !strings.Contains(previewWithSheet.SystemPrompt, "claude/claude-opus-4-6 effort=high") {
		t.Fatalf("expected saved models sheet in contextPreview, got:\n%s", previewWithSheet.SystemPrompt)
	}

	// 6. Publish v1.1.0 on httptest server -> pstack.checkUpdate detects it, and background auto-updater installs it.
	serveV2.Store(true)
	var chkSt protocol.PstackStatus
	if err := fullCli.Call(ctx, protocol.MethodPstackCheckUpdate, protocol.PstackCheckUpdateParams{Force: true}, &chkSt); err != nil {
		t.Fatalf("pstack.checkUpdate: %v", err)
	}
	if !chkSt.UpdateAvailable || chkSt.LatestVersion != "1.1.0" || !chkSt.Compatible || !chkSt.Enabled {
		t.Fatalf("unexpected checkUpdate status: %+v", chkSt)
	}

	autoUpd := true
	if err := fullCli.Call(ctx, protocol.MethodPstackSetConfig, protocol.PstackSetConfigParams{AutoUpdate: &autoUpd}, &cfgSt); err != nil {
		t.Fatalf("pstack.setConfig(autoUpdate=true): %v", err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		var cur protocol.PstackStatus
		if err := fullCli.Call(ctx, protocol.MethodPstackStatus, nil, &cur); err == nil && cur.InstalledVersion == "1.1.0" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	var postAuto protocol.PstackStatus
	if err := fullCli.Call(ctx, protocol.MethodPstackStatus, nil, &postAuto); err != nil {
		t.Fatalf("pstack.status(post-auto): %v", err)
	}
	if postAuto.InstalledVersion != "1.1.0" || postAuto.UpdateAvailable {
		t.Fatalf("expected background auto-updater to install v1.1.0, got %+v", postAuto)
	}

	// 7. pstack.uninstall preserves models.md by default, and deletes it when removeModels=true.
	var uninstKeep protocol.PstackStatus
	if err := fullCli.Call(ctx, protocol.MethodPstackUninstall, protocol.PstackUninstallParams{RemoveModels: false}, &uninstKeep); err != nil {
		t.Fatalf("pstack.uninstall(keep models): %v", err)
	}
	if uninstKeep.Installed || uninstKeep.ModelsSheet != customSheet {
		t.Fatalf("expected uninstalled with models preserved, got %+v", uninstKeep)
	}

	var uninstAll protocol.PstackStatus
	if err := fullCli.Call(ctx, protocol.MethodPstackUninstall, protocol.PstackUninstallParams{RemoveModels: true}, &uninstAll); err != nil {
		t.Fatalf("pstack.uninstall(removeModels): %v", err)
	}
	if uninstAll.Installed || uninstAll.ModelsSheet != "" {
		t.Fatalf("expected uninstalled with models removed, got %+v", uninstAll)
	}
}
