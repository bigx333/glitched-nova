package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

func TestPRReadinessPriority(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		name   string
		o      git.PRObservation
		review protocol.PRReviewStatus
		auto   bool
		status protocol.PRReadiness
		reason protocol.PRReadinessReason
	}{
		{"merged", git.PRObservation{State: "MERGED", Failed: 1}, protocol.ReviewFailed, true, protocol.PRDone, ""},
		{"closed", git.PRObservation{State: "CLOSED"}, protocol.ReviewFailed, true, protocol.PRClosed, ""},
		{"review failure", git.PRObservation{Failed: 1}, protocol.ReviewFailed, true, protocol.PRReviewFailed, protocol.PRReview},
		{"conflict", git.PRObservation{Mergeable: &no, Failed: 1}, protocol.ReviewBlocking, true, protocol.PRNeedsFix, protocol.PRConflict},
		{"failed CI", git.PRObservation{Failed: 1}, protocol.ReviewBlocking, true, protocol.PRNeedsFix, protocol.PRCI},
		{"review", git.PRObservation{Pending: 1}, protocol.ReviewBlocking, true, protocol.PRNeedsFix, protocol.PRReview},
		{"pending", git.PRObservation{Pending: 1}, "", true, protocol.PRWaiting, protocol.PRChecks},
		{"truncated", git.PRObservation{ChecksTruncated: true}, "", false, protocol.PRWaiting, protocol.PRChecks},
		{"running", git.PRObservation{}, protocol.ReviewRunning, true, protocol.PRWaiting, protocol.PRReview},
		{"pending review", git.PRObservation{}, "", true, protocol.PRWaiting, protocol.PRReview},
		{"mergeability", git.PRObservation{}, protocol.ReviewClean, true, protocol.PRWaiting, protocol.PRMergeability},
		{"done", git.PRObservation{Mergeable: &yes}, protocol.ReviewClean, true, protocol.PRDone, ""},
		{"disabled review", git.PRObservation{Mergeable: &yes}, protocol.ReviewFailed, false, protocol.PRDone, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, reason := prReadiness(tc.o, nil, protocol.PRAutopilot{ReviewStatus: tc.review, AutoReviewEnabled: tc.auto})
			if status != tc.status || reason != tc.reason {
				t.Fatal(status, reason)
			}
		})
	}
	a := protocol.PRAutopilot{}
	for range maxMergeabilityRechecks {
		applyObservation(&a, git.PRObservation{HeadSHA: "abc"})
	}
	if !a.NeedsUser {
		t.Fatal("unknown mergeability never escalated")
	}
}

func TestPRFeedbackAndWakeDeduplication(t *testing.T) {
	o := git.PRObservation{HeadSHA: "head", Author: "pat", ReviewDecision: "CHANGES_REQUESTED"}
	for _, c := range []struct {
		actor, kind, association, body string
		want                           bool
	}{
		{"Pat", "User", "NONE", "author", true}, {"a", "User", "OWNER", "owner", true}, {"b", "User", "MEMBER", "member", true}, {"c", "User", "COLLABORATOR", "collaborator", true},
		{"evil", "User", "CONTRIBUTOR", "untrusted", false}, {"x", "Bot", "MEMBER", "automation", false}, {"x[bot]", "User", "OWNER", "suffix", false},
		{"pat", "Bot", "OWNER", "bot-author", false}, {"pat", "User", "OWNER", git.ReviewMarker, false}, {"", "User", "OWNER", "deleted", false},
	} {
		f := git.PRFeedback{ID: c.body, AuthorAssociation: c.association, Body: c.body, State: "CHANGES_REQUESTED"}
		f.Author.Login, f.Author.Type = c.actor, c.kind
		if trustedFeedback(f, o.Author) != c.want {
			t.Errorf("%+v", c)
		}
		if c.body == "owner" {
			o.Reviews = append(o.Reviews, f)
		} else {
			o.Unresolved = append(o.Unresolved, []git.PRFeedback{f})
		}
	}
	a := protocol.PRAutopilot{}
	w := applyObservation(&a, o)
	if !a.PendingWake || len(w.keys) != 4 || a.ReadinessReason != protocol.PRReview || strings.Contains(w.prompt, "automation") || strings.Contains(w.prompt, git.ReviewMarker) {
		t.Fatal(a, w)
	}
	a.FeedbackCursor = w.cursor
	if w = applyObservation(&a, o); a.PendingWake || len(w.keys) > 0 {
		t.Fatal("repeated feedback", w)
	}
	o.Reviews = nil
	o.Unresolved = nil
	if len(actionableFeedback(o)) != 0 {
		t.Fatal("a bare GitHub decision cannot establish a trusted author")
	}
}

type prFixture struct {
	mu                                          sync.Mutex
	o                                           git.PRObservation
	checkErr, pushErr, reviewErr                error
	noOpPublish                                 bool
	review                                      protocol.PRReviewReport
	onPrepare                                   func(context.Context) (string, error)
	observed, posted, pushed, reviewed, cleaned atomic.Int32
}

func (f *prFixture) Observe(context.Context, string, int) (git.PRObservation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.observed.Add(1)
	return f.o, nil
}
func (f *prFixture) Prepare(ctx context.Context, dir string, _ protocol.PRAutopilot, _ string) (string, error) {
	if f.onPrepare != nil {
		return f.onPrepare(ctx)
	}
	if f.checkErr != nil {
		return "", f.checkErr
	}
	return dir, nil
}
func (f *prFixture) Cleanup(context.Context, string, string) { f.cleaned.Add(1) }
func (f *prFixture) Publish(context.Context, string, protocol.PRAutopilot) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pushErr != nil {
		f.pushed.Add(1)
		return false, f.pushErr
	}
	if f.noOpPublish {
		return false, nil
	}
	f.pushed.Add(1)
	f.o.Failed = 0
	f.o.HeadSHA = "next"
	return true, nil
}
func (f *prFixture) Review(context.Context, protocol.Thread, string, git.PRObservation) (protocol.PRReviewReport, error) {
	f.reviewed.Add(1)
	return f.review, f.reviewErr
}
func (f *prFixture) PostReview(context.Context, protocol.PRAutopilot, protocol.PRReviewReport) error {
	f.posted.Add(1)
	return nil
}

func prHarness(t *testing.T, f *prFixture, script provider.MockTurnScript) (*PRAutopilot, protocol.Thread, *provider.MockAdapter) {
	t.Helper()
	st := openTestStore(t)
	mock := provider.NewMockAdapter(script)
	e, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(mock), EffectPollInterval: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Shutdown(context.Background()) })
	th, err := st.CreateThread(t.Context(), protocol.ThreadCreateParams{WorktreePath: t.TempDir(), ProviderID: provider.MockDriverID, ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	f.o.State, f.o.HeadSHA, f.o.HeadBranch, f.o.Mergeable = "OPEN", "base", "feature", &yes
	p := NewPRAutopilot(e, PRAutopilotConfig{Observer: f, Publisher: f, Reviewer: f, Interval: time.Hour, Now: func() time.Time { return time.Unix(1234, 0).UTC() }})
	t.Cleanup(p.Stop)
	return p, th, mock
}

func enablePR(t *testing.T, p *PRAutopilot, th protocol.Thread, review bool) {
	t.Helper()
	yes := true
	if _, err := p.Set(t.Context(), protocol.PRAutopilotSetParams{ThreadID: th.ID, RepoFullName: "org/repo", PRNumber: 9, Enabled: &yes, AutoReviewEnabled: &review}); err != nil {
		t.Fatal(err)
	}
}

func waitPR(t *testing.T, p *PRAutopilot, id string, done func(protocol.PRAutopilot) bool) protocol.PRAutopilot {
	t.Helper()
	var a protocol.PRAutopilot
	waitUntil(t, 5*time.Second, func() bool {
		var err error
		a, err = p.e.store.GetPRAutopilot(context.Background(), id)
		return err == nil && done(a)
	}, "autopilot transition")
	return a
}

func TestPRAutomaticFixLifecycle(t *testing.T) {
	for _, mode := range []string{"publish", "noop", "push failure", "stop", "aborted", "failed"} {
		t.Run(mode, func(t *testing.T) {
			f := &prFixture{o: git.PRObservation{Failed: 1}}
			script := provider.MockTurnScript{TextChunks: []string{"fixed"}}
			switch mode {
			case "noop":
				f.noOpPublish = true
			case "push failure":
				f.pushErr = errors.New("rejected")
			case "stop":
				script.WaitUntilStopped = true
			case "aborted":
				script.Outcome = "aborted"
			case "failed":
				script.Outcome = "error"
				script.Error = "could not fix"
			}
			p, th, mock := prHarness(t, f, script)
			ctx := t.Context()
			p.e.StartEffectWorkers(ctx)
			p.Start(ctx)
			enablePR(t, p, th, false)
			for range 12 {
				p.Trigger(th.ID)
			}
			if mode == "stop" {
				waitUntil(t, 5*time.Second, func() bool { return len(mock.Sessions()) == 1 && len(mock.Sessions()[0].SentTurns()) == 1 }, "fix started")
				if err := p.e.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: th.ID}); err != nil {
					t.Fatal(err)
				}
			}
			a := waitPR(t, p, th.ID, func(a protocol.PRAutopilot) bool {
				return a.AutomaticTurns == 1 && a.AutomaticRunID == "" && (a.NeedsUser || !a.Enabled || a.HeadSHA == "next")
			})
			if a.PendingWake || a.WakeGeneration != 1 || len(a.HandledWakeKeys) != 1 || a.HandledWakeKeys[0] != "ci:base" {
				t.Fatalf("%+v", a)
			}
			switch mode {
			case "stop", "aborted":
				if a.StoppedRunID == "" || a.Enabled {
					t.Fatal("did not stop", a)
				}
				p.finishRun(ctx, th.ID, a.StoppedRunID, protocol.RunStatusCompleted)
				p.tick(ctx, th.ID)
				if f.pushed.Load() != 0 {
					t.Fatal("published stopped run")
				}
			case "publish":
				if f.pushed.Load() != 1 || a.HeadSHA != "next" || a.TurnsOnHead != 0 || a.ReadinessStatus != protocol.PRDone {
					t.Fatal(a)
				}
			case "noop", "push failure", "failed":
				thread, _ := p.e.store.GetThread(ctx, th.ID)
				if !a.NeedsUser || !thread.NeedsAttention || a.LastError == "" || ((mode == "failed" || mode == "noop") && f.pushed.Load() != 0) {
					t.Fatal(a, thread)
				}
			}
			if runs, _ := p.e.store.ListRuns(ctx, th.ID); len(runs) != 1 {
				t.Fatal(runs)
			}
		})
	}
}

func TestPRAutopilotStopDuringPrepare(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var prepCanceled atomic.Bool
	f := &prFixture{
		o: git.PRObservation{Failed: 1},
		onPrepare: func(ctx context.Context) (string, error) {
			close(entered)
			<-release
			prepCanceled.Store(ctx.Err() != nil)
			return t.TempDir(), nil
		},
	}
	p, th, mock := prHarness(t, f, provider.MockTurnScript{TextChunks: []string{"fixed"}})
	ctx := t.Context()
	p.e.StartEffectWorkers(ctx)
	p.Start(ctx)
	enablePR(t, p, th, false)
	<-entered
	if err := p.e.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: th.ID}); err != nil {
		t.Fatal(err)
	}
	close(release)
	waitUntil(t, 5*time.Second, func() bool { return f.cleaned.Load() == 1 }, "prepared worktree cleaned up")
	a, err := p.e.store.GetPRAutopilot(ctx, th.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !prepCanceled.Load() || a.Enabled || a.PendingWake || a.AutomaticRunID != "" || a.StoppedRunID == "" {
		t.Fatalf("stop during prepare did not invalidate run: canceled=%v %+v", prepCanceled.Load(), a)
	}
	if len(mock.Sessions()) != 0 || f.pushed.Load() != 0 {
		t.Fatalf("dispatched or published after stop: sessions=%d pushed=%d", len(mock.Sessions()), f.pushed.Load())
	}
}

func TestPRAutopilotCapsAndBusy(t *testing.T) {
	for _, mode := range []string{"head", "pr", "busy", "dirty"} {
		t.Run(mode, func(t *testing.T) {
			f := &prFixture{o: git.PRObservation{Failed: 1}}
			p, th, _ := prHarness(t, f, provider.MockTurnScript{})
			ctx := t.Context()
			enablePR(t, p, th, false)
			_, err := p.e.store.UpdatePRAutopilot(ctx, th.ID, p.cfg.Now(), func(a *protocol.PRAutopilot) error {
				a.HeadSHA, a.TurnsHeadSHA = "base", "base"
				if mode == "head" {
					a.TurnsOnHead = MaxTurnsPerHead
				}
				if mode == "pr" {
					a.AutomaticTurns = MaxAutomaticTurns
					a.HeadSHA = "old"
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if mode == "busy" {
				if err = p.e.store.UpdateThreadRuntimeState(ctx, th.ID, protocol.ThreadStatusWorking, "", false); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "dirty" {
				f.checkErr = errors.New("dirty")
			}
			p.tick(ctx, th.ID)
			a, _ := p.e.store.GetPRAutopilot(ctx, th.ID)
			thread, _ := p.e.store.GetThread(ctx, th.ID)
			if a.AutomaticRunID != "" || a.PendingWake != (mode == "busy") || a.NeedsUser != (mode != "busy") || thread.NeedsAttention != a.NeedsUser {
				t.Fatal(a, thread)
			}
		})
	}
}

func TestIndependentPRReviewLoop(t *testing.T) {
	for _, mode := range []string{"blocking", "clean", "failed"} {
		t.Run(mode, func(t *testing.T) {
			f := &prFixture{review: protocol.PRReviewReport{Verdict: protocol.ReviewClean, Summary: "ok", Findings: []protocol.PRFinding{}}}
			if mode == "blocking" {
				f.review.Verdict = protocol.ReviewBlocking
				f.review.Findings = []protocol.PRFinding{{Path: "foo.go", Line: 3, Body: "nil pointer"}}
			}
			if mode == "failed" {
				f.reviewErr = errors.New("timeout")
			}
			p, th, _ := prHarness(t, f, provider.MockTurnScript{})
			p.Start(t.Context())
			enablePR(t, p, th, true)
			for range 20 {
				p.Trigger(th.ID)
			}
			a := waitPR(t, p, th.ID, func(a protocol.PRAutopilot) bool {
				return a.NeedsUser || a.AutomaticRunID != "" || a.ReadinessStatus == protocol.PRDone
			})
			if mode == "failed" {
				if a.ReviewAttempts != store.MaxReviewAttempts || f.reviewed.Load() != 2 || f.posted.Load() != 0 || a.ReadinessStatus != protocol.PRReviewFailed || !a.NeedsUser {
					t.Fatal(a)
				}
				return
			}
			if f.reviewed.Load() != 1 || f.posted.Load() != 1 || a.ReviewStatus != f.review.Verdict {
				t.Fatal(a)
			}
			if mode == "blocking" && (len(a.HandledWakeKeys) != 1 || a.HandledWakeKeys[0] != "review-agent:base" || len(a.ReviewFindings) != 1 || a.AutomaticRunID == "") {
				t.Fatal(a)
			}
			if mode == "clean" && a.AutomaticRunID != "" {
				t.Fatal(a)
			}
		})
	}
}

func TestPRReviewDetachedPlanSession(t *testing.T) {
	f := &prFixture{}
	raw := `{"verdict":"clean","summary":"ok","findings":[]}`
	p, th, mock := prHarness(t, f, provider.MockTurnScript{TextChunks: []string{raw}})
	r := git.NewRunner()
	ctx := t.Context()
	run := func(args ...string) string {
		out, err := r.RunText(ctx, th.WorktreePath, git.PriorityInteractive, nil, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	run("init", "-b", "feature")
	run("config", "user.name", "test")
	run("config", "user.email", "test@example.org")
	run("commit", "--allow-empty", "-m", "base")
	base := run("rev-parse", "HEAD")
	write := func(text string) {
		if err := os.WriteFile(filepath.Join(th.WorktreePath, "sample"), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("committed")
	run("add", "sample")
	run("commit", "-m", "head")
	head := run("rev-parse", "HEAD")
	write("dirty")
	agent := PRReviewAgent{Engine: p.e, Runner: r}
	report, err := agent.Review(ctx, th, th.WorktreePath, git.PRObservation{HeadSHA: head, BaseSHA: base})
	if err != nil || report.Verdict != protocol.ReviewClean {
		t.Fatal(report, err)
	}
	session := mock.Sessions()[0]
	req := session.Request()
	if !req.DisableTools || req.PermissionMode != protocol.PermissionPlan || req.Cwd == th.WorktreePath || req.ProviderSessionID != "" || req.ThreadID == th.ID || req.MCPConfigPath != "" {
		t.Fatal(req)
	}
	if _, err = os.Stat(req.Cwd); !os.IsNotExist(err) || strings.Count(run("worktree", "list", "--porcelain"), "worktree ") != 1 {
		t.Fatal("worktree leaked")
	}
	if prompt := session.SentTurns()[0].Text; !strings.Contains(prompt, "committed") || strings.Contains(prompt, "dirty") {
		t.Fatal(prompt)
	}
	if run("branch", "--show-current") != "feature" || run("rev-parse", "HEAD") != head || !strings.Contains(run("diff"), "dirty") {
		t.Fatal("active worktree modified")
	}
}

func TestPRReviewSchema(t *testing.T) {
	for _, raw := range []string{
		`{"verdict":"approve","summary":"ok","findings":[]}`, `{"verdict":"blocking","summary":"bad","findings":[]}`,
		`{"verdict":"clean","summary":"ok"}`, `{"verdict":"clean","summary":"ok","findings":[],"event":"APPROVE"}`,
		`{"verdict":"blocking","summary":"bad","findings":[{"path":"../x","line":3,"body":"bug"}]}`,
		`{"verdict":"clean","summary":"ok","findings":[]} {}`,
	} {
		if _, err := decodeReport(raw); err == nil {
			t.Error("accepted", raw)
		}
	}
}

func TestPRPublisherCommitsDirtyAndPushesAheadWithoutForce(t *testing.T) {
	dir := t.TempDir()
	ctx := t.Context()
	r := git.NewRunner()
	run := func(args ...string) string {
		t.Helper()
		v, err := r.RunText(ctx, dir, git.PriorityInteractive, nil, args...)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	run("init", "-b", "fix")
	run("config", "user.name", "Nova")
	run("config", "user.email", "test@example.org")
	run("commit", "--allow-empty", "-m", "base")
	run("remote", "add", "origin", "git@github.com:org/repo.git")
	a := protocol.PRAutopilot{HeadSHA: run("rev-parse", "HEAD"), HeadBranch: "fix", PRNumber: 8, RepoFullName: "org/repo"}
	// Exercise real staging, commits and ancestry while intercepting every push.
	bin := filepath.Join(t.TempDir(), "git-stub")
	record := filepath.Join(t.TempDir(), "push")
	t.Setenv("NOVA_PUSH_RECORD", record)
	if err := os.WriteFile(bin, []byte(`#!/bin/sh
if [ "$1" = "push" ]; then
 echo "$@" > "$NOVA_PUSH_RECORD"
 exit 0
fi
[ "$1" = "lfs" ] && exit 0
exec git "$@"
`), 0700); err != nil {
		t.Fatal(err)
	}
	g := PRGitPublisher{Runner: git.NewRunner(git.WithGitBinary(bin))}
	// Prepare isolates the fix in a dedicated detached worktree even if the main checkout is dirty.
	if err := os.WriteFile(filepath.Join(dir, "unrelated"), []byte("user"), 0600); err != nil {
		t.Fatal(err)
	}
	fixDir, err := g.Prepare(ctx, dir, a, "run1")
	if err != nil {
		t.Fatal(err)
	}
	defer g.Cleanup(ctx, dir, fixDir)
	if _, err := os.Stat(filepath.Join(fixDir, "unrelated")); !os.IsNotExist(err) {
		t.Fatal("isolated worktree inherited unrelated checkout changes")
	}
	published, err := g.Publish(ctx, fixDir, a)
	if err != nil || published {
		t.Fatalf("unchanged publish = (%v, %v), want (false, nil)", published, err)
	}
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Fatal("pushed unchanged head")
	}
	// Mounted Drive and artifact paths must never be published.
	for _, forbidden := range []string{".nova/drive/t1/user/secret.md", ".nova/artifacts/t1/shot.png"} {
		full := filepath.Join(fixDir, filepath.FromSlash(forbidden))
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
		if pub, err := g.Publish(ctx, fixDir, a); err == nil || pub {
			t.Fatalf("published forbidden path %s", forbidden)
		}
		_ = os.Remove(full)
	}
	// Intermediate commit adding then deleting a Drive file must still be rejected in Git history.
	histDir, err := g.Prepare(ctx, dir, a, "run-hist")
	if err != nil {
		t.Fatal(err)
	}
	defer g.Cleanup(ctx, dir, histDir)
	secretPath := filepath.Join(histDir, ".nova", "drive", "t1", "secret.md")
	if err := os.MkdirAll(filepath.Dir(secretPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secretPath, []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunText(ctx, histDir, git.PriorityInteractive, nil, "add", "-f", ".nova/drive/t1/secret.md"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunText(ctx, histDir, git.PriorityInteractive, nil, "commit", "-m", "add secret"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunText(ctx, histDir, git.PriorityInteractive, nil, "rm", ".nova/drive/t1/secret.md"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunText(ctx, histDir, git.PriorityInteractive, nil, "commit", "-m", "remove secret"); err != nil {
		t.Fatal(err)
	}
	if pub, err := g.Publish(ctx, histDir, a); err == nil || pub {
		t.Fatal("published intermediate commit containing forbidden Drive path")
	}
	// Evil merge introducing then a second merge removing a Drive file must also be rejected.
	mergeDir, err := g.Prepare(ctx, dir, a, "run-merge")
	if err != nil {
		t.Fatal(err)
	}
	defer g.Cleanup(ctx, dir, mergeDir)
	if _, err := r.RunText(ctx, mergeDir, git.PriorityInteractive, nil, "commit", "--allow-empty", "-m", "side1"); err != nil {
		t.Fatal(err)
	}
	side1SHA, err := r.RunText(ctx, mergeDir, git.PriorityInteractive, nil, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunText(ctx, mergeDir, git.PriorityInteractive, nil, "checkout", "--detach", a.HeadSHA); err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunText(ctx, mergeDir, git.PriorityInteractive, nil, "commit", "--allow-empty", "-m", "side2"); err != nil {
		t.Fatal(err)
	}
	side2SHA, err := r.RunText(ctx, mergeDir, git.PriorityInteractive, nil, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunText(ctx, mergeDir, git.PriorityInteractive, nil, "checkout", "--detach", a.HeadSHA); err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunText(ctx, mergeDir, git.PriorityInteractive, nil, "commit", "--allow-empty", "-m", "main-step"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunText(ctx, mergeDir, git.PriorityInteractive, nil, "merge", "--no-commit", "--no-ff", side1SHA); err != nil {
		t.Fatal(err)
	}
	mergeSecret := filepath.Join(mergeDir, ".nova", "drive", "t1", "secret.md")
	if err := os.MkdirAll(filepath.Dir(mergeSecret), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mergeSecret, []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunText(ctx, mergeDir, git.PriorityInteractive, nil, "add", "-f", ".nova/drive/t1/secret.md"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunText(ctx, mergeDir, git.PriorityInteractive, nil, "commit", "-m", "evil merge add"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunText(ctx, mergeDir, git.PriorityInteractive, nil, "merge", "--no-commit", "--no-ff", side2SHA); err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunText(ctx, mergeDir, git.PriorityInteractive, nil, "rm", ".nova/drive/t1/secret.md"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunText(ctx, mergeDir, git.PriorityInteractive, nil, "commit", "-m", "evil merge remove"); err != nil {
		t.Fatal(err)
	}
	if pub, err := g.Publish(ctx, mergeDir, a); err == nil || pub {
		t.Fatal("published merge commit containing forbidden Drive path")
	}
	if err := os.WriteFile(filepath.Join(fixDir, "change"), []byte("fix"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"dirty", "ahead"} {
		before, err := r.RunText(ctx, fixDir, git.PriorityInteractive, nil, "rev-parse", "HEAD")
		if err != nil {
			t.Fatal(err)
		}
		pub, err := g.Publish(ctx, fixDir, a)
		if err != nil || !pub {
			t.Fatalf("%s publish = (%v, %v)", mode, pub, err)
		}
		sha, err := r.RunText(ctx, fixDir, git.PriorityInteractive, nil, "rev-parse", "HEAD")
		if err != nil {
			t.Fatal(err)
		}
		stOut, _ := r.RunText(ctx, fixDir, git.PriorityInteractive, nil, "status", "--porcelain")
		if sha == a.HeadSHA || (mode == "ahead" && sha != before) || stOut != "" {
			t.Fatal(mode, sha)
		}
		got, err := os.ReadFile(record)
		if err != nil || string(got) != "push -- origin "+sha+":refs/heads/fix\n" {
			t.Fatal(string(got), err)
		}
		if err = os.Remove(record); err != nil {
			t.Fatal(err)
		}
	}
	run("remote", "set-url", "--push", "origin", "git@github.com:org/other.git")
	if pub, err := g.Publish(ctx, fixDir, a); err == nil || pub {
		t.Error("published to wrong repo")
	}
	run("checkout", "-b", "other")
	if pub, err := g.Publish(ctx, dir, a); err == nil || pub {
		t.Error("published another branch")
	}
}

func TestPRAutopilotRecoveryNeverReplaysPublish(t *testing.T) {
	f := &prFixture{}
	p, th, _ := prHarness(t, f, provider.MockTurnScript{})
	enablePR(t, p, th, true)
	_, err := p.e.store.UpdatePRAutopilot(t.Context(), th.ID, p.cfg.Now(), func(a *protocol.PRAutopilot) error {
		a.AutomaticRunID, a.ReviewStatus = "old-run", protocol.ReviewRunning
		a.ReviewAttempts = 1
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	p.Start(t.Context())
	a, err := p.e.store.GetPRAutopilot(t.Context(), th.ID)
	if err != nil || a.Enabled || a.AutomaticRunID != "" || a.StoppedRunID != "old-run" || !a.NeedsUser || a.ReviewStatus == protocol.ReviewRunning || f.pushed.Load() != 0 {
		t.Fatal(a, err)
	}
}

func TestPRAutopilotDisableFencesObservation(t *testing.T) {
	f := &prFixture{o: git.PRObservation{Failed: 1}}
	p, th, _ := prHarness(t, f, provider.MockTurnScript{})
	wait := &pausedObservation{started: make(chan struct{}), release: make(chan struct{}), fixture: f}
	p.cfg.Observer = wait
	p.Start(t.Context())
	enablePR(t, p, th, false)
	select {
	case <-wait.started:
	case <-time.After(3 * time.Second):
		t.Fatal("no observation")
	}
	no := false
	if _, err := p.Set(t.Context(), protocol.PRAutopilotSetParams{ThreadID: th.ID, Enabled: &no}); err != nil {
		t.Fatal(err)
	}
	close(wait.release)
	p.Stop()
	a, err := p.e.store.GetPRAutopilot(t.Context(), th.ID)
	if err != nil || a.Enabled || a.AutomaticRunID != "" || a.PendingWake || a.HeadSHA != "" {
		t.Fatal(a, err)
	}
}

type pausedObservation struct {
	fixture          *prFixture
	started, release chan struct{}
	once             sync.Once
}

func (f *pausedObservation) Observe(ctx context.Context, repo string, n int) (git.PRObservation, error) {
	f.once.Do(func() { close(f.started) })
	select {
	case <-ctx.Done():
		return git.PRObservation{}, ctx.Err()
	case <-f.release:
		return f.fixture.Observe(ctx, repo, n)
	}
}

type timingOutReviewer struct{ *prFixture }

func (r timingOutReviewer) Review(ctx context.Context, _ protocol.Thread, _ string, _ git.PRObservation) (protocol.PRReviewReport, error) {
	r.reviewed.Add(1)
	<-ctx.Done()
	return protocol.PRReviewReport{}, ctx.Err()
}

func TestPRReviewTimeoutAndNewHead(t *testing.T) {
	f := &prFixture{}
	p, th, _ := prHarness(t, f, provider.MockTurnScript{})
	p.cfg.ReviewTimeout = 10 * time.Millisecond
	p.cfg.Reviewer = timingOutReviewer{f}
	p.Start(t.Context())
	enablePR(t, p, th, true)
	waitPR(t, p, th.ID, func(a protocol.PRAutopilot) bool { return a.ReviewStatus == protocol.ReviewFailed })
	if f.posted.Load() != 0 || f.reviewed.Load() != 2 {
		t.Fatal("wrong number of attempts or posts")
	}
	f.mu.Lock()
	f.o.HeadSHA = "new"
	f.mu.Unlock()
	p.Trigger(th.ID)
	a := waitPR(t, p, th.ID, func(a protocol.PRAutopilot) bool {
		return a.HeadSHA == "new" && a.ReviewStatus == protocol.ReviewFailed
	})
	if f.reviewed.Load() != 4 || a.ReviewAttempts != 2 || a.ReviewHeadSHA != "new" || !a.NeedsUser {
		t.Fatal(a)
	}
}

func TestPRPublicationTarget(t *testing.T) {
	a := protocol.PRAutopilot{RepoFullName: "base/repo", HeadSHA: "sha", HeadBranch: "branch"}
	o := git.PRObservation{HeadSHA: "sha", HeadBranch: "branch", State: "OPEN", CrossRepository: true, HeadRepo: "fork/repo"}
	if dst, err := publicationTarget(a, o); err != nil || dst.RepoFullName != "fork/repo" {
		t.Fatal(dst, err)
	}
	for _, bad := range []string{"", "../path", "base/repo"} {
		o.HeadRepo = bad
		if _, err := publicationTarget(a, o); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	o.CrossRepository = false
	o.HeadSHA = "changed"
	if _, err := publicationTarget(a, o); err == nil {
		t.Fatal("stale head accepted")
	}
}

func TestPRAutopilotStopBeforeProviderDispatch(t *testing.T) {
	f := &prFixture{o: git.PRObservation{Failed: 1}}
	p, th, mock := prHarness(t, f, provider.MockTurnScript{})
	ctx := t.Context()
	p.Start(ctx)
	enablePR(t, p, th, false)
	started := waitPR(t, p, th.ID, func(a protocol.PRAutopilot) bool { return a.AutomaticRunID != "" })
	if err := p.e.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: th.ID}); err != nil {
		t.Fatal(err)
	}
	p.e.StartEffectWorkers(ctx)
	stopped := waitPR(t, p, th.ID, func(a protocol.PRAutopilot) bool {
		return a.AutomaticRunID == "" && a.StoppedRunID == started.AutomaticRunID
	})
	run, err := p.e.store.GetRun(ctx, started.AutomaticRunID)
	if err != nil || run.Status != protocol.RunStatusAborted || stopped.Enabled || stopped.PendingWake || len(mock.Sessions()) > 0 || f.pushed.Load() > 0 {
		t.Fatal(stopped, run, err)
	}
}
