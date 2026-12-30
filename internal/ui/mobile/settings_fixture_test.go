package mobile

import (
	"fmt"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func ptr[T any](v T) *T { return &v }

// fillSettings gives the hub everything that the settings show.
func fillSettings(st *state.AppState) {
	st.SetProviders(galProviders())
	st.IssueStates = phoneIssueStates()
	now := time.Now()
	in := func(d time.Duration) *int64 { return ptr(now.Add(d).UnixMilli()) }
	const claude, codex = protocol.PoolProviderClaude, protocol.PoolProviderCodex
	st.SetPoolStatus(&protocol.PoolStatus{
		Route: "local", Accepting: true, EnabledAccountCount: 2,
		Routing: protocol.PoolAvailability{Claude: true},
		Config:  protocol.DefaultPoolConfig(),
		Parent:  &protocol.PoolParentStatus{BaseURL: "http://studio.tailnet.example:3773/pool", Mode: protocol.PoolParentProxy, Availability: protocol.PoolAvailability{Claude: true}},
		Hosts:   []protocol.PoolHubTokenSummary{{HostID: "host-lap", HostName: "Laptop in the living room", MintedAt: now.Add(-48 * time.Hour).UnixMilli()}},
		Accounts: []protocol.PoolAccountSummary{
			{
				PoolAccount: protocol.PoolAccount{ID: "work", Provider: claude, Kind: protocol.PoolAccountKindOAuth, Label: "Work", Email: "firstname.lastname@engineering.example.com", SubscriptionType: "max", Enabled: true},
				PoolQuotaState: protocol.PoolQuotaState{
					FiveHourUtilization: ptr(0.42), FiveHourResetAt: in(135 * time.Minute),
					SevenDayUtilization: ptr(0.61), SevenDayResetAt: in(96 * time.Hour),
				},
				Status: protocol.PoolStatusReady,
			},
			{
				PoolAccount:    protocol.PoolAccount{ID: "side", Provider: claude, Kind: protocol.PoolAccountKindOAuth, Label: "Side", SubscriptionType: "pro", Enabled: true, Priority: 1},
				PoolQuotaState: protocol.PoolQuotaState{FiveHourUtilization: ptr(1.0), FiveHourResetAt: in(90 * time.Minute)},
				Status:         protocol.PoolStatusExhausted,
			},
			{
				PoolAccount: protocol.PoolAccount{ID: "ci", Provider: claude, Kind: protocol.PoolAccountKindAPIKey, Label: "CI key", Priority: 2},
				Status:      protocol.PoolStatusDisabled,
			},
			{
				PoolAccount: protocol.PoolAccount{ID: "cdx", Provider: codex, Kind: protocol.PoolAccountKindOAuth, Label: "Codex Plus", SubscriptionType: "plus", Enabled: true},
				Status:      protocol.PoolStatusError, Error: "The refresh token was revoked.",
			},
		},
	})
	sum := &protocol.UsageSummary{TotalRuns: 412, TotalTokens: 18_420_000, InputTokens: 16_900_000, OutputTokens: 1_520_000, EstimatedCostUSD: 214.37, UnpricedRuns: 38}
	for i := range 30 {
		day := now.AddDate(0, 0, i-29)
		n := int64(200_000 + (i*i*37%11)*90_000)
		sum.ByDay = append(sum.ByDay, protocol.UsageBucket{Key: day.Format(time.DateOnly), Label: day.Format("Jan 2"), Runs: 6 + i*7%13, TotalTokens: n, EstimatedCostUSD: float64(n) / 90_000})
	}
	for i, m := range []string{"Claude Opus 5.6", "Claude Sonnet 5.6", "GPT-6.2 Sol", "A model with quite a long name, preview of December"} {
		b := protocol.UsageBucket{Key: fmt.Sprint("m", i), Label: m, Runs: 200 - 40*i, TotalTokens: int64(9_000_000 - 2_000_000*i), EstimatedCostUSD: 120 - 30*float64(i)}
		if i == 2 {
			b.UnpricedRuns = b.Runs
		}
		sum.ByModel = append(sum.ByModel, b)
	}
	st.Usage = sum
	st.CLIUpdates = []protocol.CLIUpdateStatus{{Provider: "claude", Installed: "2.1.0", Latest: "2.2.0", Available: true, Checked: now}}
	st.Touch(state.DomainData)
}
