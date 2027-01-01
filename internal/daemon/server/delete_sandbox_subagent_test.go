package server_test

import (
	"errors"
	"testing"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// A thread whose subagent is alone on a sandbox takes the sandbox with it, without
// starting it and also if it doesn't answer.
func TestDeletingAThreadLeavesTheSandboxOfItsSubagentAsleep(t *testing.T) {
	for _, state := range []string{"asleep", "unreachable"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			h := newSandboxHub(t, protocol.SandboxProviderDocker, false)
			st := h.hub.Store()
			host, err := st.GetHost(h.ctx, h.hostID)
			if err != nil {
				t.Fatal(err)
			}
			host.Sandbox.Ephemeral = true
			if _, err := st.UpsertHost(h.ctx, host); err != nil {
				t.Fatal(err)
			}
			parent, err := h.cli.ThreadCreate(h.ctx, protocol.ThreadCreateParams{Title: "Parent", WorktreeMode: "scratch"})
			if err != nil {
				t.Fatal(err)
			}
			child, err := st.CreateSubagentDraft(h.ctx, protocol.ThreadCreateParams{HostID: h.hostID, ParentThreadID: parent.ID, Title: "Child", InitialPrompt: "Go"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.WriteTx(h.ctx, []sqlite.Statement{{SQL: `UPDATE subagent_states SET started_at = 1, rest_state = 'done' WHERE thread_id = ?`, Args: []any{child.ID}}}); err != nil {
				t.Fatal(err)
			}
			if state == "asleep" {
				if _, err := h.cli.SandboxStop(h.ctx, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderDocker, SandboxID: h.sbID}); err != nil {
					t.Fatal(err)
				}
			} else {
				_ = h.peer.Shutdown(h.ctx)
			}
			starts := h.adapter.startCalls.Load()
			var goes protocol.ThreadDeletePreviewResult
			if err := h.cli.Call(h.ctx, protocol.MethodThreadDeletePreview, protocol.ThreadDeletePreviewParams{IDs: []string{parent.ID}}, &goes); err != nil || len(goes.Sandboxes) != 1 {
				t.Fatalf("the preview has %+v, %v", goes, err)
			}
			yes := protocol.ThreadDeleteParams{ID: parent.ID, Agreed: []string{goes.Sandboxes[0].AgreeID()}}
			for _, l := range goes.Losses {
				yes.Agreed = append(yes.Agreed, l.ID)
			}
			if _, err := h.cli.ThreadDeleteWith(h.ctx, yes); err != nil {
				t.Fatal(err)
			}
			if _, err := st.GetThread(h.ctx, parent.ID); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("the thread: %v", err)
			}
			if got := h.adapter.startCalls.Load() - starts; got != 0 {
				t.Errorf("the sandbox was started %d times", got)
			}
			if h.adapter.deleteCalls.Load() != 1 {
				t.Error("the sandbox is left")
			}
		})
	}
}
