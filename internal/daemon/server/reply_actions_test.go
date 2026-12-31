package server_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/captaintest"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

type replyActionFixture struct {
	srv     *server.Server
	adapter *provider.MockAdapter
	full    *client.Client
	project *protocol.Project
}

func newReplyActionFixture(t *testing.T, scripts ...provider.MockTurnScript) replyActionFixture {
	t.Helper()
	adapter := provider.NewMockAdapter(scripts...)
	srv := startTestServer(t, adapter)
	full := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	proj, err := full.ProjectCreate(context.Background(), protocol.ProjectCreateParams{Name: "Reply", Code: "RPLY", RootPath: t.TempDir()})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}
	return replyActionFixture{
		srv:     srv,
		adapter: adapter,
		full:    full,
		project: proj,
	}
}

// startSource creates a thread that is mid-turn on its first prompt.
func (f replyActionFixture) startSource(t *testing.T) *protocol.Thread {
	t.Helper()
	src, err := f.full.ThreadCreate(context.Background(), protocol.ThreadCreateParams{
		Title:         "Source",
		ProjectID:     f.project.ID,
		InitialPrompt: "Plan the work",
	})
	if err != nil {
		t.Fatalf("ThreadCreate: %v", err)
	}
	eventually(t, 3*time.Second, func() bool {
		run, msg := f.srv.Engine().ActiveTurnContext(src.ID)
		return run != "" && msg != ""
	}, "source turn never started")
	return src
}

func (f replyActionFixture) session(threadID string) *provider.MockSession {
	for _, s := range f.adapter.Sessions() {
		if s.Request().ThreadID == threadID {
			return s
		}
	}
	return nil
}

func (f replyActionFixture) action(t *testing.T, threadID, actionID string) protocol.ReplyAction {
	t.Helper()
	res, err := f.full.ReplyActionList(context.Background(), protocol.ReplyActionListParams{ThreadID: threadID})
	if err != nil {
		t.Fatalf("ReplyActionList: %v", err)
	}
	for _, a := range res.Actions {
		if a.ID == actionID {
			return a
		}
	}
	t.Fatalf("action %s not listed on thread %s", actionID, threadID)
	return protocol.ReplyAction{}
}

func eventually(t *testing.T, timeout time.Duration, pred func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !pred() {
		if time.Now().After(deadline) {
			t.Fatal(msg)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func firstUserText(t *testing.T, c *client.Client, threadID string) string {
	t.Helper()
	res, err := c.MessageList(context.Background(), protocol.MessageListParams{ThreadID: threadID})
	if err != nil {
		t.Fatalf("MessageList: %v", err)
	}
	for _, m := range res.Messages {
		if m.Role == protocol.RoleUser {
			return m.Text
		}
	}
	return ""
}

func TestReplyActionOfANamedReplyKeepsItsRun(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newReplyActionFixture(t, provider.MockTurnScript{TextChunks: []string{"working..."}, WaitUntilStopped: true})
	src := f.startSource(t)
	agent := newAgentClient(t, f.srv, src.ID)
	older, err := f.srv.Store().CreateMessage(ctx, protocol.Message{ThreadID: src.ID, Role: protocol.RoleAssistant, Text: "Before"})
	if err != nil {
		t.Fatal(err)
	}
	named, err := agent.ReplyActionCreate(ctx, protocol.ReplyActionCreateParams{
		ThreadID: src.ID, MessageID: older.ID,
		Actions: []protocol.ReplyActionInput{{Label: "Look again", Prompt: "Look again.", Target: protocol.ReplyActionTargetThread}},
	})
	if err != nil || named.Actions[0].MessageID != older.ID || named.Actions[0].RunID != "" {
		t.Fatalf("mid-turn action of an older reply without a run = %+v, %v", named, err)
	}
}

func TestReplyAction_AgentCreateBindsToReplyAndHydrates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newReplyActionFixture(t, provider.MockTurnScript{TextChunks: []string{"working..."}, WaitUntilStopped: true})
	src := f.startSource(t)
	agent := newAgentClient(t, f.srv, src.ID)
	activeRun, activeMsg := f.srv.Engine().ActiveTurnContext(src.ID)

	// Mid-turn, an agent's buttons bind to the reply being written.
	created, err := agent.ReplyActionCreate(ctx, protocol.ReplyActionCreateParams{
		ThreadID: src.ID,
		Actions:  []protocol.ReplyActionInput{{Label: "Write tests", Prompt: "Write the tests.", Target: protocol.ReplyActionTargetSubagent}},
	})
	if err != nil {
		t.Fatalf("agent ReplyActionCreate: %v", err)
	}
	bound := created.Actions[0]
	if bound.RunID != activeRun || bound.MessageID != activeMsg || bound.State != protocol.ReplyActionStateReady {
		t.Fatalf("mid-turn action = %+v, want ready on run %s message %s", bound, activeRun, activeMsg)
	}

	if _, err := f.full.ThreadStop(ctx, protocol.ThreadStopParams{ThreadID: src.ID}); err != nil {
		t.Fatalf("ThreadStop: %v", err)
	}
	eventually(t, 3*time.Second, func() bool { run, _ := f.srv.Engine().ActiveTurnContext(src.ID); return run == "" }, "source turn did not stop")

	// Once idle, buttons bind to the latest assistant reply.
	msgs, err := f.full.MessageList(ctx, protocol.MessageListParams{ThreadID: src.ID})
	if err != nil {
		t.Fatalf("MessageList: %v", err)
	}
	var lastReply protocol.Message
	for _, m := range msgs.Messages {
		if m.Role == protocol.RoleAssistant {
			lastReply = m
		}
	}
	if lastReply.ID == "" {
		t.Fatalf("no assistant reply in %+v", msgs.Messages)
	}
	if len(lastReply.Actions) != 1 || lastReply.Actions[0].ID != bound.ID {
		t.Fatalf("reply %s actions = %+v, want the mid-turn action", lastReply.ID, lastReply.Actions)
	}
	idle, err := agent.ReplyActionCreate(ctx, protocol.ReplyActionCreateParams{
		ThreadID: src.ID,
		Actions:  []protocol.ReplyActionInput{{Label: "Draft docs", Prompt: "Draft the docs.", Target: protocol.ReplyActionTargetThread}},
	})
	if err != nil {
		t.Fatalf("idle ReplyActionCreate: %v", err)
	}
	if got := idle.Actions[0]; got.MessageID != lastReply.ID || got.RunID != lastReply.RunID {
		t.Fatalf("idle action bound to (%s, %s), want latest reply (%s, %s)", got.MessageID, got.RunID, lastReply.ID, lastReply.RunID)
	}
	listed, err := agent.ReplyActionList(ctx, protocol.ReplyActionListParams{ThreadID: src.ID, MessageID: lastReply.ID})
	if err != nil || len(listed.Actions) != 2 {
		t.Fatalf("agent ReplyActionList = (%+v, %v), want both actions", listed, err)
	}

	// An agent may only point cwd inside its own workspace.
	inside := filepath.Join(f.project.RootPath, "pkg")
	if err := os.Mkdir(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	link := filepath.Join(f.project.RootPath, "escape")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	ok, err := agent.ReplyActionCreate(ctx, protocol.ReplyActionCreateParams{
		ThreadID: src.ID,
		Actions:  []protocol.ReplyActionInput{{Label: "In pkg", Prompt: "Work in pkg.", Target: protocol.ReplyActionTargetThread, Cwd: inside}},
	})
	if err != nil || ok.Actions[0].Cwd == "" {
		t.Fatalf("agent cwd inside project = (%+v, %v), want accepted", ok, err)
	}
	// Protected paths inside the daemon data dir (including dataDir itself and
	// bare dataDir/scratch) must be rejected even if they exist on disk.
	dataDir := f.srv.Store().DataDir()
	bareScratch := filepath.Join(dataDir, "scratch")
	if err := os.MkdirAll(bareScratch, 0o755); err != nil {
		t.Fatal(err)
	}
	protectedSub := filepath.Join(dataDir, "secrets")
	if err := os.MkdirAll(protectedSub, 0o755); err != nil {
		t.Fatal(err)
	}
	otherWorktree := filepath.Join(dataDir, "worktrees", "other-proj", "wt-1")
	if err := os.MkdirAll(otherWorktree, 0o755); err != nil {
		t.Fatal(err)
	}
	otherScratch := filepath.Join(dataDir, "scratch", "other-thread")
	if err := os.MkdirAll(otherScratch, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, cwd := range []string{filepath.Join(f.project.RootPath, ".."), outside, link, filepath.Join(f.project.RootPath, "missing"), dataDir, bareScratch, protectedSub, otherWorktree, otherScratch} {
		_, err := agent.ReplyActionCreate(ctx, protocol.ReplyActionCreateParams{
			ThreadID: src.ID,
			Actions:  []protocol.ReplyActionInput{{Label: "Escape", Prompt: "Escape.", Target: protocol.ReplyActionTargetThread, Cwd: cwd}},
		})
		if err == nil || !strings.Contains(err.Error(), "cwd") {
			t.Fatalf("agent cwd %q: err = %v, want a cwd rejection", cwd, err)
		}
	}
	// Full-scope create also rejects protected daemon data dir paths.
	if _, err := f.full.ReplyActionCreate(ctx, protocol.ReplyActionCreateParams{
		ThreadID: src.ID,
		Actions:  []protocol.ReplyActionInput{{Label: "Protected", Prompt: "Escape.", Target: protocol.ReplyActionTargetThread, Cwd: protectedSub}},
	}); err == nil || !strings.Contains(err.Error(), "cwd") {
		t.Fatalf("full-scope protected dataDir cwd: err = %v, want rejection", err)
	}

	// An agent may offer buttons but never press them.
	if _, err := agent.ReplyActionPress(ctx, protocol.ReplyActionPressParams{ActionID: bound.ID}); err == nil {
		t.Fatal("agent ReplyActionPress succeeded, want scope rejection")
	}
	if got := f.action(t, src.ID, bound.ID); got.State != protocol.ReplyActionStateReady {
		t.Fatalf("action state after agent press = %s, want ready", got.State)
	}
}

func TestReplyAction_PressThreadStartsStandaloneThreadOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newReplyActionFixture(t, provider.MockTurnScript{TextChunks: []string{"working..."}, WaitUntilStopped: true})
	src := f.startSource(t)
	agent := newAgentClient(t, f.srv, src.ID)
	srcRun, srcMsg := f.srv.Engine().ActiveTurnContext(src.ID)

	created, err := agent.ReplyActionCreate(ctx, protocol.ReplyActionCreateParams{
		ThreadID: src.ID,
		Actions:  []protocol.ReplyActionInput{{Label: "Draft docs", Prompt: "Draft the docs for the plan.", Target: protocol.ReplyActionTargetThread}},
	})
	if err != nil {
		t.Fatalf("ReplyActionCreate: %v", err)
	}
	actionID := created.Actions[0].ID

	const presses = 8
	results := make([]*protocol.ReplyActionPressResult, presses)
	errs := make([]error, presses)
	var wg sync.WaitGroup
	for i := range presses {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = f.full.ReplyActionPress(ctx, protocol.ReplyActionPressParams{ThreadID: src.ID, ActionID: actionID})
		}()
	}
	wg.Wait()

	var first *protocol.ReplyActionPressResult
	for i, res := range results {
		if errs[i] != nil {
			t.Fatalf("press %d: %v", i, errs[i])
		}
		if !res.AlreadyStarted {
			if first != nil {
				t.Fatalf("two presses both started a thread: %s and %s", first.Action.StartedThreadID, res.Action.StartedThreadID)
			}
			first = res
		}
	}
	if first == nil || first.Thread == nil {
		t.Fatalf("no press started a thread: %+v", results)
	}
	started := *first.Thread
	for i, res := range results {
		if res.Action.StartedThreadID != started.ID || res.Action.State != protocol.ReplyActionStateStarted {
			t.Fatalf("press %d action = %+v, want started on %s", i, res.Action, started.ID)
		}
		if res.AlreadyStarted && (res.Thread == nil || res.Thread.ID != started.ID) {
			t.Fatalf("press %d repeat thread = %+v, want %s", i, res.Thread, started.ID)
		}
	}

	threads, err := f.srv.Store().ListThreads(ctx, protocol.ThreadListParams{ProjectID: f.project.ID})
	if err != nil {
		t.Fatalf("ListThreads: %v", err)
	}
	if len(threads.Threads) != 2 {
		t.Fatalf("project holds %d threads, want source plus one started thread", len(threads.Threads))
	}
	if started.Kind != protocol.ThreadKindThread || started.ParentThreadID != "" || started.ProjectID != f.project.ID {
		t.Fatalf("started thread = kind %s parent %q project %q, want standalone thread in %s", started.Kind, started.ParentThreadID, started.ProjectID, f.project.ID)
	}
	prompt := firstUserText(t, f.full, started.ID)
	for _, want := range []string{"thread:" + src.ID + "#" + srcMsg, "(message `" + srcMsg + "`)", "Draft the docs for the plan."} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("started thread prompt %q missing %q", prompt, want)
		}
	}
	eventually(t, 3*time.Second, func() bool { return f.session(started.ID) != nil }, "started thread never ran")

	if run, _ := f.srv.Engine().ActiveTurnContext(src.ID); run != srcRun {
		t.Fatalf("source run changed from %s to %q", srcRun, run)
	}
	if n := f.session(src.ID).StopCount(); n != 0 {
		t.Fatalf("source turn was stopped %d times, want 0", n)
	}
}

func TestReplyAction_PressSubagentReportsBackToParent(t *testing.T) {
	// Not parallel: it relies on short fixed delays, which a busy machine stretches.
	ctx := context.Background()
	slow := provider.MockTurnScript{TextChunks: []string{"a", "b", "c", "d", "e"}, StepDelay: 120 * time.Millisecond}
	f := newReplyActionFixture(t, slow)
	src := f.startSource(t)
	srcRun, _ := f.srv.Engine().ActiveTurnContext(src.ID)

	created, err := f.full.ReplyActionCreate(ctx, protocol.ReplyActionCreateParams{
		ThreadID: src.ID,
		Actions:  []protocol.ReplyActionInput{{Label: "Check logs", Prompt: "Check the logs and report.", Target: protocol.ReplyActionTargetSubagent}},
	})
	if err != nil {
		t.Fatalf("ReplyActionCreate: %v", err)
	}
	res, err := f.full.ReplyActionPress(ctx, protocol.ReplyActionPressParams{ActionID: created.Actions[0].ID})
	if err != nil {
		t.Fatalf("ReplyActionPress: %v", err)
	}
	sub := res.Thread
	if sub == nil || sub.Kind != protocol.ThreadKindSubagent || sub.ParentThreadID != src.ID || sub.Subagent == nil || sub.Subagent.Path != "1" || sub.Subagent.Placement != protocol.SubagentPlacementShared {
		t.Fatalf("pressed thread = %+v, want subagent of %s", sub, src.ID)
	}
	if run, _ := f.srv.Engine().ActiveTurnContext(src.ID); run != srcRun {
		t.Fatalf("press changed the parent run from %s to %q", srcRun, run)
	}

	eventually(t, 10*time.Second, func() bool {
		s := f.session(src.ID)
		if s == nil {
			return false
		}
		for _, turn := range s.SentTurns() {
			if strings.Contains(turn.Text, "[Subagent completion notification]") && strings.Contains(turn.Text, sub.ID) {
				return true
			}
		}
		return false
	}, "subagent completion never woke the parent")

	run, err := f.srv.Store().GetRun(ctx, srcRun)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if run.Status != protocol.RunStatusCompleted {
		t.Fatalf("parent run status = %s, want completed (not interrupted)", run.Status)
	}
	if n := f.session(src.ID).StopCount(); n != 0 {
		t.Fatalf("parent turn was stopped %d times, want 0", n)
	}
}

func TestReplyAction_PressFailureRetriesAndModelOverride(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newReplyActionFixture(t)
	src, err := f.full.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Source", ProjectID: f.project.ID})
	if err != nil {
		t.Fatalf("ThreadCreate: %v", err)
	}
	dir := filepath.Join(f.project.RootPath, "svc")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	created, err := f.full.ReplyActionCreate(ctx, protocol.ReplyActionCreateParams{
		ThreadID: src.ID,
		Actions: []protocol.ReplyActionInput{
			{Label: "Fix svc", Prompt: "Fix the service.", Target: protocol.ReplyActionTargetThread, Cwd: dir},
			{Label: "Bare model", Prompt: "Review.", Target: protocol.ReplyActionTargetSubagent, ModelID: "mock-sonnet"},
			{Label: "Qualified model", Prompt: "Review.", Target: protocol.ReplyActionTargetSubagent, ModelID: "mock/mock-opus"},
		},
	})
	if err != nil {
		t.Fatalf("ReplyActionCreate: %v", err)
	}
	cwdAction := created.Actions[0]

	other, err := f.full.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Other", ProjectID: f.project.ID})
	if err != nil {
		t.Fatalf("ThreadCreate: %v", err)
	}
	if _, err := f.full.ReplyActionPress(ctx, protocol.ReplyActionPressParams{ThreadID: other.ID, ActionID: cwdAction.ID}); err == nil {
		t.Fatal("press through another thread succeeded, want rejection")
	}

	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := f.full.ReplyActionPress(ctx, protocol.ReplyActionPressParams{ActionID: cwdAction.ID}); err == nil {
		t.Fatal("press with a missing cwd succeeded, want failure")
	}
	if got := f.action(t, src.ID, cwdAction.ID); got.State != protocol.ReplyActionStateFailed || got.Error == "" {
		t.Fatalf("action after failed press = %+v, want failed with an error", got)
	}

	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	retry, err := f.full.ReplyActionPress(ctx, protocol.ReplyActionPressParams{ActionID: cwdAction.ID})
	if err != nil {
		t.Fatalf("retry press: %v", err)
	}
	if retry.AlreadyStarted || retry.Action.State != protocol.ReplyActionStateStarted || retry.Thread == nil {
		t.Fatalf("retry = %+v, want a freshly started thread", retry)
	}
	wantDir, _ := filepath.EvalSymlinks(dir)
	if gotDir, _ := filepath.EvalSymlinks(retry.Thread.WorktreePath); gotDir != wantDir {
		t.Fatalf("started thread cwd = %q, want %q", retry.Thread.WorktreePath, dir)
	}

	for _, tc := range []struct {
		action   protocol.ReplyAction
		provider string
		model    string
	}{
		{created.Actions[1], provider.MockDriverID, "mock-sonnet"},
		{created.Actions[2], provider.MockDriverID, "mock-opus"},
	} {
		res, err := f.full.ReplyActionPress(ctx, protocol.ReplyActionPressParams{ActionID: tc.action.ID})
		if err != nil {
			t.Fatalf("press %s: %v", tc.action.Label, err)
		}
		if res.Thread.ProviderID != tc.provider || res.Thread.ModelID != tc.model {
			t.Fatalf("%s started on %s/%s, want %s/%s", tc.action.Label, res.Thread.ProviderID, res.Thread.ModelID, tc.provider, tc.model)
		}
	}
}

func TestReplyAction_CrewSubagentWakesCrewNotCaptain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newReplyActionFixture(t)
	f.srv.Engine().CaptainReactor().SetCoalesceWindow(15 * time.Millisecond)

	capThread := captaintest.OnHub(t, f.srv.Store(), protocol.CaptainCreateParams{Title: "Captain", ProjectID: f.project.ID})
	crew, err := f.full.ThreadCreate(ctx, protocol.ThreadCreateParams{
		Title:          "Crew worker",
		Kind:           protocol.ThreadKindThread,
		ProjectID:      f.project.ID,
		ParentThreadID: capThread.ID,
		CaptainID:      capThread.ID,
	})
	if err != nil {
		t.Fatalf("create crew: %v", err)
	}
	created, err := f.full.ReplyActionCreate(ctx, protocol.ReplyActionCreateParams{
		ThreadID: crew.ID,
		Actions:  []protocol.ReplyActionInput{{Label: "Check diff", Prompt: "Check the diff.", Target: protocol.ReplyActionTargetSubagent}},
	})
	if err != nil {
		t.Fatalf("ReplyActionCreate: %v", err)
	}
	res, err := f.full.ReplyActionPress(ctx, protocol.ReplyActionPressParams{ThreadID: crew.ID, ActionID: created.Actions[0].ID})
	if err != nil {
		t.Fatalf("ReplyActionPress: %v", err)
	}
	if res.Thread.ParentThreadID != crew.ID || res.Thread.CaptainID != "" {
		t.Fatalf("crew subagent parent=%q captain=%q, want parent=%q captain=\"\"", res.Thread.ParentThreadID, res.Thread.CaptainID, crew.ID)
	}

	// Crew receives the completion notification; Captain does not.
	eventually(t, 4*time.Second, func() bool {
		msgs, merr := f.full.MessageList(ctx, protocol.MessageListParams{ThreadID: crew.ID})
		if merr != nil {
			return false
		}
		for _, it := range msgs.TurnItems {
			if it.Kind == protocol.TurnItemKindNotification && it.SubThreadID == res.Thread.ID {
				return true
			}
		}
		return false
	}, "crew thread did not receive subagent completion notification")

	capMsgs, err := f.full.MessageList(ctx, protocol.MessageListParams{ThreadID: capThread.ID})
	if err != nil {
		t.Fatalf("captain MessageList: %v", err)
	}
	for _, it := range capMsgs.TurnItems {
		if it.Kind == protocol.TurnItemKindNotification && it.SubThreadID == res.Thread.ID {
			t.Fatalf("captain was woken by crew's subagent %s", res.Thread.ID)
		}
	}
}

func TestReplyAction_PressPersistsStartedOnClientDisconnect(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newReplyActionFixture(t)
	src, err := f.full.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Source", ProjectID: f.project.ID})
	if err != nil {
		t.Fatalf("ThreadCreate: %v", err)
	}
	created, err := f.full.ReplyActionCreate(ctx, protocol.ReplyActionCreateParams{
		ThreadID: src.ID,
		Actions:  []protocol.ReplyActionInput{{Label: "Run check", Prompt: "Check it.", Target: protocol.ReplyActionTargetThread}},
	})
	if err != nil {
		t.Fatalf("ReplyActionCreate: %v", err)
	}
	actionID := created.Actions[0].ID

	// Drop the pressing client's WebSocket as soon as the new thread starts,
	// exercising the real disconnect path between thread creation and MarkReplyActionStarted.
	ephemeral := newConnectedClient(t, f.srv, f.srv.Tokens().Full, protocol.ScopeFull)
	f.srv.Engine().AddOnThreadRunEnd(func(tid, _ string, _ protocol.RunStatus, _ string) {
		if tid != src.ID {
			_ = ephemeral.Close()
		}
	})
	_, _ = ephemeral.ReplyActionPress(ctx, protocol.ReplyActionPressParams{ThreadID: src.ID, ActionID: actionID})

	eventually(t, 3*time.Second, func() bool {
		stored, gerr := f.srv.Store().GetReplyAction(ctx, actionID)
		return gerr == nil && stored.State == protocol.ReplyActionStateStarted && stored.StartedThreadID != ""
	}, "reply action did not persist started state after client disconnect")

	// A follow-up press after reconnect returns AlreadyStarted with no duplicate.
	again, err := f.full.ReplyActionPress(ctx, protocol.ReplyActionPressParams{ThreadID: src.ID, ActionID: actionID})
	if err != nil {
		t.Fatalf("reconnect ReplyActionPress: %v", err)
	}
	if !again.AlreadyStarted || again.Thread == nil {
		t.Fatalf("reconnect press = %+v, want AlreadyStarted with existing thread", again)
	}
}

func TestReplyAction_FolderReplacedByLinkIsRefused(t *testing.T) {
	ctx := t.Context()
	f := newReplyActionFixture(t, provider.MockTurnScript{WaitUntilStopped: true})
	src := f.startSource(t)
	dir := filepath.Join(f.project.RootPath, "sub")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	res, err := newAgentClient(t, f.srv, src.ID).ReplyActionCreate(ctx, protocol.ReplyActionCreateParams{ThreadID: src.ID, Actions: []protocol.ReplyActionInput{{Label: "Go", Prompt: "Go", Target: protocol.ReplyActionTargetThread, Cwd: dir}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), dir); err != nil {
		t.Fatal(err)
	}
	if _, err := f.full.ReplyActionPress(ctx, protocol.ReplyActionPressParams{ActionID: res.Actions[0].ID}); err == nil || !strings.Contains(err.Error(), "no longer the folder") {
		t.Fatalf("press: %v", err)
	}
}

// A button goes to the last reply, also one that a restart cut off before it had
// text, but not to the note that Nova adds where there was no reply.
func TestReplyActionSkipsOnlyTheNoteOfARestart(t *testing.T) {
	ctx := context.Background()
	f := newReplyActionFixture(t)
	th, err := f.srv.Store().CreateThread(ctx, protocol.ThreadCreateParams{Title: "Cut", ProjectID: f.project.ID, ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Minute)
	for i, m := range []protocol.Message{
		{ID: "whole", Status: "complete", Text: "Done."},
		{ID: "thinking", Status: "aborted", Reasoning: "Let me see"},
		{ID: protocol.CutOffNote + "run", Status: "aborted"},
	} {
		m.ThreadID, m.Role, m.CreatedAt = th.ID, protocol.RoleAssistant, at.Add(time.Duration(i)*time.Second)
		if _, err := f.srv.Store().CreateMessage(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	made, err := f.full.ReplyActionCreate(ctx, protocol.ReplyActionCreateParams{ThreadID: th.ID, Actions: []protocol.ReplyActionInput{{Label: "Next", Prompt: "Go on.", Target: protocol.ReplyActionTargetThread}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := made.Actions[0].MessageID; got != "thinking" {
		t.Errorf("the button is at %q", got)
	}

	// Nor by the run, where the note is all that it has.
	alone, err := f.srv.Store().CreateThread(ctx, protocol.ThreadCreateParams{Title: "Alone", ProjectID: f.project.ID, ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	run, err := f.srv.Store().CreateRun(ctx, protocol.Run{ThreadID: alone.ID, ProviderID: provider.MockDriverID, ModelID: "mock-fast", Status: protocol.RunStatusAborted, StartedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.srv.Store().CreateMessage(ctx, protocol.Message{ID: protocol.CutOffNote + run.ID, ThreadID: alone.ID, RunID: run.ID, Role: protocol.RoleAssistant, Status: "aborted", CreatedAt: at}); err != nil {
		t.Fatal(err)
	}
	if _, err = f.full.ReplyActionCreate(ctx, protocol.ReplyActionCreateParams{ThreadID: alone.ID, RunID: run.ID, Actions: []protocol.ReplyActionInput{{Label: "Next", Prompt: "Go on.", Target: protocol.ReplyActionTargetThread}}}); err != nil {
		t.Fatal(err)
	}
	list, err := f.full.MessageList(ctx, protocol.MessageListParams{ThreadID: alone.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Messages) != 1 || len(list.Messages[0].Actions) != 0 {
		t.Errorf("the note has the button: %+v", list.Messages)
	}
}
