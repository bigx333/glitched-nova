package shell

import (
	"context"
	"errors"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func TestRemoveAndRestoreProjectWithoutAHub(t *testing.T) {
	st := state.NewAppState(state.BaseBackend{})
	alpha, beta := protocol.Project{ID: "p1", Name: "Alpha"}, protocol.Project{ID: "p2", Name: "Beta"}
	st.Projects = []protocol.Project{alpha, beta}
	removeProject(st, "p1", "Alpha")
	if len(st.Projects) != 2 || st.Projects[0].ID != "p1" || len(st.Toasts) != 1 || st.Toasts[0].Title != "Failed to remove project" {
		t.Fatalf("removed: projects %+v, toasts %+v", st.Projects, st.Toasts)
	}
	st.Projects, st.Toasts = []protocol.Project{beta}, nil
	restoreProject(st, "p1", alpha, 0, true)
	if len(st.Projects) != 1 || len(st.Toasts) != 1 || st.Toasts[0].ActionLabel != "Retry" {
		t.Fatalf("restored: projects %+v, toasts %+v", st.Projects, st.Toasts)
	}
}

func TestSetupThatNoHubSavedIsReported(t *testing.T) {
	proj := protocol.Project{ID: "p"}
	saved, err := applySuggestedProjectSetup(context.Background(), state.BaseBackend{}, &proj, "npm ci", "")
	if saved || !errors.Is(err, state.ErrBackendUnavailable) || proj.Setup != nil {
		t.Errorf("saved %v, error %v, setup %+v", saved, err, proj.Setup)
	}
}
