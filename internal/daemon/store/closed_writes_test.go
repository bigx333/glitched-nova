package store

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

// A request that is still running at shutdown writes to a closed store, which
// crashed the daemon (CAP-37).
func TestWritesDuringCloseReturnErrClosed(t *testing.T) {
	s, err := Open(t.Context(), Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	th := protocol.Thread{ID: "thr_remote", Title: "Remote"}
	page := protocol.MessageListResult{HighSeq: 1, Messages: []protocol.Message{{ID: "msg_1", ThreadID: th.ID, Role: protocol.RoleUser, Text: "hi", CreatedAt: time.Now()}}}
	writes := map[string]func(context.Context) error{
		"UpsertRemoteThreadReplicaMeta": func(ctx context.Context) error { return s.UpsertRemoteThreadReplicaMeta(ctx, "host", th) },
		"UpsertRemoteThreadHistoryCache": func(ctx context.Context) error {
			return s.UpsertRemoteThreadHistoryCache(ctx, "host", protocol.MessageListParams{ThreadID: th.ID}, page)
		},
		"UpsertRemoteThreadHistoryCache, unchanged": func(ctx context.Context) error {
			return s.UpsertRemoteThreadHistoryCache(ctx, "host", protocol.MessageListParams{ThreadID: th.ID, SinceSeq: 1}, protocol.MessageListResult{Unchanged: true, HighSeq: 1})
		},
		"DeleteRemoteThreadHistoryCache":        func(ctx context.Context) error { return s.DeleteRemoteThreadHistoryCache(ctx, "thr_other") },
		"ClearRemoteThreadHistoryMessages":      func(ctx context.Context) error { return s.ClearRemoteThreadHistoryMessages(ctx, th.ID) },
		"DeleteRemoteThreadHistoryCacheForHost": func(ctx context.Context) error { return s.DeleteRemoteThreadHistoryCacheForHost(ctx, "host") },
		"WriteTx": func(ctx context.Context) error {
			_, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `DELETE FROM threads WHERE id = ''`}})
			return err
		},
		"WithWriteLock": func(ctx context.Context) error {
			return s.WithWriteLock(ctx, func(w *sqlite.DB) error { _, err := w.Query(ctx, `SELECT 1`); return err })
		},
		"Commit": func(ctx context.Context) error {
			_, err := s.EventSink().Commit(ctx, CommitRequest{ProjectionStatements: []sqlite.Statement{{SQL: `DELETE FROM threads WHERE id = ''`}}})
			return err
		},
		"IncrementalVacuum": func(ctx context.Context) error { _, err := s.IncrementalVacuum(ctx, VacuumOptions{}); return err },
	}

	var started, done sync.WaitGroup
	for name, write := range writes {
		started.Add(1)
		done.Go(func() {
			first := true
			for {
				err := write(context.Background())
				if first {
					first = false
					if err != nil {
						t.Errorf("%s on the open store: %v", name, err)
					}
					started.Done()
				}
				if err != nil {
					if !errors.Is(err, ErrClosed) {
						t.Errorf("%s: %v, want ErrClosed", name, err)
					}
					return
				}
			}
		})
	}
	started.Wait()
	if err := s.Close(); err != nil {
		t.Error(err)
	}
	done.Wait()
}
