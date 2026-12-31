package mobile

import (
	"context"
	"slices"
	"strings"

	"github.com/egoist/mygo"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/pages"
	"glitched-nova/internal/ui/state"
)

var projectsPage = settingsPage("projects")

func init() {
	registerPage(phonePage{
		Key: projectsPage, Title: state.SettingsSectionTitle("projects"),
		Render: func(st *state.AppState, s *Shell, id string) {
			if id == "" {
				renderSharedSettings(st, s, "projects")
				return
			}
			s.settingsItem(st, PageRef{projectsPage, id}, func() {
				perHub(s, pages.NewPages).RenderPhoneProject(st, id, s.settingsKit(st))
			})
		},
		HasItem: func(st *state.AppState, _ *Shell, id string) bool {
			_ = st.Track(state.DomainData)
			return projectIndex(st, id) >= 0
		},
		ItemTitle: func(st *state.AppState, id string) string {
			_ = st.Track(state.DomainData)
			if i := projectIndex(st, id); i >= 0 {
				return nonEmpty(st.Projects[i].Name, id)
			}
			return "Project"
		},
	})
}

func projectIndex(st *state.AppState, id string) int {
	return slices.IndexFunc(st.Projects, func(p protocol.Project) bool { return p.ID == id })
}

// addProject opens the sheet of projects to add one, for no chat. The sheet
// works on the next new chat, whose settings come back as it closes.
func (s *Shell) addProject() {
	mygo.Haptics.Selection()
	picks := s.picks()
	s.addingProject, s.picksBeforeAdding = true, &picks
	s.DraftHostID, s.DraftProjectID = "", ""
	s.ProjectSheetMode, s.ProjectActionStatus, s.ProjectActionIsErr = 1, "", false
	s.ProjectSheetOpen = true
	s.projectSheetSig.Set(true)
	s.touch()
}

// changeFolder opens the sheet to choose another folder for a project.
func (s *Shell) changeFolder(p protocol.Project) {
	s.folderOf, s.pathBeforeChanging = p, s.remotePathSig.Peek()
	s.RemotePathInput = ""
	s.remotePathSig.Set("")
	s.resetProjectSheetCache() // It can be of another machine.
	s.addProject()
	s.ProjectSheetMode = 2
}

func setProjectFolder(st *state.AppState, s *Shell) {
	to := strings.TrimSpace(s.remotePathSig.Peek())
	if to == "" || s.ProjectActionBusy {
		return
	}
	session, params := s.startProjectAction(st, to), protocol.ProjectSetFolderParams{ID: s.folderOf.ID, RootPath: to}
	var now protocol.Project
	runOnHub(st, func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, protocol.MethodProjectSetFolder, params, &now)
	}, func(err error) {
		if !s.endSheetAction(st, session, err, "Folder not changed") {
			return
		}
		st.UpsertProject(now)
		st.PushToast(state.ToastSuccess, "Folder changed", now.Name+" is in "+now.RootPath+" now.")
		if session == s.projectSheetSession {
			s.ProjectSheetOpen = false
			s.projectSheetSig.Set(false)
		}
	})
}

func (s *Shell) projectSheetClosed() {
	s.projectSheetSession++ // what still runs has no chat to go to
	if s.picksBeforeAdding == nil {
		return
	}
	s.setPicks(*s.picksBeforeAdding)
	if s.folderOf.ID != "" {
		s.RemotePathInput = s.pathBeforeChanging
		s.remotePathSig.Set(s.pathBeforeChanging)
	}
	s.picksBeforeAdding, s.addingProject, s.folderOf = nil, false, protocol.Project{}
	s.touch()
}
