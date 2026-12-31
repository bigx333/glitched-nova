package orchestrator

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

func TestCaptainReactor_CrewCompletedWakesCaptainWithNotificationTurnItem(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	mock := provider.NewMockAdapter(
		provider.MockTurnScript{
			TextChunks: []string{"Implemented JWT refresh rotation and added unit tests."},
			Outcome:    "settled",
		},
		provider.MockTurnScript{
			TextChunks: []string{"Acknowledged crew completion; moving to integration."},
			Outcome:    "settled",
		},
	)
	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           provider.NewRegistry(mock),
		EffectPollInterval: 15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	reactor := eng.EnableCaptainReactor()
	reactor.SetCoalesceWindow(25 * time.Millisecond)

	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	captain, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Kind:       protocol.ThreadKindCaptain,
		Title:      "Platform Captain",
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-sonnet",
	})
	if err != nil {
		t.Fatalf("create captain: %v", err)
	}
	crew, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Kind:         protocol.ThreadKindThread,
		CaptainID:    captain.ID,
		Title:        "Auth Refresh Worker",
		ProviderID:   provider.MockDriverID,
		ModelID:      "mock-sonnet",
		BaseBranch:   "feat/jwt-refresh",
		WorktreePath: "/tmp/wt-jwt-refresh",
	})
	if err != nil {
		t.Fatalf("create crew: %v", err)
	}

	// Subscribe to Captain realtime stream to verify TableTurnItems hint + DeltaToolActivity.
	sub, err := eng.Hub().SubscribeBeforeSnapshot(ctx, EventFilter{ThreadID: captain.ID}, func(context.Context) (int64, []protocol.RealtimeEvent, error) {
		return 0, nil, nil
	})
	if err != nil {
		t.Fatalf("subscribe captain events: %v", err)
	}
	defer sub.Close()

	var (
		evMu            sync.Mutex
		sawTurnItemHint bool
		sawNotifDelta   bool
	)
	evDone := make(chan struct{})
	go func() {
		defer close(evDone)
		for ev := range sub.Events() {
			evMu.Lock()
			if ev.Type == protocol.RealtimeHint && ev.Hint != nil && ev.Hint.Table == protocol.TableTurnItems {
				sawTurnItemHint = true
			}
			if ev.Type == protocol.RealtimeDelta && ev.Delta != nil && ev.Delta.Kind == protocol.DeltaToolActivity &&
				ev.Delta.ToolActivity != nil && ev.Delta.ToolActivity.Kind == TurnItemKindNotification {
				sawNotifDelta = true
			}
			evMu.Unlock()
		}
	}()

	if _, err := eng.SendMessage(ctx, "crew-1", protocol.MessageSendParams{
		ThreadID: crew.ID,
		Text:     "Implement JWT refresh rotation",
	}); err != nil {
		t.Fatalf("crew SendMessage: %v", err)
	}

	// Wait for Captain to automatically wake and complete its turn.
	waitUntil(t, 4*time.Second, func() bool {
		runs, _ := st.ListRuns(ctx, captain.ID)
		return len(runs) >= 1 && runs[0].Status == protocol.RunStatusCompleted
	}, "captain did not wake and complete after crew finished")

	// Verify structured notification TurnItem on Captain thread.
	items, err := st.ListTurnItems(ctx, captain.ID, "")
	if err != nil {
		t.Fatalf("ListTurnItems: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("expected 1 notification TurnItem on captain, got %d (%+v)", len(items), items)
	}
	ntf := items[0]
	if ntf.Kind != TurnItemKindNotification {
		t.Fatalf("expected TurnItem kind %q, got %q", TurnItemKindNotification, ntf.Kind)
	}
	if ntf.Phase != protocol.TurnPhaseDone {
		t.Fatalf("expected TurnItem phase %q, got %q", protocol.TurnPhaseDone, ntf.Phase)
	}
	if !strings.Contains(ntf.Title, "Auth Refresh Worker") {
		t.Fatalf("expected notification title to mention crew title, got %q", ntf.Title)
	}
	if !strings.Contains(ntf.OutputPreview, "Implemented JWT refresh rotation") {
		t.Fatalf("expected notification preview to include crew summary, got %q", ntf.OutputPreview)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(ntf.InputSummary), &payload); err != nil {
		t.Fatalf("unmarshal notification InputSummary JSON: %v (raw=%q)", err, ntf.InputSummary)
	}
	if payload["fromThreadId"] != crew.ID || payload["fromTitle"] != "Auth Refresh Worker" ||
		payload["status"] != string(protocol.RunStatusCompleted) || payload["state"] != "final" {
		t.Fatalf("unexpected notification InputSummary payload: %+v", payload)
	}

	// Verify Captain timeline was NOT polluted with raw "[agent report from ...]" user bubbles.
	capMsgs, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: captain.ID, Limit: 20})
	if err != nil {
		t.Fatalf("ListMessages captain: %v", err)
	}
	for _, m := range capMsgs.Messages {
		if m.Role == protocol.RoleUser || strings.Contains(m.Text, "[agent report from") {
			t.Fatalf("captain timeline should not contain raw user report bubbles, found: %+v", m)
		}
	}

	// Verify the Captain's provider session received the structured wake prompt.
	var captainPrompt string
	for _, s := range mock.Sessions() {
		if s.Request().ThreadID == captain.ID {
			turns := s.SentTurns()
			if len(turns) > 0 {
				captainPrompt = turns[0].Text
			}
		}
	}
	for _, want := range []string{"[Crew completion notification]", "NOTES.md", crew.ID, "Auth Refresh Worker", "completed", "feat/jwt-refresh", "/tmp/wt-jwt-refresh", "Implemented JWT refresh rotation"} {
		if !strings.Contains(captainPrompt, want) {
			t.Fatalf("expected captain wake prompt to contain %q, got:\n%s", want, captainPrompt)
		}
	}

	// Verify realtime events emitted TableTurnItems hint and DeltaToolActivity.
	waitUntil(t, 2*time.Second, func() bool {
		evMu.Lock()
		defer evMu.Unlock()
		return sawTurnItemHint && sawNotifDelta
	}, "expected TableTurnItems hint and DeltaToolActivity for notification item")
	sub.Close()
	<-evDone
}

func TestCaptainReactor_CrewFailedWakesCaptainWithError(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	// Per-thread routing via mock sessions: crew fails, captain succeeds.
	reg := provider.NewRegistry()
	crewMock := provider.NewMockAdapter(provider.MockTurnScript{
		Outcome: "error",
		Error:   "go test failed: exit status 1 in pkg/auth",
	})
	crewMock.SetDriverID("mock-crew")
	capMock := provider.NewMockAdapter(provider.MockTurnScript{
		TextChunks: []string{"Noted failure; will dispatch fix."},
		Outcome:    "settled",
	})
	capMock.SetDriverID("mock-cap")
	reg.Register(crewMock)
	reg.Register(capMock)

	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           reg,
		EffectPollInterval: 15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	reactor := eng.EnableCaptainReactor()
	reactor.SetCoalesceWindow(20 * time.Millisecond)
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	captain, _ := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Kind:       protocol.ThreadKindCaptain,
		Title:      "CI Captain",
		ProviderID: "mock-cap",
		ModelID:    "mock-sonnet",
	})
	crew, _ := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Kind:       protocol.ThreadKindThread,
		CaptainID:  captain.ID,
		Title:      "Failing Test Worker",
		ProviderID: "mock-crew",
		ModelID:    "mock-sonnet",
	})

	if _, err := eng.SendMessage(ctx, "fail-1", protocol.MessageSendParams{
		ThreadID: crew.ID,
		Text:     "Run tests",
	}); err != nil {
		t.Fatalf("crew SendMessage: %v", err)
	}

	waitUntil(t, 4*time.Second, func() bool {
		runs, _ := st.ListRuns(ctx, captain.ID)
		return len(runs) >= 1 && runs[0].Status == protocol.RunStatusCompleted
	}, "captain did not wake on crew failure")

	items, _ := st.ListTurnItems(ctx, captain.ID, "")
	if len(items) != 1 {
		t.Fatalf("expected 1 failed notification TurnItem, got %d", len(items))
	}
	if items[0].Kind != TurnItemKindNotification || items[0].Phase != protocol.TurnPhaseFailed {
		t.Fatalf("expected failed notification item, got kind=%q phase=%q", items[0].Kind, items[0].Phase)
	}
	if !strings.Contains(items[0].Error, "go test failed: exit status 1") {
		t.Fatalf("expected error detail in TurnItem.Error, got %q", items[0].Error)
	}

	capSessions := capMock.Sessions()
	if len(capSessions) == 0 || len(capSessions[0].SentTurns()) == 0 {
		t.Fatalf("expected captain session to receive failure wake turn")
	}
	prompt := capSessions[0].SentTurns()[0].Text
	if !strings.Contains(prompt, "failed") || !strings.Contains(prompt, "go test failed: exit status 1 in pkg/auth") {
		t.Fatalf("expected error detail in captain wake prompt, got:\n%s", prompt)
	}
}

func TestCaptainReactor_CrewAbortedDoesNotWakeCaptain(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	reg := provider.NewRegistry()
	crewMock := provider.NewMockAdapter(provider.MockTurnScript{
		WaitUntilStopped: true,
	})
	crewMock.SetDriverID("mock-crew")
	capMock := provider.NewMockAdapter()
	capMock.SetDriverID("mock-cap")
	reg.Register(crewMock)
	reg.Register(capMock)

	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           reg,
		EffectPollInterval: 15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	reactor := eng.EnableCaptainReactor()
	reactor.SetCoalesceWindow(20 * time.Millisecond)
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	captain, _ := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Kind:       protocol.ThreadKindCaptain,
		Title:      "Quiet Captain",
		ProviderID: "mock-cap",
		ModelID:    "mock-sonnet",
	})
	crew, _ := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Kind:       protocol.ThreadKindThread,
		CaptainID:  captain.ID,
		Title:      "Stopped Worker",
		ProviderID: "mock-crew",
		ModelID:    "mock-sonnet",
	})

	if _, err := eng.SendMessage(ctx, "abort-1", protocol.MessageSendParams{
		ThreadID: crew.ID,
		Text:     "Long running task",
	}); err != nil {
		t.Fatalf("crew SendMessage: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		return eng.hasActiveRun(crew.ID)
	}, "crew run did not start")

	// Captain-initiated stop -> crew run settles as interrupted/aborted.
	if err := eng.StopThread(ctx, "stop-crew", protocol.ThreadStopParams{ThreadID: crew.ID}); err != nil {
		t.Fatalf("StopThread: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		runs, _ := st.ListRuns(ctx, crew.ID)
		return len(runs) == 1 && (runs[0].Status == protocol.RunStatusInterrupted || runs[0].Status == protocol.RunStatusAborted)
	}, "crew run did not settle as aborted/interrupted")

	// Wait comfortably past coalesce window and verify Captain was NEVER woken.
	time.Sleep(100 * time.Millisecond)
	capRuns, _ := st.ListRuns(ctx, captain.ID)
	if len(capRuns) != 0 {
		t.Fatalf("expected 0 captain runs after crew abort, got %d", len(capRuns))
	}
	capItems, _ := st.ListTurnItems(ctx, captain.ID, "")
	if len(capItems) != 0 {
		t.Fatalf("expected 0 notification items after crew abort, got %d", len(capItems))
	}
}

func TestCaptainReactor_CoalescesMultipleCrewRunsAndDeduplicatesRunID(t *testing.T) {
	// A first use can download SQLite over HTTPS, which needs real time.
	if err := sqlite.Load(); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, testCaptainReactorBatch)
}

func testCaptainReactorBatch(t *testing.T) {
	ctx := t.Context()
	st := openTestStore(t)

	reg := provider.NewRegistry()
	crewMock := provider.NewMockAdapter(
		provider.MockTurnScript{TextChunks: []string{"Worker finished cleanly."}, Outcome: "settled"},
	)
	crewMock.SetDriverID("mock-crew")
	capMock := provider.NewMockAdapter(
		provider.MockTurnScript{TextChunks: []string{"Reviewed all crew reports."}, Outcome: "settled"},
	)
	capMock.SetDriverID("mock-cap")
	reg.Register(crewMock)
	reg.Register(capMock)

	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           reg,
		EffectPollInterval: 15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	reactor := eng.EnableCaptainReactor()
	const window = 120 * time.Millisecond
	reactor.SetCoalesceWindow(window)
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	captain, _ := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Kind:       protocol.ThreadKindCaptain,
		Title:      "Batch Captain",
		ProviderID: "mock-cap",
		ModelID:    "mock-sonnet",
	})

	crewTitles := []string{"Crew Alpha", "Crew Beta", "Crew Gamma"}
	crews := make([]protocol.Thread, len(crewTitles))
	for i, title := range crewTitles {
		// Mix CaptainID and ParentThreadID pointing to Captain to verify both paths.
		params := protocol.ThreadCreateParams{
			Kind:       protocol.ThreadKindThread,
			Title:      title,
			ProviderID: "mock-crew",
			ModelID:    "mock-sonnet",
		}
		if i == 2 {
			params.ParentThreadID = captain.ID
		} else {
			params.CaptainID = captain.ID
		}
		c, cerr := st.CreateThread(ctx, params)
		if cerr != nil {
			t.Fatalf("create crew %s: %v", title, cerr)
		}
		crews[i] = c
	}

	for i, c := range crews {
		if _, err := eng.SendMessage(ctx, "batch-crew-"+string(rune('a'+i)), protocol.MessageSendParams{
			ThreadID: c.ID,
			Text:     "Run task " + c.Title,
		}); err != nil {
			t.Fatalf("send crew %s: %v", c.Title, err)
		}
	}

	// Let all three completions reach the inbox before the first timer
	// fires. Fake time stands still while the workers are running.
	synctest.Wait()
	if news, err := st.UnreadCrewReports(ctx, captain.ID); err != nil || len(news) != len(crews) {
		t.Fatalf("before coalescing: got %d reports, want %d: %v", len(news), len(crews), err)
	}
	if runs, err := st.ListRuns(ctx, captain.ID); err != nil || len(runs) != 0 {
		t.Fatalf("captain woke before coalescing: %+v, %v", runs, err)
	}
	// Cross the window and another one for any stray wake.
	time.Sleep(2 * window)
	synctest.Wait()

	capRuns, _ := st.ListRuns(ctx, captain.ID)
	if len(capRuns) != 1 || capRuns[0].Status != protocol.RunStatusCompleted {
		t.Fatalf("expected 1 completed coalesced captain wake run, got %+v", capRuns)
	}

	capItems, _ := st.ListTurnItems(ctx, captain.ID, "")
	if len(capItems) != 1 {
		t.Fatalf("expected 1 coalesced notification TurnItem, got %d", len(capItems))
	}
	var payload struct {
		Reports []CrewCompletionSummary `json:"reports"`
	}
	if err := json.Unmarshal([]byte(capItems[0].InputSummary), &payload); err != nil {
		t.Fatalf("unmarshal coalesced InputSummary: %v", err)
	}
	if len(payload.Reports) != 3 {
		t.Fatalf("expected 3 coalesced reports in notification payload, got %d (%+v)", len(payload.Reports), payload.Reports)
	}

	capPrompt := capMock.Sessions()[0].SentTurns()[0].Text
	for _, title := range crewTitles {
		if !strings.Contains(capPrompt, title) {
			t.Fatalf("expected coalesced captain wake prompt to include %q, got:\n%s", title, capPrompt)
		}
	}

	// Duplicate notification for the same runID must be ignored.
	crew0Runs, _ := st.ListRuns(ctx, crews[0].ID)
	reactor.handleThreadRunEnd(crews[0].ID, crew0Runs[0].ID, protocol.RunStatusCompleted, "")
	time.Sleep(window)
	synctest.Wait()

	capRuns, _ = st.ListRuns(ctx, captain.ID)
	if len(capRuns) != 1 {
		t.Fatalf("duplicate runID triggered extra wake: got %d runs", len(capRuns))
	}

	// A run a steer's follow-up turn reopened ends again later; that answer
	// must still reach the Captain.
	reopenedAt := time.Now().Add(time.Second)
	if err := st.UpdateRunStatus(ctx, crew0Runs[0].ID, protocol.RunStatusCompleted, "", "", nil, &reopenedAt); err != nil {
		t.Fatalf("UpdateRunStatus: %v", err)
	}
	reactor.handleThreadRunEnd(crews[0].ID, crew0Runs[0].ID, protocol.RunStatusCompleted, "")
	time.Sleep(window)
	synctest.Wait()
	if runs, err := st.ListRuns(ctx, captain.ID); err != nil || len(runs) != 2 {
		t.Fatalf("reopened run's second end: got %d captain runs, want 2: %v", len(runs), err)
	}
}

func TestCaptainReactor_BusyCaptainQueuesWakeWithoutInterrupting(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	reg := provider.NewRegistry()
	crewMock := provider.NewMockAdapter(
		provider.MockTurnScript{TextChunks: []string{"Background migration completed."}, Outcome: "settled"},
	)
	crewMock.SetDriverID("mock-crew")

	// Captain's first turn blocks on a clarify/permission request until we release it,
	// guaranteeing deterministic busy-state verification without sleep races.
	capMock := provider.NewMockAdapter(
		provider.MockTurnScript{
			TextChunks: []string{"Captain working on initial plan..."},
			Requests: []provider.MockRequestScript{
				{
					ID:    "gate-req-1",
					Kind:  protocol.RequestKindPermission,
					Title: "Hold turn 1 open",
				},
			},
			Outcome: "settled",
		},
		provider.MockTurnScript{
			TextChunks: []string{"Captain processed queued crew completion."},
			Outcome:    "settled",
		},
	)
	capMock.SetDriverID("mock-cap")
	reg.Register(crewMock)
	reg.Register(capMock)

	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           reg,
		EffectPollInterval: 15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	reactor := eng.EnableCaptainReactor()
	reactor.SetCoalesceWindow(20 * time.Millisecond)
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	captain, _ := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Kind:       protocol.ThreadKindCaptain,
		Title:      "Busy Captain",
		ProviderID: "mock-cap",
		ModelID:    "mock-sonnet",
	})
	crew, _ := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Kind:       protocol.ThreadKindThread,
		CaptainID:  captain.ID,
		Title:      "Migration Worker",
		ProviderID: "mock-crew",
		ModelID:    "mock-sonnet",
	})

	// 1. Start Captain Turn 1 and wait until it is actively waiting on gate-req-1.
	if _, err := eng.SendMessage(ctx, "cap-busy-1", protocol.MessageSendParams{
		ThreadID: captain.ID,
		Text:     "Start planning release",
	}); err != nil {
		t.Fatalf("captain SendMessage: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		reqs, _ := st.ListRuntimeRequests(ctx, protocol.RequestListParams{
			ThreadID: captain.ID,
			Status:   protocol.RequestStatusPending,
		})
		return len(reqs) == 1 && eng.hasActiveRun(captain.ID)
	}, "captain turn 1 did not reach waiting state")

	// 2. While Captain is busy, Crew runs and finishes.
	if _, err := eng.SendMessage(ctx, "crew-bg-1", protocol.MessageSendParams{
		ThreadID: crew.ID,
		Text:     "Run migration",
	}); err != nil {
		t.Fatalf("crew SendMessage: %v", err)
	}

	// Verify Captain gets the notification TurnItem + queued wake while Turn 1 is still active!
	waitUntil(t, 3*time.Second, func() bool {
		items, _ := st.ListTurnItems(ctx, captain.ID, "")
		unread, _ := st.UnreadCrewReports(ctx, captain.ID)
		return len(items) == 1 && len(unread) == 1
	}, "expected notification item and unread news while captain is busy")

	// Confirm Captain Turn 1 was NOT interrupted!
	capRunsMid, _ := st.ListRuns(ctx, captain.ID)
	if len(capRunsMid) != 1 || capRunsMid[0].Status == protocol.RunStatusInterrupted || capRunsMid[0].Status == protocol.RunStatusAborted {
		t.Fatalf("busy captain turn 1 should not have been interrupted, runs=%+v", capRunsMid)
	}
	if queued, _ := st.ListQueuedMessages(ctx, captain.ID); len(queued) != 0 {
		t.Fatalf("expected no queued message, got %+v", queued)
	}

	// 3. Release Captain Turn 1 -> Turn 1 completes cleanly and Turn 2 drains the queued notification.
	if _, err := eng.RespondRequest(ctx, "resp-gate", protocol.RequestResolveParams{
		ID: "gate-req-1",
		Resolution: protocol.RuntimeRequestResolution{
			Decision: "allow",
		},
	}); err != nil {
		t.Fatalf("RespondRequest: %v", err)
	}

	waitUntil(t, 4*time.Second, func() bool {
		runs, _ := st.ListRuns(ctx, captain.ID)
		return len(runs) >= 2 && runs[0].Status == protocol.RunStatusCompleted && runs[1].Status == protocol.RunStatusCompleted
	}, "captain did not finish turn 1 and auto-drain queued notification as turn 2")

	// Verify Captain Turn 2 received the migration summary and only 1 user message exists (from Turn 1).
	capSessions := capMock.Sessions()
	if len(capSessions) == 0 || len(capSessions[0].SentTurns()) < 2 {
		t.Fatalf("expected at least 2 turns on captain session")
	}
	turn2Text := capSessions[0].SentTurns()[1].Text
	if !strings.Contains(turn2Text, "Migration Worker") || !strings.Contains(turn2Text, "Background migration completed") {
		t.Fatalf("expected captain turn 2 prompt to contain queued crew completion, got:\n%s", turn2Text)
	}

	capMsgs, _ := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: captain.ID, Limit: 20})
	userMsgCount := 0
	for _, m := range capMsgs.Messages {
		if m.Role == protocol.RoleUser {
			userMsgCount++
			if strings.Contains(m.Text, "[agent report from") {
				t.Fatalf("unexpected raw agent report user bubble: %+v", m)
			}
		}
	}
	if userMsgCount != 1 {
		t.Fatalf("expected only 1 user message (the original user prompt), got %d", userMsgCount)
	}
}

func TestCaptainReactor_SkipsArchivedParents(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	mock := provider.NewMockAdapter(
		provider.MockTurnScript{TextChunks: []string{"Done."}, Outcome: "settled"},
	)
	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           provider.NewRegistry(mock),
		EffectPollInterval: 15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	reactor := eng.EnableCaptainReactor()
	reactor.SetCoalesceWindow(20 * time.Millisecond)
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	// Archived Captain must never be woken.
	archivedCap, _ := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Kind:       protocol.ThreadKindCaptain,
		Title:      "Archived Captain",
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-sonnet",
	})
	if _, err := st.SetThreadArchived(ctx, archivedCap.ID, true); err != nil {
		t.Fatalf("SetThreadArchived captain: %v", err)
	}
	crewUnderArchived, _ := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Kind:       protocol.ThreadKindThread,
		CaptainID:  archivedCap.ID,
		Title:      "Orphan Crew",
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-sonnet",
	})

	// Archived regular parent thread must never be woken.
	archivedParent, _ := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Kind:       protocol.ThreadKindThread,
		Title:      "Archived Parent Thread",
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-sonnet",
	})
	if _, err := st.SetThreadArchived(ctx, archivedParent.ID, true); err != nil {
		t.Fatalf("SetThreadArchived parent: %v", err)
	}
	subUnderArchived, _ := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Kind:           protocol.ThreadKindSubagent,
		ParentThreadID: archivedParent.ID,
		Title:          "Orphan Subagent",
		ProviderID:     provider.MockDriverID,
		ModelID:        "mock-sonnet",
	})

	_, _ = eng.SendMessage(ctx, "arch-1", protocol.MessageSendParams{ThreadID: crewUnderArchived.ID, Text: "Work"})
	_, _ = eng.SendMessage(ctx, "arch-2", protocol.MessageSendParams{ThreadID: subUnderArchived.ID, Text: "Work"})

	waitUntil(t, 3*time.Second, func() bool {
		r1, _ := st.ListRuns(ctx, crewUnderArchived.ID)
		r2, _ := st.ListRuns(ctx, subUnderArchived.ID)
		return len(r1) == 1 && r1[0].Status == protocol.RunStatusCompleted &&
			len(r2) == 1 && r2[0].Status == protocol.RunStatusCompleted
	}, "crew/subagent runs did not complete")

	time.Sleep(100 * time.Millisecond)
	if r, _ := st.ListRuns(ctx, archivedCap.ID); len(r) != 0 {
		t.Fatalf("archived captain should never wake, got %d runs", len(r))
	}
	if r, _ := st.ListRuns(ctx, archivedParent.ID); len(r) != 0 {
		t.Fatalf("archived regular parent should never wake, got %d runs", len(r))
	}
}

func TestCaptainReactor_SubagentCompletedWakesRegularParentWithSubagentPrompt(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	reg := provider.NewRegistry()
	subMock := provider.NewMockAdapter(provider.MockTurnScript{
		TextChunks: []string{"Implemented parser fix and verified unit tests."},
		Outcome:    "settled",
	})
	subMock.SetDriverID("mock-sub")
	parentMock := provider.NewMockAdapter(provider.MockTurnScript{
		TextChunks: []string{"Reviewed subagent output; continuing."},
		Outcome:    "settled",
	})
	parentMock.SetDriverID("mock-parent")
	reg.Register(subMock)
	reg.Register(parentMock)

	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           reg,
		EffectPollInterval: 15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	reactor := eng.EnableCaptainReactor()
	reactor.SetCoalesceWindow(20 * time.Millisecond)
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	parent, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Kind:       protocol.ThreadKindThread,
		Title:      "Main Feature Thread",
		ProviderID: "mock-parent",
		ModelID:    "mock-sonnet",
	})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}
	subagent, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Kind:           protocol.ThreadKindSubagent,
		ParentThreadID: parent.ID,
		Title:          "Parser Subagent",
		ProviderID:     "mock-sub",
		ModelID:        "mock-sonnet",
		BaseBranch:     "feat/parser-fix",
		WorktreePath:   "/tmp/wt-parser-fix",
	})
	if err != nil {
		t.Fatalf("create subagent: %v", err)
	}

	if _, err := eng.SendMessage(ctx, "sub-done-1", protocol.MessageSendParams{
		ThreadID: subagent.ID,
		Text:     "Fix parser edge case",
	}); err != nil {
		t.Fatalf("subagent SendMessage: %v", err)
	}

	waitUntil(t, 4*time.Second, func() bool {
		runs, _ := st.ListRuns(ctx, parent.ID)
		return len(runs) >= 1 && runs[0].Status == protocol.RunStatusCompleted
	}, "regular parent thread did not wake after subagent finished")

	items, err := st.ListTurnItems(ctx, parent.ID, "")
	if err != nil {
		t.Fatalf("ListTurnItems: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("expected 1 notification TurnItem on parent, got %d", len(items))
	}
	if items[0].Kind != TurnItemKindNotification || items[0].Phase != protocol.TurnPhaseDone {
		t.Fatalf("unexpected notification item: kind=%q phase=%q", items[0].Kind, items[0].Phase)
	}
	if !strings.Contains(items[0].Title, "Subagent completed") || !strings.Contains(items[0].Title, "Parser Subagent") {
		t.Fatalf("unexpected notification title: %q", items[0].Title)
	}

	subRuns, _ := st.ListRuns(ctx, subagent.ID)
	if len(subRuns) != 1 {
		t.Fatalf("expected 1 subagent run, got %d", len(subRuns))
	}

	parentSessions := parentMock.Sessions()
	if len(parentSessions) == 0 || len(parentSessions[0].SentTurns()) == 0 {
		t.Fatalf("expected parent session to receive subagent wake prompt")
	}
	prompt := parentSessions[0].SentTurns()[0].Text
	for _, want := range []string{
		"[Subagent completion notification]",
		subagent.ID,
		"Parser Subagent",
		"completed",
		subRuns[0].ID,
		"feat/parser-fix",
		"/tmp/wt-parser-fix",
		"Implemented parser fix and verified unit tests.",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("expected regular parent wake prompt to contain %q, got:\n%s", want, prompt)
		}
	}
	for _, forbid := range []string{"[Crew completion notification]", "NOTES.md", "crew_read"} {
		if strings.Contains(prompt, forbid) {
			t.Fatalf("regular parent wake prompt must not contain Captain instruction %q, got:\n%s", forbid, prompt)
		}
	}
}

func TestCaptainReactor_SubagentFailedWakesRegularParentWithError(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	reg := provider.NewRegistry()
	subMock := provider.NewMockAdapter(provider.MockTurnScript{
		Outcome: "error",
		Error:   "compile error in parser.go",
	})
	subMock.SetDriverID("mock-sub")
	parentMock := provider.NewMockAdapter(provider.MockTurnScript{
		TextChunks: []string{"Will retry with fix."},
		Outcome:    "settled",
	})
	parentMock.SetDriverID("mock-parent")
	reg.Register(subMock)
	reg.Register(parentMock)

	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           reg,
		EffectPollInterval: 15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	reactor := eng.EnableCaptainReactor()
	reactor.SetCoalesceWindow(20 * time.Millisecond)
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	parent, _ := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Kind:       protocol.ThreadKindThread,
		Title:      "Main Thread",
		ProviderID: "mock-parent",
		ModelID:    "mock-sonnet",
	})
	subagent, _ := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Kind:           protocol.ThreadKindSubagent,
		ParentThreadID: parent.ID,
		Title:          "Failing Subagent",
		ProviderID:     "mock-sub",
		ModelID:        "mock-sonnet",
	})

	if _, err := eng.SendMessage(ctx, "sub-fail-1", protocol.MessageSendParams{
		ThreadID: subagent.ID,
		Text:     "Run build",
	}); err != nil {
		t.Fatalf("subagent SendMessage: %v", err)
	}

	waitUntil(t, 4*time.Second, func() bool {
		runs, _ := st.ListRuns(ctx, parent.ID)
		return len(runs) >= 1 && runs[0].Status == protocol.RunStatusCompleted
	}, "regular parent did not wake on subagent failure")

	items, _ := st.ListTurnItems(ctx, parent.ID, "")
	if len(items) != 1 || items[0].Kind != TurnItemKindNotification || items[0].Phase != protocol.TurnPhaseFailed {
		t.Fatalf("expected 1 failed notification item on parent, got %+v", items)
	}
	if !strings.Contains(items[0].Error, "compile error in parser.go") {
		t.Fatalf("expected error detail in TurnItem.Error, got %q", items[0].Error)
	}

	prompt := parentMock.Sessions()[0].SentTurns()[0].Text
	if !strings.Contains(prompt, "[Subagent completion notification]") ||
		!strings.Contains(prompt, "failed") ||
		!strings.Contains(prompt, "compile error in parser.go") {
		t.Fatalf("unexpected regular parent failure prompt:\n%s", prompt)
	}
	if strings.Contains(prompt, "NOTES.md") {
		t.Fatalf("regular parent failure prompt must not mention NOTES.md:\n%s", prompt)
	}
}

func TestCaptainReactor_SubagentAbortedDoesNotWakeRegularParent(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	reg := provider.NewRegistry()
	subMock := provider.NewMockAdapter(provider.MockTurnScript{WaitUntilStopped: true})
	subMock.SetDriverID("mock-sub")
	parentMock := provider.NewMockAdapter()
	parentMock.SetDriverID("mock-parent")
	reg.Register(subMock)
	reg.Register(parentMock)

	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           reg,
		EffectPollInterval: 15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	reactor := eng.EnableCaptainReactor()
	reactor.SetCoalesceWindow(20 * time.Millisecond)
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	parent, _ := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Kind:       protocol.ThreadKindThread,
		Title:      "Quiet Parent Thread",
		ProviderID: "mock-parent",
		ModelID:    "mock-sonnet",
	})
	subagent, _ := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Kind:           protocol.ThreadKindSubagent,
		ParentThreadID: parent.ID,
		Title:          "Stopped Subagent",
		ProviderID:     "mock-sub",
		ModelID:        "mock-sonnet",
	})

	if _, err := eng.SendMessage(ctx, "sub-abort-1", protocol.MessageSendParams{
		ThreadID: subagent.ID,
		Text:     "Long task",
	}); err != nil {
		t.Fatalf("subagent SendMessage: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		return eng.hasActiveRun(subagent.ID)
	}, "subagent run did not start")

	if err := eng.StopThread(ctx, "stop-sub", protocol.ThreadStopParams{ThreadID: subagent.ID}); err != nil {
		t.Fatalf("StopThread: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		runs, _ := st.ListRuns(ctx, subagent.ID)
		return len(runs) == 1 && (runs[0].Status == protocol.RunStatusInterrupted || runs[0].Status == protocol.RunStatusAborted)
	}, "subagent run did not settle as aborted/interrupted")

	time.Sleep(100 * time.Millisecond)
	if runs, _ := st.ListRuns(ctx, parent.ID); len(runs) != 0 {
		t.Fatalf("expected 0 parent runs after subagent abort, got %d", len(runs))
	}
	if items, _ := st.ListTurnItems(ctx, parent.ID, ""); len(items) != 0 {
		t.Fatalf("expected 0 notification items after subagent abort, got %d", len(items))
	}
}

func TestEngine_DeliverAgentNotification_DirectStructuredPayload(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	mock := provider.NewMockAdapter(
		provider.MockTurnScript{TextChunks: []string{"Received direct report."}, Outcome: "settled"},
	)
	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           provider.NewRegistry(mock),
		EffectPollInterval: 15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	captain, _ := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Kind:       protocol.ThreadKindCaptain,
		Title:      "Lead Captain",
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-sonnet",
	})

	res, err := eng.DeliverAgentNotification(ctx, AgentNotificationParams{
		TargetThreadID: captain.ID,
		FromThreadID:   "thr_crew_42",
		FromTitle:      "DB Schema Worker",
		State:          "needs_you",
		Status:         "completed",
		Title:          "Migration needs approval",
		Summary:        "Added column users.role; waiting for Captain sign-off.",
		Delivery:       "queue",
	})
	if err != nil {
		t.Fatalf("DeliverAgentNotification: %v", err)
	}
	if res.Item.Kind != TurnItemKindNotification {
		t.Fatalf("expected notification item kind, got %q", res.Item.Kind)
	}
	if res.Result.Run == nil {
		t.Fatalf("expected idle captain to start a wake run immediately")
	}

	var decoded map[string]any
	if err := json.Unmarshal([]byte(res.Item.InputSummary), &decoded); err != nil {
		t.Fatalf("unmarshal InputSummary: %v", err)
	}
	if decoded["fromThreadId"] != "thr_crew_42" || decoded["fromTitle"] != "DB Schema Worker" ||
		decoded["state"] != "needs_you" || decoded["status"] != "completed" ||
		decoded["summary"] != "Added column users.role; waiting for Captain sign-off." {
		t.Fatalf("unexpected notification InputSummary JSON: %+v", decoded)
	}

	waitUntil(t, 3*time.Second, func() bool {
		runs, _ := st.ListRuns(ctx, captain.ID)
		return len(runs) == 1 && runs[0].Status == protocol.RunStatusCompleted
	}, "captain wake run did not complete")
}

func TestCaptainReactor_ForkedAndSideThreadsDoNotWakeRegularParent(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	reg := provider.NewRegistry()
	childMock := provider.NewMockAdapter()
	childMock.SetDriverID("mock-child")
	parentMock := provider.NewMockAdapter()
	parentMock.SetDriverID("mock-parent")
	reg.Register(childMock)
	reg.Register(parentMock)

	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           reg,
		EffectPollInterval: 15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	reactor := eng.EnableCaptainReactor()
	reactor.SetCoalesceWindow(10 * time.Millisecond)
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	parent, _ := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Kind:       protocol.ThreadKindThread,
		Title:      "Main Thread",
		ProviderID: "mock-parent",
		ModelID:    "mock-sonnet",
	})
	forked, _ := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Kind:           protocol.ThreadKindThread,
		ParentThreadID: parent.ID,
		Title:          "Forked Thread",
		ProviderID:     "mock-child",
		ModelID:        "mock-sonnet",
	})
	side, _ := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Kind:           protocol.ThreadKindSideThread,
		ParentThreadID: parent.ID,
		Title:          "Side Thread",
		ProviderID:     "mock-child",
		ModelID:        "mock-sonnet",
	})

	for _, child := range []protocol.Thread{forked, side} {
		if _, err := eng.SendMessage(ctx, "non-sub-"+string(child.Kind), protocol.MessageSendParams{
			ThreadID: child.ID,
			Text:     "Work",
		}); err != nil {
			t.Fatalf("child SendMessage: %v", err)
		}
		waitUntil(t, 3*time.Second, func() bool {
			runs, _ := st.ListRuns(ctx, child.ID)
			return len(runs) == 1 && runs[0].Status == protocol.RunStatusCompleted
		}, "child run did not complete")
	}

	time.Sleep(100 * time.Millisecond)
	runs, _ := st.ListRuns(ctx, parent.ID)
	if len(runs) != 0 {
		t.Fatalf("expected forked and side threads not to wake regular parent, got %d parent runs", len(runs))
	}
}

// The result of crew goes to the crew thread that started it. The Captain gets it
// if that one can't take it, and hears of the user's forks of crew threads.
func TestCaptainReactor_CrewReportToTheThreadThatStartedThem(t *testing.T) {
	ctx := context.Background()
	type world struct {
		st                        *store.Store
		eng                       *Engine
		captain, worker, reviewer protocol.Thread
	}
	for name, c := range map[string]struct {
		kind       protocol.ThreadKind // of the thread that finishes
		before     func(*testing.T, world)
		toCaptain  bool
		workerHold bool // the worker's own run goes on until it is stopped
	}{
		"the worker is there":      {kind: protocol.ThreadKindSubagent},
		"the user's fork finishes": {kind: protocol.ThreadKindThread, toCaptain: true},
		"the worker is archived": {kind: protocol.ThreadKindSubagent, toCaptain: true, before: func(t *testing.T, w world) {
			if _, err := w.st.SetThreadArchived(ctx, w.worker.ID, true); err != nil {
				t.Fatal(err)
			}
		}},
		"the worker was stopped":    {kind: protocol.ThreadKindSubagent, toCaptain: true, workerHold: true, before: func(t *testing.T, w world) { stopHeldRun(t, w.st, w.eng, w.worker.ID) }},
		"it waits, then is stopped": {kind: protocol.ThreadKindSubagent, toCaptain: true, workerHold: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := openTestStore(t)
			reg := provider.NewRegistry()
			mock := func(id string, script provider.MockTurnScript) *provider.MockAdapter {
				m := provider.NewMockAdapter(script)
				m.SetDriverID(id)
				reg.Register(m)
				return m
			}
			mock("mock-captain", provider.MockTurnScript{TextChunks: []string{"Noted."}, Outcome: "settled"})
			workerScript := provider.MockTurnScript{TextChunks: []string{"Fixed."}, Outcome: "settled"}
			if c.workerHold {
				workerScript = provider.MockTurnScript{TextChunks: []string{"Working"}, WaitUntilStopped: true}
			}
			workerMock := mock("mock-worker", workerScript)
			mock("mock-reviewer", provider.MockTurnScript{TextChunks: []string{"VERDICT: APPROVE"}, Outcome: "settled"})
			eng, err := NewEngine(Config{Store: st, Registry: reg, EffectPollInterval: 15 * time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}
			eng.EnableCaptainReactor().SetCoalesceWindow(10 * time.Millisecond)
			eng.StartEffectWorkers(ctx)
			defer func() { _ = eng.Shutdown(context.Background()) }()
			create := func(p protocol.ThreadCreateParams) protocol.Thread {
				t.Helper()
				p.ModelID = "mock-sonnet"
				th, err := st.CreateThread(ctx, p)
				if err != nil {
					t.Fatal(err)
				}
				return th
			}
			w := world{st: st, eng: eng}
			w.captain = create(protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain, Title: "Captain", ProviderID: "mock-captain"})
			w.worker = create(protocol.ThreadCreateParams{Kind: protocol.ThreadKindSubagent, Title: "Worker", ProviderID: "mock-worker", CaptainID: w.captain.ID, ParentThreadID: w.captain.ID})
			w.reviewer = create(protocol.ThreadCreateParams{Kind: c.kind, Title: "Reviewer", ProviderID: "mock-reviewer", CaptainID: w.captain.ID, ParentThreadID: w.worker.ID})
			told := func(threadID string) (n int) {
				items, err := st.ListTurnItems(ctx, threadID, "")
				if err != nil {
					t.Fatal(err)
				}
				for _, it := range items {
					if it.Kind == TurnItemKindNotification && strings.Contains(it.InputSummary, "VERDICT") {
						if threadID == w.captain.ID && strings.Contains(it.InputSummary, "You started") {
							t.Errorf("the Captain was told: %s", it.InputSummary)
						}
						n++
					}
				}
				return n
			}
			if c.workerHold {
				send(t, eng, w.worker.ID)
			}
			if c.before != nil {
				c.before(t, w)
			}
			send(t, eng, w.reviewer.ID)
			if c.workerHold && c.before == nil {
				waitUntil(t, 5*time.Second, func() bool { q, _ := st.UnreadCrewReports(ctx, w.worker.ID); return len(q) == 1 }, "nothing waits for the worker")
				stopHeldRun(t, st, eng, w.worker.ID)
			}
			if c.toCaptain {
				waitUntil(t, 5*time.Second, func() bool { return told(w.captain.ID) == 1 }, "the Captain wasn't told")
				waitUntil(t, 5*time.Second, func() bool { q, _ := st.UnreadCrewReports(ctx, w.worker.ID); return len(q) == 0 }, "the worker still has it")
				return
			}
			// The worker goes on, and its own result is what the Captain hears.
			waitUntil(t, 5*time.Second, func() bool {
				runs, _ := st.ListRuns(ctx, w.captain.ID)
				return len(runs) == 1 && runs[0].Status == protocol.RunStatusCompleted
			}, "the Captain never heard from the worker")
			if told(w.worker.ID) != 1 || told(w.captain.ID) != 0 {
				t.Errorf("told %d times to the worker and %d times to the Captain, want 1 and 0", told(w.worker.ID), told(w.captain.ID))
			}
			if prompt := workerMock.Sessions()[0].SentTurns()[0].Text; !strings.Contains(prompt, "You started this crew thread") || strings.Contains(prompt, "NOTES.md") {
				t.Errorf("the worker was woken with:\n%s", prompt)
			}
		})
	}
}

func send(t *testing.T, eng *Engine, threadID string) {
	t.Helper()
	if _, err := eng.SendMessage(context.Background(), "", protocol.MessageSendParams{ThreadID: threadID, Text: "Go"}); err != nil {
		t.Fatal(err)
	}
}

func stopHeldRun(t *testing.T, st *store.Store, eng *Engine, threadID string) {
	t.Helper()
	ctx := context.Background()
	status := func(want protocol.RunStatus) func() bool {
		return func() bool { runs, _ := st.ListRuns(ctx, threadID); return len(runs) == 1 && runs[0].Status == want }
	}
	waitUntil(t, 5*time.Second, status(protocol.RunStatusRunning), "the run didn't start")
	if err := eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: threadID}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, status(protocol.RunStatusInterrupted), "the run wasn't stopped")
}
