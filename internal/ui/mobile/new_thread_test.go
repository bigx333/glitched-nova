package mobile

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// gitHub is a hub whose projects have branches.
type gitHub struct {
	*mockMobileBackend
	branches protocol.GitBranchesResult
	err      error
	asked    []protocol.GitStatusParams
	during   func() // runs once, while Git is being asked
}

func (b *gitHub) Call(ctx context.Context, method string, params, result any) error {
	if method == protocol.MethodGitBranches {
		b.asked = append(b.asked, params.(protocol.GitStatusParams))
		answer := b.branches
		if during := b.during; during != nil {
			b.during = nil
			during()
		}
		if b.err != nil {
			return b.err
		}
		return copyJSON(answer, result)
	}
	if p, ok := params.(protocol.ProviderListParams); ok && p.HostID == "box" {
		return copyJSON(protocol.ProviderListResult{Providers: []protocol.ProviderInfo{{ID: "codex", Available: true, Authenticated: true,
			Models: []protocol.ModelInfo{{ID: "box-model", ProviderID: "codex", Enabled: true, SupportsEffort: true}}}}}, result)
	}
	return b.mockMobileBackend.Call(ctx, method, params, result)
}

// started is the one thread that was started, without its title: the phone
// leaves that to the hub.
func (b *gitHub) started(t *testing.T) protocol.ThreadCreateParams {
	t.Helper()
	if len(b.created) != 1 {
		t.Fatalf("%d threads started, want 1", len(b.created))
	}
	p := b.created[0]
	p.Title, p.Tags, p.LaunchID, p.AttachmentIDs = "", nil, "", nil
	return p
}

func newGitHub() (*gitHub, *state.AppState) {
	hub := &gitHub{mockMobileBackend: &mockMobileBackend{}, branches: protocol.GitBranchesResult{Current: "main", Branches: []string{"main"}}}
	st := seededAppState(hub.mockMobileBackend, &mockMobileHubs{})
	st.Backend = hub
	st.Projects[0].DefaultBranch = "main"
	st.SetProviders([]protocol.ProviderInfo{
		{ID: "claude", Available: true, Authenticated: true, DefaultModel: "a", Models: []protocol.ModelInfo{
			{ID: "a", ProviderID: "claude", Name: "Model A", Enabled: true, SupportsEffort: true, Speeds: []protocol.ModelSpeed{protocol.ModelSpeedFast}},
			{ID: "b", ProviderID: "claude", Name: "Model B", Enabled: true, SupportsEffort: true},
		}},
		{ID: "codex", Available: true, Authenticated: true, DefaultModel: "x", Models: []protocol.ModelInfo{{ID: "x", ProviderID: "codex", Name: "Model X", Enabled: true, SupportsEffort: true}}},
	})
	return hub, st
}

func TestPhoneAndDesktopStartTheSameThread(t *testing.T) {
	for _, tc := range []struct {
		name, host, project string
		setup               func(hub *gitHub, st *state.AppState)
		want                protocol.ThreadCreateParams
	}{
		{"a project", "", "proj-1", nil,
			protocol.ThreadCreateParams{ProviderID: "claude", ModelID: "a", Effort: "medium", PermissionMode: protocol.PermissionSupervised, WorktreeMode: "worktree", BaseBranch: "main"}},
		{"no project", "", "", func(_ *gitHub, st *state.AppState) { st.Projects = nil },
			protocol.ThreadCreateParams{ProviderID: "claude", ModelID: "a", Effort: "medium", PermissionMode: protocol.PermissionSupervised, WorktreeMode: "scratch"}},
		{"changed defaults", "", "proj-1", func(_ *gitHub, st *state.AppState) {
			st.Preferences.DefaultPermissions, st.Preferences.DefaultEffort = protocol.PermissionFullAccess, protocol.EffortHigh
			st.Preferences.DefaultProviderID, st.Preferences.DefaultModelID = "codex", "x"
		}, protocol.ThreadCreateParams{ProviderID: "codex", ModelID: "x", Effort: "high", PermissionMode: protocol.PermissionFullAccess, WorktreeMode: "worktree", BaseBranch: "main"}},
		{"a project on another machine", "box", "proj-box", func(hub *gitHub, st *state.AppState) {
			hub.branches = protocol.GitBranchesResult{Current: "topic", Branches: []string{"topic", "dev"}}
			st.Hosts = append(st.Hosts, protocol.Host{ID: "box", Name: "Box", Kind: protocol.HostKindMachine, Status: protocol.HostStatusOnline, Enabled: true})
			st.Projects = append(st.Projects, protocol.Project{ID: "proj-box", HostID: "box", Name: "api", RootPath: "/srv/api", DefaultBranch: "dev"})
			st.Preferences.DefaultPermissions = protocol.PermissionAutoEdit
		}, protocol.ThreadCreateParams{ProviderID: "codex", ModelID: "box-model", Effort: "medium", PermissionMode: protocol.PermissionAutoEdit, WorktreeMode: "worktree", BaseBranch: "dev"}},
		{"a default branch that is gone", "", "proj-1", func(hub *gitHub, _ *state.AppState) {
			hub.branches = protocol.GitBranchesResult{Current: "topic", Branches: []string{"topic", "master"}}
		}, protocol.ThreadCreateParams{ProviderID: "claude", ModelID: "a", Effort: "medium", PermissionMode: protocol.PermissionSupervised, WorktreeMode: "worktree", BaseBranch: "master"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.want.Kind, tc.want.HostID, tc.want.ProjectID, tc.want.InitialPrompt = protocol.ThreadKindThread, tc.host, tc.project, "Audit the diff"
			start := func(app func(st *state.AppState)) protocol.ThreadCreateParams {
				hub, st := newGitHub()
				if tc.setup != nil {
					tc.setup(hub, st)
				}
				app(st)
				return hub.started(t)
			}
			desktop := start(func(st *state.AppState) {
				st.Navigate(state.Route{Kind: state.RouteNew})
				st.ActiveTab().Route.ID = tc.host
				tt := ui.NewTester(func() {
					theme.ApplyTheme(ui.Current().Theme().Dark, style.Color{})
					thread.HomeView(st)
				}, 1280, 840)
				t.Cleanup(tt.Close)
				tt.Frame()
				if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
					t.Fatal(err)
				}
				tt.Type("Audit the diff")
				if err := tt.Click("Start"); err != nil {
					t.Fatal(err)
				}
			})
			phone := start(func(st *state.AppState) {
				// The chat that was open last has other settings.
				old := &st.Threads[0]
				old.ProviderID, old.ModelID, old.Speed, old.Effort = "claude", "a", protocol.ModelSpeedFast, protocol.EffortMax
				old.PermissionMode = protocol.PermissionFullAccess
				if tc.want.PermissionMode == protocol.PermissionFullAccess {
					old.PermissionMode = protocol.PermissionAutoEdit
				}
				sh := NewShell()
				sh.openThread(st, old.ID)
				sh.startNewThread(st)
				sh.DraftHostID = tc.host
				selectProjectFromSheet(st, sh, nil, protocol.Project{ID: tc.project})
				sendOnPhone(t, newPhoneTester(t, st, sh), sh)
			})
			if !reflect.DeepEqual(desktop, tc.want) {
				t.Errorf("the desktop starts\n%+v, want\n%+v", desktop, tc.want)
			}
			if !reflect.DeepEqual(phone, tc.want) {
				t.Errorf("the phone starts\n%+v, want\n%+v", phone, tc.want)
			}
		})
	}
}

// A new chat also shows without a tap on New thread: from a link, and on the
// Chat tab. It doesn't take over the settings of the thread before it either.
func TestPhoneNewChatStartsWithTheDefaults(t *testing.T) {
	for name, show := range map[string]func(sh *Shell){
		"link":     func(sh *Shell) { sh.ActiveThreadID, sh.ComposingNew = "", true },
		"chat tab": func(sh *Shell) { sh.ActiveThreadID, sh.LastThreadID, sh.ActiveTab = "", "", TabChat },
	} {
		t.Run(name, func(t *testing.T) {
			hub, st := newGitHub()
			st.Threads[0].PermissionMode, st.Threads[0].Effort = protocol.PermissionFullAccess, protocol.EffortMax
			sh := NewShell()
			sh.openThread(st, st.Threads[0].ID)
			show(sh)
			tt := newPhoneTester(t, st, sh)
			mode := protocol.PermissionAutoEdit
			changeThreadSettings(st, sh, nil, protocol.ThreadUpdateParams{PermissionMode: &mode})
			sendOnPhone(t, tt, sh)
			if p := hub.started(t); p.PermissionMode != mode || p.Effort != protocol.EffortMedium {
				t.Fatalf("started with %s and %s", p.PermissionMode, p.Effort)
			}
		})
	}
}

func TestPhoneShowsWhereANewThreadWorks(t *testing.T) {
	for _, tc := range []struct {
		name, project, place string
		branches             protocol.GitBranchesResult
		err                  error
	}{
		{"a repository", "proj-1", "New worktree · Supervised", protocol.GitBranchesResult{Current: "main", Branches: []string{"main"}}, nil},
		{"not known", "proj-1", "New worktree · Supervised", protocol.GitBranchesResult{}, errors.New("timeout")},
		{"no commit", "proj-1", "Current checkout · Supervised", protocol.GitBranchesResult{Current: "main"}, nil},
		{"no Git", "proj-1", "Current checkout · Supervised", protocol.GitBranchesResult{}, errors.New("git for-each-ref (exit 128): fatal: not a git repository")},
		{"a .git that leads nowhere", "proj-1", "Current checkout · Supervised", protocol.GitBranchesResult{}, errors.New("git for-each-ref (exit 128): fatal: gitfile does not point to a valid repository: /p/.git")},
		{"no project", "", "Supervised", protocol.GitBranchesResult{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub, st := newGitHub()
			hub.branches, hub.err = tc.branches, tc.err
			st.Projects[0].Name = strings.Repeat("a long name ", 8)
			sh := NewShell()
			sh.startNewThread(st)
			sh.DraftProjectID = tc.project
			tt := newPhoneTester(t, st, sh)
			tt.Frame()
			i := slices.IndexFunc(tt.AccessAll(), func(a ui.AccessInfo) bool { return strings.HasPrefix(a.Name, "Project and host ") })
			if i < 0 || !strings.HasSuffix(tt.AccessAll()[i].Name, tc.place) {
				t.Errorf("want %q at the end of the line; texts=%q", tc.place, tt.Texts())
			}
			if !tt.HasText(tc.place) {
				t.Errorf("%q doesn't show; texts=%q", tc.place, tt.Texts())
			}
			for _, p := range hub.asked {
				if p.WorktreePath != st.Projects[0].RootPath {
					t.Errorf("asked Git about %+v", p)
				}
			}
		})
	}
}

// Until Git has answered, the phone doesn't know if it can have a worktree.
func TestPhoneKeepsAMessageUntilTheProjectIsChecked(t *testing.T) {
	hub, st := newGitHub()
	sh := NewShell()
	sh.startNewThread(st)
	sh.DraftProjectID = "proj-1"
	tt := newPhoneTester(t, st, sh)
	sh.gitAsked, sh.gitFolder = sh.gitFolder, projectFolder{}
	sendOnPhone(t, tt, sh)
	if len(hub.created) != 0 || sh.DraftText != "Audit the diff" || !tt.HasText("Checking the project… · Supervised") {
		t.Fatalf("%d threads started, draft %q, texts %q", len(hub.created), sh.DraftText, tt.Texts())
	}
	sh.gitAsked = projectFolder{}
	sendOnPhone(t, tt, sh)
	hub.started(t)
}
