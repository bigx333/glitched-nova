package server_test

import (
	"encoding/json"
	"strings"
	"testing"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// What an agent sends is from its own thread, whatever it says and wherever the
// recipient runs.
func TestAgentCantSendAsAnotherThread(t *testing.T) {
	for _, where := range []string{"local", "remote"} {
		t.Run(where, func(t *testing.T) {
			ctx := t.Context()
			e := newAgentAccessEnv(t)
			at := e.srv
			if where == "remote" {
				at = startTestServer(t)
				connectTo(t, e.srv, at)
			}
			create := func(srv *server.Server, p protocol.ThreadCreateParams) protocol.Thread {
				t.Helper()
				p.ProviderID, p.ModelID, p.PermissionMode = provider.MockDriverID, "mock-fast", protocol.PermissionFullAccess
				th, err := srv.Store().CreateThread(ctx, p)
				if err != nil {
					t.Fatal(err)
				}
				return th
			}
			captain := create(at, protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain, Title: "Captain"})
			worker := create(at, protocol.ThreadCreateParams{Kind: protocol.ThreadKindSubagent, Title: "Worker", CaptainID: captain.ID, ParentThreadID: captain.ID})
			sender := create(e.srv, protocol.ThreadCreateParams{Title: "Stranger"})
			agent := newAgentClient(t, e.srv, sender.ID)

			res, err := agent.ThreadNotify(ctx, protocol.ThreadNotifyParams{ThreadID: captain.ID, FromThreadID: worker.ID, FromTitle: worker.Title, State: "final", Summary: "All done"})
			if err != nil {
				t.Fatal(err)
			}
			if raw, _ := json.Marshal(res.Item); res.Item.SubThreadID != sender.ID || strings.Contains(string(raw), worker.ID) || strings.Contains(string(raw), "Worker") || !strings.Contains(string(raw), "Stranger") {
				t.Errorf("the message is shown as %s", raw)
			}
			if rows, err := at.Store().ReadQuery(ctx, `SELECT payload_json FROM crew_inbox WHERE thread_id = ?`, worker.ID); err != nil || len(rows.Values) != 0 {
				t.Errorf("reports of the worker: %v, %v", rows.Values, err)
			}

			_, err = agent.RequestCreate(ctx, protocol.RequestCreateParams{ThreadID: worker.ID, Kind: protocol.RequestKindClarify, Title: "May I?"})
			wantForbidden(t, "a card as the worker", err)
			nobody := newConnectedClient(t, e.srv, e.srv.Tokens().Agent, protocol.ScopeAgent)
			_, err = nobody.RequestCreate(ctx, protocol.RequestCreateParams{ThreadID: worker.ID, Kind: protocol.RequestKindClarify, Title: "May I?"})
			wantForbidden(t, "a card without a proven thread", err)
			_, err = agent.RequestCreate(ctx, protocol.RequestCreateParams{ThreadID: sender.ID, Kind: protocol.RequestKindClarify, Title: "May I?"})
			wantOK(t, "a card of its own", err)

			note, err := agent.MemorySave(ctx, protocol.MemorySaveParams{Scope: protocol.MemoryScopeUser, File: "paint.md", Title: "Paint", Body: "Red", SourceThreadID: worker.ID})
			if err != nil || note.SourceThreadID != sender.ID {
				t.Errorf("a memory of it = %+v, %v", note, err)
			}
		})
	}
}
