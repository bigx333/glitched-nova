package server_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/githubissues"
	"glitched-nova/internal/daemon/githubissues/fakegithub"
	"glitched-nova/internal/daemon/orchestrator"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// cwdAdapter notes the folders that its sessions start in, and holds their start
// while hold is set.
type cwdAdapter struct {
	*provider.MockAdapter
	mu   sync.Mutex
	cwds []string
	hold chan struct{}
}

func (a *cwdAdapter) StartSession(ctx context.Context, req provider.SessionRequest, ctrl *provider.TurnControl) (provider.Session, error) {
	a.mu.Lock()
	a.cwds = append(a.cwds, req.Cwd)
	hold := a.hold
	a.mu.Unlock()
	if hold != nil {
		<-hold
	}
	return a.MockAdapter.StartSession(ctx, req, ctrl)
}

func (a *cwdAdapter) started() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.cwds)
}

// folderFixture is a project whose folder can be moved, on a hub.
type folderFixture struct {
	*testing.T
	srv     *server.Server
	user    *client.Client
	agent   *cwdAdapter
	base    string
	old     string
	project *protocol.Project
}

func newFolderFixture(t *testing.T) *folderFixture {
	t.Helper()
	f := &folderFixture{T: t, agent: &cwdAdapter{MockAdapter: provider.NewMockAdapter()}}
	f.srv = startTestServer(t, f.agent)
	f.user = newConnectedClient(t, f.srv, f.srv.Tokens().Full, protocol.ScopeFull)
	f.base = must[string](t, "real path")(filepath.EvalSymlinks(t.TempDir()))
	f.old = f.newRepo("old")
	f.project = must[*protocol.Project](t, "project")(f.user.ProjectCreate(t.Context(), protocol.ProjectCreateParams{Name: "shop", RootPath: f.old}))
	return f
}

func (f *folderFixture) at(rel string) string { return filepath.Join(f.base, rel) }

func (f *folderFixture) git(dir string, args ...string) string {
	f.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=A", "-c", "user.email=a@example.com"}, args...)...).CombinedOutput()
	if err != nil {
		f.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

// newRepo makes a repository whose first commit is its own.
func (f *folderFixture) newRepo(rel string) string {
	f.Helper()
	dir := f.at(rel)
	f.mkdir(rel)
	f.git(dir, "init", "-q", "-b", "main")
	f.git(dir, "commit", "-q", "--allow-empty", "-m", "first of "+rel)
	return dir
}

func (f *folderFixture) mkdir(rel string) string {
	f.Helper()
	if err := os.MkdirAll(f.at(rel), 0o755); err != nil {
		f.Fatal(err)
	}
	return f.at(rel)
}

func (f *folderFixture) move(from, to string) string {
	f.Helper()
	if err := os.Rename(f.at(from), f.at(to)); err != nil {
		f.Fatal(err)
	}
	return f.at(to)
}

func (f *folderFixture) set(to string) (*protocol.Project, error) {
	return f.user.ProjectSetFolder(f.Context(), protocol.ProjectSetFolderParams{ID: f.project.ID, RootPath: to})
}

func (f *folderFixture) thread(title, mode string) *protocol.Thread {
	f.Helper()
	return must[*protocol.Thread](f.T, title)(f.user.ThreadCreate(f.Context(), protocol.ThreadCreateParams{
		ProjectID: f.project.ID, Title: title, WorktreeMode: mode, ProviderID: "mock", ModelID: "mock-sonnet"}))
}

func (f *folderFixture) get(id string) *protocol.Thread {
	f.Helper()
	return must[*protocol.Thread](f.T, "thread")(f.user.ThreadGet(f.Context(), id))
}

func (f *folderFixture) send(id string) {
	f.Helper()
	if _, err := f.user.MessageSend(f.Context(), protocol.MessageSendParams{ThreadID: id, Text: "go"}); err != nil {
		f.Fatal(err)
	}
}

func (f *folderFixture) rest(id string) {
	f.Helper()
	eventually(f.T, 20*time.Second, func() bool { return f.get(id).Status == protocol.ThreadStatusIdle }, "the turn didn't end")
}

// refused wants err to say all of these, and the project to be as it was.
func (f *folderFixture) refused(err error, says ...string) {
	f.Helper()
	if err == nil {
		f.Fatal("it was allowed")
	}
	for _, s := range says {
		if !strings.Contains(err.Error(), s) {
			f.Errorf("%q doesn't say %q", err, s)
		}
	}
	if now := must[*protocol.Project](f.T, "project")(f.user.ProjectGet(f.Context(), f.project.ID)); now.RootPath != f.project.RootPath {
		f.Errorf("the folder is %s now", now.RootPath)
	}
}

func TestProjectFollowsItsMovedFolder(t *testing.T) {
	t.Parallel()
	f := newFolderFixture(t)
	checkout, worktree := f.thread("In the checkout", "checkout"), f.thread("In a worktree", "worktree")
	f.send(checkout.ID)
	f.rest(checkout.ID)
	f.git(f.old, "worktree", "add", "-q", "-b", "mine", f.at("mine"))

	to := f.move("old", "new")
	if out, err := exec.Command("git", "-C", worktree.WorktreePath, "status").CombinedOutput(); err == nil {
		t.Fatalf("the worktree still works, so this tests nothing: %s", out)
	}
	events := f.srv.Engine().Hub().Subscribe(orchestrator.EventFilter{})
	defer events.Close()
	before := f.get(checkout.ID)
	now, err := f.set(to)
	if err != nil || now.ID != f.project.ID || now.RootPath != to || now.Name != "shop" {
		t.Fatalf("%+v, %v", now, err)
	}
	told := map[string]bool{}
	for len(told) < 3 {
		select {
		case ev := <-events.Events():
			if h := ev.Hint; h != nil && (h.Scopes.ProjectID == f.project.ID || h.Table == protocol.TableThreads) {
				told[h.Table] = true
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("the apps were told of %v only", told)
		}
	}
	after := f.get(checkout.ID)
	if after.WorktreePath != to || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Errorf("the checkout's thread is in %s", after.WorktreePath)
	}
	if got := f.get(worktree.ID).WorktreePath; got != worktree.WorktreePath {
		t.Errorf("the worktree's thread went to %s", got)
	}
	f.git(worktree.WorktreePath, "status")
	if list := f.git(to, "worktree", "list", "--porcelain"); !strings.Contains(list, worktree.WorktreePath) {
		t.Errorf("the repository doesn't know the worktree:\n%s", list)
	}
	all := must[*protocol.WorktreeListResult](t, "worktrees")(f.user.WorktreeList(t.Context(), protocol.WorktreeListParams{ProjectID: f.project.ID}))
	if len(all.Worktrees) != 1 || all.Worktrees[0].RepoPath != to {
		t.Errorf("%+v", all.Worktrees)
	}

	// The user's own is theirs to repair, and the page can say so.
	if out, err := exec.Command("git", "-C", f.at("mine"), "status").CombinedOutput(); err == nil {
		t.Errorf("Nova changed a worktree that isn't its own: %s", out)
	}
	seen := must[*protocol.ProjectInspectDirResult](t, "inspect")(f.user.ProjectInspectDir(t.Context(), protocol.ProjectInspectDirParams{Path: to}))
	if seen.CutOffWorktrees != 1 {
		t.Errorf("%d worktrees need a repair", seen.CutOffWorktrees)
	}
	f.git(to, "worktree", "repair", f.at("mine"))
	if seen = must[*protocol.ProjectInspectDirResult](t, "inspect")(f.user.ProjectInspectDir(t.Context(), protocol.ProjectInspectDirParams{Path: to})); seen.CutOffWorktrees != 0 {
		t.Errorf("%d still do after it", seen.CutOffWorktrees)
	}

	for _, th := range []*protocol.Thread{checkout, worktree} {
		f.send(th.ID)
		f.rest(th.ID)
	}
	if got := f.agent.started(); !slices.Equal(got, []string{f.old, to, worktree.WorktreePath}) {
		t.Errorf("the agents worked in %v", got)
	}
	// Nova still knows the worktree as its own, and can make another.
	if _, err := f.user.WorktreeDelete(t.Context(), protocol.WorktreeDeleteParams{ID: all.Worktrees[0].ID, Force: true}); err != nil {
		t.Errorf("delete the worktree: %v", err)
	}
	f.git(f.thread("Another", "worktree").WorktreePath, "status")
}

// Until this could be changed, a link at the old place was the way out.
func TestProjectFolderBehindALink(t *testing.T) {
	t.Parallel()
	f := newFolderFixture(t)
	worktree, checkout := f.thread("In a worktree", "worktree"), f.thread("In the checkout", "checkout")
	to := f.move("old", "new")
	if err := os.Symlink(to, f.old); err != nil {
		t.Fatal(err)
	}
	if now, err := f.set(to); err != nil || now.RootPath != to {
		t.Fatalf("%+v, %v", now, err)
	}
	if err := os.Remove(f.old); err != nil {
		t.Fatal(err)
	}
	f.git(worktree.WorktreePath, "status")
	if got := f.get(checkout.ID).WorktreePath; got != to {
		t.Errorf("the checkout's thread is in %s", got)
	}
}

// The project is a link to the folder that moved, which leads nowhere since.
func TestProjectFolderWasALink(t *testing.T) {
	t.Parallel()
	f := newFolderFixture(t)
	// It leads to a folder above the project's, by a name that is relative.
	f.mkdir("src")
	inSrc := f.move("old", "src/repo")
	f.old = inSrc
	if err := os.Symlink("src", f.at("alias")); err != nil {
		t.Fatal(err)
	}
	link := f.at("alias/repo")
	sqlOn(t, f.srv.Store(), `UPDATE projects SET root_path = ? WHERE id = ?`, link, f.project.ID)
	worktree, checkout := f.thread("In a worktree", "worktree"), f.thread("In the checkout", "checkout")
	sqlOn(t, f.srv.Store(), `UPDATE threads SET worktree_path = ? WHERE id = ?`, f.old, checkout.ID)
	f.move("src", "moved")
	to := f.at("moved/repo")
	if _, err := f.set(to); err != nil {
		t.Fatal(err)
	}
	f.git(worktree.WorktreePath, "status")
	if got := f.get(checkout.ID).WorktreePath; got != to {
		t.Errorf("the checkout's thread is in %s", got)
	}
}

// Threads count by where they work, not by their project.
func TestProjectFolderAndThreadsOfOtherProjects(t *testing.T) {
	t.Parallel()
	f := newFolderFixture(t)
	other := must[*protocol.Project](t, "other")(f.user.ProjectCreate(t.Context(), protocol.ProjectCreateParams{Name: "other", RootPath: f.newRepo("other")}))
	in := func(project, title, path string) *protocol.Thread {
		return must[*protocol.Thread](t, title)(f.user.ThreadCreate(t.Context(), protocol.ThreadCreateParams{
			ProjectID: project, Title: title, WorktreeMode: "existing_worktree", WorktreePath: path, ProviderID: "mock", ModelID: "mock-sonnet"}))
	}
	alias := f.at("alias")
	if err := os.Symlink(f.thread("In a worktree", "worktree").WorktreePath, alias); err != nil {
		t.Fatal(err)
	}
	guest := in(other.ID, "Guest", alias)
	sitting := in(other.ID, "Sitting", f.old)
	away := in(f.project.ID, "Away", other.RootPath)
	shortcut := f.at("shortcut")
	if err := os.Symlink(f.mkdir("old/src"), shortcut); err != nil {
		t.Fatal(err)
	}
	linked := in(f.project.ID, "By a shortcut", shortcut)
	f.agent.hold = make(chan struct{})
	f.send(away.ID)
	f.send(guest.ID)
	to := f.move("old", "new")
	_, err := f.set(to)
	f.refused(err, `"Guest"`)
	if strings.Contains(err.Error(), "Away") {
		t.Errorf("it names one that works elsewhere: %v", err)
	}
	close(f.agent.hold)
	f.rest(guest.ID)
	if _, err := f.set(to); err != nil {
		t.Fatal(err)
	}
	if got := f.get(sitting.ID).WorktreePath; got != to {
		t.Errorf("the other project's thread is in %s", got)
	}
	if got := f.get(linked.ID).WorktreePath; got != filepath.Join(to, "src") {
		t.Errorf("the thread behind a shortcut is in %s", got)
	}
	if got := f.get(away.ID).WorktreePath; got != other.RootPath {
		t.Errorf("the thread elsewhere went to %s", got)
	}
}

func TestProjectFolderChangeCutOff(t *testing.T) {
	t.Parallel()
	f := newFolderFixture(t)
	worktree := f.thread("In a worktree", "worktree")
	to := f.move("old", "new")
	// The database fails once the worktrees are linked.
	sqlOn(t, f.srv.Store(), `CREATE TRIGGER no_change BEFORE UPDATE OF root_path ON projects BEGIN SELECT RAISE(ABORT, 'cut off'); END`)
	_, err := f.set(to)
	f.refused(err)
	f.git(worktree.WorktreePath, "status")
	sqlOn(t, f.srv.Store(), `DROP TRIGGER no_change`)
	if now, err := f.set(to); err != nil || now.RootPath != to {
		t.Fatalf("a second try: %+v, %v", now, err)
	}
	f.git(worktree.WorktreePath, "status")
}

func TestProjectFolderRefusals(t *testing.T) {
	t.Parallel()
	f := newFolderFixture(t)
	other := f.newRepo("other")
	_, err := f.set(f.at("nowhere"))
	f.refused(err, "nowhere", "There is no folder")
	file := f.at("file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = f.set(file)
	f.refused(err, "isn't a folder")
	_, err = f.set("other")
	f.refused(err, "full path")
	_, err = f.set(other)
	f.refused(err, "another repository", "shop")
	_, err = f.set(f.mkdir("plain"))
	f.refused(err, "isn't a Git repository")

	// Another project has it, also by another name.
	clone := f.at("clone")
	f.git(f.base, "clone", "-q", f.old, clone)
	second := must[*protocol.Project](t, "second")(f.user.ProjectCreate(t.Context(), protocol.ProjectCreateParams{Name: "second", RootPath: clone}))
	if err := os.Symlink(clone, f.at("link")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"clone", "link"} {
		_, err = f.set(f.at(name))
		f.refused(err, "second already uses")
	}
	issue := must[*protocol.Issue](t, "issue")(f.user.IssueCreate(t.Context(), protocol.IssueCreateParams{ProjectID: second.ID, Title: "one"}))
	if _, err := f.user.ProjectDelete(t.Context(), second.ID); err != nil {
		t.Fatal(err)
	}
	_, err = f.set(clone)
	f.refused(err, "second", "removed", "(0 and 1)")
	sqlOn(t, f.srv.Store(), `DELETE FROM issues WHERE id = ?`, issue.ID)
	if now, err := f.set(clone); err != nil || now.RootPath != clone {
		t.Fatalf("a removed project that is empty keeps it: %v", err)
	}

	agent := newConnectedClient(t, f.srv, f.srv.Tokens().Agent, protocol.ScopeAgent)
	if _, err := agent.ProjectSetFolder(t.Context(), protocol.ProjectSetFolderParams{ID: f.project.ID, RootPath: f.old}); err == nil {
		t.Error("an agent can change it")
	}
}

// A copy of the repository may be chosen, and the worktrees stay with theirs.
func TestProjectFolderLeavesTheWorktreesOfAnOldOne(t *testing.T) {
	t.Parallel()
	f := newFolderFixture(t)
	worktree := f.thread("In a worktree", "worktree")
	to := f.at("copy")
	if out, err := exec.Command("cp", "-a", f.old, to).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if _, err := f.set(to); err != nil {
		t.Fatal(err)
	}
	if got := f.git(worktree.WorktreePath, "rev-parse", "--path-format=absolute", "--git-common-dir"); got != filepath.Join(f.old, ".git") {
		t.Errorf("the worktree belongs to %s", got)
	}
}

func TestProjectFolderWaitsForNoTurn(t *testing.T) {
	t.Parallel()
	f := newFolderFixture(t)
	busy, idle := f.thread("Paint the shed", "worktree"), f.thread("Rest", "checkout")
	hold := make(chan struct{})
	f.agent.hold = hold
	f.send(busy.ID)
	to := f.move("old", "new")
	_, err := f.set(to)
	f.refused(err, `"Paint the shed"`)
	if strings.Contains(err.Error(), "Rest") {
		t.Errorf("it names a thread that rests: %v", err)
	}
	close(hold)
	f.rest(busy.ID)

	// A turn that begins meanwhile waits, and works in the new folder.
	f.agent.mu.Lock()
	f.agent.cwds, f.agent.hold = nil, nil
	f.agent.mu.Unlock()
	engine := f.srv.Engine()
	err = engine.ChangeFolders(func() error {
		f.send(idle.ID)
		time.Sleep(200 * time.Millisecond)
		if got := f.agent.started(); len(got) != 0 {
			t.Errorf("an agent started in %v during the change", got)
		}
		sqlOn(t, f.srv.Store(), `UPDATE threads SET worktree_path = ? WHERE id = ?`, to, idle.ID)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	f.rest(idle.ID)
	if got := f.agent.started(); !slices.Equal(got, []string{to}) {
		t.Errorf("the agent worked in %v", got)
	}

	done := engine.UseFolders()
	if err := engine.ChangeFolders(func() error { return nil }); !errors.Is(err, orchestrator.ErrFolderInUse) {
		t.Errorf("got %v while a worktree is made", err)
	}
	_, err = f.set(to)
	f.refused(err, "just making")
	done()
	if _, err := f.set(to); err != nil {
		t.Fatal(err)
	}
}

func TestProjectFolderWithGitHubSync(t *testing.T) {
	t.Parallel()
	gh := fakegithub.New(t)
	srv, err := server.New(server.Config{DataDir: t.TempDir(), ListenAddr: "127.0.0.1:0", GitHubIssues: githubissues.NewClient(gh, githubissues.WithAPI(gh.URL))})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	f := &folderFixture{T: t, srv: srv, user: newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull), base: t.TempDir()}
	f.old = f.newRepo("old")
	f.git(f.old, "remote", "add", "origin", "git@github.com:o/r.git")
	f.project = must[*protocol.Project](t, "project")(f.user.ProjectCreate(t.Context(), protocol.ProjectCreateParams{Name: "shop", RootPath: f.old}))
	var offer protocol.GitHubSyncOffer
	if err := f.user.Call(t.Context(), protocol.MethodProjectGitHubSyncOffer, protocol.GitHubSyncParams{ProjectID: f.project.ID}, &offer); err != nil {
		t.Fatal(err)
	}
	start := protocol.GitHubSyncStartParams{ProjectID: f.project.ID, RepoID: offer.RepoID, Private: true, Account: offer.Account}
	if err := f.user.Call(t.Context(), protocol.MethodProjectGitHubSyncStart, start, nil); err != nil {
		t.Fatal(err)
	}
	to := f.move("old", "new")
	f.git(to, "remote", "remove", "origin")
	_, err = f.set(to)
	f.refused(err, "o/r", "no remote called origin")
	// The same first commit, but a fork.
	f.git(to, "remote", "add", "origin", "git@github.com:else/fork.git")
	_, err = f.set(to)
	f.refused(err, "else/fork")

	// Another repository can have the name by now.
	f.git(to, "remote", "set-url", "origin", "git@github.com:o/r.git")
	gh.Do(func() { gh.RepoID++ })
	_, err = f.set(to)
	f.refused(err, "o/r")

	gh.Do(func() { gh.RepoID--; gh.OldNames, gh.Name = []string{"o/r"}, "o/renamed" })
	f.git(to, "remote", "set-url", "origin", "git@github.com:o/renamed.git")
	now, err := f.set(to)
	if err != nil || now.RootPath != to || now.GitHubIssues == nil || !now.GitHubIssues.Enabled {
		t.Fatalf("a renamed repository: %+v, %v", now, err)
	}
}

func TestProjectFolderOnAnotherMachine(t *testing.T) {
	t.Parallel()
	f := newFolderFixture(t) // the other machine
	hub := startTestServer(t)
	app := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	code := must[*protocol.HostPairCode](t, "code")(f.user.HostPairCreate(t.Context(), protocol.HostPairCreateParams{Label: "hub", TTLSeconds: 300}))
	host, err := app.HostAdd(t.Context(), protocol.HostAddParams{Name: "Other", Transport: protocol.HostTransportDirect, Address: f.srv.URL(), PairCode: code.Code})
	if err != nil {
		t.Fatal(err)
	}
	to := f.move("old", "new")
	set := protocol.ProjectSetFolderParams{ID: f.project.ID, RootPath: to}
	all, err := app.ProjectList(t.Context(), protocol.ProjectListParams{HostID: host.ID})
	if err != nil || len(all.Projects) != 1 || all.Projects[0].ID != f.project.ID {
		t.Fatalf("%+v, %v", all, err)
	}
	now, err := app.ProjectSetFolder(t.Context(), set)
	if err != nil || now.RootPath != to || now.HostID != host.ID {
		t.Fatalf("%+v, %v", now, err)
	}
	if there := must[*protocol.Project](t, "project")(f.user.ProjectGet(t.Context(), f.project.ID)); there.RootPath != to {
		t.Errorf("there it is %s", there.RootPath)
	}
}

func TestFolderOfALinkedCopyStays(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	c := f.copyOf(t, f.kirk.HostID)
	_, err := f.app.ProjectSetFolder(t.Context(), protocol.ProjectSetFolderParams{ID: c.CopyID, RootPath: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "Nova made this copy") {
		t.Fatalf("got %v", err)
	}
}
