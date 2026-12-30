package mobile

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// setupHub has the setup of a project, and notes what it was asked to do.
type setupHub struct {
	*mockMobileBackend
	setup *protocol.ProjectSetup
	runs  []protocol.ProjectSetupRunParams
	saved []protocol.ProjectSetupUpdateParams
	fail  map[string]error
}

func (h *setupHub) Call(ctx context.Context, method string, params, result any) error {
	if err := h.fail[method]; err != nil {
		return err
	}
	switch p := params.(type) {
	case protocol.ProjectSetupRunParams:
		h.runs = append(h.runs, p)
		return copyJSON(h.setup, result)
	case protocol.ProjectSetupUpdateParams:
		h.saved = append(h.saved, p)
		return copyJSON(protocol.ProjectSetup{ProjectID: p.ProjectID, InstallScript: p.InstallScript, RunScript: p.RunScript}, result)
	}
	if method == protocol.MethodProjectSetupGet {
		if h.setup == nil {
			return protocol.NewRPCError(protocol.ErrCodeNotFound, "not found", false)
		}
		return copyJSON(h.setup, result)
	}
	return h.mockMobileBackend.Call(ctx, method, params, result)
}

func setupPhone(t *testing.T) (*setupHub, *state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	be := &mockMobileBackend{inspectDirFunc: func(p protocol.ProjectInspectDirParams) (protocol.ProjectInspectDirResult, error) {
		return protocol.ProjectInspectDirResult{Path: p.Path, Exists: true, IsDir: true, IsGitRepo: true, SuggestedName: "app",
			SuggestedInstallScript: "npm ci", SuggestedRunScript: "npm run dev", SuggestedSetupNote: "Found package-lock.json"}, nil
	}}
	st := seededAppState(be, &mockMobileHubs{})
	hub := &setupHub{mockMobileBackend: be, fail: make(map[string]error)}
	st.Backend = hub
	sh := NewShell()
	sh.MachinesFetched, sh.HubsFetched = true, true
	return hub, st, sh, newPhoneTester(t, st, sh)
}

func toastTitles(st *state.AppState) []string {
	var out []string
	for _, toast := range st.Toasts {
		out = append(out, toast.Title)
	}
	return out
}

func TestSetupOfAThreadOnThePhone(t *testing.T) {
	hub, st, sh, tt := setupPhone(t)
	hub.setup = &protocol.ProjectSetup{ProjectID: "proj-1", InstallScript: "make deps", RunScript: "make run", LastStatus: "succeeded", LastLog: "all there",
		Hooks: []protocol.ProjectSetupHook{{Name: "Vet", Command: "go vet ./..."}}}
	th, _ := st.FindThread("th-1")
	th.WorktreePath, th.HostID = "/srv/work", ""
	sh.openPage(setupPage, "th-1")
	advanceFrames(tt, 300*time.Millisecond)
	for _, want := range []string{"make deps", "make run", "go vet ./...", "all there", "succeeded"} {
		if !tt.HasText(want) {
			t.Errorf("no %q in %q", want, tt.Texts())
		}
	}
	hub.setup.LastStatus, hub.setup.LastLog = "failed", "exit status 2"
	press(t, tt, "Run Setup again")
	if len(hub.runs) != 1 || hub.runs[0] != (protocol.ProjectSetupRunParams{ProjectID: "proj-1", WorktreePath: "/srv/work"}) {
		t.Fatalf("ran %+v", hub.runs)
	}
	if !tt.HasText("exit status 2") || !tt.HasText("failed") || !slices.Contains(toastTitles(st), "Setup failed") {
		t.Fatalf("after a failed run: %q, toasts %q", tt.Texts(), toastTitles(st))
	}

	// The phone slept, and the run ended without it.
	hub.fail[protocol.MethodProjectSetupRun] = errors.New("connection closed")
	press(t, tt, "Run Setup again")
	if !slices.Contains(toastTitles(st), "Lost touch with the setup run") {
		t.Fatalf("toasts %q", toastTitles(st))
	}
	ended := time.Now()
	hub.setup.LastStatus, hub.setup.LastLog, hub.setup.LastRunAt = "succeeded", "done meanwhile", &ended
	st.Projects[0].Setup = new(*hub.setup)
	st.Touch(state.DomainData)
	advanceFrames(tt, 300*time.Millisecond)
	if !tt.HasText("done meanwhile") || tt.HasText("connection closed") {
		t.Fatalf("the log isn't followed: %q", tt.Texts())
	}

	press(t, tt, "Edit scripts")
	if sh.Page != (PageRef{projectsPage, "proj-1"}) {
		t.Fatalf("on %+v", sh.Page)
	}
}

// The hub runs setup on the project's machine, where a sandbox's folder isn't.
func TestSetupOfAThreadOnAnotherMachine(t *testing.T) {
	hub, st, sh, tt := setupPhone(t)
	hub.setup = &protocol.ProjectSetup{ProjectID: "proj-1", InstallScript: "make deps"}
	th, _ := st.FindThread("th-1")
	th.HostID = "host-boat-1"
	for i := range st.Projects { // That it has a copy there changes nothing.
		st.Projects[i].Places = []protocol.ProjectPlace{{HostID: "host-boat-1", RootPath: "/there"}}
	}
	sh.openPage(setupPage, "th-1")
	advanceFrames(tt, 300*time.Millisecond)
	_ = tt.Click("Run Setup again")
	tt.Frame()
	if len(hub.runs) != 0 || !tt.HasText("This thread works on another machine than its project. Setup only runs on the project’s machine.") {
		t.Fatalf("ran %+v: %q", hub.runs, tt.Texts())
	}
}

func TestSetupWithoutScripts(t *testing.T) {
	_, st, sh, tt := setupPhone(t)
	th, _ := st.FindThread("th-1")
	th.HostID = ""
	sh.openPage(setupPage, "th-1")
	advanceFrames(tt, 300*time.Millisecond)
	if !tt.HasText("No setup scripts") || tt.HasText("Run Setup again") || tt.HasText("not_found: not found") {
		t.Fatalf("texts %q", tt.Texts())
	}
	press(t, tt, "Add scripts")
	if sh.Page != (PageRef{projectsPage, "proj-1"}) {
		t.Fatalf("on %+v", sh.Page)
	}
}

// A clone gets the scripts that the hub suggests, from either tab and with a
// hub that makes the project itself or doesn't.
func TestCloneOnThePhoneGetsSuggestedSetup(t *testing.T) {
	want := protocol.ProjectSetupUpdateParams{InstallScript: "npm ci", RunScript: "npm run dev"}
	for name, clone := range map[string]func(*state.AppState, *Shell){
		"GitHub": func(st *state.AppState, sh *Shell) {
			cloneGitHubRepo(st, sh, nil, "", protocol.GitHubRepo{FullName: "acme/app", Name: "app", CloneURL: "https://github.com/acme/app.git"})
		},
		"URL": func(st *state.AppState, sh *Shell) {
			sh.cloneURLSig.Set("https://github.com/acme/app.git")
			cloneRemoteRepo(st, sh, nil, "")
		},
	} {
		for _, old := range []bool{false, true} {
			hub, st, sh, _ := setupPhone(t)
			hub.cloneFunc = func(p protocol.ProjectCloneParams) (protocol.ProjectCloneResult, error) {
				if !p.SetUp {
					t.Errorf("%s: the hub isn't asked to set it up", name)
				}
				res := protocol.ProjectCloneResult{Path: "/srv/app"}
				if !old {
					res.Project = &protocol.Project{ID: "new", Name: "app", RootPath: "/srv/app"}
				}
				return res, nil
			}
			clone(st, sh)
			if len(hub.saved) != 1 || hub.saved[0].ProjectID == "" {
				t.Fatalf("%s, old hub %v: saved %+v", name, old, hub.saved)
			}
			got := hub.saved[0]
			got.ProjectID = ""
			if got.InstallScript != want.InstallScript || got.RunScript != want.RunScript || st.Projects[0].Setup == nil || !slices.Contains(toastTitles(st), "Project cloned · Setup configured") {
				t.Errorf("%s, old hub %v: saved %+v, project %+v, toasts %q", name, old, got, st.Projects[0], toastTitles(st))
			}

			hub, st, sh, _ = setupPhone(t)
			hub.fail[protocol.MethodProjectSetupUpdate] = errors.New("disk full")
			clone(st, sh)
			if len(st.Projects) != 2 || !slices.Contains(toastTitles(st), "Repository cloned") || sh.ProjectActionIsErr {
				t.Errorf("%s: scripts that weren't saved: %d projects, toasts %+v", name, len(st.Projects), st.Toasts)
			}
		}
	}
}

func TestAttachedFolderGetsSuggestedSetupIfWanted(t *testing.T) {
	for _, wanted := range []bool{true, false} {
		hub, st, sh, tt := setupPhone(t)
		sh.ActiveTab, sh.ComposingNew = TabChat, true
		sh.ProjectSheetOpen, sh.ProjectSheetMode = true, 2
		sh.Sync()
		tt.Resize(390, 2600)
		advanceFrames(tt, 600*time.Millisecond)
		sh.remotePathSig.Set("/srv/app")
		advanceFrames(tt, 600*time.Millisecond)
		if !tt.HasText("npm ci") || !tt.HasText("npm run dev") || !tt.HasText("Found package-lock.json") {
			t.Fatalf("not suggested: %q", tt.Texts())
		}
		if !wanted {
			press(t, tt, "Toggle Auto-configure worktree setup")
			inspectProjectDir(st, sh, "", "/srv/app") // The same folder leaves the choice.
			tt.Frame()
			if tt.HasText("npm ci") {
				t.Fatal("still shows the scripts")
			}
		}
		press(t, tt, "Attach project")
		if (len(hub.saved) == 1) != wanted || slices.Contains(toastTitles(st), "Project added · Setup configured") != wanted {
			t.Errorf("wanted %v: saved %+v, toasts %q", wanted, hub.saved, toastTitles(st))
		}
	}
}

// Attaching is possible before the hub has answered about the folder.
func TestFolderAttachedAtOnceGetsSuggestedSetup(t *testing.T) {
	hub, st, sh, _ := setupPhone(t)
	sh.remotePathSig.Set("/srv/app")
	attachRemotePath(st, sh, nil, "")
	if len(hub.saved) != 1 || hub.saved[0].InstallScript != "npm ci" {
		t.Fatalf("saved %+v", hub.saved)
	}

	// The switch that appears meanwhile can't promise otherwise.
	_, st, sh, tt := setupPhone(t)
	sh.ActiveTab, sh.ComposingNew = TabChat, true
	sh.ProjectSheetOpen, sh.ProjectSheetMode = true, 2
	sh.Sync()
	tt.Resize(390, 2600)
	advanceFrames(tt, 600*time.Millisecond)
	sh.startProjectAction(st, "acme/new")
	sh.remotePathSig.Set("/srv/app")
	advanceFrames(tt, 600*time.Millisecond)
	_ = tt.Click("Toggle Auto-configure worktree setup")
	if !tt.HasText("npm ci") || !perHub(sh, newSetupUI).apply.Peek() {
		t.Fatalf("switched off while attaching: %q", tt.Texts())
	}
}

// What is known of a folder is of one machine: the same path on another one is
// another folder.
func TestSuggestedSetupIsOfOneMachine(t *testing.T) {
	_, st, sh, _ := setupPhone(t)
	inspectProjectDir(st, sh, "vm-a", "/srv/app")
	if in, _ := sh.suggestedScripts("vm-a", "/srv/app/"); in != "npm ci" {
		t.Fatalf("on its machine: %q", in)
	}
	if in, run := sh.suggestedScripts("vm-b", "/srv/app"); in != "" || run != "" {
		t.Fatalf("on another machine: %q, %q", in, run)
	}
}

// A clone that ends after its sheet was dismissed is not for the next chat.
func TestCloneOfADismissedSheetChoosesNothing(t *testing.T) {
	_, st, sh, tt := setupPhone(t)
	sh.ActiveTab, sh.ComposingNew = TabChat, true
	sh.ProjectSheetOpen = true
	sh.Sync()
	advanceFrames(tt, 600*time.Millisecond)
	session := sh.startProjectAction(st, "acme/new")
	sh.projectSheetSig.Set(false)
	advanceFrames(tt, 600*time.Millisecond)
	was := sh.DraftProjectID
	if !sh.endProjectAction(st, session, nil) {
		t.Fatal("it failed")
	}
	upsertAndSelectProject(st, sh, nil, protocol.Project{ID: "new", Name: "New"}, session, true, state.ProjectSetupOutcome{})
	if sh.DraftProjectID != was || !slices.Contains(toastTitles(st), "Repository cloned") {
		t.Fatalf("project %q, toasts %q", sh.DraftProjectID, toastTitles(st))
	}
}

// A project that is there once the user has gone on to another tab or machine
// leaves alone what they do there, and a toast says that it was added.
func TestProjectAddedAfterTheUserWentOn(t *testing.T) {
	const typed = "https://github.com/acme/next.git"
	for name, leave := range map[string]func(sh *Shell){
		"tab":     func(sh *Shell) { sh.ProjectSheetMode = 0 },
		"machine": func(sh *Shell) { sh.DraftHostID = "gpu" },
	} {
		t.Run(name, func(t *testing.T) {
			hub, st, _, _ := setupPhone(t)
			st.Hosts = append(st.Hosts, protocol.Host{ID: "gpu", Name: "GPU box", Kind: protocol.HostKindMachine, Status: protocol.HostStatusOnline, Enabled: true})
			sh, tt := openProjectSheet(t, st, "")
			sh.ProjectSheetMode = 3
			was := sh.DraftProjectID
			hub.cloneFunc = func(protocol.ProjectCloneParams) (protocol.ProjectCloneResult, error) {
				leave(sh)
				sh.cloneURLSig.Set(typed)
				return protocol.ProjectCloneResult{Path: "/srv/app", Project: &protocol.Project{ID: "new", Name: "app", RootPath: "/srv/app"}}, nil
			}
			sh.cloneURLSig.Set("https://github.com/acme/app.git")
			cloneRemoteRepo(st, sh, nil, "")
			advanceFrames(tt, 600*time.Millisecond)
			if sh.cloneURLSig.Peek() != typed || !sh.projectSheetSig.Peek() || sh.DraftProjectID != was {
				t.Errorf("the address is %q, the sheet %v, the project %q", sh.cloneURLSig.Peek(), sh.projectSheetSig.Peek(), sh.DraftProjectID)
			}
			there := slices.ContainsFunc(st.Projects, func(pr protocol.Project) bool { return pr.ID == "new" })
			if sh.ProjectActionBusy || !there || !slices.Equal(toastTitles(st), []string{"Project cloned · Setup configured"}) {
				t.Errorf("busy %v, the project %v, toasts %q", sh.ProjectActionBusy, there, toastTitles(st))
			}
		})
	}
}

// While a project is added, the tab that it was asked for on takes no input, which
// would go away with the form. The other tabs and the machines can be chosen.
func TestProjectFormWaitsForItsAction(t *testing.T) {
	const address = "https://github.com/acme/app.git"
	_, st, _, _ := setupPhone(t)
	sh, tt := openProjectSheet(t, st, "")
	sh.ProjectSheetMode = 3
	sh.cloneURLSig.Set(address)
	sh.touch()
	advanceFrames(tt, 600*time.Millisecond)
	takes := func(name string, want bool) {
		t.Helper()
		if f, ok := tt.AccessByRole(ui.RoleTextField, name); !ok || f.Disabled == want {
			t.Errorf("%s: there %v, takes input %v, want %v", name, ok, !f.Disabled, want)
		}
	}
	field, _ := tt.AccessByRole(ui.RoleTextField, "Git repository URL")
	tapRect(tt, field.Bounds)
	tt.Type("y")
	if got := sh.cloneURLSig.Peek(); got == address {
		t.Fatal("the field doesn't take what is typed")
	}
	sh.cloneURLSig.Set(address)
	session := sh.startProjectAction(st, "acme/app")
	advanceFrames(tt, 600*time.Millisecond)
	takes("Git repository URL", false)
	takes("Clone destination folder", false)
	tt.Type("x")
	if got := sh.cloneURLSig.Peek(); got != address {
		t.Errorf("the address is %q", got)
	}
	tapByLabel(t, tt, "Browse")
	advanceFrames(tt, 600*time.Millisecond)
	takes("Remote path", true)
	tapByLabel(t, tt, "Clone URL")
	advanceFrames(tt, 600*time.Millisecond)
	takes("Git repository URL", false)
	sh.endProjectAction(st, session, errors.New("no such repository"))
	advanceFrames(tt, 600*time.Millisecond)
	takes("Git repository URL", true)
}

// A project that a chat adds gets its scripts, and the chat is asked for the
// folder to work in there.
func TestProjectAddedFromAChatIsSetUpAndAsksForTheFolder(t *testing.T) {
	for name, add := range map[string]func(*state.AppState, *Shell){
		"clone": func(st *state.AppState, sh *Shell) {
			sh.cloneURLSig.Set("https://github.com/acme/app.git")
			cloneRemoteRepo(st, sh, &st.Threads[0], "")
		},
		"folder": func(st *state.AppState, sh *Shell) {
			sh.remotePathSig.Set("/srv/app")
			attachRemotePath(st, sh, &st.Threads[0], "")
		},
	} {
		hub, st, _, _ := setupPhone(t)
		hub.cloneFunc = func(protocol.ProjectCloneParams) (protocol.ProjectCloneResult, error) {
			return protocol.ProjectCloneResult{Path: "/srv/app", Project: &protocol.Project{ID: "new", Name: "app", RootPath: "/srv/app"}}, nil
		}
		sh, tt := openProjectSheet(t, st, "th-1")
		add(st, sh)
		advanceFrames(tt, 600*time.Millisecond)
		if len(hub.saved) != 1 || hub.saved[0].InstallScript != "npm ci" || hub.saved[0].RunScript != "npm run dev" {
			t.Errorf("%s: saved %+v", name, hub.saved)
		}
		if len(hub.updated) != 0 {
			t.Errorf("%s: moved before the folder was chosen: %+v", name, hub.updated)
		}
		tapByLabel(t, tt, "New worktree")
		advanceFrames(tt, 600*time.Millisecond)
		if up := hub.updated; len(up) != 1 || up[0].ID != "th-1" || up[0].ProjectID == nil || *up[0].ProjectID != hub.saved[0].ProjectID || up[0].WorktreeMode == nil || *up[0].WorktreeMode != "worktree" {
			t.Errorf("%s: asked the hub for %+v", name, up)
		}
	}
}
