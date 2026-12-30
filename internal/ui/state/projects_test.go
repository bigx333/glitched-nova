package state

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

type projectHub struct {
	BaseBackend
	res protocol.ProjectListResult
	err error
}

func (h *projectHub) ListProjects(context.Context, protocol.ProjectListParams) (protocol.ProjectListResult, error) {
	return h.res, h.err
}

// Only the hub's word makes a machine without projects one that has none.
func TestWhichMachinesHaveNoProjects(t *testing.T) {
	s := NewAppState(nil)
	s.Hosts = []protocol.Host{{ID: "hub", IsLocal: true}, {ID: "b", Name: "Studio", Enabled: true}, {ID: "c", Name: "Attic", Enabled: true}}
	cloud := CloudProviderHostID(protocol.SandboxProviderBoat)
	check := func(when string, known, unanswered string) {
		t.Helper()
		var k, u []string
		for _, id := range []string{"hub", "b", "c", cloud} {
			if s.ProjectsKnown(id) {
				k = append(k, id)
			}
			if s.ProjectsUnanswered(id) {
				u = append(u, id)
			}
		}
		if got := strings.Join(k, " "); got != known {
			t.Errorf("%s: known of %q, want %q", when, got, known)
		}
		if got := strings.Join(u, " "); got != unanswered {
			t.Errorf("%s: no answer of %q, want %q", when, got, unanswered)
		}
	}
	show := func(answered []string) {
		s.ShowProjects(s.StartProjectRead(), protocol.ProjectListResult{Answered: answered})
	}
	check("before the hub answered", "", "")
	show(nil)
	check("an older hub", "hub "+cloud, "")
	show([]string{"b"})
	check("one is away", "hub b "+cloud, "c")
	if got := s.NoProjects("c", "x") + s.NoProjects("b", "x"); got != "Attic didn't answer, so its projects don't show.x" {
		t.Errorf("says %q", got)
	}
	s.Hosts = append(s.Hosts, protocol.Host{ID: "d", Name: "Cellar", Enabled: true}) // added since
	if got := s.UnansweredNames(); got != "Attic and Cellar" {
		t.Errorf("names %q", got)
	}
	s.Hosts[2].Enabled = false
	show([]string{"b", "c"})
	check("one that answered is disabled since", "hub b "+cloud, "")
	if got := s.UnansweredNames(); got != "Cellar" || s.ProjectsUnanswered("c") {
		t.Errorf("without the disabled one: %q", got)
	}
	s.ResetForHubSwitch()
	check("on another hub", "", "")
}

// Reads can end in another order than they began.
func TestTheLastReadOfTheProjectsShows(t *testing.T) {
	s := NewAppState(nil)
	first, second := s.StartProjectRead(), s.StartProjectRead()
	s.ShowProjects(second, protocol.ProjectListResult{Answered: []string{"b"}})
	s.ShowProjects(first, protocol.ProjectListResult{Answered: []string{}})
	if !s.ProjectsKnown("b") {
		t.Error("an earlier read shows")
	}
}

func TestReadingTheProjectsAgain(t *testing.T) {
	hub := &projectHub{res: protocol.ProjectListResult{Projects: []protocol.Project{{ID: "p"}}, Answered: []string{"b"}}}
	s := NewAppState(hub)
	var end []func()
	run := func(_ time.Duration, work func(context.Context) error, done func(error)) {
		end = append(end, func() { done(work(context.Background())) })
	}
	s.ReadProjects(run)
	s.ReadProjects(run)
	if len(end) != 1 {
		t.Fatalf("%d reads at once", len(end))
	}
	if end[0](); len(s.Projects) != 1 || !s.ProjectsKnown("b") || len(s.Toasts) != 0 {
		t.Fatalf("projects %+v, toasts %+v", s.Projects, s.Toasts)
	}
	hub.err = errors.New("no")
	s.ReadProjects(run)
	if end[1](); len(s.Projects) != 1 || len(s.Toasts) != 1 {
		t.Fatalf("after a failure: projects %+v, toasts %+v", s.Projects, s.Toasts)
	}
	hub.err = nil
	s.ReadProjects(run)
	s.ResetForHubSwitch()
	s.ReadProjects(run)
	if end[2](); len(s.Projects) != 0 {
		t.Fatal("another hub shows them")
	}
	if s.ReadProjects(run); len(end) != 4 {
		t.Fatal("the end of a read on the last hub allows a second one")
	}
}

func TestProjectsOfOneNameSayWhereTheyAre(t *testing.T) {
	s := NewAppState(nil)
	s.Hosts = []protocol.Host{{ID: "local", Name: "Hub", IsLocal: true}, {ID: "b", Name: "Studio", Enabled: true}}
	s.Projects = []protocol.Project{
		{ID: "swarm", Name: "swarm", HostID: "local", RootPath: "/home/me/dev/swarm", Places: []protocol.ProjectPlace{{HostID: "b", RootPath: "/root/swarm"}}},
		{ID: "nova", Name: "Nova", HostID: "local", RootPath: "/home/me/dev/nova"},
		{ID: "nova2", Name: "nova ", HostID: "local", RootPath: "/home/me/old/dev/nova"},
		{ID: "nova3", Name: "nova", HostID: "b", RootPath: "/srv/dev/nova"},
		{ID: "nova4", Name: "nova", RepoIdentity: "root:abc"},
		{ID: "proj_app111111", Name: "app", RepoIdentity: "https://me:secret@github.com/o/app.git"},
		{ID: "proj_app222222", Name: "app", RepoIdentity: "https://me:secret@github.com/o/app.git"},
		{ID: "app3", Name: "app", RepoIdentity: "o/other"},
		{ID: "app4", Name: "app", RootPath: "/home/o/other"},
		{ID: "app5", Name: "app", HostID: "b", RootPath: "/srv/o/app"},
		{ID: "there", Name: "there", HostID: "b", RootPath: "/srv/there"},
	}
	for i, want := range []string{
		"swarm",
		"Nova · Hub · me/dev/nova",
		"nova · Hub · old/dev/nova",
		"nova · Studio · dev/nova",
		"nova · Hub · nova4",
		"app · Hub · o/app · 111111",
		"app · Hub · o/app · 222222",
		"app · Hub · o/other",
		"app · Hub · home/o/other",
		"app · Studio · o/app",
		"there · Studio",
	} {
		if got := s.ProjectLabel(s.Projects[i]); got != want {
			t.Errorf("%s is %q, want %q", s.Projects[i].ID, got, want)
		}
	}
	groups := s.projectThreadGroups([]protocol.Thread{{ID: "t", ProjectID: "nova3"}, {ID: "u", ProjectID: "swarm"}})
	if len(groups) != 2 || groups[0].Title != "swarm" || groups[1].Title != "nova · Studio · dev/nova" {
		t.Errorf("the sidebar has %+v", groups)
	}
	for _, p := range s.ProjectsForHost("b") {
		if p.ID == "swarm" && s.ProjectPlace(p) != "" {
			t.Errorf("the hub's project is %q in the list of a machine with a copy", s.ProjectLabel(p))
		}
	}
}

func TestARepositorysNameHasNothingElseOfItsAddress(t *testing.T) {
	for address, want := range map[string]string{
		"https://github.com/o/App.git":               "o/App",
		"https://me:secret@example.com:8443/a/b/c/":  "b/c",
		"ssh://git@example.com/o/r.git":              "o/r",
		"git@example.com:o/r.git":                    "o/r",
		"https://example.com/o/r.git?token=se/cr/et": "o/r",
		"https://example.com/o/r#se/cr/et":           "o/r",
		"https://example.com?token=se/cr/et":         "",
		"https://example.com/?token=se/cr/et":        "",
		"https://example.com#se/cr/et":               "",
		"https://example.com/r":                      "",
		"https://example.com/o//r":                   "",
		"https://me:se/cr/et@example.com/o/r":        "",
		"https://me:1/se/cr@example.com/o/r":         "",
		"https://me:1/se/cr?et@example.com/o/r":      "",
		"https://me:1/se/cr#et@example.com/o/r":      "",
		"https://example.com/se%40cr/et":             "",
		"git@example.com:r?token=se/cr/et":           "",
		"git@example.com/se/cr":                      "",
		"":                                           "",
	} {
		if got := repoInAddress(address); got != want {
			t.Errorf("%q gives %q, want %q", address, got, want)
		}
	}
	s := NewAppState(nil)
	s.Projects = []protocol.Project{{ID: "one", Name: "app", RepoIdentity: "https://example.com?token=se/cr/et"}, {ID: "two", Name: "app"}}
	if got := s.ProjectLabel(s.Projects[0]); !strings.HasSuffix(got, " · one") || strings.Contains(got, "cr") {
		t.Errorf("the label is %q", got)
	}
}
