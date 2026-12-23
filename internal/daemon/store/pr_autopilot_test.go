package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestPRAutopilotPersistenceAndAtomicClaims(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	th, err := s.CreateThread(ctx, protocol.ThreadCreateParams{})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(100, 0).UTC()
	a, err := s.UpdatePRAutopilot(ctx, th.ID, now, func(a *protocol.PRAutopilot) error {
		a.Enabled, a.AutoReviewEnabled = true, true
		a.RepoFullName, a.PRNumber, a.HeadSHA, a.HeadBranch = "org/repo", 3, "abc", "feature"
		a.PRURL, a.ProjectID = "url", "project"
		a.NeedsUser, a.PendingWake, a.WakeGeneration = true, true, 7
		a.FeedbackCursor, a.StoppedRunID, a.AutomaticRunID = "cursor", "stopped", "run"
		a.AutomaticTurns, a.TurnsOnHead, a.TurnsHeadSHA = 4, 2, "abc"
		a.ReadinessStatus, a.ReadinessReason = protocol.PRNeedsFix, protocol.PRReview
		a.LastError, a.MergeabilityRechecks = "test", 1
		a.ReviewFindings = []protocol.PRFinding{{Path: "x", Line: 4, Body: "sample"}}
		for i := range 30 {
			a.HandledWakeKeys = append(a.HandledWakeKeys, fmt.Sprint(i))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.GetPRAutopilot(ctx, th.ID)
	if err != nil || !reflect.DeepEqual(a, got) || len(got.HandledWakeKeys) != 20 || got.HandledWakeKeys[0] != "10" {
		t.Fatalf("round trip %+v %v", got, err)
	}
	list, err := s.ListPRAutopilots(ctx, protocol.PRAutopilotListParams{ProjectID: "project", EnabledOnly: true})
	if err != nil || len(list) != 1 {
		t.Fatal(list, err)
	}
	var claims atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			_, err := s.ClaimPRReview(ctx, a, now)
			if err == nil {
				claims.Add(1)
			} else if !errors.Is(err, ErrConflict) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if claims.Load() != 1 {
		t.Fatalf("claims %d", claims.Load())
	}
	if _, err = s.ObservePRAutopilot(ctx, a, now, func(*protocol.PRAutopilot) { t.Error("stale observation applied") }); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	claim, _ := s.GetPRAutopilot(ctx, th.ID)
	if claim.ReviewStatus != protocol.ReviewRunning || claim.ReviewAttempts != 1 || claim.ReviewHeadSHA != "abc" {
		t.Fatal(claim)
	}
	if err = s.DeletePRAutopilot(ctx, th.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.GetPRAutopilot(ctx, th.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}
