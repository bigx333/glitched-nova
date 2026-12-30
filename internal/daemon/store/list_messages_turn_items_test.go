package store

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestListMessagesScopesTurnItemsToPageAndActiveRun(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, Options{DBPath: filepath.Join(t.TempDir(), "nova.sqlite")})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Captain History"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	base := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	at := func(sec int) time.Time { return base.Add(time.Duration(sec) * time.Second) }

	// Unlinked notification before the very first message.
	if _, err := st.UpsertTurnItem(ctx, protocol.TurnItem{
		ID:        "ntf-before-first",
		ThreadID:  th.ID,
		Kind:      protocol.TurnItemKindNotification,
		Phase:     protocol.TurnPhaseDone,
		ToolName:  "agent_notification",
		Title:     "Before first message",
		CreatedAt: at(1),
	}); err != nil {
		t.Fatalf("UpsertTurnItem pre-first: %v", err)
	}

	// Create 6 turns (12 messages: u1/a1 .. u6/a6) with per-message and per-run
	// turn items, plus unlinked notifications between turns.
	for turn := 1; turn <= 6; turn++ {
		runID := fmt.Sprintf("run-%d", turn)
		uTime := at(turn * 10)
		aTime := at(turn*10 + 4)

		if _, err := st.CreateMessage(ctx, protocol.Message{
			ID:        fmt.Sprintf("u%d", turn),
			ThreadID:  th.ID,
			RunID:     runID,
			Role:      protocol.RoleUser,
			Status:    "complete",
			Text:      fmt.Sprintf("prompt %d", turn),
			CreatedAt: uTime,
		}); err != nil {
			t.Fatalf("CreateMessage u%d: %v", turn, err)
		}
		if _, err := st.CreateMessage(ctx, protocol.Message{
			ID:        fmt.Sprintf("a%d", turn),
			ThreadID:  th.ID,
			RunID:     runID,
			Role:      protocol.RoleAssistant,
			Status:    "complete",
			Text:      fmt.Sprintf("reply %d", turn),
			CreatedAt: aTime,
		}); err != nil {
			t.Fatalf("CreateMessage a%d: %v", turn, err)
		}
		// Message-linked tool item.
		if _, err := st.UpsertTurnItem(ctx, protocol.TurnItem{
			ID:        fmt.Sprintf("ti-msg-%d", turn),
			ThreadID:  th.ID,
			RunID:     runID,
			MessageID: fmt.Sprintf("a%d", turn),
			Ordinal:   1,
			Kind:      protocol.TurnItemCommand,
			Phase:     protocol.TurnPhaseDone,
			Title:     fmt.Sprintf("cmd %d", turn),
			CreatedAt: at(turn*10 + 1),
		}); err != nil {
			t.Fatalf("UpsertTurnItem msg %d: %v", turn, err)
		}
		// Run-linked (message_id empty) steered notification item.
		if _, err := st.UpsertTurnItem(ctx, protocol.TurnItem{
			ID:        fmt.Sprintf("ti-run-%d", turn),
			ThreadID:  th.ID,
			RunID:     runID,
			Ordinal:   2,
			Kind:      protocol.TurnItemKindNotification,
			Phase:     protocol.TurnPhaseDone,
			ToolName:  "agent_notification",
			Title:     fmt.Sprintf("run notif %d", turn),
			CreatedAt: at(turn*10 + 2),
		}); err != nil {
			t.Fatalf("UpsertTurnItem run %d: %v", turn, err)
		}
		// Standalone unlinked notification after the turn.
		if _, err := st.UpsertTurnItem(ctx, protocol.TurnItem{
			ID:        fmt.Sprintf("ntf-after-%d", turn),
			ThreadID:  th.ID,
			Kind:      protocol.TurnItemKindNotification,
			Phase:     protocol.TurnPhaseDone,
			ToolName:  "agent_notification",
			Title:     fmt.Sprintf("standalone notif %d", turn),
			CreatedAt: at(turn*10 + 6),
		}); err != nil {
			t.Fatalf("UpsertTurnItem standalone %d: %v", turn, err)
		}
	}

	// Active run with a completed item and a running item (no assistant message yet).
	if err := st.UpdateThreadRuntimeState(ctx, th.ID, protocol.ThreadStatusWorking, "run-active", false); err != nil {
		t.Fatalf("UpdateThreadRuntimeState: %v", err)
	}
	if _, err := st.UpsertTurnItem(ctx, protocol.TurnItem{
		ID:        "ti-active-done",
		ThreadID:  th.ID,
		RunID:     "run-active",
		Ordinal:   1,
		Kind:      protocol.TurnItemCommand,
		Phase:     protocol.TurnPhaseDone,
		Title:     "active done",
		CreatedAt: at(70),
	}); err != nil {
		t.Fatalf("UpsertTurnItem active done: %v", err)
	}
	if _, err := st.UpsertTurnItem(ctx, protocol.TurnItem{
		ID:        "ti-live-running",
		ThreadID:  th.ID,
		RunID:     "run-other-live",
		Ordinal:   1,
		Kind:      protocol.TurnItemCommand,
		Phase:     protocol.TurnPhaseRunning,
		Title:     "still running",
		CreatedAt: at(71),
	}); err != nil {
		t.Fatalf("UpsertTurnItem live running: %v", err)
	}

	idsOf := func(items []protocol.TurnItem) []string {
		out := make([]string, len(items))
		for i, it := range items {
			out[i] = it.ID
		}
		return out
	}

	// 1. Latest page with limit=1 returns ONLY turn 6's items + active/live items
	//    + unlinked notifications at/after a6 (none from turns 1..5).
	page1, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 1})
	if err != nil {
		t.Fatalf("ListMessages limit=1: %v", err)
	}
	if !page1.HasMore || len(page1.Messages) != 1 || page1.Messages[0].ID != "a6" {
		t.Fatalf("unexpected limit=1 messages: %+v", page1.Messages)
	}
	wantPage1 := []string{"ti-msg-6", "ti-run-6", "ntf-after-6", "ti-active-done", "ti-live-running"}
	if got := idsOf(page1.TurnItems); !slices.Equal(got, wantPage1) {
		t.Fatalf("limit=1 TurnItems = %v, want %v", got, wantPage1)
	}

	// 2. Older middle page (BeforeID=u6, Limit=2 -> u5, a5) returns ONLY turn 5's
	//    items and in-window unlinked notifications (no active/live items, no turns 1..4 or 6).
	midPage, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, BeforeID: "u6", Limit: 2})
	if err != nil {
		t.Fatalf("ListMessages middle page: %v", err)
	}
	if !midPage.HasMore || len(midPage.Messages) != 2 || midPage.Messages[0].ID != "u5" || midPage.Messages[1].ID != "a5" {
		t.Fatalf("unexpected middle page messages: %+v", midPage.Messages)
	}
	wantMid := []string{"ti-msg-5", "ti-run-5", "ntf-after-5"}
	if got := idsOf(midPage.TurnItems); !slices.Equal(got, wantMid) {
		t.Fatalf("middle page TurnItems = %v, want %v", got, wantMid)
	}

	// 3. Oldest page (BeforeID=u2, Limit=4 -> u1, a1, HasMore=false) includes
	//    turn 1's items AND pre-first-message unlinked notification.
	oldestPage, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, BeforeID: "u2", Limit: 4})
	if err != nil {
		t.Fatalf("ListMessages oldest page: %v", err)
	}
	if oldestPage.HasMore || len(oldestPage.Messages) != 2 || oldestPage.Messages[0].ID != "u1" {
		t.Fatalf("unexpected oldest page messages: %+v", oldestPage.Messages)
	}
	wantOldest := []string{"ntf-before-first", "ti-msg-1", "ti-run-1", "ntf-after-1"}
	if got := idsOf(oldestPage.TurnItems); !slices.Equal(got, wantOldest) {
		t.Fatalf("oldest page TurnItems = %v, want %v", got, wantOldest)
	}

	// 4. Split run across multiple assistant messages: limit=1 returning only the
	//    second assistant message must NOT pull message-linked items from the first.
	splitTh, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Split Run"})
	if err != nil {
		t.Fatalf("CreateThread split: %v", err)
	}
	for _, m := range []protocol.Message{
		{ID: "sa1", ThreadID: splitTh.ID, RunID: "run-split", Role: protocol.RoleAssistant, Status: "complete", Text: "part 1", CreatedAt: at(200)},
		{ID: "sa2", ThreadID: splitTh.ID, RunID: "run-split", Role: protocol.RoleAssistant, Status: "complete", Text: "part 2", CreatedAt: at(210)},
	} {
		if _, err := st.CreateMessage(ctx, m); err != nil {
			t.Fatalf("CreateMessage %s: %v", m.ID, err)
		}
	}
	for _, it := range []protocol.TurnItem{
		{ID: "ti-sa1", ThreadID: splitTh.ID, RunID: "run-split", MessageID: "sa1", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone, CreatedAt: at(199)},
		{ID: "ti-sa2", ThreadID: splitTh.ID, RunID: "run-split", MessageID: "sa2", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone, CreatedAt: at(209)},
	} {
		if _, err := st.UpsertTurnItem(ctx, it); err != nil {
			t.Fatalf("UpsertTurnItem %s: %v", it.ID, err)
		}
	}
	splitPage, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: splitTh.ID, Limit: 1})
	if err != nil {
		t.Fatalf("ListMessages split: %v", err)
	}
	if got := idsOf(splitPage.TurnItems); !slices.Equal(got, []string{"ti-sa2"}) {
		t.Fatalf("split-run limit=1 TurnItems = %v, want [ti-sa2]", got)
	}

	// 5. Cursor before the very first message returns empty messages and empty turn items.
	emptyBefore, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, BeforeID: "u1", Limit: 10})
	if err != nil {
		t.Fatalf("ListMessages before u1: %v", err)
	}
	if len(emptyBefore.Messages) != 0 || len(emptyBefore.TurnItems) != 0 {
		t.Fatalf("expected empty before u1, got msgs=%d items=%d", len(emptyBefore.Messages), len(emptyBefore.TurnItems))
	}

	// 5. Thread with 0 messages still returns pre-message notification items.
	emptyTh, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "No Messages Yet"})
	if err != nil {
		t.Fatalf("CreateThread empty: %v", err)
	}
	if _, err := st.UpsertTurnItem(ctx, protocol.TurnItem{
		ID:        "ntf-only",
		ThreadID:  emptyTh.ID,
		Kind:      protocol.TurnItemKindNotification,
		Phase:     protocol.TurnPhaseDone,
		ToolName:  "agent_notification",
		Title:     "Pre-message notification",
		CreatedAt: at(100),
	}); err != nil {
		t.Fatalf("UpsertTurnItem ntf-only: %v", err)
	}
	emptyRes, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: emptyTh.ID, Limit: 20})
	if err != nil {
		t.Fatalf("ListMessages empty thread: %v", err)
	}
	if got := idsOf(emptyRes.TurnItems); !slices.Equal(got, []string{"ntf-only"}) {
		t.Fatalf("empty thread TurnItems = %v, want [ntf-only]", got)
	}
}
