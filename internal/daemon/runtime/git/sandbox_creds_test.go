package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
)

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
	testscript.Write(t, path, "#!/bin/sh\n"+body)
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

func loginState(err error) protocol.GitHubAccessState {
	var known *GitHubLoginError
	if errors.As(err, &known) {
		return known.State
	}
	return ""
}

func TestGitHubLogin(t *testing.T) {
	clearGitHubTokenEnv(t)
	t.Setenv("GH_ENTERPRISE_TOKEN", "ent-must-not-reach-gh")
	t.Setenv("GITHUB_ENTERPRISE_TOKEN", "ent-must-not-reach-gh-2")
	ctx := context.Background()

	gh, calls := stubGH(t, "gho_tok", `{"login":"octocat","id":42,"email":null}`)
	c := NewPullsClient(nil, WithGHBinary(gh))
	want := GitHubLogin{Token: "gho_tok", Account: "octocat", Name: "octocat", Email: "42+octocat@users.noreply.github.com"}
	for range 2 {
		if got, err := c.GitHubLogin(ctx); err != nil || got != want {
			t.Fatalf("GitHubLogin = %v, %v", got, err)
		}
	}
	// The token is asked for each time, the account of the same token once.
	if n := ghCalls(calls); n != 3 {
		t.Errorf("gh ran %d times over two lookups, want 3", n)
	}
	for _, s := range []string{fmt.Sprint(want), fmt.Sprintf("%+v %#v", want, want), fmt.Sprintf("%v", &want)} {
		if strings.Contains(s, "gho_tok") {
			t.Errorf("formatting a login shows its token: %s", s)
		}
	}
}

func TestGitHubLoginPublicEmail(t *testing.T) {
	clearGitHubTokenEnv(t)
	gh, _ := stubGH(t, "gho_tok", `{"login":"octocat","id":42,"email":"octo@example.com"}`)
	got, err := NewPullsClient(nil, WithGHBinary(gh)).GitHubLogin(context.Background())
	if err != nil || got.Email != "octo@example.com" {
		t.Errorf("public email not used: %v, %v", got.Email, err)
	}
}

func TestGitHubLoginAPIFailureFallsBack(t *testing.T) {
	clearGitHubTokenEnv(t)
	ctx := context.Background()
	gh, _ := stubGH(t, "gho_tok", "")

	gitCfg := stubScript(t, "git", `case "$*" in
  "config --get user.name") echo "Hub User" ;;
  "config --get user.email") echo "hub@example.com" ;;
  *) exit 1 ;;
esac
`)
	got, err := NewPullsClient(NewRunner(WithGitBinary(gitCfg)), WithGHBinary(gh)).GitHubLogin(ctx)
	if want := (GitHubLogin{Token: "gho_tok", Name: "Hub User", Email: "hub@example.com"}); err != nil || got != want {
		t.Errorf("git config identity fallback = %+v, %v", got, err)
	}

	noGitCfg := stubScript(t, "git", "exit 1\n")
	got, err = NewPullsClient(NewRunner(WithGitBinary(noGitCfg)), WithGHBinary(gh)).GitHubLogin(ctx)
	if want := (GitHubLogin{Token: "gho_tok"}); err != nil || got != want {
		t.Errorf("without identity = %+v, %v", got, err)
	}
}

func TestGitHubLoginTokenFallbacks(t *testing.T) {
	clearGitHubTokenEnv(t)
	ctx := context.Background()
	noGit := NewRunner(WithGitBinary(stubScript(t, "git", "exit 1\n")))

	missing := filepath.Join(t.TempDir(), "no-gh")
	if got, err := NewPullsClient(noGit, WithGHBinary(missing)).GitHubLogin(ctx); got.Token != "" || loginState(err) != protocol.GitHubAccessNoCLI {
		t.Errorf("no gh and no token = %v, %v", got, err)
	}

	spaced, _ := stubGH(t, "gho bad", "")
	t.Setenv("GITHUB_TOKEN", "env-github")
	if got, _ := NewPullsClient(noGit, WithGHBinary(spaced)).GitHubLogin(ctx); got.Token != "env-github" {
		t.Errorf("whitespace gh token must fall back to GITHUB_TOKEN, got %q", got.Token)
	}
	t.Setenv("GH_TOKEN", "env-gh")
	if got, _ := NewPullsClient(noGit, WithGHBinary(missing)).GitHubLogin(ctx); got.Token != "env-gh" {
		t.Errorf("GH_TOKEN must win over GITHUB_TOKEN, got %q", got.Token)
	}
}

func TestGitHubLoginSaysWhatIsWrong(t *testing.T) {
	clearGitHubTokenEnv(t)
	noGit := NewRunner(WithGitBinary(stubScript(t, "git", "exit 1\n")))
	for _, tc := range []struct {
		name, script string
		timeout      time.Duration
		state        protocol.GitHubAccessState
		fix          string
	}{
		{"signed out", "echo 'no oauth token found for github.com' >&2; exit 1\n", time.Minute, protocol.GitHubAccessSignedOut, "gh auth login"},
		{"empty token", "exit 0\n", time.Minute, protocol.GitHubAccessSignedOut, "gh auth login"},
		{"keychain waits", "exec sleep 30\n", 200 * time.Millisecond, protocol.GitHubAccessTimeout, "keychain"},
		{"revoked", `[ "$1" = auth ] && echo gho_revoked && exit 0; echo 'gh: Bad credentials (HTTP 401)' >&2; exit 1` + "\n", time.Minute, protocol.GitHubAccessRejected, "gh auth login"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), tc.timeout)
			defer cancel()
			got, err := NewPullsClient(noGit, WithGHBinary(stubScript(t, "gh", tc.script))).GitHubLogin(ctx)
			var known *GitHubLoginError
			if got.Token != "" || !errors.As(err, &known) || known.State != tc.state || known.Message == "" || !strings.Contains(known.Fix, tc.fix) || !strings.Contains(known.Fix, hubName()) {
				t.Errorf("login = %v, err = %+v", got, err)
			}
			if err != nil && strings.Contains(err.Error(), "gho_") {
				t.Errorf("the error shows the token: %v", err)
			}
		})
	}
}

// An app started from the desktop has a PATH without gh.
func TestGitHubLoginFindsGHOffPath(t *testing.T) {
	clearGitHubTokenEnv(t)
	brew := t.TempDir()
	script := "#!/bin/sh\ncase \"$*\" in \"auth token\"*) case \"$PATH\" in *" + brew + "*) echo gho_brew; exit 0;; esac;; esac\nexit 1\n"
	testscript.Write(t, filepath.Join(brew, "gh"), script)
	noGit := NewRunner(WithGitBinary(stubScript(t, "git", "exit 1\n")))
	t.Setenv("PATH", t.TempDir())
	if _, err := NewPullsClient(noGit).GitHubLogin(context.Background()); loginState(err) != protocol.GitHubAccessNoCLI {
		t.Fatalf("without a lookup err = %v", err)
	}
	c := NewPullsClient(noGit, WithToolLookup(
		func(name string) (string, error) { return filepath.Join(brew, name), nil },
		func() string { return os.Getenv("PATH") + ":" + brew },
	))
	if got, err := c.GitHubLogin(context.Background()); err != nil || got.Token != "gho_brew" {
		t.Fatalf("GitHubLogin = %v, %v", got, err)
	}
}

func TestGitHubLoginStampFollowsHostsFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GH_CONFIG_DIR", dir)
	c := NewPullsClient(nil)
	before := c.GitHubLoginStamp()
	if err := os.WriteFile(filepath.Join(dir, "hosts.yml"), []byte("github.com:\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if after := c.GitHubLoginStamp(); after == before {
		t.Errorf("stamp stayed %q after a login", after)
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
		{"https://example.com/x.git?private_token=fake%2Btoken", "https://example.com/x.git", []string{"private_token=fake%2Btoken", "fake%2Btoken", "fake+token"}},
		{"https://me:pass@example.com/x.git?a=1#fragment", "https://xxxxx:xxxxx@example.com/x.git", []string{"pass", "me", "a=1#fragment", "fragment"}},
		{"ssh://git@example.com/x.git?token=faketoken", "ssh://git@example.com/x.git", []string{"token=faketoken", "faketoken"}},
		{"https://me:pa#ss?@example.com/x", "https://xxxxx", []string{"pa#ss?", "me", "me:pa#ss?@example.com/x", "ss?@example.com/x", "@example.com/x"}},
		{"https://example.com:bad/x?mail=a@b.example&t=faketoken", "https://xxxxx", []string{"bad/x?mail=a", "example.com", "example.com:bad/x?mail=a@b.example&t=faketoken", "mail=a@b.example&t=faketoken", "a@b.example", "faketoken"}},
	} {
		if got := RedactURL(c.url); got != c.redacted {
			t.Errorf("RedactURL(%q) = %q, want %q", c.url, got, c.redacted)
		}
		if got := URLSecrets(c.url); !slices.Equal(got, c.secrets) {
			t.Errorf("URLSecrets(%q) = %q, want %q", c.url, got, c.secrets)
		}
	}
}
