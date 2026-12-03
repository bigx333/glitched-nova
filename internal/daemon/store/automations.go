package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

// ListAutomations returns automations optionally filtered by projectId.
func (s *Store) ListAutomations(ctx context.Context, p protocol.AutomationListParams) ([]protocol.Automation, error) {
	query := `SELECT id, name, description, project_id, prompt, cron_expr, timezone, enabled,
		provider_id, model_id, effort, volume_id, next_run_at, last_run_at, last_run_status, created_at, updated_at, permission_mode
		FROM automations`
	var args []any
	if p.ProjectID != "" {
		query += ` WHERE project_id = ?`
		args = append(args, p.ProjectID)
	}
	query += ` ORDER BY updated_at DESC, name ASC`

	rows, err := s.readQuery(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.Automation, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, scanAutomation(r))
	}
	return out, nil
}

// GetAutomation fetches an automation by ID.
func (s *Store) GetAutomation(ctx context.Context, id string) (protocol.Automation, error) {
	rows, err := s.readQuery(ctx, `SELECT id, name, description, project_id, prompt, cron_expr, timezone, enabled,
		provider_id, model_id, effort, volume_id, next_run_at, last_run_at, last_run_status, created_at, updated_at, permission_mode
		FROM automations WHERE id = ?`, id)
	if err != nil {
		return protocol.Automation{}, err
	}
	if len(rows.Values) == 0 {
		return protocol.Automation{}, ErrNotFound
	}
	return scanAutomation(rows.Values[0]), nil
}

// CreateAutomation inserts a new scheduled or manual automation.
func (s *Store) CreateAutomation(ctx context.Context, p protocol.AutomationCreateParams) (protocol.Automation, error) {
	name := strings.TrimSpace(p.Name)
	if name == "" || strings.TrimSpace(p.Prompt) == "" {
		return protocol.Automation{}, fmt.Errorf("%w: automation name and prompt are required", ErrInvalidInput)
	}
	if !p.PermissionMode.Valid() {
		return protocol.Automation{}, fmt.Errorf("%w: invalid permission mode %q", ErrInvalidInput, p.PermissionMode)
	}
	now := nowUTC()
	nowNS := timeToInt64(now)
	a := protocol.Automation{
		ID:             "auto_" + uuid.NewString(),
		Name:           name,
		Description:    p.Description,
		ProjectID:      p.ProjectID,
		Prompt:         p.Prompt,
		CronExpr:       strings.TrimSpace(p.CronExpr),
		Timezone:       strings.TrimSpace(p.Timezone),
		Enabled:        p.Enabled,
		ProviderID:     p.ProviderID,
		ModelID:        p.ModelID,
		Effort:         p.Effort,
		PermissionMode: p.PermissionMode,
		CreatedAt:      now,
		UpdatedAt:      now,
	}

	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL: `INSERT INTO automations (
				id, name, description, project_id, prompt, cron_expr, timezone, enabled,
				provider_id, model_id, effort, volume_id, next_run_at, last_run_at, last_run_status, created_at, updated_at,
				permission_mode
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', NULL, NULL, '', ?, ?, ?)`,
			Args: []any{
				a.ID, a.Name, a.Description, nullString(a.ProjectID), a.Prompt, a.CronExpr, a.Timezone,
				boolToInt(a.Enabled), a.ProviderID, a.ModelID, string(a.Effort), nowNS, nowNS,
				string(a.PermissionMode),
			},
		},
	})
	if err != nil {
		return protocol.Automation{}, err
	}
	return a, nil
}

// UpdateAutomation applies partial updates to an automation.
func (s *Store) UpdateAutomation(ctx context.Context, p protocol.AutomationUpdateParams) (protocol.Automation, error) {
	if p.ID == "" {
		return protocol.Automation{}, fmt.Errorf("%w: automation id is required", ErrInvalidInput)
	}
	if p.PermissionMode != nil && !p.PermissionMode.Valid() {
		return protocol.Automation{}, fmt.Errorf("%w: invalid permission mode %q", ErrInvalidInput, *p.PermissionMode)
	}
	now := nowUTC()
	nowNS := timeToInt64(now)

	err := s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		rows, err := writer.Query(ctx, `SELECT id, name, description, project_id, prompt, cron_expr, timezone, enabled,
			provider_id, model_id, effort, volume_id, next_run_at, last_run_at, last_run_status, created_at, updated_at, permission_mode
			FROM automations WHERE id = ?`, p.ID)
		if err != nil {
			return err
		}
		if len(rows.Values) == 0 {
			return ErrNotFound
		}
		a := scanAutomation(rows.Values[0])
		if p.Name != nil {
			a.Name = strings.TrimSpace(*p.Name)
		}
		if p.Description != nil {
			a.Description = *p.Description
		}
		if p.ProjectID != nil {
			a.ProjectID = *p.ProjectID
		}
		if p.Prompt != nil {
			a.Prompt = *p.Prompt
		}
		if p.CronExpr != nil {
			a.CronExpr = strings.TrimSpace(*p.CronExpr)
		}
		if p.Timezone != nil {
			a.Timezone = strings.TrimSpace(*p.Timezone)
		}
		if p.Enabled != nil {
			a.Enabled = *p.Enabled
		}
		if p.ProviderID != nil {
			a.ProviderID = *p.ProviderID
		}
		if p.ModelID != nil {
			a.ModelID = *p.ModelID
		}
		if p.Effort != nil {
			a.Effort = *p.Effort
		}
		if p.PermissionMode != nil {
			a.PermissionMode = *p.PermissionMode
		}

		_, err = writer.Transaction(ctx, []sqlite.Statement{
			{
				SQL: `UPDATE automations
				      SET name = ?, description = ?, project_id = ?, prompt = ?, cron_expr = ?, timezone = ?,
				          enabled = ?, provider_id = ?, model_id = ?, effort = ?, permission_mode = ?, updated_at = ?
				      WHERE id = ?`,
				Args: []any{
					a.Name, a.Description, nullString(a.ProjectID), a.Prompt, a.CronExpr, a.Timezone,
					boolToInt(a.Enabled), a.ProviderID, a.ModelID, string(a.Effort), string(a.PermissionMode), nowNS, a.ID,
				},
			},
		})
		return err
	})
	if err != nil {
		return protocol.Automation{}, err
	}
	return s.GetAutomation(ctx, p.ID)
}

// ToggleAutomation enables or disables an automation.
func (s *Store) ToggleAutomation(ctx context.Context, id string, enabled bool) (protocol.Automation, error) {
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `UPDATE automations SET enabled = ?, updated_at = ? WHERE id = ?`, Args: []any{boolToInt(enabled), timeToInt64(nowUTC()), id}},
	})
	if err != nil {
		return protocol.Automation{}, err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return protocol.Automation{}, ErrNotFound
	}
	return s.GetAutomation(ctx, id)
}

// UpdateAutomationSchedule updates next_run_at, last_run_at, and last_run_status.
func (s *Store) UpdateAutomationSchedule(ctx context.Context, id string, nextRunAt, lastRunAt *time.Time, lastStatus string) error {
	nowNS := timeToInt64(nowUTC())
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL: `UPDATE automations
			      SET next_run_at = ?, last_run_at = COALESCE(?, last_run_at),
			          last_run_status = CASE WHEN ? != '' THEN ? ELSE last_run_status END,
			          updated_at = ?
			      WHERE id = ?`,
			Args: []any{nullTime(nextRunAt), nullTime(lastRunAt), lastStatus, lastStatus, nowNS, id},
		},
	})
	if err != nil {
		return err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteAutomation permanently deletes an automation and its run history.
func (s *Store) DeleteAutomation(ctx context.Context, id string) error {
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `DELETE FROM automations WHERE id = ?`, Args: []any{id}},
	})
	if err != nil {
		return err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return ErrNotFound
	}
	return nil
}

// ListDueAutomations returns enabled automations whose next_run_at <= now.
func (s *Store) ListDueAutomations(ctx context.Context, now time.Time) ([]protocol.Automation, error) {
	if now.IsZero() {
		now = nowUTC()
	}
	rows, err := s.readQuery(ctx, `SELECT id, name, description, project_id, prompt, cron_expr, timezone, enabled,
		provider_id, model_id, effort, volume_id, next_run_at, last_run_at, last_run_status, created_at, updated_at, permission_mode
		FROM automations
		WHERE enabled = 1 AND next_run_at IS NOT NULL AND next_run_at <= ?
		ORDER BY next_run_at ASC`, timeToInt64(now))
	if err != nil {
		return nil, err
	}
	out := make([]protocol.Automation, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, scanAutomation(r))
	}
	return out, nil
}

// --- Automation Runs ---

// CreateAutomationRun records a new execution attempt of an automation.
func (s *Store) CreateAutomationRun(ctx context.Context, run protocol.AutomationRun) (protocol.AutomationRun, error) {
	if run.AutomationID == "" {
		return protocol.AutomationRun{}, fmt.Errorf("%w: automationId is required", ErrInvalidInput)
	}
	if run.ID == "" {
		run.ID = "arun_" + uuid.NewString()
	}
	if run.Trigger == "" {
		run.Trigger = "manual"
	}
	if run.Status == "" {
		run.Status = protocol.AutomationRunPending
	}
	if run.StartedAt.IsZero() {
		run.StartedAt = nowUTC()
	}
	startNS := timeToInt64(run.StartedAt)

	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL: `INSERT INTO automation_runs (id, automation_id, thread_id, trigger, status, error, started_at, finished_at)
			      VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			Args: []any{run.ID, run.AutomationID, run.ThreadID, run.Trigger, string(run.Status), run.Error, startNS, nullTime(run.FinishedAt)},
		},
		{
			SQL:  `UPDATE automations SET last_run_at = ?, last_run_status = ?, updated_at = ? WHERE id = ?`,
			Args: []any{startNS, string(run.Status), startNS, run.AutomationID},
		},
	})
	return run, err
}

// GetAutomationRun fetches a single automation run by ID.
func (s *Store) GetAutomationRun(ctx context.Context, id string) (protocol.AutomationRun, error) {
	rows, err := s.readQuery(ctx, `SELECT id, automation_id, thread_id, trigger, status, error, started_at, finished_at
		FROM automation_runs WHERE id = ?`, id)
	if err != nil {
		return protocol.AutomationRun{}, err
	}
	if len(rows.Values) == 0 {
		return protocol.AutomationRun{}, ErrNotFound
	}
	return scanAutomationRun(rows.Values[0]), nil
}

// UpdateAutomationRun updates status, optional spawned threadId, error, and finished_at.
func (s *Store) UpdateAutomationRun(ctx context.Context, id string, status protocol.AutomationRunStatus, threadID, errMsg string, finishedAt *time.Time) error {
	nowNS := timeToInt64(nowUTC())
	return s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		rows, err := writer.Query(ctx, `SELECT automation_id, thread_id FROM automation_runs WHERE id = ?`, id)
		if err != nil {
			return err
		}
		if len(rows.Values) == 0 {
			return ErrNotFound
		}
		autoID := asString(rows.Values[0][0])
		if threadID == "" {
			threadID = asString(rows.Values[0][1])
		}
		_, err = writer.Transaction(ctx, []sqlite.Statement{
			{
				SQL:  `UPDATE automation_runs SET status = ?, thread_id = ?, error = ?, finished_at = ? WHERE id = ?`,
				Args: []any{string(status), threadID, errMsg, nullTime(finishedAt), id},
			},
			{
				SQL:  `UPDATE automations SET last_run_status = ?, updated_at = ? WHERE id = ?`,
				Args: []any{string(status), nowNS, autoID},
			},
		})
		return err
	})
}

// ListAutomationRuns returns recent runs for an automation ordered newest first.
func (s *Store) ListAutomationRuns(ctx context.Context, p protocol.AutomationRunsParams) ([]protocol.AutomationRun, error) {
	limit := p.Limit
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.readQuery(ctx, `SELECT id, automation_id, thread_id, trigger, status, error, started_at, finished_at
		FROM automation_runs WHERE automation_id = ? ORDER BY started_at DESC LIMIT ?`, p.AutomationID, limit)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.AutomationRun, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, scanAutomationRun(r))
	}
	return out, nil
}

func scanAutomation(r []any) protocol.Automation {
	return protocol.Automation{
		ID:             asString(r[0]),
		Name:           asString(r[1]),
		Description:    asString(r[2]),
		ProjectID:      asString(r[3]),
		Prompt:         asString(r[4]),
		CronExpr:       asString(r[5]),
		Timezone:       asString(r[6]),
		Enabled:        asBool(r[7]),
		ProviderID:     asString(r[8]),
		ModelID:        asString(r[9]),
		Effort:         protocol.ReasoningEffort(asString(r[10])),
		VolumeID:       asString(r[11]),
		NextRunAt:      asTimePtr(r[12]),
		LastRunAt:      asTimePtr(r[13]),
		LastRunStatus:  asString(r[14]),
		CreatedAt:      asTime(r[15]),
		UpdatedAt:      asTime(r[16]),
		PermissionMode: protocol.PermissionMode(asString(r[17])),
	}
}

func scanAutomationRun(r []any) protocol.AutomationRun {
	return protocol.AutomationRun{
		ID:           asString(r[0]),
		AutomationID: asString(r[1]),
		ThreadID:     asString(r[2]),
		Trigger:      asString(r[3]),
		Status:       protocol.AutomationRunStatus(asString(r[4])),
		Error:        asString(r[5]),
		StartedAt:    asTime(r[6]),
		FinishedAt:   asTimePtr(r[7]),
	}
}
