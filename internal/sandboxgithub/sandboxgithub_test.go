package sandboxgithub

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
)

// The test binary stands in for novad in the wrapper and the helper.
func init() {
	if len(os.Args) > 1 {
		if code, ok := Run(context.Background(), os.Args[1], os.Args[2:], IO{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, Environ: os.Environ()}); ok {
			os.Exit(code)
		}
	}
}

const (
	testToken   = "gho_test_token"
	helperInput = "protocol=https\nhost=github.com\n\n"
)

var (
	ready     = Reply{Access: protocol.SandboxGitHubAccess{State: protocol.GitHubAccessReady, Account: "octocat"}, Name: `Octo "O'Cat" \\ Cat`, Email: "42+octocat@users.noreply.github.com", Token: testToken}
	signedOut = Reply{Access: protocol.SandboxGitHubAccess{State: protocol.GitHubAccessSignedOut, Message: "gh isn't signed in on laptop.", Fix: "Run gh auth login there."}}
	turnedOff = Reply{Access: protocol.SandboxGitHubAccess{State: protocol.GitHubAccessOff, Message: "GitHub access is turned off."}}
)

// fakeNovad answers the helper and the wrapper like a sandbox's novad.
type fakeNovad struct {
	Setup
	mu    sync.Mutex
	reply Reply
	asked atomic.Int32
}

func (f *fakeNovad) set(t *testing.T, r Reply) {
	t.Helper()
	f.mu.Lock()
	f.reply = r
	f.mu.Unlock()
	if err := f.WriteGitConfig(r); err != nil {
		t.Fatal(err)
	}
}

func newFakeNovad(t *testing.T, r Reply) *fakeNovad {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeNovad{Setup: Setup{DataDir: filepath.Join(t.TempDir(), "it's data"), Novad: exe, Machine: filepath.Join(t.TempDir(), "machine")}}
	syscall.ForkLock.RLock() // It writes a program, as testscript.Write does.
	err = f.Prepare()
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := lifecycle.RotateTokens(f.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != LocalLoginPath || r.Header.Get("Authorization") != "Bearer "+tokens.Agent {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		f.asked.Add(1)
		f.mu.Lock()
		defer f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(f.reply)
	}))
	t.Cleanup(srv.Close)
	if err := lifecycle.WriteDaemonInfo(f.DataDir, lifecycle.DaemonInfo{Port: srv.Listener.Addr().(*net.TCPAddr).Port}); err != nil {
		t.Fatal(err)
	}
	f.set(t, r)
	return f
}

func (f *fakeNovad) environ(t *testing.T, extra map[string]string) []string {
	t.Helper()
	base := slices.DeleteFunc(isolatedGitEnv(t, nil), func(e string) bool { return strings.HasPrefix(e, "GIT_CONFIG_NOSYSTEM=") })
	for k, v := range extra {
		base = append(base, k+"="+v)
	}
	base = lastWins(base)
	get := IO{Environ: base}.getenv
	for k, v := range f.Env(get) {
		base = append(base, k+"="+v)
	}
	return lastWins(base)
}

// isolatedGitEnv returns an env with no user or system git config plus extra.
func isolatedGitEnv(t *testing.T, extra map[string]string) []string {
	t.Helper()
	home := t.TempDir()
	empty := filepath.Join(home, "gitconfig")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"GIT_CONFIG_GLOBAL=" + empty,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
	}
	for k, v := range extra {
		env = append(env, k+"="+v)
	}
	return env
}

func runGit(t *testing.T, env []string, dir string, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = env
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// run returns the output, the errors and the exit code of a command.
func run(t *testing.T, env []string, dir, stdin, name string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Env, cmd.Stdin = dir, env, strings.NewReader(stdin)
	var out, errs strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Run(); err != nil && cmd.ProcessState == nil {
		t.Fatalf("%s: %v", name, err)
	}
	return out.String(), errs.String(), cmd.ProcessState.ExitCode()
}

func TestCredentialHelperAnswersOnlyGitHub(t *testing.T) {
	t.Parallel()
	f := newFakeNovad(t, ready)
	helper := func(action, input string) string {
		var out strings.Builder
		if code := runCredential(t.Context(), f.DataDir, action, IO{Stdin: strings.NewReader(input), Stdout: &out, Stderr: io.Discard, Environ: isolatedGitEnv(t, nil)}, true); code != 0 {
			t.Fatalf("%s: exit %d", action, code)
		}
		return out.String()
	}
	if got := helper("get", "protocol=https\nhost=github.com\npath=o/r.git\n\n"); got != "username=x-access-token\npassword="+testToken+"\n" {
		t.Fatalf("get https github.com = %q", got)
	}
	f.asked.Store(0)
	for _, tc := range []struct{ name, action, input string }{
		{"http", "get", "protocol=http\nhost=github.com\n\n"},
		{"other host", "get", "protocol=https\nhost=evil.com\n\n"},
		{"suffix host", "get", "protocol=https\nhost=github.com.evil.com\n\n"},
		{"port", "get", "protocol=https\nhost=github.com:8443\n\n"},
		{"store", "store", "protocol=https\nhost=github.com\nusername=x\npassword=y\n\n"},
		{"erase", "erase", helperInput},
	} {
		if got := helper(tc.action, tc.input); got != "" {
			t.Errorf("%s: helper printed %q, want nothing", tc.name, got)
		}
	}
	if n := f.asked.Load(); n != 0 {
		t.Errorf("novad was asked for a login %d times for other hosts", n)
	}
}

func TestGitConfigWithRealGit(t *testing.T) {
	t.Parallel()
	f := newFakeNovad(t, ready)
	env := f.environ(t, nil)
	for in, want := range map[string]string{
		"git@github.com:Ayvu-io/ayvu.git":       "https://github.com/Ayvu-io/ayvu.git",
		"ssh://git@github.com/Ayvu-io/ayvu.git": "https://github.com/Ayvu-io/ayvu.git",
		"git@internal.corp:app.git":             "git@internal.corp:app.git",
	} {
		if got := runGit(t, env, "", "", "ls-remote", "--get-url", in); got != want {
			t.Errorf("ls-remote --get-url %s = %q, want %q", in, got, want)
		}
	}
	if got := runGit(t, env, "", helperInput, "credential", "fill"); !strings.Contains(got, "username=x-access-token\npassword="+testToken) {
		t.Errorf("git credential fill = %q", got)
	}
	repo := t.TempDir()
	runGit(t, env, repo, "", "init", "-q")
	runGit(t, env, repo, "", "commit", "-q", "--allow-empty", "-m", "sandbox commit")
	who := ready.Name + " <" + ready.Email + ">"
	if got := runGit(t, env, repo, "", "log", "-1", "--format=%an <%ae>|%cn <%ce>"); got != who+"|"+who {
		t.Errorf("commit identity = %q, want %q twice", got, who)
	}

	// A helper of the user that stores logins must not get this one, and
	// still works for other hosts.
	store := filepath.Join(t.TempDir(), "stored")
	global := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(global, []byte("[credential]\n\thelper = store --file="+store+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env = append(env, "GIT_CONFIG_GLOBAL="+global)
	runGit(t, env, "", "protocol=https\nhost=github.com\nusername=x-access-token\npassword="+testToken+"\n\n", "credential", "approve")
	if b, err := os.ReadFile(store); err == nil {
		t.Errorf("the login was stored: %q", b)
	}
	// ... not even one that comes after Nova's.
	if out, errs, _ := run(t, env, "", helperInput, "git", "-c", "credential.helper=store --file="+store, "credential", "fill"); strings.Contains(out+errs, testToken) || !strings.Contains(errs, "Another credential helper") {
		t.Errorf("with a later helper: %q, stderr %q", out, errs)
	}
	// gh's own helper follows the same rules.
	env = append(env, "PATH="+installFakeGH(t)+":"+os.Getenv("PATH"))
	gh := "!'" + strings.ReplaceAll(f.ghPath(), "'", `'\''`) + "' auth git-credential"
	fill := func(host string, config ...string) string {
		var args []string
		for _, c := range config {
			args = append(args, "-c", c)
		}
		out, _, _ := run(t, env, "", "protocol=https\nhost="+host+"\n\n", "git", append(args, "credential", "fill")...)
		return out
	}
	if out := fill("github.com", "credential.helper=", "credential.helper="+gh); !strings.Contains(out, "password="+testToken) {
		t.Errorf("gh auth git-credential: %q", out)
	}
	if out := fill("acme.ghe.com", "credential.helper=", "credential.helper="+gh); strings.Contains(out, testToken) {
		t.Errorf("gh auth git-credential for another host: %q", out)
	}
	for _, config := range [][]string{
		{"credential.helper=" + gh, "credential.helper=store"},
		{"credential.helper=", "credential.helper=store", "credential.helper=" + gh},
		{"credential.helper=store", "credential.https://gitlab.com.helper="},
		{"credential.https://%67ithub.com.helper=store"},
	} {
		if out := fill("github.com", config...); strings.Contains(out, testToken) {
			t.Errorf("with %q: %q", config, out)
		}
	}
	for _, extra := range []string{"GIT_CONFIG=/dev/null", "GIT_CONFIG_COUNT=bad"} {
		environ := append(slices.Clone(env), extra)
		if out, _, _ := run(t, environ, "", helperInput, "git", "-c", "credential.helper=store", "credential", "fill"); strings.Contains(out, testToken) {
			t.Errorf("with %s and a later helper: %q", extra, out)
		}
	}
	if out := fill("github.com", "credential.https://gitlab.com.helper=store"); !strings.Contains(out, "password="+testToken) {
		t.Errorf("with a helper for another host: %q", out)
	}
	if got := runGit(t, env, "", "", "config", "--get-urlmatch", "credential.helper", "https://gitlab.com/org/repo.git"); !strings.HasPrefix(got, "store") {
		t.Errorf("non-GitHub credential.helper = %q, want store", got)
	}
}

func TestGitWithoutLogin(t *testing.T) {
	t.Parallel()
	f := newFakeNovad(t, signedOut)
	env := f.environ(t, nil)
	_, errs, code := run(t, env, "", helperInput, "git", "credential", "fill")
	if code == 0 || !strings.Contains(errs, "gh isn't signed in on laptop. Run gh auth login there.") || !strings.Contains(errs, "don't ask for a token") {
		t.Errorf("exit %d, stderr %q", code, errs)
	}
	if !strings.Contains(errs, "quit") {
		t.Errorf("git was not told to stop, and would ask on a terminal: %q", errs)
	}
	// The sandbox may have a key of its own.
	const ssh = "git@github.com:o/r.git"
	if got := runGit(t, env, "", "", "ls-remote", "--get-url", ssh); got != ssh {
		t.Errorf("SSH address became %q without a login", got)
	}
	// ... or a login of its own.
	global := filepath.Join(t.TempDir(), "gitconfig")
	own := "[credential \"https://github.com\"]\n\thelper = \"!f() { echo username=me; echo password=own; }; f\"\n"
	if err := os.WriteFile(global, []byte(own), 0o644); err != nil {
		t.Fatal(err)
	}
	ownEnv := append(env, "GIT_CONFIG_GLOBAL="+global)
	if got := runGit(t, ownEnv, "", helperInput, "credential", "fill"); !strings.Contains(got, "password=own") {
		t.Errorf("the sandbox's own login is not used: %q", got)
	}

	// The settings that keep a repository from running programs still hold,
	// also where they repeat Nova's helper (see guard in runtime/git).
	repo := t.TempDir()
	ran := filepath.Join(repo, "ran")
	runGit(t, env, repo, "", "init", "-q")
	runGit(t, env, repo, "", "config", "credential.helper", "!touch '"+ran+"'; :")
	guarded := append(slices.Clone(env), "GIT_CONFIG_COUNT=3", "GIT_CONFIG_KEY_1=credential.helper", "GIT_CONFIG_VALUE_1=",
		"GIT_CONFIG_KEY_2=credential.https://github.com.helper", "GIT_CONFIG_VALUE_2=!"+f.command(credentialCommand))
	if _, errs, code := run(t, guarded, repo, helperInput, "git", "credential", "fill"); code == 0 || !strings.Contains(errs, signedOut.Access.Message) {
		t.Errorf("guarded: exit %d, stderr %q", code, errs)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the repository's own helper ran")
	}

	// The guard also repeats the user's own helpers, before Nova's.
	guardedOwn := append(slices.Clone(env), "GIT_CONFIG_COUNT=5",
		"GIT_CONFIG_KEY_1=credential.helper", "GIT_CONFIG_VALUE_1=",
		"GIT_CONFIG_KEY_2=credential.helper", "GIT_CONFIG_VALUE_2=!f() { echo username=me; echo password=own; }; f",
		"GIT_CONFIG_KEY_3=credential.https://github.com.helper", "GIT_CONFIG_VALUE_3=",
		"GIT_CONFIG_KEY_4=credential.https://github.com.helper", "GIT_CONFIG_VALUE_4=!"+f.command(credentialCommand))
	if got := runGit(t, guardedOwn, repo, helperInput, "credential", "fill"); !strings.Contains(got, "password=own") {
		t.Errorf("guarded, with a login of its own: %q", got)
	}

	// Late login: the same environment works from the next command on.
	f.set(t, ready)
	if got := runGit(t, env, "", helperInput, "credential", "fill"); !strings.Contains(got, "password="+testToken) {
		t.Errorf("after a login: %q", got)
	}
	// Turned off: as if Nova had never been there.
	f.set(t, turnedOff)
	if got := runGit(t, ownEnv, "", helperInput, "credential", "fill"); !strings.Contains(got, "password=own") {
		t.Errorf("turned off: %q", got)
	}
	if _, errs, code := run(t, env, "", helperInput, "git", "credential", "fill"); code == 0 || strings.Contains(errs, "nova:") {
		t.Errorf("turned off, no login: exit %d, stderr %q", code, errs)
	}
}

func installFakeGH(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	testscript.Write(t, filepath.Join(dir, "gh"), "#!/bin/sh\necho \"args=$* token=$GH_TOKEN\"\n")
	return dir
}

func TestGHWrapper(t *testing.T) {
	t.Parallel()
	f := newFakeNovad(t, ready)
	gh := installFakeGH(t)
	env := f.environ(t, map[string]string{"PATH": gh + ":" + os.Getenv("PATH")})
	call := func(env []string, script string) (string, string, int) {
		return run(t, env, "", "", "/bin/sh", "-c", script)
	}
	for script, want := range map[string]string{
		`gh pr create --body "a  b"`:             "args=pr create --body a  b token=" + testToken,
		`gh api user --hostname github.com`:      "args=api user --hostname github.com token=" + testToken,
		`gh pr create --body "see acme.ghe.com"`: "args=pr create --body see acme.ghe.com token=" + testToken,
		`gh --version`:                           "args=--version token=",
		`gh auth login`:                          "args=auth login token=",
		`gh api user --hostname acme.ghe.com`:    "args=api user --hostname acme.ghe.com token=",
		`gh api user --hostname=git.corp`:        "args=api user --hostname=git.corp token=",
		`gh pr list -R acme.ghe.com/o/r`:         "args=pr list -R acme.ghe.com/o/r token=",
		`gh pr list --repo=acme.ghe.com/o/r`:     "args=pr list --repo=acme.ghe.com/o/r token=",
		`gh repo clone https://acme.ghe.com/o/r`: "args=repo clone https://acme.ghe.com/o/r token=",
		`GH_HOST=acme.ghe.com gh pr list`:        "args=pr list token=",
		`GH_REPO=acme.ghe.com/o/r gh pr list`:    "args=pr list token=",
		`GH_REPO=o/r gh pr list`:                 "args=pr list token=" + testToken,
		`GH_TOKEN=mine gh pr list`:               "args=pr list token=mine",
		`gh auth status`:                         "args=auth status token=" + testToken,
		`gh auth status --show-token`:            "args=auth status --show-token token=",
		`gh auth status -t`:                      "args=auth status -t token=",
		`gh auth token`:                          "args=auth token token=",
	} {
		if out, errs, code := call(env, script); strings.TrimSpace(out) != want || code != 0 {
			t.Errorf("%s: %q (exit %d, stderr %q), want %q", script, strings.TrimSpace(out), code, errs, want)
		}
	}
	if bash, err := exec.LookPath("bash"); err == nil {
		// A login shell whose profile sets PATH anew.
		out, errs, _ := run(t, env, "", "", bash, "-c", "PATH="+gh+":/usr/bin:/bin; gh pr list")
		if strings.TrimSpace(out) != "args=pr list token="+testToken {
			t.Errorf("bash with a new PATH: %q, stderr %q", out, errs)
		}
	}

	// An alias can name another host.
	aliases := t.TempDir()
	if err := os.WriteFile(filepath.Join(aliases, "config.yml"), []byte("aliases:\n    corp: api user --hostname acme.ghe.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, _, _ := call(append(slices.Clone(env), "GH_CONFIG_DIR="+aliases), "gh corp"); strings.TrimSpace(out) != "args=corp token=" {
		t.Errorf("alias for another host: %q", out)
	}

	f.set(t, signedOut)
	if out, errs, code := call(env, "gh pr list"); code != exitNeedsLogin || out != "" || !strings.Contains(errs, signedOut.Access.Message) || !strings.Contains(errs, "don't ask for a token") {
		t.Errorf("signed out: %q, exit %d, stderr %q", out, code, errs)
	}
	f.set(t, turnedOff)
	if out, errs, _ := call(env, "gh pr list"); !strings.HasSuffix(strings.TrimSpace(out), "token=") || !strings.Contains(errs, "turned off") {
		t.Errorf("turned off: %q, stderr %q", out, errs)
	}
}

func TestCommandsWithoutDaemonFailClearly(t *testing.T) {
	t.Parallel()
	var errs strings.Builder
	code := runGH(t.Context(), t.TempDir(), []string{"pr", "list"}, IO{Stderr: &errs, Environ: []string{"PATH=" + installFakeGH(t), "HOME=" + t.TempDir()}})
	if code != exitNeedsLogin || !strings.Contains(errs.String(), "does not answer") {
		t.Errorf("exit %d, stderr %q", code, errs.String())
	}
}

// TestCloneCommitPush drives clone, commit, push and fetch of a private
// repository at https://github.com, served by git-http-backend behind a local
// proxy, and checks that the login reaches no disk.
func TestCloneCommitPush(t *testing.T) {
	t.Parallel()
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Skipf("git --exec-path: %v", err)
	}
	backend := filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Skipf("git-http-backend unavailable: %v", err)
	}
	setupEnv := isolatedGitEnv(t, map[string]string{"GIT_AUTHOR_NAME": "s", "GIT_AUTHOR_EMAIL": "s@x", "GIT_COMMITTER_NAME": "s", "GIT_COMMITTER_EMAIL": "s@x"})
	root := t.TempDir()
	bare := filepath.Join(root, "o", "ayvu.git")
	runGit(t, setupEnv, "", "", "init", "-q", "--bare", "-b", "main", bare)
	runGit(t, setupEnv, bare, "", "config", "http.receivepack", "true")

	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+testToken))
	var authed atomic.Int32
	handler := &cgi.Handler{Path: backend, Env: append([]string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}, setupEnv...)}
	github := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != wantAuth {
			w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		authed.Add(1)
		handler.ServeHTTP(w, r)
	}))
	github.TLS = &tls.Config{NextProtos: []string{"http/1.1"}}
	github.StartTLS()
	t.Cleanup(github.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != "github.com:443" {
			http.Error(w, "only github.com", http.StatusForbidden)
			return
		}
		up, err := net.Dial("tcp", github.Listener.Addr().String())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer up.Close()
		down, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer down.Close()
		_, _ = io.WriteString(down, "HTTP/1.1 200 OK\r\n\r\n")
		go func() { _, _ = io.Copy(up, buf); _ = up.Close() }()
		_, _ = io.Copy(down, up)
	}))
	t.Cleanup(proxy.Close)

	f := newFakeNovad(t, ready)
	home := t.TempDir()
	env := f.environ(t, map[string]string{"HOME": home, "https_proxy": proxy.URL, "GIT_SSL_NO_VERIFY": "1", "no_proxy": ""})
	work := filepath.Join(t.TempDir(), "ayvu")
	runGit(t, env, "", "", "clone", "-q", "git@github.com:o/ayvu.git", work)
	if err := os.WriteFile(filepath.Join(work, "CHANGE.md"), []byte("from sandbox\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, env, work, "", "add", ".")
	runGit(t, env, work, "", "commit", "-q", "-m", "sandbox change")
	runGit(t, env, work, "", "push", "-q", "origin", "HEAD:main")
	runGit(t, env, work, "", "fetch", "-q", "origin")
	if got := runGit(t, setupEnv, bare, "", "log", "-1", "--format=%s|%an <%ae>", "main"); got != "sandbox change|"+ready.Name+" <"+ready.Email+">" {
		t.Errorf("pushed head = %q", got)
	}
	if authed.Load() == 0 {
		t.Error("the server never saw the login")
	}
	f.set(t, signedOut)
	if _, errs, code := run(t, env, work, "", "git", "fetch", "https://github.com/o/ayvu.git"); code == 0 || !strings.Contains(errs, signedOut.Access.Message) {
		t.Errorf("fetch after a sign-out: exit %d, stderr %q", code, errs)
	}
	for _, dir := range []string{work, home, f.DataDir} {
		_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			if b, rerr := os.ReadFile(path); rerr == nil && strings.Contains(string(b), testToken) {
				t.Errorf("the login was written to %s", path)
			}
			return nil
		})
	}
	if b, err := os.ReadFile(filepath.Join(work, ".git", "config")); err != nil || strings.Contains(string(b), "credential") {
		t.Errorf(".git/config holds credential settings (err=%v):\n%s", err, b)
	}
}
