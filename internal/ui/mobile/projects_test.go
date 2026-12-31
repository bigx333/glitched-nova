package mobile

import (
	"slices"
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
	st, _, tt, _ := projectPhone(t)
	st.Backend = &phoneSyncHub{mockMobileBackend: &mockMobileBackend{}}
	tapByLabel(t, tt, "Sync issues with GitHub: "+st.Projects[0].Name)
	settle(tt)
	if !tt.HasText("Turn on and publish") {
		t.Fatalf("no terms: %q", tt.Texts())
	}
	if n := wantFits(t, tt, "project"); n < 18 {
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

// Adding a project opens it, and the next new chat starts in it. If it takes
// longer than the sheet is open, no other sheet gets it, nor the next chat.
func TestAddProjectFromTheSettings(t *testing.T) {
	for _, late := range []bool{false, true} {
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
		want := PageRef{projectsPage, "new"}
		session := sh.startProjectAction(st, "acme/new")
		if late {
			want.ID = ""
			sh.projectSheetSig.Set(false)
			tt.Frame()
			sh.ProjectSheetOpen = true // for a chat
			sh.projectSheetSig.Set(true)
			tt.Frame()
		}
		if !sh.endProjectAction(st, session, nil) {
			t.Fatal("it failed")
		}
		upsertAndSelectProject(st, sh, nil, protocol.Project{ID: "new", Name: "New one"}, session, false, state.ProjectSetupOutcome{})
		advanceFrames(tt, 600*time.Millisecond)
		if sh.Page != want || sh.ProjectSheetOpen != late || sh.addingProject {
			t.Errorf("late %v: on %+v, sheet %v", late, sh.Page, sh.ProjectSheetOpen)
		}
		host, project := "", "new"
		if late {
			host, project = "host-x", "proj-1"
		}
		if sh.DraftHostID != host || sh.DraftProjectID != project {
			t.Errorf("late %v: the new chat is on %q in %q", late, sh.DraftHostID, sh.DraftProjectID)
		}
	}
}

// A project that is made on a machine that was disabled meanwhile isn't chosen
// for a chat that will run on another.
func TestLateProjectOfADisabledMachine(t *testing.T) {
	_, st, sh, tt := newChatPhone(t)
	st.Hosts = append(st.Hosts, protocol.Host{ID: "attic", Name: "Attic", Kind: protocol.HostKindMachine})
	sh.DraftProjectID, sh.ProjectSheetOpen = "", true
	sh.projectSheetSig.Set(true)
	tt.Frame()
	session := sh.startProjectAction(st, "acme/new")
	if !sh.endProjectAction(st, session, nil) {
		t.Fatal("it failed")
	}
	upsertAndSelectProject(st, sh, nil, protocol.Project{ID: "late", HostID: "attic"}, session, true, state.ProjectSetupOutcome{})
	if sh.DraftProjectID != "" || !sh.ProjectSheetOpen || !st.ProjectGone("late") {
		t.Errorf("the new chat is in %q, sheet %v", sh.DraftProjectID, sh.ProjectSheetOpen)
	}
}
