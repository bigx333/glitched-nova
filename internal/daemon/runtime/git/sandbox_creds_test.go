package git

import (
	"context"
	"encoding/base64"
	"io/fs"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

// runCredentialHelper invokes helper the way git runs a "!" helper.
func runCredentialHelper(t *testing.T, helper, action, input, ghToken string) string {
	t.Helper()
	body := strings.TrimPrefix(helper, "!")
	cmd := exec.Command("/bin/sh", "-c", body+` "$@"`, body, action)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "GH_TOKEN=" + ghToken}
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("credential helper %s: %v\n%s", action, err, out)
	}
	return string(out)
}

func TestGitHubCredentialHelperShell(t *testing.T) {
	t.Parallel()
	const want = "username=x-access-token\npassword=tok\n"
	if got := runCredentialHelper(t, GitHubCredentialHelper, "get", "protocol=https\nhost=github.com\npath=o/r.git\n\n", "tok"); got != want {
		t.Fatalf("get https github.com = %q, want %q", got, want)
	}
	for _, tc := range []struct{ name, action, input, token string }{
		{"http", "get", "protocol=http\nhost=github.com\n\n", "tok"},
		{"other host", "get", "protocol=https\nhost=evil.com\n\n", "tok"},
		{"suffix host", "get", "protocol=https\nhost=github.com.evil.com\n\n", "tok"},
		{"empty token", "get", "protocol=https\nhost=github.com\n\n", ""},
		{"store", "store", "protocol=https\nhost=github.com\nusername=x\npassword=y\n\n", "tok"},
		{"erase", "erase", "protocol=https\nhost=github.com\n\n", "tok"},
	} {
		if got := runCredentialHelper(t, GitHubCredentialHelper, tc.action, tc.input, tc.token); got != "" {
			t.Errorf("%s: helper printed %q, want nothing", tc.name, got)
		}
	}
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

func identityEnv(extra map[string]string) map[string]string {
	out := map[string]string{
		"GIT_AUTHOR_NAME":     "octocat",
		"GIT_AUTHOR_EMAIL":    "42+octocat@users.noreply.github.com",
		"GIT_COMMITTER_NAME":  "octocat",
		"GIT_COMMITTER_EMAIL": "42+octocat@users.noreply.github.com",
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

func TestSandboxGitHubConfigEnvRealGit(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	extra := identityEnv(SandboxGitHubConfigEnv())
	extra["GH_TOKEN"] = "tok"
	env := isolatedGitEnv(t, extra)

	for in, want := range map[string]string{
		"git@github.com:Ayvu-io/ayvu.git":       "https://github.com/Ayvu-io/ayvu.git",
		"ssh://git@github.com/Ayvu-io/ayvu.git": "https://github.com/Ayvu-io/ayvu.git",
		"git@internal.corp:app.git":             "git@internal.corp:app.git",
	} {
		if got := runGit(t, env, "", "", "ls-remote", "--get-url", in); got != want {
			t.Errorf("ls-remote --get-url %s = %q, want %q", in, got, want)
		}
	}
	if got := runGit(t, env, "", "", "config", "-z", "--get-all", "credential.https://github.com.helper"); got != "\x00"+GitHubCredentialHelper+"\x00" {
		t.Errorf("credential.https://github.com.helper values = %q", got)
	}
	if got := runGit(t, env, "", "protocol=https\nhost=github.com\npath=o/r.git\n\n", "credential", "fill"); !strings.Contains(got, "username=x-access-token\npassword=tok") {
		t.Errorf("git credential fill = %q, want x-access-token/tok", got)
	}
	// Existing credential helpers for non-GitHub hosts must stay intact.
	otherHelperCfg := filepath.Join(t.TempDir(), "other-gitconfig")
	if err := os.WriteFile(otherHelperCfg, []byte("[credential]\n\thelper = store\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	otherEnv := append([]string(nil), env...)
	for i, kv := range otherEnv {
		if strings.HasPrefix(kv, "GIT_CONFIG_GLOBAL=") {
			otherEnv[i] = "GIT_CONFIG_GLOBAL=" + otherHelperCfg
		}
	}
	if got := runGit(t, otherEnv, "", "", "config", "--get-urlmatch", "credential.helper", "https://gitlab.com/org/repo.git"); got != "store" {
		t.Errorf("non-GitHub credential.helper = %q, want store", got)
	}

	repo := t.TempDir()
	runGit(t, env, repo, "", "init", "-q")
	runGit(t, env, repo, "", "commit", "-q", "--allow-empty", "-m", "sandbox commit")
	want := "octocat <42+octocat@users.noreply.github.com>|octocat <42+octocat@users.noreply.github.com>"
	if got := runGit(t, env, repo, "", "log", "-1", "--format=%an <%ae>|%cn <%ce>"); got != want {
		t.Errorf("commit identity = %q, want %q", got, want)
	}
}

// TestSandboxGitHubHelperCloneCommitPush drives clone, commit, and push
// through git-http-backend behind Basic auth, with the credential helper
// scoped to the test server, and checks no credential reaches the disk.
func TestSandboxGitHubHelperCloneCommitPush(t *testing.T) {
	t.Parallel()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	execPath, err := exec.Command(gitPath, "--exec-path").Output()
	if err != nil {
		t.Skipf("git --exec-path: %v", err)
	}
	backend := filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Skipf("git-http-backend unavailable: %v", err)
	}

	const token = "gho_e2e_sandbox_token"
	setupEnv := isolatedGitEnv(t, identityEnv(nil))
	root := t.TempDir()
	seed := t.TempDir()
	runGit(t, setupEnv, seed, "", "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("ayvu\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, setupEnv, seed, "", "add", ".")
	runGit(t, setupEnv, seed, "", "commit", "-q", "-m", "init")
	bare := filepath.Join(root, "ayvu.git")
	runGit(t, setupEnv, "", "", "clone", "-q", "--bare", seed, bare)
	runGit(t, setupEnv, bare, "", "config", "http.receivepack", "true")

	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token))
	var authed atomic.Int32
	handler := &cgi.Handler{
		Path: backend,
		Env:  append([]string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}, setupEnv...),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != wantAuth {
			w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		authed.Add(1)
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")

	scoped := strings.Replace(GitHubCredentialHelper,
		`test "$protocol" = https && test "$host" = github.com`,
		`test "$protocol" = http && test "$host" = `+host, 1)
	if scoped == GitHubCredentialHelper {
		t.Fatal("could not scope credential helper to the test server")
	}
	cfg := SandboxGitHubConfigEnv()
	cfg["GIT_CONFIG_KEY_0"] = "credential." + srv.URL + ".helper"
	cfg["GIT_CONFIG_KEY_1"] = "credential." + srv.URL + ".helper"
	cfg["GIT_CONFIG_VALUE_1"] = scoped
	cfg["GH_TOKEN"] = token
	env := isolatedGitEnv(t, identityEnv(cfg))

	work := filepath.Join(t.TempDir(), "ayvu")
	runGit(t, env, "", "", "clone", "-q", srv.URL+"/ayvu.git", work)
	if err := os.WriteFile(filepath.Join(work, "CHANGE.md"), []byte("from sandbox\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, env, work, "", "add", ".")
	runGit(t, env, work, "", "commit", "-q", "-m", "sandbox change")
	runGit(t, env, work, "", "push", "-q", "origin", "HEAD:main")
	runGit(t, env, work, "", "fetch", "-q", "origin")

	if got := runGit(t, setupEnv, bare, "", "log", "-1", "--format=%s|%an <%ae>", "main"); got != "sandbox change|octocat <42+octocat@users.noreply.github.com>" {
		t.Errorf("pushed head = %q", got)
	}
	if authed.Load() == 0 {
		t.Error("git server never saw the x-access-token Basic auth")
	}
	for _, dir := range []string{work, strings.TrimPrefix(env[1], "HOME=")} {
		_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			if b, rerr := os.ReadFile(path); rerr == nil && strings.Contains(string(b), token) {
				t.Errorf("credential written to disk in %s", path)
			}
			return nil
		})
	}
	if b, err := os.ReadFile(filepath.Join(work, ".git", "config")); err != nil || strings.Contains(string(b), "credential") {
		t.Errorf(".git/config holds credential settings (err=%v):\n%s", err, b)
	}
}

func TestScrubSecrets(t *testing.T) {
	t.Parallel()
	got := ScrubSecrets("secret gho_x and b64 Z2hvX3g=", "gho_x", "", "Z2hvX3g=")
	if got != "secret [REDACTED] and b64 [REDACTED]" {
		t.Errorf("ScrubSecrets = %q", got)
	}
	if s := URLSecrets("https://x-access-token:s3cr3t@github.com/o/r.git"); len(s) != 1 || s[0] != "s3cr3t" {
		t.Errorf("URLSecrets(with password) = %q, want [s3cr3t]", s)
	}
	if s := URLSecrets("https://x-access-token:%73ecret@github.com/o/r.git"); len(s) != 2 || s[0] != "secret" || s[1] != "%73ecret" {
		t.Errorf("URLSecrets(percent-encoded password) = %q, want [secret %%73ecret]", s)
	}
	if got := RedactURL("https://x-access-token:%73ecret@github.com/o/r.git"); got != "https://x-access-token:xxxxx@github.com/o/r.git" {
		t.Errorf("RedactURL = %q", got)
	}
	for _, tc := range []struct {
		raw, secret, wantRedacted string
	}{
		{"https://ghp_user_slot_token@github.com/o/r.git", "ghp_user_slot_token", "https://xxxxx@github.com/o/r.git"},
		{"https://ghp_empty_pass:@github.com/o/r.git", "ghp_empty_pass", "https://xxxxx:xxxxx@github.com/o/r.git"},
		{"https://ghp_oauth_basic:x-oauth-basic@github.com/o/r.git", "ghp_oauth_basic", "https://xxxxx:xxxxx@github.com/o/r.git"},
	} {
		if got := RedactURL(tc.raw); got != tc.wantRedacted {
			t.Errorf("RedactURL(%q) = %q, want %q", tc.raw, got, tc.wantRedacted)
		}
		if s := URLSecrets(tc.raw); len(s) != 1 || s[0] != tc.secret {
			t.Errorf("URLSecrets(%q) = %q, want [%s]", tc.raw, s, tc.secret)
		}
	}
	if got := RedactURL("ssh://git@github.com/o/r.git"); got != "ssh://git@github.com/o/r.git" {
		t.Errorf("RedactURL(ssh git@) = %q", got)
	}
	if s := URLSecrets("https://github.com/o/r.git"); len(s) != 0 {
		t.Errorf("URLSecrets(no userinfo) = %q, want empty", s)
	}
}

// stubScript writes an executable /bin/sh script and returns its path.
func stubScript(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// stubGH answers gh like a logged-in account. It appends each call to a log
// so tests can count invocations, and reports a leak when an enterprise
// token reaches it.
func stubGH(t *testing.T, token, userJSON string) (bin, callLog string) {
	t.Helper()
	callLog = filepath.Join(t.TempDir(), "calls")
	bin = stubScript(t, "gh", `echo "$*" >> '`+callLog+`'
if [ -n "${GH_ENTERPRISE_TOKEN:-}" ] || [ -n "${GITHUB_ENTERPRISE_TOKEN:-}" ]; then echo leaked-ent; exit 0; fi
case "$*" in
  "auth token --hostname github.com") [ -n '`+token+`' ] && echo '`+token+`' && exit 0 ;;
  "api --hostname github.com user") [ -n '`+userJSON+`' ] && echo '`+userJSON+`' && exit 0 ;;
esac
exit 1
`)
	return bin, callLog
}

func ghCalls(callLog string) int {
	b, _ := os.ReadFile(callLog)
	return strings.Count(string(b), "\n")
}

func clearGitHubTokenEnv(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
}

func TestSandboxGitCredentials(t *testing.T) {
	clearGitHubTokenEnv(t)
	t.Setenv("GH_ENTERPRISE_TOKEN", "ent-must-not-reach-gh")
	t.Setenv("GITHUB_ENTERPRISE_TOKEN", "ent-must-not-reach-gh-2")
	ctx := context.Background()

	gh, calls := stubGH(t, "gho_tok", `{"login":"octocat","id":42,"email":null}`)
	c := NewPullsClient(nil, WithGHBinary(gh))
	got := c.SandboxGitCredentials(ctx)
	want := identityEnv(SandboxGitHubConfigEnv())
	want["GH_TOKEN"] = "gho_tok"
	if len(got) != len(want) {
		t.Fatalf("SandboxGitCredentials = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}

	got["GH_TOKEN"] = "mutated"
	if again := c.SandboxGitCredentials(ctx); again["GH_TOKEN"] != "gho_tok" {
		t.Errorf("cached map was mutated through a returned copy: %q", again["GH_TOKEN"])
	}
	if n := ghCalls(calls); n != 2 {
		t.Errorf("gh ran %d times over two lookups, want 2 (cached)", n)
	}
}

func TestSandboxGitCredentialsPublicEmail(t *testing.T) {
	clearGitHubTokenEnv(t)
	gh, _ := stubGH(t, "gho_tok", `{"login":"octocat","id":42,"email":"octo@example.com"}`)
	got := NewPullsClient(nil, WithGHBinary(gh)).SandboxGitCredentials(context.Background())
	if got["GIT_AUTHOR_EMAIL"] != "octo@example.com" || got["GIT_COMMITTER_EMAIL"] != "octo@example.com" {
		t.Errorf("public email not used: %v", got)
	}
}

func TestSandboxGitCredentialsAPIFailureFallsBack(t *testing.T) {
	clearGitHubTokenEnv(t)
	ctx := context.Background()
	gh, _ := stubGH(t, "gho_tok", "")

	gitCfg := stubScript(t, "git", `case "$*" in
  "config --get user.name") echo "Hub User" ;;
  "config --get user.email") echo "hub@example.com" ;;
  *) exit 1 ;;
esac
`)
	got := NewPullsClient(NewRunner(WithGitBinary(gitCfg)), WithGHBinary(gh)).SandboxGitCredentials(ctx)
	if got["GH_TOKEN"] != "gho_tok" || got["GIT_AUTHOR_NAME"] != "Hub User" || got["GIT_COMMITTER_EMAIL"] != "hub@example.com" {
		t.Errorf("git config identity fallback = %v", got)
	}

	noGitCfg := stubScript(t, "git", "exit 1\n")
	got = NewPullsClient(NewRunner(WithGitBinary(noGitCfg)), WithGHBinary(gh)).SandboxGitCredentials(ctx)
	want := SandboxGitHubConfigEnv()
	want["GH_TOKEN"] = "gho_tok"
	if len(got) != len(want) {
		t.Fatalf("without identity = %v, want GH_TOKEN + GIT_CONFIG_* only", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
}

func TestSandboxGitCredentialsTokenFallbacks(t *testing.T) {
	clearGitHubTokenEnv(t)
	ctx := context.Background()
	noGit := NewRunner(WithGitBinary(stubScript(t, "git", "exit 1\n")))

	missing := filepath.Join(t.TempDir(), "no-gh")
	if got := NewPullsClient(noGit, WithGHBinary(missing)).SandboxGitCredentials(ctx); got != nil {
		t.Errorf("no token anywhere = %v, want nil", got)
	}

	spaced, _ := stubGH(t, "gho bad", "")
	t.Setenv("GITHUB_TOKEN", "env-github")
	if got := NewPullsClient(noGit, WithGHBinary(spaced)).SandboxGitCredentials(ctx); got["GH_TOKEN"] != "env-github" {
		t.Errorf("whitespace gh token must fall back to GITHUB_TOKEN, got %q", got["GH_TOKEN"])
	}
	t.Setenv("GH_TOKEN", "env-gh")
	if got := NewPullsClient(noGit, WithGHBinary(missing)).SandboxGitCredentials(ctx); got["GH_TOKEN"] != "env-gh" {
		t.Errorf("GH_TOKEN must win over GITHUB_TOKEN, got %q", got["GH_TOKEN"])
	}

	var nilClient *PullsClient
	if got := nilClient.SandboxGitCredentials(ctx); got["GH_TOKEN"] != "env-gh" || got["GIT_CONFIG_COUNT"] != "4" {
		t.Errorf("nil PullsClient = %v", got)
	}
	clearGitHubTokenEnv(t)
	if got := nilClient.SandboxGitCredentials(ctx); got != nil {
		t.Errorf("nil PullsClient without env token = %v, want nil", got)
	}
}

func TestCredentialsInUnreadableAddresses(t *testing.T) {
	for _, c := range []struct {
		url, redacted string
		secrets       []string
	}{
		{"https://me:pa^ss@example.com/x.git", "https://xxxxx:xxxxx@example.com/x.git", []string{"pa^ss", "me"}},
		{"https://git:100%@example.com/x.git", "https://git:xxxxx@example.com/x.git", []string{"100%"}},
		{"https://me:p@ss^w@example.com/a@b", "https://xxxxx:xxxxx@example.com/a@b", []string{"p@ss^w", "me"}},
		{"https://me:pa/ss@example.com/x.git", "https://xxxxx:xxxxx@example.com/x.git", []string{"pa/ss", "me"}},
		{"ssh://git@exa%mple/x", "ssh://git@exa%mple/x", nil},
		{"git@github.com:a/b.git", "git@github.com:a/b.git", nil},
		{"https://exa^mple.com/x", "https://exa^mple.com/x", nil},
	} {
		if got := RedactURL(c.url); got != c.redacted {
			t.Errorf("RedactURL(%q) = %q, want %q", c.url, got, c.redacted)
		}
		if got := URLSecrets(c.url); !slices.Equal(got, c.secrets) {
			t.Errorf("URLSecrets(%q) = %q, want %q", c.url, got, c.secrets)
		}
	}
}
