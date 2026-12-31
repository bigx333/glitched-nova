package mobile

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

const newFolder = "/home/nova/work/glitched-nova"

// folderHub is a hub on which only newFolder is there.
type folderHub struct {
	state.Backend
	project protocol.Project
	refuse  bool
	asked   []protocol.ProjectSetFolderParams
}

func (h *folderHub) Call(ctx context.Context, method string, params, result any) error {
	switch p := params.(type) {
	case protocol.ProjectInspectDirParams:
		there := p.Path == newFolder
		*result.(*protocol.ProjectInspectDirResult) = protocol.ProjectInspectDirResult{Path: p.Path, Exists: there, IsDir: there, IsGitRepo: there, Branch: "main", CutOffWorktrees: 2}
	case protocol.ProjectBrowseDirsParams:
		*result.(*protocol.ProjectBrowseDirsResult) = protocol.ProjectBrowseDirsResult{Path: newFolder, ParentPath: "/home/nova/work", HomePath: "/home/nova",
			QuickRoots: []string{"/home/nova", "/home/nova/work"},
			Entries:    []protocol.ProjectDirEntry{{Name: "cmd", Path: newFolder + "/cmd"}, {Name: "internal", Path: newFolder + "/internal"}}}
	case protocol.ProjectSetFolderParams:
		h.asked = append(h.asked, p)
		if h.refuse {
			return errors.New("The project site already uses " + p.RootPath + ".")
		}
		h.project.RootPath = p.RootPath
		*result.(*protocol.Project) = h.project
	default:
		return h.Backend.Call(ctx, method, params, result)
	}
	return nil
}

func TestChangeFolderOnThePhone(t *testing.T) {
	st, sh, tt, id := projectPhone(t)
	sh.DraftHostID, sh.DraftProjectID = "host-x", "proj-1"
	sh.remotePathSig.Set("/typed/to/add")
	sh.ProjectBrowsePath = "/on/another/machine"
	apply := perHub(sh, newSetupUI).apply
	apply.Set(false) // for the folder typed there
	sh.ProjectInspectHostID, sh.ProjectInspectPath, sh.ProjectInspectResult = "host-x", "/typed/to/add", &protocol.ProjectInspectDirResult{Path: "/typed/to/add"}
	hub := &folderHub{Backend: st.Backend, project: st.Projects[0], refuse: true}
	st.Backend = hub
	sh.openPage(projectsPage, "")
	advanceFrames(tt, 300*time.Millisecond)
	sh.openPage(projectsPage, id)
	advanceFrames(tt, 600*time.Millisecond)
	says := func(want string) bool { return strings.Contains(strings.Join(tt.Texts(), "\n"), want) }
	if !tt.HasText("Folder not found") || !says("Nova can't find "+st.Projects[0].RootPath) {
		t.Fatalf("the page doesn't say that the folder is gone: %q", tt.Texts())
	}
	wantFits(t, tt, "project without its folder")

	tapByLabel(t, tt, "Change Folder…")
	advanceFrames(tt, 600*time.Millisecond)
	if !tt.HasText("Change folder") || tt.HasText("Target host") || tt.HasText("Initialize Git repository") || tt.HasText("Clone URL") {
		t.Fatalf("the sheet: %q", tt.Texts())
	}
	if says("/on/another/machine") {
		t.Error("it offers a folder of another machine")
	}
	tapByLabel(t, tt, "Use this folder")
	advanceFrames(tt, 300*time.Millisecond)
	tapByLabel(t, tt, "Change to this folder")
	advanceFrames(tt, 300*time.Millisecond)
	if !says("site already uses") || !sh.ProjectSheetOpen || st.Projects[0].RootPath == newFolder {
		t.Fatalf("a refusal: sheet %v, %q", sh.ProjectSheetOpen, tt.Texts())
	}
	hub.refuse = false
	tapByLabel(t, tt, "Change to this folder")
	advanceFrames(tt, 600*time.Millisecond)
	if len(hub.asked) != 2 || hub.asked[1] != (protocol.ProjectSetFolderParams{ID: id, RootPath: newFolder}) {
		t.Fatalf("asked for %+v", hub.asked)
	}
	if sh.ProjectSheetOpen || sh.addingProject || sh.folderOf.ID != "" || sh.Page != (PageRef{projectsPage, id}) {
		t.Errorf("sheet %v, on %+v", sh.ProjectSheetOpen, sh.Page)
	}
	if got := sh.remotePathSig.Peek(); got != "/typed/to/add" {
		t.Errorf("the path of the project to add is %q", got)
	}
	if apply.Peek() || sh.ProjectInspectHostID != "host-x" || sh.ProjectInspectPath != "/typed/to/add" || sh.ProjectBrowsePath != "" {
		t.Errorf("adding a project: setup %v, looked at %q, browses %q", apply.Peek(), sh.ProjectInspectPath, sh.ProjectBrowsePath)
	}
	if sh.DraftHostID != "host-x" || sh.DraftProjectID != "proj-1" {
		t.Errorf("the next chat is on %q in %q", sh.DraftHostID, sh.DraftProjectID)
	}
	if !says(newFolder) || tt.HasText("Folder not found") || !says("2 worktrees that Nova didn't make have lost this repository") {
		t.Errorf("afterwards: %q", tt.Texts())
	}
}
