package store

import (
	"context"
	"testing"

	"glitched-nova/internal/protocol"
)

func TestUsageSummaryCountsUnpricedRuns(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()

	rows := []UsageRecord{
		{RunID: "r1", ProviderID: "claude", ModelID: "claude-sonnet", Usage: protocol.TokenUsage{TotalTokens: 1000, EstimatedCostUSD: 0.02}},
		{RunID: "r2", ProviderID: "codex", ModelID: "gpt-5-codex", Usage: protocol.TokenUsage{TotalTokens: 3000}},
		{RunID: "r3", ProviderID: "codex", ModelID: "gpt-5-codex", Usage: protocol.TokenUsage{TotalTokens: 2000}},
	}
	for _, r := range rows {
		if _, err := s.RecordUsage(ctx, r); err != nil {
			t.Fatalf("RecordUsage %s: %v", r.RunID, err)
		}
	}
	sum, err := s.GetUsageSummary(ctx, protocol.UsageSummaryParams{})
	if err != nil {
		t.Fatalf("GetUsageSummary: %v", err)
	}
	if sum.TotalRuns != 3 || sum.UnpricedRuns != 2 {
		t.Fatalf("summary runs=%d unpriced=%d, want 3/2", sum.TotalRuns, sum.UnpricedRuns)
	}
	for _, b := range sum.ByModel {
		want := 0
		if b.Key == "gpt-5-codex" {
			want = 2
		}
		if b.UnpricedRuns != want {
			t.Fatalf("model %s unpriced=%d, want %d", b.Key, b.UnpricedRuns, want)
		}
	}
}
