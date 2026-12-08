package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

const (
	settingKeyPoolConfig = "pool.config"
	// poolLastUsedPersistMS throttles last-used writes for an account that
	// keeps serving the same host.
	poolLastUsedPersistMS = int64(60 * 1000)
)

const poolAccountColumns = `id, provider, kind, label, email, account_uuid, codex_account_id,
	subscription_type, rate_limit_tier, enabled, priority, created_at, last_used_at, last_used_host_id`

const poolQuotaColumns = `account_id, five_hour_utilization, five_hour_reset_at, five_hour_status,
	seven_day_utilization, seven_day_reset_at, seven_day_status, representative_claim,
	family_weekly_json, limit_windows_json, observed_at, held_until, error`

func poolRoutingSettingKey(p protocol.PoolProvider) string {
	return "pool.routing." + string(p)
}

// --- Accounts ---

// ListPoolAccounts returns every pooled account ordered by provider, priority,
// then creation time.
func (s *Store) ListPoolAccounts(ctx context.Context) ([]protocol.PoolAccount, error) {
	rows, err := s.readQuery(ctx, `SELECT `+poolAccountColumns+` FROM pool_accounts
		ORDER BY provider, priority, created_at, id`)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.PoolAccount, 0, len(rows.Values))
	for _, row := range rows.Values {
		out = append(out, scanPoolAccount(row))
	}
	return out, nil
}

// GetPoolAccount returns one account or ErrNotFound.
func (s *Store) GetPoolAccount(ctx context.Context, id string) (protocol.PoolAccount, error) {
	rows, err := s.readQuery(ctx, `SELECT `+poolAccountColumns+` FROM pool_accounts WHERE id = ?`, id)
	if err != nil {
		return protocol.PoolAccount{}, err
	}
	if len(rows.Values) == 0 {
		return protocol.PoolAccount{}, ErrNotFound
	}
	return scanPoolAccount(rows.Values[0]), nil
}

// InsertPoolAccount stores a new account. An empty ID gets a UUID and a zero
// CreatedAt gets the current time.
func (s *Store) InsertPoolAccount(ctx context.Context, a protocol.PoolAccount) (protocol.PoolAccount, error) {
	if !a.Provider.Valid() {
		return protocol.PoolAccount{}, fmt.Errorf("%w: invalid pool provider %q", ErrInvalidInput, a.Provider)
	}
	if !a.Kind.Valid() {
		return protocol.PoolAccount{}, fmt.Errorf("%w: invalid pool account kind %q", ErrInvalidInput, a.Kind)
	}
	if strings.TrimSpace(a.Label) == "" {
		return protocol.PoolAccount{}, fmt.Errorf("%w: pool account label is required", ErrInvalidInput)
	}
	if a.ID == "" {
		a.ID = uuid.NewString()
	}
	if a.CreatedAt == 0 {
		a.CreatedAt = time.Now().UnixMilli()
	}
	_, err := s.WriteTx(ctx, []sqlite.Statement{{
		SQL: `INSERT INTO pool_accounts (` + poolAccountColumns + `)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		Args: []any{
			a.ID, string(a.Provider), string(a.Kind), a.Label, nullString(a.Email), nullString(a.AccountUUID),
			nullString(a.CodexAccountID), nullString(a.SubscriptionType), nullString(a.RateLimitTier),
			boolToInt(a.Enabled), int64(a.Priority), a.CreatedAt, nullInt64(a.LastUsedAt), nullString(a.LastUsedHostID),
		},
	}})
	if err != nil {
		return protocol.PoolAccount{}, err
	}
	return a, nil
}

// DeletePoolAccount removes an account with its quota, affinity bindings,
// and active-cursor entries. It reports false when no such account existed.
func (s *Store) DeletePoolAccount(ctx context.Context, id string) (bool, error) {
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `DELETE FROM pool_quotas WHERE account_id = ?`, Args: []any{id}},
		{SQL: `DELETE FROM pool_affinity WHERE account_id = ?`, Args: []any{id}},
		{SQL: `DELETE FROM pool_active_account WHERE account_id = ?`, Args: []any{id}},
		{SQL: `DELETE FROM pool_accounts WHERE id = ?`, Args: []any{id}},
	})
	if err != nil {
		return false, err
	}
	return results[len(results)-1].Changes > 0, nil
}

func (s *Store) SetPoolAccountEnabled(ctx context.Context, id string, enabled bool) (protocol.PoolAccount, error) {
	return s.updatePoolAccount(ctx, id, `enabled = ?`, boolToInt(enabled))
}

func (s *Store) SetPoolAccountPriority(ctx context.Context, id string, priority int) (protocol.PoolAccount, error) {
	return s.updatePoolAccount(ctx, id, `priority = ?`, int64(priority))
}

func (s *Store) SetPoolAccountSubscriptionType(ctx context.Context, id, subscriptionType string) (protocol.PoolAccount, error) {
	return s.updatePoolAccount(ctx, id, `subscription_type = ?`, nullString(subscriptionType))
}

func (s *Store) SetPoolAccountUUID(ctx context.Context, id, accountUUID string) (protocol.PoolAccount, error) {
	return s.updatePoolAccount(ctx, id, `account_uuid = ?`, nullString(accountUUID))
}

// updatePoolAccount applies one SET clause and returns the updated row, or
// ErrNotFound.
func (s *Store) updatePoolAccount(ctx context.Context, id, set string, value any) (protocol.PoolAccount, error) {
	var out protocol.PoolAccount
	err := s.WithWriteLock(ctx, func(w *sqlite.DB) error {
		res, err := w.Execute(ctx, `UPDATE pool_accounts SET `+set+` WHERE id = ?`, value, id)
		if err != nil {
			return err
		}
		if res.Changes == 0 {
			return ErrNotFound
		}
		rows, err := w.Query(ctx, `SELECT `+poolAccountColumns+` FROM pool_accounts WHERE id = ?`, id)
		if err != nil {
			return err
		}
		out = scanPoolAccount(rows.Values[0])
		return nil
	})
	return out, err
}

// RecordPoolAccountUsed stamps the account as used by hostID at usedAt
// (epoch ms). It skips the write while the same host keeps using the account
// within a minute, and reports whether it wrote. A missing account reports
// false.
func (s *Store) RecordPoolAccountUsed(ctx context.Context, id string, usedAt int64, hostID string) (bool, error) {
	results, err := s.WriteTx(ctx, []sqlite.Statement{{
		SQL: `UPDATE pool_accounts SET last_used_at = ?, last_used_host_id = ?
			WHERE id = ? AND (last_used_at IS NULL OR last_used_host_id IS NOT ? OR ? - last_used_at >= ?)`,
		Args: []any{usedAt, nullString(hostID), id, nullString(hostID), usedAt, poolLastUsedPersistMS},
	}})
	if err != nil {
		return false, err
	}
	return results[0].Changes > 0, nil
}

// ReorderPoolAccounts sets the priorities of provider's accounts to 1..N in
// the order of accountIDs. accountIDs must name every account of that
// provider exactly once.
func (s *Store) ReorderPoolAccounts(ctx context.Context, provider protocol.PoolProvider, accountIDs []string) error {
	if !provider.Valid() {
		return fmt.Errorf("%w: invalid pool provider %q", ErrInvalidInput, provider)
	}
	return s.WithWriteLock(ctx, func(w *sqlite.DB) error {
		rows, err := w.Query(ctx, `SELECT id FROM pool_accounts WHERE provider = ?`, string(provider))
		if err != nil {
			return err
		}
		current := make(map[string]bool, len(rows.Values))
		for _, row := range rows.Values {
			current[asString(row[0])] = true
		}
		seen := make(map[string]bool, len(accountIDs))
		for _, id := range accountIDs {
			if !current[id] || seen[id] {
				return fmt.Errorf("%w: include every %s account exactly once", ErrInvalidInput, provider)
			}
			seen[id] = true
		}
		if len(seen) != len(current) {
			return fmt.Errorf("%w: include every %s account exactly once", ErrInvalidInput, provider)
		}
		stmts := make([]sqlite.Statement, 0, len(accountIDs))
		for i, id := range accountIDs {
			stmts = append(stmts, sqlite.Statement{
				SQL:  `UPDATE pool_accounts SET priority = ? WHERE id = ?`,
				Args: []any{int64(i + 1), id},
			})
		}
		_, err = w.Transaction(ctx, stmts)
		return err
	})
}

func scanPoolAccount(row []any) protocol.PoolAccount {
	return protocol.PoolAccount{
		ID:               asString(row[0]),
		Provider:         protocol.PoolProvider(asString(row[1])),
		Kind:             protocol.PoolAccountKind(asString(row[2])),
		Label:            asString(row[3]),
		Email:            asString(row[4]),
		AccountUUID:      asString(row[5]),
		CodexAccountID:   asString(row[6]),
		SubscriptionType: asString(row[7]),
		RateLimitTier:    asString(row[8]),
		Enabled:          asBool(row[9]),
		Priority:         asInt(row[10]),
		CreatedAt:        asInt64(row[11]),
		LastUsedAt:       asInt64Ptr(row[12]),
		LastUsedHostID:   asString(row[13]),
	}
}

// --- Quotas ---

// GetPoolQuota returns the stored quota, or an empty quota for accountID
// when none has been observed.
func (s *Store) GetPoolQuota(ctx context.Context, accountID string) (protocol.PoolQuota, error) {
	rows, err := s.readQuery(ctx, `SELECT `+poolQuotaColumns+` FROM pool_quotas WHERE account_id = ?`, accountID)
	if err != nil {
		return protocol.PoolQuota{}, err
	}
	if len(rows.Values) == 0 {
		return emptyPoolQuota(accountID), nil
	}
	return scanPoolQuota(rows.Values[0])
}

// ListPoolQuotas returns every stored quota keyed by account ID.
func (s *Store) ListPoolQuotas(ctx context.Context) (map[string]protocol.PoolQuota, error) {
	rows, err := s.readQuery(ctx, `SELECT `+poolQuotaColumns+` FROM pool_quotas`)
	if err != nil {
		return nil, err
	}
	out := make(map[string]protocol.PoolQuota, len(rows.Values))
	for _, row := range rows.Values {
		q, err := scanPoolQuota(row)
		if err != nil {
			return nil, err
		}
		out[q.AccountID] = q
	}
	return out, nil
}

// UpsertPoolQuota replaces the stored quota for q.AccountID.
func (s *Store) UpsertPoolQuota(ctx context.Context, q protocol.PoolQuota) error {
	if q.AccountID == "" {
		return fmt.Errorf("%w: pool quota account id is required", ErrInvalidInput)
	}
	if q.LimitWindows == nil {
		q.LimitWindows = []protocol.PoolLimitWindow{}
	}
	familyJSON, err := json.Marshal(q.FamilyWeekly)
	if err != nil {
		return err
	}
	windowsJSON, err := json.Marshal(q.LimitWindows)
	if err != nil {
		return err
	}
	_, err = s.WriteTx(ctx, []sqlite.Statement{{
		SQL: `INSERT INTO pool_quotas (` + poolQuotaColumns + `)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(account_id) DO UPDATE SET
				five_hour_utilization = excluded.five_hour_utilization,
				five_hour_reset_at = excluded.five_hour_reset_at,
				five_hour_status = excluded.five_hour_status,
				seven_day_utilization = excluded.seven_day_utilization,
				seven_day_reset_at = excluded.seven_day_reset_at,
				seven_day_status = excluded.seven_day_status,
				representative_claim = excluded.representative_claim,
				family_weekly_json = excluded.family_weekly_json,
				limit_windows_json = excluded.limit_windows_json,
				observed_at = excluded.observed_at,
				held_until = excluded.held_until,
				error = excluded.error`,
		Args: []any{
			q.AccountID,
			nullFloat64(q.FiveHourUtilization), nullInt64(q.FiveHourResetAt), nullString(q.FiveHourStatus),
			nullFloat64(q.SevenDayUtilization), nullInt64(q.SevenDayResetAt), nullString(q.SevenDayStatus),
			nullString(q.RepresentativeClaim), string(familyJSON), string(windowsJSON),
			nullInt64(q.ObservedAt), nullInt64(q.HeldUntil), nullString(q.Error),
		},
	}})
	return err
}

func (s *Store) DeletePoolQuota(ctx context.Context, accountID string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `DELETE FROM pool_quotas WHERE account_id = ?`, Args: []any{accountID}},
	})
	return err
}

func emptyPoolQuota(accountID string) protocol.PoolQuota {
	return protocol.PoolQuota{
		AccountID:      accountID,
		PoolQuotaState: protocol.PoolQuotaState{LimitWindows: []protocol.PoolLimitWindow{}},
	}
}

func scanPoolQuota(row []any) (protocol.PoolQuota, error) {
	q := emptyPoolQuota(asString(row[0]))
	q.FiveHourUtilization = asFloat64Ptr(row[1])
	q.FiveHourResetAt = asInt64Ptr(row[2])
	q.FiveHourStatus = asString(row[3])
	q.SevenDayUtilization = asFloat64Ptr(row[4])
	q.SevenDayResetAt = asInt64Ptr(row[5])
	q.SevenDayStatus = asString(row[6])
	q.RepresentativeClaim = asString(row[7])
	if err := json.Unmarshal([]byte(asString(row[8])), &q.FamilyWeekly); err != nil {
		return protocol.PoolQuota{}, fmt.Errorf("store: decode pool quota %s family_weekly_json: %w", q.AccountID, err)
	}
	if err := json.Unmarshal([]byte(asString(row[9])), &q.LimitWindows); err != nil {
		return protocol.PoolQuota{}, fmt.Errorf("store: decode pool quota %s limit_windows_json: %w", q.AccountID, err)
	}
	if q.LimitWindows == nil {
		q.LimitWindows = []protocol.PoolLimitWindow{}
	}
	q.ObservedAt = asInt64Ptr(row[10])
	q.HeldUntil = asInt64Ptr(row[11])
	q.Error = asString(row[12])
	return q, nil
}

// --- Affinity and active-account cursor ---

// PoolAffinityBinding pins a conversation's affinity key to the account that
// last served it, so prompt caches stay warm.
type PoolAffinityBinding struct {
	Key        string
	AccountID  string
	LastUsedAt int64
}

// LoadPoolAffinityBindings deletes bindings last used at or before sinceMS,
// keeps only the newest limit bindings, and returns the survivors oldest
// first.
func (s *Store) LoadPoolAffinityBindings(ctx context.Context, sinceMS int64, limit int) ([]PoolAffinityBinding, error) {
	var out []PoolAffinityBinding
	err := s.WithWriteLock(ctx, func(w *sqlite.DB) error {
		if _, err := w.Transaction(ctx, []sqlite.Statement{
			{SQL: `DELETE FROM pool_affinity WHERE last_used_at <= ?`, Args: []any{sinceMS}},
			{SQL: `DELETE FROM pool_affinity WHERE affinity_key NOT IN (
				SELECT affinity_key FROM pool_affinity ORDER BY last_used_at DESC, rowid DESC LIMIT ?)`,
				Args: []any{int64(limit)}},
		}); err != nil {
			return err
		}
		rows, err := w.Query(ctx, `SELECT affinity_key, account_id, last_used_at FROM pool_affinity
			ORDER BY last_used_at, rowid`)
		if err != nil {
			return err
		}
		out = make([]PoolAffinityBinding, 0, len(rows.Values))
		for _, row := range rows.Values {
			out = append(out, PoolAffinityBinding{
				Key:        asString(row[0]),
				AccountID:  asString(row[1]),
				LastUsedAt: asInt64(row[2]),
			})
		}
		return nil
	})
	return out, err
}

func (s *Store) UpsertPoolAffinityBinding(ctx context.Context, key, accountID string, lastUsedAt int64) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{
		SQL: `INSERT INTO pool_affinity (affinity_key, account_id, last_used_at) VALUES (?, ?, ?)
			ON CONFLICT(affinity_key) DO UPDATE SET account_id = excluded.account_id, last_used_at = excluded.last_used_at`,
		Args: []any{key, accountID, lastUsedAt},
	}})
	return err
}

func (s *Store) DeletePoolAffinityBinding(ctx context.Context, key string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `DELETE FROM pool_affinity WHERE affinity_key = ?`, Args: []any{key}},
	})
	return err
}

// LoadPoolActiveAccounts returns the account each provider last routed to.
func (s *Store) LoadPoolActiveAccounts(ctx context.Context) (map[protocol.PoolProvider]string, error) {
	rows, err := s.readQuery(ctx, `SELECT provider, account_id FROM pool_active_account`)
	if err != nil {
		return nil, err
	}
	out := make(map[protocol.PoolProvider]string, len(rows.Values))
	for _, row := range rows.Values {
		if p := protocol.PoolProvider(asString(row[0])); p.Valid() {
			out[p] = asString(row[1])
		}
	}
	return out, nil
}

func (s *Store) UpsertPoolActiveAccount(ctx context.Context, provider protocol.PoolProvider, accountID string) error {
	if !provider.Valid() {
		return fmt.Errorf("%w: invalid pool provider %q", ErrInvalidInput, provider)
	}
	_, err := s.WriteTx(ctx, []sqlite.Statement{{
		SQL: `INSERT INTO pool_active_account (provider, account_id) VALUES (?, ?)
			ON CONFLICT(provider) DO UPDATE SET account_id = excluded.account_id`,
		Args: []any{string(provider), accountID},
	}})
	return err
}

// --- Thread bypass ---

func (s *Store) IsPoolThreadBypassed(ctx context.Context, threadID string) (bool, error) {
	rows, err := s.readQuery(ctx, `SELECT 1 FROM pool_thread_bypass WHERE thread_id = ?`, threadID)
	if err != nil {
		return false, err
	}
	return len(rows.Values) > 0, nil
}

// SetPoolThreadBypass makes threadID skip the pool (bypassed) or use it again.
func (s *Store) SetPoolThreadBypass(ctx context.Context, threadID string, bypassed bool) error {
	if strings.TrimSpace(threadID) == "" {
		return fmt.Errorf("%w: thread id is required", ErrInvalidInput)
	}
	stmt := sqlite.Statement{SQL: `DELETE FROM pool_thread_bypass WHERE thread_id = ?`, Args: []any{threadID}}
	if bypassed {
		stmt = sqlite.Statement{
			SQL:  `INSERT INTO pool_thread_bypass (thread_id, created_at) VALUES (?, ?) ON CONFLICT(thread_id) DO NOTHING`,
			Args: []any{threadID, time.Now().UnixMilli()},
		}
	}
	_, err := s.WriteTx(ctx, []sqlite.Statement{stmt})
	return err
}

// --- Config and provider routing toggles ---

// GetPoolConfig returns the stored config over the defaults.
func (s *Store) GetPoolConfig(ctx context.Context) (protocol.PoolConfig, error) {
	raw, err := s.GetSettingRaw(ctx, settingKeyPoolConfig)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return protocol.PoolConfig{}, err
	}
	return decodePoolConfig(raw)
}

// UpdatePoolConfig applies u to the stored config, validates the result,
// and stores it.
func (s *Store) UpdatePoolConfig(ctx context.Context, u protocol.PoolConfigUpdate) (protocol.PoolConfig, error) {
	var next protocol.PoolConfig
	err := s.WithWriteLock(ctx, func(w *sqlite.DB) error {
		rows, err := w.Query(ctx, `SELECT value_json FROM settings WHERE key = ?`, settingKeyPoolConfig)
		if err != nil {
			return err
		}
		var raw []byte
		if len(rows.Values) > 0 {
			raw = []byte(asString(rows.Values[0][0]))
		}
		current, err := decodePoolConfig(raw)
		if err != nil {
			return err
		}
		next = current.Apply(u)
		if err := next.Validate(); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidInput, err)
		}
		value, err := json.Marshal(next)
		if err != nil {
			return err
		}
		_, err = w.Execute(ctx, `INSERT INTO settings (key, value_json, updated_at) VALUES (?, ?, ?)
			ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
			settingKeyPoolConfig, string(value), timeToInt64(nowUTC()))
		return err
	})
	if err != nil {
		return protocol.PoolConfig{}, err
	}
	return next, nil
}

// decodePoolConfig parses a stored config over the defaults; nil raw means
// none is stored.
func decodePoolConfig(raw []byte) (protocol.PoolConfig, error) {
	cfg := protocol.DefaultPoolConfig()
	if raw == nil {
		return cfg, nil
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return protocol.PoolConfig{}, fmt.Errorf("store: decode pool config: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return protocol.PoolConfig{}, fmt.Errorf("store: stored pool config: %w", err)
	}
	return cfg, nil
}

// IsPoolProviderRoutingEnabled reports whether provider routes through the
// pool. It is on until explicitly turned off.
func (s *Store) IsPoolProviderRoutingEnabled(ctx context.Context, provider protocol.PoolProvider) (bool, error) {
	if !provider.Valid() {
		return false, fmt.Errorf("%w: invalid pool provider %q", ErrInvalidInput, provider)
	}
	raw, err := s.GetSettingRaw(ctx, poolRoutingSettingKey(provider))
	if errors.Is(err, ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	var enabled bool
	if err := json.Unmarshal(raw, &enabled); err != nil {
		return false, fmt.Errorf("store: decode %s routing toggle: %w", provider, err)
	}
	return enabled, nil
}

func (s *Store) SetPoolProviderRoutingEnabled(ctx context.Context, provider protocol.PoolProvider, enabled bool) error {
	if !provider.Valid() {
		return fmt.Errorf("%w: invalid pool provider %q", ErrInvalidInput, provider)
	}
	value, _ := json.Marshal(enabled)
	return s.SetSettingRaw(ctx, poolRoutingSettingKey(provider), value)
}

// --- Nullable scalar helpers ---

func nullInt64(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

func nullFloat64(v *float64) any {
	if v == nil {
		return nil
	}
	return *v
}

func asInt64Ptr(v any) *int64 {
	if v == nil {
		return nil
	}
	n := asInt64(v)
	return &n
}

func asFloat64Ptr(v any) *float64 {
	if v == nil {
		return nil
	}
	f := asFloat64(v)
	return &f
}
