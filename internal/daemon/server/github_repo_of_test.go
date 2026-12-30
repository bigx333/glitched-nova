package server_test

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/githubissues"
	"glitched-nova/internal/daemon/githubissues/fakegithub"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// syncingHub is a hub with a GitHub that has only the private repository o/r.
func syncingHub(t *testing.T) (*server.Server, *client.Client, *fakegithub.Server) {
	t.Helper()
	gh := fakegithub.New(t)
	srv, err := server.New(server.Config{DataDir: t.TempDir(), ListenAddr: "127.0.0.1:0", GitHubIssues: githubissues.NewClient(gh, githubissues.WithAPI(gh.URL))})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	return srv, newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull), gh
}

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	args = append([]string{"-C", dir, "-c", "user.name=a", "-c", "user.email=a@example.com"}, args...)
	if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// fakeProgram puts a program before all others on PATH.
func fakeProgram(t *testing.T, name, script string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

const here = "https://github.com/o/r.git" // what the fake GitHub has

// A folder that Git can read decides. Else what Nova knows does, and if that is
// nothing plain, the user reads why and what to do.
func TestWhichRepositoryAProjectSyncsWith(t *testing.T) {
	srv, user, _ := syncingHub(t)
	repoWith := func(remotes ...string) string {
		dir := t.TempDir()
		gitRun(t, dir, "init", "-q")
		for i := 0; i < len(remotes); i += 2 {
			gitRun(t, dir, "remote", "add", remotes[i], remotes[i+1])
		}
		return dir
	}
	inside := func(dir string) string {
		sub := filepath.Join(dir, "a", "b")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		return sub
	}
	worktree := func() string {
		dir, at := repoWith("origin", here), filepath.Join(t.TempDir(), "wt")
		gitRun(t, dir, "commit", "-q", "--allow-empty", "-m", "one")
		gitRun(t, dir, "worktree", "add", "-q", at)
		return at
	}
	gone := func() string { return filepath.Join(t.TempDir(), "gone") }
	brokenWorktree := func() string {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: "+gone()+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	const other = "https://github.com/o/other.git"
	for name, c := range map[string]struct {
		dir, known, identity string
		says                 []string // none if it is o/r
	}{
		"origin":                                {dir: repoWith("origin", here)},
		"origin before what is known":           {dir: repoWith("origin", here), known: other},
		"origin elsewhere, whatever is known":   {dir: repoWith("origin", "https://example.com/o/r.git"), known: here, says: []string{"no repository on GitHub"}},
		"subfolder":                             {dir: inside(repoWith("origin", here))},
		"worktree":                              {dir: worktree()},
		"worktree of a repository that is gone": {dir: brokenWorktree(), known: here},
		"no repository":                         {dir: t.TempDir(), known: here},
		"no repository and nothing known":       {dir: t.TempDir(), says: []string{"isn't a working Git repository"}},
		"no remote":                             {dir: repoWith(), says: []string{"no repository on GitHub", "remote called origin"}},
		"no origin":                             {dir: repoWith("upstream", here), known: here, says: []string{"remote called origin"}},
		"SSH alias":                             {dir: repoWith("origin", "git@github.com-work:o/r.git"), says: []string{"an address with github.com in it"}},
		"folder gone, known by SSH":             {dir: gone(), known: "git@github.com:o/r.git"},
		"folder gone, known by an SSH alias":    {dir: gone(), known: "git@github.com-work:o/r.git", says: []string{"any more. Put it back or clone"}},
		"folder gone":                           {dir: gone(), known: here},
		"folder gone and nothing known":         {dir: gone(), says: []string{"/gone isn't on ", "any more. Put it back or clone the repository to that place"}},
		"no folder":                             {known: "o/r"},
		"folder gone, known elsewhere":          {dir: gone(), known: "git://example.com/o/r.git", says: []string{"any more"}},
		"folder gone, known by HTTP":            {dir: gone(), known: "http://github.com/o/r.git", says: []string{"any more"}},
		"folder gone, known on www":             {dir: gone(), known: "https://www.github.com/o/r.git", says: []string{"any more"}},
		"folder gone, known by ssh://":          {dir: gone(), known: "ssh://git@github.com/o/r.git"},
		"folder gone, only the identity":        {dir: gone(), known: "-", identity: here},
		"folder gone, only a name":              {dir: gone(), known: "-", says: []string{"any more"}},
		"folder gone, known as a local path":    {dir: gone(), known: "o/r", says: []string{"any more"}},
	} {
		proj, err := srv.Store().CreateProject(t.Context(), protocol.ProjectCreateParams{Name: name, RootPath: c.dir, RepoURL: map[bool]string{true: c.known}[c.dir == ""]})
		if err != nil {
			t.Fatal(err)
		}
		if c.dir != "" && c.known != "" { // As project.create stores it, with the name that the address ends in.
			if _, err := srv.Store().UpsertProjectRepo(t.Context(), protocol.ProjectRepo{ProjectID: proj.ID, Name: "r", RepoFullName: "o/r", RemoteURL: strings.TrimPrefix(c.known, "-"), LocalPath: c.dir}); err != nil {
				t.Fatal(err)
			}
		}
		if c.identity != "" {
			if err := srv.Store().TouchProject(t.Context(), proj.ID, c.identity); err != nil {
				t.Fatal(err)
			}
		}
		var offer protocol.GitHubSyncOffer
		err = user.Call(t.Context(), protocol.MethodProjectGitHubSyncOffer, protocol.GitHubSyncParams{ProjectID: proj.ID}, &offer)
		if len(c.says) == 0 && (err != nil || offer.Repo != "o/r") {
			t.Errorf("%s: %+v, %v", name, offer, err)
		}
		for _, want := range c.says {
			if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "by itself") {
				t.Errorf("%s: want %q, got %+v, %v", name, want, offer, err)
			}
		}
	}
}

// Whatever keeps git from reading the folder, a known address is enough.
func TestSyncWhenGitCannotReadTheFolder(t *testing.T) {
	for name, c := range map[string]struct{ git, says string }{
		"privacy":   {`echo "fatal: Unable to read current working directory: Operation not permitted" >&2; exit 128`, "isn't allowed to read the project's folder"},
		"license":   {`echo "You have not agreed to the Xcode license agreements. Please run 'sudo xcodebuild -license' from within a Terminal window" >&2; exit 69`, "sudo xcodebuild -license accept"},
		"tools":     {`echo "xcrun: error: invalid active developer path (/Library/Developer/CommandLineTools)" >&2; exit 1`, "xcode-select --install"},
		"ownership": {`echo "fatal: detected dubious ownership in repository at '/x/it's'" >&2; exit 128`, `git config --global --add safe.directory '/x/it'\''s'`},
		"other":     {`echo "fatal: bad config line 1 in file .git/config" >&2; exit 128`, "Git says: fatal: bad config line 1"},
		"missing":   {"", "can't find Git on"},
	} {
		t.Run(name, func(t *testing.T) {
			srv, user, _ := syncingHub(t)
			create := func(known string) string {
				proj, err := srv.Store().CreateProject(t.Context(), protocol.ProjectCreateParams{Name: name, RootPath: t.TempDir(), RepoURL: known})
				if err != nil {
					t.Fatal(err)
				}
				return proj.ID
			}
			known, unknown := create(here), create("")
			if c.git == "" {
				t.Setenv("PATH", t.TempDir())
			} else {
				fakeProgram(t, "git", c.git)
			}
			var offer protocol.GitHubSyncOffer
			if err := user.Call(t.Context(), protocol.MethodProjectGitHubSyncOffer, protocol.GitHubSyncParams{ProjectID: known}, &offer); err != nil || offer.Repo != "o/r" {
				t.Errorf("known: %+v, %v", offer, err)
			}
			err := user.Call(t.Context(), protocol.MethodProjectGitHubSyncOffer, protocol.GitHubSyncParams{ProjectID: unknown}, nil)
			if err == nil || !strings.Contains(err.Error(), c.says) || strings.Contains(err.Error(), "by itself") {
				t.Errorf("unknown: %v", err)
			}
		})
	}
}

// A folder that the hub's user may not open.
func TestSyncWithAFolderWithoutAccess(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may open all folders")
	}
	srv, user, _ := syncingHub(t)
	for _, known := range []string{"", here} {
		closed := t.TempDir()
		dir := filepath.Join(closed, "repo")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(closed, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(closed, 0o755) })
		proj, err := srv.Store().CreateProject(t.Context(), protocol.ProjectCreateParams{Name: "p", RootPath: dir, RepoURL: known})
		if err != nil {
			t.Fatal(err)
		}
		err = user.Call(t.Context(), protocol.MethodProjectGitHubSyncOffer, protocol.GitHubSyncParams{ProjectID: proj.ID}, nil)
		if known == "" && (err == nil || !strings.Contains(err.Error(), "isn't allowed to read the project's folder "+dir)) || known != "" && err != nil {
			t.Errorf("known %q: %v", known, err)
		}
	}
}

// The copy of a project on another machine names the hub's own.
func TestSyncRefusesACopyOnAnotherMachine(t *testing.T) {
	t.Parallel()
	srv, user, _ := syncingHub(t)
	peer := startTestServer(t)
	remote := newConnectedClient(t, peer, peer.Tokens().Full, protocol.ScopeFull)
	pair, err := remote.HostPairCreate(t.Context(), protocol.HostPairCreateParams{Label: "vm", TTLSeconds: 300})
	if err != nil {
		t.Fatal(err)
	}
	host, err := user.HostAdd(t.Context(), protocol.HostAddParams{Name: "crew-vm", Transport: protocol.HostTransportDirect, Address: peer.URL(), PairCode: pair.Code})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := user.HostConnect(t.Context(), host.ID); err != nil {
		t.Fatal(err)
	}
	there, err := remote.ProjectCreate(t.Context(), protocol.ProjectCreateParams{Name: "swarm", RootPath: t.TempDir(), RepoURL: here})
	if err != nil {
		t.Fatal(err)
	}
	// A row of the hub for the other machine, whose folder is there and not here.
	row, err := srv.Store().CreateProject(t.Context(), protocol.ProjectCreateParams{Name: "swarm", RootPath: t.TempDir(), RepoURL: here, HostID: host.ID})
	if err != nil {
		t.Fatal(err)
	}
	refused := func(want string) {
		t.Helper()
		for _, id := range []string{there.ID, row.ID} {
			for _, m := range []string{protocol.MethodProjectGitHubSyncOffer, protocol.MethodProjectGitHubSyncStart} {
				err := user.Call(t.Context(), m, protocol.GitHubSyncStartParams{ProjectID: id, RepoID: 77, Private: true, Account: "hub"}, nil)
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("%s: got %v, want %q", m, err, want)
				}
			}
		}
	}
	// A fork has the same first commit, but isn't the same repository.
	fork, err := srv.Store().CreateProject(t.Context(), protocol.ProjectCreateParams{Name: "fork", RootPath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []struct {
		srv     *server.Server
		id, url string
	}{{srv, fork.ID, "https://github.com/fork/r.git"}, {srv, row.ID, here}, {peer, there.ID, here}} {
		if err := p.srv.Store().TouchProject(t.Context(), p.id, "root:abc"); err != nil {
			t.Fatal(err)
		}
		if _, err := p.srv.Store().UpsertProjectRepo(t.Context(), protocol.ProjectRepo{ProjectID: p.id, Name: "r", LocalPath: "/r", RemoteURL: p.url}); err != nil {
			t.Fatal(err)
		}
	}
	// Neither is one whose folder has another origin by now.
	moved := t.TempDir()
	gitRun(t, moved, "init", "-q")
	gitRun(t, moved, "remote", "add", "origin", "https://github.com/fork/r.git")
	if _, err := srv.Store().CreateProject(t.Context(), protocol.ProjectCreateParams{Name: "moved", RootPath: moved, RepoURL: here}); err != nil {
		t.Fatal(err)
	}
	refused("This project is only on crew-vm. Only a project on ")
	refused("Add the repository there first.")
	// It may be the one whose folder can't be read.
	if _, err := srv.Store().CreateProject(t.Context(), protocol.ProjectCreateParams{Name: "gone", RootPath: filepath.Join(t.TempDir(), "gone")}); err != nil {
		t.Fatal(err)
	}
	refused("This project is on crew-vm. Only a project on ")
	dir := t.TempDir()
	if _, err := srv.Store().CreateProject(t.Context(), protocol.ProjectCreateParams{Name: "Swarm", RootPath: dir, RepoURL: "git@github.com:o/r.git"}); err != nil {
		t.Fatal(err)
	}
	refused("This is the copy on crew-vm. ")
	refused(", the one in " + dir + ".")
}

// Before the sync is on, nothing is tried again by itself.
func TestSyncOfferWhenGitHubIsAway(t *testing.T) {
	t.Parallel()
	_, user, gh := syncingHub(t)
	proj, err := user.ProjectCreate(t.Context(), protocol.ProjectCreateParams{Name: "p", RepoURL: here})
	if err != nil {
		t.Fatal(err)
	}
	gh.Do(func() {
		gh.Fail = func(*http.Request) (int, map[string]string, string) { return http.StatusBadGateway, nil, "" }
	})
	err = user.Call(t.Context(), protocol.MethodProjectGitHubSyncOffer, protocol.GitHubSyncParams{ProjectID: proj.ID}, nil)
	if err == nil || !strings.HasSuffix(err.Error(), "GitHub couldn't be reached. Try again later.") {
		t.Fatalf("got %v", err)
	}
}

// A worktree whose repository moved doesn't end a sync, whatever Nova knew.
func TestSyncGoesOnWhenAWorktreeBreaks(t *testing.T) {
	t.Parallel()
	srv, user, gh := syncingHub(t)
	dir := t.TempDir()
	gitRun(t, dir, "init", "-q")
	gitRun(t, dir, "remote", "add", "origin", here)
	proj, err := srv.Store().CreateProject(t.Context(), protocol.ProjectCreateParams{Name: "p", RootPath: dir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.Store().UpsertProjectRepo(t.Context(), protocol.ProjectRepo{ProjectID: proj.ID, Name: "r", LocalPath: dir, RemoteURL: "https://github.com/o/older.git"}); err != nil {
		t.Fatal(err)
	}
	var offer protocol.GitHubSyncOffer
	if err := user.Call(t.Context(), protocol.MethodProjectGitHubSyncOffer, protocol.GitHubSyncParams{ProjectID: proj.ID}, &offer); err != nil {
		t.Fatal(err)
	}
	if err := user.Call(t.Context(), protocol.MethodProjectGitHubSyncStart, protocol.GitHubSyncStartParams{ProjectID: proj.ID, RepoID: offer.RepoID, Private: offer.Private, Account: offer.Account}, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, ".git"), filepath.Join(dir, "moved")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: "+filepath.Join(dir, "none")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := user.IssueCreate(t.Context(), protocol.IssueCreateParams{ProjectID: proj.ID, Title: "one"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 30*time.Second, func() bool {
		n := 0
		gh.Do(func() { n = len(gh.Issues) })
		return n == 1
	}, "the sync didn't go on")
}
