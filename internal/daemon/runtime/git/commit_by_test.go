package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"glitched-nova/internal/daemon/gittest"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/sandboxgithub"
	"glitched-nova/internal/testscript"
)

// bareIdentity is a repository where git knows nobody, and a home that is
// empty.
func bareIdentity(t *testing.T) (r *Runner, dir, home string) {
	t.Helper()
	home, dir = gittest.NoIdentity(t), t.TempDir()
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
	setup := sandboxgithub.Setup{DataDir: filepath.Join(home, "it's data"), Novad: "/bin/false", Machine: os.DevNull}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "")
	t.Setenv("GIT_CONFIG_SYSTEM", "")
	if err := setup.Prepare(); err != nil {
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
	testscript.Write(t, evil, "#!/bin/sh\ntouch '"+trap+"'\nexit 1\n")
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

// Only the chosen files go into a commit, whatever is staged, and the others stay as
// they are.
func TestCommitOfChosenFiles(t *testing.T) {
	write := func(t *testing.T, dir, name, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, tc := range map[string]struct {
		paths        []string
		commit, left string // git show --name-status, and git status
	}{
		"a changed file":            {[]string{"a.txt"}, "M a.txt", "M  b.txt,D  gone.txt,R  old.txt -> new.txt,A  staged.txt,?? [x]*.txt,?? sub/c.txt"},
		"one that is staged":        {[]string{"staged.txt"}, "A staged.txt", "M a.txt,M  b.txt,D  gone.txt,R  old.txt -> new.txt,?? [x]*.txt,?? sub/c.txt"},
		"a deleted one":             {[]string{"gone.txt"}, "D gone.txt", "M a.txt,M  b.txt,R  old.txt -> new.txt,A  staged.txt,?? [x]*.txt,?? sub/c.txt"},
		"a renamed one":             {[]string{"new.txt", "old.txt"}, "R100 old.txt new.txt", "M a.txt,M  b.txt,D  gone.txt,A  staged.txt,?? [x]*.txt,?? sub/c.txt"},
		"new ones, no patterns":     {[]string{"[x]*.txt", "sub/c.txt"}, "A [x]*.txt,A sub/c.txt", "M a.txt,M  b.txt,D  gone.txt,R  old.txt -> new.txt,A  staged.txt"},
		"one staged before changed": {[]string{"b.txt"}, "M b.txt", "M a.txt,D  gone.txt,R  old.txt -> new.txt,A  staged.txt,?? [x]*.txt,?? sub/c.txt"},
	} {
		for _, form := range []string{"relative", "whole", "with the data folder"} {
			t.Run(name+", "+form, func(t *testing.T) {
				dir := t.TempDir()
				gittest.NoIdentity(t)
				r := NewRunner()
				gitIn(t, dir, "init", "-b", "main")
				gitIn(t, dir, "config", "user.name", "Ada")
				gitIn(t, dir, "config", "user.email", "ada@example.com")
				for _, f := range []string{"a.txt", "b.txt", "gone.txt", "old.txt"} {
					write(t, dir, f, f+"\nis here\n")
				}
				if form == "with the data folder" {
					write(t, dir, "data/secret", "x")
					r.SetDataDir(filepath.Join(dir, "data"))
				}
				gitIn(t, dir, "add", "*.txt")
				gitIn(t, dir, "commit", "-m", "first")
				write(t, dir, "a.txt", "changed")
				write(t, dir, "b.txt", "changed")
				write(t, dir, "staged.txt", "staged")
				gitIn(t, dir, "add", "b.txt", "staged.txt")
				gitIn(t, dir, "rm", "-q", "gone.txt")
				gitIn(t, dir, "mv", "old.txt", "new.txt")
				write(t, dir, "[x]*.txt", "new")
				write(t, dir, "sub/c.txt", "new")
				paths := tc.paths
				if form == "whole" {
					paths = nil
					for _, p := range tc.paths {
						paths = append(paths, filepath.Join(gitIn(t, dir, "rev-parse", "--show-toplevel"), p))
					}
				}
				if _, err := r.CommitWith(Asked(t.Context()), dir, "some", CommitOptions{Paths: paths, Files: true}); err != nil {
					t.Fatal(err)
				}
				lines := func(s string) string { return strings.Join(strings.Split(strings.ReplaceAll(s, "\t", " "), "\n"), ",") }
				if got := lines(gitIn(t, dir, "show", "--name-status", "--format=")); got != tc.commit {
					t.Errorf("committed %s, want %s", got, tc.commit)
				}
				if got := lines(gitIn(t, dir, "status", "--porcelain", "-uall", "--", ":/", ":(exclude)data")); got != tc.left {
					t.Errorf("left %s, want %s", got, tc.left)
				}
			})
		}
	}
}

// Git takes a folder with all that is in it, also where a chosen file was.
func TestCommitOfAFileThatBecameAFolder(t *testing.T) {
	dir := t.TempDir()
	gittest.NoIdentity(t)
	r := NewRunner()
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitIn(t, dir, "init", "-b", "main")
	gitIn(t, dir, "config", "user.name", "Ada")
	gitIn(t, dir, "config", "user.email", "ada@example.com")
	write("config", "x")
	gitIn(t, dir, "add", ".")
	gitIn(t, dir, "commit", "-m", "first")
	if err := os.Remove(filepath.Join(dir, "config")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	write("config/local.env", "KEY=x")
	head := gitIn(t, dir, "rev-parse", "HEAD")
	_, err := r.CommitWith(Asked(t.Context()), dir, "some", CommitOptions{Files: true, Paths: []string{"config"}})
	if err == nil || !strings.Contains(err.Error(), "config/local.env") || gitIn(t, dir, "rev-parse", "HEAD") != head {
		t.Fatalf("committed %q, %v", gitIn(t, dir, "show", "--name-status", "--format="), err)
	}
	if staged := gitIn(t, dir, "diff", "--cached", "--name-only"); staged != "" {
		t.Errorf("staged %q", staged)
	}
	if _, err := r.CommitWith(Asked(t.Context()), dir, "both", CommitOptions{Files: true, Paths: []string{"config", "config/local.env"}}); err != nil {
		t.Fatal(err)
	}
	if left := gitIn(t, dir, "status", "--porcelain"); left != "" {
		t.Errorf("left %q", left)
	}
}

// A commit of all takes new links too, so the changes list them.
func TestNewLinkIsAChange(t *testing.T) {
	dir := t.TempDir()
	r := NewRunner()
	gitIn(t, dir, "init", "-b", "main")
	if err := os.Symlink("nowhere", filepath.Join(dir, "link")); err != nil {
		t.Skip(err)
	}
	diff, err := r.DiffUncommitted(t.Context(), dir, "")
	if err != nil || len(diff.Files) != 1 || diff.Files[0].Path != "link" || !strings.Contains(diff.Files[0].Patch, "new file mode 120000") || !strings.Contains(diff.Files[0].Patch, "+nowhere") {
		t.Errorf("%+v, %v", diff.Files, err)
	}
}
