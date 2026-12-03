//go:build eval

package evals

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

type evalProviderChoice struct {
	Info    protocol.ProviderInfo
	ModelID string
}

func resolveEvalModelID(p protocol.ProviderInfo) string {
	switch p.ID {
	case provider.AntigravityDriverID:
		if override := strings.TrimSpace(os.Getenv("NOVA_EVAL_ANTIGRAVITY_MODEL")); override != "" {
			return override
		}
		if def := strings.TrimSpace(p.DefaultModel); def != "" {
			return def
		}
		return "gemini-4-neon"
	case provider.ClaudeDriverID:
		if override := strings.TrimSpace(os.Getenv("NOVA_EVAL_CLAUDE_MODEL")); override != "" {
			return override
		}
		return strings.TrimSpace(p.DefaultModel)
	case provider.CodexDriverID:
		if override := strings.TrimSpace(os.Getenv("NOVA_EVAL_CODEX_MODEL")); override != "" {
			return override
		}
		return strings.TrimSpace(p.DefaultModel)
	default:
		return strings.TrimSpace(p.DefaultModel)
	}
}

func listAuthenticatedLocalProviders(t *testing.T, env *evalEnv, order ...string) []evalProviderChoice {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	res, err := env.Client.ProviderList(ctx)
	if err != nil {
		t.Fatalf("provider.list failed: %v", err)
	}

	byID := make(map[string]protocol.ProviderInfo, len(res.Providers))
	for _, p := range res.Providers {
		if p.HostID != "" && p.HostID != "local" {
			continue
		}
		byID[p.ID] = p
	}

	var out []evalProviderChoice
	for _, id := range order {
		p, ok := byID[id]
		if !ok || !p.Available || !p.Authenticated {
			continue
		}
		out = append(out, evalProviderChoice{
			Info:    p,
			ModelID: resolveEvalModelID(p),
		})
	}
	return out
}

func pickFirstLocalProvider(t *testing.T, env *evalEnv, evalName string) evalProviderChoice {
	t.Helper()
	order := []string{
		provider.AntigravityDriverID,
		provider.ClaudeDriverID,
		provider.CodexDriverID,
	}
	avail := listAuthenticatedLocalProviders(t, env, order...)
	if len(avail) == 0 {
		t.Skipf("skipping %s: none of %v are installed and authenticated locally", evalName, order)
	}
	return avail[0]
}

func extractMessageText(m protocol.Message) string {
	if txt := strings.TrimSpace(m.Text); txt != "" {
		return txt
	}
	var b strings.Builder
	for _, p := range m.Parts {
		if p.Type == "text" {
			if txt := strings.TrimSpace(p.Text); txt != "" {
				if b.Len() > 0 {
					b.WriteByte('\n')
				}
				b.WriteString(txt)
			}
		}
	}
	return strings.TrimSpace(b.String())
}

func countCompletedAssistantMessages(msgs []protocol.Message) int {
	n := 0
	for _, m := range msgs {
		if m.Role != protocol.RoleAssistant {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(m.Status), "streaming") {
			continue
		}
		if extractMessageText(m) != "" {
			n++
		}
	}
	return n
}

func assistantTextAfter(msgs []protocol.Message, startIdx int) string {
	if startIdx < 0 {
		startIdx = 0
	}
	if startIdx >= len(msgs) {
		return ""
	}
	return assistantResponseText(msgs[startIdx:])
}

// waitForNextTurnSettle waits for a follow-up or auto-wake turn on threadID to
// start after the prior baseline and settle with a new completed assistant reply.
func waitForNextTurnSettle(
	t *testing.T,
	env *evalEnv,
	threadID string,
	beforeMsgCount int,
	beforeAssistantCount int,
	beforeTurnEnded *time.Time,
	timeout time.Duration,
) (protocol.Thread, *protocol.MessageListResult) {
	t.Helper()
	if timeout <= 0 {
		timeout = 3 * time.Minute
	}

	deadline := time.Now().Add(timeout)
	var (
		lastThread protocol.Thread
		lastRes    *protocol.MessageListResult
	)

	for time.Now().Before(deadline) {
		pollCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		th, terr := env.Client.ThreadGet(pollCtx, threadID)
		if terr != nil {
			cancel()
			var rpcErr *protocol.RPCError
			if errors.As(terr, &rpcErr) && rpcErr.Code == protocol.ErrCodeNotFound {
				t.Fatalf("thread %s disappeared while waiting for next turn: %v%s",
					threadID, terr, fetchRecentNotificationsSummary(env.Client, threadID))
			}
			time.Sleep(500 * time.Millisecond)
			continue
		}

		msgRes, merr := env.Client.MessageList(pollCtx, protocol.MessageListParams{
			ThreadID: threadID,
			Limit:    200,
		})
		cancel()
		if merr != nil {
			time.Sleep(500 * time.Millisecond)
			continue
		}

		lastThread = *th
		lastRes = msgRes

		if th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != "" || hasStreamingAssistantMessage(msgRes.Messages) {
			time.Sleep(500 * time.Millisecond)
			continue
		}

		turnAdvanced := th.LastTurnEndedAt != nil && (beforeTurnEnded == nil || th.LastTurnEndedAt.After(*beforeTurnEnded))
		newAssistant := countCompletedAssistantMessages(msgRes.Messages) > beforeAssistantCount
		newError := th.Status == protocol.ThreadStatusError || strings.TrimSpace(th.LastError) != ""

		if newAssistant || newError || (turnAdvanced && len(msgRes.Messages) > beforeMsgCount) {
			return lastThread, lastRes
		}

		time.Sleep(350 * time.Millisecond)
	}

	msgCount := 0
	if lastRes != nil {
		msgCount = len(lastRes.Messages)
	}
	t.Fatalf(
		"timed out after %s waiting for follow-up turn on thread %s (status=%q activeRun=%q lastError=%q messages=%d before=%d)",
		timeout, threadID, lastThread.Status, lastThread.ActiveRunID, lastThread.LastError, msgCount, beforeMsgCount,
	)
	return lastThread, lastRes
}

func selectClarifyOptionValue(req protocol.RuntimeRequest, targetLabel string) map[string][]string {
	want := strings.ToLower(strings.TrimSpace(targetLabel))
	answers := make(map[string][]string)

	if len(req.Questions) == 0 {
		answers["q-1"] = []string{targetLabel}
		return answers
	}

	for i, q := range req.Questions {
		qid := strings.TrimSpace(q.ID)
		if qid == "" {
			qid = "q-1"
		}
		if i > 0 {
			// If the model emitted multiple questions, pick the matching option or first option.
			if len(q.Options) > 0 {
				val := strings.TrimSpace(q.Options[0].ID)
				if val == "" {
					val = strings.TrimSpace(q.Options[0].Label)
				}
				if val != "" {
					answers[qid] = []string{val}
					continue
				}
			}
			answers[qid] = []string{targetLabel}
			continue
		}

		chosen := ""
		for _, opt := range q.Options {
			if strings.Contains(strings.ToLower(opt.Label), want) || strings.Contains(strings.ToLower(opt.ID), want) {
				chosen = strings.TrimSpace(opt.ID)
				if chosen == "" {
					chosen = strings.TrimSpace(opt.Label)
				}
				break
			}
		}
		if chosen == "" {
			chosen = targetLabel
		}
		answers[qid] = []string{chosen}
	}
	return answers
}

// TestEval_ClarifyNeedsYouAndConfirmWake verifies that a live provider can call
// non-blocking nova_clarify_questions, leave a persistent pending RequestKindClarify
// card after the turn settles, and wake automatically when resolved with confirm.
func TestEval_ClarifyNeedsYouAndConfirmWake(t *testing.T) {
	env := startEvalEnv(t)
	prov := pickFirstLocalProvider(t, env, "TestEval_ClarifyNeedsYouAndConfirmWake")
	t.Logf("running clarify Needs you + confirm wake eval with provider=%s model=%q", prov.Info.ID, prov.ModelID)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	repoDir := initEvalGitRepo(t)
	proj, err := env.Client.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "Eval Clarify Wake Project",
		RootPath: repoDir,
	})
	if err != nil {
		t.Fatalf("project.create: %v", err)
	}

	thread, err := env.Client.ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID:      proj.ID,
		Title:          "Eval Clarify Confirm Wake",
		ProviderID:     prov.Info.ID,
		ModelID:        prov.ModelID,
		WorktreeMode:   "checkout",
		PermissionMode: protocol.PermissionFullAccess,
	})
	if err != nil {
		t.Fatalf("thread.create: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer stopCancel()
		_, _ = env.Client.ThreadStop(stopCtx, protocol.ThreadStopParams{ThreadID: thread.ID, Teardown: true})
	})

	turn1Prompt := `You MUST call the nova_clarify_questions MCP tool right now (using default non-blocking mode; do NOT set blocking=true) to ask the user to choose between option "Alpha" and option "Beta" before proceeding. Do not modify any files. Immediately finish your turn after calling nova_clarify_questions and wait for the user's choice.`
	sendCtx, sendCancel := context.WithTimeout(context.Background(), 30*time.Second)
	sendRes, err := env.Client.MessageSend(sendCtx, protocol.MessageSendParams{
		ThreadID:       thread.ID,
		Text:           turn1Prompt,
		ProviderID:     prov.Info.ID,
		ModelID:        prov.ModelID,
		PermissionMode: protocol.PermissionFullAccess,
	})
	sendCancel()
	if err != nil {
		t.Fatalf("message.send turn 1: %v", err)
	}
	if sendRes == nil || sendRes.Run == nil {
		t.Fatalf("message.send turn 1 returned no active run: %+v", sendRes)
	}

	settled1, msgs1 := waitForTurnSettle(t, env.Client, thread.ID, 3*time.Minute)
	assertNoSchemaErrorString(t, "turn1.lastError", settled1.LastError)
	assertNoProviderSchemaErrors(t, msgs1)
	if settled1.Status == protocol.ThreadStatusError {
		t.Fatalf("turn 1 ended in error status (lastError=%q)", settled1.LastError)
	}
	if strings.TrimSpace(settled1.LastError) != "" {
		t.Fatalf("turn 1 recorded lastError=%q", settled1.LastError)
	}

	reqCtx, reqCancel := context.WithTimeout(context.Background(), 15*time.Second)
	reqList, err := env.Client.RequestList(reqCtx, protocol.RequestListParams{
		ThreadID: thread.ID,
		Status:   protocol.RequestStatusPending,
	})
	reqCancel()
	if err != nil {
		t.Fatalf("request.list: %v", err)
	}

	var clarifyReq *protocol.RuntimeRequest
	for i := range reqList.Requests {
		if reqList.Requests[i].Kind == protocol.RequestKindClarify && reqList.Requests[i].Status == protocol.RequestStatusPending {
			clarifyReq = &reqList.Requests[i]
			break
		}
	}
	if clarifyReq == nil {
		t.Fatalf("expected a pending RequestKindClarify in request.list after turn 1 settled, got %d requests (%+v); assistant reply: %s",
			len(reqList.Requests), reqList.Requests, truncateEvalText(assistantResponseText(msgs1), 600))
	}
	t.Logf("persisted pending clarify request id=%s title=%q questions=%d", clarifyReq.ID, clarifyReq.Title, len(clarifyReq.Questions))

	beforeMsgCount := len(msgs1)
	beforeAssistantCount := countCompletedAssistantMessages(msgs1)
	beforeTurnEnded := settled1.LastTurnEndedAt

	answers := selectClarifyOptionValue(*clarifyReq, "Beta")
	resolveCtx, resolveCancel := context.WithTimeout(context.Background(), 20*time.Second)
	resolved, err := env.Client.RequestResolve(resolveCtx, protocol.RequestResolveParams{
		ID: clarifyReq.ID,
		Resolution: protocol.RuntimeRequestResolution{
			Decision: "confirm",
			Answers:  answers,
		},
	})
	resolveCancel()
	if err != nil {
		t.Fatalf("request.resolve(%s): %v", clarifyReq.ID, err)
	}
	if resolved.Status != protocol.RequestStatusResolved {
		t.Fatalf("expected resolved status after confirm, got %q", resolved.Status)
	}

	settled2, msgRes2 := waitForNextTurnSettle(t, env, thread.ID, beforeMsgCount, beforeAssistantCount, beforeTurnEnded, 3*time.Minute)
	assertNoSchemaErrorString(t, "turn2.lastError", settled2.LastError)
	assertNoProviderSchemaErrors(t, msgRes2.Messages)
	if settled2.Status == protocol.ThreadStatusError {
		t.Fatalf("auto-wake follow-up turn ended in error status (lastError=%q)", settled2.LastError)
	}
	if strings.TrimSpace(settled2.LastError) != "" {
		t.Fatalf("auto-wake follow-up turn recorded lastError=%q", settled2.LastError)
	}

	followUpReply := assistantTextAfter(msgRes2.Messages, beforeMsgCount)
	if followUpReply == "" {
		t.Fatalf("expected non-empty assistant follow-up reply after confirm wake (messages=%d before=%d)", len(msgRes2.Messages), beforeMsgCount)
	}
	t.Logf("clarify wake follow-up reply (%d chars): %s", len(followUpReply), truncateEvalText(followUpReply, 400))
	if !strings.Contains(strings.ToLower(followUpReply), "beta") {
		t.Fatalf("expected follow-up reply to acknowledge chosen option \"Beta\", got:\n%s", truncateEvalText(followUpReply, 800))
	}

	afterReqCtx, afterReqCancel := context.WithTimeout(context.Background(), 15*time.Second)
	afterReqList, err := env.Client.RequestList(afterReqCtx, protocol.RequestListParams{
		ThreadID: thread.ID,
		Status:   protocol.RequestStatusPending,
	})
	afterReqCancel()
	if err != nil {
		t.Fatalf("request.list after confirm: %v", err)
	}
	for _, r := range afterReqList.Requests {
		if r.ID == clarifyReq.ID {
			t.Fatalf("clarify request %s still pending after confirm resolve", clarifyReq.ID)
		}
	}
}

// TestEval_CaptainReactorCrewWake verifies that when a child crew thread
// completes a live run under a Captain, CaptainReactor automatically wakes the
// Captain and persists a structured TurnItemKindNotification item on the
// Captain's timeline (not a fake user message).
func TestEval_CaptainReactorCrewWake(t *testing.T) {
	env := startEvalEnv(t)
	prov := pickFirstLocalProvider(t, env, "TestEval_CaptainReactorCrewWake")
	t.Logf("running CaptainReactor crew wake eval with provider=%s model=%q", prov.Info.ID, prov.ModelID)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	repoDir := initEvalGitRepo(t)
	proj, err := env.Client.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "Eval CaptainReactor Project",
		RootPath: repoDir,
	})
	if err != nil {
		t.Fatalf("project.create: %v", err)
	}

	// Start the Captain idle (AutoStart: false) so any timeline items and turns
	// come strictly from CaptainReactor reacting to the crew run completion.
	captain, err := env.Client.CaptainCreate(ctx, protocol.CaptainCreateParams{
		Title:          "Eval Reactor Captain",
		ProjectID:      proj.ID,
		WorktreeMode:   "checkout",
		ProviderID:     prov.Info.ID,
		ModelID:        prov.ModelID,
		PermissionMode: protocol.PermissionFullAccess,
		AutoStart:      false,
		Meta: protocol.CaptainMeta{
			Alias:       "eval-reactor-captain",
			Description: "Real-model eval Captain verifying automatic CaptainReactor crew-completion wake",
		},
	})
	if err != nil {
		t.Fatalf("captain.create: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer stopCancel()
		_, _ = env.Client.ThreadStop(stopCtx, protocol.ThreadStopParams{ThreadID: captain.ID, Teardown: true})
	})

	crew, err := env.Client.ThreadCreate(ctx, protocol.ThreadCreateParams{
		Title:          "Eval Crew Worker",
		ProjectID:      proj.ID,
		ParentThreadID: captain.ID,
		CaptainID:      captain.ID,
		Kind:           protocol.ThreadKindSubagent,
		ProviderID:     prov.Info.ID,
		ModelID:        prov.ModelID,
		WorktreeMode:   "checkout",
		PermissionMode: protocol.PermissionFullAccess,
	})
	if err != nil {
		t.Fatalf("thread.create (crew): %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer stopCancel()
		_, _ = env.Client.ThreadStop(stopCtx, protocol.ThreadStopParams{ThreadID: crew.ID, Teardown: true})
	})

	const crewToken = "CREW_REACTOR_DONE_9182"
	sendCtx, sendCancel := context.WithTimeout(context.Background(), 30*time.Second)
	sendRes, err := env.Client.MessageSend(sendCtx, protocol.MessageSendParams{
		ThreadID:       crew.ID,
		Text:           "Reply in one short sentence confirming task " + crewToken + " succeeded. Do not modify any files.",
		ProviderID:     prov.Info.ID,
		ModelID:        prov.ModelID,
		PermissionMode: protocol.PermissionFullAccess,
	})
	sendCancel()
	if err != nil {
		t.Fatalf("message.send (crew): %v", err)
	}
	if sendRes == nil || sendRes.Run == nil {
		t.Fatalf("message.send (crew) returned no active run: %+v", sendRes)
	}

	crewSettled, crewMsgs := waitForTurnSettle(t, env.Client, crew.ID, 3*time.Minute)
	assertNoSchemaErrorString(t, "crew.lastError", crewSettled.LastError)
	assertNoProviderSchemaErrors(t, crewMsgs)
	if crewSettled.Status == protocol.ThreadStatusError {
		t.Fatalf("crew turn ended in error status (lastError=%q)", crewSettled.LastError)
	}
	if strings.TrimSpace(crewSettled.LastError) != "" {
		t.Fatalf("crew turn recorded lastError=%q", crewSettled.LastError)
	}
	crewReply := assistantResponseText(crewMsgs)
	if crewReply == "" {
		t.Fatalf("crew turn produced empty assistant response")
	}
	t.Logf("crew completed (%d chars): %s", len(crewReply), truncateEvalText(crewReply, 300))

	// Wait for CaptainReactor to coalesce the crew completion, persist a
	// TurnItemKindNotification on the Captain, and complete the wake turn.
	deadline := time.Now().Add(3 * time.Minute)
	var (
		capThread protocol.Thread
		capMsgRes *protocol.MessageListResult
		notifItem *protocol.TurnItem
	)
	for time.Now().Before(deadline) {
		pollCtx, pollCancel := context.WithTimeout(context.Background(), 15*time.Second)
		th, terr := env.Client.ThreadGet(pollCtx, captain.ID)
		if terr != nil {
			pollCancel()
			time.Sleep(500 * time.Millisecond)
			continue
		}
		res, merr := env.Client.MessageList(pollCtx, protocol.MessageListParams{
			ThreadID: captain.ID,
			Limit:    200,
		})
		pollCancel()
		if merr != nil {
			time.Sleep(500 * time.Millisecond)
			continue
		}

		capThread = *th
		capMsgRes = res
		notifItem = nil
		for i := range res.TurnItems {
			it := res.TurnItems[i]
			if it.Kind == protocol.TurnItemKindNotification {
				copied := it
				notifItem = &copied
				if it.SubThreadID == crew.ID || strings.Contains(it.InputSummary, crew.ID) {
					break
				}
			}
		}

		if th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != "" || hasStreamingAssistantMessage(res.Messages) {
			time.Sleep(500 * time.Millisecond)
			continue
		}

		if notifItem != nil && (countCompletedAssistantMessages(res.Messages) > 0 || th.Status == protocol.ThreadStatusError || strings.TrimSpace(th.LastError) != "") {
			break
		}
		time.Sleep(350 * time.Millisecond)
	}

	if capMsgRes == nil || notifItem == nil {
		var turnItems []protocol.TurnItem
		var msgCount int
		if capMsgRes != nil {
			turnItems = capMsgRes.TurnItems
			msgCount = len(capMsgRes.Messages)
		}
		t.Fatalf("CaptainReactor did not record a TurnItemKindNotification on Captain %s (status=%q lastError=%q messages=%d turnItems=%+v)",
			captain.ID, capThread.Status, capThread.LastError, msgCount, turnItems)
	}

	assertNoSchemaErrorString(t, "captain.lastError", capThread.LastError)
	assertNoProviderSchemaErrors(t, capMsgRes.Messages)
	if capThread.Status == protocol.ThreadStatusError {
		t.Fatalf("Captain auto-wake turn ended in error status (lastError=%q)", capThread.LastError)
	}
	if strings.TrimSpace(capThread.LastError) != "" {
		t.Fatalf("Captain auto-wake turn recorded lastError=%q", capThread.LastError)
	}

	if notifItem.Kind != protocol.TurnItemKindNotification {
		t.Fatalf("expected TurnItemKindNotification, got %q", notifItem.Kind)
	}
	if notifItem.SubThreadID != crew.ID && !strings.Contains(notifItem.InputSummary, crew.ID) {
		t.Fatalf("expected notification item to reference crew thread %s, got %+v", crew.ID, notifItem)
	}

	for _, m := range capMsgRes.Messages {
		if m.Role == protocol.RoleUser {
			t.Fatalf("Captain timeline must NOT contain a fake user message from CaptainReactor wake, found user message %s: %q",
				m.ID, truncateEvalText(extractMessageText(m), 300))
		}
	}

	capReply := assistantResponseText(capMsgRes.Messages)
	if capReply == "" {
		t.Fatalf("expected Captain to wake and produce a non-empty assistant response (messages=%d)", len(capMsgRes.Messages))
	}
	t.Logf("CaptainReactor notification id=%s title=%q; Captain reply (%d chars): %s",
		notifItem.ID, notifItem.Title, len(capReply), truncateEvalText(capReply, 400))
}

// TestEval_ProviderSwitchContextHandoff verifies that switching a live thread
// from provider A to provider B via thread.update preserves conversation context
// via Nova's synthesized Context handoff (full_thread_summary) preamble.
func TestEval_ProviderSwitchContextHandoff(t *testing.T) {
	env := startEvalEnv(t)
	order := []string{
		provider.AntigravityDriverID,
		provider.ClaudeDriverID,
		provider.CodexDriverID,
	}
	avail := listAuthenticatedLocalProviders(t, env, order...)
	if len(avail) < 2 {
		ids := make([]string, 0, len(avail))
		for _, p := range avail {
			ids = append(ids, p.Info.ID)
		}
		t.Skipf("skipping provider switch handoff eval: need at least 2 installed and authenticated local providers, found %d (%v)", len(avail), ids)
	}

	provA := avail[0]
	provB := avail[1]
	t.Logf("running provider switch handoff eval: providerA=%s (model=%q) -> providerB=%s (model=%q)",
		provA.Info.ID, provA.ModelID, provB.Info.ID, provB.ModelID)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	repoDir := initEvalGitRepo(t)
	proj, err := env.Client.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "Eval Provider Handoff Project",
		RootPath: repoDir,
	})
	if err != nil {
		t.Fatalf("project.create: %v", err)
	}

	thread, err := env.Client.ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID:      proj.ID,
		Title:          "Eval Provider Switch Handoff",
		ProviderID:     provA.Info.ID,
		ModelID:        provA.ModelID,
		WorktreeMode:   "checkout",
		PermissionMode: protocol.PermissionFullAccess,
	})
	if err != nil {
		t.Fatalf("thread.create: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer stopCancel()
		_, _ = env.Client.ThreadStop(stopCtx, protocol.ThreadStopParams{ThreadID: thread.ID, Teardown: true})
	})

	const canary = "NOVA_HANDOFF_CANARY_7429"
	send1Ctx, send1Cancel := context.WithTimeout(context.Background(), 30*time.Second)
	send1Res, err := env.Client.MessageSend(send1Ctx, protocol.MessageSendParams{
		ThreadID:       thread.ID,
		Text:           "Remember this exact canary phrase for our next turn: " + canary + ". Reply concisely repeating " + canary + " to confirm. Do not modify any files.",
		ProviderID:     provA.Info.ID,
		ModelID:        provA.ModelID,
		PermissionMode: protocol.PermissionFullAccess,
	})
	send1Cancel()
	if err != nil {
		t.Fatalf("message.send turn 1 (%s): %v", provA.Info.ID, err)
	}
	if send1Res == nil || send1Res.Run == nil {
		t.Fatalf("message.send turn 1 (%s) returned no active run: %+v", provA.Info.ID, send1Res)
	}

	settled1, msgs1 := waitForTurnSettle(t, env.Client, thread.ID, 3*time.Minute)
	assertNoSchemaErrorString(t, "turn1.lastError", settled1.LastError)
	assertNoProviderSchemaErrors(t, msgs1)
	if settled1.Status == protocol.ThreadStatusError {
		t.Fatalf("turn 1 (%s) ended in error status (lastError=%q)", provA.Info.ID, settled1.LastError)
	}
	if strings.TrimSpace(settled1.LastError) != "" {
		t.Fatalf("turn 1 (%s) recorded lastError=%q", provA.Info.ID, settled1.LastError)
	}
	turn1Reply := assistantResponseText(msgs1)
	if turn1Reply == "" {
		t.Fatalf("turn 1 (%s) produced empty assistant reply", provA.Info.ID)
	}
	t.Logf("turn 1 (%s) reply (%d chars): %s", provA.Info.ID, len(turn1Reply), truncateEvalText(turn1Reply, 300))

	beforeMsgCount := len(msgs1)
	beforeAssistantCount := countCompletedAssistantMessages(msgs1)
	beforeTurnEnded := settled1.LastTurnEndedAt

	// Switch the same thread to provider B via thread.update.
	updCtx, updCancel := context.WithTimeout(context.Background(), 15*time.Second)
	updated, err := env.Client.ThreadUpdate(updCtx, protocol.ThreadUpdateParams{
		ID:         thread.ID,
		ProviderID: &provB.Info.ID,
		ModelID:    &provB.ModelID,
	})
	updCancel()
	if err != nil {
		t.Fatalf("thread.update switch to %s: %v", provB.Info.ID, err)
	}
	if updated.ProviderID != provB.Info.ID {
		t.Fatalf("thread.update did not switch provider: got %q want %q", updated.ProviderID, provB.Info.ID)
	}

	send2Ctx, send2Cancel := context.WithTimeout(context.Background(), 30*time.Second)
	send2Res, err := env.Client.MessageSend(send2Ctx, protocol.MessageSendParams{
		ThreadID:       thread.ID,
		Text:           "What was the exact canary phrase from turn 1? Reply with the exact canary phrase. Do not modify any files.",
		ProviderID:     provB.Info.ID,
		ModelID:        provB.ModelID,
		PermissionMode: protocol.PermissionFullAccess,
	})
	send2Cancel()
	if err != nil {
		t.Fatalf("message.send turn 2 (%s): %v", provB.Info.ID, err)
	}
	if send2Res == nil || send2Res.Run == nil {
		t.Fatalf("message.send turn 2 (%s) returned no active run: %+v", provB.Info.ID, send2Res)
	}

	settled2, msgRes2 := waitForNextTurnSettle(t, env, thread.ID, beforeMsgCount, beforeAssistantCount, beforeTurnEnded, 3*time.Minute)
	assertNoSchemaErrorString(t, "turn2.lastError", settled2.LastError)
	assertNoProviderSchemaErrors(t, msgRes2.Messages)
	if settled2.Status == protocol.ThreadStatusError {
		t.Fatalf("turn 2 (%s) ended in error status (lastError=%q)", provB.Info.ID, settled2.LastError)
	}
	if strings.TrimSpace(settled2.LastError) != "" {
		t.Fatalf("turn 2 (%s) recorded lastError=%q", provB.Info.ID, settled2.LastError)
	}

	turn2Reply := assistantTextAfter(msgRes2.Messages, beforeMsgCount)
	if turn2Reply == "" {
		t.Fatalf("turn 2 (%s) produced empty assistant reply (messages=%d before=%d)", provB.Info.ID, len(msgRes2.Messages), beforeMsgCount)
	}
	t.Logf("turn 2 (%s) reply (%d chars): %s", provB.Info.ID, len(turn2Reply), truncateEvalText(turn2Reply, 400))
	if !strings.Contains(turn2Reply, canary) {
		t.Fatalf("expected turn 2 (%s) reply to contain canary %q from turn 1 (%s) via context handoff, got:\n%s",
			provB.Info.ID, canary, provA.Info.ID, truncateEvalText(turn2Reply, 800))
	}
}
