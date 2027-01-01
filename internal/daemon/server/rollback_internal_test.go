package server

import (
	"os"
	"path/filepath"
	"testing"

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
