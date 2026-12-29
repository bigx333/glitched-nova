package orchestrator

import (
	"context"
	"encoding/json"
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

	defaultCaptainReactorMaxNotifiedRuns = 4096
	maxCrewSummaryChars                  = 600
	minEarlierChars                      = 40
	queuedMessageModeNotification        = protocol.QueuedMessageModeNotification
	queuedMessageModeSteerRedispatch     = protocol.QueuedMessageModeSteerRedispatch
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

	unlock := e.threadLocks.Lock(targetID)
	defer unlock()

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
		params = buildCrewBatchNotificationParams(target.ID, false, items)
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
		ID:            "ntf_" + uuid.NewString(),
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
		saved, serr := e.persistNotificationTurnItem(ctx, target, item)
		if serr != nil {
			return AgentNotificationResult{}, serr
		}
		return AgentNotificationResult{Item: saved}, nil
	}

	wakePrompt := strings.TrimSpace(params.WakePrompt)
	if wakePrompt == "" {
		wakePrompt = formatAgentNotificationWakePrompt(params, title, preview)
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
			sendRes, qerr := e.enqueueNotificationLocked(ctx, target, wakePrompt, nil, queuedMessageModeNotification)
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
			if serr := e.steerNotificationLocked(ctx, target, wakePrompt, nil, true); serr != nil {
				return AgentNotificationResult{Item: saved}, serr
			}
			return AgentNotificationResult{Item: saved}, nil

		case "interrupt":
			if target.Subagent != nil {
				e.interruptAndAwaitSettleLocked(ctx, target.ID)
				e.bumpThreadStopEpoch(target.ID)
				if target.ActiveRunID != "" {
					now := e.nowFn()
					if err := e.store.UpdateRunStatus(ctx, target.ActiveRunID, protocol.RunStatusInterrupted, "", "", nil, &now); err != nil {
						return AgentNotificationResult{}, err
					}
				}
			} else {
				e.stopActiveSessionLocked(ctx, target.ID, false)
			}
			// Fall through to start a fresh notification turn.

		default: // "auto"
			if e.canSteer(target.ID, nil) {
				item.RunID = target.ActiveRunID
				saved, serr := e.persistNotificationTurnItem(ctx, target, item)
				if serr != nil {
					return AgentNotificationResult{}, serr
				}
				if serr := e.steerNotificationLocked(ctx, target, wakePrompt, nil, true); serr != nil {
					return AgentNotificationResult{Item: saved}, serr
				}
				return AgentNotificationResult{Item: saved}, nil
			}
			saved, serr := e.persistNotificationTurnItem(ctx, target, item)
			if serr != nil {
				return AgentNotificationResult{}, serr
			}
			sendRes, qerr := e.enqueueNotificationLocked(ctx, target, wakePrompt, nil, queuedMessageModeNotification)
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

	sendRes, terr := e.startNotificationTurnLocked(ctx, target, runID, wakePrompt, nil, providerID, modelID, effort, speed, permMode, true)
	if terr != nil {
		return AgentNotificationResult{Item: saved}, terr
	}
	return AgentNotificationResult{Item: saved, Result: sendRes}, nil
}

// sendNotificationWake dispatches a previously queued or fallback notification
// wake without creating a duplicate notification TurnItem or a user bubble.
func (e *Engine) sendNotificationWake(ctx context.Context, threadID, wakePrompt, delivery string) (protocol.MessageSendResult, error) {
	return e.sendWithoutUserMessage(ctx, threadID, wakePrompt, nil, delivery, queuedMessageModeNotification)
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

	return e.sendWithoutUserMessageLocked(ctx, threadID, wakePrompt, attachmentIDs, delivery, queueMode)
}

func (e *Engine) sendWithoutUserMessageLocked(ctx context.Context, threadID, wakePrompt string, attachmentIDs []string, delivery, queueMode string) (protocol.MessageSendResult, error) {
	e.preemptIdleCompaction(threadID)
	e.NotifyThreadChanged(threadID)

	target, err := e.store.GetThread(ctx, threadID)
	if err != nil {
		return protocol.MessageSendResult{}, err
	}
	if target.Archived || target.ArchivedAt != nil {
		return protocol.MessageSendResult{}, nil
	}

	providerID, modelID, effort, speed, permMode, target := e.resolveThreadExecutionConfigLocked(ctx, target)
	if e.threadBusy(target) {
		if target.Subagent != nil && delivery != "interrupt" {
			delivery = "queue"
		}
		switch delivery {
		case "queue":
			return e.enqueueNotificationLocked(ctx, target, wakePrompt, attachmentIDs, queueMode)
		case "steer":
			return protocol.MessageSendResult{}, e.steerNotificationLocked(ctx, target, wakePrompt, attachmentIDs, queueMode == queuedMessageModeNotification)
		case "interrupt":
			e.interruptAndAwaitSettleLocked(ctx, target.ID)
			if target.Subagent != nil {
				e.bumpThreadStopEpoch(target.ID)
				if target.ActiveRunID != "" {
					now := e.nowFn()
					if err := e.store.UpdateRunStatus(ctx, target.ActiveRunID, protocol.RunStatusInterrupted, "", "", nil, &now); err != nil {
						return protocol.MessageSendResult{}, err
					}
				}
			}
		default:
			if e.canSteer(target.ID, attachmentIDs) {
				return protocol.MessageSendResult{}, e.steerNotificationLocked(ctx, target, wakePrompt, attachmentIDs, queueMode == queuedMessageModeNotification)
			}
			return e.enqueueNotificationLocked(ctx, target, wakePrompt, attachmentIDs, queueMode)
		}
	}

	runID := uuid.NewString()
	return e.startNotificationTurnLocked(ctx, target, runID, wakePrompt, attachmentIDs, providerID, modelID, effort, speed, permMode, queueMode == queuedMessageModeNotification)
}

func (e *Engine) persistNotificationTurnItem(ctx context.Context, target protocol.Thread, item protocol.TurnItem) (protocol.TurnItem, error) {
	saved, err := e.store.UpsertTurnItem(ctx, item)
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
	permMode := thread.PermissionMode
	if thread.Subagent != nil && thread.Subagent.Placement == protocol.SubagentPlacementShared {
		permMode = protocol.PermissionPlan
	}
	if permMode == "" {
		permMode = prefs.DefaultPermissions
	}
	if permMode == "" {
		permMode = protocol.PermissionSupervised
	}

	reopenDisposition := thread.Disposition == protocol.DispositionSnoozed ||
		thread.Disposition == protocol.DispositionSettled ||
		thread.Settled ||
		thread.SnoozedUntil != nil

	if providerID != thread.ProviderID || modelID != thread.ModelID || effort != thread.Effort || speed != thread.Speed || permMode != thread.PermissionMode || reopenDisposition {
		upd := protocol.ThreadUpdateParams{
			ID:             thread.ID,
			ProviderID:     &providerID,
			ModelID:        &modelID,
			Effort:         &effort,
			Speed:          &speed,
			PermissionMode: &permMode,
		}
		if reopenDisposition {
			open := protocol.DispositionOpen
			upd.Disposition = &open
			upd.ClearSnooze = true
		}
		if updated, uerr := e.store.UpdateThread(ctx, upd); uerr == nil {
			thread = updated
		}
		if reopenDisposition {
			e.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, thread.ID, protocol.HintScopes{
				ProjectID: thread.ProjectID,
				ThreadID:  thread.ID,
			})
		}
	}
	return providerID, modelID, effort, speed, permMode, thread
}

func (e *Engine) enqueueNotificationLocked(ctx context.Context, thread protocol.Thread, wakePrompt string, attachmentIDs []string, mode string) (protocol.MessageSendResult, error) {
	now := e.nowFn()
	existingQueue, _ := e.store.ListQueuedMessages(ctx, thread.ID)
	attachments := e.resolveAttachments(ctx, attachmentIDs)
	attJSON, _ := json.Marshal(attachments)
	qm := protocol.QueuedMessage{
		ID:          uuid.NewString(),
		ThreadID:    thread.ID,
		Text:        wakePrompt,
		Attachments: attachments,
		Mode:        mode,
		Position:    len(existingQueue),
		CreatedAt:   now,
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
		ProjectionStatements: []sqlite.Statement{
			{
				SQL: `INSERT INTO queued_messages (id, thread_id, text, attachments_json, mode, position, created_at)
				        VALUES (?, ?, ?, ?, ?, ?, ?)`,
				Args: []any{qm.ID, qm.ThreadID, qm.Text, nullableJSON(attJSON), qm.Mode, qm.Position, now.UnixNano()},
			},
		},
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
	return protocol.MessageSendResult{Queued: &qm}, nil
}

// steerNotificationLocked steers text without a user message: a Captain
// notification, or a re-dispatched user steer (notification=false, so its
// reply still splits below the steered message).
func (e *Engine) steerNotificationLocked(ctx context.Context, thread protocol.Thread, wakePrompt string, attachmentIDs []string, notification bool) error {
	now := e.nowFn()
	effectPayload, _ := json.Marshal(turnSteerEffectPayload{
		ThreadID:      thread.ID,
		SteerID:       uuid.NewString(),
		Text:          wakePrompt,
		AttachmentIDs: attachmentIDs,
		Notification:  notification,
		StopEpoch:     e.threadStopEpoch(thread.ID),
	})
	_, err := e.commitAndPublish(ctx, store.CommitRequest{
		CommandType: "notification.steer",
		ThreadID:    thread.ID,
		ProjectionStatements: []sqlite.Statement{
			{
				SQL:  `UPDATE threads SET last_message_at = ?, updated_at = ? WHERE id = ?`,
				Args: []any{now.UnixNano(), now.UnixNano(), thread.ID},
			},
		},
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
	return e.startNotificationTurnWithCwdLocked(ctx, thread, runID, wakePrompt, attachmentIDs, providerID, modelID, effort, speed, permMode, notification, "", projections...)
}

func (e *Engine) startNotificationTurnWithCwdLocked(
	ctx context.Context,
	thread protocol.Thread,
	runID, wakePrompt string,
	attachmentIDs []string,
	providerID, modelID string,
	effort protocol.ReasoningEffort,
	speed protocol.ModelSpeed,
	permMode protocol.PermissionMode,
	notification bool,
	cwdOverride string,
	projections ...sqlite.Statement,
) (protocol.MessageSendResult, error) {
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
	}

	e.turnModes.Store(run.ID, permMode)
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
		RunOrdinal:    ordinal,
		Notification:  notification,
		CwdOverride:   cwdOverride,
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
			RunID:      run.ID,
			Ordinal:    run.Ordinal,
			ProviderID: run.ProviderID,
			ModelID:    run.ModelID,
		},
	}

	threadHintRaw, _ := json.Marshal(threadHint)
	runDeltaRaw, _ := json.Marshal(runDelta)

	_, err := e.commitAndPublish(ctx, store.CommitRequest{
		CommandType: "notification.wake",
		ThreadID:    thread.ID,
		ProjectionStatements: append([]sqlite.Statement{
			{
				SQL: `INSERT INTO runs (
					id, thread_id, ordinal, provider_id, provider_session_id, model_id,
					status, error, usage_json, started_at, completed_at
				) VALUES (?, ?, ?, ?, '', ?, ?, '', NULL, ?, NULL)`,
				Args: []any{
					run.ID, run.ThreadID, run.Ordinal, run.ProviderID, run.ModelID,
					string(run.Status), now.UnixNano(),
				},
			},
			{
				SQL: `UPDATE threads
				        SET status = ?, active_run_id = ?, needs_attention = 0,
				            provider_id = ?, model_id = ?, effort = ?, speed = ?, permission_mode = ?,
				            settled = 0, disposition = 'open', snoozed_until = NULL,
				            last_message_at = ?, updated_at = ?
				        WHERE id = ?`,
				Args: []any{
					string(protocol.ThreadStatusWorking), run.ID,
					providerID, modelID, string(effort), string(speed), string(permMode),
					now.UnixNano(), now.UnixNano(), thread.ID,
				},
			},
		}, projections...),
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
	CoalesceWindow  time.Duration
	MaxNotifiedRuns int
}

type captainPendingBatch struct {
	durable       bool
	captainID     string
	isCaptainWake bool
	items         []CrewCompletionSummary
	timer         *time.Timer
}

// CaptainReactor watches thread run completions via Engine.AddOnThreadRunEnd,
// coalesces crew completions per Captain, persists structured notification
// TurnItems, and wakes or queues the parent Captain cleanly.
type CaptainReactor struct {
	engine *Engine
	store  *store.Store

	mu              sync.Mutex
	cond            *sync.Cond
	coalesceWindow  time.Duration
	maxNotifiedRuns int
	attached        bool
	active          bool
	stopped         bool
	inflight        int

	notifiedRuns  map[string]struct{}
	notifiedOrder []string
	pending       map[string]*captainPendingBatch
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
	maxRuns := cfg.MaxNotifiedRuns
	if maxRuns <= 0 {
		maxRuns = defaultCaptainReactorMaxNotifiedRuns
	}
	r := &CaptainReactor{
		engine:          engine,
		store:           st,
		coalesceWindow:  window,
		maxNotifiedRuns: maxRuns,
		active:          true,
		notifiedRuns:    make(map[string]struct{}),
		pending:         make(map[string]*captainPendingBatch),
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
	for capID, batch := range r.pending {
		if batch.timer != nil {
			batch.timer.Stop()
		}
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
	// Only react to completed or failed runs — NEVER wake on aborted/interrupted.
	if status != protocol.RunStatusCompleted && status != protocol.RunStatusFailed {
		return
	}
	if r == nil || r.engine == nil || r.store == nil || r.engine.closed.Load() {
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
	elsewhere := err == nil
	var (
		parent        protocol.Thread
		isCaptainWake bool
	)
	starterID := crewStarter(crew, captain)
	if !elsewhere {
		var ok bool
		if parent, isCaptainWake, ok = r.resolveCaptainThread(ctx, crew); !ok && starterID == "" {
			return
		}
	}

	// Atomically deduplicate by run end before scheduling a wake. A run a
	// steer's follow-up turn reopened ends again with a later completion
	// time, and that answer must still reach the parent.
	dedupKey := runID
	if runID != "" {
		if run, rerr := r.store.GetRun(ctx, runID); rerr == nil && run.CompletedAt != nil {
			dedupKey = runID + "@" + strconv.FormatInt(run.CompletedAt.UnixNano(), 10)
		}
	}
	r.mu.Lock()
	if !r.active || r.stopped {
		r.mu.Unlock()
		return
	}
	if dedupKey != "" {
		if _, exists := r.notifiedRuns[dedupKey]; exists {
			r.mu.Unlock()
			return
		}
		r.recordNotifiedRunLocked(dedupKey)
	}
	r.mu.Unlock()

	summary := r.engine.buildCrewCompletionSummary(ctx, crew, runID, status, errMsg)
	report := func(targetID, id string) {
		if dedupKey == "" {
			id = ""
		}
		if _, err := r.engine.ReportToCaptainElsewhere(ctx, id, crew.ID, targetID, CrewReportPayload{Run: &summary}); err != nil {
			log.Printf("crew thread %s: report to %s: %v", crew.ID, targetID, err)
		}
	}
	if starterID != "" {
		if _, err := r.store.GetThread(ctx, starterID); err == nil {
			r.enqueueForCaptain(starterID, true, summary)
		} else if elsewhere {
			report(starterID, "run:"+dedupKey+":starter")
		}
	}
	if elsewhere {
		report(captain.CaptainID, "run:"+dedupKey)
	} else if parent.ID != "" {
		r.enqueueForCaptain(parent.ID, isCaptainWake, summary)
	}
}

// crewStarter returns the crew thread that started this one, such as a reviewer,
// or "". It waits for the result, so it is told as well as the Captain. A fork
// or side thread of a crew thread has a parent too, but is the user's.
func crewStarter(crew protocol.Thread, captain store.CrewCaptain) string {
	id := firstNonEmpty(captain.ParentThreadID, crew.ParentThreadID)
	if crew.Kind != protocol.ThreadKindSubagent || crew.CaptainID == "" || id == crew.CaptainID || id == crew.ID {
		return ""
	}
	return id
}

func (r *CaptainReactor) resolveCaptainThread(ctx context.Context, crew protocol.Thread) (protocol.Thread, bool, bool) {
	candidate := strings.TrimSpace(crew.CaptainID)
	viaCaptainID := candidate != ""
	if !viaCaptainID {
		candidate = strings.TrimSpace(crew.ParentThreadID)
	}
	if candidate == "" || candidate == crew.ID {
		return protocol.Thread{}, false, false
	}

	parent, err := r.store.GetThread(ctx, candidate)
	if err != nil || parent.ID == "" || parent.ID == crew.ID {
		return protocol.Thread{}, false, false
	}
	if parent.Archived || parent.ArchivedAt != nil {
		return protocol.Thread{}, false, false
	}
	isCaptainWake := viaCaptainID || parent.Kind == protocol.ThreadKindCaptain
	if !isCaptainWake && crew.Kind != protocol.ThreadKindSubagent {
		return protocol.Thread{}, false, false
	}
	return parent, isCaptainWake, true
}

func (r *CaptainReactor) recordNotifiedRunLocked(runID string) {
	if r.maxNotifiedRuns > 0 && len(r.notifiedRuns) >= r.maxNotifiedRuns && len(r.notifiedOrder) > 0 {
		evict := r.notifiedOrder[0]
		r.notifiedOrder = r.notifiedOrder[1:]
		delete(r.notifiedRuns, evict)
	}
	r.notifiedRuns[runID] = struct{}{}
	r.notifiedOrder = append(r.notifiedOrder, runID)
}

func (r *Engine) buildCrewCompletionSummary(
	ctx context.Context,
	crew protocol.Thread,
	runID string,
	status protocol.RunStatus,
	errMsg string,
) CrewCompletionSummary {
	title := firstNonEmpty(strings.TrimSpace(crew.Title), strings.TrimSpace(crew.Code), crew.ID)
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

func (r *CaptainReactor) enqueueForCaptain(parentID string, isCaptainWake bool, summary CrewCompletionSummary) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.active || r.stopped {
		return
	}
	if existing, ok := r.pending[parentID]; ok {
		existing.isCaptainWake = existing.isCaptainWake || isCaptainWake
		existing.items = append(existing.items, summary)
		return
	}
	batch := &captainPendingBatch{
		captainID:     parentID,
		isCaptainWake: isCaptainWake,
		items:         []CrewCompletionSummary{summary},
	}
	window := r.coalesceWindow
	r.pending[parentID] = batch
	batch.timer = time.AfterFunc(window, func() {
		r.flushCaptain(parentID, batch)
	})
}

func (r *CaptainReactor) flushCaptain(parentID string, batch *captainPendingBatch) {
	r.mu.Lock()
	if !r.active || r.stopped {
		r.mu.Unlock()
		return
	}
	if r.pending[parentID] != batch {
		r.mu.Unlock()
		return
	}
	delete(r.pending, parentID)
	isCaptainWake := batch.isCaptainWake
	items := append([]CrewCompletionSummary(nil), batch.items...)
	r.inflight++
	r.mu.Unlock()

	defer func() {
		r.mu.Lock()
		r.inflight--
		if r.inflight == 0 && r.stopped {
			r.cond.Broadcast()
		}
		r.mu.Unlock()
	}()

	if r.engine == nil || r.engine.closed.Load() {
		return
	}

	ctx := context.Background()
	if batch.durable {
		r.engine.deliverSubagentReports(ctx, batch.captainID)
		return
	}
	// Re-verify the parent thread still exists and was not archived during coalescing.
	parent, err := r.store.GetThread(ctx, parentID)
	if err != nil || parent.Archived || parent.ArchivedAt != nil {
		return
	}

	isCaptain := isCaptainWake || parent.Kind == protocol.ThreadKindCaptain
	params := buildCrewBatchNotificationParams(parentID, isCaptain, items)
	forStarter(&params, parent)
	_, _ = r.engine.DeliverAgentNotification(ctx, params)
}

func buildCrewBatchNotificationParams(targetID string, isCaptain bool, items []CrewCompletionSummary) AgentNotificationParams {
	nounUpper, nounLower := "Subagent", "subagent"
	wakePrompt := formatSubagentWakePrompt(items)
	if isCaptain {
		nounUpper, nounLower = "Crew", "crew"
		wakePrompt = formatCrewWakePrompt(items)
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
			TargetThreadID: targetID,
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
		TargetThreadID: targetID,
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

func formatCrewWakePrompt(items []CrewCompletionSummary) string {
	var b strings.Builder
	b.WriteString("[Crew completion notification]\n")
	if len(items) == 1 {
		b.WriteString("A crew thread finished its run:\n")
	} else {
		fmt.Fprintf(&b, "%d crew threads finished their runs:\n", len(items))
	}
	writeCompletionItemDetails(&b, "Crew", items)
	b.WriteString("\n" + captainsNextStep)
	return b.String()
}

const (
	captainsNextStep = "Verify claims against PR checks, overview/comments, or crew_read before reporting; update affected issues and NOTES.md, then decide next steps."
	startersNextStep = "You started this crew thread. Use `crew_read` if the summary isn't enough, then go on with the work that waited for it."
)

// forStarter rewords a crew notice for a crew thread, which has no NOTES.md.
func forStarter(p *AgentNotificationParams, target protocol.Thread) {
	if target.Kind != protocol.ThreadKindCaptain {
		p.WakePrompt = strings.Replace(p.WakePrompt, captainsNextStep, startersNextStep, 1)
	}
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
