package pages

import (
	"context"
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// While the hub turns the sync on or off, nothing looks like a way back.
func TestIssueSyncWhileTheHubWorks(t *testing.T) {
	st, pg, tt := newHookEnv(t, &hookBackend{})
	st.Projects = []protocol.Project{{ID: "p1", Name: "Alpha", RootPath: "/alpha"}}
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "projects"})
	pg.Settings.SelectedProjectID.Set("p1")
	f := pg.Settings.issueSync
	f.project.Set("p1")
	f.offer = &protocol.GitHubSyncOffer{Repo: "o/r", RepoID: 5, Private: true, Account: "ann"}
	f.bump()
	frames(tt)
	if !tt.HasText("Cancel") || !tt.HasText("Existing ones too") {
		t.Fatalf("no form: %q", tt.Texts())
	}
	f.busy = true
	f.bump()
	frames(tt)
	if tt.HasText("Cancel") || tt.HasText("Existing ones too") {
		t.Fatal("one could cancel or change what is on its way")
	}
	const label = "Sync issues with GitHub: Alpha"
	on := func() bool {
		i := slices.IndexFunc(tt.AccessAll(), func(a ui.AccessInfo) bool { return a.Role == ui.RoleSwitch && a.Name == label })
		return i >= 0 && tt.AccessAll()[i].Checked
	}
	if err := tt.Click(label); err != nil {
		t.Fatal(err)
	}
	frames(tt)
	if f.project.Peek() != "p1" || f.offer == nil || on() {
		t.Fatal("the switch closed the form, or looks on")
	}

	f.busy = false
	f.close()
	setIssueSync(st, "p1", &protocol.GitHubIssueSync{Enabled: true, Repo: "o/r", Account: "ann"})
	f.stopping.Set("p1")
	frames(tt)
	if err := tt.Click(label); err != nil {
		t.Fatal(err)
	}
	frames(tt)
	if !on() || !tt.HasText("Turning off…") {
		t.Fatal("it looks off before it is")
	}
	// The hub refuses, and the switch still shows what is so.
	f.stopping.Set("")
	if err := tt.Click(label); err != nil {
		t.Fatal(err)
	}
	frames(tt)
	if !on() || lastToast(st).Title != "The sync with GitHub may still be on" {
		t.Fatalf("toast: %+v", lastToast(st))
	}
}

type listBackend struct {
	*hookBackend
	list func() []protocol.Project
}

func (b *listBackend) ListProjects(context.Context, protocol.ProjectListParams) (protocol.ProjectListResult, error) {
	return protocol.ProjectListResult{Projects: b.list()}, nil
}

// What the hub said before the sync went on doesn't show it as off.
func TestOldAnswerAboutTheIssueSync(t *testing.T) {
	alpha := protocol.Project{ID: "p1", Name: "Alpha"}
	fail := true
	bk := &listBackend{hookBackend: &hookBackend{call: func(method string, _, result any) error {
		if out, ok := result.(*protocol.Project); ok && method == protocol.MethodProjectGitHubSyncStart {
			if fail {
				return errNo
			}
			*out = alpha
			out.GitHubIssues = &protocol.GitHubIssueSync{Enabled: true, Repo: "o/r"}
		}
		return nil
	}}}
	st := state.NewAppState(bk)
	st.Projects = []protocol.Project{alpha}
	f := newIssueSyncForm()
	asked := 0
	bk.list = func() []protocol.Project {
		if asked++; asked == 1 { // The user tries again before this answer is here.
			fail = false
			f.open(st, "p1")
			f.start(st, "p1")
		}
		return []protocol.Project{alpha}
	}
	f.open(st, "p1")
	f.start(st, "p1")
	if g := st.Projects[0].GitHubIssues; asked != 1 || g == nil || !g.Enabled {
		t.Fatalf("asked %d times, shows %+v", asked, g)
	}
}

// A Stop that fails after a newer Start began says nothing about that one.
func TestOldStopOfTheIssueSync(t *testing.T) {
	alpha := protocol.Project{ID: "p1", Name: "Alpha"}
	bk := &listBackend{hookBackend: &hookBackend{}, list: func() []protocol.Project { return []protocol.Project{alpha} }}
	st := state.NewAppState(bk)
	st.Projects = []protocol.Project{alpha}
	f := newIssueSyncForm()
	stop := f.request("p1")
	bk.call = func(method string, _, result any) error {
		if out, ok := result.(*protocol.Project); ok {
			askIssueSync(st, "p1", stop) // The Stop fails now, and the hub still says "off".
			*out = protocol.Project{ID: "p1", GitHubIssues: &protocol.GitHubIssueSync{Enabled: true, Repo: "o/r"}}
		}
		return nil
	}
	f.open(st, "p1")
	f.start(st, "p1")
	if g := st.Projects[0].GitHubIssues; g == nil || !g.Enabled {
		t.Fatal("it is on, but looks off")
	}
}

// What was asked about the sync on one hub does nothing on the next, which can
// have the same project.
func TestIssueSyncAnswersOnlyItsHub(t *testing.T) {
	on := &protocol.GitHubIssueSync{Enabled: true, Repo: "o/r"}
	for _, stop := range []bool{false, true} {
		bk := &hookBackend{}
		st := state.NewAppState(bk)
		st.Projects = []protocol.Project{{ID: "p1", GitHubIssues: on}}
		bk.call = func(_ string, _, result any) error {
			if out, ok := result.(*protocol.Project); ok {
				st.ResetForHubSwitch()
				st.Projects = []protocol.Project{{ID: "p1", GitHubIssues: on}}
				*out = protocol.Project{ID: "p1"}
			}
			return nil
		}
		f := newIssueSyncForm()
		if stop {
			f.stop(st, "p1")
		} else {
			f.open(st, "p1")
			f.start(st, "p1")
		}
		if g := st.Projects[0].GitHubIssues; g == nil || !g.Enabled {
			t.Errorf("stop %v: the last hub's answer changed this one", stop)
		}
	}
}

// The terms stay while the project is on screen, and go with it: later there
// can be more to publish.
func TestIssueSyncTermsGoWithTheProject(t *testing.T) {
	st, pg, tt := newHookEnv(t, &hookBackend{})
	st.Projects = []protocol.Project{{ID: "p1", Name: "Alpha", RootPath: "/alpha"}, {ID: "p2", Name: "Beta", RootPath: "/beta"}}
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "projects"})
	pg.Settings.SelectedProjectID.Set("p1")
	f := pg.Settings.issueSync
	offer := func() {
		f.project.Set("p1")
		f.offer = &protocol.GitHubSyncOffer{Repo: "o/r", RepoID: 5, Private: true, Account: "ann"}
		f.bump()
		frames(tt)
	}
	show := func(projects []protocol.Project, selected string) {
		st.Projects = projects
		pg.Settings.SelectedProjectID.Set(selected)
		st.Touch(state.DomainData)
		frames(tt)
	}
	all := st.Projects
	offer()
	renamed := slices.Clone(all)
	renamed[0].Name = "Alpha 2"
	show(renamed, "p1")
	if !tt.HasText("Existing ones too") {
		t.Fatalf("a refresh closed the terms: %q", tt.Texts())
	}
	for name, leave := range map[string]func(){
		"removed":  func() { show(all[1:], "p1") },
		"the list": func() { show(all, "") },
		"another":  func() { show(all, "p2") },
	} {
		show(all, "p1")
		offer()
		if !tt.HasText("Existing ones too") {
			t.Fatalf("%s: no terms: %q", name, tt.Texts())
		}
		leave()
		show(all, "p1")
		if !tt.HasText("Sync issues with GitHub") || tt.HasText("Existing ones too") {
			t.Errorf("%s: the old terms: %q", name, tt.Texts())
		}
	}

	// One that is on its way can't be taken back, so it is still there.
	offer()
	f.busy = true
	show(all, "")
	if f.project.Peek() != "p1" || f.offer == nil {
		t.Error("left while the hub turns it on, and the form is gone")
	}
}
