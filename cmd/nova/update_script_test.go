package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/egoist/mygo/ffi"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
)

// envTestApp makes the test binary an app that is open until it is told to quit.
const envTestApp = "NOVA_TEST_IS_APP"

func init() {
	if os.Getenv(envTestApp) != "" {
		time.Sleep(5 * time.Minute)
		os.Exit(1)
	}
}

// The hub in this test is a real novad, which takes the same commands as nova.
func TestUpdateScript(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"git", "lsof", "curl", "sqlite3", "bash"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is missing", tool)
		}
	}
	novad := filepath.Join(t.TempDir(), "novad")
	if out, err := exec.Command("go", "build", "-buildvcs=false", "-o", novad, "../novad").CombinedOutput(); err != nil {
		t.Fatalf("build novad: %v\n%s", err, out)
	}
	// It finds SQLite beside itself, and in an app only there: an app downloads nothing.
	lib := sqliteLibrary(t)
	raw, err := os.ReadFile(lib)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(novad), filepath.Base(lib)), raw, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Run("updates", func(t *testing.T) { testUpdates(t, novad) })
	t.Run("goes back", func(t *testing.T) { testGoesBack(t, novad) })
	t.Run("changes nothing", func(t *testing.T) { testChangesNothing(t, novad) })
}

// sqliteLibrary returns the file that MyGo builds into apps, and downloads it if
// need be.
func sqliteLibrary(t *testing.T) string {
	t.Helper()
	dir, err := exec.Command("go", "list", "-f", "{{.Dir}}", "github.com/egoist/mygo/plugins/sqlite/internal/sqlitecore").Output()
	if err != nil {
		t.Fatalf("find the SQLite library: %v", err)
	}
	manifest, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "mygo-plugin.json"))
	if err != nil {
		t.Fatal(err)
	}
	path, err := ffi.New("Sqlitecore", manifest).Path()
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// stubBuildMacOS makes an app whose version differs with the commit. The file
// cmd/kind says how it behaves.
const stubBuildMacOS = `#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
source scripts/build-fingerprint.sh
kind="$(cat cmd/kind)"
[[ "$kind" != broken ]] || { echo "does not compile" >&2; exit 1; }
app="build/darwin-arm64/Glitched Nova.app/Contents"
mkdir -p "$app/MacOS" "$app/Resources"
bin="$app/MacOS/Glitched Nova"
rm -f "$bin"
cp "$(dirname "$TEST_NOVAD")"/libSqlitecore.* "$app/Resources/"
if [[ "$kind" == good* ]]; then
  { cat "$TEST_NOVAD"; echo "$kind"; } >"$bin"
else
  cat >"$bin" <<EOF
#!/usr/bin/env bash
if [[ "\$1" == daemon ]]; then
  sqlite3 "$TEST_DATA/nova.sqlite" 'CREATE TABLE IF NOT EXISTS half_migrated (x)'
  [[ $kind == exits ]] && exit 1
  [[ $kind == crashes && ! -e "$TEST_DATA/crashed" ]] && {
    touch "$TEST_DATA/crashed"
    echo "novad listening on x (pid=\$\$)"
    exit 1
  }
  [[ $kind == crashes ]] && exec "$TEST_NOVAD" "\$@"
  [[ $kind == loses ]] && { "$TEST_NOVAD" "\$@" >/dev/null 2>&1 & }
  exec sleep 300
fi
exec "$TEST_NOVAD" "\$@"
EOF
fi
chmod +x "$bin"
echo "$kind amd64" >"$app/Resources/novad-linux-amd64"
echo "$kind arm64" >"$app/Resources/novad-linux-arm64"
nova_repo_build_fingerprint "$PWD" >"$app/Resources/.build-stamp"
`

type updateTest struct {
	*testing.T
	origin, clone, data, bin string
	env                      []string
	port                     int
}

func newUpdateTest(t *testing.T, novad string) *updateTest {
	t.Helper()
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	u := &updateTest{T: t, origin: filepath.Join(tmp, "origin"), clone: filepath.Join(tmp, "my clone"), data: filepath.Join(tmp, "data")}
	u.bin = filepath.Join(u.clone, "build", "darwin-arm64", "Glitched Nova.app", "Contents", "MacOS", "Glitched Nova")
	for _, e := range os.Environ() {
		if name, _, _ := strings.Cut(e, "="); !strings.HasPrefix(name, "NOVA_") && !strings.HasPrefix(name, "GIT_") {
			u.env = append(u.env, e)
		}
	}
	u.env = append(u.env, "HOME="+tmp, "TEST_NOVAD="+novad, "TEST_DATA="+u.data, "NOVA_UPDATE_WAIT=30",
		"GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@example.com")

	if err := os.MkdirAll(filepath.Join(u.origin, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"start.sh", "update.sh", "build-fingerprint.sh"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", name))
		if err != nil {
			t.Fatal(err)
		}
		testscript.Write(t, filepath.Join(u.origin, "scripts", name), string(raw))
	}
	testscript.Write(t, filepath.Join(u.origin, "scripts", "build-macos.sh"), stubBuildMacOS)
	u.write(filepath.Join(u.origin, ".gitignore"), "/build/\n*.local\n")
	u.git(u.origin, "init", "-q", "-b", "main")
	u.release("good 1")
	u.git(tmp, "clone", "-q", "--single-branch", u.origin, u.clone)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	u.port = ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	t.Cleanup(func() {
		_, _ = u.run("start.sh", "--data-dir", u.data, "--stop")
		_ = exec.Command(novad, "stop", "--data-dir", u.data).Run()
		// The app that the script opens is a novad here, which waits for its turn.
		for range 50 {
			if exec.Command("pkill", "-KILL", "-f", u.bin).Run() != nil {
				return // none is left
			}
			time.Sleep(50 * time.Millisecond)
		}
	})
	if out, err := u.run("start.sh", "--hub-only", "--data-dir", u.data, "--remote", "--listen", fmt.Sprintf("127.0.0.1:%d", u.port)); err != nil {
		t.Fatalf("start.sh: %v\n%s", err, out)
	}
	u.sql("CREATE TABLE marker (x); INSERT INTO marker VALUES ('mine')")
	return u
}

func (u *updateTest) write(path, content string) {
	u.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		u.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		u.Fatal(err)
	}
}

func (u *updateTest) git(dir string, args ...string) string {
	u.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = u.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		u.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// release makes a version the tested one.
func (u *updateTest) release(kind string) {
	u.Helper()
	u.write(filepath.Join(u.origin, "cmd", "kind"), kind)
	u.git(u.origin, "add", "-A")
	u.git(u.origin, "commit", "-q", "-m", kind)
	u.git(u.origin, "branch", "-f", "stable")
}

func (u *updateTest) command(script string, args ...string) *exec.Cmd {
	cmd := exec.Command("bash", append([]string{filepath.Join(u.clone, "scripts", script)}, args...)...)
	cmd.Dir, cmd.Env = u.clone, u.env
	cmd.WaitDelay = 5 * time.Second // the hub may have inherited the output
	return cmd
}

func (u *updateTest) run(script string, args ...string) (string, error) {
	out, err := u.command(script, args...).CombinedOutput()
	return string(out), err
}

func (u *updateTest) update(args ...string) (string, error) {
	return u.run("update.sh", append([]string{"--data-dir", u.data}, args...)...)
}

func (u *updateTest) sql(query string) string {
	u.Helper()
	out, err := exec.Command("sqlite3", "-cmd", ".timeout 5000", filepath.Join(u.data, "nova.sqlite"), query).CombinedOutput()
	if err != nil {
		u.Fatalf("sqlite3 %s: %v\n%s", query, err, out)
	}
	return strings.TrimSpace(string(out))
}

// hub is what answers at the address that the user gave.
func (u *updateTest) hub() (h protocol.HealthStatus) {
	u.Helper()
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/healthz", u.port))
	if err != nil {
		u.Fatalf("no hub answers: %v", err)
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(&h); err != nil || !h.Ready {
		u.Fatalf("health %+v, err %v", h, err)
	}
	return h
}

func (u *updateTest) backups() (names []string) {
	entries, _ := os.ReadDir(filepath.Join(u.data, "backups"))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func lastLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return lines[len(lines)-1]
}

func testUpdates(t *testing.T, novad string) {
	t.Parallel()
	u := newUpdateTest(t, novad)
	before := u.hub()
	options, err := os.ReadFile(filepath.Join(u.data, "start-options"))
	if err != nil {
		t.Fatal(err)
	}
	for _, old := range []string{"20200101T000000Z-aaa", "20200102T000000Z-bbb", "mine"} {
		u.write(filepath.Join(u.data, "backups", old, "nova.sqlite"), "")
	}
	u.write(filepath.Join(u.clone, "notes.txt"), "mine")
	u.sql(`INSERT INTO hosts (id, name, kind, sandbox_json, build_id, created_at, updated_at)
		VALUES ('old', 'old', 'sandbox', '{"providerId":"none","sandboxId":"x","sandboxState":"running"}', 'bin-old', 1, 1)`)
	app := exec.Command(os.Args[0])
	app.Args = []string{u.bin, "--data-dir", u.data}
	app.Env = append(os.Environ(), envTestApp+"=1")
	other := exec.Command(os.Args[0])
	other.Args = []string{u.bin, "--data-dir", u.data + "-other"}
	other.Env = app.Env
	for _, cmd := range []*exec.Cmd{app, other} {
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill() })
	}
	appEnded := make(chan error, 1)
	go func() { appEnded <- app.Wait() }()

	u.release("good 2")
	// Ctrl-C and a terminal that closes while the hub is stopped come too late.
	cmd := u.command("update.sh", "--data-dir", u.data)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	term, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var out string
	for lines := bufio.NewScanner(term); !strings.Contains(out, "Stopping the hub") && lines.Scan(); {
		out += lines.Text() + "\n"
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGINT)
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGHUP)
	_ = term.Close()
	_ = cmd.Wait()
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(u.clone, "build", "update.lock")); err != nil {
			break
		}
	}
	raw, _ := os.ReadFile(filepath.Join(u.clone, "build", "update.log"))
	out += string(raw)
	if !strings.Contains(lastLine(out), "Nova now runs "+u.git(u.origin, "rev-parse", "--short", "stable")) {
		t.Fatalf("update:\n%s", out)
	}
	after := u.hub()
	if after.PID == before.PID || after.BuildID == before.BuildID {
		t.Errorf("the hub is still %+v", after)
	}
	if now, _ := os.ReadFile(filepath.Join(u.data, "start-options")); string(now) != strings.Replace(string(options), fmt.Sprint(before.PID), fmt.Sprint(after.PID), 1) || !strings.Contains(string(now), "--remote\n--listen\n") {
		t.Errorf("start options were %q and are %q", options, now)
	}
	if got := u.sql("SELECT x FROM marker"); got != "mine" {
		t.Errorf("the database has %q", got)
	}
	if got := u.backups(); len(got) != 3 || got[0] != "20200102T000000Z-bbb" || got[2] != "mine" {
		t.Errorf("backups: %v", got)
	}
	if got := u.git(u.clone, "rev-parse", "HEAD"); got != u.git(u.origin, "rev-parse", "stable") {
		t.Errorf("the clone is at %s", got)
	}
	if raw, _ := os.ReadFile(filepath.Join(u.clone, "notes.txt")); string(raw) != "mine" {
		t.Error("a file of the user is gone")
	}
	if strings.Contains(out, "Pairing code") {
		t.Error("it made a pairing code")
	}
	if !strings.Contains(out, "1 running sandbox(es) keep the old version") {
		t.Errorf("nothing about the sandbox:\n%s", out)
	}
	select {
	case <-appEnded:
	default:
		t.Error("the app wasn't closed")
	}
	if err := other.Process.Signal(syscall.Signal(0)); err != nil {
		t.Errorf("the app of another hub was closed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(u.data, "gui.log")); err != nil {
		t.Errorf("the app wasn't opened again: %v", err)
	}

	if out, err := u.update(); err != nil || !strings.Contains(lastLine(out), "already runs") {
		t.Errorf("second update: %v\n%s", err, out)
	}
	if u.hub().PID != after.PID {
		t.Error("the second update restarted the hub")
	}
}

func testGoesBack(t *testing.T, novad string) {
	t.Parallel()
	for _, kind := range []string{"exits", "hangs", "loses", "crashes"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			u := newUpdateTest(t, novad)
			before := u.hub()
			u.release(kind)
			u.env = append(u.env, "NOVA_UPDATE_WAIT=5")
			out, err := u.update()
			// Once a hub of the new version was ready, its work stays.
			if want := map[string]string{"loses": "Another hub has started", "crashes": "Nova now runs"}[kind]; want != "" {
				if (err == nil) != (kind == "crashes") || !strings.Contains(lastLine(out), want) {
					t.Fatalf("update: %v\n%s", err, out)
				}
				if got := u.sql("SELECT count(*) FROM sqlite_master WHERE name = 'half_migrated'"); u.hub().PID == before.PID || got != "1" {
					t.Errorf("hub %+v, database %s", u.hub(), got)
				}
				return
			}
			if err == nil || !strings.Contains(lastLine(out), "Nova still runs "+u.git(u.origin, "rev-parse", "--short", "stable~1")) {
				t.Fatalf("update: %v\n%s", err, out)
			}
			if after := u.hub(); after.BuildID != before.BuildID {
				t.Errorf("hub was %+v, is %+v", before, after)
			}
			if got := u.sql("SELECT x FROM marker; SELECT count(*) FROM sqlite_master WHERE name = 'half_migrated'"); got != "mine\n0" {
				t.Errorf("the database has %q", got)
			}
			if got := u.git(u.clone, "symbolic-ref", "--short", "HEAD"); got != "main" {
				t.Errorf("the clone is on %s", got)
			}
			if out, err := exec.Command("pgrep", "-f", u.bin+" daemon").Output(); err != nil || len(strings.Fields(string(out))) != 1 {
				t.Errorf("hubs that run: %q %v", out, err)
			}
		})
	}
}

// Whatever is found before the hub is stopped changes nothing.
func testChangesNothing(t *testing.T, novad string) {
	t.Parallel()
	for name, tc := range map[string]struct {
		prepare func(u *updateTest)
		args    []string
		want    string
	}{
		"the build fails": {func(u *updateTest) { u.release("broken") }, nil, "the build failed"},
		"local changes": {func(u *updateTest) {
			u.write(filepath.Join(u.clone, "cmd", "kind"), "good mine")
		}, nil, "local changes"},
		"an ignored file is in the way": {func(u *updateTest) {
			u.write(filepath.Join(u.clone, "my.local"), "mine")
			u.write(filepath.Join(u.origin, "my.local"), "theirs")
			u.git(u.origin, "add", "-f", "my.local")
			u.release("good 2")
		}, nil, "the clone couldn't be brought to the new version"},
		"an older version": {func(u *updateTest) {
			u.release("good 2")
			u.git(u.clone, "pull", "-q")
		}, []string{"HEAD~1"}, "an older version can't use a newer database"},
		"an unknown version": {func(u *updateTest) {}, []string{"nope"}, `there is no version "nope"`},
		"no release yet": {func(u *updateTest) {
			u.git(u.origin, "branch", "-D", "stable")
		}, nil, "there is no released version yet"},
		"a commit without a branch": {func(u *updateTest) {
			u.git(u.clone, "checkout", "-q", "--detach")
			u.git(u.clone, "commit", "-q", "--allow-empty", "-m", "mine")
		}, nil, "no branch has the commit"},
		"a folder that was chosen in another way": {func(u *updateTest) {
			u.release("good 2")
			u.write(filepath.Join(u.data, "start-options"), fmt.Sprintf("%d\n\n--remote\n", u.hub().PID))
		}, nil, "it isn't known how this hub was started"},
		"unknown options": {func(u *updateTest) {
			u.release("good 2")
			if err := os.Remove(filepath.Join(u.data, "start-options")); err != nil {
				u.Fatal(err)
			}
		}, nil, "it isn't known how this hub was started"},
		"options of another start": {func(u *updateTest) {
			u.release("good 2")
			u.write(filepath.Join(u.data, "start-options"), "1\n--data-dir "+u.data+"\n--remote\n")
		}, nil, "it isn't known how this hub was started"},
		"a program that uses the database": {func(u *updateTest) {
			u.release("good 2")
			f, err := os.Open(filepath.Join(u.data, "nova.sqlite"))
			if err != nil {
				u.Fatal(err)
			}
			u.Cleanup(func() { _ = f.Close() })
		}, nil, "another program uses"},
		"an lsof that fails": {func(u *updateTest) {
			u.release("good 2")
			bin := u.T.TempDir()
			testscript.Write(u.T, filepath.Join(bin, "lsof"), "#!/bin/sh\necho 'lsof: no permission' >&2\nexit 1\n")
			u.env = append(u.env, "PATH="+bin+":"+os.Getenv("PATH"))
		}, nil, "another program uses"},
		"a full disk": {func(u *updateTest) {
			u.release("good 2")
			bin := u.T.TempDir()
			testscript.Write(u.T, filepath.Join(bin, "df"), "#!/bin/sh\necho 'disk 9 9 1 9% /'\n")
			u.env = append(u.env, "PATH="+bin+":"+os.Getenv("PATH"))
		}, nil, "only 0 MB are free"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			u := newUpdateTest(t, novad)
			tc.prepare(u)
			before, head, files := u.hub(), u.git(u.clone, "rev-parse", "HEAD"), u.git(u.clone, "status", "--porcelain")
			out, err := u.update(tc.args...)
			if err == nil || !strings.Contains(out, "Nothing was updated") || !strings.Contains(out, tc.want) {
				t.Fatalf("update: %v\n%s", err, out)
			}
			if after := u.hub(); after.PID != before.PID {
				t.Error("the hub was restarted")
			}
			if u.git(u.clone, "rev-parse", "HEAD") != head || u.git(u.clone, "status", "--porcelain") != files {
				t.Error("the clone was changed")
			}
			if len(u.backups()) != 0 {
				t.Errorf("backups: %v", u.backups())
			}
		})
	}
}
