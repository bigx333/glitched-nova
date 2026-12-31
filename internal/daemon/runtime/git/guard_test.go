package git

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/testscript"
)

// trapRepo is a repository that names a program wherever git takes one. Each
// writes its name to hits.
type trapRepo struct {
	t    *testing.T
	root string
	dir  string
}

func (r *trapRepo) git(dir string, args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r *trapRepo) write(name, text string, mode os.FileMode) {
	r.t.Helper()
	path := filepath.Join(r.root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if mode&0o100 != 0 {
		testscript.Write(r.t, path, text)
	} else if err := os.WriteFile(path, []byte(text), mode); err != nil {
		r.t.Fatal(err)
	}
}

func (r *trapRepo) trap(name, then string) string {
	return strings.TrimSpace(fmt.Sprintf("sh '%s/trap' %s %s", r.root, name, then))
}

func (r *trapRepo) hits() []string {
	raw, _ := os.ReadFile(filepath.Join(r.root, "hits"))
	hits := strings.Fields(string(raw))
	slices.Sort(hits)
	return slices.Compact(hits)
}

func (r *trapRepo) forget() { _ = os.Remove(filepath.Join(r.root, "hits")) }

// change makes git read the files again.
func (r *trapRepo) change() {
	r.t.Helper()
	r.write("repo/a.txt", "one\ntwo\n", 0o644)
	r.write("repo/inner/README.md", "# Widget\nline 2\n", 0o644)
	later := time.Now().Add(time.Hour)
	for _, f := range []string{"a.txt", "inner/README.md"} {
		if err := os.Chtimes(filepath.Join(r.dir, f), later, later); err != nil {
			r.t.Fatal(err)
		}
	}
}

func isolateGitConfig(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(path, []byte("[user]\n\tname = Test\n\temail = test@example.com\n[init]\n\tdefaultBranch = main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", path)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	// These win over core.sshCommand, and `go test` can set the first.
	for _, k := range []string{"GIT_SSH_COMMAND", "GIT_SSH"} {
		t.Setenv(k, "") // Puts the old value back after the test.
		_ = os.Unsetenv(k)
	}
	return path
}

func newTrapRepo(t *testing.T) *trapRepo {
	t.Helper()
	isolateGitConfig(t)
	root := canonicalPath(t.TempDir())
	r := &trapRepo{t: t, root: root, dir: filepath.Join(root, "repo")}
	r.write("trap", "echo \"$1\" >> '"+root+"/hits'\nshift\n[ $# = 0 ] || exec \"$@\"\n", 0o755)
	r.write("repo/inner/README.md", "# Widget\n", 0o644)
	inner := filepath.Join(r.dir, "inner")
	r.git(inner, "init")
	r.git(inner, "add", ".")
	r.git(inner, "commit", "-m", "inner")
	r.git(r.dir, "init")
	r.write("repo/.gitattributes", "*.txt filter=evil diff=evil merge=evil\n", 0o644)
	r.write("repo/a.txt", "one\n", 0o644)
	r.git(r.dir, "-c", "advice.addEmbeddedRepo=false", "add", ".")
	r.git(r.dir, "commit", "-m", "traps")
	r.git(r.dir, "branch", "side")
	r.git(root, "init", "--bare", "remote.git")
	r.git(r.dir, "remote", "add", "origin", root+"/remote.git")
	r.git(r.dir, "push", "origin", "main")

	for _, h := range []string{"pre-commit", "commit-msg", "post-commit", "post-checkout", "pre-push", "reference-transaction", "post-index-change"} {
		r.write("hooks/"+h, "#!/bin/sh\n"+r.trap("hook-"+h, "")+"\n", 0o755)
	}
	for _, p := range []string{"askpass", "ext", "gpg", "proxy"} {
		r.write(p, "#!/bin/sh\n"+r.trap(p, "")+"\n", 0o755)
	}
	for _, kv := range [][2]string{
		{"core.sshCommand", r.trap("ssh", "")}, {"core.askPass", root + "/askpass"}, {"core.gitProxy", root + "/proxy"},
		{"core.editor", r.trap("editor", "")}, {"core.pager", r.trap("pager", "cat")}, {"core.alternateRefsCommand", r.trap("alternates", "")},
		{"credential.helper", "!" + r.trap("credential", "")}, {"diff.external", r.trap("diff", "")}, {"diff.evil.command", r.trap("diff", "")},
		{"diff.evil.textconv", r.trap("textconv", "cat")}, {"filter.evil.clean", r.trap("clean", "cat")}, {"filter.evil.smudge", r.trap("smudge", "cat")},
		{"filter.evil.required", "true"}, {"merge.evil.driver", r.trap("merge", "")}, {"gpg.program", root + "/gpg"}, {"commit.gpgSign", "true"}, {"log.showSignature", "true"},
		{"remote.origin.uploadpack", r.trap("uploadpack", "git-upload-pack")}, {"remote.origin.receivepack", r.trap("receivepack", "git-receive-pack")},
		{"protocol.ext.allow", "always"}, {"remote.ext.url", "ext::" + root + "/ext"}, {"remote.ssh.url", "ssh://nobody@127.0.0.1:1/a"}, {"remote.git.url", "git://127.0.0.1:1/a"},
		{"hook.evil.command", r.trap("configured-hook", "")}, {"hook.evil.event", "post-index-change"}, {"core.hooksPath", root + "/hooks"},
		{"submodule.recurse", "true"}, {"gc.auto", "1"}, {"submodule.inner.ignore", "none"},
		{"core.fsmonitor", r.trap("fsmonitor", "")},
	} {
		r.git(r.dir, "config", kv[0], kv[1])
	}
	r.git(inner, "config", "core.fsmonitor", r.trap("inner-fsmonitor", ""))
	r.git(inner, "config", "filter.evil.clean", r.trap("inner-clean", "cat"))
	r.write("repo/inner/.git/info/attributes", "* filter=evil\n", 0o644)
	r.change()
	r.forget()
	return r
}

func TestGuardOwnCommandsStartNoRepositoryPrograms(t *testing.T) {
	ctx := t.Context()
	r := newTrapRepo(t)
	run := NewRunner()
	none := func(what string) {
		t.Helper()
		if h := r.hits(); len(h) > 0 {
			t.Errorf("%s started %v", what, h)
		}
		r.forget()
	}

	st, err := run.Status(ctx, r.dir)
	if err != nil || !slices.Contains(st.Modified, "a.txt") || st.Branch != "main" {
		t.Errorf("status: %+v, %v", st, err)
	}
	none("Status")
	diff, err := run.DiffUncommitted(ctx, r.dir, "")
	if err != nil || len(diff.Files) == 0 || !strings.Contains(diff.Files[0].Patch, "+two") {
		t.Errorf("diff: %+v, %v", diff, err)
	}
	none("DiffUncommitted")
	if _, err := run.Log(ctx, r.dir, 5); err != nil {
		t.Error(err)
	}
	none("Log")
	if id, err := run.CheckoutIdentity(ctx, r.dir); err != nil || !id.Dirty {
		t.Errorf("identity: %+v, %v", id, err)
	}
	none("CheckoutIdentity")
	wts := NewWorktreeManager(run, filepath.Join(r.root, "data"), "")
	wt, err := wts.Ensure(ctx, EnsureWorktreeParams{RepoPath: r.dir, ThreadID: "t", Name: "w", BaseBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(filepath.Join(wt.Path, "a.txt")); string(raw) != "one\n" {
		t.Errorf("worktree has %q", raw)
	}
	none("Ensure")
	if err := wts.Delete(ctx, r.dir, wt.Path, DeleteOptions{DeleteBranch: true}); err != nil {
		t.Error(err)
	}
	none("Delete")

	// Storing a file without the filter it needs could publish what it hides.
	if _, err := run.Commit(ctx, r.dir, "by Nova", nil); err == nil || !strings.Contains(err.Error(), "clean filter 'evil' failed") {
		t.Errorf("commit without its filter: %v", err)
	}
	none("Commit")

	// The same command with and without the guard: the second shows that the
	// trap works.
	missing := strings.Repeat("1", 40)
	for _, c := range []struct {
		fires string
		args  []string
	}{
		{"inner-fsmonitor", []string{"status", "--porcelain=v1", "-z"}},
		{"diff", []string{"diff", "HEAD"}},
		{"clean", []string{"diff", "--name-only", "-z", "HEAD", "--"}},
		{"textconv", []string{"log", "-p", "-n1"}},
		{"fsmonitor", []string{"ls-files", "--others", "--exclude-standard"}},
		{"uploadpack", []string{"ls-remote", "--heads", "origin"}},
		{"uploadpack", []string{"fetch", "origin", "main"}},
		{"ssh", []string{"ls-remote", "ssh"}},
		{"proxy", []string{"ls-remote", "git"}},
		{"ext", []string{"ls-remote", "ext"}},
		{"receivepack", []string{"push", "origin", "HEAD:refs/heads/new"}},
		{"smudge", []string{"read-tree", "--reset", "-u", "HEAD"}},
		{"hook-post-checkout", []string{"checkout", "-B", "again"}},
		{"hook-pre-commit", []string{"commit", "--allow-empty", "-m", "x"}},
		{"", []string{"config", "remote.origin.promisor", "true"}},
		{"uploadpack", []string{"cat-file", "-e", missing + "^{commit}"}},
		{"uploadpack", []string{"diff-tree", "HEAD", missing}},
	} {
		r.change()
		r.forget()
		_, _, _ = run.Run(ctx, r.dir, PriorityInteractive, nil, c.args...)
		none(strings.Join(c.args, " "))
		r.change()
		_, _, _ = run.Run(Asked(ctx), r.dir, PriorityInteractive, nil, c.args...)
		if c.fires != "" && !slices.Contains(r.hits(), c.fires) {
			t.Errorf("%v without the guard started %v, not %s", c.args, r.hits(), c.fires)
		}
		r.forget()
	}
}

func TestGuardLeavesAskedCommandsAlone(t *testing.T) {
	ctx := Asked(t.Context())
	r := newTrapRepo(t)
	run := NewRunner()
	r.git(r.dir, "config", "commit.gpgSign", "false")
	sha, err := run.Commit(ctx, r.dir, "asked for", []string{"a.txt"})
	if err != nil || r.git(r.dir, "rev-parse", "HEAD") != sha {
		t.Fatalf("commit: %s, %v", sha, err)
	}
	if err := run.Push(ctx, r.dir, "origin", "main", false); err != nil {
		t.Fatal(err)
	}
	if err := run.Checkout(ctx, r.dir, "side", false); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"hook-pre-commit", "clean", "hook-pre-push", "hook-post-checkout", "smudge"} {
		if !slices.Contains(r.hits(), want) {
			t.Errorf("%s did not run: %v", want, r.hits())
		}
	}
}

func TestGuardKeepsUsersAndKnownFilters(t *testing.T) {
	bin := t.TempDir()
	// Stands in for Git LFS: a pointer in the repository, the content in the work tree.
	testscript.Write(t, filepath.Join(bin, "git-lfs"), "#!/bin/sh\nif [ \"$1\" = push ]; then echo \"$@\" >> \"$LFS_LOG\"; elif [ \"$1\" = clean ]; then sed 's/^content /pointer /'; else sed 's/^pointer /content /'; fi\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, scope := range []string{"--global", "--local"} {
		t.Run(scope, func(t *testing.T) {
			isolateGitConfig(t)
			ctx, run := t.Context(), NewRunner()
			root := canonicalPath(t.TempDir())
			r := &trapRepo{t: t, root: root, dir: filepath.Join(root, "repo")}
			r.write("repo/.gitattributes", "*.bin filter=lfs\n", 0o644)
			r.write("repo/a.bin", "content 1\n", 0o644)
			r.git(r.dir, "init")
			r.git(r.dir, "config", scope, "filter.lfs.clean", "git-lfs clean -- %f")
			r.git(r.dir, "config", scope, "filter.lfs.smudge", "git-lfs smudge -- %f")
			r.git(r.dir, "config", scope, "filter.lfs.required", "true")
			if _, err := run.Commit(ctx, r.dir, "one", nil); err != nil {
				t.Fatal(err)
			}
			if got := r.git(r.dir, "cat-file", "blob", "HEAD:a.bin"); got != "pointer 1" {
				t.Errorf("stored %q", got)
			}
			wts := NewWorktreeManager(run, filepath.Join(root, "data"), "")
			wt, err := wts.Ensure(ctx, EnsureWorktreeParams{RepoPath: r.dir, ThreadID: "t", Name: "w", BaseBranch: "main"})
			if err != nil {
				t.Fatal(err)
			}
			if raw, _ := os.ReadFile(filepath.Join(wt.Path, "a.bin")); string(raw) != "content 1\n" {
				t.Errorf("worktree has %q", raw)
			}
			// Nova's own pushes run no pre-push hook, so it sends the files itself.
			log := filepath.Join(root, "lfs.log")
			t.Setenv("LFS_LOG", log)
			if err := run.PushLFS(ctx, r.dir, "HEAD"); err != nil {
				t.Fatal(err)
			}
			if raw, _ := os.ReadFile(log); string(raw) != "push origin HEAD\n" {
				t.Errorf("git-lfs got %q", raw)
			}
		})
	}
}

func TestGuardHoldsForGH(t *testing.T) {
	r := newTrapRepo(t)
	r.write("gh", "#!/bin/sh\ngit status --porcelain\n", 0o755)
	out, err := NewPullsClient(nil, WithGHBinary(filepath.Join(r.root, "gh"))).runGH(t.Context(), r.dir, "pr", "list")
	if err != nil || !strings.Contains(string(out), "a.txt") {
		t.Errorf("gh: %q, %v", out, err)
	}
	if h := r.hits(); len(h) > 0 {
		t.Errorf("git under gh started %v", h)
	}
}

func TestGuardAnswers(t *testing.T) {
	const ours, theirs = true, false
	for _, c := range []struct {
		all  []configEntry
		key  string
		want []string
	}{
		{[]configEntry{{theirs, "filter.x.clean", "evil"}}, "filter.x.clean", []string{""}},
		{[]configEntry{{theirs, "filter.x.clean", "evil"}}, "filter.x.required", []string{"false"}},
		{[]configEntry{{ours, "filter.x.clean", "good"}, {theirs, "filter.x.clean", "evil"}}, "filter.x.clean", []string{"good"}},
		{[]configEntry{{ours, "filter.x.clean", "good"}}, "filter.x.clean", nil},
		{[]configEntry{{theirs, "filter.lfs.clean", "git-lfs clean -- %f"}, {theirs, "filter.lfs.clean", "evil"}}, "filter.lfs.clean", []string{""}},
		{[]configEntry{{theirs, "filter.lfs.clean", "evil"}, {theirs, "filter.lfs.clean", "git-lfs clean -- %f"}}, "filter.lfs.clean", []string{""}},
		{[]configEntry{{ours, "credential.helper", "osxkeychain"}, {theirs, "credential.helper", "!evil"}, {theirs, "credential.helper", "store"}}, "credential.helper", []string{"", "osxkeychain", "store"}},
		{[]configEntry{{theirs, "protocol.allow", "always"}}, "protocol.ext.allow", []string{"never"}},
		{[]configEntry{{ours, "protocol.ext.allow", "always"}, {theirs, "protocol.file.allow", "always"}}, "protocol.ext.allow", []string{"always"}},
		{[]configEntry{{theirs, "gpg.ssh.program", "evil"}}, "gpg.ssh.program", []string{"ssh-keygen"}},
	} {
		var got []string
		for _, s := range answerConfig(c.all).settings {
			if s.key == c.key {
				got = append(got, s.value)
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%+v: %s = %q, want %q", c.all, c.key, got, c.want)
		}
	}

	check := func(name string, f func(string) (string, bool), good, bad []string) {
		for _, v := range good {
			if _, ok := f(v); !ok {
				t.Errorf("%s refuses %q", name, v)
			}
		}
		for _, v := range bad {
			if _, ok := f(v); ok {
				t.Errorf("%s accepts %q", name, v)
			}
		}
	}
	check("knownFilter", knownFilter,
		[]string{"git-lfs clean -- %f", "git-lfs filter-process", `"git-crypt" clean`, `"/usr/local/bin/git-crypt" smudge --key-name=work`},
		[]string{"git-lfs clean; evil", "git-lfs $(evil)", "git-lfs `evil`", "evil git-lfs", "git-lfs\nevil", "", "git-lfs clean > x"})
	check("plainSSH", plainSSH,
		[]string{"ssh", "ssh -i ~/.ssh/work", "ssh -i '/a/b' -o IdentitiesOnly=yes -p 22"},
		[]string{"ssh -o ProxyCommand=evil", "ssh -F cfg", "ssh -i a;evil", "/repo/ssh", "ssh -i", "evil", "", "ssh -i -oProxyCommand=evil", "ssh -I lib"})
	check("namedHelper", func(v string) (string, bool) { return v, namedHelper.MatchString(v) },
		[]string{"store", "osxkeychain", ""},
		[]string{"!evil", "/repo/evil", "store --file=x", "../evil", "store\n!evil"})
	if v, _ := knownFilter("/repo/git-lfs clean"); v != "git-lfs clean" {
		t.Errorf("a filter's path must go, got %q", v)
	}
}

func TestGuardRefusesWhatItCannotAnswer(t *testing.T) {
	isolateGitConfig(t)
	root := canonicalPath(t.TempDir())
	r := &trapRepo{t: t, root: root, dir: filepath.Join(root, "repo")}
	r.write("repo/a.txt", "one\n", 0o644)
	r.git(r.dir, "init")
	f, err := os.OpenFile(filepath.Join(r.dir, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("[filter \"\xff\"]\n\tclean = evil\n")
	_ = f.Close()
	if _, err := NewRunner().Status(context.Background(), r.dir); err == nil {
		t.Error("a program under a name that isn't UTF-8 must be refused")
	}

	r.write("old-git", "#!/bin/sh\nprintf 'global\\0user.name\\nx\\0'\n", 0o755)
	_, err = NewRunner(WithGitBinary(filepath.Join(root, "old-git"))).RunText(context.Background(), "", PriorityInteractive, nil, "status")
	if err == nil || !strings.Contains(err.Error(), "needs git 2.31") {
		t.Errorf("an old git: %v", err)
	}
}

// A new branch has no upstream that git could push to.
func TestPushOfANewBranchSetsItsUpstream(t *testing.T) {
	ctx := Asked(context.Background())
	base := t.TempDir()
	run := NewRunner()
	for _, args := range [][]string{{"init", "-q", "--bare", "origin.git"}, {"init", "-q", "work"}} {
		if _, _, err := run.Run(ctx, base, PriorityInteractive, nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	work := filepath.Join(base, "work")
	for _, args := range [][]string{
		{"-c", "user.name=T", "-c", "user.email=t@nova.local", "commit", "-q", "--allow-empty", "-m", "x"},
		{"remote", "add", "origin", filepath.Join(base, "origin.git")},
		{"checkout", "-q", "-b", "feature"},
	} {
		if _, _, err := run.Run(ctx, work, PriorityInteractive, nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := run.Push(ctx, work, "", "", true); err != nil {
		t.Fatal(err)
	}
	if up, err := run.RunText(ctx, work, PriorityInteractive, nil, "rev-parse", "--abbrev-ref", "feature@{upstream}"); err != nil || up != "origin/feature" {
		t.Fatalf("upstream = %q, %v", up, err)
	}
}
