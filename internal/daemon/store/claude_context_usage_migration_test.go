package store

import (
	"context"
	"testing"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

// Migration 8 clears Claude context usage stored without a limit or not
// parseable, and leaves rows with a limit, other providers and empty rows
// alone. Running it again changes nothing.
func TestMigrationClearsClaudeContextUsageWithoutLimit(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	mk := func(provider string, usage *protocol.ContextUsage) string {
		t.Helper()
		thr, err := s.CreateThread(ctx, protocol.ThreadCreateParams{Title: provider, ProviderID: provider})
		if err != nil {
			t.Fatalf("CreateThread: %v", err)
		}
		if usage != nil {
			if err := s.UpdateThreadContextUsage(ctx, thr.ID, usage); err != nil {
				t.Fatalf("UpdateThreadContextUsage: %v", err)
			}
		}
		return thr.ID
	}
	inflated := mk("claude", &protocol.ContextUsage{UsedTokens: 18_600_000})
	limited := mk("claude", &protocol.ContextUsage{UsedTokens: 120_000, LimitTokens: 1_000_000, PercentUsed: 12})
	codex := mk("codex", &protocol.ContextUsage{UsedTokens: 5000})
	empty := mk("claude", nil)
	// Malformed values must not fail the migration (and so Open); they are
	// cleared.
	var malformed []string
	for _, raw := range []string{``, `not json`, `{"usedTokens":5`} {
		id := mk("claude", nil)
		if _, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE threads SET context_usage_json = ? WHERE id = ?`, Args: []any{raw, id}}}); err != nil {
			t.Fatalf("store malformed usage %q: %v", raw, err)
		}
		malformed = append(malformed, id)
	}

	rerun := func() {
		t.Helper()
		if _, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `DELETE FROM schema_migrations WHERE version = 8`}}); err != nil {
			t.Fatalf("reset migration 8: %v", err)
		}
		if err := s.migrate(ctx); err != nil {
			t.Fatalf("migrate: %v", err)
		}
	}
	for run := 0; run < 2; run++ {
		rerun()
		usage := func(id string) *protocol.ContextUsage {
			t.Helper()
			thr, err := s.GetThread(ctx, id)
			if err != nil {
				t.Fatalf("GetThread: %v", err)
			}
			return thr.ContextUsage
		}
		if cu := usage(inflated); cu != nil {
			t.Fatalf("run %d: inflated claude usage = %+v, want cleared", run, cu)
		}
		if cu := usage(limited); cu == nil || cu.LimitTokens != 1_000_000 || cu.UsedTokens != 120_000 {
			t.Fatalf("run %d: claude usage with limit = %+v, want kept", run, cu)
		}
		if cu := usage(codex); cu == nil || cu.UsedTokens != 5000 {
			t.Fatalf("run %d: codex usage = %+v, want kept", run, cu)
		}
		if cu := usage(empty); cu != nil {
			t.Fatalf("run %d: empty usage = %+v, want nil", run, cu)
		}
		for _, id := range malformed {
			rows, err := s.ReadQuery(ctx, `SELECT context_usage_json IS NULL FROM threads WHERE id = ?`, id)
			if err != nil || len(rows.Values) != 1 || asInt64(rows.Values[0][0]) != 1 {
				t.Fatalf("run %d: malformed usage on %s not cleared (rows %+v, err %v)", run, id, rows, err)
			}
		}
	}
}
