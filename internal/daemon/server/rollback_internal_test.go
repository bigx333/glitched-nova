package server

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

func TestFailedCaptainKeepsSecretsWithRollbackCopy(t *testing.T) {
	s, _ := startInternalHub(t)
	th, err := s.store.CreateThread(t.Context(), protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain})
	if err != nil {
		t.Fatal(err)
	}
	vault := s.engine.Vault()
	if err := vault.Put(th.ID, map[string]string{"EXAMPLE": "saved"}); err != nil {
		t.Fatal(err)
	}
	copyDir := filepath.Join(s.store.DataDir(), "snapshots", th.ID, "undo_late")
	if err := os.MkdirAll(copyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	s.engine.AddOnThreadStop(func(id string) string {
		if id == th.ID {
			t.Error("stopped the Captain before checking its copies")
		}
		return ""
	})
	s.cleanupFailedNewbornCaptain(newbornCaptainWatch{id: th.ID}, "startup failed")
	if _, err := s.store.GetThread(t.Context(), th.ID); err != nil {
		t.Fatalf("the Captain is gone: %v", err)
	}
	if got := vault.Values(th.ID)["EXAMPLE"]; got != "saved" {
		t.Error("the Captain lost its secret")
	}
}

// Its subagents go with a Captain that failed to start, so their copies count too.
func TestFailedCaptainKeepsSubagentWithRollbackCopy(t *testing.T) {
	s, _ := startInternalHub(t)
	ctx := t.Context()
	captain, err := s.store.CreateThread(ctx, protocol.ThreadCreateParams{})
	if err != nil {
		t.Fatal(err)
	}
	child, err := s.store.CreateSubagentDraft(ctx, protocol.ThreadCreateParams{ParentThreadID: captain.ID, InitialPrompt: "go"})
	if err != nil {
		t.Fatal(err)
	}
	// A Captain can't start any today, but one from before may have them.
	if _, err := s.store.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE threads SET kind = 'captain' WHERE id = ?`, Args: []any{captain.ID}}}); err != nil {
		t.Fatal(err)
	}
	copyDir := filepath.Join(s.store.DataDir(), "snapshots", child.ID, "undo_late")
	if err := os.MkdirAll(copyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	left := func() (n int) {
		for _, id := range []string{captain.ID, child.ID} {
			if _, err := s.store.GetThread(ctx, id); err == nil {
				n++
			}
		}
		return n
	}
	s.cleanupFailedNewbornCaptain(newbornCaptainWatch{id: captain.ID}, "startup failed")
	if n := left(); n != 2 {
		t.Fatalf("%d of the two threads are left", n)
	}
	if err := os.RemoveAll(copyDir); err != nil {
		t.Fatal(err)
	}
	s.cleanupFailedNewbornCaptain(newbornCaptainWatch{id: captain.ID}, "startup failed")
	if n := left(); n != 0 {
		t.Errorf("%d of the two threads are left without anything to lose", n)
	}
}
