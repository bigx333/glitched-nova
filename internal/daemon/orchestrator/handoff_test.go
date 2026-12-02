package orchestrator

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

func TestHandoff_MidThreadProviderSwitchInjectsSummaryWithoutMutatingUserMessage(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	reg := provider.NewRegistry()
	provA := provider.NewMockAdapter(
		provider.MockTurnScript{
			TextChunks: []string{"Inspected token parser and found missing rotation check."},
			Tools: []provider.MockToolScript{
				{
					ItemID:       "item_a_edit_1",
					ToolName:     "edit_file",
					Kind:         protocol.TurnItemFileEdit,
					Title:        "Update internal/auth/token.go",
					TouchedPaths: []string{"internal/auth/token.go"},
					OutputChunks: []string{"updated 14 lines"},
				},
			},
			Outcome: "settled",
		},
		provider.MockTurnScript{
			TextChunks: []string{"Added refresh token rotation and verified unit tests."},
			Outcome:    "settled",
		},
	)
	provA.SetDriverID("mock-a")

	provB := provider.NewMockAdapter(
		provider.MockTurnScript{
			TextChunks: []string{"Integration tests added on provider B."},
			Outcome:    "settled",
		},
		provider.MockTurnScript{
			TextChunks: []string{"Follow-up on same live B session."},
			Outcome:    "settled",
		},
		provider.MockTurnScript{
			TextChunks: []string{"Follow-up on resumed B session."},
			Outcome:    "settled",
		},
	)
	provB.SetDriverID("mock-b")

	reg.Register(provA)
	reg.Register(provB)

	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           reg,
		EffectPollInterval: 15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Title:        "Auth Rotation Refactor",
		ProviderID:   "mock-a",
		ModelID:      "mock-sonnet",
		BaseBranch:   "feat/auth-rotation",
		WorktreePath: "/tmp/wt-auth-rotation",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	// Turn 1 on mock-a (fresh thread -> MUST NOT inject handoff).
	if _, err := eng.SendMessage(ctx, "sw-1", protocol.MessageSendParams{
		ThreadID:   th.ID,
		Text:       "Inspect internal/auth/token.go for rotation bugs",
		ProviderID: "mock-a",
	}); err != nil {
		t.Fatalf("Turn 1 SendMessage: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		runs, _ := st.ListRuns(ctx, th.ID)
		return len(runs) == 1 && runs[0].Status == protocol.RunStatusCompleted
	}, "turn 1 on mock-a did not complete")

	// Turn 2 on mock-a (same live session -> MUST NOT inject handoff).
	if _, err := eng.SendMessage(ctx, "sw-2", protocol.MessageSendParams{
		ThreadID:   th.ID,
		Text:       "Implement refresh rotation",
		ProviderID: "mock-a",
	}); err != nil {
		t.Fatalf("Turn 2 SendMessage: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		runs, _ := st.ListRuns(ctx, th.ID)
		return len(runs) == 2 && runs[1].Status == protocol.RunStatusCompleted
	}, "turn 2 on mock-a did not complete")

	aTurns := provA.Sessions()[0].SentTurns()
	if len(aTurns) != 2 {
		t.Fatalf("expected 2 turns on mock-a, got %d", len(aTurns))
	}
	for i, turn := range aTurns {
		if strings.Contains(turn.Text, "Context handoff (full_thread_summary)") {
			t.Fatalf("turn %d on mock-a should NOT contain handoff preamble, got:\n%s", i+1, turn.Text)
		}
	}

	// Turn 3: mid-thread switch from mock-a -> mock-b (no prior session for mock-b -> MUST inject handoff).
	turn3Prompt := "Now write integration tests for token rotation"
	sendRes, err := eng.SendMessage(ctx, "sw-3", protocol.MessageSendParams{
		ThreadID:   th.ID,
		Text:       turn3Prompt,
		ProviderID: "mock-b",
		ModelID:    "mock-sonnet",
	})
	if err != nil {
		t.Fatalf("Turn 3 SendMessage: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		runs, _ := st.ListRuns(ctx, th.ID)
		return len(runs) == 3 && runs[2].Status == protocol.RunStatusCompleted
	}, "turn 3 on mock-b did not complete")

	bSessions := provB.Sessions()
	if len(bSessions) != 1 {
		t.Fatalf("expected 1 session on mock-b, got %d", len(bSessions))
	}
	if bSessions[0].Request().ProviderSessionID != "" {
		t.Fatalf("expected cold session (empty ProviderSessionID) on mock-b, got %q", bSessions[0].Request().ProviderSessionID)
	}
	bTurn1Text := bSessions[0].SentTurns()[0].Text
	for _, want := range []string{
		"Context handoff (full_thread_summary)",
		"Previous provider(s): mock-a",
		"New provider: mock-b",
		"Auth Rotation Refactor",
		"feat/auth-rotation",
		"/tmp/wt-auth-rotation",
		"Inspect internal/auth/token.go for rotation bugs",
		"Inspected token parser and found missing rotation check.",
		"internal/auth/token.go",
		"Implement refresh rotation",
		"Added refresh token rotation and verified unit tests.",
		turn3Prompt,
	} {
		if !strings.Contains(bTurn1Text, want) {
			t.Fatalf("expected mock-b first prompt to contain %q, got:\n%s", want, bTurn1Text)
		}
	}

	// Verify persisted user message in SQLite is clean (NOT mutated with handoff preamble).
	persistedMsg, err := st.GetMessage(ctx, sendRes.Message.ID)
	if err != nil {
		t.Fatalf("GetMessage turn 3 user msg: %v", err)
	}
	if persistedMsg.Text != turn3Prompt {
		t.Fatalf("persisted user message was mutated: got %q, want %q", persistedMsg.Text, turn3Prompt)
	}

	// Turn 4 on mock-b (same live session) -> MUST NOT re-inject handoff.
	turn4Prompt := "Also cover expired tokens"
	if _, err := eng.SendMessage(ctx, "sw-4", protocol.MessageSendParams{
		ThreadID:   th.ID,
		Text:       turn4Prompt,
		ProviderID: "mock-b",
	}); err != nil {
		t.Fatalf("Turn 4 SendMessage: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		runs, _ := st.ListRuns(ctx, th.ID)
		return len(runs) == 4 && runs[3].Status == protocol.RunStatusCompleted
	}, "turn 4 on mock-b did not complete")

	if got := provB.Sessions()[0].SentTurns()[1].Text; got != turn4Prompt {
		t.Fatalf("turn 4 on live mock-b session should not inject handoff: got %q, want %q", got, turn4Prompt)
	}

	// Teardown mock-b and send Turn 5 on mock-b -> resumes existing B session (resumeID != ""), MUST NOT inject handoff.
	if err := eng.StopThread(ctx, "stop-b", protocol.ThreadStopParams{ThreadID: th.ID, Teardown: true}); err != nil {
		t.Fatalf("StopThread teardown: %v", err)
	}
	turn5Prompt := "Run go test across auth package"
	if _, err := eng.SendMessage(ctx, "sw-5", protocol.MessageSendParams{
		ThreadID:   th.ID,
		Text:       turn5Prompt,
		ProviderID: "mock-b",
	}); err != nil {
		t.Fatalf("Turn 5 SendMessage: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		runs, _ := st.ListRuns(ctx, th.ID)
		return len(runs) == 5 && runs[4].Status == protocol.RunStatusCompleted
	}, "turn 5 resumed on mock-b did not complete")

	bSessions = provB.Sessions()
	if len(bSessions) != 2 {
		t.Fatalf("expected 2 sessions on mock-b after teardown+resume, got %d", len(bSessions))
	}
	if bSessions[1].Request().ProviderSessionID == "" {
		t.Fatalf("expected resumed ProviderSessionID on mock-b session 2")
	}
	if got := bSessions[1].SentTurns()[0].Text; got != turn5Prompt {
		t.Fatalf("resumed turn 5 on mock-b should NOT inject handoff: got %q, want %q", got, turn5Prompt)
	}
}

func TestHandoff_SameProviderResumeDoesNotInjectHandoff(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	reg := provider.NewRegistry()
	provA := provider.NewMockAdapter(
		provider.MockTurnScript{TextChunks: []string{"First reply on A."}, Outcome: "settled"},
		provider.MockTurnScript{TextChunks: []string{"Resumed reply on A."}, Outcome: "settled"},
	)
	provA.SetDriverID("mock-a")
	reg.Register(provA)

	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           reg,
		EffectPollInterval: 15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	th, _ := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Title:      "Same Provider Resume",
		ProviderID: "mock-a",
		ModelID:    "mock-sonnet",
	})

	_, _ = eng.SendMessage(ctx, "same-1", protocol.MessageSendParams{ThreadID: th.ID, Text: "Hello A"})
	waitUntil(t, 3*time.Second, func() bool {
		runs, _ := st.ListRuns(ctx, th.ID)
		return len(runs) == 1 && runs[0].Status == protocol.RunStatusCompleted
	}, "turn 1 did not complete")

	_ = eng.StopThread(ctx, "same-stop", protocol.ThreadStopParams{ThreadID: th.ID, Teardown: true})

	_, _ = eng.SendMessage(ctx, "same-2", protocol.MessageSendParams{ThreadID: th.ID, Text: "Continue on A"})
	waitUntil(t, 3*time.Second, func() bool {
		runs, _ := st.ListRuns(ctx, th.ID)
		return len(runs) == 2 && runs[1].Status == protocol.RunStatusCompleted
	}, "turn 2 did not complete")

	sessions := provA.Sessions()
	if len(sessions) != 2 {
		t.Fatalf("expected 2 sessions on mock-a, got %d", len(sessions))
	}
	if sessions[1].Request().ProviderSessionID == "" {
		t.Fatalf("expected non-empty resume ProviderSessionID on second session")
	}
	if got := sessions[1].SentTurns()[0].Text; got != "Continue on A" {
		t.Fatalf("resumed same-provider turn must not inject handoff, got:\n%s", got)
	}
}

func TestHandoff_LargeTranscriptRespectsCharBudgetAndListsOmittedItemIDs(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	reg := provider.NewRegistry()
	// Script 5 turns on mock-a: earlier turns with long text + recent turn with huge message & large tool output.
	hugeReply := "HUGE_REPLY_START " + strings.Repeat("detailed analysis line. ", 400) + " HUGE_REPLY_END"
	bigToolOut := "TEST_LOG_START " + strings.Repeat("PASS pkg/foo/bar_test.go\n", 120) + "TEST_LOG_END"
	longEarlierUser := "EARLIER_USER " + strings.Repeat("requirement detail ", 40)
	longEarlierAssist := "EARLIER_ASSIST " + strings.Repeat("implementation note ", 40)

	provA := provider.NewMockAdapter(
		provider.MockTurnScript{
			TextChunks: []string{longEarlierAssist},
			Tools: []provider.MockToolScript{
				{
					ItemID:       "item_earlier_cmd",
					ToolName:     "bash",
					Kind:         protocol.TurnItemCommand,
					Title:        "go test ./early/...",
					OutputChunks: []string{strings.Repeat("early test output\n", 30)},
				},
			},
			Outcome: "settled",
		},
		provider.MockTurnScript{TextChunks: []string{"Second turn concise reply."}, Outcome: "settled"},
		provider.MockTurnScript{TextChunks: []string{"Third turn concise reply."}, Outcome: "settled"},
		provider.MockTurnScript{
			TextChunks: []string{hugeReply},
			Tools: []provider.MockToolScript{
				{
					ItemID:       "item_big_tool_output",
					ToolName:     "bash",
					Kind:         protocol.TurnItemCommand,
					Title:        "go test -v ./...",
					OutputChunks: []string{bigToolOut},
				},
			},
			Outcome: "settled",
		},
	)
	provA.SetDriverID("mock-a")

	provB := provider.NewMockAdapter(
		provider.MockTurnScript{TextChunks: []string{"Got bounded handoff on B."}, Outcome: "settled"},
	)
	provB.SetDriverID("mock-b")
	reg.Register(provA)
	reg.Register(provB)

	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           reg,
		EffectPollInterval: 15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	const charBudget = 3200
	eng.SetHandoffConfig(HandoffConfig{
		CharBudget:  charBudget,
		RecentTurns: 2,
	})
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	th, _ := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Title:      "Large Transcript Handoff",
		ProviderID: "mock-a",
		ModelID:    "mock-sonnet",
		BaseBranch: "main",
	})

	prompts := []string{
		longEarlierUser,
		"Second user prompt",
		"Third user prompt",
		"Fourth user prompt triggering huge output",
	}
	for i, text := range prompts {
		_, err := eng.SendMessage(ctx, fmt.Sprintf("lg-%d", i+1), protocol.MessageSendParams{
			ThreadID:   th.ID,
			Text:       text,
			ProviderID: "mock-a",
		})
		if err != nil {
			t.Fatalf("send turn %d: %v", i+1, err)
		}
		wantRuns := i + 1
		waitUntil(t, 3*time.Second, func() bool {
			runs, _ := st.ListRuns(ctx, th.ID)
			return len(runs) == wantRuns && runs[wantRuns-1].Status == protocol.RunStatusCompleted
		}, fmt.Sprintf("turn %d on mock-a did not complete", wantRuns))
	}

	// Capture message IDs before switching so we can assert exact omitted itemId references.
	beforeSwitch, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	var hugeAssistID string
	for _, m := range beforeSwitch.Messages {
		if m.Role == protocol.RoleAssistant && strings.Contains(m.Text, "HUGE_REPLY_START") {
			hugeAssistID = m.ID
		}
	}
	if hugeAssistID == "" {
		t.Fatalf("could not find huge assistant message ID")
	}

	// Switch to mock-b.
	const finalPrompt = "Continue from the test failures"
	if _, err := eng.SendMessage(ctx, "lg-switch", protocol.MessageSendParams{
		ThreadID:   th.ID,
		Text:       finalPrompt,
		ProviderID: "mock-b",
	}); err != nil {
		t.Fatalf("switch SendMessage: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		runs, _ := st.ListRuns(ctx, th.ID)
		return len(runs) == 5 && runs[4].Status == protocol.RunStatusCompleted
	}, "switched turn on mock-b did not complete")

	bText := provB.Sessions()[0].SentTurns()[0].Text
	sep := "\n\n---\n\nCurrent user message:\n"
	idx := strings.Index(bText, sep)
	if idx < 0 {
		t.Fatalf("expected handoff separator in mock-b prompt, got:\n%s", bText)
	}
	preamble := bText[:idx]
	if gotRunes := utf8.RuneCountInString(preamble); gotRunes > charBudget {
		t.Fatalf("handoff preamble exceeded charBudget: got %d runes > %d\npreamble:\n%s", gotRunes, charBudget, preamble)
	}

	for _, want := range []string{
		"Context handoff (full_thread_summary)",
		"## Earlier turns summary",
		"## Recent turns (intact)",
		"## Omitted or truncated items",
		"nova_thread_read_item(itemId, textOffset)",
		"item_big_tool_output",
		"item_earlier_cmd",
		hugeAssistID,
		fmt.Sprintf("%d chars", utf8.RuneCountInString(hugeReply)),
	} {
		if !strings.Contains(preamble, want) {
			t.Fatalf("expected bounded handoff preamble to contain %q, got:\n%s", want, preamble)
		}
	}
}
