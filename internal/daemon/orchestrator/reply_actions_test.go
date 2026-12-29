package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

func TestNovaBasePromptExplainsReplyActionTargets(t *testing.T) {
	prompt := formatNovaBasePrompt(protocol.Thread{ID: "thr_1"})
	for _, want := range []string{
		"`reply_actions`",
		"target: \"subagent\"",
		"come back to this conversation",
		"target: \"thread\"",
		"independent piece of work",
		"nothing runs until the user clicks",
		"before you write the reply text",
		"`[Label](action:<id>)`",
		"inline on the bullet or line",
		"still render below the reply",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("base prompt missing %q:\n%s", want, prompt)
		}
	}
}

func TestNovaBasePromptTreatsMissingGitHubAccessAsSetup(t *testing.T) {
	prompt := formatNovaBasePrompt(protocol.Thread{ID: "thr_1"})
	for _, want := range []string{"that is a setup problem", "Never ask the user for a GitHub token"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("base prompt missing %q", want)
		}
	}
}

func TestActiveTurnContextReportsInFlightTurn(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	adapter := provider.NewMockAdapter(provider.MockTurnScript{
		TextChunks:       []string{"working..."},
		WaitUntilStopped: true,
	})
	eng, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(adapter), EffectPollInterval: 20 * time.Millisecond})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Turn", ProviderID: provider.MockDriverID, ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	if run, msg := eng.ActiveTurnContext(th.ID); run != "" || msg != "" {
		t.Fatalf("idle thread ActiveTurnContext = (%q, %q), want empty", run, msg)
	}
	sent, err := eng.SendMessage(ctx, "cmd-1", protocol.MessageSendParams{ThreadID: th.ID, Text: "Start"})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool { run, _ := eng.ActiveTurnContext(th.ID); return run != "" }, "turn did not start")

	run, msg := eng.ActiveTurnContext(th.ID)
	if sent.Run == nil || run != sent.Run.ID {
		t.Fatalf("ActiveTurnContext run = %q, want %+v", run, sent.Run)
	}
	if msg == "" || (sent.Message != nil && msg == sent.Message.ID) {
		t.Fatalf("ActiveTurnContext message = %q, want the assistant reply ID", msg)
	}

	if err := eng.StopThread(ctx, "cmd-stop", protocol.ThreadStopParams{ThreadID: th.ID}); err != nil {
		t.Fatalf("StopThread: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool { run, _ := eng.ActiveTurnContext(th.ID); return run == "" }, "turn context not cleared after stop")
}
