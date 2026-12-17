package thread

import (
	"math"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestFilamentSpeedByEffort(t *testing.T) {
	now := time.Unix(100, 0)
	var previous float64
	for _, id := range []protocol.ReasoningEffort{
		protocol.EffortInstant, protocol.EffortMinimal, protocol.EffortLow, protocol.EffortMedium,
		protocol.EffortHigh, protocol.EffortXHigh, protocol.EffortMax,
	} {
		var flow effortFlowState
		flow.step(now, id)
		flow.step(now.Add(time.Second/60), id)
		if flow.phase <= previous {
			t.Fatalf("motion at %s should advance faster than the preceding level: %v <= %v", id, flow.phase, previous)
		}
		previous = flow.phase
	}
}

func TestFilamentChangesSpeedWithoutRestarting(t *testing.T) {
	now := time.Unix(100, 0)
	var flow effortFlowState
	flow.step(now, protocol.EffortLow)
	now = now.Add(40 * time.Millisecond)
	flow.step(now, protocol.EffortLow)
	start := flow
	flow.step(now, protocol.EffortMax)
	if flow != start {
		t.Fatal("selecting Max moved the filament before time advanced")
	}
	// The same elapsed time produces the same motion at different frame rates.
	split := flow
	split.step(now.Add(20*time.Millisecond), protocol.EffortMax)
	now = now.Add(40 * time.Millisecond)
	split.step(now, protocol.EffortMax)
	flow.step(now, protocol.EffortMax)
	if math.Abs(split.phase-flow.phase) > 1e-9 || flow.rate <= start.rate || flow.rate >= effortFlowSpeed(protocol.EffortMax) {
		t.Fatalf("expected smooth, frame-independent acceleration, got %+v and %+v", flow, split)
	}
	before := flow.phase
	flow.step(now.Add(time.Hour), protocol.EffortMax)
	if advance := flow.phase - before; advance <= 0 || advance > .18 {
		t.Fatalf("unexpected jump after resuming: %v", advance)
	}
}
