package orchestrator

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// After a restart the thread says why its turn ended, waits for nobody, and
// doesn't go on by itself.
func TestRestartCutsRunOff(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		asks  bool
		stop  func(t *testing.T, r *cardRig)
		isCut bool
	}{
		{"ended", false, func(t *testing.T, r *cardRig) { _ = r.eng.Shutdown(ctx) }, true},
		{"ended while it asked", true, func(t *testing.T, r *cardRig) { _ = r.eng.Shutdown(ctx) }, true},
		{"stopped by the user before", false, func(t *testing.T, r *cardRig) {
			if err := r.eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: r.th.ID}); err != nil {
				t.Fatal(err)
			}
			r.waitIdle()
			_ = r.eng.Shutdown(ctx)
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := provider.MockTurnScript{WaitUntilStopped: true}
			if tc.asks {
				script = heldTurn()
			}
			r := newCardRig(t, false, script)
			r.start()
			if tc.asks {
				r.waitHeld()
			}
			tc.stop(t, r)
			r.mock = provider.NewMockAdapter()
			r.eng = newCardEngine(t, r.st, r.mock)
			if _, err := r.eng.RecoverOnBoot(ctx); err != nil {
				t.Fatal(err)
			}
			r.eng.StartEffectWorkers(ctx)
			th, err := r.st.GetThread(ctx, r.th.ID)
			if err != nil {
				t.Fatal(err)
			}
			if th.LastRunCutOff != tc.isCut || th.NeedsAttention || th.Status != protocol.ThreadStatusIdle {
				t.Errorf("cut off %v (%s), needs you %v, %s", th.LastRunCutOff, th.LastRunStatus, th.NeedsAttention, th.Status)
			}
			time.Sleep(100 * time.Millisecond)
			if turns, _ := r.received(); len(turns) != 0 {
				t.Errorf("it went on by itself: %q", turns)
			}
		})
	}
}

// A daemon that was killed left all as it was in the middle of the run.
func TestRecoverOnBootClearsLeftAttention(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	thread := func(title string, kind protocol.RuntimeRequestKind) protocol.Thread {
		th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: title})
		if err != nil {
			t.Fatal(err)
		}
		run, err := st.CreateRun(ctx, protocol.Run{ThreadID: th.ID, Ordinal: 1, ProviderID: provider.MockDriverID, ModelID: "mock-fast", Status: protocol.RunStatusRunning, StartedAt: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.UpdateThreadRuntimeState(ctx, th.ID, protocol.ThreadStatusWaiting, run.ID, true); err != nil {
			t.Fatal(err)
		}
		if kind != "" {
			if _, err := st.CreateRuntimeRequest(ctx, protocol.RuntimeRequest{ID: title, ThreadID: th.ID, RunID: run.ID, Kind: kind, Status: protocol.RequestStatusPending, CreatedAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
		}
		return th
	}
	permission, clarify, pilot := thread("permission", protocol.RequestKindPermission), thread("clarify", protocol.RequestKindClarify), thread("autopilot", "")
	if _, err := st.UpdatePRAutopilot(ctx, pilot.ID, time.Now(), func(a *protocol.PRAutopilot) error {
		a.NeedsUser, a.PRNumber, a.RepoFullName = true, 1, "o/r"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	eng := newCardEngine(t, st, provider.NewMockAdapter())
	if _, err := eng.RecoverOnBoot(ctx); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		th   protocol.Thread
		want bool
	}{{permission, false}, {clarify, true}, {pilot, true}} {
		th, err := st.GetThread(ctx, tc.th.ID)
		if err != nil || th.NeedsAttention != tc.want || !th.LastRunCutOff {
			t.Errorf("%s: needs you %v, want %v, cut off %v, %v", tc.th.Title, th.NeedsAttention, tc.want, th.LastRunCutOff, err)
		}
	}
}
