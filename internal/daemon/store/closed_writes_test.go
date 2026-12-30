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
		"DeleteRemoteThreadHistoryCache":        func(ctx context.Context) error { return s.DeleteRemoteThreadHistoryCache(ctx, "host", "thr_other") },
		"ClearRemoteThreadHistoryMessages":      func(ctx context.Context) error { return s.ClearRemoteThreadHistoryMessages(ctx, "", th.ID) },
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
	closed := make(chan struct{})
	for name, write := range writes {
		started.Add(1)
		done.Go(func() {
			if err := write(context.Background()); err != nil {
				t.Errorf("%s on the open store: %v", name, err)
			}
			started.Done()
			for open := true; open; {
				select {
				case <-closed:
					open = false
				default:
				}
				if err := write(context.Background()); !errors.Is(err, ErrClosed) && (err != nil || !open) {
					t.Errorf("%s: %v, want ErrClosed", name, err)
					return
				}
			}
		})
	}
	started.Wait()
	if err := s.Close(); err != nil {
		t.Error(err)
	}
	close(closed)
	done.Wait()
}
