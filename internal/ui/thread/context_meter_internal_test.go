package thread

import (
	"testing"

	"glitched-nova/internal/protocol"
)

func TestContextMeterLabelUnknownLimitShowsTokensOnly(t *testing.T) {
	label, pct, known := contextMeterLabel(&protocol.ContextUsage{UsedTokens: 32500})
	if known || pct != 0 || label != "32.5k" {
		t.Fatalf("contextMeterLabel = (%q, %v, %v), want (\"32.5k\", 0, false)", label, pct, known)
	}
}

func TestContextMeterLabelKnownLimit(t *testing.T) {
	label, pct, known := contextMeterLabel(&protocol.ContextUsage{UsedTokens: 50000, LimitTokens: 200000})
	if !known || pct != 25 || label != "50.0k / 200.0k (25%)" {
		t.Fatalf("contextMeterLabel = (%q, %v, %v)", label, pct, known)
	}
}
