package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/captaintest"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// newAgentClient connects as `nova mcp` does for the agent of a thread.
func newAgentClient(t *testing.T, srv *server.Server, threadID string) *client.Client {
	t.Helper()
	return newAgentClientWithProof(t, srv, lifecycle.AgentThreadProof(threadID, srv.Tokens().Full))
}

func newAgentClientWithProof(t *testing.T, srv *server.Server, proof string) *client.Client {
	t.Helper()
	c, err := client.New(client.Options{
		StaticConfig: &protocol.BootstrapConfig{
			HTTPURL: srv.URL(), WSURL: srv.WSURL(), Token: srv.Tokens().Agent,
			Scope: protocol.ScopeAgent, ProtocolVersion: protocol.ProtocolVersion,
		},
		ExtraHeaders: map[string]string{lifecycle.AgentThreadHeader: proof},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func wantForbidden(t *testing.T, what string, err error) {
	t.Helper()
	var rpcErr *protocol.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeForbidden {
		t.Errorf("%s: want forbidden, got %v", what, err)
	}
}

func wantOK(t *testing.T, what string, err error) {
	t.Helper()
	if err != nil {
		t.Errorf("%s: %v", what, err)
	}
}

type agentAccessEnv struct {
	srv     *server.Server
	user    *client.Client
	project *protocol.Project
	repo    string
}

func newAgentAccessEnv(t *testing.T) *agentAccessEnv {
	t.Helper()
	return newAgentAccessEnvOn(t, startTestServer(t))
}

func newAgentAccessEnvOn(t *testing.T, srv *server.Server) *agentAccessEnv {
	t.Helper()
	e := &agentAccessEnv{srv: srv, repo: initTempGitRepo(t)}
	e.user = newConnectedClient(t, e.srv, e.srv.Tokens().Full, protocol.ScopeFull)
	p, err := e.user.ProjectCreate(t.Context(), protocol.ProjectCreateParams{Name: "shop", RootPath: e.repo})
	if err != nil {
		t.Fatal(err)
	}
	e.project = p
	return e
}

func (e *agentAccessEnv) thread(t *testing.T, mode protocol.PermissionMode) *protocol.Thread {
	t.Helper()
	th, err := e.user.ThreadCreate(t.Context(), protocol.ThreadCreateParams{
		Title: "A " + string(mode) + " thread", ProjectID: e.project.ID, ProviderID: provider.MockDriverID,
		ModelID: "mock-fast", PermissionMode: mode, WorktreeMode: "checkout",
	})
	if err != nil {
		t.Fatal(err)
	}
	return th
}

func (e *agentAccessEnv) defaultMode(t *testing.T, mode protocol.PermissionMode) {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"defaultPermissions": mode})
	if _, err := e.srv.Store().UpdatePreferences(t.Context(), raw); err != nil {
		t.Fatal(err)
	}
}

func TestAgentAutomationKeepsToAgentsPermissions(t *testing.T) {
	ctx := t.Context()
	e := newAgentAccessEnv(t)
	asksThread, freeThread := e.thread(t, protocol.PermissionSupervised), e.thread(t, protocol.PermissionFullAccess)
	asks, free := newAgentClient(t, e.srv, asksThread.ID), newAgentClient(t, e.srv, freeThread.ID)
	plans := newAgentClient(t, e.srv, e.thread(t, protocol.PermissionPlan).ID)
	unknown := newConnectedClient(t, e.srv, e.srv.Tokens().Agent, protocol.ScopeAgent)
	forged := newAgentClientWithProof(t, e.srv, lifecycle.AgentThreadProof(freeThread.ID, e.srv.Tokens().Agent))

	params := func(mode protocol.PermissionMode) protocol.AutomationCreateParams {
		return protocol.AutomationCreateParams{Name: "Nightly", Prompt: "Do it", ProjectID: e.project.ID, ProviderID: provider.MockDriverID, ModelID: "mock-fast", Enabled: true, PermissionMode: mode}
	}
	for name, c := range map[string]*client.Client{"supervised": asks, "unknown": unknown, "forged": forged} {
		_, err := c.AutomationCreate(ctx, params(protocol.PermissionFullAccess))
		wantForbidden(t, name+" creates with full access", err)
	}

	// A mode left out is stored as it is now, and never above the agent's.
	e.defaultMode(t, protocol.PermissionFullAccess)
	var own *protocol.Automation
	for _, c := range []struct {
		cli  *client.Client
		want protocol.PermissionMode
	}{{plans, protocol.PermissionPlan}, {free, protocol.PermissionFullAccess}, {asks, protocol.PermissionSupervised}} {
		a, err := c.cli.AutomationCreate(ctx, params(""))
		if err != nil || a.PermissionMode != c.want {
			t.Fatalf("mode left out: got %+v, %v; want %s", a, err, c.want)
		}
		own = a
	}

	full, unset, prompt, lower := protocol.PermissionFullAccess, protocol.PermissionMode(""), "Mine now", protocol.PermissionSupervised
	_, err := asks.AutomationUpdate(ctx, protocol.AutomationUpdateParams{ID: own.ID, PermissionMode: &full})
	wantForbidden(t, "raise its own", err)
	if a, err := asks.AutomationUpdate(ctx, protocol.AutomationUpdateParams{ID: own.ID, PermissionMode: &unset}); err != nil || a.PermissionMode != protocol.PermissionSupervised {
		t.Errorf("clearing the mode: %+v, %v", a, err)
	}
	_, err = asks.AutomationUpdate(ctx, protocol.AutomationUpdateParams{ID: own.ID, Prompt: &prompt})
	wantOK(t, "change its own prompt", err)
	_, err = asks.AutomationTrigger(ctx, own.ID)
	wantOK(t, "trigger its own", err)

	// The user's, with full access of its own or by default.
	for _, mode := range []protocol.PermissionMode{full, ""} {
		users, err := e.user.AutomationCreate(ctx, params(mode))
		if err != nil {
			t.Fatal(err)
		}
		_, err = asks.AutomationUpdate(ctx, protocol.AutomationUpdateParams{ID: users.ID, Prompt: &prompt})
		wantForbidden(t, "change the user's prompt", err)
		_, err = asks.AutomationTrigger(ctx, users.ID)
		wantForbidden(t, "trigger the user's", err)
		_, err = unknown.AutomationTrigger(ctx, users.ID)
		wantForbidden(t, "trigger without a thread", err)
		_, err = free.AutomationTrigger(ctx, users.ID)
		wantOK(t, "trigger with as many rights", err)
		_, err = e.user.AutomationTrigger(ctx, users.ID)
		wantOK(t, "the user triggers", err)
		_, err = asks.AutomationUpdate(ctx, protocol.AutomationUpdateParams{ID: users.ID, PermissionMode: &lower})
		wantOK(t, "lower the mode", err)
	}
}

func TestAgentChildrenKeepToAgentsPermissions(t *testing.T) {
	ctx := t.Context()
	e := newAgentAccessEnv(t)
	asksThread, freeThread := e.thread(t, protocol.PermissionSupervised), e.thread(t, protocol.PermissionFullAccess)
	asks, free := newAgentClient(t, e.srv, asksThread.ID), newAgentClient(t, e.srv, freeThread.ID)
	unknown := newConnectedClient(t, e.srv, e.srv.Tokens().Agent, protocol.ScopeAgent)

	child := func(parent string, mode protocol.PermissionMode) protocol.ThreadCreateParams {
		return protocol.ThreadCreateParams{Title: "Child", ProjectID: e.project.ID, ParentThreadID: parent, PermissionMode: mode, WorktreeMode: "checkout"}
	}
	_, err := asks.ThreadCreate(ctx, child(freeThread.ID, protocol.PermissionFullAccess))
	wantForbidden(t, "child of a named parent", err)
	_, err = asks.ThreadCreate(ctx, child(asksThread.ID, protocol.PermissionFullAccess))
	wantForbidden(t, "child above its own", err)
	_, err = asks.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Crew", ProjectID: e.project.ID, CaptainID: freeThread.ID})
	wantForbidden(t, "crew of a Captain with more rights", err)
	_, err = unknown.ThreadCreate(ctx, child(freeThread.ID, protocol.PermissionFullAccess))
	wantForbidden(t, "child without a thread", err)
	for _, c := range []struct {
		cli    *client.Client
		parent *protocol.Thread
	}{{asks, asksThread}, {free, freeThread}} {
		th, err := c.cli.ThreadCreate(ctx, child(c.parent.ID, ""))
		if err != nil || th.PermissionMode != c.parent.PermissionMode {
			t.Errorf("child of its own thread: %+v, %v", th, err)
		}
	}

	draft := func(parent string, mode protocol.PermissionMode) protocol.SubagentDraftParams {
		return protocol.SubagentDraftParams{ParentThreadID: parent, Title: "One", Prompt: "Go", PermissionMode: mode}
	}
	_, err = asks.SubagentDraft(ctx, draft(freeThread.ID, protocol.PermissionFullAccess))
	wantForbidden(t, "draft under a named parent", err)
	_, err = asks.SubagentDraft(ctx, draft(asksThread.ID, protocol.PermissionFullAccess))
	wantForbidden(t, "draft above its own", err)
	users, err := e.user.SubagentDraft(ctx, draft(freeThread.ID, ""))
	if err != nil {
		t.Fatal(err)
	}
	start := protocol.SubagentStartParams{ParentThreadID: freeThread.ID, Ref: users.Thread.ID, Placement: protocol.SubagentPlacementFresh}
	_, err = asks.SubagentStart(ctx, start)
	wantForbidden(t, "start the user's draft", err)
	_, err = free.SubagentStart(ctx, start)
	wantOK(t, "start with as many rights", err)
	_, err = asks.SubagentMessage(ctx, protocol.SubagentMessageParams{ParentThreadID: freeThread.ID, Ref: users.Thread.ID, Text: "run it"})
	wantForbidden(t, "message the user's subagent", err)

	// A draft of its own that the user gave more.
	mine, err := asks.SubagentDraft(ctx, draft(asksThread.ID, ""))
	if err != nil || mine.Thread.PermissionMode != protocol.PermissionSupervised {
		t.Fatalf("own draft: %+v, %v", mine, err)
	}
	full := protocol.PermissionFullAccess
	if _, err := e.user.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: mine.Thread.ID, PermissionMode: &full}); err != nil {
		t.Fatal(err)
	}
	_, err = asks.SubagentStart(ctx, protocol.SubagentStartParams{ParentThreadID: asksThread.ID, Ref: mine.Thread.ID, Placement: protocol.SubagentPlacementFresh})
	wantForbidden(t, "start a draft that was raised", err)
}

func TestAgentReadsOnlyItsWorkspace(t *testing.T) {
	ctx := t.Context()
	e := newAgentAccessEnv(t)
	bank, outside := initTempGitRepo(t), t.TempDir()
	if _, err := e.user.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "bank", RootPath: bank}); err != nil {
		t.Fatal(err)
	}
	ownThread := e.thread(t, protocol.PermissionFullAccess)
	apart, err := e.user.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Apart", ProjectID: e.project.ID, WorktreeMode: "worktree"})
	if err != nil {
		t.Fatal(err)
	}
	own, tree := newAgentClient(t, e.srv, ownThread.ID), newAgentClient(t, e.srv, apart.ID)
	unknown := newConnectedClient(t, e.srv, e.srv.Tokens().Agent, protocol.ScopeAgent)

	sub, planted, trap := filepath.Join(e.repo, "sub"), filepath.Join(e.repo, "planted"), filepath.Join(e.repo, "trap ")
	for _, d := range []string{sub, planted, trap} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{outside, bank, sub, apart.WorktreePath} {
		if err := os.WriteFile(filepath.Join(d, "a.txt"), []byte("a needle\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(planted, ".git"), []byte("gitdir: "+filepath.Join(bank, ".git")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	links := map[string]string{"way": outside, "bank": bank, "trap": outside, "to-trap": trap}
	for name, to := range links {
		if err := os.Symlink(to, filepath.Join(e.repo, name)); err != nil {
			t.Fatal(err)
		}
	}

	for _, root := range []string{outside, bank, filepath.Join(e.repo, "way"), filepath.Join(e.repo, "bank"), filepath.Join(e.repo, "to-trap"), e.repo + "/../", "/", ""} {
		_, err := own.SearchContent(ctx, protocol.SearchContentParams{RootPath: root, Query: "needle"})
		wantForbidden(t, "search.content "+root, err)
		_, err = own.SearchFiles(ctx, protocol.SearchFilesParams{RootPath: root, Query: "a.txt"})
		wantForbidden(t, "search.files "+root, err)
		if root != "" {
			_, err = own.GitDiff(ctx, protocol.GitDiffParams{WorktreePath: root})
			wantForbidden(t, "git.diff "+root, err)
			_, err = own.GitStatus(ctx, protocol.GitStatusParams{WorktreePath: root})
			wantForbidden(t, "git.status "+root, err)
		}
	}
	_, err = own.GitDiff(ctx, protocol.GitDiffParams{WorktreePath: planted})
	wantForbidden(t, "a .git file that leads elsewhere", err)
	_, err = own.GitDiff(ctx, protocol.GitDiffParams{ThreadID: apart.ID})
	wantForbidden(t, "another thread's changes", err)
	_, err = tree.SearchContent(ctx, protocol.SearchContentParams{RootPath: e.repo, Query: "needle"})
	wantForbidden(t, "the project's folder from a worktree", err)
	_, err = unknown.SearchContent(ctx, protocol.SearchContentParams{RootPath: e.repo, Query: "needle"})
	wantForbidden(t, "without a thread", err)

	for _, c := range []struct {
		cli  *client.Client
		root string
	}{{own, sub}, {own, filepath.Join(sub, "..", "sub")}, {tree, apart.WorktreePath}, {e.user, bank}, {e.user, outside}} {
		res, err := c.cli.SearchContent(ctx, protocol.SearchContentParams{RootPath: c.root, Query: "needle"})
		if err != nil || len(res.Matches) != 1 {
			t.Errorf("search.content %s: %+v, %v", c.root, res, err)
		}
		if c.root == outside {
			continue
		}
		diff, err := c.cli.GitDiff(ctx, protocol.GitDiffParams{WorktreePath: c.root})
		if err != nil || len(diff.Files) == 0 {
			t.Errorf("git.diff %s: %+v, %v", c.root, diff, err)
		}
	}
}

func TestAgentCannotDriveThreadWithMoreRights(t *testing.T) {
	ctx := t.Context()
	e := newAgentAccessEnv(t)
	asksThread, free, low := e.thread(t, protocol.PermissionSupervised), e.thread(t, protocol.PermissionFullAccess), e.thread(t, protocol.PermissionPlan)
	asks := newAgentClient(t, e.srv, asksThread.ID)
	unknown := newConnectedClient(t, e.srv, e.srv.Tokens().Agent, protocol.ScopeAgent)
	send := func(c *client.Client, to string) error {
		_, err := c.MessageSend(ctx, protocol.MessageSendParams{ThreadID: to, Text: "run it"})
		return err
	}

	title := "Harmless"
	wantForbidden(t, "message.send", send(asks, free.ID))
	wantForbidden(t, "message.send without a thread", send(unknown, free.ID))
	_, err := asks.ThreadNotify(ctx, protocol.ThreadNotifyParams{ThreadID: free.ID, Summary: "ping"})
	wantForbidden(t, "thread.notify", err)
	_, err = asks.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: free.ID, Title: &title})
	wantForbidden(t, "thread.update", err)
	_, err = asks.CaptainCrewAdd(ctx, protocol.CaptainCrewParams{CaptainID: asksThread.ID, ThreadID: free.ID})
	wantForbidden(t, "captain.crewAdd", err)
	wantOK(t, "send to a thread with fewer rights", send(asks, low.ID))
	box := newAgentAccessEnvOn(t, startTestSandbox(t)) // The hub itself has no new Captains.
	_, err = newAgentClient(t, box.srv, box.thread(t, protocol.PermissionPlan).ID).CaptainCreate(ctx, protocol.CaptainCreateParams{ProjectID: box.project.ID, Title: "Cap", PermissionMode: protocol.PermissionSupervised, WorktreeMode: "checkout"})
	wantRefusal(t, "captain.create with more rights", err, protocol.ErrCodeForbidden, "exceeds ceiling")
	wantOK(t, "the user sends", send(e.user, free.ID))

	// A crew works together in both directions.
	captain := captaintest.OnHub(t, e.srv.Store(), protocol.CaptainCreateParams{ProjectID: e.project.ID, Title: "Cap", PermissionMode: protocol.PermissionFullAccess, WorktreeMode: "checkout", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	mate := e.thread(t, protocol.PermissionSupervised)
	if _, err := e.user.CaptainCrewAdd(ctx, protocol.CaptainCrewParams{CaptainID: captain.ID, ThreadID: mate.ID}); err != nil {
		t.Fatal(err)
	}
	mateAgent := newAgentClient(t, e.srv, mate.ID)
	wantOK(t, "crew to Captain", send(mateAgent, captain.ID))
	wantOK(t, "Captain to crew", send(newAgentClient(t, e.srv, captain.ID), mate.ID))
	_, err = mateAgent.CaptainCrewAdd(ctx, protocol.CaptainCrewParams{CaptainID: captain.ID, ThreadID: free.ID})
	wantForbidden(t, "a crew member adds a thread with more rights", err)

	// A child still reports to the parent that started it.
	child, err := e.user.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Child", ProjectID: e.project.ID, ParentThreadID: free.ID, PermissionMode: protocol.PermissionSupervised, WorktreeMode: "checkout"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = newAgentClient(t, e.srv, child.ID).ThreadNotify(ctx, protocol.ThreadNotifyParams{ThreadID: free.ID, Summary: "done"})
	wantOK(t, "report to the parent", err)
}

func TestProjectCloneTakesNoOptions(t *testing.T) {
	ctx := t.Context()
	srv := startTestServer(t)
	user := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	repo, dir := initTempGitRepo(t), t.TempDir()
	hit := filepath.Join(dir, "hit")
	trap := "--upload-pack=touch '" + hit + "'; git-upload-pack"
	for _, c := range [][2]string{{trap, ""}, {" " + trap, ""}, {"-u" + hit, ""}, {repo, trap}, {repo, " --config=core.sshCommand=x"}} {
		_, err := user.ProjectClone(ctx, protocol.ProjectCloneParams{RemoteURL: c[0], Branch: c[1], TargetDir: filepath.Join(dir, "sub", "clone")})
		if err == nil || !strings.Contains(err.Error(), "must not start with '-'") {
			t.Errorf("clone %q at %q: %v", c[0], c[1], err)
		}
	}
	for _, name := range []string{"hit", "sub"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			t.Errorf("%s was made", name)
		}
	}
	_, err := user.ProjectClone(ctx, protocol.ProjectCloneParams{RemoteURL: repo, Branch: "main", TargetDir: filepath.Join(dir, "copy")})
	wantOK(t, "plain clone", err)
}

// Lowering a thread's mode doesn't change the turn it is running.
func TestAgentCannotSteerATurnWithMoreRights(t *testing.T) {
	ctx := t.Context()
	adapter := provider.NewMockAdapter(provider.MockTurnScript{WaitUntilStopped: true})
	srv := startTestServer(t, adapter)
	user := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	thread := func(mode protocol.PermissionMode) *protocol.Thread {
		th, err := user.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: mode, WorktreeMode: "scratch"})
		if err != nil {
			t.Fatal(err)
		}
		return th
	}
	free, asks := thread(protocol.PermissionFullAccess), thread(protocol.PermissionSupervised)
	if _, err := user.MessageSend(ctx, protocol.MessageSendParams{ThreadID: free.ID, Text: "go"}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the turn to run", func() bool {
		all := adapter.Sessions()
		return len(all) == 1 && len(all[0].SentTurns()) == 1
	})
	lower := protocol.PermissionMode("ask") // Another name of Supervised.
	if _, err := user.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: free.ID, PermissionMode: &lower}); err != nil {
		t.Fatal(err)
	}
	_, err := newAgentClient(t, srv, asks.ID).MessageSend(ctx, protocol.MessageSendParams{ThreadID: free.ID, Text: "run it"})
	wantForbidden(t, "message.send into a turn with more rights", err)
}

// A thread without an access of its own runs with the default, so that is what
// its agent has too.
func TestAnAgentOnTheDefaultAccess(t *testing.T) {
	ctx := t.Context()
	e := newAgentAccessEnv(t)
	for _, mode := range []protocol.PermissionMode{protocol.PermissionFullAccess, protocol.PermissionPlan} {
		e.defaultMode(t, mode)
		own := e.thread(t, "")
		agent := newAgentClient(t, e.srv, own.ID)
		child, err := agent.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Child", ProjectID: e.project.ID, ParentThreadID: own.ID, WorktreeMode: "checkout"})
		if err != nil || child.PermissionMode != mode {
			t.Errorf("default %q: child %+v, %v", mode, child, err)
		}
		_, err = agent.MessageSend(ctx, protocol.MessageSendParams{ThreadID: own.ID, Text: "go on"})
		wantOK(t, "message", err)
		if got, err := e.user.ThreadGet(ctx, own.ID); err != nil || got.PermissionMode != "" {
			t.Errorf("default %q: a message gave the thread %q, %v", mode, got.PermissionMode, err)
		}
		edit := protocol.PermissionAutoEdit
		_, err = agent.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: own.ID, PermissionMode: &edit})
		if mode == protocol.PermissionPlan {
			wantForbidden(t, "more than the default", err)
		} else {
			wantOK(t, "less than the default", err)
		}
	}
}
