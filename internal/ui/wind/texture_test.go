package wind

import (
	"testing"
	"time"
)

func TestWindContinuesPastOldIdleBudget(t *testing.T) {
	tex := newTexture(42, nil)
	now := time.Unix(1_000_000, 0)

	// Step for 220s (well past the previous 180s+8s idle cutoff) with zero user input.
	for i := 0; i <= 1100; i++ {
		tex.step(now)
		now = now.Add(200 * time.Millisecond)
	}

	before := tex.windTime
	tex.step(now)
	if tex.windTime <= before {
		t.Fatalf("wind stopped advancing after 220s idle: before=%v after=%v", before, tex.windTime)
	}
	if reveal := smooth(tex.active / revealTime); reveal != 1 {
		t.Fatalf("expected full reveal after idle, got %v", reveal)
	}
}
