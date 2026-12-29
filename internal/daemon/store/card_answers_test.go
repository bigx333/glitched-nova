package store

import (
	"context"
	"testing"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

// Cards answered before answers were tracked must not all be delivered as new
// when the upgraded daemon starts.
func TestCardAnswersFromBeforeUpgradeStayQuiet(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	open := func() *Store {
		t.Helper()
		s, err := Open(ctx, Options{DataDir: dir})
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		return s
	}
	s := open()
	th, err := s.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Old"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	for _, status := range []protocol.RuntimeRequestStatus{protocol.RequestStatusResolved, protocol.RequestStatusDismissed, protocol.RequestStatusPending} {
		for _, kind := range []protocol.RuntimeRequestKind{protocol.RequestKindClarify, protocol.RequestKindEnvRequest} {
			if _, err := s.CreateRuntimeRequest(ctx, protocol.RuntimeRequest{ThreadID: th.ID, Kind: kind, Status: status, Title: "Old card", Resolution: &protocol.RuntimeRequestResolution{Decision: "confirm"}}); err != nil {
				t.Fatalf("CreateRuntimeRequest: %v", err)
			}
		}
	}
	// The database as version 16 left it.
	if _, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `DROP INDEX idx_runtime_requests_answer`},
		{SQL: `ALTER TABLE runtime_requests DROP COLUMN answer_state`},
		{SQL: `ALTER TABLE runtime_requests DROP COLUMN answer_via`},
		{SQL: `DELETE FROM schema_migrations WHERE version = 18`},
	}); err != nil {
		t.Fatalf("go back to version 16: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	s = open()
	defer s.Close()
	if err := s.RecoverAnswers(ctx); err != nil {
		t.Fatalf("RecoverAnswers: %v", err)
	}
	if threads, err := s.ThreadsOwedAnswers(ctx); err != nil || len(threads) != 0 {
		t.Errorf("old answers would start turns in %v (%v)", threads, err)
	}
	if left, err := s.UndeliveredAnswers(ctx, th.ID, ""); err != nil || len(left) != 0 {
		t.Errorf("the next turn would bring %d old answers (%v)", len(left), err)
	}
	if all, err := s.ListRuntimeRequests(ctx, protocol.RequestListParams{ThreadID: th.ID}); err != nil || len(all) != 6 {
		t.Errorf("%d cards after the upgrade, want 6 (%v)", len(all), err)
	}
}
