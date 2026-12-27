package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// Codex and Antigravity number their questions from the start in each process.
func TestQuestionsWithTheSameNumberAllShow(t *testing.T) {
	ctx := context.Background()
	ask := provider.MockTurnScript{Requests: []provider.MockRequestScript{{ID: "codex_req_0", Kind: protocol.RequestKindPermission, Title: "Allow?"}}, TextChunks: []string{"done"}}
	eng, st, mock := newMockEngine(t, ask)
	pending := func(threadID string) []protocol.RuntimeRequest {
		reqs, _ := st.ListRuntimeRequests(ctx, protocol.RequestListParams{ThreadID: threadID, Status: protocol.RequestStatusPending})
		return reqs
	}
	var threads []string
	for _, title := range []string{"A", "B"} {
		th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: title, ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
		if err != nil {
			t.Fatal(err)
		}
		threads = append(threads, th.ID)
		if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "go"}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 3*time.Second, func() bool { return len(pending(th.ID)) == 1 }, "the question of thread "+title+" doesn't show")
	}
	if _, err := eng.RespondRequest(ctx, "", protocol.RequestResolveParams{ID: pending(threads[1])[0].ID, Resolution: protocol.RuntimeRequestResolution{Decision: "allow"}}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		s := runStatuses(st, threads[1])
		return s[0] == protocol.RunStatusCompleted
	}, "the answer didn't reach the agent")
	if len(pending(threads[0])) != 1 || len(mock.Sessions()) != 2 {
		t.Fatal("the answer closed another thread's question")
	}
}

// The agent can take a question back, as when its time ran out.
func TestQuestionTakenBackLetsTheThreadWork(t *testing.T) {
	ctx := context.Background()
	eng, st, _ := newMockEngine(t, provider.MockTurnScript{WaitUntilStopped: true})
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "go"}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 3*time.Second, func() bool { return eng.HasActiveRun(th.ID) }, "no turn")
	eng.sessionsMu.Lock()
	as := eng.sessions[th.ID]
	eng.sessionsMu.Unlock()
	tell := func(status protocol.RuntimeRequestStatus) {
		eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventRuntimeRequest, RuntimeRequest: &provider.RuntimeRequestEvent{
			Request: protocol.RuntimeRequest{ID: "r1", Kind: protocol.RequestKindPermission, Status: status, Title: "Allow?"}}})
	}
	status := func() protocol.ThreadStatus { got, _ := st.GetThread(ctx, th.ID); return got.Status }
	tell(protocol.RequestStatusPending)
	if status() != protocol.ThreadStatusWaiting {
		t.Fatalf("with an open question the thread is %s", status())
	}
	tell(protocol.RequestStatusCanceled)
	if got, _ := st.GetThread(ctx, th.ID); got.Status != protocol.ThreadStatusWorking || got.NeedsAttention {
		t.Fatalf("after it was taken back the thread is %s, needs attention %v", got.Status, got.NeedsAttention)
	}
	if got, _ := st.GetRuntimeRequest(ctx, "r1"); got.Status == protocol.RequestStatusPending {
		t.Fatal("the question is still open")
	}
}

func TestLostConversationIsToldWhatWasSaid(t *testing.T) {
	ctx := context.Background()
	adapter := &resumeTestAdapter{}
	eng, st, th := newRaceEngine(t, adapter)
	runMockTurn(t, eng, st, protocol.MessageSendParams{ThreadID: th.ID, Text: "the secret word is xyzzy"}, 1)
	if err := eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: th.ID, Teardown: true}); err != nil {
		t.Fatal(err)
	}
	adapter.mu.Lock()
	adapter.forgets = true
	adapter.mu.Unlock()
	runMockTurn(t, eng, st, protocol.MessageSendParams{ThreadID: th.ID, Text: "which word?"}, 2)
	msgs, _ := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID})
	if last := msgs.Messages[len(msgs.Messages)-1].Text; !strings.Contains(last, "xyzzy") { // it repeats what it was sent
		t.Fatalf("the new conversation was sent only %q", last)
	}
}
