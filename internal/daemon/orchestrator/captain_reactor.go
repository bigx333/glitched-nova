package orchestrator

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/google/uuid"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// TurnItemKindNotification aliases protocol.TurnItemKindNotification for
// callers in the orchestrator package.
const TurnItemKindNotification = protocol.TurnItemKindNotification

const (
	// DefaultCaptainReactorCoalesceWindow bounds how long crew completions for
	// the same Captain are coalesced into one wake to prevent wake storms.
	DefaultCaptainReactorCoalesceWindow = 350 * time.Millisecond

	maxCrewSummaryChars              = 600
	minEarlierChars                  = 40
	queuedMessageModeNotification    = protocol.QueuedMessageModeNotification
	queuedMessageModeSteerRedispatch = protocol.QueuedMessageModeSteerRedispatch
)

// CrewCompletionSummary captures the outcome of one completed or failed crew run
// for structured notification persistence and Captain wake formatting.
type CrewCompletionSummary struct {
	CrewThreadID string `json:"crewThreadId"`
	RunID        string `json:"runId"`
	Title        string `json:"title"`
	Code         string `json:"code,omitempty"`
	Status       string `json:"status"` // "completed" | "failed"
	Branch       string `json:"branch,omitempty"`
	WorktreePath string `json:"worktreePath,omitempty"`
	Summary      string `json:"summary,omitempty"`
	Error        string `json:"error,omitempty"`
}

// AgentNotificationParams describes a structured inter-agent or crew-completion
// notification delivered to a target thread (typically a Captain).
type AgentNotificationParams struct {
	// Set only by the engine. Read and consume the durable batch under the target lock.
	subagentWake   bool
	CommandID      string                  `json:"-"` // Delivered once under this ID, if any.
	once           string                  // CommandID, once it has no receipt
	TargetThreadID string                  `json:"targetThreadId"`
	FromThreadID   string                  `json:"fromThreadId,omitempty"`
	FromTitle      string                  `json:"fromTitle,omitempty"`
	State          string                  `json:"state,omitempty"`  // e.g. "working" | "final" | "needs_you" | "failed"
	Status         string                  `json:"status,omitempty"` // e.g. "completed" | "failed"
	Title          string                  `json:"title,omitempty"`
	Preview        string                  `json:"preview,omitempty"`
	Summary        string                  `json:"summary,omitempty"`
	WakePrompt     string                  `json:"wakePrompt,omitempty"`
	Delivery       string                  `json:"delivery,omitempty"` // "queue" (default) | "auto" | "steer" | "interrupt"
	Branch         string                  `json:"branch,omitempty"`
	WorktreePath   string                  `json:"worktreePath,omitempty"`
	Error          string                  `json:"error,omitempty"`
	SourceRunID    string                  `json:"sourceRunId,omitempty"`
	Reports        []CrewCompletionSummary `json:"reports,omitempty"`
	SkipWake       bool                    `json:"skipWake,omitempty"`

	newsIDs []string // The crew reports that a card without a turn is for.
}

// AgentNotificationResult returns the persisted notification TurnItem and any
// resulting wake run or queued wake record.
type AgentNotificationResult struct {
	Item   protocol.TurnItem          `json:"item"`
	Result protocol.MessageSendResult `json:"result"`
}

type agentNotificationInput struct {
	FromThreadID string                  `json:"fromThreadId,omitempty"`
	FromTitle    string                  `json:"fromTitle,omitempty"`
	State        string                  `json:"state,omitempty"`
	Status       string                  `json:"status,omitempty"`
	Summary      string                  `json:"summary,omitempty"`
	Branch       string                  `json:"branch,omitempty"`
	WorktreePath string                  `json:"worktreePath,omitempty"`
	Error        string                  `json:"error,omitempty"`
	RunID        string                  `json:"runId,omitempty"`
	Reports      []CrewCompletionSummary `json:"reports,omitempty"`
}

// DeliverAgentNotification records a structured notification TurnItem on the
// target thread, emits TableTurnItems hint + DeltaToolActivity, and wakes or
// queues the recipient without polluting the timeline with raw
// `[agent report from ...]` user bubbles.
func (e *Engine) DeliverAgentNotification(ctx context.Context, params AgentNotificationParams) (AgentNotificationResult, error) {
	if id := params.CommandID; id != "" {
		defer e.commandLocks.Lock(id)()
		target := strings.TrimSpace(params.TargetThreadID)
		if rec, err := e.receiptOf(ctx, id, target, protocol.MethodThreadNotify); err != nil || rec != nil {
			return AgentNotificationResult{}, err
		}
		params.CommandID, params.once = "", id
		ctx = context.WithoutCancel(ctx) // Not half of it if the caller's connection ends.
		res, err := e.DeliverAgentNotification(ctx, params)
		if err == nil {
			err = e.RecordCommand(ctx, id, protocol.MethodThreadNotify, target)
		}
		return res, err
	}
	targetID := strings.TrimSpace(params.TargetThreadID)
	if targetID == "" {
		return AgentNotificationResult{}, fmt.Errorf("%w: targetThreadId is required", store.ErrInvalidInput)
	}

	delivery := strings.ToLower(strings.TrimSpace(params.Delivery))
	if delivery == "" {
		delivery = "queue"
	}
	switch delivery {
	case "auto", "queue", "steer", "interrupt":
	default:
		return AgentNotificationResult{}, fmt.Errorf("%w: invalid delivery mode %q", store.ErrInvalidInput, delivery)
	}

	if from, ok := e.reportedBy(ctx, params); ok {
		return e.reportNews(ctx, from, params)
	}

	defer e.threadLocks.Lock(targetID)()
	return e.deliverAgentNotificationLocked(ctx, targetID, delivery, params)
}

func (e *Engine) deliverAgentNotificationLocked(ctx context.Context, targetID, delivery string, params AgentNotificationParams) (AgentNotificationResult, error) {
	e.preemptIdleCompaction(targetID)
	e.NotifyThreadChanged(targetID)

	target, err := e.store.GetThread(ctx, targetID)
	if err != nil {
		return AgentNotificationResult{}, err
	}
	if target.Archived || target.ArchivedAt != nil {
		return AgentNotificationResult{}, fmt.Errorf("%w: target thread %s is archived", store.ErrInvalidInput, target.ID)
	}

	var projections []sqlite.Statement
	if target.Subagent != nil && target.Subagent.Status == protocol.SubagentStatusDraft {
		return AgentNotificationResult{}, fmt.Errorf("%w: start the draft first", store.ErrInvalidInput)
	}
	if params.subagentWake {
		if target.ActiveRunID != "" || e.threadBusy(target) || target.Status == protocol.ThreadStatusWaiting {
			return AgentNotificationResult{}, nil
		}
		reports, err := e.store.PendingSubagentReports(ctx, target.ID)
		if err != nil || len(reports) == 0 {
			return AgentNotificationResult{}, err
		}
		items := make([]CrewCompletionSummary, 0, len(reports))
		for _, report := range reports {
			child, err := e.store.GetThread(ctx, report.ThreadID)
			if err != nil {
				return AgentNotificationResult{}, err
			}
			if child.Subagent == nil || child.Archived || child.ParentThreadID != target.ID {
				return AgentNotificationResult{}, store.ErrNotFound
			}
			summary := e.buildCrewCompletionSummary(ctx, child, report.ReportRunID, report.ReportStatus, report.ReportError)
			if report.Snippet != "" {
				summary.Summary = report.Snippet
			}
			if child.Subagent.Path != "" {
				summary.Title = protocol.SubagentLabel(child.Subagent.Path) + " · " + summary.Title
			}
			items = append(items, summary)
		}
		params = buildCrewBatchNotificationParams(target, false, items)
		projections = store.SubagentWakeProjections(target.ID, reports, e.nowFn())
	}
	now := e.nowFn()
	fromTitle := strings.TrimSpace(params.FromTitle)
	fromID := strings.TrimSpace(params.FromThreadID)
	state := strings.TrimSpace(params.State)
	status := strings.TrimSpace(params.Status)
	summary := strings.TrimSpace(params.Summary)
	errText := strings.TrimSpace(params.Error)

	title := strings.TrimSpace(params.Title)
	if title == "" {
		sender := firstNonEmpty(fromTitle, fromID, "Agent")
		switch {
		case status != "":
			title = fmt.Sprintf("Agent %s: %s", status, sender)
		case state != "":
			title = fmt.Sprintf("Agent update (%s): %s", state, sender)
		default:
			title = fmt.Sprintf("Agent notification: %s", sender)
		}
	}

	preview := strings.TrimSpace(params.Preview)
	if preview == "" {
		preview = firstNonEmpty(summary, errText, title)
	}
	preview = truncateRunes(preview, maxToolPreviewBytes)

	inputPayload := agentNotificationInput{
		FromThreadID: fromID,
		FromTitle:    fromTitle,
		State:        state,
		Status:       status,
		Summary:      truncateRunes(summary, maxToolPreviewBytes),
		Branch:       strings.TrimSpace(params.Branch),
		WorktreePath: strings.TrimSpace(params.WorktreePath),
		Error:        truncateRunes(errText, maxCrewSummaryChars),
		RunID:        strings.TrimSpace(params.SourceRunID),
		Reports:      params.Reports,
	}
	inputJSON, _ := json.Marshal(inputPayload)

	phase := protocol.TurnPhaseDone
	if strings.EqualFold(status, string(protocol.RunStatusFailed)) || strings.EqualFold(state, "failed") || errText != "" {
		phase = protocol.TurnPhaseFailed
	}

	item := protocol.TurnItem{
		ID:            "ntf_" + cmp.Or(params.once, uuid.NewString()),
		ThreadID:      target.ID,
		Kind:          protocol.TurnItemKindNotification,
		Phase:         phase,
		ToolName:      "agent_notification",
		Title:         title,
		InputSummary:  string(inputJSON),
		OutputPreview: preview,
		SubThreadID:   fromID,
		Error:         truncateRunes(errText, maxCrewSummaryChars),
		Meta:          json.RawMessage(inputJSON),
		CreatedAt:     now,
		UpdatedAt:     now,
	}

	if params.SkipWake {
		var shown []sqlite.Statement
		for _, id := range params.newsIDs {
			shown = append(shown, store.CrewReportShown(id))
		}
		saved, serr := e.persistNotificationTurnItem(ctx, target, item, shown...)
		if serr != nil {
			return AgentNotificationResult{}, serr
		}
		return AgentNotificationResult{Item: saved}, nil
	}

	wakePrompt := strings.TrimSpace(params.WakePrompt)
	if wakePrompt == "" {
		wakePrompt = formatAgentNotificationWakePrompt(params, title, preview)
	}

	// With the work, not the card: a repeat writes the same card again.
	var receipt []sqlite.Statement
	if params.once != "" {
		receipt = append(receipt, store.ReceiptStatement(params.once, target.ID, protocol.MethodThreadNotify, now))
	}

	providerID, modelID, effort, speed, permMode, target := e.resolveThreadExecutionConfigLocked(ctx, target)
	if e.threadBusy(target) {
		if len(projections) > 0 {
			return AgentNotificationResult{}, nil
		}
		if target.Subagent != nil && delivery != "interrupt" {
			delivery = "queue"
		}
		switch delivery {
		case "queue":
			saved, serr := e.persistNotificationTurnItem(ctx, target, item)
			if serr != nil {
				return AgentNotificationResult{}, serr
			}
			sendRes, qerr := e.enqueueNotificationLocked(ctx, target, wakePrompt, nil, queuedMessageModeNotification, receipt...)
			if qerr != nil {
				return AgentNotificationResult{Item: saved}, qerr
			}
			return AgentNotificationResult{Item: saved, Result: sendRes}, nil

		case "steer":
			item.RunID = target.ActiveRunID
			saved, serr := e.persistNotificationTurnItem(ctx, target, item)
			if serr != nil {
				return AgentNotificationResult{}, serr
			}
			if serr := e.steerNotificationLocked(ctx, target, wakePrompt, nil, true, receipt); serr != nil {
				return AgentNotificationResult{Item: saved}, serr
			}
			return AgentNotificationResult{Item: saved}, nil

		case "interrupt":
			if err := e.interruptAndAwaitSettleLocked(ctx, target); err != nil {
				return AgentNotificationResult{}, err
			}
			// Fall through to start a fresh notification turn.

		default: // "auto"
			if e.canSteer(target.ID, nil) {
				item.RunID = target.ActiveRunID
				saved, serr := e.persistNotificationTurnItem(ctx, target, item)
				if serr != nil {
					return AgentNotificationResult{}, serr
				}
				if serr := e.steerNotificationLocked(ctx, target, wakePrompt, nil, true, receipt); serr != nil {
					return AgentNotificationResult{Item: saved}, serr
				}
				return AgentNotificationResult{Item: saved}, nil
			}
			saved, serr := e.persistNotificationTurnItem(ctx, target, item)
			if serr != nil {
				return AgentNotificationResult{}, serr
			}
			sendRes, qerr := e.enqueueNotificationLocked(ctx, target, wakePrompt, nil, queuedMessageModeNotification, receipt...)
			if qerr != nil {
				return AgentNotificationResult{Item: saved}, qerr
			}
			return AgentNotificationResult{Item: saved, Result: sendRes}, nil
		}
	}

	runID := uuid.NewString()
	item.RunID = runID
	if len(projections) > 0 {
		card, err := store.TurnItemProjection(item)
		if err != nil {
			return AgentNotificationResult{}, err
		}
		// SQLite rolls the card, acknowledgements and budget back together if
		// either run creation or outbox insertion fails.
		result, err := e.startNotificationTurnLocked(ctx, target, runID, wakePrompt, nil, providerID, modelID, effort, speed, permMode, true, append(projections, card)...)
		if err != nil {
			return AgentNotificationResult{}, err
		}
		e.publishNotificationTurnItem(ctx, target, item)
		return AgentNotificationResult{Item: item, Result: result}, nil
	}
	saved, serr := e.persistNotificationTurnItem(ctx, target, item)
	if serr != nil {
		return AgentNotificationResult{}, serr
	}

	sendRes, terr := e.startNotificationTurnLocked(ctx, target, runID, wakePrompt, nil, providerID, modelID, effort, speed, permMode, true, receipt...)
	if terr != nil {
		return AgentNotificationResult{Item: saved}, terr
	}
	return AgentNotificationResult{Item: saved, Result: sendRes}, nil
}

// sendWithoutUserMessage delivers text (and attachments) to the agent like
// SendMessage, but persists no user message: used for notification wakes and
// for re-dispatching steers whose user message already exists. queueMode tags
// the queued item when the thread is busy.
func (e *Engine) sendWithoutUserMessage(ctx context.Context, threadID, wakePrompt string, attachmentIDs []string, delivery, queueMode string) (protocol.MessageSendResult, error) {
	threadID = strings.TrimSpace(threadID)
	wakePrompt = strings.TrimSpace(wakePrompt)
	if threadID == "" || (wakePrompt == "" && len(attachmentIDs) == 0) {
		return protocol.MessageSendResult{}, nil
	}
	delivery = strings.ToLower(strings.TrimSpace(delivery))
	if delivery == "" {
		delivery = "auto"
	}

	unlock := e.threadLocks.Lock(threadID)
	defer unlock()

	res, err := e.sendWithoutUserMessageLocked(ctx, threadID, wakePrompt, attachmentIDs, delivery, queueMode)
	if errors.Is(err, errThreadArchived) {
		return protocol.MessageSendResult{}, nil
	}
	return res, err
}

var errThreadArchived error = protocol.NewRPCError(protocol.ErrCodeConflict, "The thread is archived.", false)

// sendWithoutUserMessageLocked commits projections along with whatever takes the
// text: a turn, a steer or the queue. Without an error, one of them did.
func (e *Engine) sendWithoutUserMessageLocked(ctx context.Context, threadID, wakePrompt string, attachmentIDs []string, delivery, queueMode string, projections ...sqlite.Statement) (protocol.MessageSendResult, error) {
	e.preemptIdleCompaction(threadID)
	e.NotifyThreadChanged(threadID)

	target, err := e.store.GetThread(ctx, threadID)
	if err != nil {
		return protocol.MessageSendResult{}, err
	}
	if target.Archived || target.ArchivedAt != nil {
		return protocol.MessageSendResult{}, errThreadArchived
	}

	providerID, modelID, effort, speed, permMode, target := e.resolveThreadExecutionConfigLocked(ctx, target)
	if e.threadBusy(target) {
		if target.Subagent != nil && delivery != "interrupt" {
			delivery = "queue"
		}
		switch delivery {
		case "queue":
			return e.enqueueNotificationLocked(ctx, target, wakePrompt, attachmentIDs, queueMode, projections...)
		case "steer":
			return protocol.MessageSendResult{}, e.steerNotificationLocked(ctx, target, wakePrompt, attachmentIDs, queueMode == queuedMessageModeNotification, projections)
		case "interrupt":
			if err := e.interruptAndAwaitSettleLocked(ctx, target); err != nil {
				return protocol.MessageSendResult{}, err
			}
		default:
			if e.canSteer(target.ID, attachmentIDs) {
				return protocol.MessageSendResult{}, e.steerNotificationLocked(ctx, target, wakePrompt, attachmentIDs, queueMode == queuedMessageModeNotification, projections)
			}
			return e.enqueueNotificationLocked(ctx, target, wakePrompt, attachmentIDs, queueMode, projections...)
		}
	}

	runID := uuid.NewString()
	return e.startNotificationTurnLocked(ctx, target, runID, wakePrompt, attachmentIDs, providerID, modelID, effort, speed, permMode, queueMode == queuedMessageModeNotification, projections...)
}

func (e *Engine) persistNotificationTurnItem(ctx context.Context, target protocol.Thread, item protocol.TurnItem, with ...sqlite.Statement) (protocol.TurnItem, error) {
	saved, err := e.store.UpsertTurnItem(ctx, item, with...)
	if err != nil {
		return protocol.TurnItem{}, err
	}
	e.publishNotificationTurnItem(ctx, target, saved)
	return saved, nil
}

func (e *Engine) publishNotificationTurnItem(ctx context.Context, target protocol.Thread, saved protocol.TurnItem) {
	// A card the user never sees must not split the reply streaming around it.
	if !protocol.IsQuietNotification(saved, &target) {
		e.markItemInterleaved(target.ID, saved.RunID, saved.CreatedAt)
	}
	now := e.nowFn()
	e.hub.PublishDelta(protocol.DeltaEvent{
		Kind:      protocol.DeltaToolActivity,
		ThreadID:  target.ID,
		RunID:     saved.RunID,
		Timestamp: now,
		ToolActivity: &protocol.ToolActivityDelta{
			ItemID:   saved.ID,
			Kind:     saved.Kind,
			Phase:    saved.Phase,
			Title:    saved.Title,
			ToolName: saved.ToolName,
			Input:    saved.InputSummary,
			Preview:  saved.OutputPreview,
			Error:    saved.Error,
		},
	})
	e.EmitHint(ctx, protocol.TableTurnItems, protocol.HintInsert, saved.ID, protocol.HintScopes{
		ProjectID: target.ProjectID,
		ThreadID:  target.ID,
		RunID:     saved.RunID,
	})
}

func (e *Engine) resolveThreadExecutionConfigLocked(
	ctx context.Context,
	thread protocol.Thread,
) (string, string, protocol.ReasoningEffort, protocol.ModelSpeed, protocol.PermissionMode, protocol.Thread) {
	prefs, _ := e.store.GetPreferences(ctx)
	providerID := firstNonEmpty(thread.ProviderID, prefs.DefaultProviderID, e.defaultProviderID())
	modelID := e.modelForThread(ctx, thread, prefs, providerID)
	effort := thread.Effort
	if effort == "" {
		effort = prefs.DefaultEffort
	}
	speed := thread.Speed
	permMode := cmp.Or(thread.PermissionMode, prefs.DefaultPermissions, protocol.PermissionSupervised)
	readOnly := thread.Subagent != nil && thread.Subagent.Placement == protocol.SubagentPlacementShared && thread.PermissionMode != protocol.PermissionPlan
	if readOnly {
		permMode = protocol.PermissionPlan
	}

	upd := protocol.ThreadUpdateParams{}
	if readOnly {
		upd.PermissionMode, upd.KeepLowerAccess = &permMode, true
	}
	thread, permMode = e.storeForTurnLocked(ctx, thread, upd, providerID, modelID, effort, permMode)
	if readOnly && thread.AtWork() {
		as, thread := e.session(thread.ID), thread
		e.workersWG.Go(func() { e.lowerSessionAccess(context.WithoutCancel(ctx), as, thread) })
	}
	return providerID, modelID, effort, speed, permMode, thread
}

// storeForTurnLocked stores what a turn that is about to start changes in its
// thread: upd, which was asked for, and that the thread is open again. What was
// only read from the thread isn't written, as the user may have changed it since.
// A thread that doesn't say what to run with gets what Nova chose for it, so that
// its conversation doesn't move when the defaults change.
func (e *Engine) storeForTurnLocked(
	ctx context.Context,
	thread protocol.Thread,
	upd protocol.ThreadUpdateParams,
	providerID, modelID string,
	effort protocol.ReasoningEffort,
	permMode protocol.PermissionMode,
) (protocol.Thread, protocol.PermissionMode) {
	upd.ID = thread.ID
	reopen := thread.Disposition == protocol.DispositionSnoozed || thread.Disposition == protocol.DispositionSettled || thread.Settled || thread.SnoozedUntil != nil
	if reopen {
		open := protocol.DispositionOpen
		upd.Disposition, upd.ClearSnooze = &open, true
	}
	chosen := providerID != thread.ProviderID || modelID != thread.ModelID || effort != thread.Effort
	if chosen || reopen || upd.ProviderID != nil || upd.Effort != nil || upd.Speed != nil || upd.PermissionMode != nil {
		if updated, err := e.store.UpdateThreadForTurn(ctx, upd, thread, providerID, modelID, effort); err == nil {
			thread = updated
			permMode = e.cappedAccess(ctx, thread.ID, permMode) // The user may have lowered it just now.
		}
	}
	if reopen || upd.PermissionMode != nil {
		e.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, thread.ID, protocol.HintScopes{
			ProjectID: thread.ProjectID,
			ThreadID:  thread.ID,
		})
	}
	return thread, permMode
}

func (e *Engine) enqueueNotificationLocked(ctx context.Context, thread protocol.Thread, wakePrompt string, attachmentIDs []string, mode string, projections ...sqlite.Statement) (protocol.MessageSendResult, error) {
	now := e.nowFn()
	attachments := e.resolveAttachments(ctx, attachmentIDs)
	attJSON, _ := json.Marshal(attachments)
	qm := protocol.QueuedMessage{
		ID:          uuid.NewString(),
		ThreadID:    thread.ID,
		Text:        wakePrompt,
		Attachments: attachments,
		Mode:        mode,
		CreatedAt:   now,
		StartedBy:   starterOf(ctx, mode == queuedMessageModeNotification),
	}

	hint := protocol.HintEvent{
		Table:     protocol.TableQueuedMessages,
		Op:        protocol.HintInsert,
		EntityID:  qm.ID,
		Scopes:    protocol.HintScopes{ProjectID: thread.ProjectID, ThreadID: thread.ID},
		Timestamp: now,
	}
	hintPayload, _ := json.Marshal(hint)

	_, err := e.commitAndPublish(ctx, store.CommitRequest{
		CommandType: "notification.queue",
		ThreadID:    thread.ID,
		ProjectionStatements: append([]sqlite.Statement{
			{
				SQL: `INSERT INTO queued_messages (id, thread_id, text, attachments_json, mode, position, created_at, started_by)
				        VALUES (?, ?, ?, ?, ?, ` + queueEnd + `, ?, ?)`,
				Args: []any{qm.ID, qm.ThreadID, qm.Text, nullableJSON(attJSON), qm.Mode, qm.ThreadID, now.UnixNano(), string(qm.StartedBy)},
			},
		}, projections...),
		Events: []store.EventInput{
			{
				ThreadID:   thread.ID,
				EventType:  string(protocol.RealtimeHint),
				Payload:    hintPayload,
				OccurredAt: now,
			},
		},
	}, func(events []store.StoredEvent) {
		if len(events) > 0 {
			hint.Seq = events[0].Seq
		}
		e.hub.PublishHint(hint)
	})
	if err != nil {
		return protocol.MessageSendResult{}, err
	}
	return protocol.MessageSendResult{Queued: e.withPosition(ctx, qm)}, nil
}

// steerNotificationLocked steers text without a user message: a Captain
// notification, or a re-dispatched user steer (notification=false, so its
// reply still splits below the steered message).
func (e *Engine) steerNotificationLocked(ctx context.Context, thread protocol.Thread, wakePrompt string, attachmentIDs []string, notification bool, projections []sqlite.Statement, news ...string) error {
	now, steerID := e.nowFn(), uuid.NewString()
	effectPayload, _ := json.Marshal(turnSteerEffectPayload{
		ThreadID:      thread.ID,
		SteerID:       steerID,
		Text:          wakePrompt,
		AttachmentIDs: attachmentIDs,
		Notification:  notification,
		News:          len(news) > 0,
		StopEpoch:     e.threadStopEpoch(thread.ID),
		StartedBy:     starterOf(ctx, notification),
	})
	if len(news) > 0 {
		e.steeredNews.Store(steerID, news)
	}
	_, err := e.commitAndPublish(ctx, store.CommitRequest{
		CommandType: "notification.steer",
		ThreadID:    thread.ID,
		ProjectionStatements: append([]sqlite.Statement{
			{
				SQL:  `UPDATE threads SET last_message_at = ?, updated_at = ? WHERE id = ?`,
				Args: []any{now.UnixNano(), now.UnixNano(), thread.ID},
			},
			joins(starterOf(ctx, notification), thread.ActiveRunID),
		}, projections...),
		Effects: []store.EffectInput{
			{
				ThreadID:    thread.ID,
				Kind:        EffectProviderTurnSteer,
				Payload:     effectPayload,
				ReplaySafe:  false,
				MaxAttempts: 1,
				AvailableAt: now,
			},
		},
	}, nil)
	if err != nil {
		e.steeredNews.Delete(steerID)
	}
	return err
}

func (e *Engine) startNotificationTurnLocked(
	ctx context.Context,
	thread protocol.Thread,
	runID, wakePrompt string,
	attachmentIDs []string,
	providerID, modelID string,
	effort protocol.ReasoningEffort,
	speed protocol.ModelSpeed,
	permMode protocol.PermissionMode,
	notification bool,
	projections ...sqlite.Statement,
) (protocol.MessageSendResult, error) {
	return e.startNotificationTurnAsLocked(ctx, thread, runID, wakePrompt, attachmentIDs, providerID, modelID, effort, speed, permMode, notification, notificationStart{}, projections...)
}

// notificationStart is what few turns without a user message have.
type notificationStart struct {
	cwd       string // Instead of the thread's.
	news      bool
	inPlaceOf string // The run whose content it sends again.
	// As with a message that has a run go on.
	commandID, continues string
	startedBy            protocol.RunStarter
}

func (e *Engine) startNotificationTurnAsLocked(
	ctx context.Context,
	thread protocol.Thread,
	runID, wakePrompt string,
	attachmentIDs []string,
	providerID, modelID string,
	effort protocol.ReasoningEffort,
	speed protocol.ModelSpeed,
	permMode protocol.PermissionMode,
	notification bool,
	as notificationStart,
	projections ...sqlite.Statement,
) (protocol.MessageSendResult, error) {
	if err := e.mayWork(thread.ID); err != nil {
		return protocol.MessageSendResult{}, err
	}
	now := e.nowFn()
	existingRuns, _ := e.store.ListRuns(ctx, thread.ID)
	ordinal := len(existingRuns) + 1

	run := protocol.Run{
		ID:         runID,
		ThreadID:   thread.ID,
		Ordinal:    ordinal,
		ProviderID: providerID,
		ModelID:    modelID,
		Status:     protocol.RunStatusStarting,
		StartedAt:  now,
		StartedBy:  cmp.Or(as.startedBy, starterOf(ctx, notification)),
		Continues:  as.continues,
	}

	if as.cwd == "" {
		permMode = e.accessForUnsent(ctx, existingRuns, permMode, false, true)
	}
	e.turnModes.Store(run.ID, provider.NewSessionAccess(permMode, nil))
	startPayload, _ := json.Marshal(turnStartEffectPayload{
		ThreadID:      thread.ID,
		RunID:         run.ID,
		Text:          wakePrompt,
		AttachmentIDs: attachmentIDs,
		ProviderID:    providerID,
		ModelID:       modelID,
		Effort:        string(effort),
		Speed:         string(speed),
		Permission:    string(permMode),
		Limited:       permMode.AllowsLess(e.cappedAccess(ctx, thread.ID, "")),
		RunOrdinal:    ordinal,
		Notification:  notification,
		CwdOverride:   as.cwd,
		News:          as.news,
		InPlaceOf:     as.inPlaceOf,
		Unsent:        true,
	})

	threadHint := protocol.HintEvent{
		Table:     protocol.TableThreads,
		Op:        protocol.HintUpdate,
		EntityID:  thread.ID,
		Scopes:    protocol.HintScopes{ProjectID: thread.ProjectID, ThreadID: thread.ID, RunID: run.ID},
		Timestamp: now,
	}
	runDelta := protocol.DeltaEvent{
		Kind:      protocol.DeltaRunStart,
		ThreadID:  thread.ID,
		RunID:     run.ID,
		Timestamp: now,
		RunStart: &protocol.RunStartDelta{
			RunID:              run.ID,
			Ordinal:            run.Ordinal,
			ProviderID:         run.ProviderID,
			ModelID:            run.ModelID,
			LivePermissionMode: permMode,
		},
	}

	threadHintRaw, _ := json.Marshal(threadHint)
	runDeltaRaw, _ := json.Marshal(runDelta)

	commandType := "notification.wake"
	if as.commandID != "" {
		commandType = "message.send"
	}
	var admit []sqlite.Statement
	if run.Continues != "" {
		admit = []sqlite.Statement{e.store.AdmitContinuation(run.Continues)}
	}
	if as.inPlaceOf != "" {
		projections = append(projections, store.StartTaken(thread.ID, as.inPlaceOf, run.ID))
	}
	_, err := e.commitAndPublish(ctx, store.CommitRequest{
		CommandID:   as.commandID,
		CommandType: commandType,
		ThreadID:    thread.ID,
		ProjectionStatements: slices.Concat(admit, []sqlite.Statement{
			{
				SQL: `INSERT INTO runs (
					id, thread_id, ordinal, provider_id, provider_session_id, model_id,
					status, error, usage_json, started_at, completed_at, started_by, continues
				) VALUES (?, ?, ?, ?, '', ?, ?, '', NULL, ?, NULL, ?, ?)`,
				Args: []any{
					run.ID, run.ThreadID, run.Ordinal, run.ProviderID, run.ModelID,
					string(run.Status), now.UnixNano(), string(run.StartedBy), run.Continues,
				},
			},
			{
				SQL: `UPDATE threads
				        SET status = ?, active_run_id = ?, needs_attention = 0,
				            settled = 0, disposition = 'open', snoozed_until = NULL,
				            last_message_at = ?, updated_at = ?
				        WHERE id = ?`,
				Args: []any{
					string(protocol.ThreadStatusWorking), run.ID,
					now.UnixNano(), now.UnixNano(), thread.ID,
				},
			},
		}, projections),
		Events: []store.EventInput{
			{ThreadID: thread.ID, RunID: run.ID, EventType: string(protocol.RealtimeHint), Payload: threadHintRaw, OccurredAt: now},
			{ThreadID: thread.ID, RunID: run.ID, EventType: string(protocol.RealtimeDelta), Payload: runDeltaRaw, OccurredAt: now},
		},
		Effects: []store.EffectInput{
			{
				ThreadID:    thread.ID,
				Kind:        EffectProviderTurnStart,
				Payload:     startPayload,
				ReplaySafe:  false,
				MaxAttempts: 1,
				AvailableAt: now,
			},
		},
	}, func(events []store.StoredEvent) {
		if len(events) >= 2 {
			threadHint.Seq = events[0].Seq
			runDelta.Seq = events[1].Seq
		}
		e.hub.PublishHint(threadHint)
		e.hub.PublishDelta(runDelta)
	})
	if err != nil {
		return protocol.MessageSendResult{}, err
	}
	return protocol.MessageSendResult{Run: &run}, nil
}

func formatAgentNotificationWakePrompt(params AgentNotificationParams, title, preview string) string {
	var b strings.Builder
	b.WriteString("[Agent notification]\n")
	if title != "" {
		fmt.Fprintf(&b, "Title: %s\n", title)
	}
	if from := firstNonEmpty(params.FromTitle, params.FromThreadID); from != "" {
		if params.FromThreadID != "" && from != params.FromThreadID {
			fmt.Fprintf(&b, "From: %s (%s)\n", from, params.FromThreadID)
		} else {
			fmt.Fprintf(&b, "From: %s\n", from)
		}
	}
	if params.State != "" {
		fmt.Fprintf(&b, "State: %s\n", params.State)
	}
	if params.Status != "" {
		fmt.Fprintf(&b, "Status: %s\n", params.Status)
	}
	if params.Branch != "" {
		fmt.Fprintf(&b, "Branch: %s\n", params.Branch)
	}
	if params.WorktreePath != "" {
		fmt.Fprintf(&b, "Worktree: %s\n", params.WorktreePath)
	}
	if params.Error != "" {
		fmt.Fprintf(&b, "Error: %s\n", truncateRunes(params.Error, maxCrewSummaryChars))
	}
	if preview != "" && preview != title {
		fmt.Fprintf(&b, "Summary:\n%s\n", preview)
	}
	return strings.TrimSpace(b.String())
}

// --- Automatic Crew-Completion Reactor ---

// CaptainReactorConfig configures CaptainReactor coalescing and deduplication bounds.
type CaptainReactorConfig struct {
	CoalesceWindow time.Duration
}

// CaptainReactor watches thread run completions via Engine.AddOnThreadRunEnd,
// coalesces crew completions per Captain, persists structured notification
// TurnItems, and wakes or queues the parent Captain cleanly.
type CaptainReactor struct {
	engine *Engine
	store  *store.Store

	mu             sync.Mutex
	cond           *sync.Cond
	coalesceWindow time.Duration
	attached       bool
	active         bool
	stopped        bool
	inflight       int

	pending map[string]*time.Timer // Signals about to go out, see schedule.
}

// NewCaptainReactor constructs a CaptainReactor attached to engine and store
// with default coalescing (350ms) and bounded run deduplication.
func NewCaptainReactor(engine *Engine, st *store.Store) *CaptainReactor {
	return NewCaptainReactorWithConfig(engine, st, CaptainReactorConfig{})
}

// NewCaptainReactorWithConfig constructs a CaptainReactor with explicit config.
func NewCaptainReactorWithConfig(engine *Engine, st *store.Store, cfg CaptainReactorConfig) *CaptainReactor {
	if st == nil && engine != nil {
		st = engine.store
	}
	window := cfg.CoalesceWindow
	if window <= 0 {
		window = DefaultCaptainReactorCoalesceWindow
	}
	r := &CaptainReactor{
		engine:         engine,
		store:          st,
		coalesceWindow: window,
		active:         true,
		pending:        make(map[string]*time.Timer),
	}
	r.cond = sync.NewCond(&r.mu)
	if engine != nil {
		r.attached = true
		engine.AddOnThreadRunEnd(r.handleThreadRunEnd)
	}
	return r
}

// EnableCaptainReactor attaches (or returns the already attached) CaptainReactor
// owned by the Engine so server.New can enable automatic crew-completion waking
// in one call. Engine.Shutdown stops the reactor cleanly.
func (e *Engine) EnableCaptainReactor() *CaptainReactor {
	e.captainReactorMu.Lock()
	defer e.captainReactorMu.Unlock()
	if e.captainReactor == nil {
		e.captainReactor = NewCaptainReactor(e, e.store)
	} else {
		e.captainReactor.Start()
	}
	return e.captainReactor
}

// CaptainReactor returns the Engine's attached CaptainReactor, or nil if not enabled.
func (e *Engine) CaptainReactor() *CaptainReactor {
	e.captainReactorMu.Lock()
	defer e.captainReactorMu.Unlock()
	return e.captainReactor
}

// Start activates the reactor (idempotent; attaches to Engine if not yet attached).
func (r *CaptainReactor) Start() {
	if r == nil {
		return
	}
	r.mu.Lock()
	needAttach := !r.attached && r.engine != nil
	if needAttach {
		r.attached = true
	}
	r.active = true
	r.stopped = false
	r.mu.Unlock()

	if needAttach {
		r.engine.AddOnThreadRunEnd(r.handleThreadRunEnd)
	}
}

// Stop disables the reactor, cancels pending coalesce timers, and waits for any
// in-flight notification flush to complete cleanly.
func (r *CaptainReactor) Stop() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.active = false
	r.stopped = true
	for capID, timer := range r.pending {
		timer.Stop()
		delete(r.pending, capID)
	}
	for r.inflight > 0 {
		r.cond.Wait()
	}
	r.mu.Unlock()
}

// SetCoalesceWindow updates the coalescing delay applied to subsequent crew completions.
func (r *CaptainReactor) SetCoalesceWindow(d time.Duration) {
	if r == nil || d <= 0 {
		return
	}
	r.mu.Lock()
	r.coalesceWindow = d
	r.mu.Unlock()
}

func (r *CaptainReactor) handleThreadRunEnd(threadID, runID string, status protocol.RunStatus, errMsg string) {
	if r != nil && r.engine != nil && status != protocol.RunStatusCompleted {
		ended := threadID
		r.engine.workersWG.Go(func() { r.engine.passUpNewsOfEnded(ended) })
	}
	if r == nil || r.engine == nil || r.store == nil || r.engine.closed.Load() {
		return
	}
	runs := []string{runID}
	told := func() {
		if err := r.store.RunEndsTold(context.Background(), runs...); err != nil {
			log.Printf("crew thread %s: note the end of run %s: %v", threadID, runID, err)
		}
	}
	// Only react to completed or failed runs — NEVER wake on aborted/interrupted.
	if status != protocol.RunStatusCompleted && status != protocol.RunStatusFailed {
		told()
		return
	}
	threadID = strings.TrimSpace(threadID)
	runID = strings.TrimSpace(runID)
	if threadID == "" {
		return
	}
	if slices.Contains(r.engine.carriedBy(threadID), runID) {
		return // The run that takes over reports for both.
	}
	runs = append(runs, r.engine.carriedBy(threadID)...)

	r.mu.Lock()
	if !r.active || r.stopped {
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()

	ctx := context.Background()
	crew, err := r.store.GetThread(ctx, threadID)
	if err != nil {
		return
	}

	if crew.Subagent != nil {
		return
	} // Managed completions are read from SQLite.
	captain, err := r.store.CrewCaptain(ctx, crew.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		log.Printf("crew thread %s: look up its Captain: %v", crew.ID, err)
		return // The next start tells it.
	}
	elsewhere := err == nil
	var (
		parent protocol.Thread
	)
	starter, err := r.store.GetThread(ctx, crew.ParentThreadID)
	switch {
	case crew.Kind != protocol.ThreadKindSubagent: // The user's fork of a crew thread has a parent too.
		captain.ParentThreadID = ""
	case err == nil && crew.CaptainID != "" && starter.CaptainID == crew.CaptainID:
		parent, elsewhere = starter, false
	}
	if !elsewhere && parent.ID == "" {
		if parent, err = r.resolveCaptainThread(ctx, crew); errors.Is(err, store.ErrNotFound) {
			told() // Nobody is there to tell.
			return
		} else if err != nil {
			log.Printf("crew thread %s: look up its Captain: %v", crew.ID, err)
			return
		}
	}

	// Its own final report has the news already, but not that of the runs it took over.
	target := firstNonEmpty(parent.ID, captain.ParentThreadID, captain.CaptainID)
	if v, ok := r.engine.finalReports.Load(threadID); ok && status == protocol.RunStatusCompleted && v == runID+" "+target && len(runs) == 1 {
		told()
		return
	}
	// The ID is the same whenever this end is told again. A run a steer's
	// follow-up turn reopened ends again with a later completion time, and
	// that answer must still reach the parent.
	id := "run:" + firstNonEmpty(runID, uuid.NewString())
	if run, rerr := r.store.GetRun(ctx, runID); rerr == nil && run.CompletedAt != nil {
		id += "@" + strconv.FormatInt(run.CompletedAt.UnixNano(), 10)
	}
	summary := r.engine.buildCrewCompletionSummary(ctx, crew, runID, status, errMsg)
	if elsewhere {
		_, err = r.engine.ReportToCaptainElsewhere(ctx, id, crew.ID, target, CrewReportPayload{Run: &summary}, runs...)
	} else if err = r.engine.keepNews(ctx, id, crew.ID, target, CrewReportPayload{Run: &summary, CaptainID: crew.CaptainID}, runs...); err == nil {
		r.schedule(target)
	}
	if err != nil {
		log.Printf("crew thread %s: report to its Captain: %v", crew.ID, err)
	}
}

func (r *CaptainReactor) resolveCaptainThread(ctx context.Context, crew protocol.Thread) (protocol.Thread, error) {
	candidate := strings.TrimSpace(crew.CaptainID)
	viaCaptainID := candidate != ""
	if !viaCaptainID {
		candidate = strings.TrimSpace(crew.ParentThreadID)
	}
	if candidate == "" || candidate == crew.ID {
		return protocol.Thread{}, store.ErrNotFound
	}

	parent, err := r.store.GetThread(ctx, candidate)
	if err != nil {
		return protocol.Thread{}, err
	}
	if parent.ID == "" || parent.ID == crew.ID {
		return protocol.Thread{}, store.ErrNotFound
	}
	if parent.Archived || parent.ArchivedAt != nil {
		return protocol.Thread{}, store.ErrNotFound
	}
	isCaptainWake := viaCaptainID || parent.Kind == protocol.ThreadKindCaptain
	if !isCaptainWake && crew.Kind != protocol.ThreadKindSubagent {
		return protocol.Thread{}, store.ErrNotFound
	}
	return parent, nil
}

func (r *Engine) buildCrewCompletionSummary(
	ctx context.Context,
	crew protocol.Thread,
	runID string,
	status protocol.RunStatus,
	errMsg string,
) CrewCompletionSummary {
	title := truncateRunes(firstNonEmpty(strings.TrimSpace(crew.Title), strings.TrimSpace(crew.Code), crew.ID), maxCrewSummaryChars)
	left := r.stillRunning(crew.ID)
	summaryText := r.latestAssistantSnippet(ctx, crew.ID, append(r.carriedBy(crew.ID), runID), maxCrewSummaryChars-utf8.RuneCountInString(left))
	if left != "" {
		summaryText = strings.TrimSpace(summaryText + "\n" + left)
	}
	errSnippet := truncateRunes(strings.TrimSpace(errMsg), maxCrewSummaryChars)
	if status == protocol.RunStatusFailed && errSnippet == "" && runID != "" {
		if run, err := r.store.GetRun(ctx, runID); err == nil && strings.TrimSpace(run.Error) != "" {
			errSnippet = truncateRunes(strings.TrimSpace(run.Error), maxCrewSummaryChars)
		}
	}
	return CrewCompletionSummary{
		CrewThreadID: crew.ID,
		RunID:        runID,
		Title:        title,
		Code:         strings.TrimSpace(crew.Code),
		Status:       string(status),
		Branch:       strings.TrimSpace(crew.Branch),
		WorktreePath: strings.TrimSpace(crew.WorktreePath),
		Summary:      summaryText,
		Error:        errSnippet,
	}
}

func (r *Engine) latestAssistantSnippet(ctx context.Context, threadID string, runIDs []string, maxChars int) string {
	res, err := r.store.ListMessages(ctx, protocol.MessageListParams{
		ThreadID: threadID,
		Limit:    25,
	})
	if err != nil || len(res.Messages) == 0 {
		return ""
	}
	// A run that waited for background work has a message for each turn, and
	// may have been followed by another one. The last message matters most;
	// those before it get what it leaves, but at least a third.
	var ofRun []string
	var fallback string
	for i := len(res.Messages) - 1; i >= 0; i-- {
		m := res.Messages[i]
		if m.Role != protocol.RoleAssistant {
			continue
		}
		txt := strings.TrimSpace(m.Text)
		if txt == "" {
			continue
		}
		if m.RunID != "" && slices.Contains(runIDs, m.RunID) {
			ofRun = append(ofRun, txt)
		}
		if fallback == "" {
			fallback = txt
		}
	}
	out, room := "", maxChars
	for i, txt := range ofRun {
		if i > 0 && room < minEarlierChars {
			break
		}
		keep := 0
		if i+1 < len(ofRun) {
			keep = min(room/3, utf8.RuneCountInString(ofRun[i+1])+1)
		}
		txt = truncateRunes(txt, room-keep)
		out = strings.TrimSpace(txt + "\n" + out)
		room = maxChars - utf8.RuneCountInString(out) - 1
	}
	if out != "" {
		return out
	}
	return truncateRunes(fallback, maxChars)
}

// schedule signals news to a thread, or to "subagent:" and its parent the end of a subagent, once per window.
func (r *CaptainReactor) schedule(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.active || r.stopped || r.pending[key] != nil || r.engine.closed.Load() {
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(r.coalesceWindow, func() { r.flushCaptain(key, &timer) })
	r.pending[key] = timer
}

func (r *CaptainReactor) flushCaptain(key string, timer **time.Timer) {
	r.mu.Lock()
	if !r.active || r.stopped || r.pending[key] != *timer {
		r.mu.Unlock()
		return
	}
	delete(r.pending, key)
	r.inflight++
	r.mu.Unlock()

	defer func() {
		r.mu.Lock()
		r.inflight--
		if r.inflight == 0 { // Stop may wait for it even if Start came since.
			r.cond.Broadcast()
		}
		r.mu.Unlock()
	}()

	if r.engine.closed.Load() {
		return
	}
	ctx := context.Background()
	if parent, managed := strings.CutPrefix(key, "subagent:"); managed {
		r.engine.deliverSubagentReports(ctx, parent)
	} else if err := r.engine.TellCrewNews(ctx, key); err != nil {
		log.Printf("crew news to %s: %v", key, err)
	}
}

func buildCrewBatchNotificationParams(target protocol.Thread, isCaptain bool, items []CrewCompletionSummary) AgentNotificationParams {
	nounUpper, nounLower := "Subagent", "subagent"
	wakePrompt := formatSubagentWakePrompt(items)
	if isCaptain {
		nounUpper, nounLower = "Crew", "crew"
		wakePrompt = formatCrewWakePrompt(items, startedCrew(target))
	}

	if len(items) == 1 {
		it := items[0]
		state := "final"
		if it.Status == string(protocol.RunStatusFailed) {
			state = "failed"
		}
		title := fmt.Sprintf("%s %s: %s", nounUpper, it.Status, it.Title)
		preview := it.Summary
		if it.Status == string(protocol.RunStatusFailed) && it.Error != "" {
			if preview != "" && !strings.Contains(preview, it.Error) {
				preview = fmt.Sprintf("Error: %s\n%s", it.Error, preview)
			} else {
				preview = it.Error
			}
		}
		if preview == "" {
			preview = fmt.Sprintf("%s thread %s (%s) finished with status %s.", nounUpper, it.Title, it.CrewThreadID, it.Status)
		}
		return AgentNotificationParams{
			TargetThreadID: target.ID,
			FromThreadID:   it.CrewThreadID,
			FromTitle:      it.Title,
			State:          state,
			Status:         it.Status,
			Title:          title,
			Preview:        truncateRunes(preview, maxCrewSummaryChars),
			Summary:        truncateRunes(preview, maxCrewSummaryChars),
			WakePrompt:     wakePrompt,
			Delivery:       "queue",
			Branch:         it.Branch,
			WorktreePath:   it.WorktreePath,
			Error:          it.Error,
			SourceRunID:    it.RunID,
			Reports:        items,
		}
	}

	completedCount := 0
	failedCount := 0
	var previewLines []string
	var firstErr string
	for _, it := range items {
		if it.Status == string(protocol.RunStatusFailed) {
			failedCount++
			if firstErr == "" && it.Error != "" {
				firstErr = it.Error
			}
		} else {
			completedCount++
		}
		detail := firstNonEmpty(it.Error, it.Summary, it.Status)
		previewLines = append(previewLines, fmt.Sprintf("- %s (%s) [%s]: %s", it.Title, it.CrewThreadID, it.Status, truncateRunes(oneLine(detail), 160)))
	}

	title := fmt.Sprintf("%d %s runs completed", len(items), nounLower)
	status := string(protocol.RunStatusCompleted)
	state := "final"
	if failedCount > 0 {
		status = string(protocol.RunStatusFailed)
		state = "failed"
		if completedCount > 0 {
			title = fmt.Sprintf("%d %s runs finished (%d completed, %d failed)", len(items), nounLower, completedCount, failedCount)
		} else {
			title = fmt.Sprintf("%d %s runs failed", failedCount, nounLower)
		}
	}

	preview := truncateRunes(strings.Join(previewLines, "\n"), maxToolPreviewBytes)
	return AgentNotificationParams{
		TargetThreadID: target.ID,
		FromThreadID:   items[0].CrewThreadID,
		FromTitle:      fmt.Sprintf("%d %s threads", len(items), nounLower),
		State:          state,
		Status:         status,
		Title:          title,
		Preview:        preview,
		Summary:        preview,
		WakePrompt:     wakePrompt,
		Delivery:       "queue",
		Error:          firstErr,
		Reports:        items,
	}
}

func formatCrewWakePrompt(items []CrewCompletionSummary, starter bool) string {
	var b strings.Builder
	b.WriteString(crewNotice)
	if len(items) == 1 {
		b.WriteString("A crew thread finished its run:\n")
	} else {
		fmt.Fprintf(&b, "%d crew threads finished their runs:\n", len(items))
	}
	writeCompletionItemDetails(&b, "Crew", items)
	if starter {
		return b.String() + startersNote
	}
	b.WriteString("\nVerify claims against PR checks, overview/comments, or crew_read before reporting; update affected issues and NOTES.md, then decide next steps.")
	return b.String()
}

func formatSubagentWakePrompt(items []CrewCompletionSummary) string {
	var b strings.Builder
	b.WriteString("[Subagent completion notification]\n")
	if len(items) == 1 {
		b.WriteString("A subagent thread finished its run:\n")
	} else {
		fmt.Fprintf(&b, "%d subagent threads finished their runs:\n", len(items))
	}
	writeCompletionItemDetails(&b, "Subagent", items)
	b.WriteString("\nReview the report (use `subagent_read` for full history or `subagent_diff` to inspect `fresh` worktree changes), send follow-up revisions with `subagent_message` if needed, or integrate and report the result.")
	return b.String()
}

func writeCompletionItemDetails(b *strings.Builder, label string, items []CrewCompletionSummary) {
	for _, it := range items {
		fmt.Fprintf(b, "\n- %s: %s", label, it.Title)
		if it.Code != "" && it.Code != it.Title {
			fmt.Fprintf(b, " [%s]", it.Code)
		}
		fmt.Fprintf(b, " (%s)\n", it.CrewThreadID)
		fmt.Fprintf(b, "  Status: %s\n", it.Status)
		if it.RunID != "" {
			fmt.Fprintf(b, "  Run: %s\n", it.RunID)
		}
		if it.Branch != "" {
			fmt.Fprintf(b, "  Branch: %s\n", it.Branch)
		}
		if it.WorktreePath != "" {
			fmt.Fprintf(b, "  Worktree: %s\n", it.WorktreePath)
		}
		if it.Error != "" {
			fmt.Fprintf(b, "  Error: %s\n", it.Error)
		}
		if it.Summary != "" {
			fmt.Fprintf(b, "  Summary: %s\n", it.Summary)
		}
	}
}

func truncateRunes(s string, maxChars int) string {
	if maxChars <= 0 {
		return s
	}
	if utf8.RuneCountInString(s) <= maxChars {
		return s
	}
	runes := []rune(s)
	if maxChars == 1 {
		return "…"
	}
	return strings.TrimRight(string(runes[:maxChars-1]), " \t\n\r") + "…"
}

func oneLine(s string) string {
	return wsRe.ReplaceAllString(strings.TrimSpace(s), " ")
}
