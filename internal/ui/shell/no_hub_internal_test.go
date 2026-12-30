package shell

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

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
	got := state.ApplyProjectSetup(context.Background(), state.BaseBackend{}, &proj, "npm ci", "")
	if got.Configured || !errors.Is(got.Err, state.ErrBackendUnavailable) || proj.Setup != nil {
		t.Errorf("saved %v, error %v, setup %+v", got.Configured, got.Err, proj.Setup)
	}
}

// cloneOnlyBackend clones, but is gone before the setup is saved.
type cloneOnlyBackend struct{ state.BaseBackend }

func (cloneOnlyBackend) Call(_ context.Context, method string, _ any, res any) error {
	switch res := res.(type) {
	case *protocol.ProjectCloneResult:
		*res = protocol.ProjectCloneResult{Path: "/srv/alpha", Project: &protocol.Project{ID: "p1", Name: "Alpha"}}
		return nil
	case *protocol.ProjectInspectDirResult:
		*res = protocol.ProjectInspectDirResult{SuggestedInstallScript: "npm ci"}
		return nil
	}
	return state.ErrBackendUnavailable
}

func TestCloneSaysThatTheSetupIsNotSaved(t *testing.T) {
	for name, clone := range map[string]func(*state.AppState, *addProjectModalState){
		"list": func(st *state.AppState, ms *addProjectModalState) {
			cloneAndAddProjectFromModal(st, ms, "", "k", "https://github.com/acme/alpha", "alpha", "", "")
		},
		"URL": func(st *state.AppState, ms *addProjectModalState) {
			ms.URLInput.Set("https://github.com/acme/alpha")
			submitURLProjectFromModal(st, ms, "", false)
		},
	} {
		st := state.NewAppState(cloneOnlyBackend{})
		var ms *addProjectModalState
		tt := ui.NewTester(func() { ms = newAddProjectModalState(ui.Current(), st, "", false) }, 10, 10)
		t.Cleanup(tt.Close)
		tt.Frame()
		clone(st, ms)
		if len(st.Toasts) == 0 || st.Toasts[0].Title != "Repository cloned" || st.Toasts[0].Kind != state.ToastWarning {
			t.Errorf("%s: toasts %+v", name, st.Toasts)
		}
	}
}

func TestQuitAndStopWithoutAHubAsksAgain(t *testing.T) {
	SetKeepRunningAfterQuit(false)
	st := state.NewAppState(state.BaseBackend{})
	st.UpsertThread(protocol.Thread{ID: "th", Status: protocol.ThreadStatusWorking, ActiveRunID: "r"})
	for _, anyway := range []bool{false, true} {
		asked, quit := make(chan string, 4), make(chan struct{}, 1)
		restore := SetMessageDialogForTest(func(opts mygo.MessageOptions) (mygo.MessageResult, error) {
			asked <- opts.Title
			if len(opts.Buttons) == 2 && !anyway {
				return mygo.MessageResult{Button: 1}, nil
			}
			return mygo.MessageResult{Button: 0}, nil
		})
		ConfirmQuitIfActiveRuns(nil, st, func() { quit <- struct{}{} })
		for _, want := range []string{"Active Agent Runs", "Agents Not Stopped"} {
			select {
			case got := <-asked:
				if got != want {
					t.Errorf("asked %q, want %q", got, want)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("anyway %v: %q wasn't asked", anyway, want)
			}
		}
		select {
		case <-quit:
			if !anyway {
				t.Error("it quit although an agent works on")
			}
		case <-time.After(300 * time.Millisecond):
			if anyway {
				t.Error("it didn't quit")
			}
		}
		restore()
	}
}
