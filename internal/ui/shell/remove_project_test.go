package shell

import (
	"context"
	"errors"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

type restoreBackend struct {
	state.BaseBackend
	failRestore bool
	failDelete  bool
	restores    int
}

func (b *restoreBackend) Call(_ context.Context, method string, _ any, _ any) error {
	if method == protocol.MethodProjectDelete && b.failDelete {
		return errors.New("hub rejected delete")
	}
	if method == protocol.MethodProjectRestore {
		b.restores++
		if b.failRestore {
			return errors.New("host offline")
		}
	}
	return nil
}

func TestRestoreProjectOffersRetryUntilItSucceeds(t *testing.T) {
	bk := &restoreBackend{failRestore: true}
	st := state.NewAppState(bk)
	proj := protocol.Project{ID: "p1", Name: "Alpha"}

	restoreProject(st, proj.ID, proj, 0, true)
	if len(st.Projects) != 0 {
		t.Fatalf("project must not reappear after a failed restore, got %+v", st.Projects)
	}
	last := st.Toasts[len(st.Toasts)-1]
	if last.Kind != state.ToastError || last.ActionLabel != "Retry" || last.OnAction == nil {
		t.Fatalf("expected an error toast with Retry, got %+v", last)
	}
	if !last.ExpiresAt.IsZero() {
		t.Fatalf("Retry toast must not expire while the project is still archived, expires at %v", last.ExpiresAt)
	}

	bk.failRestore = false
	last.OnAction()
	if bk.restores != 2 || len(st.Projects) != 1 || st.Projects[0].ID != "p1" {
		t.Fatalf("Retry should restore the project, restores=%d projects=%+v", bk.restores, st.Projects)
	}
}

func TestRemoveProjectRestoresProjectOnlyWhenHubRejects(t *testing.T) {
	for _, fail := range []bool{false, true} {
		bk := &restoreBackend{failDelete: fail}
		st := state.NewAppState(bk)
		st.Projects = []protocol.Project{{ID: "p1", Name: "Alpha"}, {ID: "p2", Name: "Beta"}}
		removeProject(st, "p2", "Beta")
		want := 1
		if fail {
			want = 2
		}
		if len(st.Projects) != want {
			t.Fatalf("failDelete=%v: expected %d projects, got %+v", fail, want, st.Projects)
		}
	}
}

func TestProjectIsNotRestoredOnAnotherHub(t *testing.T) {
	bk := &restoreBackend{}
	st := state.NewAppState(bk)
	st.Projects = []protocol.Project{{ID: "p1", Name: "Alpha"}}
	removeProject(st, "p1", "Alpha")
	undo := st.Toasts[len(st.Toasts)-1].OnAction
	st.ResetForHubSwitch()
	undo()
	if bk.restores != 0 || len(st.Projects) != 0 {
		t.Fatalf("restores=%d projects=%+v", bk.restores, st.Projects)
	}
}
