package git

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/gittest"
	"glitched-nova/internal/testscript"
)

func writeIn(t *testing.T, dir, name, text string) {
	t.Helper()
	at := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(at, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func removeIn(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
}

// commitRepo is a repository with files in its first commit.
func commitRepo(t *testing.T, files ...string) (*Runner, string) {
	t.Helper()
	gittest.NoIdentity(t)
	dir := t.TempDir()
	gitIn(t, dir, "init", "-b", "main")
	gitIn(t, dir, "config", "user.name", "Ada")
	gitIn(t, dir, "config", "user.email", "ada@example.com")
	for _, f := range files {
		writeIn(t, dir, f, f+"\nis here\n")
	}
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "--allow-empty", "-m", "first")
	return NewRunner(), dir
}

// committed is what the last commit changed, one name after the other.
func committed(t *testing.T, dir string) string {
	t.Helper()
	return oneLine(gitIn(t, dir, "-c", "core.quotepath=false", "show", "--name-status", "--no-renames", "--format="))
}

func oneLine(s string) string {
	return strings.Join(strings.Split(strings.ReplaceAll(s, "\t", " "), "\n"), ",")
}

func commitFiles(t *testing.T, r *Runner, dir string, files, deleted []string) error {
	t.Helper()
	_, err := r.CommitFiles(Asked(t.Context()), dir, "some", files, deleted, CommitOptions{})
	return err
}

// Only the chosen files go into a commit, whatever is staged, and the others stay as
// they are.
func TestCommitFiles(t *testing.T) {
	for name, tc := range map[string]struct {
		files, deleted []string
		commit, left   string // git show --name-status, and git status
	}{
		"a changed file":            {[]string{"a.txt"}, nil, "M a.txt", "M  b.txt,D  gone.txt,R  old.txt -> new.txt,A  staged.txt,?? [x]*.txt,?? sub/c.txt"},
		"one that is staged":        {[]string{"staged.txt"}, nil, "A staged.txt", " M a.txt,M  b.txt,D  gone.txt,R  old.txt -> new.txt,?? [x]*.txt,?? sub/c.txt"},
		"a deleted one":             {nil, []string{"gone.txt"}, "D gone.txt", " M a.txt,M  b.txt,R  old.txt -> new.txt,A  staged.txt,?? [x]*.txt,?? sub/c.txt"},
		"a renamed one":             {[]string{"new.txt"}, []string{"old.txt"}, "A new.txt,D old.txt", " M a.txt,M  b.txt,D  gone.txt,A  staged.txt,?? [x]*.txt,?? sub/c.txt"},
		"new ones, no patterns":     {[]string{"[x]*.txt", "sub/c.txt"}, nil, "A [x]*.txt,A sub/c.txt", " M a.txt,M  b.txt,D  gone.txt,R  old.txt -> new.txt,A  staged.txt"},
		"one staged before changed": {[]string{"b.txt"}, nil, "M b.txt", " M a.txt,D  gone.txt,R  old.txt -> new.txt,A  staged.txt,?? [x]*.txt,?? sub/c.txt"},
		"all of them": {[]string{"a.txt", "b.txt", "new.txt", "staged.txt", "[x]*.txt", "sub/c.txt"}, []string{"gone.txt", "old.txt"},
			"A [x]*.txt,M a.txt,M b.txt,D gone.txt,A new.txt,D old.txt,A staged.txt,A sub/c.txt", ""},
	} {
		for _, form := range []string{"from the top", "from a folder", "with the data folder"} {
			t.Run(name+", "+form, func(t *testing.T) {
				r, dir := commitRepo(t, "a.txt", "b.txt", "gone.txt", "old.txt")
				if form == "with the data folder" {
					writeIn(t, dir, "data/secret", "x")
					r.SetDataDir(filepath.Join(dir, "data"))
				}
				writeIn(t, dir, "a.txt", "changed")
				writeIn(t, dir, "b.txt", "changed")
				writeIn(t, dir, "staged.txt", "staged")
				gitIn(t, dir, "add", "b.txt", "staged.txt")
				gitIn(t, dir, "rm", "-q", "gone.txt")
				gitIn(t, dir, "mv", "old.txt", "new.txt")
				writeIn(t, dir, "[x]*.txt", "new")
				writeIn(t, dir, "sub/c.txt", "new")
				at := dir
				if form == "from a folder" {
					at = filepath.Join(dir, "sub")
				}
				if err := commitFiles(t, r, at, tc.files, tc.deleted); err != nil {
					t.Fatal(err)
				}
				if got := committed(t, dir); got != tc.commit {
					t.Errorf("committed %s, want %s", got, tc.commit)
				}
				if got := oneLine(gitIn(t, dir, "status", "--porcelain", "-uall", "--", ":/", ":(exclude)data")); got != strings.TrimSpace(tc.left) {
					t.Errorf("left %s, want %s", got, tc.left)
				}
			})
		}
	}
}

// What would go into the commit beside the chosen files, or isn't as it was chosen,
// is refused, and the index stays as it is.
func TestCommitFilesRefusesOthers(t *testing.T) {
	becameFolder := func(t *testing.T, dir string) {
		removeIn(t, dir, "config")
		writeIn(t, dir, "config/local.env", "KEY=x")
	}
	becameFile := func(t *testing.T, dir string) { removeIn(t, dir, "sub"); writeIn(t, dir, "sub", "x") }
	for name, tc := range map[string]struct {
		change         func(t *testing.T, dir string)
		files, deleted []string
		want           string // the commit, or a part of the refusal
		refused        bool
	}{
		"a file's place, taken by a folder":  {becameFolder, []string{"config/local.env"}, nil, "config would change too", true},
		"a file that is a folder now":        {becameFolder, []string{"config"}, nil, "config isn't there", true},
		"the deletion alone":                 {becameFolder, nil, []string{"config"}, "D config", false},
		"both":                               {becameFolder, []string{"config/local.env"}, []string{"config"}, "D config,A config/local.env", false},
		"a folder's place, taken by a file":  {becameFile, []string{"sub"}, nil, "sub/a would change too", true},
		"a deleted file that is there again": {func(t *testing.T, dir string) { writeIn(t, dir, "config", "KEY=x") }, nil, []string{"config"}, "is there again", true},
		"a file that is gone":                {func(t *testing.T, dir string) {}, []string{"new"}, nil, "isn't there any more", true},
		"a file without changes":             {func(t *testing.T, dir string) {}, []string{"config"}, nil, "no changes any more", true},
		"a deletion below a link": {func(t *testing.T, dir string) {
			removeIn(t, dir, "sub")
			writeIn(t, dir, "else/a", "not the one")
			if err := os.Symlink("else", filepath.Join(dir, "sub")); err != nil {
				t.Skip(err)
			}
		}, nil, []string{"sub/a"}, "D sub/a", false},
		"a name out of the repository": {func(t *testing.T, dir string) {}, []string{"../x"}, nil, "invalid", true},
	} {
		for _, staged := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				r, dir := commitRepo(t, "config", "sub/a", "other")
				tc.change(t, dir)
				writeIn(t, dir, "other", "changed")
				if staged {
					gitIn(t, dir, "add", "-A")
				}
				head, index := gitIn(t, dir, "rev-parse", "HEAD"), gitIn(t, dir, "ls-files", "-s")
				err := commitFiles(t, r, dir, tc.files, tc.deleted)
				if !tc.refused {
					if err != nil || committed(t, dir) != tc.want {
						t.Fatalf("committed %s, %v", committed(t, dir), err)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), tc.want) || gitIn(t, dir, "rev-parse", "HEAD") != head {
					t.Errorf("staged %v: %v; the last commit has %s", staged, err, committed(t, dir))
				}
				if now := gitIn(t, dir, "ls-files", "-s"); now != index {
					t.Errorf("staged %v: the index was\n%s\nis\n%s", staged, index, now)
				}
			})
		}
	}
}

func TestCommitFilesLeavesTheDataFolder(t *testing.T) {
	r, dir := commitRepo(t, "a.txt", "nova/data/old")
	r.SetDataDir(filepath.Join(dir, "nova/data"))
	writeIn(t, dir, "nova/data/secret", "x")
	head := gitIn(t, dir, "rev-parse", "HEAD")
	for _, name := range []string{"nova/data/secret", "nova/data/old"} {
		if err := commitFiles(t, r, dir, []string{name}, nil); !errors.Is(err, ErrDataDir) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := commitFiles(t, r, dir, nil, []string{"nova/data/old"}); !errors.Is(err, ErrDataDir) {
		t.Errorf("a deletion: %v", err)
	}
	removeIn(t, dir, "nova")
	writeIn(t, dir, "nova", "x")
	if err := commitFiles(t, r, dir, []string{"nova"}, nil); err == nil || gitIn(t, dir, "rev-parse", "HEAD") != head {
		t.Errorf("a file in its place: %v", err)
	}
}

// Files that are staged, also in part, stay so, whether the commit is made or not,
// and what a hook does is as with git commit.
func TestCommitFilesWithHooks(t *testing.T) {
	for name, tc := range map[string]struct {
		hook, script string
		commit       string // or "" if it is refused
		message      string
	}{
		"none":                                   {"post-commit", "true", "M a.txt", "some"},
		"pre-commit refuses":                     {"pre-commit", "echo no >&2; exit 1", "", ""},
		"commit-msg refuses":                     {"commit-msg", "exit 1", "", ""},
		"commit-msg writes":                      {"commit-msg", "echo better > \"$1\"", "M a.txt", "better"},
		"pre-commit formats":                     {"pre-commit", "echo formatted > a.txt; git add a.txt", "M a.txt", "some"},
		"pre-commit adds another":                {"pre-commit", "echo x > made.txt; git add made.txt", "M a.txt,A made.txt", "some"},
		"pre-commit adds a staged":               {"pre-commit", "git add partly.txt", "M a.txt,M partly.txt", "some"},
		"post-commit commits too":                {"post-commit", "[ -e .git/once ] && exit; touch .git/once; echo x > made.txt; git add made.txt; git commit -q -m more", "A made.txt", "more"},
		"post-commit amends":                     {"post-commit", "[ -e .git/once ] && exit; touch .git/once; git commit -q --amend -m better", "M a.txt", "better"},
		"pre-commit sees only chosen":            {"pre-commit", "test \"$(git diff --cached --name-only)\" = a.txt", "M a.txt", "some"},
		"another commit can't be made meanwhile": {"pre-commit", "unset GIT_INDEX_FILE; ! git commit -q --no-verify -m other", "M a.txt", "some"},
	} {
		t.Run(name, func(t *testing.T) {
			r, dir := commitRepo(t, "a.txt", "partly.txt", "staged.txt")
			writeIn(t, dir, "staged.txt", "staged\n")
			writeIn(t, dir, "partly.txt", "staged\n")
			gitIn(t, dir, "add", "-A")
			writeIn(t, dir, "partly.txt", "staged\nand not\n")
			writeIn(t, dir, "a.txt", "changed\n")
			testscript.Write(t, filepath.Join(dir, ".git/hooks", tc.hook), "#!/bin/sh\n"+tc.script+"\n")
			index := gitIn(t, dir, "ls-files", "-s")
			others := gitIn(t, dir, "ls-files", "-s", "partly.txt", "staged.txt")
			err := commitFiles(t, r, dir, []string{"a.txt"}, nil)
			if tc.commit == "" {
				if now := gitIn(t, dir, "ls-files", "-s"); err == nil || gitIn(t, dir, "rev-list", "--count", "HEAD") != "1" || now != index {
					t.Errorf("%v; the index was\n%s\nis\n%s", err, index, now)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got, msg := committed(t, dir), gitIn(t, dir, "log", "-1", "--format=%B"); got != tc.commit || msg != tc.message {
				t.Errorf("committed %s as %q", got, msg)
			}
			if now := gitIn(t, dir, "ls-files", "-s", "partly.txt", "staged.txt"); now != others {
				t.Errorf("the others were staged as\n%s\nare\n%s", others, now)
			}
			if left := gitIn(t, dir, "status", "--porcelain", "a.txt", "made.txt"); left != "" {
				t.Errorf("left %q of what was committed", left)
			}
			if left, _ := filepath.Glob(filepath.Join(dir, ".git", "index?*")); len(left) > 0 {
				t.Errorf("left behind %q", left)
			}
		})
	}
}

func TestCommitFilesIsSignedAndNamed(t *testing.T) {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("no ssh-keygen")
	}
	r, dir, home := bareIdentity(t)
	how := CommitOptions{By: Person{Name: "Ada", Email: "ada@example.com"}, Sign: true}
	writeIn(t, dir, "a.txt", "one") // the first commit of all
	writeIn(t, dir, "b.txt", "one")
	if _, err := r.CommitFiles(Asked(t.Context()), dir, "one", []string{"a.txt"}, nil, how); err == nil || !strings.Contains(err.Error(), "no key to sign with") || strings.Contains(err.Error(), "staged") {
		t.Fatalf("without a key: %v", err)
	}
	if staged := gitIn(t, dir, "ls-files"); staged != "" {
		t.Errorf("staged %s", staged)
	}
	key := filepath.Join(home, "key")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v %s", err, out)
	}
	gitIn(t, dir, "config", "--global", "gpg.format", "ssh")
	gitIn(t, dir, "config", "--global", "user.signingkey", key+".pub")
	sha, err := r.CommitFiles(Asked(t.Context()), dir, "one", []string{"a.txt"}, nil, how)
	if err != nil || sha != gitIn(t, dir, "rev-parse", "HEAD") {
		t.Fatalf("%q, %v", sha, err)
	}
	if raw := gitIn(t, dir, "cat-file", "commit", "HEAD"); !strings.Contains(raw, "BEGIN SSH SIGNATURE") || !strings.Contains(raw, "author Ada <ada@example.com>") {
		t.Errorf("the commit is\n%s", raw)
	}
	if left := gitIn(t, dir, "status", "--porcelain"); left != "?? b.txt" {
		t.Errorf("left %q", left)
	}
}

// Whatever moves HEAD just before the commit, its work isn't undone.
func TestCommitFilesWhileHeadMoves(t *testing.T) {
	r, dir := commitRepo(t, "a.txt", "b.txt")
	writeIn(t, dir, "a.txt", "changed")
	index := gitIn(t, dir, "ls-files", "-s")
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	other := gitIn(t, dir, "commit-tree", "-p", "HEAD", "-m", "other", "HEAD^{tree}")
	mover := filepath.Join(t.TempDir(), "git")
	testscript.Write(t, mover, "#!/bin/sh\nfor a; do [ \"$a\" = commit ] && '"+real+"' update-ref HEAD "+other+"; done\nexec '"+real+"' \"$@\"\n")
	r.gitBin = mover
	if err := commitFiles(t, r, dir, []string{"a.txt"}, nil); err == nil || !strings.Contains(err.Error(), "at the same time") {
		t.Errorf("%v", err)
	}
	if head, now := gitIn(t, dir, "rev-parse", "HEAD"), gitIn(t, dir, "ls-files", "-s"); head != other || now != index {
		t.Errorf("HEAD is %s, want %s; the index was\n%s\nis\n%s", head, other, index, now)
	}
	r.gitBin = real
	if err := commitFiles(t, r, dir, []string{"a.txt"}, nil); err != nil || committed(t, dir) != "M a.txt" {
		t.Errorf("the second time %v, committed %s", err, committed(t, dir))
	}
}

// Git reads the chosen files, and none that didn't change.
func TestCommitFilesReadsOnlyThose(t *testing.T) {
	r, dir := commitRepo(t, "a.txt", "b.txt", "c.txt", "sub/d.txt")
	seen := filepath.Join(t.TempDir(), "read")
	filter := filepath.Join(t.TempDir(), "filter")
	testscript.Write(t, filter, "#!/bin/sh\necho \"$1\" >> '"+seen+"'\nexec cat\n")
	gitIn(t, dir, "config", "filter.seen.clean", "'"+filter+"' %f")
	writeIn(t, dir, ".git/info/attributes", "* filter=seen\n")
	// Git can't tell a file as new as the index from a changed one without reading it.
	for _, name := range []string{"a.txt", "b.txt", "c.txt", "sub/d.txt"} {
		old := time.Now().Add(-time.Hour)
		if err := os.Chtimes(filepath.Join(dir, name), old, old); err != nil {
			t.Fatal(err)
		}
	}
	gitIn(t, dir, "add", "--renormalize", ".")
	if err := os.Remove(seen); err != nil {
		t.Fatal(err)
	}
	writeIn(t, dir, "a.txt", "changed, and longer than it was")
	if err := commitFiles(t, r, dir, []string{"a.txt"}, nil); err != nil {
		t.Fatal(err)
	}
	read, _ := os.ReadFile(seen)
	for _, name := range strings.Fields(string(read)) {
		if name != "a.txt" {
			t.Errorf("read %s", name)
		}
	}
	if len(read) == 0 {
		t.Error("nothing was read: the test sees nothing")
	}
}

// A merge is one commit, with all that it staged or none.
func TestCommitFilesOfAMerge(t *testing.T) {
	r, dir := commitRepo(t, "a.txt", "b.txt")
	gitIn(t, dir, "checkout", "-q", "-b", "side")
	writeIn(t, dir, "a.txt", "side")
	writeIn(t, dir, "b.txt", "side")
	gitIn(t, dir, "commit", "-qam", "side")
	gitIn(t, dir, "checkout", "-q", "main")
	writeIn(t, dir, "a.txt", "main")
	gitIn(t, dir, "commit", "-qam", "main")
	if out, err := exec.Command("git", "-C", dir, "merge", "side").CombinedOutput(); err == nil {
		t.Fatalf("no conflict: %s", out)
	}
	writeIn(t, dir, "a.txt", "both")
	index := gitIn(t, dir, "ls-files", "-s")
	if err := commitFiles(t, r, dir, []string{"a.txt"}, nil); err == nil || !strings.Contains(err.Error(), "b.txt isn't among the chosen files") || gitIn(t, dir, "ls-files", "-s") != index {
		t.Errorf("a part of it: %v", err)
	}
	if err := commitFiles(t, r, dir, []string{"a.txt", "b.txt"}, nil); err != nil {
		t.Fatal(err)
	}
	if parents, left := gitIn(t, dir, "log", "-1", "--format=%P"), gitIn(t, dir, "status", "--porcelain"); len(strings.Fields(parents)) != 2 || left != "" {
		t.Errorf("parents %s, left %q", parents, left)
	}
}

// The changes name each file as it can be chosen, whatever is in the name, and new
// links too, which a commit of all takes.
func TestChangesNameFilesToCommit(t *testing.T) {
	odd := []string{"tab\there", "a \"quoted\" one", "über b/two parts", "with space"}
	r, dir := commitRepo(t, odd...)
	for _, name := range odd {
		writeIn(t, dir, name, "changed")
	}
	if err := os.Symlink("nowhere", filepath.Join(dir, "link")); err != nil {
		t.Skip(err)
	}
	diff, err := r.DiffUncommitted(t.Context(), dir, "")
	if err != nil || len(diff.Files) != len(odd)+1 {
		t.Fatalf("%+v, %v", diff.Files, err)
	}
	var names []string
	for _, f := range diff.Files {
		names = append(names, f.Path)
		if f.Path == "link" && (!strings.Contains(f.Patch, "new file mode 120000") || !strings.Contains(f.Patch, "+nowhere")) {
			t.Errorf("the link's patch is %q", f.Patch)
		}
	}
	if err := commitFiles(t, r, dir, names, nil); err != nil {
		t.Fatal(err)
	}
	if left := gitIn(t, dir, "status", "--porcelain"); left != "" {
		t.Errorf("left %q", left)
	}
}

// A repository can have git hide changes of a submodule. They count all the same.
func TestCommitFilesSeesHiddenSubmodules(t *testing.T) {
	r, dir := commitRepo(t, "a.txt")
	head := gitIn(t, dir, "rev-parse", "HEAD")
	writeIn(t, dir, ".gitmodules", "[submodule \"mod\"]\n\tpath = mod\n\turl = ./mod\n\tignore = all\n")
	gitIn(t, dir, "add", ".gitmodules")
	gitIn(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+head+",mod")
	gitIn(t, dir, "commit", "-qm", "module")
	writeIn(t, dir, "mod/child", "x")
	if err := commitFiles(t, r, dir, []string{"mod/child"}, nil); err == nil || !strings.Contains(err.Error(), "mod would change too") {
		t.Errorf("%v, committed %s", err, committed(t, dir))
	}
}

// The index can't have a file and one below it: the one that is only staged isn't
// lost, also in a merge, or where a hook adds the other.
func TestCommitFilesKeepsOneStagedBelow(t *testing.T) {
	for _, how := range []string{"chosen", "merge", "hook"} {
		r, dir := commitRepo(t, "a.txt")
		writeIn(t, dir, "new/child", "staged only")
		gitIn(t, dir, "add", "new/child")
		removeIn(t, dir, "new")
		writeIn(t, dir, "new", "x")
		writeIn(t, dir, "a.txt", "changed")
		child, name := gitIn(t, dir, "ls-files", "-s", "new/child"), "new"
		switch how {
		case "merge":
			writeIn(t, dir, ".git/MERGE_HEAD", gitIn(t, dir, "rev-parse", "HEAD")+"\n")
		case "hook":
			testscript.Write(t, filepath.Join(dir, ".git/hooks/pre-commit"), "#!/bin/sh\ngit add -A\n")
			name = "a.txt"
		}
		err := commitFiles(t, r, dir, []string{name}, nil)
		if how == "hook" && (err != nil || committed(t, dir) != "M a.txt,A new") || how != "hook" && (err == nil || !strings.Contains(err.Error(), "new/child is staged")) {
			t.Errorf("%s: %v, committed %s", how, err, committed(t, dir))
		}
		if now := gitIn(t, dir, "ls-files", "-s", "new/child"); now != child {
			t.Errorf("%s: %q was staged, now %q", how, child, now)
		}
	}
}

// A commit that is taken back, or is on another branch than it was meant for, isn't
// reported as made: what follows would push something else.
func TestCommitFilesSaysWhereTheCommitIs(t *testing.T) {
	for _, tc := range []struct{ hook, script, want, left string }{
		{"post-commit", "git reset -q --soft HEAD^", "HEAD was moved", " M a.txt"},
		// Another commit in its place, whose files aren't staged for the user.
		{"post-commit", "git reset -q --soft $(git commit-tree -p HEAD^ -m other $(git rev-parse HEAD^{tree}:sub))", "HEAD was moved", "-"},
		{"pre-commit", "git branch other; git symbolic-ref HEAD refs/heads/other", "on other", ""},
	} {
		hook := tc.hook
		r, dir := commitRepo(t, "a.txt", "sub/a")
		index := gitIn(t, dir, "ls-files", "-s")
		writeIn(t, dir, "a.txt", "changed")
		testscript.Write(t, filepath.Join(dir, ".git/hooks", hook), "#!/bin/sh\n"+tc.script+"\n")
		if err := commitFiles(t, r, dir, []string{"a.txt"}, nil); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", hook, err)
		}
		if now := gitIn(t, dir, "ls-files", "-s"); hook == "post-commit" && now != index {
			t.Errorf("%s: the index was\n%s\nis\n%s", hook, index, now)
		}
		if left := oneLine(gitIn(t, dir, "status", "--porcelain")); tc.left != "-" && left != strings.TrimSpace(tc.left) {
			t.Errorf("%s: left %q", hook, left)
		}
	}
}

// A staged deletion isn't in the way of what a hook puts in its place.
func TestCommitFilesPastAStagedDeletion(t *testing.T) {
	r, dir := commitRepo(t, "a.txt", "path/child")
	gitIn(t, dir, "rm", "-q", "path/child")
	writeIn(t, dir, "path", "x")
	writeIn(t, dir, "a.txt", "changed")
	testscript.Write(t, filepath.Join(dir, ".git/hooks/pre-commit"), "#!/bin/sh\ngit add -A\n")
	if err := commitFiles(t, r, dir, []string{"a.txt"}, nil); err != nil {
		t.Fatal(err)
	}
	if left := gitIn(t, dir, "status", "--porcelain"); left != "" {
		t.Errorf("committed %s, left %q", committed(t, dir), left)
	}
}

// HEAD that is moved away and back is no reason to take what it had meanwhile.
func TestCommitFilesWhileHeadMovesTwice(t *testing.T) {
	r, dir := commitRepo(t, "a.txt", "sub/a")
	index := gitIn(t, dir, "ls-files", "-s")
	writeIn(t, dir, "a.txt", "changed")
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	was := filepath.Join(dir, ".git/was")
	testscript.Write(t, filepath.Join(dir, ".git/hooks/post-commit"), "#!/bin/sh\ngit rev-parse HEAD > .git/was\ngit reset -q --soft $(git commit-tree -p HEAD^ -m other $(git rev-parse HEAD^{tree}:sub))\n")
	mover := filepath.Join(t.TempDir(), "git")
	testscript.Write(t, mover, "#!/bin/sh\nfor a; do [ \"$a\" = diff-index ] && [ -e '"+was+"' ] && '"+real+"' -C '"+dir+"' update-ref HEAD $(cat '"+was+"'); done\nexec '"+real+"' \"$@\"\n")
	r.gitBin = mover
	if err := commitFiles(t, r, dir, []string{"a.txt"}, nil); err == nil || !strings.Contains(err.Error(), "HEAD was moved") {
		t.Errorf("%v", err)
	}
	if now := gitIn(t, dir, "ls-files", "-s"); now != index || committed(t, dir) != "M a.txt" {
		t.Errorf("HEAD has %s; the index was\n%s\nis\n%s", committed(t, dir), index, now)
	}
}
