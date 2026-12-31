package shell_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

type addProjectMockBackend struct {
	state.BaseBackend

	mu sync.Mutex

	searchGitHubCalls []protocol.ProjectSearchGitHubParams
	searchGitHubFn    func(p protocol.ProjectSearchGitHubParams) (protocol.ProjectSearchGitHubResult, error)

	browseDirsCalls []protocol.ProjectBrowseDirsParams
	browseDirsFn    func(p protocol.ProjectBrowseDirsParams) (protocol.ProjectBrowseDirsResult, error)

	inspectDirCalls []protocol.ProjectInspectDirParams
	setFolderCalls  []protocol.ProjectSetFolderParams
	setFolderErr    error
	inspectDirFn    func(p protocol.ProjectInspectDirParams) (protocol.ProjectInspectDirResult, error)

	findCheckoutCalls []protocol.ProjectFindCheckoutsParams
	findCheckoutFn    func(p protocol.ProjectFindCheckoutsParams) (protocol.ProjectFindCheckoutsResult, error)

	cloneCalls []protocol.ProjectCloneParams
	cloneFn    func(p protocol.ProjectCloneParams) (protocol.ProjectCloneResult, error)

	createCalls []protocol.ProjectCreateParams
	createFn    func(p protocol.ProjectCreateParams) (protocol.Project, error)

	setupUpdateCalls []protocol.ProjectSetupUpdateParams
	setupUpdateFn    func(p protocol.ProjectSetupUpdateParams) (protocol.ProjectSetup, error)
}

func assignRPCResult(dst any, src any) error {
	if dst == nil {
		return nil
	}
	raw, err := json.Marshal(src)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, dst)
}

func decodeRPCParam[T any](params any) (T, error) {
	var zero T
	if typed, ok := params.(T); ok {
		return typed, nil
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return zero, err
	}
	err = json.Unmarshal(raw, &zero)
	return zero, err
}

func (m *addProjectMockBackend) Call(_ context.Context, method string, params any, result any) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	switch method {
	case protocol.MethodProjectSetFolder:
		p, err := decodeRPCParam[protocol.ProjectSetFolderParams](params)
		if err != nil {
			return err
		}
		m.setFolderCalls = append(m.setFolderCalls, p)
		if m.setFolderErr != nil {
			return m.setFolderErr
		}
		return assignRPCResult(result, protocol.Project{ID: p.ID, HostID: "vps-1", Name: "shop", RootPath: p.RootPath})

	case protocol.MethodProjectSearchGitHub:
		p, err := decodeRPCParam[protocol.ProjectSearchGitHubParams](params)
		if err != nil {
			return err
		}
		m.searchGitHubCalls = append(m.searchGitHubCalls, p)
		if m.searchGitHubFn != nil {
			res, err := m.searchGitHubFn(p)
			if err != nil {
				return err
			}
			return assignRPCResult(result, res)
		}
		return assignRPCResult(result, protocol.ProjectSearchGitHubResult{
			GHAvailable:     true,
			GHAuthenticated: true,
			Account:         "octocat",
		})

	case protocol.MethodProjectBrowseDirs:
		p, err := decodeRPCParam[protocol.ProjectBrowseDirsParams](params)
		if err != nil {
			return err
		}
		m.browseDirsCalls = append(m.browseDirsCalls, p)
		if m.browseDirsFn != nil {
			res, err := m.browseDirsFn(p)
			if err != nil {
				return err
			}
			return assignRPCResult(result, res)
		}
		return assignRPCResult(result, protocol.ProjectBrowseDirsResult{})

	case protocol.MethodProjectInspectDir:
		p, err := decodeRPCParam[protocol.ProjectInspectDirParams](params)
		if err != nil {
			return err
		}
		m.inspectDirCalls = append(m.inspectDirCalls, p)
		if m.inspectDirFn != nil {
			res, err := m.inspectDirFn(p)
			if err != nil {
				return err
			}
			return assignRPCResult(result, res)
		}
		return assignRPCResult(result, protocol.ProjectInspectDirResult{
			Path:          p.Path,
			Exists:        true,
			IsDir:         true,
			SuggestedName: filepath.Base(p.Path),
		})

	case protocol.MethodProjectFindCheckout:
		p, err := decodeRPCParam[protocol.ProjectFindCheckoutsParams](params)
		if err != nil {
			return err
		}
		m.findCheckoutCalls = append(m.findCheckoutCalls, p)
		if m.findCheckoutFn != nil {
			res, err := m.findCheckoutFn(p)
			if err != nil {
				return err
			}
			return assignRPCResult(result, res)
		}
		return assignRPCResult(result, protocol.ProjectFindCheckoutsResult{})

	case protocol.MethodProjectClone:
		p, err := decodeRPCParam[protocol.ProjectCloneParams](params)
		if err != nil {
			return err
		}
		m.cloneCalls = append(m.cloneCalls, p)
		if m.cloneFn != nil {
			res, err := m.cloneFn(p)
			if err != nil {
				return err
			}
			return assignRPCResult(result, res)
		}
		base := p.BaseDir
		if base == "" {
			base = "/Users/dev/Clones"
		}
		repo := strings.TrimSuffix(filepath.Base(strings.TrimRight(p.RemoteURL, "/")), ".git")
		if repo == "" || repo == "." {
			repo = "repo"
		}
		cloned := filepath.Join(base, repo)
		br := p.Branch
		if br == "" {
			br = "main"
		}
		return assignRPCResult(result, protocol.ProjectCloneResult{
			Path: cloned,
			Checkout: protocol.CheckoutInfo{
				Path:          cloned,
				Branch:        br,
				DefaultBranch: br,
				RemoteURL:     p.RemoteURL,
			},
		})

	case protocol.MethodProjectSetupUpdate:
		p, err := decodeRPCParam[protocol.ProjectSetupUpdateParams](params)
		if err != nil {
			return err
		}
		m.setupUpdateCalls = append(m.setupUpdateCalls, p)
		if m.setupUpdateFn != nil {
			res, err := m.setupUpdateFn(p)
			if err != nil {
				return err
			}
			return assignRPCResult(result, res)
		}
		return assignRPCResult(result, protocol.ProjectSetup{
			ProjectID:     p.ProjectID,
			Version:       1,
			InstallScript: p.InstallScript,
			RunScript:     p.RunScript,
		})
	}
	return state.ErrBackendUnavailable
}

func (m *addProjectMockBackend) CreateProject(_ context.Context, p protocol.ProjectCreateParams) (protocol.Project, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.createCalls = append(m.createCalls, p)
	if m.createFn != nil {
		return m.createFn(p)
	}
	defBr := p.DefaultBranch
	if defBr == "" {
		defBr = "main"
	}
	return protocol.Project{
		ID:            "proj-" + p.Name,
		HostID:        p.HostID,
		Name:          p.Name,
		RootPath:      p.RootPath,
		RepoIdentity:  p.RepoURL,
		DefaultBranch: defBr,
		CreatedAt:     time.Now(),
		UpdatedAt:     time.Now(),
	}, nil
}

func newAddProjectTestState(mb *addProjectMockBackend) *state.AppState {
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Preferences.CloneFolder = "/Users/dev/Projects"
	st.Hosts = []protocol.Host{
		{ID: "local", Name: "Local Mac", Kind: protocol.HostKindLocal, IsLocal: true, Status: protocol.HostStatusOnline, Enabled: true},
		{ID: "vps-1", Name: "prod-vps", Kind: protocol.HostKindMachine, Status: protocol.HostStatusOnline, Enabled: true},
	}
	st.SandboxProviders = []protocol.SandboxProviderInfo{
		{
			ID:          protocol.SandboxProviderBoat,
			Name:        "boat.dev",
			Credentials: protocol.SandboxCredentialStatus{Configured: true},
		},
	}
	return st
}

func TestAddProjectModalHostTabsAndDefaults(t *testing.T) {
	mb := &addProjectMockBackend{}
	st := newAddProjectTestState(mb)

	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 840)
	t.Cleanup(tt.Close)

	// 1. Local Mac: defaults to Folder tab and shows all 3 tabs.
	st.OpenAddProjectModal("", "", nil)
	tt.Frame()
	if !tt.HasText("Add Project") || !tt.HasText("Local Mac") {
		t.Fatalf("expected Add Project header + Local Mac pill; texts=%q", tt.Texts())
	}
	if !tt.HasText("GitHub") || !tt.HasText("Folder") || !tt.HasText("Git URL") {
		t.Fatalf("expected GitHub, Folder, Git URL tabs on Local Mac; texts=%q", tt.Texts())
	}
	if !tt.HasText("Choose Folder…") {
		t.Fatalf("expected Local Mac to default to Folder tab with Choose Folder…; texts=%q", tt.Texts())
	}
	if err := tt.Click("Close Add Project"); err != nil {
		t.Fatalf("click Close Add Project: %v", err)
	}
	tt.Frame()
	if st.AddProjectModal.Open {
		t.Fatal("expected AddProjectModal closed after clicking close button")
	}

	// 2. Cloud host: hides Folder tab, defaults to GitHub, hides Clone into bar.
	st.OpenAddProjectModal(state.CloudProviderHostID(protocol.SandboxProviderBoat), "", nil)
	tt.Frame()
	if !tt.HasText("Cloud") {
		t.Fatalf("expected Cloud host pill; texts=%q", tt.Texts())
	}
	if tt.HasText("Choose Folder…") || tt.HasText("Clone into:") {
		t.Fatalf("expected Folder controls and Clone into bar hidden on Cloud; texts=%q", tt.Texts())
	}
	if !tt.HasText("Search GitHub repositories or paste owner/repo…") && !tt.HasText("GitHub account: @octocat") {
		t.Fatalf("expected Cloud to default to GitHub tab; texts=%q", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if st.AddProjectModal.Open {
		t.Fatal("expected Escape to dismiss AddProjectModal")
	}

	// 3. Remote VPS host: defaults to Folder tab with Remote Folder Browser (no Choose Folder…).
	mb.browseDirsFn = func(p protocol.ProjectBrowseDirsParams) (protocol.ProjectBrowseDirsResult, error) {
		return protocol.ProjectBrowseDirsResult{
			Path:       "/srv/repos",
			ParentPath: "/srv",
			QuickRoots: []string{"/srv/repos"},
			Entries:    []protocol.ProjectDirEntry{{Name: "api", Path: "/srv/repos/api", IsGitRepo: true}},
		}, nil
	}
	st.OpenAddProjectModal("vps-1", "", nil)
	tt.Frame()
	if !tt.HasText("prod-vps") || !tt.HasText("Use this folder") || !tt.HasText("api") {
		t.Fatalf("expected Remote VPS Folder browser on prod-vps; texts=%q", tt.Texts())
	}
	if tt.HasText("Choose Folder…") {
		t.Fatalf("did not expect local macOS Choose Folder… button on Remote VPS")
	}
}

func TestAddProjectModalGitHubTabSearchAuthDuplicateCloneAndCloudAdd(t *testing.T) {
	now := time.Now()
	mb := &addProjectMockBackend{}
	mb.searchGitHubFn = func(p protocol.ProjectSearchGitHubParams) (protocol.ProjectSearchGitHubResult, error) {
		if p.Query == "unauth" {
			return protocol.ProjectSearchGitHubResult{
				GHAvailable:     true,
				GHAuthenticated: false,
				Error:           "Run `gh auth login` to search GitHub.",
			}, nil
		}
		if p.Query == "nova" {
			return protocol.ProjectSearchGitHubResult{
				GHAvailable:     true,
				GHAuthenticated: true,
				Account:         "octocat",
				Repos: []protocol.GitHubRepo{
					{
						FullName:      "acme/nova-cli",
						Name:          "nova-cli",
						Description:   "Command line companion",
						CloneURL:      "https://github.com/acme/nova-cli.git",
						DefaultBranch: "main",
						Language:      "Go",
						Stars:         128,
						Private:       true,
						UpdatedAt:     now.Add(-2 * time.Hour),
					},
				},
			}, nil
		}
		return protocol.ProjectSearchGitHubResult{
			GHAvailable:     true,
			GHAuthenticated: true,
			Account:         "octocat",
			Repos: []protocol.GitHubRepo{
				{
					FullName:      "acme/existing-app",
					Name:          "existing-app",
					Description:   "Already linked locally",
					CloneURL:      "https://github.com/acme/existing-app.git",
					DefaultBranch: "main",
					Language:      "TypeScript",
					Stars:         42,
					UpdatedAt:     now.Add(-10 * time.Minute),
				},
				{
					FullName:      "acme/fresh-repo",
					Name:          "fresh-repo",
					Description:   "Brand new repository",
					CloneURL:      "https://github.com/acme/fresh-repo.git",
					DefaultBranch: "develop",
					Language:      "Go",
					Stars:         9,
					Archived:      true,
					UpdatedAt:     now.Add(-3 * time.Hour),
				},
			},
		}, nil
	}

	st := newAddProjectTestState(mb)
	st.UpsertProject(protocol.Project{
		ID:           "p-existing",
		Name:         "existing-app",
		RootPath:     "/Users/dev/Projects/existing-app",
		RepoIdentity: "remote:acme/existing-app",
	})

	pickedCustomBase := false
	st.OnBrowseFolder = func(cb func(path string)) {
		pickedCustomBase = true
		cb("/Users/dev/CustomClones")
	}

	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 840)
	t.Cleanup(tt.Close)

	// 1. Open on Local Mac GitHub tab -> auto-loads recent repos, shows duplicate Added + Select.
	var selectedProj protocol.Project
	st.OpenAddProjectModal("", "github", func(p protocol.Project) {
		selectedProj = p
	})
	tt.Frame()
	if len(mb.searchGitHubCalls) != 1 || mb.searchGitHubCalls[0].Query != "" || mb.searchGitHubCalls[0].Limit != 25 {
		t.Fatalf("expected initial project.searchGitHub(query='', limit=25), got %+v", mb.searchGitHubCalls)
	}
	if !tt.HasText("acme/existing-app") || !tt.HasText("Added") || !tt.HasText("acme/fresh-repo") || !tt.HasText("Clone into:") {
		t.Fatalf("expected recent repos, duplicate badge, and Clone into bar; texts=%q", tt.Texts())
	}

	// Clicking Select on the duplicate returns existing project without cloning.
	if err := tt.Click("Select"); err != nil {
		t.Fatalf("click Select on duplicate repo: %v", err)
	}
	tt.Frame()
	if selectedProj.ID != "p-existing" || st.AddProjectModal.Open {
		t.Fatalf("expected duplicate Select to return p-existing and close modal, got proj=%+v open=%v", selectedProj, st.AddProjectModal.Open)
	}
	if len(mb.cloneCalls) != 0 {
		t.Fatalf("expected 0 clone calls when selecting duplicate, got %+v", mb.cloneCalls)
	}

	// 2. Reopen on Local Mac GitHub tab -> change clone folder via native picker -> Clone & Add fresh-repo.
	var clonedProj protocol.Project
	st.OpenAddProjectModal("", "github", func(p protocol.Project) {
		clonedProj = p
	})
	tt.Frame()
	if err := tt.Click("Change folder…"); err != nil {
		t.Fatalf("click Change folder…: %v", err)
	}
	tt.Frame()
	if !pickedCustomBase || !tt.HasText("/Users/dev/CustomClones") {
		t.Fatalf("expected native folder picker to update clone destination to /Users/dev/CustomClones; picked=%v texts=%q", pickedCustomBase, tt.Texts())
	}
	if err := tt.Click("Clone & Add"); err != nil {
		t.Fatalf("click Clone & Add: %v", err)
	}
	tt.Frame()
	if len(mb.cloneCalls) != 1 {
		t.Fatalf("expected 1 project.clone call, got %+v", mb.cloneCalls)
	}
	cl := mb.cloneCalls[0]
	if cl.RemoteURL != "https://github.com/acme/fresh-repo.git" || cl.BaseDir != "/Users/dev/CustomClones" || cl.Branch != "develop" {
		t.Fatalf("unexpected project.clone params: %+v", cl)
	}
	if len(mb.createCalls) != 1 || mb.createCalls[0].RootPath != "/Users/dev/CustomClones/fresh-repo" || mb.createCalls[0].DefaultBranch != "develop" {
		t.Fatalf("unexpected CreateProject params after clone: %+v", mb.createCalls)
	}
	if clonedProj.ID != "proj-fresh-repo" || st.AddProjectModal.Open {
		t.Fatalf("expected OnCreated(proj-fresh-repo) and modal closed, got proj=%+v open=%v", clonedProj, st.AddProjectModal.Open)
	}

	// 3. Reopen -> Search query "nova", then test unauthenticated gh banner -> "Use Git URL instead".
	st.OpenAddProjectModal("", "github", nil)
	tt.Frame()
	if err := tt.Click("Search GitHub repositories"); err != nil {
		t.Fatalf("focus Search GitHub repositories: %v", err)
	}
	tt.Type("nova")
	tt.Frame()
	if !tt.HasText("acme/nova-cli") || !tt.HasText("Private") {
		t.Fatalf("expected search result acme/nova-cli with Private badge; texts=%q", tt.Texts())
	}

	// Trigger unauthenticated response
	if err := tt.Click("Search GitHub repositories"); err != nil {
		t.Fatalf("refocus search: %v", err)
	}
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("unauth")
	tt.Frame()
	if !tt.HasText("Run `gh auth login` to search GitHub.") || !tt.HasText("Use Git URL instead") {
		t.Fatalf("expected gh unauthenticated banner; texts=%q", tt.Texts())
	}
	if err := tt.Click("Use Git URL instead"); err != nil {
		t.Fatalf("click Use Git URL instead: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Clone & Add") {
		t.Fatalf("expected switch to Git URL tab; texts=%q", tt.Texts())
	}
	st.CloseAddProjectModal()
	tt.Frame()

	// 4. Cloud host GitHub 1-click Add (creates hub project without cloning).
	var cloudAdded protocol.Project
	st.OpenAddProjectModal(state.CloudProviderHostID(protocol.SandboxProviderBoat), "github", func(p protocol.Project) {
		cloudAdded = p
	})
	tt.Frame()
	// Both existing-app and fresh-repo are now in st.Projects; search "nova" to get an unlinked repo on Cloud.
	if err := tt.Click("Search GitHub repositories"); err != nil {
		t.Fatalf("focus Cloud GitHub search: %v", err)
	}
	tt.Type("nova")
	tt.Frame()
	if err := tt.Click("Add"); err != nil {
		t.Fatalf("click Cloud Add button: %v", err)
	}
	tt.Frame()
	if len(mb.cloneCalls) != 1 {
		t.Fatalf("expected Cloud Add NOT to call project.clone, cloneCalls=%+v", mb.cloneCalls)
	}
	lastCreate := mb.createCalls[len(mb.createCalls)-1]
	if lastCreate.Name != "nova-cli" || lastCreate.RepoURL != "https://github.com/acme/nova-cli.git" || lastCreate.RootPath != "" {
		t.Fatalf("unexpected Cloud CreateProject params: %+v", lastCreate)
	}
	if cloudAdded.ID != "proj-nova-cli" || st.AddProjectModal.Open {
		t.Fatalf("expected Cloud OnCreated(proj-nova-cli) and modal closed, got proj=%+v open=%v", cloudAdded, st.AddProjectModal.Open)
	}
}

func TestAddProjectModalFolderLocalInspectInitGitCheckoutsAndRemoteBrowser(t *testing.T) {
	mb := &addProjectMockBackend{}
	mb.inspectDirFn = func(p protocol.ProjectInspectDirParams) (protocol.ProjectInspectDirResult, error) {
		if p.Path == "/Users/dev/new-idea" {
			return protocol.ProjectInspectDirResult{
				Path:          "/Users/dev/new-idea",
				Exists:        true,
				IsDir:         true,
				IsGitRepo:     false,
				SuggestedName: "new-idea",
				DetectedStack: []string{"Go", "Node.js"},
			}, nil
		}
		return protocol.ProjectInspectDirResult{
			Path:          p.Path,
			Exists:        true,
			IsDir:         true,
			IsGitRepo:     true,
			SuggestedName: filepath.Base(p.Path),
			RepoFullName:  "acme/" + filepath.Base(p.Path),
			Branch:        "main",
			DefaultBranch: "main",
			DetectedStack: []string{"Rust"},
		}, nil
	}
	mb.findCheckoutFn = func(p protocol.ProjectFindCheckoutsParams) (protocol.ProjectFindCheckoutsResult, error) {
		if p.HostID == "vps-1" {
			return protocol.ProjectFindCheckoutsResult{
				Checkouts: []protocol.CheckoutInfo{
					{Path: "/srv/repos/worker", RepoFullName: "acme/worker", Branch: "main"},
				},
			}, nil
		}
		return protocol.ProjectFindCheckoutsResult{
			Checkouts: []protocol.CheckoutInfo{
				{Path: "/Users/dev/Projects/discovered-app", RepoFullName: "acme/discovered-app", Branch: "main", RemoteURL: "https://github.com/acme/discovered-app.git"},
			},
		}, nil
	}
	mb.browseDirsFn = func(p protocol.ProjectBrowseDirsParams) (protocol.ProjectBrowseDirsResult, error) {
		switch p.Path {
		case "", "/srv":
			return protocol.ProjectBrowseDirsResult{
				Path:       "/srv",
				ParentPath: "/",
				QuickRoots: []string{"/srv/repos"},
				Entries:    []protocol.ProjectDirEntry{{Name: "repos", Path: "/srv/repos", IsGitRepo: false}},
			}, nil
		case "/srv/repos":
			return protocol.ProjectBrowseDirsResult{
				Path:       "/srv/repos",
				ParentPath: "/srv",
				QuickRoots: []string{"/srv/repos"},
				Entries:    []protocol.ProjectDirEntry{{Name: "billing", Path: "/srv/repos/billing", IsGitRepo: true}},
			}, nil
		default:
			return protocol.ProjectBrowseDirsResult{
				Path:       p.Path,
				ParentPath: filepath.Dir(p.Path),
				QuickRoots: []string{"/srv/repos"},
			}, nil
		}
	}

	st := newAddProjectTestState(mb)
	finderCalls := 0
	st.OnBrowseFolder = func(cb func(path string)) {
		finderCalls++
		cb("/Users/dev/new-idea")
	}

	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 840)
	t.Cleanup(tt.Close)

	// 1. Local Mac Folder tab: Choose Folder… -> inspectDir preview (non-git + stack) -> toggle InitGit -> Add Project.
	var createdFolderProj protocol.Project
	st.OpenAddProjectModal("", "folder", func(p protocol.Project) {
		createdFolderProj = p
	})
	tt.Frame()
	if len(mb.findCheckoutCalls) != 1 || len(mb.findCheckoutCalls[0].SearchRoots) != 0 {
		t.Fatalf("expected auto project.findCheckouts with empty SearchRoots, got %+v", mb.findCheckoutCalls)
	}
	if !tt.HasText("acme/discovered-app") {
		t.Fatalf("expected auto-discovered checkout acme/discovered-app; texts=%q", tt.Texts())
	}

	if err := tt.Click("Choose Folder…"); err != nil {
		t.Fatalf("click Choose Folder…: %v", err)
	}
	tt.Frame()
	if finderCalls != 1 || !tt.HasText("Not a Git repository") || !tt.HasText("Go") || !tt.HasText("Node.js") {
		t.Fatalf("expected inspectDir non-git preview + Go/Node.js stack chips; texts=%q", tt.Texts())
	}
	if err := tt.Click("Initialize Git repository (git init)"); err != nil {
		t.Fatalf("toggle InitGit checkbox: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Confirm Add Project"); err != nil {
		t.Fatalf("click Confirm Add Project: %v", err)
	}
	tt.Frame()
	if len(mb.createCalls) != 1 || mb.createCalls[0].RootPath != "/Users/dev/new-idea" || !mb.createCalls[0].InitGit {
		t.Fatalf("expected CreateProject with InitGit=true for /Users/dev/new-idea, got %+v", mb.createCalls)
	}
	if createdFolderProj.ID != "proj-new-idea" || st.AddProjectModal.Open {
		t.Fatalf("expected OnCreated(proj-new-idea) and modal closed, got %+v open=%v", createdFolderProj, st.AddProjectModal.Open)
	}

	// 2. Reopen Local Mac Folder tab -> 1-click Add on discovered checkout.
	var discProj protocol.Project
	st.OpenAddProjectModal("", "folder", func(p protocol.Project) {
		discProj = p
	})
	tt.Frame()
	if err := tt.Click("Add"); err != nil {
		t.Fatalf("click Add on discovered checkout: %v", err)
	}
	tt.Frame()
	if discProj.ID != "proj-discovered-app" || st.AddProjectModal.Open {
		t.Fatalf("expected discovered checkout added & selected, got %+v open=%v", discProj, st.AddProjectModal.Open)
	}

	// 3. Remote VPS Folder tab: browseDirs navigation + inspectDir + Add Project with HostID="vps-1".
	var vpsProj protocol.Project
	st.OpenAddProjectModal("vps-1", "folder", func(p protocol.Project) {
		vpsProj = p
	})
	tt.Frame()
	if !tt.HasText("repos") || !tt.HasText("acme/worker") {
		t.Fatalf("expected remote browseDirs entry 'repos' and discovered 'acme/worker'; texts=%q", tt.Texts())
	}
	if err := tt.Click("repos"); err != nil {
		t.Fatalf("click remote dir 'repos': %v", err)
	}
	tt.Frame()
	if !tt.HasText("billing") || !tt.HasText(".git") {
		t.Fatalf("expected navigated into /srv/repos showing billing .git; texts=%q", tt.Texts())
	}
	if err := tt.Click("billing"); err != nil {
		t.Fatalf("click remote dir 'billing': %v", err)
	}
	tt.Frame()
	if !tt.HasText("Git repository") || !tt.HasText("Rust") {
		t.Fatalf("expected live inspectDir preview for /srv/repos/billing; texts=%q", tt.Texts())
	}
	if err := tt.Click("Confirm Add Project"); err != nil {
		t.Fatalf("click Confirm Add Project on Remote VPS: %v", err)
	}
	tt.Frame()
	last := mb.createCalls[len(mb.createCalls)-1]
	if last.HostID != "vps-1" || last.RootPath != "/srv/repos/billing" || last.Name != "billing" {
		t.Fatalf("unexpected Remote VPS CreateProject params: %+v", last)
	}
	if vpsProj.ID != "proj-billing" || finderCalls != 1 {
		t.Fatalf("expected Remote VPS project added without calling local Finder, proj=%+v finderCalls=%d", vpsProj, finderCalls)
	}
}

func TestAddProjectModalURLTabCommandPaletteSidebarAndCaptainLayering(t *testing.T) {
	mb := &addProjectMockBackend{}
	st := newAddProjectTestState(mb)
	st.OnBrowseFolder = func(cb func(path string)) {
		cb("/Users/dev/URLClones")
	}

	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 840)
	t.Cleanup(tt.Close)

	// 1. Git URL tab on Local Mac: owner/repo shorthand + custom BaseDir -> Clone & Add.
	st.OpenAddProjectModal("", "url", nil)
	tt.Frame()
	if err := tt.Click("Git URL or owner/repo"); err != nil {
		t.Fatalf("focus Git URL input: %v", err)
	}
	tt.Type("acme/toolkit")
	tt.Frame()
	if err := tt.Click("Branch"); err != nil {
		t.Fatalf("focus Branch input: %v", err)
	}
	tt.Type("release")
	tt.Frame()
	if err := tt.Click("Change folder…"); err != nil {
		t.Fatalf("click Change folder… on URL tab: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Clone & Add"); err != nil {
		t.Fatalf("click Clone & Add on URL tab: %v", err)
	}
	tt.Frame()
	if len(mb.cloneCalls) != 1 || mb.cloneCalls[0].RemoteURL != "acme/toolkit" || mb.cloneCalls[0].BaseDir != "/Users/dev/URLClones" || mb.cloneCalls[0].Branch != "release" {
		t.Fatalf("unexpected URL clone params: %+v", mb.cloneCalls)
	}
	if st.AddProjectModal.Open {
		t.Fatal("expected modal closed after URL Clone & Add")
	}

	// 2. Git URL tab on Cloud: Add for Cloud (no clone).
	st.OpenAddProjectModal(state.CloudProviderHostID(protocol.SandboxProviderBoat), "url", nil)
	tt.Frame()
	if err := tt.Click("Git URL or owner/repo"); err != nil {
		t.Fatalf("focus Cloud Git URL input: %v", err)
	}
	tt.Type("https://github.com/acme/cloud-svc.git")
	tt.Frame()
	if err := tt.Click("Add for Cloud"); err != nil {
		t.Fatalf("click Add for Cloud: %v", err)
	}
	tt.Frame()
	if len(mb.cloneCalls) != 1 {
		t.Fatalf("expected Cloud URL add not to invoke project.clone, got %+v", mb.cloneCalls)
	}
	last := mb.createCalls[len(mb.createCalls)-1]
	if last.Name != "cloud-svc" || last.RepoURL != "https://github.com/acme/cloud-svc.git" {
		t.Fatalf("unexpected Cloud URL CreateProject params: %+v", last)
	}

	// 3. Command Palette "Add Project" action opens AddProjectDialog.
	st.ToggleCommandPalette(state.CmdModeActions)
	st.CommandPalette.Query = ">Add Project"
	st.Touch(state.DomainPalette)
	tt.Frame()
	if !tt.HasText("Add Project") || !tt.HasText("Search GitHub, pick a folder, or clone a repo") {
		t.Fatalf("expected Add Project action in Command Palette; texts=%q", tt.Texts())
	}
	if err := tt.Click("Add Project"); err != nil {
		t.Fatalf("click Add Project in Command Palette: %v", err)
	}
	tt.Frame()
	if !st.AddProjectModal.Open {
		t.Fatal("expected Command Palette Add Project action to open AddProjectModal")
	}
	st.CloseAddProjectModal()
	tt.Frame()

	// 4. Sidebar Projects grouping "+ Add project" button opens AddProjectDialog.
	st.Sidebar.ThreadGrouping = state.GroupProjects
	st.Touch(state.DomainSidebar)
	tt.Frame()
	if err := tt.Click("+ Add project"); err != nil {
		t.Fatalf("click + Add project in sidebar: %v", err)
	}
	tt.Frame()
	if !st.AddProjectModal.Open {
		t.Fatal("expected sidebar + Add project button to open AddProjectModal")
	}
	st.CloseAddProjectModal()
	tt.Frame()

	// 5. New Captain modal layering: opening "+ Add project…" inside New Captain floats AddProjectDialog on top,
	// and adding a project selects it in New Captain while keeping New Captain open.
	st.Projects = nil // start with 0 projects so Project picker shows "Select project…"
	st.OpenNewCaptainModal()
	tt.Frame()
	if err := tt.Click("Project: Select project…"); err != nil {
		t.Fatalf("click Project picker inside New Captain modal: %v", err)
	}
	if err := choosePopoverMenuItem(tt, "+ Add project…"); err != nil {
		t.Fatalf("choose + Add project… inside New Captain modal: %v", err)
	}
	tt.Frame()
	if !st.ShowNewCaptainModal || !st.AddProjectModal.Open {
		t.Fatalf("expected both NewCaptainModal and AddProjectModal open (layered), captain=%v addProj=%v", st.ShowNewCaptainModal, st.AddProjectModal.Open)
	}
	if err := tt.Click("Git URL"); err != nil {
		t.Fatalf("expected AddProjectDialog rendered on top of NewCaptainDialog: %v; texts=%q", err, tt.Texts())
	}
	tt.Frame()
	if err := tt.Click("Git URL or owner/repo"); err != nil {
		t.Fatalf("focus Git URL inside layered AddProjectDialog: %v", err)
	}
	tt.Type("https://github.com/acme/layered-repo.git")
	tt.Frame()
	if err := tt.Click("Add for Cloud"); err != nil {
		t.Fatalf("click Add for Cloud inside layered AddProjectDialog: %v", err)
	}
	tt.Frame()
	if st.AddProjectModal.Open {
		t.Fatal("expected AddProjectDialog closed after creating project")
	}
	if !st.ShowNewCaptainModal {
		t.Fatal("expected NewCaptainDialog to remain open after AddProjectDialog completes")
	}
	if _, ok := tt.Find("Project: layered-repo"); !ok {
		t.Fatalf("expected newly created project selected inside NewCaptainDialog; texts=%q", tt.Texts())
	}
}

func TestAddProjectModalCloneErrorSurfacesCleanly(t *testing.T) {
	mb := &addProjectMockBackend{}
	mb.cloneFn = func(p protocol.ProjectCloneParams) (protocol.ProjectCloneResult, error) {
		return protocol.ProjectCloneResult{}, errors.New("destination folder already exists")
	}
	st := newAddProjectTestState(mb)
	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 840)
	t.Cleanup(tt.Close)

	st.OpenAddProjectModal("", "url", nil)
	tt.Frame()
	if err := tt.Click("Git URL or owner/repo"); err != nil {
		t.Fatalf("focus Git URL input: %v", err)
	}
	tt.Type("acme/conflict")
	tt.Frame()
	if err := tt.Click("Clone & Add"); err != nil {
		t.Fatalf("click Clone & Add: %v", err)
	}
	tt.Frame()
	if !st.AddProjectModal.Open {
		t.Fatal("expected modal to stay open on clone error")
	}
	if !tt.HasText("destination folder already exists") {
		t.Fatalf("expected clone error message displayed in modal; texts=%q", tt.Texts())
	}
}

func TestAddProjectModalFolderAutoSuggestedSetupToggleAndApply(t *testing.T) {
	mb := &addProjectMockBackend{}
	mb.inspectDirFn = func(p protocol.ProjectInspectDirParams) (protocol.ProjectInspectDirResult, error) {
		switch p.Path {
		case "/Users/dev/web-app":
			return protocol.ProjectInspectDirResult{
				Path:                   p.Path,
				Exists:                 true,
				IsDir:                  true,
				IsGitRepo:              true,
				SuggestedName:          "web-app",
				RepoFullName:           "acme/web-app",
				Branch:                 "main",
				DefaultBranch:          "main",
				DetectedStack:          []string{"Node.js"},
				SuggestedInstallScript: "pnpm install --frozen-lockfile || pnpm install",
				SuggestedRunScript:     "pnpm run dev",
				SuggestedSetupNote:     "Detected pnpm · Tip: .env.example found",
			}, nil
		case "/Users/dev/go-svc":
			return protocol.ProjectInspectDirResult{
				Path:                   p.Path,
				Exists:                 true,
				IsDir:                  true,
				IsGitRepo:              true,
				SuggestedName:          "go-svc",
				Branch:                 "main",
				DefaultBranch:          "main",
				DetectedStack:          []string{"Go"},
				SuggestedInstallScript: "go mod download",
				SuggestedRunScript:     "go test ./...",
				SuggestedSetupNote:     "Detected Go module",
			}, nil
		default:
			return protocol.ProjectInspectDirResult{
				Path:          p.Path,
				Exists:        true,
				IsDir:         true,
				SuggestedName: filepath.Base(p.Path),
			}, nil
		}
	}

	st := newAddProjectTestState(mb)
	pickedPath := "/Users/dev/web-app"
	st.OnBrowseFolder = func(cb func(path string)) {
		cb(pickedPath)
	}

	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 840)
	t.Cleanup(tt.Close)

	// 1. Folder tab shows auto-configure checkbox + script previews + note, and calls setupUpdate when checked (default).
	var addedProj protocol.Project
	st.OpenAddProjectModal("", "folder", func(p protocol.Project) {
		addedProj = p
	})
	tt.Frame()
	if err := tt.Click("Choose Folder…"); err != nil {
		t.Fatalf("click Choose Folder…: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Auto-configure worktree setup") {
		t.Fatalf("expected Auto-configure worktree setup checkbox; texts=%q", tt.Texts())
	}
	if !tt.HasText("pnpm install --frozen-lockfile || pnpm install") || !tt.HasText("pnpm run dev") || !tt.HasText("Detected pnpm · Tip: .env.example found") {
		t.Fatalf("expected detected install/run script previews and setup note; texts=%q", tt.Texts())
	}
	if err := tt.Click("Confirm Add Project"); err != nil {
		t.Fatalf("click Confirm Add Project: %v", err)
	}
	tt.Frame()
	if addedProj.ID != "proj-web-app" || st.AddProjectModal.Open {
		t.Fatalf("expected proj-web-app created and modal closed; proj=%+v open=%v", addedProj, st.AddProjectModal.Open)
	}
	if len(mb.setupUpdateCalls) != 1 {
		t.Fatalf("expected 1 project.setupUpdate call, got %+v", mb.setupUpdateCalls)
	}
	su := mb.setupUpdateCalls[0]
	if su.ProjectID != "proj-web-app" || su.InstallScript != "pnpm install --frozen-lockfile || pnpm install" || su.RunScript != "pnpm run dev" {
		t.Fatalf("unexpected project.setupUpdate params: %+v", su)
	}
	if len(st.Toasts) == 0 || st.Toasts[len(st.Toasts)-1].Title != "Project added · Setup configured" {
		t.Fatalf("expected 'Project added · Setup configured' toast, got %+v", st.Toasts)
	}

	// 2. Reopen on already-linked folder: hides auto-setup preview because folder is already linked.
	st.OpenAddProjectModal("", "folder", nil)
	tt.Frame()
	if err := tt.Click("Choose Folder…"); err != nil {
		t.Fatalf("click Choose Folder… for existing project: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Already added") || tt.HasText("Auto-configure worktree setup") {
		t.Fatalf("expected already-added card without auto-setup toggle; texts=%q", tt.Texts())
	}
	st.CloseAddProjectModal()
	tt.Frame()

	// 3. Unchecking "Auto-configure worktree setup" skips project.setupUpdate.
	pickedPath = "/Users/dev/go-svc"
	st.OpenAddProjectModal("", "folder", nil)
	tt.Frame()
	if err := tt.Click("Choose Folder…"); err != nil {
		t.Fatalf("click Choose Folder… for go-svc: %v", err)
	}
	tt.Frame()
	if !tt.HasText("go mod download") || !tt.HasText("go test ./...") {
		t.Fatalf("expected Go setup previews; texts=%q", tt.Texts())
	}
	if err := tt.Click("Auto-configure worktree setup"); err != nil {
		t.Fatalf("uncheck Auto-configure worktree setup: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Confirm Add Project"); err != nil {
		t.Fatalf("click Confirm Add Project with auto-setup unchecked: %v", err)
	}
	tt.Frame()
	if len(mb.setupUpdateCalls) != 1 {
		t.Fatalf("expected project.setupUpdate skipped when unchecked, got %+v", mb.setupUpdateCalls)
	}
	if len(st.Toasts) == 0 || st.Toasts[len(st.Toasts)-1].Title != "Project added" {
		t.Fatalf("expected plain 'Project added' toast when setup unchecked, got %+v", st.Toasts)
	}

	// 3b. Changing to a fresh path after unchecking resets ApplySuggestedSetup back to true.
	mb.inspectDirFn = func(p protocol.ProjectInspectDirParams) (protocol.ProjectInspectDirResult, error) {
		return protocol.ProjectInspectDirResult{
			Path:                   p.Path,
			Exists:                 true,
			IsDir:                  true,
			IsGitRepo:              true,
			SuggestedName:          filepath.Base(p.Path),
			SuggestedInstallScript: "cargo fetch",
			SuggestedRunScript:     "cargo test",
			SuggestedSetupNote:     "Detected Cargo / Rust",
		}, nil
	}
	pickedPath = "/Users/dev/rust-a"
	st.OpenAddProjectModal("", "folder", nil)
	tt.Frame()
	if err := tt.Click("Choose Folder…"); err != nil {
		t.Fatalf("click Choose Folder… for rust-a: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Auto-configure worktree setup"); err != nil {
		t.Fatalf("uncheck Auto-configure worktree setup on rust-a: %v", err)
	}
	tt.Frame()
	pickedPath = "/Users/dev/rust-b"
	if err := tt.Click("Choose Folder…"); err != nil {
		t.Fatalf("click Choose Folder… for rust-b: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Confirm Add Project"); err != nil {
		t.Fatalf("click Confirm Add Project for rust-b: %v", err)
	}
	tt.Frame()
	if len(mb.setupUpdateCalls) != 2 || mb.setupUpdateCalls[1].ProjectID != "proj-rust-b" {
		t.Fatalf("expected ApplySuggestedSetup reset to true after path change to rust-b, setupUpdateCalls=%+v", mb.setupUpdateCalls)
	}

	// 4. Non-fatal project.setupUpdate failure still succeeds project creation.
	mb.setupUpdateFn = func(p protocol.ProjectSetupUpdateParams) (protocol.ProjectSetup, error) {
		return protocol.ProjectSetup{}, errors.New("disk full")
	}
	pickedPath = "/Users/dev/rust-cli"
	var rustProj protocol.Project
	st.OpenAddProjectModal("", "folder", func(p protocol.Project) {
		rustProj = p
	})
	tt.Frame()
	if err := tt.Click("Choose Folder…"); err != nil {
		t.Fatalf("click Choose Folder… for rust-cli: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Confirm Add Project"); err != nil {
		t.Fatalf("click Confirm Add Project for rust-cli: %v", err)
	}
	tt.Frame()
	if rustProj.ID != "proj-rust-cli" || st.AddProjectModal.Open {
		t.Fatalf("expected project creation to succeed even if setupUpdate fails; proj=%+v open=%v", rustProj, st.AddProjectModal.Open)
	}
}

func TestAddProjectModalCloneAutoInspectsAndConfiguresSetup(t *testing.T) {
	mb := &addProjectMockBackend{}
	mb.searchGitHubFn = func(p protocol.ProjectSearchGitHubParams) (protocol.ProjectSearchGitHubResult, error) {
		return protocol.ProjectSearchGitHubResult{
			GHAvailable:     true,
			GHAuthenticated: true,
			Account:         "octocat",
			Repos: []protocol.GitHubRepo{
				{
					FullName:      "acme/cloned-web",
					Name:          "cloned-web",
					CloneURL:      "https://github.com/acme/cloned-web.git",
					DefaultBranch: "main",
				},
			},
		}, nil
	}
	mb.inspectDirFn = func(p protocol.ProjectInspectDirParams) (protocol.ProjectInspectDirResult, error) {
		return protocol.ProjectInspectDirResult{
			Path:                   p.Path,
			Exists:                 true,
			IsDir:                  true,
			IsGitRepo:              true,
			SuggestedName:          filepath.Base(p.Path),
			SuggestedInstallScript: "pnpm install --frozen-lockfile || pnpm install",
			SuggestedRunScript:     "pnpm run dev",
			SuggestedSetupNote:     "Detected pnpm",
		}, nil
	}

	st := newAddProjectTestState(mb)
	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 840)
	t.Cleanup(tt.Close)

	// 1. GitHub tab Clone & Add on Local Mac inspects cloned path and calls project.setupUpdate automatically.
	var clonedGH protocol.Project
	st.OpenAddProjectModal("", "github", func(p protocol.Project) {
		clonedGH = p
	})
	tt.Frame()
	if err := tt.Click("Clone & Add"); err != nil {
		t.Fatalf("click Clone & Add on GitHub tab: %v", err)
	}
	tt.Frame()
	if clonedGH.ID != "proj-cloned-web" || st.AddProjectModal.Open {
		t.Fatalf("expected cloned-web added and modal closed; proj=%+v open=%v", clonedGH, st.AddProjectModal.Open)
	}
	if len(mb.inspectDirCalls) != 1 || mb.inspectDirCalls[0].Path != "/Users/dev/Projects/cloned-web" || mb.inspectDirCalls[0].HostID != "" {
		t.Fatalf("expected inspectDir on cloned path, got %+v", mb.inspectDirCalls)
	}
	if len(mb.setupUpdateCalls) != 1 {
		t.Fatalf("expected 1 setupUpdate call after GitHub Clone & Add, got %+v", mb.setupUpdateCalls)
	}
	if mb.setupUpdateCalls[0].ProjectID != "proj-cloned-web" ||
		mb.setupUpdateCalls[0].InstallScript != "pnpm install --frozen-lockfile || pnpm install" ||
		mb.setupUpdateCalls[0].RunScript != "pnpm run dev" {
		t.Fatalf("unexpected setupUpdate params after GitHub Clone & Add: %+v", mb.setupUpdateCalls[0])
	}
	if len(st.Toasts) == 0 || st.Toasts[len(st.Toasts)-1].Title != "Project cloned · Setup configured" {
		t.Fatalf("expected 'Project cloned · Setup configured' toast, got %+v", st.Toasts)
	}

	// 2. Git URL tab Clone & Add on Remote VPS passes HostID="vps-1" to inspectDir and configures setup.
	st.OpenAddProjectModal("vps-1", "url", nil)
	tt.Frame()
	if err := tt.Click("Git URL or owner/repo"); err != nil {
		t.Fatalf("focus Git URL input: %v", err)
	}
	tt.Type("acme/remote-svc")
	tt.Frame()
	if err := tt.Click("Clone & Add"); err != nil {
		t.Fatalf("click Clone & Add on Remote VPS URL tab: %v", err)
	}
	tt.Frame()
	if len(mb.inspectDirCalls) != 2 || mb.inspectDirCalls[1].HostID != "vps-1" || mb.inspectDirCalls[1].Path != "/Users/dev/Projects/remote-svc" {
		t.Fatalf("expected Remote VPS inspectDir call with HostID=vps-1, got %+v", mb.inspectDirCalls)
	}
	if len(mb.setupUpdateCalls) != 2 || mb.setupUpdateCalls[1].ProjectID != "proj-remote-svc" {
		t.Fatalf("expected Remote VPS setupUpdate call, got %+v", mb.setupUpdateCalls)
	}
	if len(st.Toasts) == 0 || st.Toasts[len(st.Toasts)-1].Title != "Project cloned · Setup configured" {
		t.Fatalf("expected 'Project cloned · Setup configured' toast on Remote VPS clone, got %+v", st.Toasts)
	}

	// 3. Graceful fallback when inspectDir/setupUpdate return ErrBackendUnavailable.
	mb.inspectDirFn = func(p protocol.ProjectInspectDirParams) (protocol.ProjectInspectDirResult, error) {
		return protocol.ProjectInspectDirResult{}, state.ErrBackendUnavailable
	}
	st.OpenAddProjectModal("", "url", nil)
	tt.Frame()
	if err := tt.Click("Git URL or owner/repo"); err != nil {
		t.Fatalf("focus Git URL input for unavailable backend: %v", err)
	}
	tt.Type("acme/plain-clone")
	tt.Frame()
	if err := tt.Click("Clone & Add"); err != nil {
		t.Fatalf("click Clone & Add with unavailable inspectDir: %v", err)
	}
	tt.Frame()
	if st.AddProjectModal.Open {
		t.Fatal("expected modal closed even when inspectDir returns ErrBackendUnavailable")
	}
	if len(mb.setupUpdateCalls) != 2 {
		t.Fatalf("expected no extra setupUpdate call when inspectDir unavailable, got %+v", mb.setupUpdateCalls)
	}
}

// The user may open the dialog for another machine before a project is made, as
// after that one's machine was disabled.
func TestLateProjectLeavesTheNextDialogAlone(t *testing.T) {
	mb := &addProjectMockBackend{}
	st := newAddProjectTestState(mb)
	hosts := func(enabled bool) protocol.HostListResult {
		return protocol.HostListResult{Hosts: []protocol.Host{
			{ID: "a", Name: "Attic", Kind: protocol.HostKindMachine, Enabled: enabled, Status: protocol.HostStatusOnline},
			{ID: "b", Name: "Barn", Kind: protocol.HostKindMachine, Enabled: true, Status: protocol.HostStatusOnline},
		}}
	}
	st.SetHosts(hosts(true))
	var got []string
	mb.cloneFn = func(protocol.ProjectCloneParams) (protocol.ProjectCloneResult, error) {
		st.SetHosts(hosts(false))
		st.OpenAddProjectModal("b", "url", func(p protocol.Project) { got = append(got, "b: "+p.ID) })
		return protocol.ProjectCloneResult{Path: "/x", Project: &protocol.Project{ID: "late", HostID: "a", RootPath: "/x"}}, nil
	}
	tt := ui.NewTester(func() { shell.RootView(st, shell.RouteRenderer{}) }, 1280, 840)
	t.Cleanup(tt.Close)
	st.OpenAddProjectModal("a", "url", func(p protocol.Project) { got = append(got, "a: "+p.ID) })
	tt.Frame()
	if err := tt.Click("Git URL or owner/repo"); err != nil {
		t.Fatal(err)
	}
	tt.Type("acme/late")
	tt.Frame()
	if err := tt.Click("Clone & Add"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if len(mb.cloneCalls) != 1 || len(got) != 0 || !st.AddProjectModal.Open || st.AddProjectModal.HostID != "b" {
		t.Errorf("clones %d, chose %q, dialog %+v", len(mb.cloneCalls), got, st.AddProjectModal)
	}
	if _, ok := st.FindExistingProject("a", "/x", ""); ok {
		t.Error("shows the project of the disabled machine")
	}
}

func TestChangeFolderDialog(t *testing.T) {
	mb := &addProjectMockBackend{setFolderErr: errors.New("The project api already uses it.")}
	mb.browseDirsFn = func(p protocol.ProjectBrowseDirsParams) (protocol.ProjectBrowseDirsResult, error) {
		return protocol.ProjectBrowseDirsResult{Path: "/srv/repos", ParentPath: "/srv", Entries: []protocol.ProjectDirEntry{{Name: "shop", Path: "/srv/repos/shop", IsGitRepo: true}}}, nil
	}
	st := newAddProjectTestState(mb)
	st.Projects = []protocol.Project{{ID: "p1", HostID: "vps-1", Name: "shop", RootPath: "/srv/old"}}
	tt := ui.NewTester(func() { shell.RootView(st, shell.RouteRenderer{}) }, 1280, 840)
	t.Cleanup(tt.Close)
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatalf("%v; texts %q", err, tt.Texts())
		}
		tt.Frame()
	}
	st.OpenChangeFolderModal(st.Projects[0])
	tt.Frame()
	if !tt.HasText("Change Folder") || !tt.HasText("prod-vps") || tt.HasText("Add Project") || tt.HasText("Git URL") || tt.HasText("Display name (optional)") {
		t.Fatalf("the dialog: %q", tt.Texts())
	}
	click("shop")
	click("Confirm Change Folder")
	if !st.AddProjectModal.Open || !tt.HasText("The project api already uses it.") || st.Projects[0].RootPath != "/srv/old" {
		t.Fatalf("a refusal: %q", tt.Texts())
	}
	if len(mb.inspectDirCalls) != 0 {
		t.Errorf("it looked at folders for nothing: %+v", mb.inspectDirCalls)
	}
	mb.setFolderErr = nil
	click("Confirm Change Folder")
	if want := (protocol.ProjectSetFolderParams{ID: "p1", RootPath: "/srv/repos/shop"}); len(mb.setFolderCalls) != 2 || mb.setFolderCalls[1] != want {
		t.Fatalf("asked for %+v", mb.setFolderCalls)
	}
	if st.AddProjectModal.Open || len(mb.createCalls) != 0 || len(st.Projects) != 1 || st.Projects[0].RootPath != "/srv/repos/shop" {
		t.Errorf("open %v, projects %+v", st.AddProjectModal.Open, st.Projects)
	}
}
