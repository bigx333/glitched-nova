package server_test

import (
	"context"
	"strings"
	"testing"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// busyCardThread starts a turn that goes on until the test allows its
// permission request, and posts a non-blocking card meanwhile.
func busyCardThread(t *testing.T, mock *provider.MockAdapter) (*server.Server, *client.Client, protocol.Thread, protocol.RuntimeRequest) {
	t.Helper()
	ctx := context.Background()
	srv := startTestServer(t, mock)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Busy", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatalf("ThreadCreate: %v", err)
	}
	if _, err := cli.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "work"}); err != nil {
		t.Fatalf("MessageSend: %v", err)
	}
	waitFor(t, func() bool {
		s := mock.Sessions()
		return len(s) == 1 && len(s[0].SentTurns()) == 1 && srv.Engine().HasActiveRun(th.ID)
	}, "the turn did not start")
	card, err := cli.RequestCreate(ctx, protocol.RequestCreateParams{
		ThreadID: th.ID, Kind: protocol.RequestKindClarify, Title: "Approve the plan", ToolName: "clarify_questions",
		Questions: []protocol.ClarifyQuestion{{ID: "q-1", Prompt: "Approve the plan", Options: []protocol.ClarifyOption{{ID: "approve", Label: "Approve it"}}}},
	})
	if err != nil {
		t.Fatalf("RequestCreate: %v", err)
	}
	return srv, cli, *th, *card
}

// The answer to a card that comes while the thread works on something else
// went nowhere: only an idle thread was woken with it.
func TestServer_CardAnswerReachesBusyThread(t *testing.T) {
	t.Parallel()
	mock := provider.NewMockAdapter(provider.MockTurnScript{WaitUntilStopped: true})
	_, cli, _, card := busyCardThread(t, mock)
	if _, err := cli.RequestResolve(context.Background(), protocol.RequestResolveParams{
		ID:         card.ID,
		Resolution: protocol.RuntimeRequestResolution{Decision: "confirm", Answers: map[string][]string{"q-1": {"approve"}}},
	}); err != nil {
		t.Fatalf("RequestResolve: %v", err)
	}
	waitFor(t, func() bool {
		steers := mock.Sessions()[0].RecordedSteers()
		return len(steers) == 1 && strings.Contains(steers[0].Text, "Approve it")
	}, "the answer did not reach the running turn")
}
