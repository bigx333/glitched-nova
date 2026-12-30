package pages

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/pulls"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

// hookBackend answers calls with a function, and refuses all others.
type hookBackend struct {
	state.BaseBackend
	call  func(method string, params, result any) error
	pulls func(protocol.PRListParams) (protocol.PRListResult, error)
}

var errNo = errors.New("the hub said no")

func (b *hookBackend) Call(_ context.Context, method string, params, result any) error {
	if b.call == nil {
		return errNo
	}
	return b.call(method, params, result)
}

func (b *hookBackend) ListPulls(_ context.Context, p protocol.PRListParams) (protocol.PRListResult, error) {
	if b.pulls == nil {
		return protocol.PRListResult{}, errNo
	}
	return b.pulls(p)
}

func newHookEnv(t *testing.T, bk *hookBackend) (*state.AppState, *Pages, *ui.Tester) {
	t.Helper()
	st := state.NewAppState(bk)
	st.Sound.SetMuted(true)
	pg := NewPages()
	routes := pg.RouteRenderer()
	return st, pg, ui.NewTester(func() { shell.RootView(st, routes) }, 1440, 1000)
}

func frames(tt *ui.Tester) {
	for range 3 {
		tt.Frame()
	}
}

func lastToast(st *state.AppState) state.Toast {
	if len(st.Toasts) == 0 {
		return state.Toast{}
	}
	return st.Toasts[len(st.Toasts)-1]
}

// What the hub refuses goes back to what it was, and says so (23).
func TestWhatTheHubRefusesGoesBack(t *testing.T) {
	st := state.NewAppState(&hookBackend{})
	st.Issues = []protocol.Issue{{ID: "i", Code: "NOVA-1", StateID: "todo", Priority: protocol.IssuePriorityLow, LabelIDs: []string{"a"}}}
	st.Automations = []protocol.Automation{{ID: "one"}, {ID: "two", Enabled: true}}
	st.Skills = []protocol.Skill{{ID: "sk", Enabled: true}}
	st.IssueStates = []protocol.IssueState{{ID: "x"}, {ID: "y"}}
	as := newAutomationsPageState()
	ps := newPullsPageState()
	ps.DiffFiles["pr"] = []protocol.PullDiffFile{{Path: "a.go"}}

	for name, step := range map[string]struct {
		do func()
		ok func() bool
	}{
		"issue state":     {func() { moveIssueToState(st, "i", "done", "Done") }, func() bool { return st.Issues[0].StateID == "todo" }},
		"automation off":  {func() { toggleAutomation(st, &as, "two", false) }, func() bool { return st.Automations[1].Enabled }},
		"automation gone": {func() { deleteAutomation(st, &as, "one") }, func() bool { return len(st.Automations) == 2 && st.Automations[0].ID == "one" }},
		"issue priority":  {func() { setIssuePriority(st, "i", protocol.IssuePriorityHigh) }, func() bool { return st.Issues[0].Priority == protocol.IssuePriorityLow }},
		"issue label off": {func() { toggleIssueLabel(st, "i", "a") }, func() bool { return slices.Equal(st.Issues[0].LabelIDs, []string{"a"}) }},
		"issue label on":  {func() { toggleIssueLabel(st, "i", "b") }, func() bool { return slices.Equal(st.Issues[0].LabelIDs, []string{"a"}) }},
		"skill":           {func() { toggleSkill(st, "sk") }, func() bool { return st.Skills[0].Enabled }},
		"viewed file":     {func() { ps.ToggleViewed(st, "pr", "a.go") }, func() bool { return !ps.DiffFiles["pr"][0].Viewed }},
		"order of states": {func() { swapIssueStates(st, 0, 1) }, func() bool { return st.IssueStates[0].ID == "x" }},
	} {
		st.Toasts = nil
		step.do()
		if !step.ok() {
			t.Errorf("%s: stays as if the hub had taken it", name)
		}
		if lastToast(st).Body != errNo.Error() {
			t.Errorf("%s: nothing says that it failed: %+v", name, st.Toasts)
		}
	}
}

// Threads that the hub refuses to change stay as they were, and are counted
// (23).
func TestThreadsTheHubRefusesStay(t *testing.T) {
	st := state.NewAppState(&hookBackend{})
	st.Threads = []protocol.Thread{{ID: "a"}, {ID: "b"}}
	said := 0
	threadChange{
		change: func(th *protocol.Thread) { th.Archived = true },
		undo: func(cur *protocol.Thread, tried, was protocol.Thread) {
			back(&cur.Archived, tried.Archived, was.Archived)
		},
		call: func(_ context.Context, id string) error {
			if id == "b" {
				return errNo
			}
			return nil
		},
		done:   func(n int) { said = n },
		failed: "Not archived",
	}.run(st, []string{"a", "b"})
	if !st.Threads[0].Archived || st.Threads[1].Archived || said != 1 {
		t.Fatalf("threads %+v, said %d", st.Threads, said)
	}
	if got := lastToast(st).Title; got != "Not archived: 1 of 2 threads" {
		t.Fatalf("toast %q", got)
	}
}

// The Threads page itself keeps a thread it couldn't delete (23).
func TestThreadThatCannotBeDeletedStays(t *testing.T) {
	st, pg, tt := newHookEnv(t, &hookBackend{})
	st.Threads = []protocol.Thread{{ID: "a", Title: "Keep me", UpdatedAt: time.Now()}}
	st.Navigate(state.Route{Kind: state.RouteThreads})
	pg.Threads.Selected.Add("a")
	frames(tt)
	if err := tt.Click("Delete"); err != nil {
		t.Fatal(err)
	}
	st.Modal.OnConfirm()
	if len(st.Threads) != 1 || lastToast(st).Title != "Not deleted: 1 of 1 threads" {
		t.Fatalf("threads %+v, toast %+v", st.Threads, lastToast(st))
	}
}

// What is on its way isn't sent again (29).
func TestWhatIsOnItsWayIsNotSentAgain(t *testing.T) {
	var as automationsPageState
	var st *state.AppState
	creates := 0
	st = state.NewAppState(&hookBackend{call: func(method string, _, result any) error {
		if method == protocol.MethodAutomationCreate {
			if creates++; creates < 3 {
				saveAutomationDraft(st, &as) // the second press
			}
			*result.(*protocol.Automation) = protocol.Automation{ID: "new"}
		}
		return nil
	}})
	as = newAutomationsPageState()
	as.EditingID.Set("new")
	as.DraftName.Set("Nightly")
	saveAutomationDraft(st, &as)
	if creates != 1 || len(st.Automations) != 1 {
		t.Fatalf("created %d times, %d in the list", creates, len(st.Automations))
	}
	// It can be sent once it has come back.
	as.EditingID.Set("new")
	as.DraftName.Set("Weekly")
	saveAutomationDraft(st, &as)
	if creates != 2 {
		t.Fatalf("created %d times", creates)
	}
	if st.Automations = withNewest(st.Automations, protocol.Automation{ID: "new"}, func(a protocol.Automation) string { return a.ID }); len(st.Automations) != 1 {
		t.Fatalf("what the hub told of first is in the list twice (129): %+v", st.Automations)
	}
}

// The page lists every project's pull requests itself, once, and says why it
// can't, but not for a project that isn't on GitHub (43).
func TestPullsPageListsEveryProject(t *testing.T) {
	asked := map[string]int{}
	broken := ""
	bk := &hookBackend{pulls: func(p protocol.PRListParams) (protocol.PRListResult, error) {
		asked[p.ProjectID]++
		switch p.ProjectID {
		case broken:
			return protocol.PRListResult{}, errors.New("gh: signed out")
		case "plain":
			return protocol.PRListResult{}, protocol.NewRPCError(protocol.ErrCodeUnavailable, "gh: no GitHub repository here", false)
		}
		return protocol.PRListResult{Pulls: []protocol.PullRequest{{ID: "o/" + p.ProjectID + "#1", RepoFullName: "o/" + p.ProjectID, Number: 1, Title: "From " + p.ProjectID, State: protocol.PullStateOpen}}}, nil
	}}
	st, _, tt := newHookEnv(t, bk)
	st.Projects = []protocol.Project{{ID: "one", Name: "One", RootPath: "/one"}, {ID: "plain", Name: "Plain", RootPath: "/plain"}, {ID: "none", Name: "None"}}
	st.Navigate(state.Route{Kind: state.RoutePulls})
	frames(tt)
	if !tt.HasText("From one") || asked["one"] != 1 || asked["none"] != 0 {
		t.Fatalf("asked %v; %q", asked, tt.Texts())
	}
	// One that was just added has its own loaded, the others stay.
	st.Projects = append(st.Projects, protocol.Project{ID: "two", Name: "Two", RootPath: "/two"})
	st.Touch(state.DomainData)
	frames(tt)
	if !tt.HasText("From two") || !tt.HasText("From one") || asked["one"] != 1 {
		t.Fatalf("asked %v; %q", asked, tt.Texts())
	}
	// Refresh asks about all, and keeps those of one that failed.
	broken = "one"
	if err := tt.Click("Refresh"); err != nil {
		t.Fatal(err)
	}
	frames(tt)
	if asked["one"] != 2 || asked["two"] != 2 || !tt.HasText("From one") {
		t.Fatalf("asked %v; %q", asked, tt.Texts())
	}
	if body := lastToast(st).Body; !strings.Contains(body, "One: gh: signed out") || strings.Contains(body, "Plain") {
		t.Fatalf("toast %q", body)
	}
	// A pull request that an agent opens is listed without Refresh (124).
	broken = ""
	st.Threads = []protocol.Thread{{ID: "t", ProjectID: "two"}}
	st.ApplyHint(protocol.HintEvent{Seq: 9, Table: protocol.TablePullRequests, Op: protocol.HintInsert, Scopes: protocol.HintScopes{ThreadID: "t"}})
	frames(tt)
	if asked["two"] != 3 {
		t.Fatalf("asked %v", asked)
	}
}

// Something new is for the project one is in, and the dialog says and
// changes which (44, 170).
func TestSomethingNewIsForAChosenProject(t *testing.T) {
	var issue protocol.IssueCreateParams
	var pull protocol.PRCreateParams
	bk := &hookBackend{call: func(method string, params, _ any) error {
		switch method {
		case protocol.MethodIssueCreate:
			issue = params.(protocol.IssueCreateParams)
		case protocol.MethodPRCreate:
			pull = params.(protocol.PRCreateParams)
		}
		return errNo
	}}
	st, pg, tt := newHookEnv(t, bk)
	st.Hosts = []protocol.Host{{ID: "box", Name: "Box"}}
	st.Projects = []protocol.Project{{ID: "one", Name: "One", RootPath: "/one"}, {ID: "two", Name: "Two", RootPath: "/two", DefaultBranch: "trunk"}, {ID: "far", Name: "Far", HostID: "box", RootPath: "/far"}}
	st.Threads = []protocol.Thread{{ID: "t", ProjectID: "two"}}
	st.LastThreadID = "t"

	st.Navigate(state.Route{Kind: state.RouteIssues})
	frames(tt)
	pg.Issues.NewModalOpen.Set(true)
	pg.Issues.NewTitle.Set("Broken")
	frames(tt)
	if err := tt.Click("Create Issue"); err != nil {
		t.Fatal(err)
	}
	if issue.ProjectID != "two" || !tt.HasText("Project: Two") {
		t.Fatalf("the issue is for %q; %q", issue.ProjectID, tt.Texts())
	}
	pg.Issues.NewProject.Set("")
	if err := tt.Click("Create Issue"); err != nil {
		t.Fatal(err)
	}
	if issue.ProjectID != "" {
		t.Fatalf("the issue is for %q, not for none", issue.ProjectID)
	}
	pg.Issues.NewModalOpen.Set(false)

	st.Navigate(state.Route{Kind: state.RoutePulls})
	frames(tt)
	pg.Pulls.NewModalOpen.Set(true)
	pg.Pulls.NewTitle.Set("Fix")
	frames(tt)
	if err := tt.Click("Create PR"); err != nil {
		t.Fatal(err)
	}
	if pull.RepoPath != "/two" || pull.BaseBranch != "trunk" {
		t.Fatalf("the pull request is from %q onto %q", pull.RepoPath, pull.BaseBranch)
	}
	pg.Pulls.ChooseNewProject(st, "one")
	if got := pg.Pulls.NewBase.Peek(); got != "main" {
		t.Fatalf("base %q", got)
	}
	pg.Pulls.NewBase.Set("release")
	pg.Pulls.ChooseNewProject(st, "two")
	if got := pg.Pulls.NewBase.Peek(); got != "release" {
		t.Fatalf("what was typed became %q", got)
	}
	if pulls.NoPullsFrom(st, st.Projects[2]) == "" {
		t.Fatal("a project on another machine can be chosen")
	}
}

// Comments and runs follow the hub, and a load that failed says so and is
// tried again (124).
func TestCommentsAndRunsFollowTheHub(t *testing.T) {
	comments, runs, fail := 1, 1, false
	bk := &hookBackend{call: func(method string, _, result any) error {
		switch method {
		case protocol.MethodIssueComments:
			if fail {
				return errNo
			}
			res := result.(*protocol.IssueCommentsResult)
			for i := range comments {
				res.Comments = append(res.Comments, protocol.IssueComment{ID: fmt.Sprint(i), Author: "ann", Body: fmt.Sprintf("remark %d", i)})
			}
			return nil
		case protocol.MethodAutomationRuns:
			res := result.(*protocol.AutomationRunsResult)
			res.Runs = make([]protocol.AutomationRun, runs)
			return nil
		}
		return errNo
	}}
	st, pg, tt := newHookEnv(t, bk)
	st.Issues = []protocol.Issue{{ID: "i", Code: "NOVA-1", Title: "One"}, {ID: "j", Code: "NOVA-2", Title: "Two"}}
	st.Automations = []protocol.Automation{{ID: "a", Name: "Nightly"}}
	st.Navigate(state.Route{Kind: state.RouteIssueDetail, ID: "i"})
	frames(tt)
	if len(pg.Issues.Comments["i"]) != 1 {
		t.Fatalf("comments %+v", pg.Issues.Comments)
	}
	comments = 2
	st.ApplyHint(protocol.HintEvent{Seq: 5, Table: protocol.TableIssueComments})
	frames(tt)
	if len(pg.Issues.Comments["i"]) != 2 {
		t.Fatal("a comment that came since doesn't show")
	}
	fail = true
	pg.Issues.SelectedIssueID.Set("j")
	frames(tt)
	if !tt.HasText("Couldn't load the comments: " + errNo.Error()) {
		t.Fatalf("nothing says that the comments failed: %q", tt.Texts())
	}
	fail = false
	st.NoteEventStreamStarted()
	frames(tt)
	if len(pg.Issues.Comments["j"]) != 2 {
		t.Fatal("the comments aren't tried again")
	}

	st.Navigate(state.Route{Kind: state.RouteAutomationDetail, ID: "a"})
	frames(tt)
	runs = 3
	st.ApplyHint(protocol.HintEvent{Seq: 6, Table: protocol.TableAutomationRuns})
	frames(tt)
	if len(st.AutomationRuns["a"]) != 3 {
		t.Fatalf("runs %+v", st.AutomationRuns)
	}
}

// A link leads to its issue again after another was opened, and to its
// automation after it was closed (127).
func TestLinkLeadsThereAgain(t *testing.T) {
	st, pg, tt := newHookEnv(t, &hookBackend{})
	st.IssueStates = []protocol.IssueState{{ID: "s", Name: "Todo"}}
	st.Issues = []protocol.Issue{{ID: "i", StateID: "s", Code: "NOVA-1", Title: "One"}, {ID: "j", StateID: "s", Code: "NOVA-2", Title: "Two"}}
	st.Automations = []protocol.Automation{{ID: "a", Name: "Nightly"}}
	link := state.Route{Kind: state.RouteIssueDetail, ID: "i"}
	st.Navigate(link)
	frames(tt)
	if err := tt.Click("NOVA-2 Two"); err != nil {
		t.Fatal(err)
	}
	frames(tt)
	if got := st.ActiveRoute().ID; got != "j" || pg.Issues.SelectedIssueID.Peek() != "j" {
		t.Fatalf("the tab is at %q", got)
	}
	st.Navigate(link)
	frames(tt)
	if got := pg.Issues.SelectedIssueID.Peek(); got != "i" {
		t.Fatalf("the link shows %q", got)
	}
	st.Navigate(state.Route{Kind: state.RouteAutomationDetail, ID: "a"})
	frames(tt)
	if err := tt.Click("Close editor"); err != nil {
		t.Fatal(err)
	}
	frames(tt)
	if got := st.ActiveRoute().Kind; got != state.RouteAutomations {
		t.Fatalf("the tab is still at %q", got)
	}
}

// Threads of a folder that is gone are unfiled, a filter goes with what it
// filters by, and all of them with the hub (128).
func TestFiltersGoWithWhatTheyFilterBy(t *testing.T) {
	st, pg, tt := newHookEnv(t, &hookBackend{})
	st.Folders = []protocol.Folder{{ID: "f", Name: "Work"}}
	st.Tags = []protocol.Tag{{ID: "g", Name: "ui"}}
	st.Threads = []protocol.Thread{{ID: "t", Title: "Filed thread", FolderID: "f", Tags: []string{"ui"}, ProviderID: "claude", UpdatedAt: time.Now()}}
	st.Navigate(state.Route{Kind: state.RouteThreads})
	pg.Threads.Grouping.Set(2)
	pg.Threads.FolderFilter.Set("f")
	pg.Threads.TagFilter.Set("ui")
	frames(tt)
	st.Folders, st.Tags = nil, nil
	st.Touch(state.DomainData)
	frames(tt)
	if pg.Threads.FolderFilter.Peek() != "" || pg.Threads.TagFilter.Peek() != "" {
		t.Fatal("a filter outlives what it filters by")
	}
	if !tt.HasText("Filed thread") || !tt.HasText("Unfiled") {
		t.Fatalf("the thread is gone with its folder: %q", tt.Texts())
	}
	pg.Threads.Provider.Set("claude")
	pg.Issues.Search.Set("words")
	st.ResetForHubSwitch()
	st.Navigate(state.Route{Kind: state.RouteThreads})
	frames(tt)
	if pg.Threads.Provider.Peek() != "" || pg.Issues.Search.Peek() != "" {
		t.Fatal("another hub has the filters of the last one")
	}
}

// What was typed in the settings for one hub can't be saved on the next, also
// when the page stays open during the switch.
func TestSettingsDraftsGoWithTheHub(t *testing.T) {
	for _, open := range []bool{true, false} {
		t.Run(fmt.Sprintf("open=%t", open), func(t *testing.T) {
			st, pg := state.NewAppState(&hookBackend{}), NewPages()
			shown := ui.NewSignal(true)
			tt := ui.NewTester(func() {
				ui.Show(shown.Get, func() { pg.RenderSettings(st, "appearance") })
			}, 1000, 1400)
			frames(tt)
			old := pg.Settings
			old.CustomThemeOpen.Set(true)
			old.CustomThemeName.Set("Half a theme")
			old.CaptainPromptDraft.Set("Half a prompt")
			st.Sidebar.SettingsSearch = "theme"
			frames(tt)
			if pg.Settings != old || !tt.HasText("Custom Theme") {
				t.Fatalf("the form is not open: %q", tt.Texts())
			}
			shown.Set(open)
			frames(tt)

			st.ResetForHubSwitch()
			frames(tt)
			shown.Set(true)
			frames(tt)
			if st.Sidebar.SettingsSearch != "" {
				t.Fatal("the search of the last hub filters the settings of the next")
			}
			ss := pg.Settings
			if name := ss.CustomThemeName.Peek(); name == "Half a theme" || ss.CustomThemeOpen.Peek() || ss.CaptainPromptDraft.Peek() != "" {
				t.Fatalf("the next hub has the drafts of the last one: theme %q", name)
			}
			ss.CustomThemeOpen.Set(true)
			frames(tt)
			if !tt.HasText("Custom Theme") {
				t.Fatal("the page shows the settings of the last hub")
			}
			if n := len(tt.Untracked()) + len(tt.StaticEffects()) + len(tt.OwnedWrites()); n != 0 {
				t.Fatalf("reactive warnings: %v %v %v", tt.Untracked(), tt.StaticEffects(), tt.OwnedWrites())
			}
		})
	}
}

// switchingBackend is of a hub that the user leaves while it answers. Only calls
// bound to it when they were made count: others can reach the next hub.
type switchingBackend struct {
	state.BaseBackend
	st             *state.AppState
	pinned         bool
	bound, unbound *[]string
}

func (b switchingBackend) PinHub(state.HubProfileView) state.Backend {
	b.pinned = true
	return b
}

func (b switchingBackend) note(method string) {
	to := b.unbound
	if b.pinned {
		to = b.bound
	}
	if *to = append(*to, method); len(*b.bound)+len(*b.unbound) == 1 {
		b.st.ResetForHubSwitch()
	}
}

func (b switchingBackend) Call(_ context.Context, method string, _, result any) error {
	b.note(method)
	switch r := result.(type) {
	case *protocol.PoolStatus:
		r.Accounts = []protocol.PoolAccountSummary{{ID: "old"}}
	case *protocol.ProviderListResult:
		r.Providers = []protocol.ProviderInfo{{ID: "old"}}
	case *protocol.SandboxProvidersResult:
		r.Providers = []protocol.SandboxProviderInfo{{ID: "old"}}
	}
	return nil
}

func (b switchingBackend) GetUsageSummary(context.Context, protocol.UsageSummaryParams) (protocol.UsageSummary, error) {
	b.note("usage")
	return protocol.UsageSummary{}, nil
}

// What the settings ask of a hub never goes to the next one, and an answer that
// comes after the switch changes nothing there.
func TestSettingsCallsStayWithTheirHub(t *testing.T) {
	for name, ask := range map[string]func(*state.AppState, *settingsPageState){
		"key": func(st *state.AppState, ss *settingsPageState) {
			ss.Pool.APIKey.Set("secret")
			poolSaveAPIKey(st, &ss.Pool)
		},
		"pool":      func(st *state.AppState, _ *settingsPageState) { refreshPoolStatus(st, nil) },
		"providers": func(st *state.AppState, _ *settingsPageState) { refreshProvidersAndModels(st, nil) },
		"usage":     func(st *state.AppState, ss *settingsPageState) { fetchUsageSummary(st, ss, true) },
		"machines":  func(st *state.AppState, ss *settingsPageState) { fetchMachinesAndSandboxes(st, ss, true) },
		"import":    func(st *state.AppState, ss *settingsPageState) { scanImportCandidates(st, ss, true) },
		"rift":      func(st *state.AppState, ss *settingsPageState) { recheckRiftCLI(st, ss) },
	} {
		t.Run(name, func(t *testing.T) {
			var bound, unbound []string
			st := state.NewAppState(nil)
			st.Backend = switchingBackend{st: st, bound: &bound, unbound: &unbound}
			ask(st, newSettingsPageState())
			if len(bound) != 1 || len(unbound) != 0 {
				t.Errorf("calls bound to the hub: %v, others: %v", bound, unbound)
			}
			if st.PoolStatus != nil || st.Usage != nil || len(st.Providers)+len(st.SandboxProviders)+len(st.Toasts) != 0 {
				t.Errorf("the next hub shows what came late: pool %v, usage %v, providers %v %v, toasts %v",
					st.PoolStatus, st.Usage, st.Providers, st.SandboxProviders, st.Toasts)
			}
		})
	}
}

// A Boat sign-in ends with a switch of the hub, though no page is open.
func TestBoatSignInEndsWithTheHub(t *testing.T) {
	st := state.NewAppState(&hookBackend{call: func(_ string, _, result any) error {
		if r, ok := result.(*protocol.SandboxOAuthStatusResult); ok {
			r.FlowID, r.AuthURL, r.UserCode = 1, "https://boat.dev/sign-in", "012345"
		}
		return nil
	}})
	ss := newSettingsPageState()
	ss.boatOAuthEpoch = st.HubEpoch()
	ss.startBoatSignIn(st, &sandboxCredDraft{BaseURL: ui.NewSignal(""), Org: ui.NewSignal("")}, true)
	if ss.BoatChallenge.Peek() == nil {
		t.Fatalf("no sign-in: %q", ss.BoatOAuthStatusErr.Peek())
	}
	ss.boatOAuthLocalListener = &boatLocalOAuthListener{}
	st.ResetForHubSwitch()
	if ss.boatOAuthLocalListener != nil || ss.BoatChallenge.Peek() != nil {
		t.Fatal("the sign-in goes on")
	}
}

// A diff that can't be refreshed says so, and stays (172).
func TestDiffThatCannotBeRefreshedSaysSo(t *testing.T) {
	st := state.NewAppState(&hookBackend{})
	ps := newPullsPageState()
	ps.DiffFiles["pr"] = []protocol.PullDiffFile{{Path: "a.go"}}
	ps.FetchDiff(st, protocol.PullRequest{ID: "pr", Number: 1}, true)
	if len(ps.DiffFiles["pr"]) != 1 || lastToast(st).Title != "The diff was not refreshed" {
		t.Fatalf("files %+v, toast %+v", ps.DiffFiles, lastToast(st))
	}
}

// deadlineBackend notes how long each call may take.
type deadlineBackend struct {
	state.BaseBackend
	left map[string]time.Duration
}

func newDeadlineBackend() *deadlineBackend {
	return &deadlineBackend{left: map[string]time.Duration{}}
}

func (b *deadlineBackend) Call(ctx context.Context, method string, _, result any) error {
	if at, ok := ctx.Deadline(); ok {
		b.left[method] = time.Until(at)
	}
	if res, ok := result.(*protocol.ImportScanResult); ok {
		res.Candidates = []protocol.ImportCandidate{{ID: "c", Title: "Old session"}}
	}
	return nil
}
