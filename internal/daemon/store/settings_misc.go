package store

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

const (
	settingKeyPreferences  = "app.preferences"
	settingKeyCustomThemes = "app.custom_themes"
)

// --- Settings Key-Value Store ---

// GetSettingRaw retrieves a raw JSON setting value by key.
func (s *Store) GetSettingRaw(ctx context.Context, key string) (json.RawMessage, error) {
	rows, err := s.readQuery(ctx, `SELECT value_json FROM settings WHERE key = ?`, key)
	if err != nil {
		return nil, err
	}
	if len(rows.Values) == 0 {
		return nil, ErrNotFound
	}
	return json.RawMessage(asString(rows.Values[0][0])), nil
}

// SetSettingRaw upserts a raw JSON setting value by key.
func (s *Store) SetSettingRaw(ctx context.Context, key string, value json.RawMessage) error {
	if strings.TrimSpace(key) == "" {
		return fmt.Errorf("%w: setting key is required", ErrInvalidInput)
	}
	if !json.Valid(value) {
		return fmt.Errorf("%w: setting value must be valid JSON", ErrInvalidInput)
	}
	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL: `INSERT INTO settings (key, value_json, updated_at) VALUES (?, ?, ?)
			      ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
			Args: []any{key, string(value), timeToInt64(nowUTC())},
		},
	})
	return err
}

// DeleteSetting deletes a setting key.
func (s *Store) DeleteSetting(ctx context.Context, key string) error {
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `DELETE FROM settings WHERE key = ?`, Args: []any{key}},
	})
	if err != nil {
		return err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return ErrNotFound
	}
	return nil
}

// --- App Preferences & Custom Themes ---

// DefaultPreferences returns Nova's default local AppPreferences.
func DefaultPreferences() protocol.AppPreferences {
	return protocol.AppPreferences{
		DefaultProviderID:   "", // empty = CLI default
		DefaultModelID:      "", // empty = CLI default
		SidebarOpen:         true,
		SidebarWidth:        240,
		SidebarLayout:       "hybrid",
		SidebarGroup:        "flat",
		PagesAtTop:          true,
		ThemeMode:           "system",
		CodeFontSize:        13,
		DiffLayout:          "split",
		SubmitBehavior:      "enter",
		OpenLinksInApp:      true,
		SystemNotifications: true,
		IssuePrefix:         "CAP",
	}
}

// GetPreferences returns persisted AppPreferences merged over defaults.
func (s *Store) GetPreferences(ctx context.Context) (protocol.AppPreferences, error) {
	var prefs protocol.AppPreferences
	err := s.withReader(ctx, func(reader *sqlite.DB) error {
		var err error
		prefs, err = getPreferencesConn(ctx, reader)
		return err
	})
	return prefs, err
}

func getPreferencesConn(ctx context.Context, db *sqlite.DB) (protocol.AppPreferences, error) {
	prefs := DefaultPreferences()
	rows, err := db.Query(ctx, `SELECT value_json FROM settings WHERE key = ?`, settingKeyPreferences)
	if err != nil {
		return prefs, err
	}
	if len(rows.Values) == 0 {
		return prefs, nil
	}
	if err := json.Unmarshal([]byte(asString(rows.Values[0][0])), &prefs); err != nil {
		return prefs, err
	}
	return prefs, nil
}

// UpdatePreferences applies a partial JSON merge patch to AppPreferences atomically.
func (s *Store) UpdatePreferences(ctx context.Context, patch json.RawMessage) (protocol.AppPreferences, error) {
	if len(patch) == 0 {
		return s.GetPreferences(ctx)
	}
	if !json.Valid(patch) {
		return protocol.AppPreferences{}, fmt.Errorf("%w: preferences patch must be valid JSON", ErrInvalidInput)
	}
	var updated protocol.AppPreferences
	err := s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		cur, err := getPreferencesConn(ctx, writer)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(patch, &cur); err != nil {
			return fmt.Errorf("%w: decode preferences patch: %v", ErrInvalidInput, err)
		}
		cur.HeldFromSandboxes = nil // Worked out anew each time.
		raw, err := json.Marshal(cur)
		if err != nil {
			return err
		}
		_, err = writer.Transaction(ctx, []sqlite.Statement{
			{
				SQL: `INSERT INTO settings (key, value_json, updated_at) VALUES (?, ?, ?)
				      ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
				Args: []any{settingKeyPreferences, string(raw), timeToInt64(nowUTC())},
			},
		})
		if err != nil {
			return err
		}
		updated = cur
		return nil
	})
	return updated, err
}

// ListCustomThemes returns all persisted custom themes stored in settings.
func (s *Store) ListCustomThemes(ctx context.Context) ([]protocol.CustomTheme, error) {
	var themes []protocol.CustomTheme
	err := s.withReader(ctx, func(reader *sqlite.DB) error {
		var err error
		themes, err = listCustomThemesConn(ctx, reader)
		return err
	})
	return themes, err
}

func listCustomThemesConn(ctx context.Context, db *sqlite.DB) ([]protocol.CustomTheme, error) {
	rows, err := db.Query(ctx, `SELECT value_json FROM settings WHERE key = ?`, settingKeyCustomThemes)
	if err != nil {
		return nil, err
	}
	if len(rows.Values) == 0 {
		return []protocol.CustomTheme{}, nil
	}
	var themes []protocol.CustomTheme
	if err := json.Unmarshal([]byte(asString(rows.Values[0][0])), &themes); err != nil {
		return nil, err
	}
	return themes, nil
}

// UpsertCustomTheme inserts or updates a custom theme in settings.
func (s *Store) UpsertCustomTheme(ctx context.Context, theme protocol.CustomTheme) (protocol.CustomTheme, error) {
	theme.Name = strings.TrimSpace(theme.Name)
	if theme.Name == "" {
		return protocol.CustomTheme{}, fmt.Errorf("%w: theme name is required", ErrInvalidInput)
	}
	now := nowUTC()
	if theme.ID == "" {
		theme.ID = "thm_" + uuid.NewString()
	}
	if theme.Appearance == "" {
		theme.Appearance = "dark"
	}
	if theme.CreatedAt.IsZero() {
		theme.CreatedAt = now
	}
	theme.UpdatedAt = now

	err := s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		themes, err := listCustomThemesConn(ctx, writer)
		if err != nil {
			return err
		}
		replaced := false
		for i := range themes {
			if themes[i].ID == theme.ID {
				theme.CreatedAt = themes[i].CreatedAt
				themes[i] = theme
				replaced = true
				break
			}
		}
		if !replaced {
			themes = append(themes, theme)
		}
		raw, err := json.Marshal(themes)
		if err != nil {
			return err
		}
		_, err = writer.Transaction(ctx, []sqlite.Statement{
			{
				SQL: `INSERT INTO settings (key, value_json, updated_at) VALUES (?, ?, ?)
				      ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
				Args: []any{settingKeyCustomThemes, string(raw), timeToInt64(now)},
			},
		})
		return err
	})
	return theme, err
}

// DeleteCustomTheme deletes a custom theme by ID from settings.
func (s *Store) DeleteCustomTheme(ctx context.Context, id string) error {
	return s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		themes, err := listCustomThemesConn(ctx, writer)
		if err != nil {
			return err
		}
		filtered := make([]protocol.CustomTheme, 0, len(themes))
		found := false
		for _, t := range themes {
			if t.ID == id {
				found = true
				continue
			}
			filtered = append(filtered, t)
		}
		if !found {
			return ErrNotFound
		}
		raw, err := json.Marshal(filtered)
		if err != nil {
			return err
		}
		_, err = writer.Transaction(ctx, []sqlite.Statement{
			{
				SQL: `INSERT INTO settings (key, value_json, updated_at) VALUES (?, ?, ?)
				      ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
				Args: []any{settingKeyCustomThemes, string(raw), timeToInt64(nowUTC())},
			},
		})
		return err
	})
}

// --- MCP Servers ---

// ListMCPServers lists configured MCP servers optionally filtered by scope and projectId.
func (s *Store) ListMCPServers(ctx context.Context, p protocol.MCPListParams) ([]protocol.MCPServer, error) {
	var where []string
	var args []any
	if p.Scope != "" {
		where = append(where, "scope = ?")
		args = append(args, p.Scope)
	}
	if p.ProjectID != "" {
		where = append(where, "project_id = ?")
		args = append(args, p.ProjectID)
	}
	query := `SELECT id, name, scope, project_id, transport, command, args_json, cwd, env_json, url, headers_json,
		enabled, status, last_error, instructions, tools_json, created_at, updated_at FROM mcp_servers`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY name ASC"

	rows, err := s.readQuery(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.MCPServer, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, scanMCPServer(r))
	}
	return out, nil
}

// GetMCPServer fetches an MCP server by ID.
func (s *Store) GetMCPServer(ctx context.Context, id string) (protocol.MCPServer, error) {
	rows, err := s.readQuery(ctx, `SELECT id, name, scope, project_id, transport, command, args_json, cwd, env_json, url, headers_json,
		enabled, status, last_error, instructions, tools_json, created_at, updated_at FROM mcp_servers WHERE id = ?`, id)
	if err != nil {
		return protocol.MCPServer{}, err
	}
	if len(rows.Values) == 0 {
		return protocol.MCPServer{}, ErrNotFound
	}
	return scanMCPServer(rows.Values[0]), nil
}

// UpsertMCPServer creates or updates an MCP server configuration.
func (s *Store) UpsertMCPServer(ctx context.Context, srv protocol.MCPServer) (protocol.MCPServer, error) {
	srv.Name = strings.TrimSpace(srv.Name)
	if srv.Name == "" {
		return protocol.MCPServer{}, fmt.Errorf("%w: MCP server name is required", ErrInvalidInput)
	}
	now := nowUTC()
	if srv.ID == "" {
		srv.ID = "mcp_" + uuid.NewString()
	}
	if srv.Scope == "" {
		srv.Scope = "global"
	}
	if srv.Transport == "" {
		srv.Transport = protocol.MCPTransportStdio
	}
	if srv.Status == "" {
		srv.Status = "disconnected"
	}
	if srv.CreatedAt.IsZero() {
		srv.CreatedAt = now
	}
	srv.UpdatedAt = now

	argsJSON, _ := marshalJSONString(srv.Args)
	if argsJSON == "" || argsJSON == "null" {
		argsJSON = "[]"
	}
	envJSON, _ := marshalJSONString(srv.Env)
	if envJSON == "" || envJSON == "null" {
		envJSON = "{}"
	}
	headersJSON, _ := marshalJSONString(srv.Headers)
	if headersJSON == "" || headersJSON == "null" {
		headersJSON = "{}"
	}
	toolsJSON, _ := marshalJSONString(srv.Tools)
	if toolsJSON == "" || toolsJSON == "null" {
		toolsJSON = "[]"
	}

	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL: `INSERT INTO mcp_servers (
				id, name, scope, project_id, transport, command, args_json, cwd, env_json, url, headers_json,
				enabled, status, last_error, instructions, tools_json, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				name = excluded.name,
				scope = excluded.scope,
				project_id = excluded.project_id,
				transport = excluded.transport,
				command = excluded.command,
				args_json = excluded.args_json,
				cwd = excluded.cwd,
				env_json = excluded.env_json,
				url = excluded.url,
				headers_json = excluded.headers_json,
				enabled = excluded.enabled,
				status = excluded.status,
				last_error = excluded.last_error,
				instructions = excluded.instructions,
				tools_json = excluded.tools_json,
				updated_at = excluded.updated_at`,
			Args: []any{
				srv.ID, srv.Name, srv.Scope, nullString(srv.ProjectID), string(srv.Transport), srv.Command, argsJSON,
				srv.Cwd, envJSON, srv.URL, headersJSON, boolToInt(srv.Enabled), srv.Status, srv.LastError,
				srv.Instructions, toolsJSON, timeToInt64(srv.CreatedAt), timeToInt64(srv.UpdatedAt),
			},
		},
	})
	if err != nil {
		return protocol.MCPServer{}, err
	}
	return s.GetMCPServer(ctx, srv.ID)
}

// ToggleMCPServer enables or disables an MCP server.
func (s *Store) ToggleMCPServer(ctx context.Context, id string, enabled bool) (protocol.MCPServer, error) {
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `UPDATE mcp_servers SET enabled = ?, updated_at = ? WHERE id = ?`, Args: []any{boolToInt(enabled), timeToInt64(nowUTC()), id}},
	})
	if err != nil {
		return protocol.MCPServer{}, err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return protocol.MCPServer{}, ErrNotFound
	}
	return s.GetMCPServer(ctx, id)
}

// UpdateMCPServerStatus updates live connection status, error, and discovered tools.
func (s *Store) UpdateMCPServerStatus(ctx context.Context, id, status, lastError string, tools []protocol.MCPTool) error {
	toolsJSON, _ := marshalJSONString(tools)
	if toolsJSON == "" || toolsJSON == "null" {
		toolsJSON = "[]"
	}
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL:  `UPDATE mcp_servers SET status = ?, last_error = ?, tools_json = ?, updated_at = ? WHERE id = ?`,
			Args: []any{status, lastError, toolsJSON, timeToInt64(nowUTC()), id},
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

// DeleteMCPServer removes an MCP server configuration.
func (s *Store) DeleteMCPServer(ctx context.Context, id string) error {
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `DELETE FROM mcp_servers WHERE id = ?`, Args: []any{id}},
	})
	if err != nil {
		return err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return ErrNotFound
	}
	return nil
}

func scanMCPServer(r []any) protocol.MCPServer {
	srv := protocol.MCPServer{
		ID:           asString(r[0]),
		Name:         asString(r[1]),
		Scope:        asString(r[2]),
		ProjectID:    asString(r[3]),
		Transport:    protocol.MCPTransport(asString(r[4])),
		Command:      asString(r[5]),
		Cwd:          asString(r[7]),
		URL:          asString(r[9]),
		Enabled:      asBool(r[11]),
		Status:       asString(r[12]),
		LastError:    asString(r[13]),
		Instructions: asString(r[14]),
		CreatedAt:    asTime(r[16]),
		UpdatedAt:    asTime(r[17]),
	}
	_ = unmarshalJSONString(asString(r[6]), &srv.Args)
	_ = unmarshalJSONString(asString(r[8]), &srv.Env)
	_ = unmarshalJSONString(asString(r[10]), &srv.Headers)
	_ = unmarshalJSONString(asString(r[15]), &srv.Tools)
	return srv
}

// --- Skills ---

// ListSkills lists stored skills filtered optionally by scope and projectId.
func (s *Store) ListSkills(ctx context.Context, p protocol.SkillListParams) ([]protocol.Skill, error) {
	var where []string
	var args []any
	if p.Scope != "" {
		where = append(where, "scope = ?")
		args = append(args, p.Scope)
	}
	if p.ProjectID != "" {
		where = append(where, "project_id = ?")
		args = append(args, p.ProjectID)
	}
	query := `SELECT id, name, description, scope, project_id, source_path, globs_json, always_apply, enabled, content FROM skills`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY name ASC"

	rows, err := s.readQuery(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.Skill, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, scanSkill(r))
	}
	return out, nil
}

// GetSkill fetches a skill by ID.
func (s *Store) GetSkill(ctx context.Context, id string) (protocol.Skill, error) {
	rows, err := s.readQuery(ctx, `SELECT id, name, description, scope, project_id, source_path, globs_json, always_apply, enabled, content
		FROM skills WHERE id = ?`, id)
	if err != nil {
		return protocol.Skill{}, err
	}
	if len(rows.Values) == 0 {
		return protocol.Skill{}, ErrNotFound
	}
	return scanSkill(rows.Values[0]), nil
}

// SaveSkill creates or updates a skill record.
func (s *Store) SaveSkill(ctx context.Context, p protocol.SkillSaveParams) (protocol.Skill, error) {
	name := strings.TrimSpace(p.Name)
	if name == "" {
		return protocol.Skill{}, fmt.Errorf("%w: skill name is required", ErrInvalidInput)
	}
	id := p.ID
	if id == "" {
		id = "skl_" + uuid.NewString()
	}
	scope := p.Scope
	if scope == "" {
		scope = "global"
	}
	globsJSON, _ := marshalJSONString(p.Globs)
	if globsJSON == "" || globsJSON == "null" {
		globsJSON = "[]"
	}
	nowNS := timeToInt64(nowUTC())

	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL: `INSERT INTO skills (id, name, description, scope, project_id, source_path, globs_json, always_apply, enabled, content, created_at, updated_at)
			      VALUES (?, ?, ?, ?, ?, '', ?, ?, 1, ?, ?, ?)
			      ON CONFLICT(id) DO UPDATE SET
			        name = excluded.name,
			        description = excluded.description,
			        scope = excluded.scope,
			        project_id = excluded.project_id,
			        globs_json = excluded.globs_json,
			        always_apply = excluded.always_apply,
			        content = excluded.content,
			        updated_at = excluded.updated_at`,
			Args: []any{id, name, p.Description, scope, nullString(p.ProjectID), globsJSON, boolToInt(p.AlwaysApply), p.Content, nowNS, nowNS},
		},
	})
	if err != nil {
		return protocol.Skill{}, err
	}
	return s.GetSkill(ctx, id)
}

// ToggleSkill enables or disables a skill.
func (s *Store) ToggleSkill(ctx context.Context, id string, enabled bool) (protocol.Skill, error) {
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `UPDATE skills SET enabled = ?, updated_at = ? WHERE id = ?`, Args: []any{boolToInt(enabled), timeToInt64(nowUTC()), id}},
	})
	if err != nil {
		return protocol.Skill{}, err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return protocol.Skill{}, ErrNotFound
	}
	return s.GetSkill(ctx, id)
}

// DeleteSkill removes a skill by ID.
func (s *Store) DeleteSkill(ctx context.Context, id string) error {
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `DELETE FROM skills WHERE id = ?`, Args: []any{id}},
	})
	if err != nil {
		return err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return ErrNotFound
	}
	return nil
}

func scanSkill(r []any) protocol.Skill {
	sk := protocol.Skill{
		ID:          asString(r[0]),
		Name:        asString(r[1]),
		Description: asString(r[2]),
		Scope:       asString(r[3]),
		ProjectID:   asString(r[4]),
		SourcePath:  asString(r[5]),
		AlwaysApply: asBool(r[7]),
		Enabled:     asBool(r[8]),
		Content:     asString(r[9]),
	}
	_ = unmarshalJSONString(asString(r[6]), &sk.Globs)
	return sk
}

// --- Usage Ledger ---

// UsageRecord records token and estimated cost consumption for one run/turn.
type UsageRecord struct {
	ID         string
	ThreadID   string
	RunID      string
	ProjectID  string
	ProviderID string
	ModelID    string
	Usage      protocol.TokenUsage
	RecordedAt time.Time
}

// RecordUsage inserts a row into usage_ledger.
func (s *Store) RecordUsage(ctx context.Context, rec UsageRecord) (UsageRecord, error) {
	if rec.ID == "" {
		rec.ID = "usg_" + uuid.NewString()
	}
	if rec.RecordedAt.IsZero() {
		rec.RecordedAt = nowUTC()
	}
	if rec.Usage.TotalTokens == 0 {
		rec.Usage.TotalTokens = rec.Usage.InputTokens + rec.Usage.OutputTokens + rec.Usage.CacheReadTokens + rec.Usage.CacheWriteTokens + rec.Usage.ReasoningTokens
	}
	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL: `INSERT INTO usage_ledger (
				id, thread_id, run_id, project_id, provider_id, model_id,
				input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens,
				total_tokens, estimated_cost_usd, recorded_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			Args: []any{
				rec.ID, rec.ThreadID, rec.RunID, rec.ProjectID, rec.ProviderID, rec.ModelID,
				rec.Usage.InputTokens, rec.Usage.OutputTokens, rec.Usage.CacheReadTokens, rec.Usage.CacheWriteTokens,
				rec.Usage.ReasoningTokens, rec.Usage.TotalTokens, rec.Usage.EstimatedCostUSD, timeToInt64(rec.RecordedAt),
			},
		},
	})
	return rec, err
}

// GetUsageSummary aggregates local token and cost usage across time range and optional project.
func (s *Store) GetUsageSummary(ctx context.Context, p protocol.UsageSummaryParams) (protocol.UsageSummary, error) {
	now := nowUTC()
	from := now.AddDate(0, 0, -30)
	to := now
	if p.From != nil && !p.From.IsZero() {
		from = p.From.UTC()
	}
	if p.To != nil && !p.To.IsZero() {
		to = p.To.UTC()
	}

	var where []string
	var args []any
	where = append(where, "recorded_at >= ? AND recorded_at <= ?")
	args = append(args, timeToInt64(from), timeToInt64(to))
	if p.ProjectID != "" {
		where = append(where, "project_id = ?")
		args = append(args, p.ProjectID)
	}

	rows, err := s.readQuery(ctx, `SELECT project_id, model_id, input_tokens, output_tokens, cache_read_tokens,
		reasoning_tokens, total_tokens, estimated_cost_usd, recorded_at
		FROM usage_ledger WHERE `+strings.Join(where, " AND ")+` ORDER BY recorded_at ASC`, args...)
	if err != nil {
		return protocol.UsageSummary{}, err
	}

	summary := protocol.UsageSummary{
		From: from,
		To:   to,
	}
	byDay := make(map[string]*protocol.UsageBucket)
	byModel := make(map[string]*protocol.UsageBucket)
	byProject := make(map[string]*protocol.UsageBucket)

	addBucket := func(m map[string]*protocol.UsageBucket, key string, inTok, outTok, cacheTok, reasTok, totTok int64, cost float64) {
		if key == "" {
			key = "unassigned"
		}
		b, ok := m[key]
		if !ok {
			b = &protocol.UsageBucket{Key: key, Label: key}
			m[key] = b
		}
		b.Runs++
		b.InputTokens += inTok
		b.OutputTokens += outTok
		b.CacheReadTokens += cacheTok
		b.ReasoningTokens += reasTok
		b.TotalTokens += totTok
		b.EstimatedCostUSD += cost
		if unpriced(totTok, cost) {
			b.UnpricedRuns++
		}
	}

	for _, r := range rows.Values {
		projID := asString(r[0])
		modelID := asString(r[1])
		inTok := asInt64(r[2])
		outTok := asInt64(r[3])
		cacheTok := asInt64(r[4])
		reasTok := asInt64(r[5])
		totTok := asInt64(r[6])
		cost := asFloat64(r[7])
		recAt := asTime(r[8])

		summary.TotalRuns++
		summary.InputTokens += inTok
		summary.OutputTokens += outTok
		summary.TotalTokens += totTok
		summary.EstimatedCostUSD += cost
		if unpriced(totTok, cost) {
			summary.UnpricedRuns++
		}

		dayKey := recAt.UTC().Format("2006-01-02")
		addBucket(byDay, dayKey, inTok, outTok, cacheTok, reasTok, totTok, cost)
		addBucket(byModel, modelID, inTok, outTok, cacheTok, reasTok, totTok, cost)
		addBucket(byProject, projID, inTok, outTok, cacheTok, reasTok, totTok, cost)
	}

	summary.ByDay = sortedBuckets(byDay)
	summary.ByModel = sortedBuckets(byModel)
	summary.ByProject = sortedBuckets(byProject)
	return summary, nil
}

// unpriced reports a ledger row whose provider gave no cost. The column is
// NOT NULL DEFAULT 0, so 0 with tokens means unknown rather than free.
func unpriced(totalTokens int64, cost float64) bool {
	return totalTokens > 0 && cost == 0
}

func sortedBuckets(m map[string]*protocol.UsageBucket) []protocol.UsageBucket {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]protocol.UsageBucket, 0, len(keys))
	for _, k := range keys {
		out = append(out, *m[k])
	}
	return out
}

// GetThreadUsage returns aggregated TokenUsage and runs for a specific thread.
func (s *Store) GetThreadUsage(ctx context.Context, threadID string) (protocol.UsageThreadResult, error) {
	runs, err := s.ListRuns(ctx, threadID)
	if err != nil {
		return protocol.UsageThreadResult{}, err
	}
	rows, err := s.readQuery(ctx, `SELECT
		COALESCE(SUM(input_tokens), 0),
		COALESCE(SUM(output_tokens), 0),
		COALESCE(SUM(cache_read_tokens), 0),
		COALESCE(SUM(cache_write_tokens), 0),
		COALESCE(SUM(reasoning_tokens), 0),
		COALESCE(SUM(total_tokens), 0),
		COALESCE(SUM(estimated_cost_usd), 0)
		FROM usage_ledger WHERE thread_id = ?`, threadID)
	if err != nil {
		return protocol.UsageThreadResult{}, err
	}
	var usage protocol.TokenUsage
	if len(rows.Values) > 0 {
		r := rows.Values[0]
		usage = protocol.TokenUsage{
			InputTokens:      asInt64(r[0]),
			OutputTokens:     asInt64(r[1]),
			CacheReadTokens:  asInt64(r[2]),
			CacheWriteTokens: asInt64(r[3]),
			ReasoningTokens:  asInt64(r[4]),
			TotalTokens:      asInt64(r[5]),
			EstimatedCostUSD: asFloat64(r[6]),
		}
	}
	return protocol.UsageThreadResult{
		ThreadID: threadID,
		Usage:    usage,
		Runs:     runs,
	}, nil
}

// --- Notifications ---

// CreateNotification inserts a notification into the local daemon inbox.
func (s *Store) CreateNotification(ctx context.Context, n protocol.NotificationItem) (protocol.NotificationItem, error) {
	if strings.TrimSpace(n.Title) == "" {
		return protocol.NotificationItem{}, fmt.Errorf("%w: notification title is required", ErrInvalidInput)
	}
	if n.ID == "" {
		n.ID = "ntf_" + uuid.NewString()
	}
	if n.Kind == "" {
		n.Kind = "info"
	}
	if n.CreatedAt.IsZero() {
		n.CreatedAt = nowUTC()
	}
	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL: `INSERT INTO notifications (id, kind, title, body, thread_id, issue_id, pull_id, read, created_at)
			      VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			Args: []any{n.ID, n.Kind, n.Title, n.Body, n.ThreadID, n.IssueID, n.PullID, boolToInt(n.Read), timeToInt64(n.CreatedAt)},
		},
	})
	return n, err
}

// ListNotifications returns notifications newest first alongside total unread count.
func (s *Store) ListNotifications(ctx context.Context, p protocol.SettingsNotifListParams) (protocol.SettingsNotifListResult, error) {
	limit := p.Limit
	if limit <= 0 {
		limit = 100
	}
	var res protocol.SettingsNotifListResult
	err := s.withReader(ctx, func(reader *sqlite.DB) error {
		unreadRows, err := reader.Query(ctx, `SELECT COUNT(*) FROM notifications WHERE read = 0`)
		if err != nil {
			return err
		}
		if len(unreadRows.Values) > 0 {
			res.UnreadCount = asInt(unreadRows.Values[0][0])
		}

		query := `SELECT id, kind, title, body, thread_id, issue_id, pull_id, read, created_at FROM notifications`
		if p.UnreadOnly {
			query += ` WHERE read = 0`
		}
		query += ` ORDER BY created_at DESC LIMIT ?`

		rows, err := reader.Query(ctx, query, limit)
		if err != nil {
			return err
		}
		items := make([]protocol.NotificationItem, 0, len(rows.Values))
		for _, r := range rows.Values {
			items = append(items, protocol.NotificationItem{
				ID:        asString(r[0]),
				Kind:      asString(r[1]),
				Title:     asString(r[2]),
				Body:      asString(r[3]),
				ThreadID:  asString(r[4]),
				IssueID:   asString(r[5]),
				PullID:    asString(r[6]),
				Read:      asBool(r[7]),
				CreatedAt: asTime(r[8]),
			})
		}
		res.Notifications = items
		return nil
	})
	return res, err
}

// MarkNotificationsRead marks one notification (by ID) or all notifications read.
func (s *Store) MarkNotificationsRead(ctx context.Context, p protocol.SettingsNotifMarkReadParams) error {
	if p.All || p.ID == "" {
		_, err := s.WriteTx(ctx, []sqlite.Statement{
			{SQL: `UPDATE notifications SET read = 1 WHERE read = 0`},
		})
		return err
	}
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `UPDATE notifications SET read = 1 WHERE id = ?`, Args: []any{p.ID}},
	})
	if err != nil {
		return err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return ErrNotFound
	}
	return nil
}

// --- Global Cmd+K Search ---

// SearchGlobal searches local threads, captains, issues, automations, and projects.
func (s *Store) SearchGlobal(ctx context.Context, p protocol.SearchGlobalParams) (protocol.SearchGlobalResult, error) {
	q := strings.TrimSpace(p.Query)
	if q == "" {
		return protocol.SearchGlobalResult{}, nil
	}
	limit := p.Limit
	if limit <= 0 {
		limit = 20
	}

	var res protocol.SearchGlobalResult

	thrRes, err := s.ListThreads(ctx, protocol.ThreadListParams{
		Kind:  protocol.ThreadKindThread,
		Query: q,
		Limit: limit,
	})
	if err != nil {
		return protocol.SearchGlobalResult{}, err
	}
	res.Threads = thrRes.Threads
	if remThreads, rerr := s.SearchRemoteThreadsReplica(ctx, q, protocol.ThreadKindThread, limit); rerr == nil && len(remThreads) > 0 {
		seen := make(map[string]struct{}, len(res.Threads))
		for _, th := range res.Threads {
			seen[th.ID] = struct{}{}
		}
		for _, th := range remThreads {
			if _, dup := seen[th.ID]; dup {
				continue
			}
			res.Threads = append(res.Threads, th)
			if len(res.Threads) >= limit {
				break
			}
		}
	}

	capRes, err := s.ListThreads(ctx, protocol.ThreadListParams{
		Kind:  protocol.ThreadKindCaptain,
		Query: q,
		Limit: limit,
	})
	if err != nil {
		return protocol.SearchGlobalResult{}, err
	}
	res.Captains = capRes.Threads
	if remCaps, rerr := s.SearchRemoteThreadsReplica(ctx, q, protocol.ThreadKindCaptain, limit); rerr == nil && len(remCaps) > 0 {
		seen := make(map[string]struct{}, len(res.Captains))
		for _, th := range res.Captains {
			seen[th.ID] = struct{}{}
		}
		for _, th := range remCaps {
			if _, dup := seen[th.ID]; dup {
				continue
			}
			res.Captains = append(res.Captains, th)
			if len(res.Captains) >= limit {
				break
			}
		}
	}

	issRes, err := s.ListIssues(ctx, protocol.IssueListParams{Query: q})
	if err != nil {
		return protocol.SearchGlobalResult{}, err
	}
	if len(issRes.Issues) > limit {
		issRes.Issues = issRes.Issues[:limit]
	}
	res.Issues = issRes.Issues

	like := escapeLike(q)
	autoRows, err := s.readQuery(ctx, `SELECT id, name, description, project_id, prompt, cron_expr, timezone, enabled,
		provider_id, model_id, effort, volume_id, next_run_at, last_run_at, last_run_status, created_at, updated_at, permission_mode
		FROM automations WHERE name LIKE ? ESCAPE '\' OR description LIKE ? ESCAPE '\' ORDER BY updated_at DESC LIMIT ?`, like, like, limit)
	if err != nil {
		return protocol.SearchGlobalResult{}, err
	}
	for _, r := range autoRows.Values {
		res.Automations = append(res.Automations, scanAutomation(r))
	}

	projRows, err := s.readQuery(ctx, `SELECT id, name, code, description, root_path, repo_identity, default_branch,
		icon, color, logo_path, archived_at, last_touched_at, created_at, updated_at
		FROM projects WHERE archived_at IS NULL AND (name LIKE ? ESCAPE '\' OR code LIKE ? ESCAPE '\' OR root_path LIKE ? ESCAPE '\')
		ORDER BY updated_at DESC LIMIT ?`, like, like, like, limit)
	if err != nil {
		return protocol.SearchGlobalResult{}, err
	}
	for _, r := range projRows.Values {
		res.Projects = append(res.Projects, scanProject(r))
	}

	return res, nil
}
