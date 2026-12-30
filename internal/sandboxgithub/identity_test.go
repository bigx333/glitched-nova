package sandboxgithub

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The hub's identity is only for commits that would have none: the
// repository's, the user's and the machine's own go before it (CAP-147).
func TestOwnIdentityGoesBeforeTheHubs(t *testing.T) {
	t.Parallel()
	hub := ready.Name + " <" + ready.Email + ">"
	file := func(text string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "config")
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	own := file("[user]\n\tname = Ada\n\temail = ada@example.com\n")
	for _, c := range []struct {
		name  string
		env   map[string]string // Before novad starts.
		repo  string            // The repository's address.
		after string            // The user's global config.
		want  string
	}{
		{name: "nobody", want: hub},
		{name: "nobody, with system configs", env: map[string]string{"GIT_CONFIG_NOSYSTEM": "", "GIT_CONFIG_SYSTEM": file("")}, want: hub},
		{name: "repository", repo: "work@example.com", want: ready.Name + " <work@example.com>"},
		{name: "user", after: own, want: "Ada <ada@example.com>"},
		{name: "repository and user", repo: "work@example.com", after: own, want: "Ada <work@example.com>"},
		{name: "machine", env: map[string]string{"GIT_CONFIG_NOSYSTEM": "0", "GIT_CONFIG_SYSTEM": own}, want: "Ada <ada@example.com>"},
		{name: "machine turned off", env: map[string]string{"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_SYSTEM": own}, want: hub},
	} {
		f := newFakeNovad(t, ready)
		base := isolatedGitEnv(t, c.env)
		start := func(env []string) []string {
			t.Helper()
			get := IO{Environ: lastWins(env)}.getenv
			if err := f.Prepare(func(k string) (string, bool) {
				return get(k), slices.ContainsFunc(env, func(e string) bool { return strings.HasPrefix(e, k+"=") })
			}); err != nil {
				t.Fatal(err)
			}
			for k, v := range f.Env(get) {
				env = append(env, k+"="+v)
			}
			return lastWins(env)
		}
		env := start(base)
		check := func(when string, env []string, want string) {
			t.Helper()
			if c.after != "" {
				env = lastWins(append(env, "GIT_CONFIG_GLOBAL="+c.after))
			}
			repo := t.TempDir()
			runGit(t, env, repo, "", "init", "-q")
			if c.repo != "" {
				runGit(t, env, repo, "", "config", "user.email", c.repo)
			}
			if out, errs, code := run(t, env, repo, "", "git", "commit", "-q", "--allow-empty", "-m", "x"); code != 0 {
				t.Errorf("%s, %s: %s%s", c.name, when, out, errs)
				return
			}
			if got := runGit(t, env, repo, "", "log", "-1", "--format=%an <%ae>"); got != want {
				t.Errorf("%s, %s: the commit is by %s, want %s", c.name, when, got, want)
			}
		}
		check("at first", env, c.want)

		// What someone sets for the machine from an agent stays, also when
		// novad starts again, from the environment of the one before or anew.
		runGit(t, env, "", "", "config", "--system", "core.abbrev", "9")
		for when, again := range map[string][]string{"started by the last one": start(env), "started again": start(base)} {
			check(when, again, c.want)
			if got := runGit(t, again, "", "", "config", "core.abbrev"); got != "9" {
				t.Errorf("%s, %s: the machine's setting is %q", c.name, when, got)
			}
			if got := runGit(t, again, "", helperInput, "credential", "fill"); !strings.Contains(got, "password="+testToken) {
				t.Errorf("%s, %s: no login: %q", c.name, when, got)
			}
		}
	}
}

// The machine's config can be turned off between two starts, which leaves what
// was added (CAP-147).
func TestMachineConfigIsTurnedOffLater(t *testing.T) {
	t.Parallel()
	f := newFakeNovad(t, ready)
	machine := filepath.Join(t.TempDir(), "machine")
	if err := os.WriteFile(machine, []byte("[user]\n\temail = machine@example.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := f.environ(t, nil)
	more := filepath.Join(t.TempDir(), "more")
	if err := os.WriteFile(more, []byte("[core]\n\tabbrev = 9\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, env, "", "", "config", "--system", "--add", "include.path", more)
	runGit(t, env, "", "", "config", "--system", "init.defaultBranch", "trunk")
	for _, c := range []struct{ system, want string }{{machine, "machine@example.com"}, {"", ready.Email}, {machine, "machine@example.com"}} {
		if err := f.Prepare(func(k string) (string, bool) {
			return map[string]string{"GIT_CONFIG_SYSTEM": c.system}[k], k == "GIT_CONFIG_SYSTEM"
		}); err != nil {
			t.Fatal(err)
		}
		if got := runGit(t, env, "", "", "config", "user.email"); got != c.want {
			t.Errorf("with %q: %s, want %s", c.system, got, c.want)
		}
		if got := runGit(t, env, "", "", "config", "--get-regexp", "^(core.abbrev|init.defaultbranch)$"); got != "core.abbrev 9\ninit.defaultbranch trunk" {
			t.Errorf("with %q, what was added is %q", c.system, got)
		}
	}
}

// A sandbox keeps an identity while its novad is replaced, and has none left
// once the hub has no login (CAP-147).
func TestIdentityOfAnOlderNovad(t *testing.T) {
	t.Parallel()
	f := newFakeNovad(t, signedOut)
	older := "[url \"https://github.com/\"]\n\tinsteadOf = git@github.com:\n[user]\n\tname = Older\n\temail = older@example.com\n"
	if err := os.WriteFile(f.gitConfig(), []byte(older), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := f.Prepare(func(string) (string, bool) { return "", false }); err != nil {
		t.Fatal(err)
	}
	env := f.environ(t, nil)
	email := func() string {
		out, _, _ := run(t, env, "", "", "git", "config", "user.email")
		return strings.TrimSpace(out)
	}
	if got := email(); got != "older@example.com" {
		t.Errorf("before the hub answers: %q", got)
	}
	repo := t.TempDir()
	runGit(t, env, repo, "", "init", "-q")
	runGit(t, env, repo, "", "config", "user.email", "work@example.com")
	if got := runGit(t, env, repo, "", "config", "user.email"); got != "work@example.com" {
		t.Errorf("before the hub answers, the repository's address loses to %q", got)
	}
	if got := runGit(t, env, "", "", "ls-remote", "--get-url", "git@github.com:o/r.git"); got != "https://github.com/o/r.git" {
		t.Errorf("before the hub answers, the address is %q", got)
	}
	f.set(t, ready)
	if got := email(); got != ready.Email {
		t.Errorf("after the hub's answer: %q", got)
	}
	for _, name := range []string{f.gitConfig(), f.identity(), f.systemConfig()} {
		if raw, err := os.ReadFile(name); err != nil || strings.Contains(string(raw), testToken) {
			t.Errorf("%s has the login, or can't be read: %v", name, err)
		}
	}
	for _, r := range []Reply{signedOut, turnedOff} {
		f.set(t, ready)
		f.set(t, r)
		if got := email(); got != "" {
			t.Errorf("%s: %q", r.Access.State, got)
		}
	}
}
