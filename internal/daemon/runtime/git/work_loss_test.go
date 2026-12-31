package git

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

type lossRig struct {
	*testing.T
	m        *WorktreeManager
	repo, wt string
}

func newLossRig(t *testing.T) *lossRig {
	r := NewRunner()
	repo := initTestRepo(t, r)
	data := t.TempDir()
	m := NewWorktreeManager(r, data, filepath.Join(data, "worktrees"))
	wt, err := m.Ensure(t.Context(), EnsureWorktreeParams{RepoPath: repo, Name: "work", Branch: "nova/work", NoRift: true})
	if err != nil {
		t.Fatal(err)
	}
	return &lossRig{t, m, repo, wt.Path}
}

func (r *lossRig) put(name, text string) {
	r.Helper()
	at := filepath.Join(r.wt, name)
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		r.Fatal(err)
	}
	if err := os.WriteFile(at, []byte(text), 0o644); err != nil {
		r.Fatal(err)
	}
}

func (r *lossRig) look() protocol.WorkLoss {
	r.Helper()
	l, err := r.m.WorkLoss(r.Context(), r.repo, r.wt)
	if err != nil {
		r.Fatal(err)
	}
	return l
}

func TestWorkLossNamesWhatGoes(t *testing.T) {
	for name, c := range map[string]struct {
		do   func(r *lossRig)
		want string // part of what the user reads, or "" if nothing is lost
		not  string
	}{
		"nothing": {do: func(r *lossRig) {}},
		"Nova's own files": {do: func(r *lossRig) {
			r.put(".nova/drive/.gitignore", "*\n")
			r.put(".nova/drive/thr_1/user/notes.md", "x")
			r.put(".nova/artifacts/.gitignore", "*\n")
			r.put(".nova/artifacts/thr_1/shot.png", "x")
		}},
		"an edit":            {do: func(r *lossRig) { r.put("README.md", "mine\n") }, want: "Not committed: 1 file (README.md)."},
		"a file beside Nova": {do: func(r *lossRig) { r.put(".nova/mine.txt", "x") }, want: ".nova/mine.txt"},
		"a hidden new file": {do: func(r *lossRig) {
			gitIn(r.T, r.wt, "config", "status.showUntrackedFiles", "no")
			r.put("new dir/ü.txt", "x")
		}, want: "Not committed: 1 file (new dir/ü.txt)."},
		"a renamed file": {do: func(r *lossRig) { gitIn(r.T, r.wt, "mv", "README.md", "LIESMICH.md") }, want: "1 file (LIESMICH.md)"},
		"many": {do: func(r *lossRig) {
			for _, n := range strings.Split("abcdefg", "") {
				r.put(n, n)
			}
		}, want: "7 files (a, b, c, d, e and 2 more)"},
		"ignored files": {do: func(r *lossRig) {
			r.put(".gitignore", ".env\ncache/\n")
			gitIn(r.T, r.wt, "add", ".gitignore")
			gitIn(r.T, r.wt, "commit", "-qm", "Ignore")
			gitIn(r.T, r.repo, "update-ref", "refs/remotes/origin/work", gitIn(r.T, r.wt, "rev-parse", "HEAD"))
			r.put(".env", "KEY=1")
			r.put("cache/a", "x")
			r.put("cache/b", "x")
		}, want: "Ignored by Git: 2 entries (.env, cache/).", not: "Not pushed"},
		"commits": {do: func(r *lossRig) { gitIn(r.T, r.wt, "commit", "-q", "--allow-empty", "-m", "Finish it") },
			want: "Not pushed: 1 commit (“Finish it”). They stay in the project's repository on the branch nova/work."},
		"commits on no branch": {do: func(r *lossRig) {
			gitIn(r.T, r.wt, "checkout", "-q", "--detach")
			gitIn(r.T, r.wt, "commit", "-q", "--allow-empty", "-m", "Try it")
		}, want: "1 commit (“Try it”). They are on no branch, so they go too."},
		"a broken repository": {do: func(r *lossRig) { r.put(".git", "gitdir: /nowhere\n") }, want: "Nova couldn't check it"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newLossRig(t)
			c.do(r)
			l := r.look()
			text := l.Consequences()
			if (l.ID != "") != (c.want != "") || !strings.Contains(text, c.want) || (c.not != "" && strings.Contains(text, c.not)) {
				t.Fatalf("got %+v:\n%s\nwant %q", l, text, c.want)
			}
			if again := r.look(); again.ID != l.ID {
				t.Error("the ID changes by itself")
			}
			err := r.m.Delete(t.Context(), r.repo, r.wt, DeleteOptions{})
			if c.want == "" {
				if err != nil || isThere(r.wt) {
					t.Fatalf("nothing would be lost, but: %v", err)
				}
				return
			}
			if l.Unchecked != "" {
				if err == nil || !isThere(r.wt) {
					t.Fatalf("it wasn't refused: %v", err)
				}
				return
			}
			if got := protocol.WorkLossesToConfirm(err); len(got) != 1 || got[0].ID != l.ID || !isThere(r.wt) {
				t.Fatalf("it wasn't refused: %v", err)
			}
			if err := r.m.Delete(t.Context(), r.repo, r.wt, DeleteOptions{LoseWork: []string{l.ID}}); err != nil || isThere(r.wt) {
				t.Fatalf("after a yes: %v", err)
			}
			gitIn(t, r.repo, "rev-parse", "--verify", "refs/heads/nova/work")
		})
	}
}

// A Rift copy has a repository of its own: its commits and branches go with it,
// but not what the project's repository has too.
func TestWorkLossOfARiftCopy(t *testing.T) {
	r := newLossRig(t)
	gitIn(t, r.repo, "commit", "-q", "--allow-empty", "-m", "Not pushed in the project")
	copied := filepath.Join(filepath.Dir(r.wt), "copy")
	if err := os.CopyFS(copied, os.DirFS(r.repo)); err != nil {
		t.Fatal(err)
	}
	r.wt = copied
	r.put(riftMarkerFile, "ws\n")
	gitIn(t, copied, "checkout", "-qb", "side")
	if l := r.look(); l.ID != "" || !strings.Contains(l.Consequences(), "branch side goes with it") {
		t.Fatalf("a copy without work of its own: %+v", l)
	}
	gitIn(t, copied, "commit", "-q", "--allow-empty", "-m", "Only here")
	gitIn(t, copied, "checkout", "-q", "main")
	l := r.look()
	if l.CommitCount != 1 || l.CommitsKept || !strings.Contains(l.Consequences(), "“Only here”). The project's repository doesn't have them.") {
		t.Fatalf("a commit on another branch of the copy: %+v\n%s", l, l.Consequences())
	}
}

func TestWorkLossEndsWithItsContext(t *testing.T) {
	r := newLossRig(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := r.m.WorkLoss(ctx, r.repo, r.wt); err == nil {
		t.Error("a look that was cut short passes for a full one")
	}
}
