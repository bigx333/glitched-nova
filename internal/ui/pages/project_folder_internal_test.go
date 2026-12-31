package pages

import (
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func TestProjectPageSaysThatTheFolderIsGone(t *testing.T) {
	for _, down := range []bool{false, true} {
		st, pg, tt := newHookEnv(t, &hookBackend{call: func(_ string, params, result any) error {
			p, ok := params.(protocol.ProjectInspectDirParams)
			if !ok || down {
				return errNo
			}
			*result.(*protocol.ProjectInspectDirResult) = protocol.ProjectInspectDirResult{Path: p.Path}
			return nil
		}})
		st.Hosts = []protocol.Host{{ID: "local", Name: "Hub", IsLocal: true}, {ID: "b", Name: "Studio", Enabled: true}}
		st.Projects = []protocol.Project{
			{ID: "two", Name: "swarm", HostID: "b", RootPath: "/srv/swarm"},
			{ID: "cloud", Name: "cloud", HostID: "local"},
		}
		st.Navigate(state.Route{Kind: state.RouteSettings, Section: "projects"})
		pg.Settings.SelectedProjectID.Set("two")
		frames(tt)
		said := strings.Contains(strings.Join(tt.Texts(), "\n"), "Nova can't find /srv/swarm on Studio")
		if said == down {
			t.Errorf("machine down: %v; the page: %q", down, tt.Texts())
		}
		if err := tt.Click("Change Folder…"); err != nil {
			t.Fatal(err)
		}
		if m := st.AddProjectModal; !m.Open || m.FolderOf != "two" || m.HostID != "b" {
			t.Errorf("the dialog: %+v", m)
		}
		st.CloseAddProjectModal()
		pg.Settings.SelectedProjectID.Set("cloud")
		frames(tt)
		if tt.HasText("Change Folder…") {
			t.Error("a project without a folder can change it")
		}
		tt.Close()
	}
}

// An answer that comes after that to a later look doesn't count.
func TestOldAnswerAboutTheFolder(t *testing.T) {
	var again func()
	st, pg, _ := newHookEnv(t, &hookBackend{call: func(_ string, params, result any) error {
		p, ok := params.(protocol.ProjectInspectDirParams)
		if !ok {
			return errNo
		}
		look := again
		if again = nil; look != nil {
			look()
		}
		*result.(*protocol.ProjectInspectDirResult) = protocol.ProjectInspectDirResult{Path: p.Path, IsDir: look == nil}
		return nil
	}})
	st.Projects = []protocol.Project{{ID: "p", Name: "p", RootPath: "/p"}}
	ss := &pg.Settings.projectSettingsState
	again = func() { ss.fetchFolder(st, "p") }
	ss.fetchFolder(st, "p")
	if f := ss.folders["p"]; f.path != "/p" || f.gone {
		t.Errorf("the page goes by %+v", f)
	}
}
