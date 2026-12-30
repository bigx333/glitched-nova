package mobile

import (
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// Thread IDs the gallery scenes open.
const (
	galChat     = "th-gal-chat"
	galWorking  = "th-gal-working"
	galPerm     = "th-gal-perm"
	galClarify  = "th-gal-clarify"
	galEnv      = "th-gal-env"
	galFailed   = "th-gal-failed"
	galUnread   = "th-gal-unread"
	galCaptain  = "cap-gal-release"
	galCapError = "cap-gal-deploy"
)

const galHubAddr = "https://nova-vps.tailnet:3773"

func galHub() state.HubProfileView {
	return state.HubProfileView{
		ID:       "hub-gal-vps",
		Name:     "Nova VPS",
		Kind:     "remote",
		Address:  galHubAddr,
		Hostname: "nova-vps",
		Platform: "linux",
		Arch:     "amd64",
		Version:  "0.10.0",
		Active:   true,
	}
}

func galSavedHubs() []state.HubProfileView {
	return []state.HubProfileView{
		galHub(),
		{ID: "hub-gal-mac", Name: "Studio Mac", Kind: "remote", Address: "https://studio.tailnet:3773", Hostname: "studio", Platform: "darwin", Arch: "arm64"},
	}
}

func galProjects() []protocol.Project {
	return []protocol.Project{
		{ID: "proj-nova", Name: "glitched-nova", RootPath: "/srv/repos/glitched-nova", RepoIdentity: "https://github.com/acme/glitched-nova.git", DefaultBranch: "main"},
		{ID: "proj-hub", Name: "nova-hub", RootPath: "/srv/repos/nova-hub", RepoIdentity: "https://github.com/acme/nova-hub.git", DefaultBranch: "main"},
		{ID: "proj-docs", Name: "nova-docs", RootPath: "/srv/repos/nova-docs", RepoIdentity: "https://github.com/acme/nova-docs.git", DefaultBranch: "main"},
		{ID: "proj-site", Name: "marketing-site", HostID: "host-gal-gpu", RootPath: "/home/dev/marketing-site", DefaultBranch: "main"},
	}
}

func galProviders() []protocol.ProviderInfo {
	speeds := []protocol.ModelSpeed{protocol.ModelSpeedFast, protocol.ModelSpeedUltrafast}
	return []protocol.ProviderInfo{
		{
			ID: "claude", Name: "Claude Code", Available: true, Authenticated: true, Version: "1.5.0", DefaultModel: "claude-opus-4-6",
			Models: []protocol.ModelInfo{
				{ID: "claude-opus-4-6", ProviderID: "claude", Name: "Claude Opus 4.6", Enabled: true, SupportsEffort: true, Speeds: speeds, Favorite: true},
				{ID: "claude-sonnet-4-5", ProviderID: "claude", Name: "Claude Sonnet 4.5", Enabled: true, SupportsEffort: true, Speeds: []protocol.ModelSpeed{protocol.ModelSpeedFast}},
				{ID: "claude-haiku-4-5", ProviderID: "claude", Name: "Claude Haiku 4.5", Enabled: true},
			},
		},
		{
			ID: "codex", Name: "Codex", Available: true, Authenticated: true, Version: "0.42.0",
			Models: []protocol.ModelInfo{
				{ID: "gpt-5.3-codex", ProviderID: "codex", Name: "GPT-5.3 Codex", Enabled: true, SupportsEffort: true},
				{ID: "gpt-5-mini", ProviderID: "codex", Name: "GPT-5 mini", Enabled: true},
			},
		},
		{
			ID: "antigravity", Name: "Antigravity", Available: true, Authenticated: true, Version: "0.9.0",
			Models: []protocol.ModelInfo{
				{ID: "gemini-3-pro", ProviderID: "antigravity", Name: "Gemini 3 Pro", Enabled: true, SupportsEffort: true, Speeds: []protocol.ModelSpeed{protocol.ModelSpeedFast}},
			},
		},
	}
}

func galHosts() []protocol.Host {
	return []protocol.Host{
		{ID: "local", Name: "Nova VPS", Kind: protocol.HostKindLocal, Status: protocol.HostStatusOnline, IsLocal: true, Platform: "linux", Arch: "amd64", ActiveRuns: 3, LatencyMs: 18},
		{ID: "host-gal-gpu", Name: "gpu-node", Kind: protocol.HostKindMachine, Enabled: true, Status: protocol.HostStatusOnline, Platform: "linux", Arch: "amd64", ActiveRuns: 1, LatencyMs: 42},
		{ID: "host-gal-mac", Name: "Studio Mac", Kind: protocol.HostKindMachine, Enabled: true, Status: protocol.HostStatusOffline, Platform: "darwin", Arch: "arm64", Address: "studio.tailnet"},
		{ID: "host-gal-boat", Name: "boat-worker", Kind: protocol.HostKindSandbox, Enabled: true, Status: protocol.HostStatusOnline, Platform: "linux", Arch: "amd64"},
	}
}

func galSandboxes() []protocol.SandboxInstance {
	return []protocol.SandboxInstance{
		{ID: "sb-gal-1", ProviderID: protocol.SandboxProviderBoat, HostID: "host-gal-boat", Name: "boat-worker", State: "running", Size: "default"},
		{ID: "sb-gal-2", ProviderID: protocol.SandboxProviderBoat, Name: "boat-ci", State: "stopped", Size: "large"},
		{ID: "sb-gal-3", ProviderID: protocol.SandboxProviderDocker, Name: "docker-e2e", State: "starting", Size: "default"},
	}
}

func galSandboxProviders() []protocol.SandboxProviderInfo {
	return []protocol.SandboxProviderInfo{
		{ID: protocol.SandboxProviderBoat, Name: "boat.dev", Available: true},
		{ID: protocol.SandboxProviderDocker, Name: "Docker", Available: true},
	}
}

func galThreads(now time.Time) []protocol.Thread {
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	later := now.Add(20 * time.Hour)
	nextWeek := now.Add(6 * 24 * time.Hour)
	archived := ago(5 * 24 * time.Hour)
	base := func(th protocol.Thread) protocol.Thread {
		if th.HostID == "" {
			th.HostID = "local"
		}
		if th.ProviderID == "" {
			th.ProviderID, th.ModelID = "claude", "claude-opus-4-6"
		}
		if th.PermissionMode == "" {
			th.PermissionMode = protocol.PermissionSupervised
		}
		if th.CreatedAt.IsZero() {
			th.CreatedAt = th.UpdatedAt.Add(-time.Hour)
		}
		return th
	}
	list := []protocol.Thread{
		{ID: galChat, Title: "Polish markdown tables and code blocks", ProjectID: "proj-nova", Status: protocol.ThreadStatusIdle, Disposition: protocol.DispositionOpen, Effort: protocol.EffortHigh, Speed: protocol.ModelSpeedFast, UpdatedAt: ago(3 * time.Minute)},
		{ID: galWorking, Title: "Build PR review queue", ProjectID: "proj-nova", Status: protocol.ThreadStatusWorking, ActiveRunID: "run-gal-w", ProviderID: "codex", ModelID: "gpt-5.3-codex", Effort: protocol.EffortMedium, UpdatedAt: ago(time.Minute)},
		{ID: "th-gal-relay", Title: "Relay reconnect backoff", ProjectID: "proj-hub", HostID: "host-gal-gpu", Status: protocol.ThreadStatusWorking, ActiveRunID: "run-gal-relay", UpdatedAt: ago(4 * time.Minute)},
		{ID: galPerm, Title: "Clean install dependencies", ProjectID: "proj-nova", Status: protocol.ThreadStatusWaiting, ActiveRunID: "run-gal-p", UpdatedAt: ago(2 * time.Minute)},
		{ID: galClarify, Title: "Approve SQLite schema migration", ProjectID: "proj-hub", Status: protocol.ThreadStatusWaiting, ActiveRunID: "run-gal-c", UpdatedAt: ago(12 * time.Minute)},
		{ID: galEnv, Title: "Wire Stripe webhooks", ProjectID: "proj-site", HostID: "host-gal-gpu", Status: protocol.ThreadStatusWaiting, ActiveRunID: "run-gal-e", UpdatedAt: ago(25 * time.Minute)},
		{ID: galUnread, Title: "Write onboarding guide", ProjectID: "proj-docs", Status: protocol.ThreadStatusIdle, NeedsAttention: true, AttentionReason: "New reply", UnreadCount: 2, ProviderID: "codex", ModelID: "gpt-5.3-codex", UpdatedAt: ago(40 * time.Minute)},
		{ID: galFailed, Title: "Rotate TLS certificates on relay", ProjectID: "proj-hub", Status: protocol.ThreadStatusError, LastError: "provider exited: rate limit exceeded", UpdatedAt: ago(6 * time.Hour)},
		{ID: "th-gal-ratelimit", Title: "Per-token rate limiting", ProjectID: "proj-hub", Status: protocol.ThreadStatusIdle, Disposition: protocol.DispositionOpen, UpdatedAt: ago(9 * time.Hour)},
		{ID: "th-gal-snooze1", Title: "Update dependency licenses", ProjectID: "proj-nova", Status: protocol.ThreadStatusIdle, Disposition: protocol.DispositionSnoozed, SnoozedUntil: &later, UpdatedAt: ago(26 * time.Hour)},
		{ID: "th-gal-snooze2", Title: "Plan Q1 docs refresh", ProjectID: "proj-docs", Status: protocol.ThreadStatusIdle, Disposition: protocol.DispositionSnoozed, SnoozedUntil: &nextWeek, UpdatedAt: ago(3 * 24 * time.Hour)},
		{ID: "th-gal-settled1", Title: "Refactor diff parser", ProjectID: "proj-nova", Status: protocol.ThreadStatusIdle, Disposition: protocol.DispositionSettled, Settled: true, UpdatedAt: ago(28 * time.Hour)},
		{ID: "th-gal-settled2", Title: "Docs search indexing", ProjectID: "proj-docs", Status: protocol.ThreadStatusIdle, Disposition: protocol.DispositionSettled, Settled: true, UpdatedAt: ago(4 * 24 * time.Hour)},
		{ID: "th-gal-archived", Title: "Spike: Metal text renderer", ProjectID: "proj-nova", Status: protocol.ThreadStatusIdle, Archived: true, ArchivedAt: &archived, UpdatedAt: archived},
		// Crew under the release captain and a subagent under the working thread.
		{ID: "th-gal-crew1", Title: "Build release APK", ProjectID: "proj-nova", CaptainID: galCaptain, Status: protocol.ThreadStatusWorking, ActiveRunID: "run-gal-crew1", UpdatedAt: ago(2 * time.Minute)},
		{ID: "th-gal-crew2", Title: "Smoke-test iOS build", ProjectID: "proj-nova", CaptainID: galCaptain, Status: protocol.ThreadStatusIdle, Settled: true, Disposition: protocol.DispositionSettled, UpdatedAt: ago(30 * time.Minute)},
		{ID: "th-gal-sub", Kind: protocol.ThreadKindSubagent, Title: "Explore review queue models", ParentThreadID: galWorking, ProjectID: "proj-nova", Status: protocol.ThreadStatusIdle, Settled: true, Disposition: protocol.DispositionSettled, UpdatedAt: ago(8 * time.Minute)},
	}
	for i := range list {
		list[i] = base(list[i])
	}
	return list
}

func galCaptains(now time.Time) []protocol.Thread {
	return []protocol.Thread{
		{
			ID: galCaptain, PermissionMode: protocol.PermissionFullAccess, Kind: protocol.ThreadKindCaptain, Title: "Release Captain", HostID: "local", ProjectID: "proj-nova",
			ProviderID: "claude", ModelID: "claude-opus-4-6", Status: protocol.ThreadStatusWorking, ActiveRunID: "run-gal-cap",
			CaptainMeta: &protocol.CaptainMeta{Alias: "Release Captain", Description: "Ships the nightly mobile builds", CrewIDs: []string{"th-gal-crew1", "th-gal-crew2"}},
			UpdatedAt:   now.Add(-time.Minute),
		},
		{
			ID: "cap-gal-docs", Kind: protocol.ThreadKindCaptain, Title: "Docs Captain", HostID: "host-gal-gpu", ProjectID: "proj-docs",
			ProviderID: "codex", ModelID: "gpt-5.3-codex", Status: protocol.ThreadStatusIdle,
			CaptainMeta: &protocol.CaptainMeta{Alias: "Docs Captain", Description: "Keeps the docs site in sync"},
			UpdatedAt:   now.Add(-2 * time.Hour),
		},
		{
			ID: galCapError, Kind: protocol.ThreadKindCaptain, Title: "Deploy Captain", HostID: "host-gal-boat", ProjectID: "proj-hub",
			ProviderID: "claude", ModelID: "claude-sonnet-4-5", Status: protocol.ThreadStatusError,
			CaptainMeta: &protocol.CaptainMeta{Alias: "Deploy Captain", Description: "Canary rollouts"},
			UpdatedAt:   now.Add(-3 * time.Hour),
		},
	}
}

const galMarkdownReply = "## Plan\n\n" +
	"The table renderer measured each cell twice, so wide tables reflowed on every frame. Here is the fix:\n\n" +
	"1. Measure column widths once per layout pass.\n" +
	"2. Cache the widths keyed by the table's content hash.\n" +
	"3. Wrap code blocks instead of scrolling them sideways on phones.\n\n" +
	"- Inline `code` keeps its monospace style.\n" +
	"- Links such as [the MyGo layout docs](https://example.com/mygo/layout) stay tappable.\n\n" +
	"### Code\n\n" +
	"```go\n" +
	"func (t *tableLayout) widths(cells [][]string) []float32 {\n" +
	"\tif w, ok := t.cache[hash(cells)]; ok {\n" +
	"\t\treturn w // reuse the last measurement\n" +
	"\t}\n" +
	"\tw := measureColumns(cells, t.font)\n" +
	"\tt.cache[hash(cells)] = w\n" +
	"\treturn w\n" +
	"}\n" +
	"```\n\n" +
	"### Results\n\n" +
	"| Screen | Before | After |\n" +
	"| --- | ---: | ---: |\n" +
	"| Chat (400 msgs) | 41 ms | 9 ms |\n" +
	"| Issue detail | 18 ms | 6 ms |\n" +
	"| Pull request | 27 ms | 8 ms |\n\n" +
	"> Frame times measured on a Pixel 8 at 120 Hz.\n\n" +
	"Want me to open a PR?"

func galMessages(now time.Time) map[string][]protocol.Message {
	msg := func(id, tid string, role protocol.MessageRole, status, text string, ago time.Duration) protocol.Message {
		at := now.Add(-ago)
		return protocol.Message{ID: id, ThreadID: tid, Role: role, Status: status, Text: text, CreatedAt: at, UpdatedAt: at}
	}
	return map[string][]protocol.Message{
		galChat: {
			msg("gc-1", galChat, protocol.RoleUser, "complete", "Tables in long chats **jank** while scrolling. Can you find out why and fix it?", 20*time.Minute),
			msg("gc-2", galChat, protocol.RoleAssistant, "complete", galMarkdownReply, 15*time.Minute),
			msg("gc-3", galChat, protocol.RoleUser, "complete", "Yes, open the PR against `main`.", 5*time.Minute),
			msg("gc-4", galChat, protocol.RoleAssistant, "complete", "Opened **#214** with the fix and a benchmark. CI is green.", 9*time.Minute),
			msg("gc-5", galChat, protocol.RoleUser, "complete", "Does the fix also cover the issue detail page?", 6*time.Minute),
			msg("gc-6", galChat, protocol.RoleAssistant, "complete", "Yes. Issue detail uses the same table layout, so it gets the cache for free. Two follow-ups remain:\n\n- Nested tables inside block quotes still measure twice.\n- Very wide tables need a horizontal scroll hint on phones.\n\nI filed both as `NOVA-93` and `NOVA-94`.", 3*time.Minute),
		},
		galWorking: {
			msg("gw-1", galWorking, protocol.RoleUser, "complete", "Build a review queue page that lists open PRs waiting on me.", 10*time.Minute),
			msg("gw-2", galWorking, protocol.RoleAssistant, "streaming", "I'll model the queue first, then render the rows. Reading the existing pulls page…", time.Minute),
		},
		galPerm: {
			msg("gp-1", galPerm, protocol.RoleUser, "complete", "The lockfile is broken. Reinstall everything from scratch.", 3*time.Minute),
		},
		galClarify: {
			msg("gq-1", galClarify, protocol.RoleUser, "complete", "Add an index for thread lookups by project.", 14*time.Minute),
			msg("gq-2", galClarify, protocol.RoleAssistant, "complete", "Two index layouts fit. I need your call before I write the migration.", 12*time.Minute),
		},
		galEnv: {
			msg("ge-1", galEnv, protocol.RoleUser, "complete", "Hook up Stripe webhooks for the checkout flow.", 26*time.Minute),
		},
		galUnread: {
			msg("gu-1", galUnread, protocol.RoleUser, "complete", "Draft the onboarding guide for new contributors.", 2*time.Hour),
			msg("gu-2", galUnread, protocol.RoleAssistant, "complete", "Draft is ready in `docs/onboarding.md`. It covers setup, the hub, and your first thread.", 40*time.Minute),
		},
		galFailed: {
			msg("gf-1", galFailed, protocol.RoleUser, "complete", "Rotate the relay TLS certificates before Friday.", 7*time.Hour),
			msg("gf-2", galFailed, protocol.RoleAssistant, "complete", "Generating new certificates with the staging CA first.", 6*time.Hour+30*time.Minute),
			msg("gf-3", galFailed, protocol.RoleAssistant, "error", "provider exited: rate limit exceeded (429). Retry in 12 minutes.", 6*time.Hour),
		},
		galCaptain: {
			msg("gk-1", galCaptain, protocol.RoleUser, "complete", "Ship tonight's Android and iOS builds.", 50*time.Minute),
			msg("gk-2", galCaptain, protocol.RoleAssistant, "complete", "Dispatched two crew threads. I'll report back when both land.", 45*time.Minute),
		},
		galCapError: {
			msg("gd-1", galCapError, protocol.RoleUser, "complete", "Roll the canary to 10%.", 3*time.Hour),
		},
	}
}

func galTurnItems(now time.Time) map[string][]protocol.TurnItem {
	exit0, exit1 := 0, 1
	at := func(d time.Duration) time.Time { return now.Add(-d) }
	return map[string][]protocol.TurnItem{
		galWorking: {
			{ID: "gt-1", ThreadID: galWorking, RunID: "run-gal-w", Kind: protocol.TurnItemFileRead, Phase: protocol.TurnPhaseDone, ToolName: "read_file", Title: "Read pulls.go", InputSummary: "internal/ui/pages/pulls.go", CreatedAt: at(9 * time.Minute)},
			{ID: "gt-2", ThreadID: galWorking, RunID: "run-gal-w", Kind: protocol.TurnItemSearch, Phase: protocol.TurnPhaseDone, ToolName: "grep", Title: "Search “ReviewRequested”", InputSummary: "14 matches in 5 files", CreatedAt: at(8 * time.Minute)},
			{ID: "gt-3", ThreadID: galWorking, RunID: "run-gal-w", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseFailed, ToolName: "bash", Title: "go test ./internal/ui/pages/", Error: "exit status 1: TestPullsQueueOrder failed", ExitCode: &exit1, CreatedAt: at(6 * time.Minute)},
			{ID: "gt-4", ThreadID: galWorking, RunID: "run-gal-w", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone, ToolName: "bash", Title: "go build ./...", ExitCode: &exit0, CreatedAt: at(4 * time.Minute)},
			{ID: "gt-5", ThreadID: galWorking, RunID: "run-gal-w", Kind: protocol.TurnItemSubagent, Phase: protocol.TurnPhaseDone, ToolName: "task", Title: "Explore review queue models", InputSummary: "Subagent finished in 42s", CreatedAt: at(3 * time.Minute)},
			{ID: "gt-6", ThreadID: galWorking, RunID: "run-gal-w", Kind: protocol.TurnItemFileEdit, Phase: protocol.TurnPhaseRunning, ToolName: "edit_file", Title: "Update pulls.go", InputSummary: "+48 −12", CreatedAt: at(time.Minute)},
		},
		galCaptain: {
			{ID: "gn-1", ThreadID: galCaptain, Kind: protocol.TurnItemKindNotification, Phase: protocol.TurnPhaseDone, Title: "Crew completed: Smoke-test iOS build",
				InputSummary: `{"fromThreadId":"th-gal-crew2","status":"completed","summary":"All **42** smoke tests passed on iPhone 15 and iPad Air.\n\n- Launch time 1.1 s\n- No crashes"}`,
				CreatedAt:    at(30 * time.Minute)},
			{ID: "gn-2", ThreadID: galCaptain, Kind: protocol.TurnItemKindNotification, Phase: protocol.TurnPhaseDone, Title: "Crew failed: Sign Android bundle",
				InputSummary: `{"fromThreadId":"th-gal-crew1","status":"failed","summary":"Keystore password was rejected. Retrying with the CI secret."}`,
				CreatedAt:    at(20 * time.Minute)},
			{ID: "gn-3", ThreadID: galCaptain, Kind: protocol.TurnItemMCPTool, Phase: protocol.TurnPhaseDone, ToolName: "html_render",
				OutputPreview: `{"kind":"html_visual","title":"Build size by ABI","description":"APK size per architecture, last 7 nightlies","fileUrl":"file:///tmp/abi-sizes.html"}`,
				CreatedAt:     at(10 * time.Minute)},
		},
	}
}

func galRequests(now time.Time) map[string][]protocol.RuntimeRequest {
	return map[string][]protocol.RuntimeRequest{
		galPerm: {{
			ID: "rq-gal-perm", ThreadID: galPerm, RunID: "run-gal-p", Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending,
			Title: "Run shell command", Description: "Removes node_modules and reinstalls from the lockfile.", ToolName: "bash",
			Command: "rm -rf node_modules && pnpm install --frozen-lockfile", CreatedAt: now.Add(-time.Minute),
		}},
		galClarify: {{
			ID: "rq-gal-clarify", ThreadID: galClarify, RunID: "run-gal-c", Kind: protocol.RequestKindClarify, Status: protocol.RequestStatusPending,
			Title: "Which index strategy?", Description: "The threads table has 2.1M rows. Both options are safe online.", CreatedAt: now.Add(-11 * time.Minute),
			Questions: []protocol.ClarifyQuestion{
				{ID: "q-index", Prompt: "Which index should the migration add?", AllowOther: true, Options: []protocol.ClarifyOption{
					{ID: "composite", Label: "Composite (project_id, updated_at)", Recommended: true},
					{ID: "single", Label: "Single column (project_id)"},
					{ID: "partial", Label: "Partial index on open threads"},
				}},
				{ID: "q-when", Prompt: "When should it run?", Options: []protocol.ClarifyOption{
					{ID: "now", Label: "Now"},
					{ID: "window", Label: "Next maintenance window"},
				}},
			},
		}},
		galEnv: {{
			ID: "rq-gal-env", ThreadID: galEnv, RunID: "run-gal-e", Kind: protocol.RequestKindEnvRequest, Status: protocol.RequestStatusPending,
			Title: "Stripe keys required", Description: "Needed to verify webhook signatures in tests.", EnvFile: ".env.local", CreatedAt: now.Add(-24 * time.Minute),
			EnvFields: []protocol.EnvRequestField{
				{Key: "STRIPE_SECRET_KEY", Description: "Restricted key with webhook read access", URL: "https://dashboard.stripe.com/apikeys", Secret: true, Required: true},
				{Key: "STRIPE_WEBHOOK_SECRET", Secret: true, Required: true},
				{Key: "STRIPE_API_VERSION", DefaultVal: "2025-10-01"},
			},
		}},
	}
}

func galCLIUpdates() []protocol.CLIUpdateStatus {
	return []protocol.CLIUpdateStatus{
		{HostID: "local", HostName: "Nova VPS", Provider: "claude", Installed: "1.4.0", Latest: "1.5.0", Available: true},
		{HostID: "host-gal-gpu", HostName: "gpu-node", Provider: "codex", Installed: "0.40.0", Latest: "0.42.0", Available: true},
		{HostID: "host-gal-mac", HostName: "Studio Mac", Provider: "antigravity", Installed: "0.8.0", Latest: "0.9.0", Available: true, Manual: "Antigravity's Homebrew is another user's to write, so its update is theirs to run.", Command: []string{"/opt/homebrew/bin/brew", "upgrade", "antigravity"}},
		{HostID: "host-gal-old", HostName: "old-node", Provider: "gemini", Installed: "0.1.0", Latest: "0.2.0", Available: true, Manual: "Glitched Nova can't tell how gemini was installed, so it won't run its updater for you."},
	}
}

func galGitHubSearch(protocol.ProjectSearchGitHubParams) (protocol.ProjectSearchGitHubResult, error) {
	return protocol.ProjectSearchGitHubResult{
		GHAvailable: true, GHAuthenticated: true, Account: "octocat",
		Repos: []protocol.GitHubRepo{
			{FullName: "acme/glitched-nova", Name: "glitched-nova", Owner: "acme", Description: "Agent workspace for every screen", URL: "https://github.com/acme/glitched-nova", CloneURL: "https://github.com/acme/glitched-nova.git", DefaultBranch: "main", Language: "Go", Private: true, Stars: 1280},
			{FullName: "acme/nova-cli", Name: "nova-cli", Owner: "acme", Description: "Fast CLI companion", URL: "https://github.com/acme/nova-cli", CloneURL: "https://github.com/acme/nova-cli.git", DefaultBranch: "main", Language: "Rust", Stars: 342},
			{FullName: "acme/design-tokens", Name: "design-tokens", Owner: "acme", Description: "Shared color and type tokens", URL: "https://github.com/acme/design-tokens", CloneURL: "https://github.com/acme/design-tokens.git", DefaultBranch: "main", Language: "TypeScript", Stars: 57},
		},
	}, nil
}

func galBrowseDirs(p protocol.ProjectBrowseDirsParams) (protocol.ProjectBrowseDirsResult, error) {
	return protocol.ProjectBrowseDirsResult{
		Path: "/srv/repos", ParentPath: "/srv", HomePath: "/home/dev",
		QuickRoots: []string{"/home/dev/Projects", "/srv/repos"},
		Entries: []protocol.ProjectDirEntry{
			{Name: "fresh-app", Path: "/srv/repos/fresh-app"},
			{Name: "glitched-nova", Path: "/srv/repos/glitched-nova", IsGitRepo: true},
			{Name: "nova-api", Path: "/srv/repos/nova-api", IsGitRepo: true},
			{Name: "scratch", Path: "/srv/repos/scratch"},
		},
	}, nil
}

func galCheckouts() []protocol.CheckoutInfo {
	return []protocol.CheckoutInfo{
		{Path: "/srv/repos/glitched-nova", RepoFullName: "acme/glitched-nova", Branch: "main"},
		{Path: "/srv/repos/nova-api", RepoFullName: "acme/nova-api", RemoteURL: "https://github.com/acme/nova-api.git", Branch: "develop", DefaultBranch: "main"},
	}
}

// galSeed fills st and be with the full fixture: a paired hub, projects,
// threads in every bucket, captains and crew, machines, and sandboxes.
func galSeed(st *state.AppState, be *mockMobileBackend, hubs *mockMobileHubs) {
	now := time.Now()
	galConnect(st, hubs)
	st.Projects = galProjects()
	st.Hosts = galHosts()
	st.Sandboxes = galSandboxes()
	st.SandboxProviders = galSandboxProviders()
	st.SetProviders(galProviders())
	st.Preferences.DefaultProviderID = "claude"
	st.Preferences.DefaultModelID = "claude-opus-4-6"
	st.Threads = galThreads(now)
	st.Captains = galCaptains(now)
	st.ThreadErrors[galFailed] = "provider exited: rate limit exceeded"
	st.ThreadErrors[galCapError] = "boat sandbox healthz unreachable"
	for tid, msgs := range galMessages(now) {
		st.ActiveMessages[tid] = msgs
	}
	for tid, items := range galTurnItems(now) {
		st.ActiveTurnItems[tid] = items
	}
	for tid, reqs := range galRequests(now) {
		st.ActiveRequests[tid] = reqs
	}

	be.threads = st.Threads
	be.projects = st.Projects
	be.providers = galProviders()
	be.hosts = st.Hosts
	be.sandboxes = st.Sandboxes
	be.searchGHFunc = galGitHubSearch
	be.browseDirsFunc = galBrowseDirs
	be.findCheckouts = galCheckouts()
}

// galConnect pairs st with the fixture hub and nothing else.
func galConnect(st *state.AppState, hubs *mockMobileHubs) {
	hubs.saved = galSavedHubs()
	hubs.activeID = galHub().ID
	st.ActiveHub = galHub()
	st.SavedHubs = galSavedHubs()
	st.Connection = state.ConnConnected
	st.SetProviders(galProviders())
}

// seedGalPlaces replaces the threads with one crew thread per kind of host.
func seedGalPlaces(st *state.AppState) {
	st.Hosts = append(galHosts(),
		protocol.Host{ID: "host-gal-long", Name: "build-box-frankfurt-02.tailnet.example", Kind: protocol.HostKindMachine, Enabled: true, Status: protocol.HostStatusOnline},
		protocol.Host{ID: "host-gal-docker", Name: "nova-e2e", Kind: protocol.HostKindSandbox, Enabled: true, Status: protocol.HostStatusOnline, Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderDocker}},
	)
	st.DeletedMachines = []protocol.DeletedMachine{{HostID: "host-gal-deleted", Name: "blue-box", ProviderID: protocol.SandboxProviderBoat}}
	st.Threads = nil
	for i, c := range []struct{ title, host string }{
		{"Fix flaky scroll test", "local"},
		{"Benchmark the relay", "host-gal-long"},
		{"Migrate settings to SQLite", "host-gal-boat"},
		{"Reproduce the installer crash", "host-gal-docker"},
		{"Audit dependency licenses", "host-gal-removed"},
		{"Profile the image cache", "host-gal-deleted"},
	} {
		st.Threads = append(st.Threads, protocol.Thread{
			ID: "place-" + c.host, Title: c.title, HostID: c.host, ProjectID: "proj-nova", CaptainID: galCaptain,
			ProviderID: "claude", ModelID: "claude-opus-4-6", Status: protocol.ThreadStatusWorking, ActiveRunID: "run-" + c.host,
			UpdatedAt: time.Now().Add(-time.Duration(i+1) * time.Minute),
		})
	}
}
