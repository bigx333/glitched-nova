package server_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

const (
	plainAddress = "https://example.com/acme/app.git"
	loginAddress = "https://ann:fakelogin@example.com/acme/app.git"
	queryAddress = plainAddress + "?private_token=fakelogin"
)

// needLogin makes the project's remote one that only opens with the login.
func (f *launchFixture) needLogin(t *testing.T) {
	t.Helper()
	cfg := "[url \"" + f.remote + "\"]\n\tinsteadOf = " + loginAddress + "\n\tinsteadOf = " + queryAddress + "\n[url \"/nowhere/app.git\"]\n\tinsteadOf = " + plainAddress + "\n"
	if err := os.WriteFile(os.Getenv("GIT_CONFIG_GLOBAL"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
}

// wantNoLogin checks everything that cli gets to read about projects and launches.
func wantNoLogin(t *testing.T, who string, cli *client.Client, projectID string, more ...string) {
	t.Helper()
	calls := map[string]any{protocol.MethodProjectGet: protocol.IDParams{ID: projectID}}
	for _, m := range more {
		calls[m] = struct{}{}
	}
	for method, params := range calls {
		var raw json.RawMessage
		if err := cli.Call(t.Context(), method, params, &raw); err != nil {
			t.Errorf("%s: %s: %v", who, method, err)
		} else if strings.Contains(string(raw), "fakelogin") {
			t.Errorf("%s: %s gives the login away: %s", who, method, raw)
		} else if method == protocol.MethodProjectGet && !strings.Contains(string(raw), plainAddress) {
			t.Errorf("%s: the project has no address: %s", who, raw)
		}
	}
}

var listsOfTheApp = []string{protocol.MethodProjectList, protocol.MethodLaunchList}

// A sandbox can clone a repository that needs the login in the project's saved
// address, and nobody gets to read that login.
func TestOnlyACloneGetsTheLoginOfAnAddress(t *testing.T) {
	for name, make := range map[string]func(t *testing.T, f *launchFixture, cli *client.Client) *protocol.Project{
		"no folder": func(t *testing.T, _ *launchFixture, cli *client.Client) *protocol.Project {
			return must[*protocol.Project](t, "create")(cli.ProjectCreate(t.Context(), protocol.ProjectCreateParams{Name: "app", RepoURL: loginAddress}))
		},
		"no folder, token in the query": func(t *testing.T, _ *launchFixture, cli *client.Client) *protocol.Project {
			return must[*protocol.Project](t, "create")(cli.ProjectCreate(t.Context(), protocol.ProjectCreateParams{Name: "app", RepoURL: queryAddress}))
		},
		"folder": func(t *testing.T, f *launchFixture, cli *client.Client) *protocol.Project {
			if out, err := exec.Command("git", "-C", f.repo, "remote", "set-url", "origin", loginAddress).CombinedOutput(); err != nil {
				t.Fatalf("set-url: %v\n%s", err, out)
			}
			ident := must[*protocol.ProjectInspectDirResult](t, "inspect")(cli.ProjectInspectDir(t.Context(), protocol.ProjectInspectDirParams{Path: f.repo}))
			if ident.RemoteURL != plainAddress {
				t.Errorf("the folder's address is %q", ident.RemoteURL)
			}
			p := f.project(t, cli)
			if saved := must[string](t, "saved")(f.hub.Store().ProjectCloneAddress(t.Context(), p.ID)); saved != plainAddress {
				t.Errorf("saved %q, which the folder has too", saved)
			}
			return p
		},
		"saved by an older version": func(t *testing.T, f *launchFixture, cli *client.Client) *protocol.Project {
			p := f.project(t, cli)
			sqlOn(t, f.hub.Store(), "UPDATE projects SET repo_identity = ? WHERE id = ?", loginAddress, p.ID)
			sqlOn(t, f.hub.Store(), "UPDATE project_repos SET remote_url = ? WHERE project_id = ?", loginAddress, p.ID)
			return p
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLaunchFixture(t)
			close(f.adapter.gate)
			cli := f.client(t)
			proj := make(t, f, cli)
			for _, address := range []string{loginAddress, queryAddress} {
				var raw json.RawMessage
				if err := cli.Call(t.Context(), protocol.MethodProjectCreate, protocol.ProjectCreateParams{Name: "other", RepoURL: address}, &raw); err != nil || strings.Contains(string(raw), "fakelogin") {
					t.Errorf("project.create returns %s, %v", raw, err)
				}
			}
			f.needLogin(t)
			wantNoLogin(t, "before", cli, proj.ID, listsOfTheApp...)

			startLaunch(t, cli, captainLaunch(proj.ID))
			made := waitLaunch(t, cli, "gate", protocol.LaunchDone)
			wantNoLogin(t, "after", cli, proj.ID, listsOfTheApp...)
			agent := newAgentClient(t, f.hub, must[*protocol.Thread](t, "thread")(cli.ThreadCreate(t.Context(), protocol.ThreadCreateParams{Title: "Ann", WorktreeMode: "scratch", ProviderID: "mock"})).ID)
			wantNoLogin(t, "an agent", agent, proj.ID)
			if err := agent.Call(t.Context(), "project.cloneAddress", protocol.IDParams{ID: proj.ID}, nil); err == nil {
				t.Error("an agent may ask for the address with the login")
			}
			there := firstCopy(t, f, made.Thread.HostID)
			wantNoLogin(t, "the sandbox", newConnectedClient(t, f.peer, f.peer.Tokens().Full, protocol.ScopeFull), there.CopyID, protocol.MethodProjectList)
		})
	}
}

func firstCopy(t *testing.T, f *launchFixture, hostID string) store.ProjectCopy {
	t.Helper()
	copies, err := f.hub.Store().ProjectCopiesOn(t.Context(), hostID)
	if err != nil || len(copies) != 1 {
		t.Fatalf("the copies on %s are %+v, %v", hostID, copies, err)
	}
	return copies[0]
}

// A project that only a sandbox has: its login goes with the request for a
// clone, for crew of a Captain there and for a chat that the app starts.
func TestAnotherMachinesLoginGoesOnlyToTheClone(t *testing.T) {
	f := newVMCaptainFixture(t, 2)
	theirs := must[protocol.Project](t, "create")(f.vms[0].Store().CreateProject(t.Context(), protocol.ProjectCreateParams{Name: "theirs", RepoURL: loginAddress}))
	f.needLogin(t)

	p := crewParams("Painter")
	p.ProjectID, p.WorktreeMode = theirs.ID, "checkout"
	painter := f.start(t, p)
	if painter.HostID == "" || painter.HostID == f.kirk.HostID {
		t.Errorf("the painter is on %q", painter.HostID)
	}
	startLaunch(t, f.app, captainLaunch(theirs.ID))
	waitLaunch(t, f.app, "gate", protocol.LaunchDone)
	wantNoLogin(t, "the app", f.app, theirs.ID, listsOfTheApp...)
	wantNoLogin(t, "the Captain", f.agent, theirs.ID)
}

// A clone that fails says so without the login.
func TestAFailedCloneKeepsTheLoginToItself(t *testing.T) {
	f := newLaunchFixture(t)
	close(f.adapter.gate)
	cli := f.client(t)
	proj := must[*protocol.Project](t, "create")(cli.ProjectCreate(t.Context(), protocol.ProjectCreateParams{Name: "app", RepoURL: loginAddress}))
	if err := os.WriteFile(os.Getenv("GIT_CONFIG_GLOBAL"), []byte("[url \"/nowhere/fakelogin.git\"]\n\tinsteadOf = "+loginAddress+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	startLaunch(t, cli, captainLaunch(proj.ID))
	if l := waitLaunch(t, cli, "gate", protocol.LaunchFailed); l.Error == "" {
		t.Error("the launch failed without a reason")
	}
	wantNoLogin(t, "after the failure", cli, proj.ID, listsOfTheApp...)
}
