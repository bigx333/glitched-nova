package mobile

import (
	"fmt"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/pages"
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

// fillMachines gives the hub a peer, a sandbox and one that was deleted.
func fillMachines(st *state.AppState) {
	st.DaemonInfo = &protocol.DaemonInfo{Capabilities: []string{protocol.CapabilitySandboxDefaultSizes}}
	st.SandboxProviders = []protocol.SandboxProviderInfo{
		{ID: protocol.SandboxProviderBoat, Name: "boat.dev", Capabilities: protocol.SandboxCapabilities{SupportsFork: true, SupportsSnapshots: true, SupportsDesktopURL: true, SupportsBrowserURL: true}, Credentials: protocol.SandboxCredentialStatus{Configured: true, AccountEmail: "dev@example.com"}},
		{ID: protocol.SandboxProviderDocker, Name: "Docker", Description: "Containers on the hub's own Docker.", Capabilities: protocol.SandboxCapabilities{SupportsBaseURL: true}, Credentials: protocol.SandboxCredentialStatus{Configured: true, Source: "local"}},
	}
	st.SandboxProviders[0].Capabilities.Sizes = []protocol.SandboxSizeSpec{
		{ID: "small"}, {ID: "default", Default: true}, {ID: "large"}, {ID: "xlarge", Label: "XLarge (16 vCPU · 32 GB RAM)"},
	}
	st.SandboxProviders[1].Capabilities.Sizes = []protocol.SandboxSizeSpec{
		{ID: "small"}, {ID: "default", Default: true}, {ID: "large"},
	}
	st.Hosts = append(st.Hosts, protocol.Host{
		ID: "peer", Name: "Workstation under the desk", Kind: protocol.HostKindMachine, Transport: protocol.HostTransportTailscale, Status: protocol.HostStatusError,
		HTTPURL: "https://workstation-under-the-desk.tailnet-1234.ts.net:28480", Platform: "linux", Arch: "amd64", Version: "v0.9.1", LastError: "dial tcp: i/o timeout", Enabled: true,
	}, protocol.Host{
		ID: "sbx-host", Name: "review-runner-for-the-phone", Kind: protocol.HostKindSandbox, Status: protocol.HostStatusOnline, Enabled: true,
		Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: "sbx"},
	})
	st.Sandboxes = append(st.Sandboxes, protocol.SandboxInstance{ID: "sbx", ProviderID: protocol.SandboxProviderBoat, HostID: "sbx-host", Name: "review-runner-for-the-phone", Size: "large", State: "running", Platform: "linux", Arch: "amd64"})
	st.DeletedMachines = []protocol.DeletedMachine{{HostID: "gone", Name: "old-runner", ProviderID: protocol.SandboxProviderBoat, Threads: 12, DeletedAt: time.Now().Add(-72 * time.Hour)}}
	st.Touch(state.DomainData)
}

// foundPeers are what the hub finds on its Tailscale network.
func foundPeers(pg *pages.Pages) {
	ss := pg.Settings
	ss.TailscalePeers = []protocol.TailscalePeer{
		{ID: "ts-1", HostName: "build-server-in-the-basement", HTTPURL: "http://build-server-in-the-basement.tailnet-1234.ts.net:28480", OS: "linux", Online: true, NovaDetected: true, PairingMode: true, Version: "v0.9.1"},
		{ID: "ts-2", HostName: "laptop", TailscaleIPs: []string{"100.64.0.7"}, OS: "macOS", Online: true},
	}
	ss.TailscaleSelfDNS = "nova-vps.tailnet-1234.ts.net"
	ss.TailscalePairTargetID.Set("ts-1")
	ss.TailscaleScanned.Set(true)
}

// fillProjects gives the hub's first project scripts, variables and
// worktrees, and the hub sessions to import.
func fillProjects(st *state.AppState, pg *pages.Pages) (id string) {
	id = st.Projects[0].ID
	st.Projects[0].RootPath = "/home/nova/projects/a-folder-with-a-long-name/glitched-nova"
	st.Projects[0].Setup = &protocol.ProjectSetup{ProjectID: id, InstallScript: "go mod download && npm ci", RunScript: "go run ./cmd/server"}
	now := time.Now()
	ss := pg.Settings
	ss.EnvVars[id] = []protocol.EnvVar{
		{ID: "e1", Key: "DATABASE_URL", Value: "postgres://localhost:5432/glitched_nova_development?sslmode=disable"},
		{ID: "e2", Key: "STRIPE_KEY", Value: "sk-live-hidden", Secret: true},
	}
	ss.EnvVarsFetched[id] = true
	ss.Worktrees[id] = []protocol.Worktree{
		{ID: "w1", Branch: "glitched-nova/settings-like-the-desktop-on-the-phone", Path: "/home/nova/.glitched-nova/worktrees/glitched-nova/settings-like-the-desktop-on-the-phone", Dirty: true},
		{ID: "w2", Branch: "old-branch", Path: "/home/nova/.glitched-nova/worktrees/glitched-nova/old-branch", ArchivedAt: &now},
	}
	ss.WorktreesFetched[id], ss.WorktreesLoading[id] = true, true
	ss.ImportScanned = true
	ss.ImportCandidates = []protocol.ImportCandidate{
		{ID: "i1", Source: "claude", Title: "Fix the flaky reconnect test on the build server", SourcePath: "/home/nova/.claude/projects/-home-nova-glitched-nova/0b7c9a52.jsonl", MessageCount: 184, UpdatedAt: now.Add(-26 * time.Hour)},
		{ID: "i2", Source: "codex", Title: "Rename a flag", SourcePath: "/home/nova/.codex/sessions/2026/12/a1.jsonl", MessageCount: 12, UpdatedAt: now.Add(-90 * time.Hour), AlreadyImport: true},
	}
	st.Touch(state.DomainData)
	return id
}
