package state_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// heldBackend answers thread.update when the test says so.
type heldBackend struct {
	state.BaseBackend
	asked  chan protocol.ThreadUpdateParams
	answer chan error
}

func (b *heldBackend) UpdateThread(_ context.Context, p protocol.ThreadUpdateParams) (protocol.Thread, error) {
	b.asked <- p
	return protocol.Thread{ID: p.ID}, <-b.answer
}

// Changes of a thread reach the hub one at a time, in the order they were
// made, so no answer can overtake another.
func TestThreadSettingsAreSentOneAtATime(t *testing.T) {
	refused := errors.New("no such worktree")
	for _, tc := range []struct {
		name    string
		answers [3]error
		want    string
		toasts  int
	}{
		{"all refused", [3]error{refused, refused, refused}, "p0", 3},
		{"only the first accepted", [3]error{nil, refused, refused}, "p1", 2},
		{"only the second accepted", [3]error{refused, nil, refused}, "p2", 2},
		{"only the last accepted", [3]error{refused, refused, nil}, "p3", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			be := &heldBackend{asked: make(chan protocol.ThreadUpdateParams, 3), answer: make(chan error)}
			st := state.NewAppState(be)
			applied := make(chan func(), 3)
			st.SetAsyncDispatchForTest(func(fn func()) { applied <- fn })
			st.UpsertThread(protocol.Thread{ID: "t", ProjectID: "p0"})
			composer := protocol.Thread{ProjectID: "p0"}
			for _, id := range []string{"p1", "p2", "p3"} {
				st.ChangeThreadSettings(protocol.ThreadUpdateParams{ID: "t", ProjectID: &id}, func(edit func(*protocol.Thread)) { edit(&composer) })
				if th, _ := st.FindThread("t"); th.ProjectID != id || composer.ProjectID != id {
					t.Fatalf("picked %s, shown %s and %s", id, th.ProjectID, composer.ProjectID)
				}
			}
			for i, err := range tc.answers {
				select {
				case p := <-be.asked:
					if want := []string{"p1", "p2", "p3"}[i]; *p.ProjectID != want {
						t.Fatalf("change %d is %s, want %s", i, *p.ProjectID, want)
					}
				case <-time.After(10 * time.Second):
					t.Fatalf("change %d was not sent", i)
				}
				if len(be.asked) != 0 {
					t.Fatal("two changes are with the hub at once")
				}
				be.answer <- err
				(<-applied)()
			}
			if th, _ := st.FindThread("t"); th.ProjectID != tc.want || composer.ProjectID != tc.want {
				t.Errorf("shown %s and %s, want %s", th.ProjectID, composer.ProjectID, tc.want)
			}
			if len(st.Toasts) != tc.toasts {
				t.Errorf("%d toasts, want %d", len(st.Toasts), tc.toasts)
			}
		})
	}
}
