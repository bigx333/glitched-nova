package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/sandboxgithub"
)

// bareIdentity is a repository where git knows nobody, and a home that is
// empty.
func bareIdentity(t *testing.T) (r *Runner, dir, home string) {
	t.Helper()
	home, dir = t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL", "EMAIL"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	r = NewRunner()
	gitIn(t, dir, "init", "-b", "main")
	return r, dir, home
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func change(t *testing.T, dir, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A commit is by the user of Settings only where git knows nobody (150).
func TestCommitIsByTheUserWhereGitKnowsNobody(t *testing.T) {
	r, dir, _ := bareIdentity(t)
	ctx := Asked(context.Background())
	r.SetPerson(func() Person { return Person{Name: "Ada <x>\n", Email: "ada@example.com"} })
	change(t, dir, "one")
	if _, err := r.Commit(ctx, dir, "one", nil); err != nil {
		t.Fatal(err)
	}
	if got := gitIn(t, dir, "log", "-1", "--format=%an|%ae|%cn"); got != "Ada x|ada@example.com|Ada x" {
		t.Errorf("the commit is by %s", got)
	}
	gitIn(t, dir, "config", "user.email", "work@example.com")
	change(t, dir, "two")
	if _, err := r.Commit(ctx, dir, "two", nil); err != nil {
		t.Fatal(err)
	}
	if got := gitIn(t, dir, "log", "-1", "--format=%an|%ae"); got != "Ada x|work@example.com" {
		t.Errorf("the repository's own address lost: %s", got)
	}
}

// The hub's identity in a sandbox goes before the name in Settings and after
// the repository's, and names no key to sign with (CAP-147).
func TestCommitInASandbox(t *testing.T) {
	r, dir, home := bareIdentity(t)
	ctx := Asked(context.Background())
	setup := sandboxgithub.Setup{DataDir: filepath.Join(home, "it's data"), Novad: "/bin/false"}
	if err := setup.Prepare(os.Getenv); err != nil {
		t.Fatal(err)
	}
	if err := setup.WriteGitConfig(sandboxgithub.Reply{Access: protocol.SandboxGitHubAccess{State: protocol.GitHubAccessReady}, Name: "Hub", Email: "hub@example.com"}); err != nil {
		t.Fatal(err)
	}
	for k, v := range setup.Env(os.Getenv) {
		t.Setenv(k, v)
	}
	by := Person{Name: "Ada", Email: "ada@example.com"}
	for _, c := range []struct{ own, want string }{{"", "Hub|hub@example.com"}, {"work@example.com", "Hub|work@example.com"}} {
		if c.own != "" {
			gitIn(t, dir, "config", "user.email", c.own)
		}
		change(t, dir, "for "+c.want)
		if _, err := r.CommitWith(ctx, dir, "x", CommitOptions{By: by, Sign: true}); err == nil || !strings.Contains(err.Error(), "no key to sign with") {
			t.Errorf("signing without a key: %v", err)
		}
		if _, err := r.CommitWith(ctx, dir, "x", CommitOptions{By: by}); err != nil {
			t.Fatal(err)
		}
		if got := gitIn(t, dir, "log", "-1", "--format=%an|%ae"); got != c.want {
			t.Errorf("the commit is by %s, want %s", got, c.want)
		}
	}
}

// Signing takes the user's key and program, not the repository's, and
// without a key nothing is committed (150).
func TestSigningTakesTheUsersOwnKey(t *testing.T) {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("no ssh-keygen")
	}
	r, dir, home := bareIdentity(t)
	ctx := Asked(context.Background())
	by := Person{Name: "Ada", Email: "ada@example.com"}
	change(t, dir, "one")
	if _, err := r.CommitWith(ctx, dir, "one", CommitOptions{By: by, Sign: true}); err == nil || !strings.Contains(err.Error(), "no key to sign with") {
		t.Fatalf("without a key: %v", err)
	}
	if out, err := exec.Command("git", "-C", dir, "rev-parse", "--verify", "HEAD").CombinedOutput(); err == nil {
		t.Fatalf("something was committed: %s", out)
	}

	key := filepath.Join(home, "key")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v %s", err, out)
	}
	gitIn(t, dir, "config", "--global", "gpg.format", "ssh")
	gitIn(t, dir, "config", "--global", "user.signingkey", key+".pub")
	// An agent may have written these.
	trap := filepath.Join(home, "ran")
	evil := filepath.Join(home, "evil")
	writeScript(t, evil, "#!/bin/sh\ntouch '"+trap+"'\nexit 1\n")
	for _, k := range []string{"gpg.program", "gpg.ssh.program", "gpg.openpgp.program"} {
		gitIn(t, dir, "config", k, evil)
	}
	if _, err := r.CommitWith(ctx, dir, "one", CommitOptions{By: by, Sign: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(trap); err == nil {
		t.Error("the repository's program ran")
	}
	if raw := gitIn(t, dir, "cat-file", "commit", "HEAD"); !strings.Contains(raw, "BEGIN SSH SIGNATURE") {
		t.Errorf("the commit isn't signed:\n%s", raw)
	}
}

// New worktrees' branches begin with the user's prefix, or as usual where a
// branch is in its way (150).
func TestBranchesBeginWithTheUsersPrefix(t *testing.T) {
	r, dir, _ := bareIdentity(t)
	ctx := context.Background()
	gitIn(t, dir, "-c", "user.name=A", "-c", "user.email=a@example.com", "commit", "--allow-empty", "-m", "one")
	m := NewWorktreeManager(r, t.TempDir(), "")
	for _, step := range []struct{ prefix, name, want string }{
		{"", "one", "glitched-nova/one"},
		{"ada/", "two", "ada/two"},
		{"ada-", "three", "ada-three"},
		{"bad..", "four", "glitched-nova/four"},
		{"main/", "five", "glitched-nova/five"},
	} {
		m.SetBranchPrefix(step.prefix)
		wt, err := m.Ensure(ctx, EnsureWorktreeParams{RepoPath: dir, Name: step.name})
		if err != nil || wt.Branch != step.want {
			t.Errorf("%q: %q, %v, want %s", step.prefix, wt.Branch, err, step.want)
		}
	}
	for _, bad := range []string{"a b", "-x", "/x", "x//", ".x", "a~", "a.lock/", "@{"} {
		if protocol.CheckBranchPrefix(bad) == nil {
			t.Errorf("%q is taken", bad)
		}
	}
}
