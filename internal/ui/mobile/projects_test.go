package mobile

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/pages"
	"glitched-nova/internal/ui/state"
)

// projectPhone shows the settings of a project.
func projectPhone(t *testing.T) (st *state.AppState, sh *Shell, tt *ui.Tester, id string) {
	t.Helper()
	st, sh, tt = navPhone(t)
	tt.Resize(390, 6000)
	id = fillProjects(st, perHub(sh, pages.NewPages))
	sh.openPage(projectsPage, "")
	advanceFrames(tt, 300*time.Millisecond)
	tapByLabel(t, tt, st.Projects[0].Name)
	advanceFrames(tt, 300*time.Millisecond)
	if sh.Page != (PageRef{projectsPage, id}) || !tt.HasText("Setup scripts") {
		t.Fatalf("on %+v; texts %q", sh.Page, tt.Texts())
	}
	return st, sh, tt, id
}

func TestProjectFitsThePhone(t *testing.T) {
	_, _, tt, _ := projectPhone(t)
	if n := wantFits(t, tt, "project"); n < 14 {
		t.Errorf("only %d controls", n)
	}
}

func TestProjectSettingsOnThePhone(t *testing.T) {
	st, sh, tt, id := projectPhone(t)
	ss := perHub(sh, pages.NewPages).Settings
	if tt.HasText("sk-live-hidden") {
		t.Error("a secret is shown")
	}
	ss.NewEnvVal.Set("typed-secret")
	ss.SetupDraft(st, id).Run.Set("make run")
	sh.goBack(st)
	advanceFrames(tt, 300*time.Millisecond)
	if sh.Page != (PageRef{Key: projectsPage}) || tt.HasText("Setup scripts") {
		t.Fatalf("back led to %+v", sh.Page)
	}
	if ss.NewEnvVal.Peek() != "" {
		t.Error("the value outlived its form")
	}
	sh.openPage(projectsPage, id)
	advanceFrames(tt, 300*time.Millisecond)
	if ss.SetupDraft(st, id).Run.Peek() != "make run" || !tt.HasText("Unsaved changes") {
		t.Error("the script being written is gone")
	}

	st.Projects = slices.DeleteFunc(st.Projects, func(p protocol.Project) bool { return p.ID == id })
	st.Touch(state.DomainData)
	advanceFrames(tt, 300*time.Millisecond)
	if sh.Page != (PageRef{Key: projectsPage}) {
		t.Errorf("without the project: %+v", sh.Page)
	}
}

// Adding a project opens it, and leaves the next new chat as it was.
func TestAddProjectFromTheSettings(t *testing.T) {
	for _, closed := range []bool{false, true} {
		st, sh, tt := navPhone(t)
		sh.DraftHostID, sh.DraftProjectID = "host-x", "proj-1"
		sh.openPage(projectsPage, "")
		advanceFrames(tt, 300*time.Millisecond)
		tapByLabel(t, tt, "Add Project")
		advanceFrames(tt, 600*time.Millisecond)
		if !tt.HasText("Add project") || tt.HasText("Scratch workspace") {
			t.Fatalf("the sheet: %q", tt.Texts())
		}
		sh.DraftHostID = "host-y" // chosen in the sheet
		if closed {
			sh.ProjectActionBusy = true // a clone goes on
			sh.projectSheetSig.Set(false)
			tt.Frame()
		}
		sh.ProjectActionBusy = false
		upsertAndSelectProject(st, sh, nil, protocol.Project{ID: "new", Name: "New one"})
		advanceFrames(tt, 600*time.Millisecond)
		want := PageRef{projectsPage, "new"}
		if closed {
			want.ID = ""
		}
		if sh.Page != want || sh.ProjectSheetOpen || sh.addingProject {
			t.Errorf("closed %v: on %+v, sheet %v, adding %v", closed, sh.Page, sh.ProjectSheetOpen, sh.addingProject)
		}
		if sh.DraftHostID != "host-x" || sh.DraftProjectID != "proj-1" {
			t.Errorf("closed %v: the new chat is on %q in %q", closed, sh.DraftHostID, sh.DraftProjectID)
		}
	}
}

func TestImportNamesTheHub(t *testing.T) {
	_, sh, tt := navPhone(t)
	sh.openPage(settingsPage("import"), "")
	advanceFrames(tt, 300*time.Millisecond)
	if texts := strings.Join(tt.Texts(), " "); !strings.Contains(texts, "on the hub") || strings.Contains(texts, "local") {
		t.Errorf("the page says %q", texts)
	}
}
