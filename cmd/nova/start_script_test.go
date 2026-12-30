package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"glitched-nova/internal/testscript"
)

func TestStartScriptAutoRebuildAndDaemonRestart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("start.sh requires bash")
	}

	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	startSrc, err := os.ReadFile(filepath.Join(repoRoot, "scripts", "start.sh"))
	if err != nil {
		t.Fatalf("read scripts/start.sh: %v", err)
	}
	fpSrc, err := os.ReadFile(filepath.Join(repoRoot, "scripts", "build-fingerprint.sh"))
	if err != nil {
		t.Fatalf("read scripts/build-fingerprint.sh: %v", err)
	}

	tmp := t.TempDir()
	work := filepath.Join(tmp, "repo")
	dataDir := filepath.Join(tmp, "data")
	buildLog := filepath.Join(tmp, "builds.log")
	stopLog := filepath.Join(tmp, "stops.log")

	mustWrite := func(rel, content string, mode os.FileMode) {
		t.Helper()
		full := filepath.Join(work, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if mode&0o100 != 0 {
			testscript.Write(t, full, content)
		} else if err := os.WriteFile(full, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite("scripts/start.sh", string(startSrc), 0o755)
	mustWrite("scripts/build-fingerprint.sh", string(fpSrc), 0o755)
	mustWrite("cmd/nova/main.go", "package main\nfunc main() {}\n", 0o644)
	mustWrite("internal/app.go", "package internal\n", 0o644)
	mustWrite("resources/icon.txt", "v1\n", 0o644)
	mustWrite("go.mod", "module example.com/test\n", 0o644)
	mustWrite("go.sum", "", 0o644)
	mustWrite("mygo.json", "{}\n", 0o644)
	mustWrite("README.md", "# Test\n", 0o644)

	stubBuild := `#!/usr/bin/env bash
set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd -P)"
APP_BUNDLE="${REPO_ROOT}/build/darwin-arm64/Glitched Nova.app"
BIN="${APP_BUNDLE}/Contents/MacOS/Glitched Nova"
RES="${APP_BUNDLE}/Contents/Resources"
source "${SCRIPT_DIR}/build-fingerprint.sh"
mkdir -p "$(dirname "${BIN}")" "${RES}"
BUILD_STAMP="$(nova_repo_build_fingerprint "${REPO_ROOT}")"
printf '%s\n' "${BUILD_STAMP}" >"${RES}/.build-stamp"
printf 'build:%s\n' "${BUILD_STAMP}" >>"${TEST_BUILD_LOG}"
cat >"${BIN}" <<EOF
#!/usr/bin/env bash
# stamp=${BUILD_STAMP}
set -euo pipefail
cmd="\${1:-}"
shift || true
data_dir=""
while [[ \$# -gt 0 ]]; do
  case "\$1" in
    --data-dir) data_dir="\$2"; shift 2 ;;
    *) shift ;;
  esac
done
case "\${cmd}" in
  status)
    [[ -f "\${data_dir}/daemon.json" ]] || exit 1
    cat "\${data_dir}/daemon.json"
    ;;
  stop)
    printf 'stop\n' >>"\${TEST_STOP_LOG}"
    if [[ -f "\${data_dir}/daemon.pid" ]]; then
      kill "\$(cat "\${data_dir}/daemon.pid")" 2>/dev/null || true
      rm -f "\${data_dir}/daemon.pid"
    fi
    rm -f "\${data_dir}/daemon.json"
    ;;
  daemon)
    mkdir -p "\${data_dir}"
    printf '%d\n' "\$\$" >"\${data_dir}/daemon.pid"
    bin_sha="\$(shasum -a 256 "\$0" | awk '{print tolower(\$1)}')"
    printf '{"pid":%d,"httpUrl":"http://127.0.0.1:28480","port":28480,"buildId":"bin-%s"}\n' "\$\$" "\${bin_sha:0:16}" >"\${data_dir}/daemon.json"
    trap 'exit 0' TERM INT
    sleep 30 &
    wait \$!
    ;;
esac
EOF
chmod 0755 "${BIN}"
`
	mustWrite("scripts/build-macos.sh", stubBuild, 0o755)

	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", work}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-b", "main")
	runGit("add", ".")
	runGit("commit", "-m", "initial")

	runStart := func(args ...string) string {
		t.Helper()
		fullArgs := append([]string{filepath.Join(work, "scripts", "start.sh"), "--hub-only", "--data-dir", dataDir}, args...)
		cmd := exec.Command("bash", fullArgs...)
		cmd.Dir = work
		cmd.Env = append(os.Environ(),
			"TEST_BUILD_LOG="+buildLog,
			"TEST_STOP_LOG="+stopLog,
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("start.sh %v failed: %v\n%s", args, err, out)
		}
		return string(out)
	}
	countLines := func(path string) int {
		b, err := os.ReadFile(path)
		if err != nil {
			return 0
		}
		s := strings.TrimSpace(string(b))
		if s == "" {
			return 0
		}
		return len(strings.Split(s, "\n"))
	}

	t.Cleanup(func() {
		if b, err := os.ReadFile(filepath.Join(dataDir, "daemon.pid")); err == nil {
			_ = exec.Command("kill", strings.TrimSpace(string(b))).Run()
		}
	})

	// 1. Missing binary triggers initial build.
	out := runStart()
	if got := countLines(buildLog); got != 1 {
		t.Fatalf("expected 1 build on missing binary, got %d\n%s", got, out)
	}

	// 2. Unchanged repo skips rebuild and keeps running daemon.
	out = runStart()
	if got := countLines(buildLog); got != 1 {
		t.Fatalf("expected unchanged repo to skip build, got %d\n%s", got, out)
	}
	if !strings.Contains(out, "up to date") {
		t.Fatalf("expected up-to-date message, got:\n%s", out)
	}
	if got := countLines(stopLog); got != 0 {
		t.Fatalf("expected no daemon restart when up to date, got %d", got)
	}

	// 3. Docs-only change outside build inputs skips rebuild.
	mustWrite("README.md", "# Updated docs\n", 0o644)
	out = runStart()
	if got := countLines(buildLog); got != 1 {
		t.Fatalf("expected docs-only change to skip build, got %d\n%s", got, out)
	}

	// 4. Tracked source edit triggers auto-rebuild and restarts stale daemon.
	mustWrite("cmd/nova/main.go", "package main\nfunc main() { println(1) }\n", 0o644)
	out = runStart()
	if got := countLines(buildLog); got != 2 {
		t.Fatalf("expected tracked source edit to rebuild, got %d\n%s", got, out)
	}
	if got := countLines(stopLog); got != 1 {
		t.Fatalf("expected stale daemon restart after rebuild, got %d\n%s", got, out)
	}

	// 5. Untracked Go file under internal/ triggers auto-rebuild.
	mustWrite("internal/new_feature.go", "package internal\nvar X = 1\n", 0o644)
	out = runStart()
	if got := countLines(buildLog); got != 3 {
		t.Fatalf("expected untracked source file to rebuild, got %d\n%s", got, out)
	}

	// 6. --no-build skips rebuild even when sources changed.
	mustWrite("internal/new_feature.go", "package internal\nvar X = 2\n", 0o644)
	out = runStart("--no-build")
	if got := countLines(buildLog); got != 3 {
		t.Fatalf("expected --no-build to skip rebuild, got %d\n%s", got, out)
	}

	// 7. Clean commit change rebuilds; --build forces rebuild even when clean.
	runGit("add", ".")
	runGit("commit", "-m", "feat: new feature")
	out = runStart()
	if got := countLines(buildLog); got != 4 {
		t.Fatalf("expected committed source change to rebuild, got %d\n%s", got, out)
	}
	out = runStart("--build")
	if got := countLines(buildLog); got != 5 {
		t.Fatalf("expected --build to force rebuild, got %d\n%s", got, out)
	}

	// Clean up stub daemon file.
	_ = runStart("--stop")
}
