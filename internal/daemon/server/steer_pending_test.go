package server_test

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// message.list reports a steer the agent has not taken as steerPending, and
// message.interruptSteer delivers it as the next turn.
func TestServer_PendingSteerListedAndInterruptedNow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	noAck := false
	mock := provider.NewMockAdapter(provider.MockTurnScript{
		TextChunks:       []string{"working..."},
		WaitUntilStopped: true,
		AckSteers:        &noAck,
	})
	srv := startTestServer(t, mock)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Busy", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatalf("ThreadCreate: %v", err)
	}
	if _, err := cli.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "Run the long tests"}); err != nil {
		t.Fatalf("MessageSend: %v", err)
	}
	waitFor(t, func() bool { return len(mock.Sessions()) == 1 && len(mock.Sessions()[0].SentTurns()) == 1 }, "turn did not start")

	steered, err := cli.MessageSteer(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "Check the logs instead"})
	if err != nil || steered.Message == nil {
		t.Fatalf("MessageSteer = (%+v, %v)", steered, err)
	}
	msgID := steered.Message.ID
	waitFor(t, func() bool { return len(mock.Sessions()[0].RecordedSteers()) == 1 }, "steer did not reach the provider")

	pending := func() bool {
		res, err := cli.MessageList(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
		if err != nil {
			t.Fatalf("MessageList: %v", err)
		}
		for _, m := range res.Messages {
			if m.ID == msgID {
				return m.SteerPending
			}
		}
		t.Fatalf("steered message %s not listed", msgID)
		return false
	}
	if !pending() {
		t.Fatal("unacked steer not listed as steerPending")
	}

	if _, err := cli.MessageInterruptSteer(ctx, protocol.MessageInterruptSteerParams{ThreadID: th.ID, MessageID: msgID}); err != nil {
		t.Fatalf("MessageInterruptSteer: %v", err)
	}
	if pending() {
		t.Fatal("steer still pending after message.interruptSteer")
	}
	waitFor(t, func() bool {
		var texts []string
		for _, s := range mock.Sessions() {
			for _, turn := range s.SentTurns() {
				texts = append(texts, turn.Text)
			}
		}
		return len(texts) == 2 && texts[1] == "Check the logs instead"
	}, "steer was not delivered as the next turn")
}

func waitFor(t *testing.T, pred func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !pred() {
		if time.Now().After(deadline) {
			t.Fatal(msg)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
