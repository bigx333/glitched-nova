package server_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// A thread whose subagent is alone on a sandbox takes the sandbox with it, without
// starting it. If the sandbox can't be reached, an agent may still be at work in it:
// then nothing goes, also no other subagent, until the provider says that it is stopped.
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
			family := []string{parent.ID}
			for _, hostID := range []string{"", h.hostID, ""} {
				child, err := st.CreateSubagentDraft(h.ctx, protocol.ThreadCreateParams{HostID: hostID, ParentThreadID: parent.ID, Title: "Child", InitialPrompt: "Go"})
				if err != nil {
					t.Fatal(err)
				}
				family = append(family, child.ID)
				if _, err := st.WriteTx(h.ctx, []sqlite.Statement{{SQL: `UPDATE subagent_states SET started_at = 1, rest_state = 'done' WHERE thread_id = ?`, Args: []any{child.ID}}}); err != nil {
					t.Fatal(err)
				}
			}
			stop := func() {
				t.Helper()
				if _, err := h.cli.SandboxStop(h.ctx, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderDocker, SandboxID: h.sbID}); err != nil {
					t.Fatal(err)
				}
			}
			// The user agrees to all that the hub names.
			remove := func() error {
				t.Helper()
				var goes protocol.ThreadDeletePreviewResult
				if err := h.cli.Call(h.ctx, protocol.MethodThreadDeletePreview, protocol.ThreadDeletePreviewParams{IDs: []string{parent.ID}}, &goes); err != nil || len(goes.Sandboxes) != 1 {
					t.Fatalf("the preview has %+v, %v", goes, err)
				}
				yes := protocol.ThreadDeleteParams{ID: parent.ID, Agreed: []string{goes.Sandboxes[0].AgreeID()}}
				for _, l := range goes.Losses {
					yes.Agreed = append(yes.Agreed, l.ID)
				}
				_, err := h.cli.ThreadDeleteWith(h.ctx, yes)
				return err
			}
			starts := h.adapter.startCalls.Load()
			if state == "asleep" {
				stop()
			} else {
				_ = h.peer.Shutdown(h.ctx)
				if err := remove(); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("The sandbox %q could not be deleted: ", host.Name)+"Nova can't reach this sandbox, so an agent may still be at work in it. Stop the sandbox first") {
					t.Fatalf("the deletion with an unreachable sandbox: %v", err)
				}
				for _, id := range family {
					if _, err := st.GetThread(h.ctx, id); err != nil {
						t.Errorf("thread %s after the refusal: %v", id, err)
					}
				}
				if _, err := st.GetHost(h.ctx, h.hostID); err != nil || h.adapter.deleteCalls.Load() != 0 {
					t.Errorf("the sandbox after the refusal: %v, %d deletes", err, h.adapter.deleteCalls.Load())
				}
				stop()
			}
			if err := remove(); err != nil {
				t.Fatal(err)
			}
			for _, id := range family {
				if _, err := st.GetThread(h.ctx, id); !errors.Is(err, store.ErrNotFound) {
					t.Errorf("thread %s: %v", id, err)
				}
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
