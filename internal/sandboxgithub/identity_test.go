package sandboxgithub

import (
	"os"
	"strings"
	"testing"
)

// The hub's identity is only for commits that would have none: the
// repository's, the user's and the machine's own go before it (CAP-147).
func TestOwnIdentityGoesBeforeTheHubs(t *testing.T) {
	t.Parallel()
	const own = "[user]\n\tname = Ada\n\temail = ada@example.com\n"
	for _, c := range []struct{ name, repo, user, machine, want string }{
		{name: "nobody", want: ready.Name + " <" + ready.Email + ">"},
		{name: "repository", repo: "work@example.com", want: ready.Name + " <work@example.com>"},
		{name: "user", user: own, want: "Ada <ada@example.com>"},
		{name: "repository and user", repo: "work@example.com", user: own, want: "Ada <work@example.com>"},
		{name: "machine", machine: own, want: "Ada <ada@example.com>"},
	} {
		f := newFakeNovad(t, ready)
		env := f.environ(t, nil)
		for path, text := range map[string]string{f.Machine: c.machine, IO{Environ: env}.getenv("GIT_CONFIG_GLOBAL"): c.user} {
			if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		repo := t.TempDir()
		runGit(t, env, repo, "", "init", "-q")
		if c.repo != "" {
			runGit(t, env, repo, "", "config", "user.email", c.repo)
		}
		runGit(t, env, repo, "", "commit", "-q", "--allow-empty", "-m", "x")
		if got := runGit(t, env, repo, "", "log", "-1", "--format=%an <%ae>"); got != c.want {
			t.Errorf("%s: the commit is by %s, want %s", c.name, got, c.want)
		}
	}
}

// Where the machine has rules of its own for the system config, git works as
// without Nova, but with the login (CAP-147).
func TestOwnSystemConfigStays(t *testing.T) {
	t.Parallel()
	f := newFakeNovad(t, ready)
	for _, own := range []map[string]string{{"GIT_CONFIG_NOSYSTEM": "1"}, {"GIT_CONFIG_SYSTEM": os.DevNull}} {
		env := f.environ(t, own)
		if out, _, _ := run(t, env, "", "", "git", "config", "user.email"); out != "" {
			t.Errorf("%v: the address is %q", own, out)
		}
		if got := runGit(t, env, "", helperInput, "credential", "fill"); !strings.Contains(got, "password="+testToken) {
			t.Errorf("%v: no login: %q", own, got)
		}
	}
}

// A novad that starts again keeps what others wrote to the system config, and
// takes away the identity that an older one put before everyone's (CAP-147).
func TestSandboxStartsAgain(t *testing.T) {
	t.Parallel()
	f := newFakeNovad(t, ready)
	env := f.environ(t, nil)
	email := func() string {
		out, _, _ := run(t, env, "", "", "git", "config", "user.email")
		return strings.TrimSpace(out)
	}
	runGit(t, env, "", "", "config", "--system", "core.abbrev", "9")
	if err := f.Prepare(); err != nil {
		t.Fatal(err)
	}
	if got := runGit(t, env, "", "", "config", "core.abbrev"); got != "9" || email() != ready.Email {
		t.Errorf("after a start: core.abbrev %q, address %q", got, email())
	}
	for _, name := range []string{f.gitConfig(), f.identity(), f.systemConfig()} {
		if raw, err := os.ReadFile(name); err != nil || strings.Contains(string(raw), testToken) {
			t.Errorf("%s has the login, or can't be read: %v", name, err)
		}
	}

	if err := os.WriteFile(f.gitConfig(), []byte("[user]\n\temail = older@example.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := f.Prepare(); err != nil {
		t.Fatal(err)
	}
	if got := email(); got != "" {
		t.Errorf("until the hub answers: %q", got)
	}
	f.set(t, ready)
	if got := email(); got != ready.Email {
		t.Errorf("after the hub's answer: %q", got)
	}
	for _, r := range []Reply{signedOut, turnedOff} {
		f.set(t, ready)
		f.set(t, r)
		if got := email(); got != "" {
			t.Errorf("%s: %q", r.Access.State, got)
		}
	}
}

// Git that starts between the two writes never has the hub's name without its
// login (CAP-171). A folder in the place of a file stops WriteGitConfig there.
func TestNameIsThereOnlyWithTheLogin(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		from, to Reply
		blocked  func(Setup) string
	}{
		{"signed in", signedOut, ready, Setup.identity},
		{"turned on", turnedOff, ready, Setup.identity},
		{"signed out", ready, signedOut, Setup.gitConfig},
		{"turned off", ready, turnedOff, Setup.gitConfig},
	} {
		f := newFakeNovad(t, c.from)
		path := c.blocked(f.Setup)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := f.WriteGitConfig(c.to); err == nil {
			t.Fatalf("%s: a file was written over a folder", c.name)
		}
		// The other file has to be written already.
		file, want := f.gitConfig(), f.gitConfigFor(c.to)
		if path == file {
			file, want = f.identity(), identityFor(c.to)
		}
		if raw, err := os.ReadFile(file); err != nil || string(raw) != want {
			t.Errorf("%s: %s wasn't written first: %q, %v", c.name, file, raw, err)
		}
	}
}
