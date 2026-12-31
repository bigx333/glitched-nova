package orchestrator

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// TestFakeClaudeCLI is not a test: the Claude adapter re-executes the test
// binary as its CLI (see fakeClaudeAdapter).
func TestFakeClaudeCLI(t *testing.T) {
	if os.Getenv("NOVA_FAKE_CLAUDE") != "1" {
		return
	}
	switch scenario := os.Getenv("NOVA_FAKE_CLAUDE_SCENARIO"); scenario {
	case "blocks":
		runFakeClaudeBlocks()
	case "answered", "stopped before the result", "stopped after the result":
		runFakeClaudeLateResult(scenario)
	case "flood":
		runFakeClaudeFlood()
	case "background":
		runFakeClaudeBackground(os.Getenv("NOVA_FAKE_CLAUDE_CUES"))
	case "canceling":
		runFakeClaudeCanceling(os.Getenv("NOVA_FAKE_CLAUDE_DIR"))
	default:
		runFakeClaudeCLI(scenario)
	}
	os.Exit(0)
}

// runFakeClaudeCLI mimics CLI 2.1.335 for a steer that is still queued when
// the turn ends: the CLI reports "queued", ends the turn, then runs the steer
// as a turn of its own ("started" after the first result).
//
// Scenario "boundary" adds a second provider message (as after a tool result)
// between the queued steer and the first result. Scenario "stop" never starts
// the steer: an interrupt with cancel_queued cancels it after the result.
// Scenario "extra" holds the steer until a second one arrives. Scenario
// "error" ends the first turn with an error result. Scenario "interrupted"
// starts the steer's turn without output; an interrupt ends that turn with
// an "interrupted" result only after a delay.
func runFakeClaudeCLI(scenario string) {
	out := json.NewEncoder(os.Stdout)
	write := func(v any) { _ = out.Encode(v) }
	text := func(msgID, delta string) {
		write(map[string]any{"type": "stream_event", "event": map[string]any{
			"type": "message_start", "message": map[string]any{"id": msgID},
		}})
		write(map[string]any{"type": "stream_event", "event": map[string]any{
			"type": "content_block_delta", "index": 0,
			"delta": map[string]any{"type": "text_delta", "text": delta},
		}})
	}
	result := func() {
		write(map[string]any{"type": "result", "subtype": "success", "session_id": "fake_sess", "is_error": false})
	}
	errorResult := func() {
		write(map[string]any{"type": "result", "subtype": "error_max_turns", "session_id": "fake_sess", "is_error": true})
	}
	lifecycle := func(cmdID, state string) {
		write(map[string]any{"type": "command_lifecycle", "command_uuid": cmdID, "state": state})
	}

	write(map[string]any{"type": "system", "subtype": "init", "session_id": "fake_sess", "model": "claude-sonnet-4-6", "cwd": "."})
	queuedCmd, startedCmd := "", ""
	prompts := 0
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for in.Scan() {
		var msg map[string]any
		if json.Unmarshal(in.Bytes(), &msg) != nil {
			continue
		}
		switch msg["type"] {
		case "control_request":
			req, _ := msg["request"].(map[string]any)
			if req["subtype"] == "interrupt" && req["cancel_queued"] == true && queuedCmd != "" {
				lifecycle(queuedCmd, "cancelled")
				queuedCmd = ""
			}
			write(map[string]any{"type": "control_response", "response": map[string]any{
				"subtype": "success", "request_id": msg["request_id"], "response": map[string]any{},
			}})
			if req["subtype"] == "interrupt" && startedCmd != "" {
				time.Sleep(300 * time.Millisecond)
				write(map[string]any{"type": "result", "subtype": "interrupted", "session_id": "fake_sess", "is_error": false})
				lifecycle(startedCmd, "cancelled")
				startedCmd = ""
			}
		case "user":
			cmdID, _ := msg["uuid"].(string)
			if msg["steer_id"] == nil { // the turn's prompt
				prompts++
				text(fmt.Sprintf("msg_p%d", prompts), "Working on it.")
				continue
			}
			lifecycle(cmdID, "queued")
			if scenario == "extra" && queuedCmd != "" {
				// A second steer while the first waits past the result: the
				// CLI runs both in one follow-up turn.
				lifecycle(queuedCmd, "started")
				lifecycle(cmdID, "started")
				text("msg_3", "Steer reply.")
				lifecycle(queuedCmd, "completed")
				lifecycle(cmdID, "completed")
				result()
				continue
			}
			if scenario == "boundary" || scenario == "stop" {
				text("msg_2", "Still on the first task.")
			}
			if scenario == "error" {
				errorResult()
			} else {
				result()
			}
			if scenario == "stop" || scenario == "extra" {
				queuedCmd = cmdID
				continue
			}
			if scenario == "interrupted" {
				lifecycle(cmdID, "started")
				if dir := os.Getenv("NOVA_FAKE_CLAUDE_DIR"); dir != "" { // It cancels that turn by itself.
					for {
						if _, err := os.Stat(filepath.Join(dir, "cancel")); err == nil {
							break
						}
						time.Sleep(10 * time.Millisecond)
					}
					write(map[string]any{"type": "result", "subtype": "interrupted", "session_id": "fake_sess", "is_error": false})
					continue
				}
				startedCmd = cmdID
				continue
			}
			lifecycle(cmdID, "started")
			text("msg_3", "Steer reply.")
			lifecycle(cmdID, "completed")
			result()
		}
	}
}

func fakeClaudeAdapter(t *testing.T, scenario string) *provider.ClaudeAdapter {
	t.Helper()
	return provider.NewClaudeAdapter(provider.ClaudeConfig{
		BinaryPath:   os.Args[0],
		ExtraArgs:    []string{"-test.run=^TestFakeClaudeCLI$", "--"},
		ProbeTimeout: 3 * time.Second,
		Env: map[string]string{
			"NOVA_FAKE_CLAUDE":          "1",
			"NOVA_FAKE_CLAUDE_SCENARIO": scenario,
			"CLAUDE_CONFIG_DIR":         t.TempDir(),
		},
	})
}

// A Claude steer still queued when the turn's result arrives runs as a
// follow-up turn ("started" after the result). Its reply must be persisted in
// the reopened run, below the steered message, and the run must end once.
func TestClaudeSteerStartedAfterResultIsPersisted(t *testing.T) {
	for _, scenario := range []string{"plain", "boundary", "error"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.Background()
			eng, err := NewEngine(Config{
				Store:              openTestStore(t),
				Registry:           provider.NewRegistry(fakeClaudeAdapter(t, scenario)),
				EffectPollInterval: 20 * time.Millisecond,
			})
			if err != nil {
				t.Fatalf("NewEngine: %v", err)
			}
			eng.StartEffectWorkers(ctx)
			t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

			th, err := eng.store.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Claude follow-up", ProviderID: provider.ClaudeDriverID, ModelID: "claude-sonnet-4-6"})
			if err != nil {
				t.Fatalf("CreateThread: %v", err)
			}
			var mu sync.Mutex
			ends := 0
			eng.AddOnThreadRunEnd(func(threadID, _ string, _ protocol.RunStatus, _ string) {
				if threadID == th.ID {
					mu.Lock()
					ends++
					mu.Unlock()
				}
			})
			sub := eng.Hub().Subscribe(EventFilter{ThreadID: th.ID})
			defer sub.Close()

			res, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "Start long task"})
			if err != nil {
				t.Fatalf("SendMessage: %v", err)
			}
			runID := res.Run.ID
			for streamed := false; !streamed; {
				select {
				case ev := <-sub.Events():
					streamed = ev.Delta != nil && ev.Delta.Kind == protocol.DeltaTextDelta && ev.Delta.Text != nil && ev.Delta.Text.Delta == "Working on it."
				case <-time.After(3 * time.Second):
					t.Fatalf("first turn did not stream; status %+v", listThreadMessages(t, eng, th.ID))
				}
			}
			steer, err := eng.SteerMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: redispatchSteerText})
			if err != nil || steer.Message == nil {
				t.Fatalf("SteerMessage = (%+v, %v)", steer, err)
			}

			// An error result ends the run as failed; the queued steer's reply
			// then lands in a new run. Otherwise the run is reopened for it.
			errored := scenario == "error"
			wantEnds := 1
			if errored {
				wantEnds = 2
			}
			runEnds := map[string]int{}
			var endStatus []protocol.RunStatus
			total := func() int {
				n := 0
				for _, c := range runEnds {
					n += c
				}
				return n
			}
			deadline := time.After(5 * time.Second)
			for total() < wantEnds {
				select {
				case ev := <-sub.Events():
					if ev.Delta != nil && ev.Delta.Kind == protocol.DeltaRunEnd {
						runEnds[ev.Delta.RunID]++
						if ev.Delta.RunEnd != nil {
							endStatus = append(endStatus, ev.Delta.RunEnd.Status)
						}
					}
				case <-deadline:
					t.Fatalf("runs did not end (%v); messages: %+v", runEnds, listThreadMessages(t, eng, th.ID))
				}
			}

			msgs := listThreadMessages(t, eng, th.ID)
			var steerIdx, replyIdx = -1, -1
			replyRunID := ""
			for i, m := range msgs {
				switch {
				case m.Role == protocol.RoleUser && m.Text == redispatchSteerText:
					steerIdx = i
				case m.Role == protocol.RoleAssistant && m.Text == "Steer reply.":
					replyIdx = i
					replyRunID = m.RunID
					if m.Status != "complete" {
						t.Fatalf("steer reply = %+v, want complete", m)
					}
				}
			}
			if replyIdx < 0 || replyIdx < steerIdx {
				var dump []string
				for _, m := range msgs {
					dump = append(dump, fmt.Sprintf("%s/%s/%q/run=%s", m.Role, m.Status, m.Text, m.RunID[:8]))
				}
				t.Fatalf("steer reply not persisted after the steered message (steer %d, reply %d): %v", steerIdx, replyIdx, dump)
			}
			if got := countUserMessages(t, eng, th.ID, redispatchSteerText); got != 1 {
				t.Fatalf("expected 1 steered user message, got %d", got)
			}
			userMsgs := 0
			for _, m := range msgs {
				if m.Role == protocol.RoleUser {
					userMsgs++
				}
			}
			if userMsgs != 2 {
				t.Fatalf("expected 2 user messages, got %d", userMsgs)
			}
			run, err := eng.store.GetRun(ctx, runID)
			if err != nil {
				t.Fatalf("GetRun: %v", err)
			}
			if errored {
				if run.Status != protocol.RunStatusFailed || run.Error == "" {
					t.Fatalf("errored run = %+v, want failed with its error kept", run)
				}
				if replyRunID == runID {
					t.Fatalf("reply landed in the errored run %s", runID)
				}
				replyRun, err := eng.store.GetRun(ctx, replyRunID)
				if err != nil || replyRun.Status != protocol.RunStatusCompleted {
					t.Fatalf("reply run = (%+v, %v), want completed", replyRun, err)
				}
				if len(endStatus) == 0 || endStatus[0] != protocol.RunStatusFailed {
					t.Fatalf("first RunEnd statuses = %v, want failed first", endStatus)
				}
			} else if run.Status != protocol.RunStatusCompleted || replyRunID != runID {
				t.Fatalf("run = %+v (reply in %s), want completed with the reply in it", run, replyRunID)
			}

			// The hooks run after the end is published.
			waitUntil(t, 3*time.Second, func() bool { mu.Lock(); defer mu.Unlock(); return ends >= wantEnds }, "the run-end hooks didn't run")
			// No extra end: drain what is already published, then check hooks.
			for drained := false; !drained; {
				select {
				case ev := <-sub.Events():
					if ev.Delta != nil && ev.Delta.Kind == protocol.DeltaRunEnd {
						runEnds[ev.Delta.RunID]++
					}
				default:
					drained = true
				}
			}
			mu.Lock()
			gotEnds := ends
			mu.Unlock()
			if runEnds[runID] != 1 || total() != wantEnds || gotEnds != wantEnds {
				t.Fatalf("run ends %v (%d run-end hooks), want each run to end once", runEnds, gotEnds)
			}
		})
	}
}

func listThreadMessages(t *testing.T, eng *Engine, threadID string) []protocol.Message {
	t.Helper()
	list, err := eng.store.ListMessages(context.Background(), protocol.MessageListParams{ThreadID: threadID, Limit: 50})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	return list.Messages
}

// Stop while a settled run waits for a queued steer's follow-up turn: the CLI
// cancels the steer, the held run ends once (not at the follow-up expiry), and
// the steer waits in the queue instead of starting a turn.
func TestClaudeStopCancelsQueuedSteerDuringFollowUp(t *testing.T) {
	ctx := context.Background()
	eng, err := NewEngine(Config{
		Store:              openTestStore(t),
		Registry:           provider.NewRegistry(fakeClaudeAdapter(t, "stop")),
		EffectPollInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })
	th, err := eng.store.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Claude stop", ProviderID: provider.ClaudeDriverID, ModelID: "claude-sonnet-4-6"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	var mu sync.Mutex
	ends := 0
	eng.AddOnThreadRunEnd(func(threadID, _ string, _ protocol.RunStatus, _ string) {
		if threadID == th.ID {
			mu.Lock()
			ends++
			mu.Unlock()
		}
	})

	if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "Start long task"}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool { return eng.hasLiveSession(th.ID) && eng.hasActiveRun(th.ID) }, "run did not start")
	if _, err := eng.SteerMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: redispatchSteerText}); err != nil {
		t.Fatalf("SteerMessage: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool { return eng.followUpPending(th.ID) }, "settled run did not wait for the queued steer")

	if err := eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: th.ID}); err != nil {
		t.Fatalf("StopThread: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return ends == 1 && len(queuedSteerRedispatches(t, eng, th.ID)) == 1
	}, "stop did not end the held run and queue the cancelled steer")
	if eng.followUpPending(th.ID) || eng.hasActiveRun(th.ID) {
		t.Fatalf("thread still busy after stop: followUp=%v active=%v", eng.followUpPending(th.ID), eng.hasActiveRun(th.ID))
	}
	if got := countUserMessages(t, eng, th.ID, redispatchSteerText); got != 1 {
		t.Fatalf("expected 1 steered user message, got %d", got)
	}
	runs, err := eng.store.ListRuns(ctx, th.ID)
	if err != nil || len(runs) != 1 {
		t.Fatalf("ListRuns = (%d runs, %v), want 1: the cancelled steer must not start a turn", len(runs), err)
	}
	// The provider message boundary guessed the steer answered, but the
	// result listed it as queued: the held run replaced that guess, so
	// run-less output after Stop does not reopen the run.
	eng.handleProviderEvent(ctx, sessionFor(t, eng, th.ID), textEvent("msg_4", "stray"))
	if eng.hasActiveRun(th.ID) {
		t.Fatal("output after Stop reopened the run through the boundary guess")
	}
	mu.Lock()
	defer mu.Unlock()
	if ends != 1 {
		t.Fatalf("run ended %d times, want once", ends)
	}
}

// A second steer written while a settled run awaits the first one's follow-up
// is started in that follow-up turn. Its confirmation must count as answered,
// so the run ends with that turn instead of waiting out the follow-up window.
func TestClaudeExtraSteerStartedInFollowUpEndsRun(t *testing.T) {
	ctx := context.Background()
	eng, err := NewEngine(Config{
		Store:              openTestStore(t),
		Registry:           provider.NewRegistry(fakeClaudeAdapter(t, "extra")),
		EffectPollInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.followUpWindow = 10 * time.Second
	eng.StartEffectWorkers(ctx)
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })
	th, err := eng.store.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Claude extra steer", ProviderID: provider.ClaudeDriverID, ModelID: "claude-sonnet-4-6"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	var mu sync.Mutex
	ends := 0
	eng.AddOnThreadRunEnd(func(threadID, _ string, _ protocol.RunStatus, _ string) {
		if threadID == th.ID {
			mu.Lock()
			ends++
			mu.Unlock()
		}
	})

	if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "Start long task"}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool { return eng.hasLiveSession(th.ID) && eng.hasActiveRun(th.ID) }, "run did not start")
	if _, err := eng.SteerMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "First steer"}); err != nil {
		t.Fatalf("SteerMessage 1: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool { return eng.followUpPending(th.ID) }, "settled run did not wait for the queued steer")
	if _, err := eng.SteerMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "Second steer"}); err != nil {
		t.Fatalf("SteerMessage 2: %v", err)
	}

	waitUntil(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return ends == 1
	}, "run did not end with the follow-up turn (waiting out the follow-up window?)")
	if eng.followUpPending(th.ID) || eng.hasActiveRun(th.ID) {
		t.Fatalf("thread still busy: followUp=%v active=%v", eng.followUpPending(th.ID), eng.hasActiveRun(th.ID))
	}
	msgs := listThreadMessages(t, eng, th.ID)
	last := msgs[len(msgs)-1]
	if last.Role != protocol.RoleAssistant || last.Text != "Steer reply." || last.Status != "complete" {
		t.Fatalf("last message = %s/%s/%q, want the complete steer reply", last.Role, last.Status, last.Text)
	}
	for _, text := range []string{"First steer", "Second steer"} {
		if got := countUserMessages(t, eng, th.ID, text); got != 1 {
			t.Fatalf("%q persisted %d times, want once", text, got)
		}
	}
}

// A follow-up after an errored turn that loses the reopen race (a stop takes
// it while its message is being written) leaves nothing behind: the new run
// and its message are deleted, nothing is published for that run, and the
// errored run stays failed and ends once.
func TestErrorFollowUpLosingReopenRaceDeletesNewRun(t *testing.T) {
	ctx, eng, as, th, runID := startUnackedSteerThread(t)
	var endsMu sync.Mutex
	endCount := 0
	eng.AddOnThreadRunEnd(func(threadID, _ string, _ protocol.RunStatus, _ string) {
		if threadID == th.ID {
			endsMu.Lock()
			endCount++
			endsMu.Unlock()
		}
	})
	ends := func() int {
		endsMu.Lock()
		defer endsMu.Unlock()
		return endCount
	}
	pending := as.ctrl.PendingSteers()
	if len(pending) != 1 {
		t.Fatalf("ledger = %+v, want the unacked steer", pending)
	}
	eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventTurnCompleted, TurnCompleted: &provider.TurnCompletedEvent{
		Outcome: "error", Error: "error_max_turns", QueuedSteerIDs: []string{pending[0].ID},
	}})
	if !eng.followUpPending(th.ID) || ends() != 1 {
		t.Fatalf("after the error: followUp=%v ends=%d, want armed and the errored run ended", eng.followUpPending(th.ID), ends())
	}

	sub := eng.Hub().Subscribe(EventFilter{ThreadID: th.ID})
	defer sub.Close()
	eng.beforeFollowUpReopen = func() {
		eng.beforeFollowUpReopen = nil
		if err := eng.StopThread(ctx, "cmd-stop", protocol.ThreadStopParams{ThreadID: th.ID}); err != nil {
			t.Errorf("StopThread: %v", err)
		}
	}
	eng.handleProviderEvent(ctx, as, textEvent("api-msg-2", "Reply."))

	if eng.hasActiveRun(th.ID) || eng.followUpPending(th.ID) {
		t.Fatalf("after stop in the reopen gap: active=%v followUp=%v", eng.hasActiveRun(th.ID), eng.followUpPending(th.ID))
	}
	runs, err := eng.store.ListRuns(ctx, th.ID)
	if err != nil || len(runs) != 1 || runs[0].ID != runID {
		t.Fatalf("runs = (%+v, %v), want only the errored run", runs, err)
	}
	if runs[0].Status != protocol.RunStatusFailed || runs[0].Error == "" {
		t.Fatalf("errored run = %+v, want failed with its error", runs[0])
	}
	if ends() != 1 {
		t.Fatalf("run-end hooks = %d, want the errored run's only", ends())
	}

	deletedMsg := false
	for drained := false; !drained; {
		select {
		case ev := <-sub.Events():
			if ev.Delta != nil && ev.Delta.RunID != "" && ev.Delta.RunID != runID {
				t.Fatalf("published %s for the unused run %s", ev.Delta.Kind, ev.Delta.RunID)
			}
			if ev.Hint != nil && ev.Hint.Table == protocol.TableMessages && ev.Hint.Op == protocol.HintDelete {
				deletedMsg = true
			}
		case <-time.After(200 * time.Millisecond):
			drained = true
		}
	}
	if !deletedMsg {
		t.Fatal("no delete hint for the unused follow-up message")
	}
	for _, m := range listThreadMessages(t, eng, th.ID) {
		if m.Role == protocol.RoleAssistant && m.RunID != runID {
			t.Fatalf("unused follow-up message kept: %+v", m)
		}
	}
}

// Once the provider confirms it started the follow-up turn (Claude's
// "started" after the result), the follow-up no longer expires: a first
// output slower than followUpWindow still lands in the held run, and Stop
// or an output-less result still end it exactly once.
func TestStartedFollowUpOutlastsWindow(t *testing.T) {
	for _, end := range []string{"reply", "stop", "empty"} {
		t.Run(end, func(t *testing.T) {
			ctx, eng, as, th, runID := startUnackedSteerThread(t)
			eng.followUpWindow = time.Minute
			ends := countRunEnds(eng, &runID)
			as.mu.Lock()
			steerID := as.pendingSteerID
			as.mu.Unlock()
			eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
			as.mu.Lock()
			fu := as.followUp
			as.mu.Unlock()
			if fu == nil {
				t.Fatal("unanswered steer did not arm a follow-up")
			}
			eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventSteered, Steered: &provider.SteeredEvent{SteerID: steerID}})
			// The window passes before the follow-up turn's first output.
			eng.expireFollowUp(as, fu)
			if !eng.followUpPending(th.ID) || ends.get() != 0 {
				t.Fatalf("started follow-up expired: pending=%v ends=%d", eng.followUpPending(th.ID), ends.get())
			}

			switch end {
			case "reply":
				eng.handleProviderEvent(ctx, as, textEvent("api-msg-2", "Slow reply."))
				eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
				msgs := settledMessages(t, ctx, eng.store, eng, th.ID)
				last := msgs[len(msgs)-1]
				if last.Text != "Slow reply." || last.RunID != runID || last.Status != "complete" {
					t.Fatalf("slow reply = %q run %q [%s], want complete in run %q:%s", last.Text, last.RunID, last.Status, runID, describeMessages(msgs))
				}
			case "stop":
				eng.finishThreadFollowUp(th.ID)
				eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
			case "empty":
				eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
			}
			waitUntil(t, 3*time.Second, func() bool { return ends.get() == 1 }, "held run did not end")
			if eng.followUpPending(th.ID) || eng.hasActiveRun(th.ID) {
				t.Fatalf("thread still busy: followUp=%v active=%v", eng.followUpPending(th.ID), eng.hasActiveRun(th.ID))
			}
			if run, err := eng.store.GetRun(ctx, runID); err != nil || run.Status != protocol.RunStatusCompleted {
				t.Fatalf("run = (%+v, %v), want completed", run, err)
			}
			time.Sleep(50 * time.Millisecond)
			if n := ends.get(); n != 1 {
				t.Fatalf("run ended %d times, want once", n)
			}
		})
	}
}

// An interrupt (or "send now") while a held follow-up's turn has started but
// shown no output waits for that turn's interrupted result. Starting the new
// turn first would let that late result end the new run. The interrupted
// follow-up ends its run without draining the queue into the new turn.
func TestInterruptAwaitsStartedFollowUpTurn(t *testing.T) {
	ctx := context.Background()
	eng, err := NewEngine(Config{
		Store:              openTestStore(t),
		Registry:           provider.NewRegistry(fakeClaudeAdapter(t, "interrupted")),
		EffectPollInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })
	th, err := eng.store.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Claude interrupt", ProviderID: provider.ClaudeDriverID, ModelID: "claude-sonnet-4-6"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	var mu sync.Mutex
	runEnds := map[string]int{}
	eng.AddOnThreadRunEnd(func(threadID, runID string, _ protocol.RunStatus, _ string) {
		if threadID == th.ID {
			mu.Lock()
			runEnds[runID]++
			mu.Unlock()
		}
	})
	ends := func(runID string) int {
		mu.Lock()
		defer mu.Unlock()
		return runEnds[runID]
	}

	first, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "Start long task"})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool { return eng.hasLiveSession(th.ID) && eng.hasActiveRun(th.ID) }, "run did not start")
	if _, err := eng.SteerMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: redispatchSteerText}); err != nil {
		t.Fatalf("SteerMessage: %v", err)
	}
	as := sessionFor(t, eng, th.ID)
	waitUntil(t, 3*time.Second, func() bool {
		as.mu.Lock()
		defer as.mu.Unlock()
		return as.followUp != nil && as.followUp.started
	}, "follow-up turn did not start")

	if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "Queued for later", Delivery: "queue"}); err != nil {
		t.Fatalf("queue SendMessage: %v", err)
	}
	queued, _ := eng.store.ListQueuedMessages(ctx, th.ID)
	if len(queued) != 1 {
		t.Fatalf("queue = %+v, want 1 item", queued)
	}

	next, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "New direction", Delivery: "interrupt"})
	if err != nil || next.Run == nil {
		t.Fatalf("interrupt SendMessage = (%+v, %v)", next, err)
	}
	if ends(first.Run.ID) != 1 {
		t.Fatalf("held run ended %d times before the new turn started, want once", ends(first.Run.ID))
	}
	// Past the fake CLI's delayed interrupted result: the new run keeps going.
	time.Sleep(600 * time.Millisecond)
	if n := ends(next.Run.ID); n != 0 {
		t.Fatalf("the follow-up turn's late result ended the new run (%d ends)", n)
	}
	if got, err := eng.store.GetThread(ctx, th.ID); err != nil || got.ActiveRunID != next.Run.ID {
		t.Fatalf("active run = (%q, %v), want %q", got.ActiveRunID, err, next.Run.ID)
	}
	if n := ends(first.Run.ID); n != 1 {
		t.Fatalf("held run ended %d times, want once", n)
	}
	// The interrupted follow-up doesn't drain the queue into the new turn.
	if q, _ := eng.store.ListQueuedMessages(ctx, th.ID); len(q) != 1 || q[0].ID != queued[0].ID {
		t.Fatalf("interrupted follow-up drained the queue: %+v", q)
	}
}
