package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestDockerLiveBootstrapNovadWithSqlitecore(t *testing.T) {
	if os.Getenv("NOVA_LIVE_DOCKER_TEST") != "1" {
		t.Skip("set NOVA_LIVE_DOCKER_TEST=1 to run live Docker integration test")
	}
	adapter := NewDockerAdapter()

	probeCtx, probeCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer probeCancel()
	status, err := adapter.ValidateCredentials(probeCtx, nil)
	if err != nil || status.Valid == nil || !*status.Valid {
		t.Skipf("skipping live Docker test: local Docker socket unavailable (%v)", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	arch := adapter.detectDaemonArch(ctx, nil)
	novadPath, err := BuildOrCacheLinuxNovad(ctx, "", "", arch)
	if err != nil {
		t.Fatalf("BuildOrCacheLinuxNovad(%s): %v", arch, err)
	}
	sqlitePath, err := ResolveLinuxSqlitecore(ctx, "", arch)
	if err != nil {
		t.Fatalf("ResolveLinuxSqlitecore(%s): %v", arch, err)
	}
	t.Setenv("NOVA_LINUX_SQLITECORE_LIB", sqlitePath)

	fp, err := computeBundleFingerprintFiles(novadPath, sqlitePath)
	if err != nil {
		t.Fatalf("computeBundleFingerprintFiles: %v", err)
	}

	// Build or reuse the real v2 pre-baked base image (with git, Node, claude, codex, novad, libSqlitecore.so).
	baseTag, err := adapter.EnsureBaseImage(ctx, nil, defaultDockerImage, novadPath, sqlitePath, fp)
	if err != nil {
		t.Fatalf("DockerAdapter.EnsureBaseImage: %v", err)
	}
	if !strings.Contains(baseTag, "-"+dockerBaseEnvRecipeVersion+"-") {
		t.Fatalf("expected base image tag to contain recipe version -%s-, got %q", dockerBaseEnvRecipeVersion, baseTag)
	}
	t.Logf("using Docker v2 base image: %s", baseTag)

	containerName := fmt.Sprintf("nova-live-test-%s", randomHex(4))
	inst, err := adapter.Create(ctx, nil, protocol.SandboxCreateParams{
		Name:  containerName,
		Image: baseTag,
		Size:  "small",
	})
	if err != nil {
		t.Fatalf("DockerAdapter.Create: %v", err)
	}
	t.Cleanup(func() {
		delCtx, delCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer delCancel()
		_ = adapter.Delete(delCtx, nil, inst.ID)
	})

	if inst.Arch != "amd64" && inst.Arch != "arm64" {
		t.Fatalf("expected DockerAdapter.Get to resolve real CPU arch (amd64/arm64), got %q", inst.Arch)
	}

	ep, err := BootstrapNovad(ctx, adapter, nil, inst, novadPath, "live-test-token-"+randomHex(6), DefaultNovadPort)
	if err != nil {
		t.Fatalf("BootstrapNovad live Docker container: %v", err)
	}

	// Verify /healthz returns 200 OK (proving SQLite store opened cleanly with libSqlitecore.so).
	healthURL := strings.TrimRight(ep.HTTPURL, "/") + "/healthz"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, healthURL, nil)
	if err != nil {
		t.Fatalf("build /healthz request: %v", err)
	}
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", healthURL, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s returned status %d: %s", healthURL, resp.StatusCode, string(body))
	}
	var health protocol.HealthStatus
	if err := json.Unmarshal(body, &health); err != nil {
		t.Fatalf("decode /healthz JSON %q: %v", string(body), err)
	}
	if !health.Ready {
		t.Fatalf("expected /healthz ready=true, got %+v", health)
	}

	// Verify .novad-version and libSqlitecore.so are installed alongside novad.
	checkRes, err := adapter.Exec(ctx, nil, inst.ID, protocol.SandboxExecParams{
		Command:        `test -x "$HOME/.local/bin/novad" && test -f "$HOME/.local/bin/libSqlitecore.so" && test -s "$HOME/.local/bin/.novad-version"`,
		TimeoutSeconds: 10,
	})
	if err != nil || checkRes.ExitCode != 0 {
		t.Fatalf("expected novad bundle files inside container: res=%+v err=%v", checkRes, err)
	}

	// Verify git, claude, and codex CLIs are installed and runnable inside the v2 container.
	for _, tc := range []struct {
		name string
		cmd  string
	}{
		{name: "git", cmd: `export PATH="$HOME/.local/bin:/usr/local/bin:/usr/bin:/bin:$PATH"; git --version`},
		{name: "claude", cmd: `export PATH="$HOME/.local/bin:/usr/local/bin:/usr/bin:/bin:$PATH"; claude --version`},
		{name: "codex", cmd: `export PATH="$HOME/.local/bin:/usr/local/bin:/usr/bin:/bin:$PATH"; codex --version`},
	} {
		res, err := adapter.Exec(ctx, nil, inst.ID, protocol.SandboxExecParams{
			Command:        tc.cmd,
			TimeoutSeconds: 20,
		})
		if err != nil || res.ExitCode != 0 || strings.TrimSpace(res.Stdout) == "" {
			t.Fatalf("%s --version failed inside v2 container: exit=%d stdout=%q stderr=%q err=%v",
				tc.name, res.ExitCode, strings.TrimSpace(res.Stdout), strings.TrimSpace(res.Stderr), err)
		}
		t.Logf("%s version inside container: %s", tc.name, strings.TrimSpace(res.Stdout))
	}
}
