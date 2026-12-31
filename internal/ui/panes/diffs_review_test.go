package panes_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type diffReviewMockBackend struct {
	state.BaseBackend
	mu sync.Mutex

	sentMessages []protocol.MessageSendParams
	commitCalls  []protocol.GitCommitParams
	pushCalls    []protocol.GitPushParams
	prCalls      []protocol.PRCreateParams
	diffCalls    []protocol.GitDiffParams

	sendErr   error
	onSend    func()
	commitSHA string
	commitErr error
	commitBy  []string // the method of each commit
	oldHub    bool     // it doesn't know git.commitFiles
	cleaned   bool     // a commit leaves no changes
	pushErr   error
	pushGate  chan struct{}
	pushStart chan struct{}
	prErr     error
	prDraft   protocol.PullDraft
	status    protocol.GitStatus
	prResult  protocol.PullRequest
	diffFiles []protocol.DiffFile

	diffTop, diffFolder string
	diffGate            chan struct{} // holds an answer back until it is closed
	diffErr             error
}

func (b *diffReviewMockBackend) SendMessage(_ context.Context, params protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	b.mu.Lock()
	b.sentMessages = append(b.sentMessages, params)
	sendErr, onSend := b.sendErr, b.onSend
	b.mu.Unlock()
	if onSend != nil {
		onSend()
	}
	if sendErr != nil {
		return protocol.MessageSendResult{}, sendErr
	}
	if params.Delivery == "queue" {
		return protocol.MessageSendResult{Queued: &protocol.QueuedMessage{ThreadID: params.ThreadID, Text: params.Text}}, nil
	}
	return protocol.MessageSendResult{
		Message: &protocol.Message{
			ID:       "msg-1",
			ThreadID: params.ThreadID,
			Role:     protocol.RoleUser,
			Text:     params.Text,
		},
	}, nil
}

func (b *diffReviewMockBackend) Call(_ context.Context, method string, params any, result any) error {
	switch method {
	case protocol.MethodGitCommit, protocol.MethodGitCommitFiles:
		b.mu.Lock()
		if method == protocol.MethodGitCommitFiles && b.oldHub {
			b.mu.Unlock()
			return protocol.NewRPCError(protocol.ErrCodeNotFound, "unknown RPC method", false)
		}
		b.commitBy = append(b.commitBy, method)
		p, _ := params.(protocol.GitCommitParams)
		b.commitCalls = append(b.commitCalls, p)
		err := b.commitErr
		sha := b.commitSHA
		if b.cleaned && err == nil {
			b.diffFiles = nil
		}
		b.mu.Unlock()
		if err != nil {
			return err
		}
		if res, ok := result.(*protocol.GitCommitResult); ok {
			res.SHA = sha
		}
		return nil

	case protocol.MethodGitPush:
		b.mu.Lock()
		p, _ := params.(protocol.GitPushParams)
		b.pushCalls = append(b.pushCalls, p)
		gate := b.pushGate
		started := b.pushStart
		err := b.pushErr
		b.mu.Unlock()
		if started != nil {
			select {
			case started <- struct{}{}:
			default:
			}
		}
		if gate != nil {
			<-gate
		}
		if err != nil {
			return err
		}
		if res, ok := result.(*protocol.OKResult); ok {
			res.OK = true
		}
		return nil

	case protocol.MethodPRPushCreate:
		b.mu.Lock()
		p, _ := params.(protocol.PRCreateParams)
		b.prCalls = append(b.prCalls, p)
		err := b.prErr
		pr := b.prResult
		b.mu.Unlock()
		if err != nil {
			return err
		}
		if res, ok := result.(*protocol.PRCreateResult); ok {
			res.PullRequest = pr
		}
		return nil

	case protocol.MethodPRDraft:
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.prDraft.Branch == "" {
			return state.ErrBackendUnavailable
		}
		*result.(*protocol.PullDraft) = b.prDraft
		return nil

	case protocol.MethodGitStatus:
		b.mu.Lock()
		defer b.mu.Unlock()
		*result.(*protocol.GitStatus) = b.status
		return nil

	case protocol.MethodGitDiff:
		b.mu.Lock()
		p, _ := params.(protocol.GitDiffParams)
		b.diffCalls = append(b.diffCalls, p)
		files, top, folder := append([]protocol.DiffFile(nil), b.diffFiles...), b.diffTop, b.diffFolder
		gate, err := b.diffGate, b.diffErr
		b.mu.Unlock()
		if gate != nil {
			<-gate
		}
		if err != nil {
			return err
		}
		if res, ok := result.(*protocol.GitDiffResult); ok {
			res.Scope = p.Scope
			res.Files, res.Top, res.Folder = files, top, folder
		}
		return nil

	case protocol.MethodGitTurns:
		if res, ok := result.(*protocol.GitTurnsResult); ok {
			res.Turns = nil
		}
		return nil

	default:
		return state.ErrBackendUnavailable
	}
}

func (b *diffReviewMockBackend) snapshotSent() []protocol.MessageSendParams {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]protocol.MessageSendParams(nil), b.sentMessages...)
}

func (b *diffReviewMockBackend) snapshotCommits() []protocol.GitCommitParams {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]protocol.GitCommitParams(nil), b.commitCalls...)
}

func (b *diffReviewMockBackend) snapshotPushes() []protocol.GitPushParams {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]protocol.GitPushParams(nil), b.pushCalls...)
}

func (b *diffReviewMockBackend) snapshotPRs() []protocol.PRCreateParams {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]protocol.PRCreateParams(nil), b.prCalls...)
}

func (b *diffReviewMockBackend) snapshotDiffs() []protocol.GitDiffParams {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]protocol.GitDiffParams(nil), b.diffCalls...)
}

func waitUntil(t *testing.T, tt *ui.Tester, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func sampleTwoFilePatch() string {
	return strings.Join([]string{
		"diff --git a/internal/app/greeter.go b/internal/app/greeter.go",
		"--- a/internal/app/greeter.go",
		"+++ b/internal/app/greeter.go",
		"@@ -1,5 +1,6 @@ package app",
		" package app",
		" ",
		" func Greet(name string) string {",
		"-	return \"hi \" + name",
		"+	if name == \"\" { name = \"world\" }",
		"+	return \"hello \" + name",
		" }",
		"diff --git a/internal/app/helper.go b/internal/app/helper.go",
		"--- a/internal/app/helper.go",
		"+++ b/internal/app/helper.go",
		"@@ -1,3 +1,4 @@ package app",
		" package app",
		" ",
		"-func Clean(s string) string { return s }",
		"+func Clean(s string) string {",
		"+	return s",
		"+}",
		"",
	}, "\n")
}

func TestDiffBatchReviewQueueRemoveAndSend(t *testing.T) {
	bk := &diffReviewMockBackend{}
	st := state.NewAppState(bk)
	tid := "thread-review-1"
	st.Threads = []protocol.Thread{
		{ID: tid, Title: "Review thread", WorktreePath: "/workspace/nova", Branch: "feat/review"},
	}

	mgr := panes.NewManager()
	defer mgr.Close()

	diffTab := state.PaneTab{ID: "tab-diffs", Kind: state.PaneDiffs, Title: "Diffs", Closable: true}
	if err := mgr.SetDiffPatch(tid, diffTab.ID, sampleTwoFilePatch()); err != nil {
		t.Fatalf("SetDiffPatch failed: %v", err)
	}

	view := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, diffTab, "side", true)
	}
	tt := ui.NewTester(view, 1200, 760)
	t.Cleanup(tt.Close)

	// 1. Queue comment #1 on greeter.go lines 3-5 (0-based 2..4 -> L3-5)
	mgr.StartDiffComment(tid, diffTab.ID, "internal/app/greeter.go", editor.DiffLineRange{
		Side:  editor.DiffNew,
		Start: 2,
		End:   4,
	})
	tt.Frame()
	if !tt.HasText("Comment on internal/app/greeter.go:3-5") {
		t.Fatalf("expected multi-line draft header; texts=%q", tt.Texts())
	}
	if err := tt.Click("Review comment"); err != nil {
		t.Fatalf("click review input failed: %v", err)
	}
	tt.Type("Handle empty name before greeting.")
	if err := tt.Click("Queue"); err != nil {
		t.Fatalf("click Queue failed: %v", err)
	}

	// Verify agent was NOT woken yet and inline Queued annotation + strip appeared
	if got := bk.snapshotSent(); len(got) != 0 {
		t.Fatalf("expected 0 SendMessage calls after Queue, got %+v", got)
	}
	if !tt.HasText("Queued") || !tt.HasText("L3-5") || !tt.HasText("Send Review (1)") {
		t.Fatalf("expected inline Queued badge, L3-5, and Send Review (1); texts=%q", tt.Texts())
	}

	// 2. Queue comment #2 on helper.go line 2 (0-based 1..1 -> L2)
	mgr.StartDiffComment(tid, diffTab.ID, "internal/app/helper.go", editor.DiffLineRange{
		Side:  editor.DiffNew,
		Start: 1,
		End:   1,
	})
	tt.Frame()
	if err := tt.Click("Review comment"); err != nil {
		t.Fatalf("click review input on helper.go failed: %v", err)
	}
	tt.Type("Use strings.TrimSpace here.")
	if err := tt.Click("Queue"); err != nil {
		t.Fatalf("click Queue #2 failed: %v", err)
	}

	if got := bk.snapshotSent(); len(got) != 0 {
		t.Fatalf("expected still 0 SendMessage calls after 2nd Queue, got %+v", got)
	}
	if !tt.HasText("Queued") || !tt.HasText("L2") || !tt.HasText("Send Review (2)") {
		t.Fatalf("expected Queued badge, L2, and Send Review (2); texts=%q", tt.Texts())
	}

	// Verify both Light & Dark render cleanly with queued strip + inline annotation
	assertValidRGBA(t, tt.Image())
	tt.SetDark(true)
	tt.Frame()
	assertValidRGBA(t, tt.Image())
	tt.SetDark(false)
	tt.Frame()

	// 3. Remove the queued comment on helper.go (L2)
	if err := tt.Click("Remove queued comment L2"); err != nil {
		t.Fatalf("click remove queued comment failed: %v", err)
	}
	if !tt.HasText("Send Review (1)") {
		t.Fatalf("expected Send Review (1) after removing one queued comment; texts=%q", tt.Texts())
	}
	if tt.HasText("Use strings.TrimSpace here.") {
		t.Fatalf("expected removed comment body gone; texts=%q", tt.Texts())
	}

	// 4. Click "Send Review (1)" -> sends 1 formatted message via SendMessage
	if err := tt.Click("Send Review (1)"); err != nil {
		t.Fatalf("click Send Review (1) failed: %v", err)
	}
	// The backend records the call before its reply reaches the UI.
	waitForReview := func(count int, body string) {
		t.Helper()
		waitUntil(t, tt, body, func() bool {
			return len(bk.snapshotSent()) == count && slices.ContainsFunc(st.Toasts, func(toast state.Toast) bool {
				return toast.Kind == state.ToastSuccess && toast.Title == "Review sent" && strings.Contains(toast.Body, body)
			})
		})
	}
	waitForReview(1, "1 inline comment sent to agent")
	sent := bk.snapshotSent()[0]
	if sent.ThreadID != tid {
		t.Fatalf("expected threadID %q, got %q", tid, sent.ThreadID)
	}
	if !strings.Contains(sent.Text, "`internal/app/greeter.go:3-5`") || !strings.Contains(sent.Text, "- Handle empty name before greeting.") {
		t.Fatalf("unexpected formatted batch review message:\n%s", sent.Text)
	}
	if strings.Contains(sent.Text, "helper.go") {
		t.Fatalf("removed comment should not be included in sent review:\n%s", sent.Text)
	}

	// Verify the strip disappeared.
	if tt.HasText("Send Review (") {
		t.Fatalf("expected review strip cleared after sending; texts=%q", tt.Texts())
	}

	// Switch back to greeter.go and confirm comment moved to postedComments (no longer Queued)
	if err := tt.Click("greeter.go"); err != nil {
		t.Fatalf("click greeter.go in sidebar failed: %v", err)
	}
	if tt.HasText("Queued") {
		t.Fatalf("expected no Queued badge after sending; texts=%q", tt.Texts())
	}
	if !tt.HasText("Handle empty name before greeting.") || !tt.HasText("L3-5") {
		t.Fatalf("expected posted comment annotation with L3-5; texts=%q", tt.Texts())
	}

	// 5. Queue a comment and verify Clear drops it without waking agent
	mgr.StartDiffComment(tid, diffTab.ID, "internal/app/greeter.go", editor.DiffLineRange{Side: editor.DiffNew, Start: 0, End: 0})
	tt.Frame()
	if err := tt.Click("Review comment"); err != nil {
		t.Fatalf("click review input failed: %v", err)
	}
	tt.Type("Temp note 1")
	if err := tt.Click("Queue"); err != nil {
		t.Fatalf("click Queue failed: %v", err)
	}
	if err := tt.Click("Clear"); err != nil {
		t.Fatalf("click Clear failed: %v", err)
	}
	if tt.HasText("Send Review (") || len(bk.snapshotSent()) != 1 {
		t.Fatalf("expected Clear to empty queue without sending; sent=%d texts=%q", len(bk.snapshotSent()), tt.Texts())
	}

	// 6. Queue 2 comments across 2 files and click "Send Review (2)" to verify grouped markdown format
	mgr.StartDiffComment(tid, diffTab.ID, "internal/app/greeter.go", editor.DiffLineRange{Side: editor.DiffNew, Start: 3, End: 4})
	tt.Frame()
	if err := tt.Click("Review comment"); err != nil {
		t.Fatalf("click review input failed: %v", err)
	}
	tt.Type("Avoid duplicating hello prefix.")
	if err := tt.Click("Queue"); err != nil {
		t.Fatalf("click Queue failed: %v", err)
	}

	mgr.StartDiffComment(tid, diffTab.ID, "internal/app/helper.go", editor.DiffLineRange{Side: editor.DiffNew, Start: 2, End: 2})
	tt.Frame()
	if err := tt.Click("Review comment"); err != nil {
		t.Fatalf("click review input failed: %v", err)
	}
	tt.Type("Trim whitespace before returning.")
	if err := tt.Click("Queue"); err != nil {
		t.Fatalf("click Queue failed: %v", err)
	}
	if err := tt.Click("Send Review (2)"); err != nil {
		t.Fatalf("click Send Review (2) failed: %v", err)
	}
	waitForReview(2, "2 inline comments sent to agent")
	batchMsg := bk.snapshotSent()[1].Text
	for _, want := range []string{
		"`internal/app/greeter.go:4-5`",
		"- Avoid duplicating hello prefix.",
		"`internal/app/helper.go:3`",
		"- Trim whitespace before returning.",
	} {
		if !strings.Contains(batchMsg, want) {
			t.Fatalf("expected %q in batch review message:\n%s", want, batchMsg)
		}
	}
}

func TestDiffImmediateSendReviewCommentStillWorks(t *testing.T) {
	bk := &diffReviewMockBackend{}
	st := state.NewAppState(bk)
	tid := "thread-immediate"
	mgr := panes.NewManager()
	defer mgr.Close()

	diffTab := state.PaneTab{ID: "tab-diffs", Kind: state.PaneDiffs, Title: "Diffs", Closable: true}
	if err := mgr.SetDiffPatch(tid, diffTab.ID, sampleTwoFilePatch()); err != nil {
		t.Fatalf("SetDiffPatch failed: %v", err)
	}

	view := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, diffTab, "side", true)
	}
	tt := ui.NewTester(view, 1200, 760)
	t.Cleanup(tt.Close)

	if err := tt.Click("Comment"); err != nil {
		t.Fatalf("click Comment failed: %v", err)
	}
	if err := tt.Click("Review comment"); err != nil {
		t.Fatalf("click review input failed: %v", err)
	}
	tt.Type("Please add a doc comment here.")
	if err := tt.Click("Send"); err != nil {
		t.Fatalf("click Send failed: %v", err)
	}

	waitUntil(t, tt, "immediate SendMessage", func() bool {
		return len(bk.snapshotSent()) == 1
	})
	sent := bk.snapshotSent()[0]
	if !strings.Contains(sent.Text, "Review comment on `internal/app/greeter.go:1`:") || !strings.Contains(sent.Text, "Please add a doc comment here.") {
		t.Fatalf("unexpected immediate review comment:\n%s", sent.Text)
	}
	if tt.HasText("Send Review (") || tt.HasText("Queued") {
		t.Fatalf("expected immediate Send not to queue comment; texts=%q", tt.Texts())
	}
	if !tt.HasText("Please add a doc comment here.") {
		t.Fatalf("expected posted annotation rendered; texts=%q", tt.Texts())
	}
}

// Review comments follow the "Messages sent while the agent is working"
// setting: "auto" by default, "queue" when the user chose Queue.
func TestReviewCommentDeliveryFollowsBusySetting(t *testing.T) {
	for _, tc := range []struct {
		pref, want, toast string
	}{{"", "auto", "Review comment sent"}, {"queue", "queue", "Review comment queued"}} {
		bk := &diffReviewMockBackend{}
		st := state.NewAppState(bk)
		st.Preferences.BusyDelivery = tc.pref
		tid := "thread-delivery"
		mgr := panes.NewManager()

		diffTab := state.PaneTab{ID: "tab-diffs", Kind: state.PaneDiffs, Title: "Diffs", Closable: true}
		if err := mgr.SetDiffPatch(tid, diffTab.ID, sampleTwoFilePatch()); err != nil {
			t.Fatalf("SetDiffPatch failed: %v", err)
		}
		tt := ui.NewTester(func() {
			theme.ApplySystemTheme(theme.Overrides{})
			mgr.RenderPane(st, tid, diffTab, "side", true)
		}, 1200, 760)
		t.Cleanup(tt.Close)

		if err := tt.Click("Comment"); err != nil {
			t.Fatalf("click Comment failed: %v", err)
		}
		if err := tt.Click("Review comment"); err != nil {
			t.Fatalf("click review input failed: %v", err)
		}
		tt.Type("Rename this.")
		if err := tt.Click("Send"); err != nil {
			t.Fatalf("click Send failed: %v", err)
		}
		waitUntil(t, tt, "review comment SendMessage", func() bool {
			return len(bk.snapshotSent()) == 1
		})
		if got := bk.snapshotSent()[0].Delivery; got != tc.want {
			t.Fatalf("BusyDelivery=%q: review comment delivery = %q, want %q", tc.pref, got, tc.want)
		}
		waitUntil(t, tt, "review comment toast", func() bool {
			for _, toast := range st.Toasts {
				if toast.Kind == state.ToastSuccess && toast.Title == tc.toast {
					return true
				}
			}
			return false
		})
		mgr.Close()
	}
}

func TestDiffGitCommitAndCommitAndPush(t *testing.T) {
	names := []string{"internal/app/greeter.go", "internal/app/helper.go"}
	changed := []protocol.DiffFile{{Path: names[0], Status: "modified"}, {Path: names[1], Status: "modified"}}
	bk := &diffReviewMockBackend{
		commitSHA: "a1b2c3d4e5f67890",
		diffFiles: changed,
		cleaned:   true, // clean working tree after commit
	}
	st := state.NewAppState(bk)
	tid := "thread-git-commit"
	st.Projects = []protocol.Project{
		{ID: "proj-1", HostID: "host-vps-1", Name: "Nova", RootPath: "/srv/repos/nova", DefaultBranch: "main"},
	}
	st.Threads = []protocol.Thread{
		{
			ID:           tid,
			ProjectID:    "proj-1",
			HostID:       "host-vps-1",
			Title:        "Add diff review bar",
			WorktreePath: "/srv/repos/nova-wt",
			Branch:       "feat/diff-review",
		},
	}

	mgr := panes.NewManager()
	defer mgr.Close()

	diffTab := state.PaneTab{ID: "tab-diffs", Kind: state.PaneDiffs, Title: "Diffs", Closable: true}
	if err := mgr.SetDiffPatch(tid, diffTab.ID, sampleTwoFilePatch()); err != nil {
		t.Fatalf("SetDiffPatch failed: %v", err)
	}

	view := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, diffTab, "side", true)
	}
	tt := ui.NewTester(view, 1200, 760)
	t.Cleanup(tt.Close)

	// 1. Open inline Commit strip, enter message, click Submit commit ("Commit")
	if err := tt.Click("Commit"); err != nil {
		t.Fatalf("click Commit toolbar button failed: %v", err)
	}
	if !tt.HasText("Commit & Push") {
		t.Fatalf("expected inline Commit strip open; texts=%q", tt.Texts())
	}
	if err := tt.Click("Commit message"); err != nil {
		t.Fatalf("click Commit message input failed: %v", err)
	}
	tt.Type("feat: add diff review bar")
	waitUntil(t, tt, "the files", func() bool { return tt.HasText("All 2 files") })
	if err := tt.Click("Submit commit"); err != nil {
		t.Fatalf("click Submit commit failed: %v", err)
	}

	waitUntil(t, tt, "git.commit and diff refresh", func() bool {
		return len(bk.snapshotCommits()) == 1 && len(bk.snapshotDiffs()) >= 1 && tt.HasText("No changes")
	})

	cp := bk.snapshotCommits()[0]
	if cp.HostID != "host-vps-1" || cp.WorktreePath != "/srv/repos/nova-wt" || cp.ThreadID != tid || cp.Message != "feat: add diff review bar" || !slices.Equal(cp.Paths, names) || len(cp.Deleted) != 0 {
		t.Fatalf("unexpected GitCommitParams: %+v", cp)
	}
	if len(bk.snapshotPushes()) != 0 {
		t.Fatalf("expected 0 git.push calls on Commit-only, got %+v", bk.snapshotPushes())
	}
	if tt.HasText("Commit & Push") {
		t.Fatalf("expected Commit strip closed after success; texts=%q", tt.Texts())
	}

	foundCommitToast := false
	for _, toast := range st.Toasts {
		if toast.Kind == state.ToastSuccess && toast.Title == "Committed" && strings.Contains(toast.Body, "a1b2c3d") {
			foundCommitToast = true
			break
		}
	}
	if !foundCommitToast {
		t.Fatalf("expected 'Committed' toast with short SHA a1b2c3d, got %+v", st.Toasts)
	}

	// Verify Push and Open PR stay usable even when working tree diff is empty!
	if !tt.HasText("No changes") || !tt.HasText("Push") || !tt.HasText("Open PR") {
		t.Fatalf("expected Push and Open PR usable on empty diff; texts=%q", tt.Texts())
	}

	// 2. Re-seed diff and test "Commit & Push"
	if err := mgr.SetDiffPatch(tid, diffTab.ID, sampleTwoFilePatch()); err != nil {
		t.Fatalf("SetDiffPatch failed: %v", err)
	}
	bk.mu.Lock()
	bk.commitSHA, bk.diffFiles = "deadbeef123456", changed
	bk.mu.Unlock()
	tt.Frame()

	if err := tt.Click("Commit"); err != nil {
		t.Fatalf("click Commit toolbar button #2 failed: %v", err)
	}
	if err := tt.Click("Commit message"); err != nil {
		t.Fatalf("click Commit message input #2 failed: %v", err)
	}
	tt.Type("fix: polish git bar")
	waitUntil(t, tt, "the files again", func() bool { return tt.HasText("All 2 files") })
	if err := tt.Click("Commit & Push"); err != nil {
		t.Fatalf("click Commit & Push failed: %v", err)
	}

	waitUntil(t, tt, "git.commit + git.push + diff refresh", func() bool {
		return len(bk.snapshotCommits()) == 2 && len(bk.snapshotPushes()) == 1 && len(bk.snapshotDiffs()) >= 2
	})
	pp := bk.snapshotPushes()[0]
	if pp.HostID != "host-vps-1" || pp.WorktreePath != "/srv/repos/nova-wt" || pp.ThreadID != tid || pp.Branch != "feat/diff-review" || !pp.SetUpstream {
		t.Fatalf("unexpected GitPushParams: %+v", pp)
	}
	foundCPToast := false
	for _, toast := range st.Toasts {
		if toast.Kind == state.ToastSuccess && toast.Title == "Committed & pushed" && strings.Contains(toast.Body, "deadbee") {
			foundCPToast = true
			break
		}
	}
	if !foundCPToast {
		t.Fatalf("expected 'Committed & pushed' toast with short SHA deadbee, got %+v", st.Toasts)
	}
}

func TestDiffGitPushBusyAndError(t *testing.T) {
	gate := make(chan struct{})
	started := make(chan struct{}, 1)
	bk := &diffReviewMockBackend{
		pushGate:  gate,
		pushStart: started,
	}
	st := state.NewAppState(bk)
	tid := "thread-git-push"
	st.Threads = []protocol.Thread{
		{ID: tid, WorktreePath: "/workspace/demo", Branch: "feat/push-test"},
	}

	mgr := panes.NewManager()
	defer mgr.Close()

	diffTab := state.PaneTab{ID: "tab-diffs", Kind: state.PaneDiffs, Title: "Diffs", Closable: true}
	// Intentionally leave diff files empty (post-commit state)
	mgr.SetDiffFiles(tid, diffTab.ID, nil, nil)

	view := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, diffTab, "side", true)
	}
	tt := ui.NewTester(view, 1200, 760)
	t.Cleanup(tt.Close)

	// 1. Click Push -> enters busy "Pushing…" state
	if err := tt.Click("Push"); err != nil {
		t.Fatalf("click Push failed: %v", err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for git.push to start")
	}
	tt.Frame()
	if !tt.HasText("Pushing…") {
		t.Fatalf("expected 'Pushing…' label while push is in flight; texts=%q", tt.Texts())
	}

	// Release push gate -> success toast
	close(gate)
	waitUntil(t, tt, "push completion", func() bool {
		return tt.HasText("Push") && !tt.HasText("Pushing…")
	})
	pushes := bk.snapshotPushes()
	if len(pushes) != 1 || pushes[0].WorktreePath != "/workspace/demo" || pushes[0].Branch != "feat/push-test" || !pushes[0].SetUpstream {
		t.Fatalf("unexpected GitPushParams: %+v", pushes)
	}
	foundPushToast := false
	for _, toast := range st.Toasts {
		if toast.Kind == state.ToastSuccess && toast.Title == "Pushed" && strings.Contains(toast.Body, "feat/push-test") {
			foundPushToast = true
			break
		}
	}
	if !foundPushToast {
		t.Fatalf("expected 'Pushed' success toast, got %+v", st.Toasts)
	}

	// 2. Push failure shows once: in the pane, not in a toast too
	bk.mu.Lock()
	bk.pushGate = nil
	bk.pushStart = nil
	bk.pushErr = errors.New("rejected: non-fast-forward")
	bk.mu.Unlock()

	if err := tt.Click("Push"); err != nil {
		t.Fatalf("click Push #2 failed: %v", err)
	}
	waitUntil(t, tt, "push error surfaced", func() bool {
		return tt.HasText("rejected: non-fast-forward")
	})
	for _, toast := range st.Toasts {
		if toast.Kind == state.ToastError {
			t.Errorf("the pane says it, and a toast too: %+v", toast)
		}
	}
}

func TestDiffOpenPRPrefillDraftCreateAndError(t *testing.T) {
	bk := &diffReviewMockBackend{
		prDraft: protocol.PullDraft{Branch: "feat/diff-review", Base: "main", Title: "Queue comments on a diff", Local: true, Known: true, Commits: 1, Uncommitted: 2},
		status:  protocol.GitStatus{Unpushed: 1, Modified: []string{"a", "b"}},
		prResult: protocol.PullRequest{
			ID:         "org/nova#42",
			Number:     42,
			Title:      "Add diff review bar",
			State:      protocol.PullStateDraft,
			Draft:      true,
			URL:        "https://github.com/org/nova/pull/42",
			HeadBranch: "feat/diff-review",
			BaseBranch: "main",
		},
	}
	st := state.NewAppState(bk)
	tid := "thread-pr-1"
	st.Projects = []protocol.Project{
		{ID: "proj-1", Name: "Nova", RootPath: "/workspace/nova", DefaultBranch: "main"},
	}
	st.Threads = []protocol.Thread{
		{
			ID:           tid,
			ProjectID:    "proj-1",
			Title:        "Add diff review bar",
			WorktreePath: "/workspace/nova-wt",
			Branch:       "feat/diff-review",
		},
	}

	mgr := panes.NewManager()
	defer mgr.Close()

	diffTab := state.PaneTab{ID: "tab-diffs", Kind: state.PaneDiffs, Title: "Diffs", Closable: true}
	// Empty uncommitted diff (right after commit & push)
	mgr.SetDiffFiles(tid, diffTab.ID, nil, nil)

	view := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, diffTab, "side", true)
	}
	tt := ui.NewTester(view, 1200, 760)
	t.Cleanup(tt.Close)

	// Open Commit first, then click Open PR -> mutually exclusive switch to PR strip
	if err := tt.Click("Commit"); err != nil {
		t.Fatalf("click Commit failed: %v", err)
	}
	if !tt.HasText("Commit & Push") {
		t.Fatalf("expected Commit strip open; texts=%q", tt.Texts())
	}
	if err := tt.Click("Open PR"); err != nil {
		t.Fatalf("click Open PR failed: %v", err)
	}
	if tt.HasText("Commit & Push") {
		t.Fatalf("expected Commit strip closed when Open PR opens; texts=%q", tt.Texts())
	}
	waitUntil(t, tt, "what opening it does first", func() bool {
		return tt.HasText("Pushes feat/diff-review first. 2 files uncommitted, which it won't have.")
	})
	if !tt.HasText("Create PR") || !tt.HasText("Draft") || !tt.HasText("PR title") {
		t.Fatalf("expected Open PR strip controls; texts=%q", tt.Texts())
	}

	// Render Open PR strip in both Light & Dark modes
	assertValidRGBA(t, tt.Image())
	tt.SetDark(true)
	tt.Frame()
	assertValidRGBA(t, tt.Image())
	tt.SetDark(false)
	tt.Frame()

	// Fill optional description and toggle Draft (leaving auto-seeded PR title untouched!)
	if err := tt.Click("PR description"); err != nil {
		t.Fatalf("click PR description failed: %v", err)
	}
	tt.Type("Batch inline comments and quick git bar.")
	if err := tt.Click("Draft"); err != nil {
		t.Fatalf("click Draft checkbox failed: %v", err)
	}
	if err := tt.Click("Create PR"); err != nil {
		t.Fatalf("click Create PR failed: %v", err)
	}

	waitUntil(t, tt, "pr.create completion", func() bool {
		return len(bk.snapshotPRs()) == 1 && !tt.HasText("Create PR")
	})

	prp := bk.snapshotPRs()[0]
	if prp.RepoPath != "/workspace/nova-wt" ||
		prp.Title != "Queue comments on a diff" || // of the commit, not of the chat
		prp.Body != "Batch inline comments and quick git bar." ||
		prp.BaseBranch != "main" ||
		prp.HeadBranch != "feat/diff-review" ||
		!prp.Draft ||
		prp.ThreadID != tid {
		t.Fatalf("unexpected PRCreateParams: %+v", prp)
	}

	foundPRToast := false
	for _, toast := range st.Toasts {
		if toast.Kind == state.ToastSuccess &&
			toast.Title == "PR #42 created" &&
			strings.Contains(toast.Body, "https://github.com/org/nova/pull/42") {
			foundPRToast = true
			break
		}
	}
	if !foundPRToast {
		t.Fatalf("expected 'PR #42 created' success toast with URL, got %+v", st.Toasts)
	}
	if len(st.Pulls) != 1 || st.Pulls[0].ID != "org/nova#42" {
		t.Fatalf("expected created PR appended to st.Pulls, got %+v", st.Pulls)
	}

	waitUntil(t, tt, "what isn't on GitHub", func() bool { return tt.HasText("1 commit not pushed · 2 files uncommitted") })

	// Verify fallback to branch name when an older hub suggests nothing + inline error on failure
	st.Threads[0].Title = ""
	st.Threads[0].Branch = "feat/fallback-branch"
	bk.mu.Lock()
	bk.prErr = errors.New("gh: authentication required")
	bk.prDraft = protocol.PullDraft{}
	bk.mu.Unlock()

	if err := tt.Click("Open PR"); err != nil {
		t.Fatalf("click Open PR #2 failed: %v", err)
	}
	waitUntil(t, tt, "the branch as a title", func() bool { return tt.HasText("feat/fallback-branch") })
	if err := tt.Click("Create PR"); err != nil {
		t.Fatalf("click Create PR #2 failed: %v", err)
	}
	waitUntil(t, tt, "pr.create error surfaced", func() bool {
		return len(bk.snapshotPRs()) == 2 && tt.HasText("gh: authentication required")
	})
	prp2 := bk.snapshotPRs()[1]
	if prp2.Title != "feat/fallback-branch" {
		t.Fatalf("expected PR title pre-filled from branch name, got %q", prp2.Title)
	}
	if !tt.HasText("Create PR") {
		t.Fatalf("expected PR strip to remain open on error so user can retry; texts=%q", tt.Texts())
	}
	for _, toast := range st.Toasts {
		if toast.Kind == state.ToastError {
			t.Errorf("the pane says it, and a toast too: %+v", toast)
		}
	}
}

// A comment that the hub refuses, or doesn't answer, waits with the thread's
// unsent messages, whether its pane is still open or not, on the hub it is for.
func TestReviewThatTheHubRefusesWaitsToBeSentAgain(t *testing.T) {
	refused := protocol.NewRPCError(protocol.ErrCodeNotFound, "no such thread", false)
	for _, button := range []string{"Queue", "Send"} {
		for _, during := range []string{"", "close", "switch"} {
			for err, arrived := range map[error]bool{refused: false, context.DeadlineExceeded: true} {
				t.Run(fmt.Sprintf("%s/%s/%v", button, during, arrived), func(t *testing.T) {
					release := make(chan struct{})
					bk := &diffReviewMockBackend{sendErr: err, onSend: func() { <-release }}
					st := state.NewAppState(bk)
					st.ActiveHub = state.HubProfileView{ID: "A"}
					tid := "thread-refused"
					mgr := panes.NewManager()
					defer mgr.Close()
					diffTab := state.PaneTab{ID: "tab-diffs", Kind: state.PaneDiffs, Title: "Diffs", Closable: true}
					if err := mgr.SetDiffPatch(tid, diffTab.ID, sampleTwoFilePatch()); err != nil {
						t.Fatal(err)
					}
					tt := ui.NewTester(func() {
						theme.ApplySystemTheme(theme.Overrides{})
						mgr.RenderPane(st, tid, diffTab, "side", true)
					}, 1200, 760)
					t.Cleanup(tt.Close)
					click := func(label string) {
						t.Helper()
						if err := tt.Click(label); err != nil {
							t.Fatal(err)
						}
					}
					mgr.StartDiffComment(tid, diffTab.ID, "internal/app/greeter.go", editor.DiffLineRange{Side: editor.DiffNew, Start: 3, End: 4})
					tt.Frame()
					click("Review comment")
					tt.Type("Written with care.")
					click(button)
					if button == "Queue" {
						click("Send Review (1)")
					}
					switch during {
					case "close":
						mgr.ClosePane(tid, diffTab.ID)
					case "switch":
						st.SwitchToHub(state.HubProfileView{ID: "B"})
					}
					close(release)
					waitUntil(t, tt, "the refusal", func() bool { m := st.UnsentMessages[tid]; return len(m) > 0 && !m[0].Sending })
					if during == "switch" {
						if len(st.Unsent(tid))+len(st.Toasts) != 0 {
							t.Errorf("hub B shows %+v, %+v", st.Unsent(tid), st.Toasts)
						}
						st.SwitchToHub(state.HubProfileView{ID: "A"})
					} else if len(st.Toasts) != 1 || st.Toasts[0].Kind != state.ToastError || strings.Contains(st.Toasts[0].Body, protocol.MayHaveArrived) != arrived {
						t.Errorf("toasts %+v", st.Toasts)
					}
					sent, unsent := bk.snapshotSent(), st.Unsent(tid)
					if len(unsent) != 1 || !strings.Contains(unsent[0].Text, "Written with care.") || unsent[0].MayHaveArrived != arrived ||
						unsent[0].CommandID == "" || unsent[0].CommandID != sent[0].CommandID {
						t.Errorf("sent %+v, unsent %+v", sent, unsent)
					}
					tt.Frame()
					if tt.HasText("Written with care.") {
						t.Error("the lines show it as sent")
					}
				})
			}
		}
	}
}

// A review that may have arrived is sent again as the message it was, apart from
// newer comments. The same words written anew are a new message.
func TestReviewSentAgainStaysTheSameMessage(t *testing.T) {
	bk := &diffReviewMockBackend{sendErr: context.DeadlineExceeded}
	st := state.NewAppState(bk)
	tid := "thread-again"
	mgr := panes.NewManager()
	defer mgr.Close()
	diffTab := state.PaneTab{ID: "tab-diffs", Kind: state.PaneDiffs, Title: "Diffs", Closable: true}
	if err := mgr.SetDiffPatch(tid, diffTab.ID, sampleTwoFilePatch()); err != nil {
		t.Fatal(err)
	}
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, diffTab, "side", true)
	}, 1200, 760)
	t.Cleanup(tt.Close)
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
	}
	comment := func(text, button string) {
		t.Helper()
		mgr.StartDiffComment(tid, diffTab.ID, "internal/app/greeter.go", editor.DiffLineRange{Side: editor.DiffNew, Start: 3, End: 4})
		tt.Frame()
		click("Review comment")
		tt.Type(text)
		click(button)
	}
	// sent waits for the answers up to message n, each of which shows a toast.
	sent := func(n int) []protocol.MessageSendParams {
		t.Helper()
		waitUntil(t, tt, "the sends", func() bool { return len(bk.snapshotSent()) == n && len(st.Toasts) == n })
		return bk.snapshotSent()
	}
	comment("First.", "Queue")
	comment("With it.", "Queue")
	click("Send Review (2)")
	first := sent(1)[0]
	comment("Second.", "Queue")
	click("Send Review (1)")
	if second := sent(2)[1]; strings.Contains(second.Text, "First.") || second.CommandID == first.CommandID {
		t.Errorf("the new comment went out as %+v, the first as %+v", second, first)
	}
	// As the thread's Send again does. That one is refused says nothing of the
	// first try.
	bk.mu.Lock()
	bk.sendErr = protocol.NewRPCError(protocol.ErrCodeNotFound, "no such thread", false)
	bk.mu.Unlock()
	st.SendUnsentAgain(protocol.MessageSendParams{ThreadID: tid}, first.CommandID, false)
	if again := sent(3)[2]; again.CommandID != first.CommandID || again.Text != first.Text || !strings.Contains(again.Text, "With it.") {
		t.Errorf("sent again as %+v, first as %+v", again, first)
	}
	if msg, ok := st.TakeUnsentMessage(tid, first.CommandID); !ok || !msg.MayHaveArrived || msg.Text != first.Text || !strings.Contains(st.Toasts[2].Body, protocol.MayHaveArrived) {
		t.Errorf("after the refusal: unsent %+v, toasts %+v", msg, st.Toasts)
	}
	comment("Second.", "Queue")
	click("Send Review (1)")
	if last := sent(4); last[3].Text != last[1].Text || last[3].CommandID == last[1].CommandID {
		t.Errorf("written anew it went out as %+v, before as %+v", last[3], last[1])
	}
}

// Without a hub, a comment waits like one that a hub refused.
func TestReviewWithoutAHubIsKept(t *testing.T) {
	st := state.NewAppState(nil)
	failed := false
	panes.SendToThread(st, func(_ time.Duration, work func(context.Context) error, done func(error)) { done(work(context.Background())) },
		"th", state.UnsentMessage{CommandID: "c", Text: "Why?", MayHaveArrived: true}, nil, func() { failed = true })
	if unsent := st.Unsent("th"); !failed || len(unsent) != 1 || unsent[0].Text != "Why?" || unsent[0].CommandID != "c" || !unsent[0].MayHaveArrived {
		t.Errorf("failed %v, unsent %+v", failed, unsent)
	}
}

func TestNestedChatKeepsUnsentMessagesOutOfTheBox(t *testing.T) {
	bk := &diffReviewMockBackend{sendErr: context.DeadlineExceeded}
	st := state.NewAppState(bk)
	st.UpsertThread(protocol.Thread{ID: "side-1", Title: "Explore", Kind: protocol.ThreadKindSideThread, ParentThreadID: "main", Status: protocol.ThreadStatusIdle})
	mgr := panes.NewManager()
	defer mgr.Close()
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, "main", state.PaneTab{ID: "tab-side", Kind: state.PaneSideThread, Title: "Explore", ResourceID: "side-1"}, "side", true)
	}, 420, 700)
	t.Cleanup(tt.Close)
	tt.Frame()
	if err := tt.Click("Message Explore..."); err != nil {
		t.Fatal(err)
	}
	tt.Type("look at the parser")
	tt.Key(0, ui.KeyEnter)
	waitUntil(t, tt, "the unsent message", func() bool { return tt.HasText("Send again") })
	tt.Key(0, ui.KeyEnter)
	bk.mu.Lock()
	bk.sendErr = nil
	bk.mu.Unlock()
	if err := tt.Click("Send again"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, tt, "the second send", func() bool {
		bk.mu.Lock()
		defer bk.mu.Unlock()
		return len(bk.sentMessages) == 2
	})
	if first, again := bk.sentMessages[0], bk.sentMessages[1]; again.Text != "look at the parser" || again.CommandID == "" || again.CommandID != first.CommandID {
		t.Errorf("sent %+v, then %+v", first, again)
	}
	if tt.HasText("Send again") {
		t.Error("the message still waits")
	}
}

type lostCreateHub struct {
	diffReviewMockBackend
	lists   []protocol.PRListParams
	offline bool
}

func (h *lostCreateHub) ListPulls(_ context.Context, p protocol.PRListParams) (protocol.PRListResult, error) {
	h.lists = append(h.lists, p)
	if h.offline {
		return protocol.PRListResult{}, protocol.NewRPCError(protocol.ErrCodeUnavailable, "machine offline", true)
	}
	return protocol.PRListResult{Pulls: []protocol.PullRequest{{ID: "created"}}}, nil
}

func lostCreate(t *testing.T, offline bool, capabilities ...string) (*lostCreateHub, *state.AppState) {
	t.Helper()
	h := &lostCreateHub{}
	h.offline = offline
	h.prErr = protocol.NewRPCError(protocol.ErrCodeOutcomeUnknown, "worker disconnected", false)
	st := state.NewAppState(h)
	st.DaemonInfo = &protocol.DaemonInfo{Capabilities: capabilities}
	st.SetConnection(state.ConnConnected)
	st.Threads = []protocol.Thread{{ID: "t", HostID: "worker", WorktreePath: "/repo"}}
	ch := panes.NewChanges()
	ch.PRTitle.Set("New")
	ch.CreatePR(st, st.RunAsync, "t", func() { t.Error("claimed success without a reply") })
	if got := ch.ActionErr.Peek(); got != "The connection was lost. The pull request may have gone through." {
		t.Errorf("message %q", got)
	}
	return h, st
}

func TestLostCreateOnAnotherMachine(t *testing.T) {
	h, st := lostCreate(t, false, protocol.CapabilityThreadPulls)
	want := protocol.PRListParams{ThreadID: "t", RepoPath: "/repo", Refresh: true}
	if len(h.prCalls) != 1 || len(h.lists) != 1 || h.lists[0] != want || len(st.Pulls) != 1 || st.Pulls[0].ID != "created" {
		t.Fatalf("creates %+v, lists %+v, pulls %+v", h.prCalls, h.lists, st.Pulls)
	}
}

func TestLostCreateWaitsForItsMachine(t *testing.T) {
	h, st := lostCreate(t, true, protocol.CapabilityThreadPulls)
	back := func(id string) {
		st.ApplyHint(protocol.HintEvent{Table: protocol.TableHosts, HostIsBack: true, Scopes: protocol.HintScopes{HostID: id}})
	}
	h.offline = false
	back("another")
	if len(h.lists) != 1 || len(st.Pulls) != 0 {
		t.Fatalf("retried too soon: lists %+v, pulls %+v", h.lists, st.Pulls)
	}
	back("worker")
	back("worker")
	if len(h.prCalls) != 1 || len(h.lists) != 2 || h.lists[0] != h.lists[1] || len(st.Pulls) != 1 || st.Pulls[0].ID != "created" {
		t.Fatalf("creates %+v, lists %+v, pulls %+v", h.prCalls, h.lists, st.Pulls)
	}
}

func TestLostCreateSkipsOlderHub(t *testing.T) {
	h, st := lostCreate(t, false, "git")
	if len(h.prCalls) != 1 || len(h.lists) != 0 || len(st.Pulls) != 0 {
		t.Fatalf("older hub was asked about a remote path: lists %+v, pulls %+v", h.lists, st.Pulls)
	}
}

// What is suggested for one branch isn't sent for another.
func TestPullTextIsOfTheBranchItWasSuggestedFor(t *testing.T) {
	bk := &diffReviewMockBackend{prDraft: protocol.PullDraft{Branch: "a", Base: "main", Title: "Of a", Local: true, Known: true, Commits: 1}}
	st := state.NewAppState(bk)
	st.Threads = []protocol.Thread{{ID: "t", WorktreePath: "/w", Branch: "a"}}
	ch := panes.NewChanges()
	var answers []func()
	later := func(_ time.Duration, work func(context.Context) error, done func(error)) {
		err := work(t.Context())
		answers = append(answers, func() { done(err) })
	}
	answer := func() { next := answers[0]; answers = answers[1:]; next() }

	ch.SuggestPR(st, later, "t")
	st.Threads[0].Branch = "b" // while the hub looks
	bk.prDraft.Branch, bk.prDraft.Title = "b", "Of b"
	answer()
	if got := ch.PRTitle.Peek(); got != "" {
		t.Fatalf("on b, and the title is %q", got)
	}
	answer()
	if got := ch.PRTitle.Peek(); got != "Of b" {
		t.Fatalf("the title is %q", got)
	}

	st.Threads[0].Branch = "c"
	bk.prDraft.Branch, bk.prDraft.Title = "c", "Of c"
	ch.CreatePR(st, later, "t", func() {})
	if len(bk.snapshotPRs()) != 0 || !strings.Contains(ch.ActionErr.Peek(), "The thread is on c now, and was on b.") {
		t.Fatalf("created %+v, says %q", bk.snapshotPRs(), ch.ActionErr.Peek())
	}
	if got := ch.PRTitle.Peek(); got != "" {
		t.Fatalf("while the hub looks, the title is still %q", got)
	}
	answer()
	ch.CreatePR(st, later, "t", func() {})
	if prs := bk.snapshotPRs(); len(prs) != 1 || prs[0].HeadBranch != "c" || prs[0].Title != "Of c" {
		t.Fatalf("created %+v", prs)
	}
}
