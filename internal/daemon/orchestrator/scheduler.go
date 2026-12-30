package orchestrator

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/robfig/cron/v3"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

var cronParser = cron.NewParser(
	cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor,
)

// ValidateCronExpr validates a 5-field cron expression (or @descriptor) with
// optional IANA timezone and returns the next scheduled fire time from now.
func ValidateCronExpr(expr, timezone string) (time.Time, error) {
	spec, err := formatCronSpec(expr, timezone)
	if err != nil {
		return time.Time{}, err
	}
	sched, err := cronParser.Parse(spec)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: invalid cron expression %q: %v", store.ErrInvalidInput, expr, err)
	}
	return sched.Next(time.Now().UTC()), nil
}

func formatCronSpec(expr, timezone string) (string, error) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return "", fmt.Errorf("%w: cron expression is empty", store.ErrInvalidInput)
	}
	tz := strings.TrimSpace(timezone)
	if tz != "" && !strings.HasPrefix(expr, "CRON_TZ=") && !strings.HasPrefix(expr, "TZ=") {
		if _, err := time.LoadLocation(tz); err != nil {
			return "", fmt.Errorf("%w: invalid timezone %q: %v", store.ErrInvalidInput, tz, err)
		}
		return "CRON_TZ=" + tz + " " + expr, nil
	}
	return expr, nil
}

// Scheduler drives recurring cron Automations via robfig/cron/v3 and supports
// live Reload, manual TriggerNow, and CancelRun.
type Scheduler struct {
	store  *store.Store
	engine *Engine

	mu        sync.Mutex
	cron      *cron.Cron
	entries   map[string]cron.EntryID // automationID -> cron.EntryID
	activeRun map[string]activeAutoRun // threadID -> activeAutoRun
	started   bool
	stopped   bool
}

type activeAutoRun struct {
	runID        string
	automationID string
}

// NewScheduler constructs a Scheduler wired to store and engine.
func NewScheduler(st *store.Store, engine *Engine) *Scheduler {
	s := &Scheduler{
		store:     st,
		engine:    engine,
		entries:   make(map[string]cron.EntryID),
		activeRun: make(map[string]activeAutoRun),
	}
	if engine != nil {
		engine.SetOnThreadRunEnd(s.handleThreadRunEnd)
	}
	return s
}

// Start loads all enabled automations from SQLite, schedules their cron jobs,
// and starts the background cron runner.
func (s *Scheduler) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return nil
	}
	s.cron = cron.New(cron.WithParser(cronParser))
	s.started = true
	s.stopped = false
	s.cron.Start()
	s.mu.Unlock()

	return s.Reload(ctx)
}

// Stop halts the cron runner cleanly and waits for scheduled dispatch callbacks.
func (s *Scheduler) Stop(ctx context.Context) error {
	s.mu.Lock()
	if !s.started || s.stopped {
		s.mu.Unlock()
		return nil
	}
	s.stopped = true
	c := s.cron
	s.entries = make(map[string]cron.EntryID)
	s.mu.Unlock()

	if c == nil {
		return nil
	}
	stopCtx := c.Stop()
	select {
	case <-stopCtx.Done():
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Reload synchronizes active cron entries with the current enabled automations
// persisted in SQLite. Safe to call after any automation CRUD or toggle.
func (s *Scheduler) Reload(ctx context.Context) error {
	automations, err := s.store.ListAutomations(ctx, protocol.AutomationListParams{})
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.started && !s.stopped {
		// The daemon answers before it starts the scheduler. The time of the
		// next run is known all the same.
		for _, auto := range automations {
			if !auto.Enabled || strings.TrimSpace(auto.CronExpr) == "" {
				continue
			}
			if next, err := ValidateCronExpr(auto.CronExpr, auto.Timezone); err == nil {
				next = next.UTC()
				_ = s.store.UpdateAutomationSchedule(ctx, auto.ID, &next, auto.LastRunAt, auto.LastRunStatus)
			}
		}
		return nil
	}
	if s.stopped || s.cron == nil {
		return nil
	}

	// Clear all previous entries and re-register current enabled automations.
	for id, entryID := range s.entries {
		s.cron.Remove(entryID)
		delete(s.entries, id)
	}

	for _, auto := range automations {
		if !auto.Enabled || strings.TrimSpace(auto.CronExpr) == "" {
			continue
		}
		spec, err := formatCronSpec(auto.CronExpr, auto.Timezone)
		if err != nil {
			continue
		}
		autoID := auto.ID
		entryID, err := s.cron.AddFunc(spec, func() {
			_, _ = s.executeAutomation(context.Background(), autoID, "schedule")
		})
		if err != nil {
			continue
		}
		s.entries[autoID] = entryID

		entry := s.cron.Entry(entryID)
		if !entry.Next.IsZero() {
			nextUTC := entry.Next.UTC()
			_ = s.store.UpdateAutomationSchedule(ctx, autoID, &nextUTC, auto.LastRunAt, auto.LastRunStatus)
		}
	}
	return nil
}

// ScheduledCount returns the number of currently scheduled cron entries.
func (s *Scheduler) ScheduledCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.entries)
}

// TriggerNow immediately runs an automation with trigger="manual".
func (s *Scheduler) TriggerNow(ctx context.Context, automationID string) (protocol.AutomationRun, error) {
	return s.executeAutomation(ctx, automationID, "manual")
}

// CancelRun aborts an active automation run by stopping its spawned thread and
// marking the AutomationRun as canceled.
func (s *Scheduler) CancelRun(ctx context.Context, runID string) error {
	run, err := s.store.GetAutomationRun(ctx, runID)
	if err != nil {
		return err
	}

	if run.ThreadID != "" && s.engine != nil {
		_ = s.engine.StopThread(ctx, "", protocol.ThreadStopParams{
			ThreadID: run.ThreadID,
			Teardown: true,
		})
	}

	now := time.Now().UTC()
	if err := s.store.UpdateAutomationRun(ctx, run.ID, protocol.AutomationRunCanceled, run.ThreadID, "canceled by user", &now); err != nil {
		return err
	}

	s.mu.Lock()
	if run.ThreadID != "" {
		delete(s.activeRun, run.ThreadID)
	}
	s.mu.Unlock()

	run.Status = protocol.AutomationRunCanceled
	run.Error = "canceled by user"
	run.FinishedAt = &now
	s.emitRunUpdate(ctx, run)
	return nil
}

// nextRunLocked is when an automation runs next, or nil. s.mu must be held.
func (s *Scheduler) nextRunLocked(automationID string) *time.Time {
	if s.cron == nil {
		return nil
	}
	entryID, ok := s.entries[automationID]
	if !ok {
		return nil
	}
	next := s.cron.Entry(entryID).Next
	if next.IsZero() {
		return nil
	}
	next = next.UTC()
	return &next
}

func (s *Scheduler) executeAutomation(ctx context.Context, automationID, trigger string) (protocol.AutomationRun, error) {
	auto, err := s.store.GetAutomation(ctx, automationID)
	if err != nil {
		return protocol.AutomationRun{}, err
	}

	now := time.Now().UTC()
	run := protocol.AutomationRun{
		ID:           uuid.NewString(),
		AutomationID: auto.ID,
		Trigger:      trigger,
		Status:       protocol.AutomationRunRunning,
		StartedAt:    now,
	}
	run, err = s.store.CreateAutomationRun(ctx, run)
	if err != nil {
		return protocol.AutomationRun{}, err
	}

	// Resolve workspace root if bound to a project.
	var worktreePath, worktreeMode string
	if auto.ProjectID != "" {
		if proj, perr := s.store.GetProject(ctx, auto.ProjectID); perr == nil && proj.RootPath != "" {
			worktreePath = proj.RootPath
			worktreeMode = "checkout"
		}
	}

	// Spawn a dedicated automation thread.
	if s.engine != nil {
		err = s.engine.CheckThreadModel(ctx, auto.ProviderID, auto.ModelID)
	}
	var thread protocol.Thread
	if err == nil {
		thread, err = s.store.CreateThread(ctx, protocol.ThreadCreateParams{
			Kind:           protocol.ThreadKindAutomation,
			ProjectID:      auto.ProjectID,
			Title:          fmt.Sprintf("%s (%s)", auto.Name, now.Format("Jan 2 15:04")),
			ProviderID:     auto.ProviderID,
			ModelID:        auto.ModelID,
			Effort:         auto.Effort,
			PermissionMode: auto.PermissionMode,
			WorktreePath:   worktreePath,
			WorktreeMode:   worktreeMode,
		})
	}
	if err != nil {
		finished := time.Now().UTC()
		_ = s.store.UpdateAutomationRun(ctx, run.ID, protocol.AutomationRunFailed, "", err.Error(), &finished)
		s.mu.Lock()
		nextRun := s.nextRunLocked(auto.ID)
		s.mu.Unlock()
		_ = s.store.UpdateAutomationSchedule(ctx, auto.ID, nextRun, &now, string(protocol.AutomationRunFailed))
		run.Status = protocol.AutomationRunFailed
		run.Error = err.Error()
		run.FinishedAt = &finished
		s.emitRunUpdate(ctx, run)
		return run, err
	}

	run.ThreadID = thread.ID
	_ = s.store.UpdateAutomationRun(ctx, run.ID, protocol.AutomationRunRunning, thread.ID, "", nil)

	s.mu.Lock()
	s.activeRun[thread.ID] = activeAutoRun{
		runID:        run.ID,
		automationID: auto.ID,
	}
	nextRun := s.nextRunLocked(auto.ID)
	s.mu.Unlock()

	_ = s.store.UpdateAutomationSchedule(ctx, auto.ID, nextRun, &now, string(protocol.AutomationRunRunning))
	s.emitRunUpdate(ctx, run)

	if s.engine != nil {
		s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintInsert, thread.ID, protocol.HintScopes{
			ProjectID:    thread.ProjectID,
			ThreadID:     thread.ID,
			AutomationID: auto.ID,
		})
		if _, serr := s.engine.SendMessage(ctx, "", protocol.MessageSendParams{
			ThreadID:       thread.ID,
			Text:           auto.Prompt,
			ProviderID:     auto.ProviderID,
			ModelID:        auto.ModelID,
			Effort:         auto.Effort,
			PermissionMode: auto.PermissionMode,
		}); serr != nil {
			finished := time.Now().UTC()
			_ = s.store.UpdateAutomationRun(ctx, run.ID, protocol.AutomationRunFailed, thread.ID, serr.Error(), &finished)
			s.mu.Lock()
			delete(s.activeRun, thread.ID)
			s.mu.Unlock()
			run.Status = protocol.AutomationRunFailed
			run.Error = serr.Error()
			run.FinishedAt = &finished
			s.emitRunUpdate(ctx, run)
			return run, serr
		}
	}

	return run, nil
}

func (s *Scheduler) handleThreadRunEnd(threadID string, status protocol.RunStatus, errMsg string) {
	s.mu.Lock()
	ar, ok := s.activeRun[threadID]
	if ok {
		delete(s.activeRun, threadID)
	}
	var nextRun *time.Time
	if ok {
		nextRun = s.nextRunLocked(ar.automationID)
	}
	s.mu.Unlock()

	if !ok {
		return
	}

	ctx := context.Background()
	now := time.Now().UTC()
	var autoStatus protocol.AutomationRunStatus
	switch status {
	case protocol.RunStatusCompleted:
		autoStatus = protocol.AutomationRunSucceeded
	case protocol.RunStatusInterrupted, protocol.RunStatusAborted:
		autoStatus = protocol.AutomationRunCanceled
	default:
		autoStatus = protocol.AutomationRunFailed
	}

	_ = s.store.UpdateAutomationRun(ctx, ar.runID, autoStatus, threadID, errMsg, &now)
	_ = s.store.UpdateAutomationSchedule(ctx, ar.automationID, nextRun, &now, string(autoStatus))

	if updated, err := s.store.GetAutomationRun(ctx, ar.runID); err == nil {
		s.emitRunUpdate(ctx, updated)
	}
}

func (s *Scheduler) emitRunUpdate(ctx context.Context, run protocol.AutomationRun) {
	if s.engine == nil {
		return
	}
	scopes := protocol.HintScopes{
		AutomationID: run.AutomationID,
		ThreadID:     run.ThreadID,
	}
	s.engine.EmitHint(ctx, protocol.TableAutomationRuns, protocol.HintUpdate, run.ID, scopes)
	s.engine.EmitHint(ctx, protocol.TableAutomations, protocol.HintUpdate, run.AutomationID, scopes)
	s.engine.Hub().PublishDelta(protocol.DeltaEvent{
		Kind:          protocol.DeltaAutomationRun,
		ThreadID:      run.ThreadID,
		Timestamp:     time.Now().UTC(),
		AutomationRun: &protocol.AutomationRunDelta{Run: run},
	})
}
