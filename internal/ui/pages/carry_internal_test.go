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
	tt := ui.NewTester(func() { shell.RootView(st, routes) }, 1440, 1000)
	t.Cleanup(tt.Close)
	return st, pg, tt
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
		"issue state":     {func() { st.MoveIssues([]string{"i"}, "done") }, func() bool { return st.Issues[0].StateID == "todo" }},
		"automation off":  {func() { as.Toggle(st, "two", false) }, func() bool { return st.Automations[1].Enabled }},
		"automation gone": {func() { as.Delete(st, "one") }, func() bool { return len(st.Automations) == 2 && st.Automations[0].ID == "one" }},
		"issue priority":  {func() { st.SetIssuePriority("i", protocol.IssuePriorityHigh) }, func() bool { return st.Issues[0].Priority == protocol.IssuePriorityLow }},
		"issue label off": {func() { st.ToggleIssueLabel("i", "a") }, func() bool { return slices.Equal(st.Issues[0].LabelIDs, []string{"a"}) }},
		"issue label on":  {func() { st.ToggleIssueLabel("i", "b") }, func() bool { return slices.Equal(st.Issues[0].LabelIDs, []string{"a"}) }},
		"skill":           {func() { st.ToggleSkill("sk") }, func() bool { return st.Skills[0].Enabled }},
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
				as.Save(st, nil) // the second press
			}
			*result.(*protocol.Automation) = protocol.Automation{ID: "new"}
		}
		return nil
	}})
	as = newAutomationsPageState()
	as.EditingID.Set("new")
	as.DraftName.Set("Nightly")
	as.Save(st, nil)
	if creates != 1 || len(st.Automations) != 1 {
		t.Fatalf("created %d times, %d in the list", creates, len(st.Automations))
	}
	// It can be sent once it has come back.
	as.EditingID.Set("new")
	as.DraftName.Set("Weekly")
	as.Save(st, nil)
	if creates != 2 {
		t.Fatalf("created %d times", creates)
	}
	if st.Automations = state.WithNewest(st.Automations, protocol.Automation{ID: "new"}, func(a protocol.Automation) string { return a.ID }); len(st.Automations) != 1 {
		t.Fatalf("what the hub told of first is in the list twice (129): %+v", st.Automations)
	}
}

// The page lists every project's pull requests itself, once, and says why it
// can't, but not for a project that isn't on GitHub (43).
func TestPullsPageListsEveryProject(t *testing.T) {
	asked := map[string]int{}
	broken, brokenWhy := "", "gh: signed out"
	bk := &hookBackend{pulls: func(p protocol.PRListParams) (protocol.PRListResult, error) {
		asked[p.ProjectID]++
		switch p.ProjectID {
		case broken:
			return protocol.PRListResult{}, errors.New(brokenWhy)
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
	// A folder that is gone is told on the page, not at every refresh.
	broken, brokenWhy = "two", protocol.RepoFolderMissing
	if err := tt.Click("Refresh"); err != nil {
		t.Fatal(err)
	}
	frames(tt)
	if !tt.HasText("The folder of Two is missing on the hub's machine.") || lastToast(st).Title != "Pull requests synced" {
		t.Fatalf("toast %+v; %q", lastToast(st), tt.Texts())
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
		case protocol.MethodPRPushCreate:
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
	// Its project may go while one writes, as with its machine disabled.
	pg.Issues.NewProject.Set("gone")
	frames(tt)
	issue.Title = ""
	if err := tt.Click("Create Issue"); err != nil {
		t.Fatal(err)
	}
	if issue.Title != "" || !tt.HasText("Project: Unavailable project") || lastToast(st).Title != "Choose a project" {
		t.Fatalf("made %+v; toast %+v; %q", issue, lastToast(st), tt.Texts())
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
	st.Threads = []protocol.Thread{{ID: "t", Title: "Filed thread", FolderID: "f", Tags: []string{"g"}, ProviderID: "claude", UpdatedAt: time.Now()}}
	st.Navigate(state.Route{Kind: state.RouteThreads})
	pg.Threads.Grouping.Set(2)
	pg.Threads.FolderFilter.Set("f")
	pg.Threads.TagFilter.Set("g")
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

// What one wrote about a pull request stays for the way back to its hub, but
// an approval isn't selected on another hub's.
func TestReviewVerdictStaysOnItsHub(t *testing.T) {
	st, pg, tt := newHookEnv(t, &hookBackend{})
	st.Navigate(state.Route{Kind: state.RoutePulls})
	frames(tt)
	pg.Pulls.Drafts("pr").Review.Set("Looks fine")
	pg.Pulls.Drafts("pr").Event.Set(1)
	st.ResetForHubSwitch()
	st.Navigate(state.Route{Kind: state.RoutePulls})
	frames(tt)
	if d := pg.Pulls.Drafts("pr"); d.Review.Peek() != "Looks fine" || d.Event.Peek() != 0 {
		t.Fatalf("the review has %q and says %d", d.Review.Peek(), d.Event.Peek())
	}
}

// Two hubs can list the same pull request. What is written about it on one isn't
// on the other, and is there again on the way back, also if no page was looked at.
func TestPullDraftsStayOnTheirHub(t *testing.T) {
	for _, look := range []bool{true, false} {
		st, pg, tt := newHookEnv(t, &hookBackend{})
		show := func(id string) {
			st.SwitchToHub(state.HubProfileView{ID: id})
			if id == "A" || look {
				st.Navigate(state.Route{Kind: state.RoutePulls})
			}
			frames(tt)
		}
		show("A")
		pg.Pulls.Drafts("o/r#1").Comment.Set("For A")
		pg.Pulls.NewTitle.Set("A new one")
		show("B")
		if look {
			if c, n := pg.Pulls.Drafts("o/r#1").Comment.Peek(), pg.Pulls.NewTitle.Peek(); c != "" || n != "" {
				t.Fatalf("hub B has %q and %q", c, n)
			}
			pg.Pulls.Drafts("o/r#1").Comment.Set("For B")
		}
		show("A")
		if c, n := pg.Pulls.Drafts("o/r#1").Comment.Peek(), pg.Pulls.NewTitle.Peek(); c != "For A" || n != "A new one" {
			t.Fatalf("back on A, look %v: %q and %q", look, c, n)
		}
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
			t.Cleanup(tt.Close)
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
	ss.startBoatSignIn(st, true)
	if ss.BoatChallenge.Peek() == nil {
		t.Fatalf("no sign-in: %q", ss.BoatOAuthStatusErr.Peek())
	}
	ss.boatOAuthLocalListener = &boatLocalOAuthListener{}
	st.ResetForHubSwitch()
	if ss.boatOAuthLocalListener != nil || ss.BoatChallenge.Peek() != nil {
		t.Fatal("the sign-in goes on")
	}
}

// A client that was saved while the app still asked whether there is one stays.
func TestBoatClientSavedDuringTheQuestion(t *testing.T) {
	ss := newSettingsPageState()
	st := state.NewAppState(nil)
	st.Backend = &hookBackend{call: func(method string, _, _ any) error {
		if method == protocol.MethodSandboxOAuthStatus { // answers "none" after the save
			ss.saveBoat(st, protocol.SandboxSetCredentialsParams{ProviderID: boatID, Extra: map[string]string{"oauth_client_id": "c"}}, func(error) {})
		}
		return nil
	}}
	ss.askBoatClient(st)
	if !ss.boatClient.Peek() {
		t.Fatal("the older answer won")
	}
}

// The browser opens by itself only while the account is on screen: who has left
// it finds the link there.
func TestBoatOpensNoBrowserAfterItIsLeft(t *testing.T) {
	for _, leaves := range []bool{false, true} {
		st := state.NewAppState(&hookBackend{call: func(_ string, _, result any) error {
			if r, ok := result.(*protocol.SandboxOAuthStatusResult); ok {
				r.ClientConfigured, r.FlowID, r.AuthURL = true, 1, "https://boat.dev/authorize"
			}
			return nil
		}})
		ss := newSettingsPageState()
		ss.boatOAuthEpoch = st.HubEpoch()
		open := ui.NewSignal(true)
		tt := ui.NewTester(func() {
			ui.Button("The answer comes").OnClick(func() { ss.startBoatSignIn(st, true) })
			ui.Show(open.Get, func() {
				ss.renderBoatAccount(st, func() protocol.SandboxCredentialStatus { return protocol.SandboxCredentialStatus{} })
			})
		}, 432, 400)
		t.Cleanup(tt.Close)
		tt.Frame()
		open.Set(!leaves)
		tt.Frame()
		if err := tt.Click("The answer comes"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if n := len(tt.OpenedURLs()); (n == 0) != leaves || ss.BoatChallenge.Peek() == nil {
			t.Errorf("left %v: opened %d, sign-in %v", leaves, n, ss.BoatChallenge.Peek())
		}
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

// The menus of an issue are off while the hub has yet to answer to their last
// choice: a second one would do nothing.
// Archive leaves the issue selected that it skips, as its last change is
// unanswered.
func TestSkippedIssuesStaySelected(t *testing.T) {
	bk := &hookBackend{}
	st, pg, tt := newHookEnv(t, bk)
	st.IssueStates = []protocol.IssueState{{ID: "todo", Name: "Todo"}, {ID: "no", Name: "Canceled", Category: protocol.IssueCategoryCanceled}}
	st.Issues = []protocol.Issue{{ID: "i", Title: "One", StateID: "no"}, {ID: "j", Title: "Two", StateID: "todo"}}
	st.Navigate(state.Route{Kind: state.RouteIssues})
	pg.Issues.SetViewMode(0)
	pg.Issues.Selected.Add("i")
	pg.Issues.Selected.Add("j")
	st.Touch(state.DomainData)
	tt.Frame()
	bk.call = func(string, any, any) error {
		bk.call = func(string, any, any) error { return nil }
		tt.Frame()
		if err := tt.Click("Archive"); err != nil {
			t.Fatal(err)
		}
		return nil
	}
	st.MoveIssue("i", "todo")
	if !pg.Issues.Selected.PeekHas("i") || pg.Issues.Selected.PeekHas("j") || st.FindIssue("j").StateID != "no" {
		t.Errorf("i selected %v, j %v; issues %+v", pg.Issues.Selected.PeekHas("i"), pg.Issues.Selected.PeekHas("j"), st.Issues)
	}
}

// An issue that leaves the filtered list while the question is open isn't
// deleted.
func TestDeleteLeavesIssuesThatChanged(t *testing.T) {
	var deleted []string
	bk := &hookBackend{call: func(method string, params, _ any) error {
		if method == protocol.MethodIssueDelete {
			deleted = append(deleted, params.(protocol.IDParams).ID)
		}
		return nil
	}}
	st, pg, tt := newHookEnv(t, bk)
	st.IssueStates = []protocol.IssueState{{ID: "todo", Name: "Todo"}, {ID: "doing", Name: "Doing"}}
	list := func(second string) []protocol.Issue {
		return []protocol.Issue{{ID: "i", Title: "One", StateID: "todo"}, {ID: "j", Title: "Two", StateID: second}, {ID: "k", Title: "Three", StateID: "todo"}}
	}
	st.Issues = list("todo")
	st.Navigate(state.Route{Kind: state.RouteIssues})
	pg.Issues.SetViewMode(0)
	pg.Issues.StateFilter.Set("todo")
	pg.Issues.Selected.Add("i")
	pg.Issues.Selected.Add("j")
	st.Touch(state.DomainData)
	tt.Frame()
	if err := tt.Click("Delete"); err != nil {
		t.Fatal(err)
	}
	st.SetIssues(list("doing"))
	pg.Issues.Selected.Add("k") // It wasn't asked about.
	st.Touch(state.DomainData)
	tt.Frame()
	st.Modal.OnConfirm()
	if !slices.Equal(deleted, []string{"i"}) || !slices.ContainsFunc(st.Toasts, func(tc state.Toast) bool { return tc.Title == "Not deleted: 1 issue" }) {
		t.Errorf("deleted %q, toasts %+v", deleted, st.Toasts)
	}
}

// The answer to a relation of one issue leaves alone what is picked for another.
func TestRelationTargetIsOfOneIssue(t *testing.T) {
	bk := &hookBackend{}
	st, pg, tt := newHookEnv(t, bk)
	st.IssueStates = []protocol.IssueState{{ID: "todo", Name: "Todo"}}
	st.Issues = []protocol.Issue{{ID: "a", Title: "A", StateID: "todo"}, {ID: "b", Title: "B", StateID: "todo"}, {ID: "c", Title: "C", StateID: "todo"}}
	st.Navigate(state.Route{Kind: state.RouteIssues})
	pg.Issues.SelectedIssueID.Set("a")
	st.Touch(state.DomainData)
	tt.Frame()
	target := func(id string) *ui.Signal[string] { return pg.Issues.Drafts(st, id).Target }
	kind := func(id string) *ui.Signal[protocol.IssueRelationKind] { return pg.Issues.Drafts(st, id).Kind }
	target("a").Set("b")
	kind("a").Set(protocol.IssueRelationBlocks)
	bk.call = func(method string, _, _ any) error {
		if method == protocol.MethodIssueRelationAdd {
			pg.Issues.SelectedIssueID.Set("c")
			target("c").Set("b")
			kind("c").Set(protocol.IssueRelationDuplicate)
			tt.Frame()
		}
		return nil
	}
	tt.Frame()
	if err := tt.Click("Add Relation"); err != nil {
		t.Fatal(err)
	}
	if target("a").Peek() != "" || target("c").Peek() != "b" {
		t.Errorf("picked for a: %q, for c: %q", target("a").Peek(), target("c").Peek())
	}
	if kind("a").Peek() != protocol.IssueRelationBlocks {
		t.Errorf("the kind chosen for c is a's too: %q", kind("a").Peek())
	}

	// With another kind it is another relation, which isn't added yet.
	bk.call = func(method string, _, _ any) error {
		if method == protocol.MethodIssueRelationAdd {
			kind("c").Set(protocol.IssueRelationBlockedBy)
		}
		return nil
	}
	tt.Frame()
	if err := tt.Click("Add Relation"); err != nil {
		t.Fatal(err)
	}
	if target("c").Peek() != "b" {
		t.Error("the answer cleared a relation that was changed while it was on its way")
	}
}

func TestIssueStartsThreadForItsProject(t *testing.T) {
	st, pg, tt := newHookEnv(t, &hookBackend{})
	st.IssueStates = []protocol.IssueState{{ID: "todo", Name: "Todo"}}
	st.Issues = []protocol.Issue{{ID: "a", Title: "A", StateID: "todo", ProjectID: "two"}}
	st.Navigate(state.Route{Kind: state.RouteIssues})
	pg.Issues.SelectedIssueID.Set("a")
	st.Touch(state.DomainData)
	tt.Frame()
	if err := tt.Click("Start Thread"); err != nil {
		t.Fatal(err)
	}
	if r := st.ActiveRoute(); r.Kind != state.RouteNew || r.Project != "two" {
		t.Errorf("went to %+v", r)
	}
}

func TestIssueMenusAreOffWhileSaving(t *testing.T) {
	bk := &hookBackend{}
	st, pg, tt := newHookEnv(t, bk)
	st.IssueStates = []protocol.IssueState{{ID: "todo", Name: "Todo"}, {ID: "done", Name: "Done"}}
	st.IssueLabels = []protocol.IssueLabel{{ID: "a", Name: "Bug"}}
	st.Issues = []protocol.Issue{{ID: "i", Title: "Fix it", StateID: "todo"}}
	st.Navigate(state.Route{Kind: state.RouteIssues})
	pg.Issues.SelectedIssueID.Set("i")
	st.Touch(state.DomainData)
	tt.Frame()
	off := func(name string) bool {
		t.Helper()
		tt.Frame()
		a, ok := tt.AccessByRole(ui.RoleMenuButton, name)
		if !ok {
			t.Fatalf("no menu %q; texts %q", name, tt.Texts())
		}
		return a.Disabled
	}
	for name, change := range map[string]func(){
		"State: Done":    func() { st.MoveIssue("i", "done") },
		"Priority: High": func() { st.SetIssuePriority("i", protocol.IssuePriorityHigh) },
		"Labels":         func() { st.ToggleIssueLabel("i", "a") },
	} {
		asked := false
		bk.call = func(string, any, any) error {
			if asked = true; !off(name) {
				t.Errorf("%s is on while it saves", name)
			}
			return nil
		}
		change()
		if !asked || off(name) {
			t.Errorf("%s: asked %v, and off after the answer", name, asked)
		}
	}
}

// The hub gives a thread the IDs of its tags, and the row says their names, also
// once a tag is renamed.
func TestThreadRowNamesItsTags(t *testing.T) {
	st, _, tt := newHookEnv(t, &hookBackend{})
	st.Tags = []protocol.Tag{{ID: "tag_1", Name: "Release"}, {ID: "tag_2", Name: "Later"}, {ID: "tag_3", Name: "Phone"}}
	st.Threads = []protocol.Thread{{ID: "t", Title: "Ship it", Tags: []string{"tag_1", "tag_gone", "tag_2", "tag_3"}, UpdatedAt: time.Now()}}
	st.Navigate(state.Route{Kind: state.RouteThreads})
	frames(tt)
	if !tt.HasText("Release") || !tt.HasText("Later") || !tt.HasText("+1") || tt.HasText("tag_1") || tt.HasText("tag_gone") {
		t.Fatalf("texts: %q", tt.Texts())
	}
	st.Tags[0].Name = "Shipping"
	st.Touch(state.DomainData)
	frames(tt)
	if !tt.HasText("Shipping") || tt.HasText("Release") {
		t.Fatalf("after renaming: %q", tt.Texts())
	}
}

func TestThreadRowLeavesOutAFolderThatIsNotListed(t *testing.T) {
	st, _, tt := newHookEnv(t, &hookBackend{})
	st.Folders = []protocol.Folder{{ID: "fld_1", Name: "Work"}}
	st.Threads = []protocol.Thread{{ID: "a", Title: "Filed", FolderID: "fld_1", UpdatedAt: time.Now()}, {ID: "b", Title: "Lost", FolderID: "fld_gone", UpdatedAt: time.Now()}}
	st.Navigate(state.Route{Kind: state.RouteThreads})
	frames(tt)
	if !tt.HasText("· Work") || tt.HasText("fld_") {
		t.Fatalf("texts: %q", tt.Texts())
	}
}
