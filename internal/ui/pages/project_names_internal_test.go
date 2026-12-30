package pages

import (
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func TestSettingsTellProjectsOfOneNameApart(t *testing.T) {
	st, pg, tt := newHookEnv(t, &hookBackend{})
	st.Hosts = []protocol.Host{{ID: "local", Name: "Hub", IsLocal: true}, {ID: "b", Name: "Studio", Enabled: true}}
	st.Projects = []protocol.Project{
		{ID: "one", Name: "swarm", HostID: "local", RootPath: "/home/me/swarm"},
		{ID: "two", Name: "swarm", HostID: "b", RootPath: "/srv/swarm"},
		{ID: "proj_111111", Name: "cloud", HostID: "local", RepoIdentity: "https://me:secret@github.com/o/r.git"},
		{ID: "proj_222222", Name: "cloud", HostID: "local", RepoIdentity: "https://me:secret@github.com/o/r.git"},
		{ID: "three", Name: "alone", HostID: "b"},
	}
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "projects"})
	frames(tt)
	for _, want := range []string{"Hub · /home/me/swarm", "Studio · /srv/swarm", "Studio · No local path", "Hub · o/r · 111111", "Hub · o/r · 222222"} {
		if !tt.HasText(want) {
			t.Errorf("the list doesn't show %q: %q", want, tt.Texts())
		}
	}
	pg.Settings.SelectedProjectID.Set("two")
	frames(tt)
	if want := "swarm · Studio · srv/swarm"; !tt.HasText(want) {
		t.Errorf("the switch doesn't show %q: %q", want, tt.Texts())
	}
	// One chooses a project, whatever it is called.
	if err := tt.Click("Switch project"); err != nil {
		t.Fatal(err)
	}
	frames(tt)
	if err := tt.Click("cloud · Hub · o/r · 222222"); err != nil {
		t.Fatal(err)
	}
	if got := pg.Settings.SelectedProjectID.Peek(); got != "proj_222222" {
		t.Errorf("the switch opened %q", got)
	}
	if got := projectName(st, "three"); got != "alone · Studio" {
		t.Errorf("a filter shows %q", got)
	}
}
