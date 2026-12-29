package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/protocol"
)

// prDataRepo is a checkout with Nova's data folder in it. A stub of git writes
// down what would be sent instead of sending it.
type prDataRepo struct {
	t    *testing.T
	top  string
	run  *git.Runner
	sent string
}

const prSecret = "s3cret"

func newPRDataRepo(t *testing.T, top string) *prDataRepo {
	t.Helper()
	d := &prDataRepo{t: t, top: top, sent: filepath.Join(t.TempDir(), "sent")}
	t.Setenv("NOVA_TEST_SENT", d.sent)
	// Git LFS set up for the whole machine would contact the remote.
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	bin := filepath.Join(t.TempDir(), "git-stub")
	if err := os.WriteFile(bin, []byte(`#!/bin/sh
for arg; do
 case "$arg" in push) echo "$@ submodules=$(git config --get push.recurseSubmodules)" >> "$NOVA_TEST_SENT"; exit 0;; ls-remote)
  git rev-parse refs/heads/main | sed 's|$|	refs/heads/main|'; exit 0;; esac
 case "$arg" in -c|*=*) ;; *) break;; esac
done
exec git "$@"
`), 0o700); err != nil {
		t.Fatal(err)
	}
	d.run = git.NewRunner(git.WithGitBinary(bin))
	d.run.SetDataDir(filepath.Join(top, "nova-data"))
	d.git("init", "-q", "-b", "main")
	d.git("config", "user.name", "Test")
	d.git("config", "user.email", "test@example.com")
	d.git("remote", "add", "origin", "git@github.com:org/repo.git")
	d.write("a.txt", "one\n")
	d.git("add", "a.txt")
	d.git("commit", "-q", "-m", "first")
	return d
}

func (d *prDataRepo) git(args ...string) string {
	d.t.Helper()
	return d.gitIn(d.top, args...)
}

func (d *prDataRepo) gitIn(dir string, args ...string) string {
	d.t.Helper()
	out, err := git.NewRunner().RunText(d.t.Context(), dir, git.PriorityInteractive, nil, args...)
	if err != nil {
		d.t.Fatalf("git %v: %v", args, err)
	}
	return out
}

func (d *prDataRepo) write(rel, text string) {
	d.t.Helper()
	p := filepath.Join(d.top, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		d.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		d.t.Fatal(err)
	}
}

// commitSecret commits a file of the data folder and returns the commit.
func (d *prDataRepo) commitSecret() string {
	d.t.Helper()
	d.write("nova-data/secrets/env", "KEY="+prSecret+"\n")
	d.git("add", "nova-data")
	d.git("commit", "-q", "-m", "secret")
	return d.git("rev-parse", "HEAD")
}

func (d *prDataRepo) pushed() string {
	out, _ := os.ReadFile(d.sent)
	return string(out)
}

func TestPRReviewLeavesDataDirOut(t *testing.T) {
	p, th, mock := prHarness(t, &prFixture{}, provider.MockTurnScript{TextChunks: []string{`{"verdict":"clean","summary":"ok","findings":[]}`}})
	d := newPRDataRepo(t, th.WorktreePath)
	agent := PRReviewAgent{Engine: p.e, Runner: d.run}
	first := d.git("rev-parse", "HEAD")
	secret := d.commitSecret()
	if _, err := agent.Review(t.Context(), th, d.top, git.PRObservation{HeadSHA: secret, BaseSHA: first}); !errors.Is(err, git.ErrDataDir) {
		t.Errorf("review of a PR with files of the data folder: %v", err)
	}
	if n := len(mock.Sessions()); n != 0 {
		t.Fatalf("%d reviews were started", n)
	}
	// A PR that deletes them shows them just as well.
	d.git("rm", "-r", "-q", "--cached", "nova-data")
	d.write("a.txt", "two\n")
	d.git("commit", "-q", "-m", "without", "a.txt")
	d.git("commit", "-q", "--allow-empty", "-m", "deleted")
	if _, err := agent.Review(t.Context(), th, d.top, git.PRObservation{HeadSHA: d.git("rev-parse", "HEAD"), BaseSHA: secret}); err != nil {
		t.Fatal(err)
	}
	prompt := mock.Sessions()[0].SentTurns()[0].Text
	if strings.Contains(prompt, prSecret) || strings.Contains(prompt, "nova-data") {
		t.Errorf("the reviewer got the data folder:\n%s", prompt)
	}
	if !strings.Contains(prompt, "+two") {
		t.Errorf("the reviewer didn't get the rest of the diff:\n%s", prompt)
	}
}

func TestPRAutopilotLeavesDataDirOut(t *testing.T) {
	d := newPRDataRepo(t, t.TempDir())
	g := PRGitPublisher{Runner: d.run}
	a := protocol.PRAutopilot{HeadSHA: d.git("rev-parse", "HEAD"), HeadBranch: "fix", PRNumber: 8, RepoFullName: "org/repo"}
	d.git("checkout", "-q", "-b", "with-secret")
	bad := a
	bad.HeadSHA = d.commitSecret()
	if dir, err := g.Prepare(t.Context(), d.top, bad, "run"); !errors.Is(err, git.ErrDataDir) {
		t.Errorf("a worktree with files of the data folder: %q, %v", dir, err)
		g.Cleanup(t.Context(), d.top, dir)
	}
	dir, err := g.Prepare(t.Context(), d.top, a, "run")
	if err != nil {
		t.Fatal(err)
	}
	defer g.Cleanup(t.Context(), d.top, dir)
	d.gitIn(dir, "cherry-pick", bad.HeadSHA)
	if ok, err := g.Publish(t.Context(), dir, a); ok || !errors.Is(err, git.ErrDataDir) {
		t.Errorf("push of files of the data folder: %v, %v", ok, err)
	}
	if got := d.pushed(); got != "" {
		t.Fatalf("sent %q", got)
	}
	d.gitIn(dir, "reset", "-q", "--hard", a.HeadSHA)
	d.gitIn(dir, "commit", "-q", "--allow-empty", "-m", "fix")
	d.git("config", "push.recurseSubmodules", "on-demand")
	if ok, err := g.Publish(t.Context(), dir, a); !ok || err != nil {
		t.Fatalf("push of a fix: %v, %v", ok, err)
	}
	// Nova's own pushes have this setting from the guard of all its commands.
	if got := d.pushed(); !strings.Contains(got, "submodules=no\n") {
		t.Errorf("the push sends submodules along: %q", got)
	}
}

func TestSubagentPRLeavesSubmodulesOut(t *testing.T) {
	e, root := subagentFixture(t)
	d := newPRDataRepo(t, root.WorktreePath)
	e.git = d.run
	e.worktrees = git.NewWorktreeManager(e.git, t.TempDir(), "")
	draft, err := e.DraftSubagent(t.Context(), protocol.SubagentDraftParams{ParentThreadID: root.ID, Prompt: "ship"})
	if err != nil {
		t.Fatal(err)
	}
	started, err := e.StartSubagent(t.Context(), protocol.SubagentStartParams{ParentThreadID: root.ID, Ref: draft.Thread.ID, Placement: protocol.SubagentPlacementFresh})
	if err != nil {
		t.Fatal(err)
	}
	settleSubagent(t, e, started, protocol.RunStatusCompleted)
	d.git("config", "push.recurseSubmodules", "on-demand")
	if err := os.WriteFile(filepath.Join(started.Thread.WorktreePath, "new"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	create := func(context.Context, protocol.PRCreateParams) (protocol.PullRequest, error) {
		return protocol.PullRequest{ID: "org/repo#1", Number: 1, State: protocol.PullStateOpen, RepoFullName: "org/repo"}, nil
	}
	if _, err := e.OpenSubagentPR(t.Context(), protocol.SubagentOpenPRParams{ParentThreadID: root.ID, Ref: "1", Title: "Changes"}, create, nil); err != nil {
		t.Fatal(err)
	}
	if got := d.pushed(); !strings.Contains(got, "push.recurseSubmodules=check") || !strings.Contains(got, "--no-follow-tags") {
		t.Errorf("the push sends submodules along: %q", got)
	}
}
