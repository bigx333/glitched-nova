//go:build !android && !ios

package main

import (
	"context"
	"os"
	"strings"
	"time"

	"glitched-nova/internal/exteditor"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// galleryEpoch anchors every fixture timestamp so labels that print absolute
// dates stay identical across runs.
var galleryEpoch = time.Date(2026, time.December, 1, 15, 30, 0, 0, time.UTC)

func ago(d time.Duration) time.Time { return galleryEpoch.Add(-d) }

func agoPtr(d time.Duration) *time.Time { t := ago(d); return &t }

const (
	galleryChatThread   = "th-chat"
	galleryStreamThread = "th-stream"
	galleryVolumeID     = "vol-nova-docs"
	galleryIssueID      = "iss-nova-12"
	galleryPullID       = "glitched/nova#214"
	galleryAutomationID = "auto-nightly-deps"
)

// galleryBackend answers the read RPCs the gallery screens issue with fixed
// fixture data. Every other call falls through to state.BaseBackend, which
// reports the backend as unavailable.
type galleryBackend struct {
	state.BaseBackend
}

func (galleryBackend) ListProviders(context.Context) (protocol.ProviderListResult, error) {
	return protocol.ProviderListResult{Providers: galleryProviders()}, nil
}

func (galleryBackend) Call(_ context.Context, _ string, params any, result any) error {
	switch out := result.(type) {
	case *protocol.GitStatus:
		*out = protocol.GitStatus{Unpushed: 2, Modified: []string{"a", "b", "c"}}
	case *protocol.PullDraft:
		*out = protocol.PullDraft{Branch: "feat/markdown-polish", Base: "main", Title: "Markdown polish", Body: "- Wrap long code spans inside table cells\n- Keep the header row in view", Local: true, Known: true, Commits: 2, Uncommitted: 3}
	case *protocol.DriveTreeResult:
		out.Entries = galleryDriveEntries()
	case *protocol.DriveVersionsResult:
		out.Versions = []protocol.DriveVersion{
			{ID: "dv-3", VolumeID: galleryVolumeID, Version: 3, Message: "Update roadmap after design review", FileCount: 7, CreatedAt: ago(26 * time.Hour)},
			{ID: "dv-2", VolumeID: galleryVolumeID, Version: 2, Message: "Add release checklist", FileCount: 6, CreatedAt: ago(4 * 24 * time.Hour)},
			{ID: "dv-1", VolumeID: galleryVolumeID, Version: 1, Message: "Initial import", FileCount: 4, CreatedAt: ago(9 * 24 * time.Hour)},
		}
	case *protocol.FileContent:
		out.Kind = "text"
		out.Content = galleryRoadmapMarkdown
		out.TotalLines = strings.Count(galleryRoadmapMarkdown, "\n") + 1
	case *protocol.GitHubSyncOffer:
		*out = protocol.GitHubSyncOffer{Repo: "acme/hub-relay", RepoID: 5, Account: "maya", IssuesHere: 12, CommentsHere: 31, IssuesThere: 100, CommentsThere: 64, MoreThere: true}
	case *protocol.IssueCommentsResult:
		out.Comments = []protocol.IssueComment{
			{ID: "ic-1", IssueID: galleryIssueID, Author: "maya", Body: "Repro: open a thread with 400+ messages and scroll fast. The list jumps by one row every few frames.", CreatedAt: ago(30 * time.Hour)},
			{ID: "ic-2", IssueID: galleryIssueID, Author: "Release Captain", Body: "Linked `NOVA-41` and started a thread to measure row heights before and after the fix.", CreatedAt: ago(6 * time.Hour)},
		}
	case *protocol.PullRequest:
		for _, pr := range galleryPulls() {
			if p, ok := params.(protocol.PRGetParams); pr.ID == galleryPullID || ok && pr.Number == p.Number {
				*out = pr
			}
		}
	case *protocol.PRChecksResult:
		for _, pr := range galleryPulls() {
			if p, ok := params.(protocol.PRGetParams); ok && pr.Number == p.Number {
				out.Checks = pr.Checks
			}
		}
	case *protocol.PRCommentsResult:
		out.Comments = []protocol.PullComment{
			{ID: "pc-1", Author: "maya", Body: "Nice. Can we keep the queue order stable when two reviews land at once?", Path: "internal/ui/pages/pulls.go", Line: 212, Side: "RIGHT", CreatedAt: ago(5 * time.Hour)},
			{ID: "pc-2", Author: "nova-bot", Body: "All checks passed on `a41c9e2`.", CreatedAt: ago(3 * time.Hour)},
		}
	case *protocol.AutomationRunsResult:
		out.Runs = galleryAutomationRuns()
	case *protocol.GitDiffResult:
		out.Scope = protocol.DiffScopeUncommitted
		out.Files = galleryDiffFiles()
		out.DiffStat = protocol.DiffStat{FilesChanged: len(out.Files), Additions: 61, Deletions: 18}
	case *protocol.GitTurnsResult:
		out.Turns = []protocol.TurnDiff{
			{TurnIndex: 0, RunID: "run-chat-1", FromSHA: "1f2e3d4", ToSHA: "5a6b7c8", Summary: "Parse GFM tables", Stats: protocol.DiffStat{FilesChanged: 2, Additions: 44, Deletions: 9}, ChangedPaths: []string{"internal/ui/markdown/table.go", "internal/ui/markdown/view.go"}, CreatedAt: ago(50 * time.Minute)},
			{TurnIndex: 1, RunID: "run-chat-2", FromSHA: "5a6b7c8", ToSHA: "9d0e1f2", Summary: "Fix code block wrapping", Stats: protocol.DiffStat{FilesChanged: 1, Additions: 17, Deletions: 9}, ChangedPaths: []string{"internal/ui/markdown/code.go"}, CreatedAt: ago(20 * time.Minute)},
		}
	case *protocol.FSListResult:
		out.Entries = galleryFileEntries()
	case *protocol.ProviderListResult:
		out.Providers = galleryProviders()
	case *protocol.ThreadReadToolOutputResult:
		out.Content = "ok  \tglitched-nova/internal/ui/markdown\t0.412s\n"
		out.EOF = true
	default:
		return state.ErrBackendUnavailable
	}
	return nil
}

// galleryEditorEnv reports VS Code and Zed as installed, whatever this
// machine has, so Settings > General renders the same everywhere.
func galleryEditorEnv() exteditor.Env {
	return exteditor.Env{
		LookPath: func(file string) (string, error) {
			switch file {
			case "code", "zed":
				return "/usr/local/bin/" + file, nil
			}
			return "", os.ErrNotExist
		},
		Stat: func(string) (os.FileInfo, error) { return nil, os.ErrNotExist },
	}
}

// seedGalleryState fills st with the populated fixture: three projects,
// twelve threads across states, a captain, issues, pulls, automations,
// drive volumes, memory, skills, MCP servers, and providers.
func seedGalleryState(st *state.AppState) {
	st.Projects = []protocol.Project{
		{ID: "proj-nova", Name: "glitched-nova", Code: "NOVA", RootPath: "/Users/dev/glitched-nova", DefaultBranch: "main", Color: "#8B5CF6", CreatedAt: ago(90 * 24 * time.Hour), UpdatedAt: ago(time.Hour)},
		{ID: "proj-hub", Name: "hub-relay", Code: "HUB", RootPath: "/Users/dev/hub-relay", DefaultBranch: "main", Color: "#14B8A6", CreatedAt: ago(40 * 24 * time.Hour), UpdatedAt: ago(3 * time.Hour)},
		{ID: "proj-docs", Name: "docs-site", Code: "DOCS", RootPath: "/Users/dev/docs-site", DefaultBranch: "main", Color: "#F97316", CreatedAt: ago(20 * 24 * time.Hour), UpdatedAt: ago(26 * time.Hour)},
	}
	st.Folders = []protocol.Folder{{ID: "fld-polish", Name: "UI polish", Position: 0, CreatedAt: ago(10 * 24 * time.Hour), UpdatedAt: ago(time.Hour)}}
	st.Tags = []protocol.Tag{
		{ID: "tag-ui", Name: "ui", Color: "#8B5CF6", CreatedAt: ago(30 * 24 * time.Hour)},
		{ID: "tag-perf", Name: "perf", Color: "#F59E0B", CreatedAt: ago(30 * 24 * time.Hour)},
	}
	st.Threads = galleryThreads()
	st.Captains = []protocol.Thread{{
		ID: "cap-release", Kind: protocol.ThreadKindCaptain, ProjectID: "proj-nova", Title: "Release Captain",
		Status:         protocol.ThreadStatusIdle,
		CaptainMeta:    &protocol.CaptainMeta{Alias: "release", Description: "Ships weekly builds and triages regressions", AvatarEmoji: "🚀", Color: "#8B5CF6"},
		PermissionMode: protocol.PermissionFullAccess, ProviderID: "claude", ModelID: "claude-opus-4-6", CreatedAt: ago(30 * 24 * time.Hour), UpdatedAt: ago(2 * time.Hour),
	}}
	st.IssueStates = []protocol.IssueState{
		{ID: "st-backlog", Name: "Backlog", Category: protocol.IssueCategoryBacklog, Color: "#94A3B8", Position: 0},
		{ID: "st-todo", Name: "Todo", Category: protocol.IssueCategoryUnstarted, Color: "#64748B", Position: 1, IsDefault: true},
		{ID: "st-progress", Name: "In Progress", Category: protocol.IssueCategoryStarted, Color: "#F59E0B", Position: 2},
		{ID: "st-review", Name: "In Review", Category: protocol.IssueCategoryStarted, Color: "#8B5CF6", Position: 3},
		{ID: "st-done", Name: "Done", Category: protocol.IssueCategoryCompleted, Color: "#22C55E", Position: 4},
		{ID: "st-canceled", Name: "Canceled", Category: protocol.IssueCategoryCanceled, Color: "#EF4444", Position: 5},
	}
	st.IssueLabels = []protocol.IssueLabel{
		{ID: "lbl-bug", Name: "bug", Color: "#EF4444"},
		{ID: "lbl-ui", Name: "ui", Color: "#8B5CF6"},
		{ID: "lbl-perf", Name: "perf", Color: "#F59E0B"},
		{ID: "lbl-docs", Name: "docs", Color: "#0EA5E9"},
	}
	st.Issues = galleryIssues()
	st.Pulls = galleryPulls()
	st.Automations = galleryAutomations()
	st.AutomationRuns[galleryAutomationID] = galleryAutomationRuns()
	st.DriveVolumes = []protocol.DriveVolume{
		{ID: galleryVolumeID, Scope: protocol.DriveScopeUser, Name: "Nova Docs", CurrentVersion: 3, FileCount: 7, TotalBytes: 48213, CreatedAt: ago(9 * 24 * time.Hour), UpdatedAt: ago(26 * time.Hour)},
		{ID: "vol-scratch", Scope: protocol.DriveScopeUser, Name: "Scratchpad", CurrentVersion: 1, FileCount: 2, TotalBytes: 3120, CreatedAt: ago(3 * 24 * time.Hour), UpdatedAt: ago(3 * 24 * time.Hour)},
		{ID: "vol-hub", Scope: protocol.DriveScopeProject, ScopeID: "proj-hub", Name: "hub-relay Runbooks", CurrentVersion: 5, FileCount: 11, TotalBytes: 90210, CreatedAt: ago(20 * 24 * time.Hour), UpdatedAt: ago(2 * 24 * time.Hour)},
		{ID: "vol-captain", Scope: protocol.DriveScopeCaptain, ScopeID: "cap-release", Name: "Release Captain Drive", CurrentVersion: 2, FileCount: 4, TotalBytes: 12002, CreatedAt: ago(30 * 24 * time.Hour), UpdatedAt: ago(5 * 24 * time.Hour)},
	}
	st.MemoryTopics = []protocol.MemoryTopic{
		{ID: "mem-1", Scope: protocol.MemoryScopeUser, File: "preferences.md", Title: "Code style preferences", Description: "How Nelson likes Go code written", Body: "- Prefer small functions and early returns.\n- No comments that restate the code.\n- Conventional Commits for every subject.", CreatedAt: ago(20 * 24 * time.Hour), UpdatedAt: ago(2 * 24 * time.Hour)},
		{ID: "mem-2", Scope: protocol.MemoryScopeProject, ProjectID: "proj-nova", File: "architecture.md", Title: "Nova architecture", Description: "novad daemon, MyGo client, hub relay", Body: "`novad` owns threads and runs. The MyGo client renders immediate-mode UI and talks JSON-RPC over WebSocket.", SourceThreadID: galleryChatThread, CreatedAt: ago(15 * 24 * time.Hour), UpdatedAt: ago(26 * time.Hour)},
		{ID: "mem-3", Scope: protocol.MemoryScopeProject, ProjectID: "proj-nova", File: "testing.md", Title: "Testing conventions", Description: "Headless ui.NewTester, no real daemon in unit tests", Body: "Mount views with `ui.NewTester` and assert on `tt.Texts()`. Seed `state.AppState` directly.", CreatedAt: ago(12 * 24 * time.Hour), UpdatedAt: ago(4 * 24 * time.Hour)},
		{ID: "mem-4", Scope: protocol.MemoryScopeProject, ProjectID: "proj-hub", File: "deploy.md", Title: "Relay deploy steps", Description: "Fly deploy with blue-green cutover", Body: "Deploy with `fly deploy --strategy bluegreen`. Watch p99 latency for 10 minutes.", CreatedAt: ago(8 * 24 * time.Hour), UpdatedAt: ago(8 * 24 * time.Hour)},
		{ID: "mem-5", Scope: protocol.MemoryScopeUser, File: "people.md", Title: "Reviewers", Description: "Who reviews what", Body: "maya reviews UI. devon reviews relay and auth.", Forgotten: true, ForgottenAt: agoPtr(24 * time.Hour), CreatedAt: ago(25 * 24 * time.Hour), UpdatedAt: ago(24 * time.Hour)},
	}
	st.Skills = []protocol.Skill{
		{ID: "sk-1", Name: "go-testing", Description: "Write table-driven Go tests with ui.NewTester", Scope: "global", Enabled: true, SourcePath: "/home/maya/.agents/skills/go-testing/SKILL.md", Removable: true, Folder: "/home/maya/.agents/skills/go-testing"},
		{ID: "sk-2", Name: "release-notes", Description: "Draft release notes from merged PRs", Scope: "project", ProjectID: "proj-nova", Enabled: true},
		{ID: "sk-3", Name: "sql-migrations", Description: "Plan and review SQLite migrations", Scope: "global", Enabled: false},
	}
	st.MCPServers = []protocol.MCPServer{
		{ID: "mcp-1", Name: "github", Scope: "global", Transport: "stdio", Command: "github-mcp", Enabled: true, Status: "ready", CreatedAt: ago(30 * 24 * time.Hour)},
		{ID: "mcp-2", Name: "linear", Scope: "global", Transport: "http", URL: "https://mcp.linear.app/sse", Enabled: true, Status: "ready", CreatedAt: ago(20 * 24 * time.Hour)},
		{ID: "mcp-3", Name: "sentry", Scope: "project", ProjectID: "proj-hub", Transport: "http", URL: "https://mcp.sentry.dev", Enabled: false, Status: "error", LastError: "401 unauthorized", CreatedAt: ago(5 * 24 * time.Hour)},
	}
	st.SetProviders(galleryProviders())
	st.Usage = &protocol.UsageSummary{
		From: ago(7 * 24 * time.Hour), To: galleryEpoch, TotalRuns: 148, TotalTokens: 18_420_000, InputTokens: 15_100_000, OutputTokens: 3_320_000, EstimatedCostUSD: 212.40,
		ByDay: []protocol.UsageBucket{
			{Key: "2026-11-25", Runs: 18, TotalTokens: 2_100_000, EstimatedCostUSD: 24.1},
			{Key: "2026-11-26", Runs: 22, TotalTokens: 2_800_000, EstimatedCostUSD: 31.9},
			{Key: "2026-11-27", Runs: 9, TotalTokens: 900_000, EstimatedCostUSD: 10.2},
			{Key: "2026-11-28", Runs: 25, TotalTokens: 3_300_000, EstimatedCostUSD: 38.4},
			{Key: "2026-11-29", Runs: 31, TotalTokens: 4_100_000, EstimatedCostUSD: 47.0},
			{Key: "2026-11-30", Runs: 27, TotalTokens: 3_200_000, EstimatedCostUSD: 39.3},
			{Key: "2026-12-01", Runs: 16, TotalTokens: 2_020_000, EstimatedCostUSD: 21.5},
		},
		ByModel: []protocol.UsageBucket{
			{Key: "claude-opus-4-6", Label: "Claude Opus 4.6", Runs: 61, TotalTokens: 9_800_000, EstimatedCostUSD: 141.2},
			{Key: "gpt-5.3-codex", Label: "GPT-5.3 Codex", Runs: 87, TotalTokens: 8_620_000, EstimatedCostUSD: 71.2},
		},
	}
	seedGalleryChat(st)
	seedGalleryStream(st)
}

func galleryThreads() []protocol.Thread {
	th := func(t protocol.Thread) protocol.Thread {
		if t.Kind == "" {
			t.Kind = protocol.ThreadKindThread
		}
		if t.ProviderID == "" {
			t.ProviderID, t.ModelID = "claude", "claude-opus-4-6"
		}
		return t
	}
	galleryChatContextUsage := &protocol.ContextUsage{
		UsedTokens: 86_000, LimitTokens: 200_000, PercentUsed: 43, CompactAtTokens: 167_000,
		Segments: []protocol.ContextSegment{
			{ID: "system_prompt", Label: "System prompt", Tokens: 2_500},
			{ID: "tools", Label: "Tools", Tokens: 12_800},
			{ID: "memory", Label: "Memory files", Tokens: 1_900},
			{ID: "skills", Label: "Skills & subagents", Tokens: 6_100},
			{ID: "tool_calls", Label: "Tool calls & results", Tokens: 38_400},
			{ID: "messages", Label: "Messages", Tokens: 24_300},
		},
	}
	return []protocol.Thread{
		th(protocol.Thread{ID: galleryChatThread, Code: "NOVA-88", ProjectID: "proj-nova", FolderID: "fld-polish", Title: "Polish markdown tables and code blocks", Status: protocol.ThreadStatusWaiting, ActiveRunID: "run-chat-3", NeedsAttention: true, AttentionReason: "Approval needed", Pinned: true, Branch: "feat/markdown-polish", WorktreeMode: "worktree", WorktreePath: "/Users/dev/glitched-nova", Effort: protocol.EffortHigh, DiffStat: &protocol.DiffStat{FilesChanged: 3, Additions: 61, Deletions: 18}, ContextUsage: galleryChatContextUsage, Tags: []string{"tag-ui"}, CreatedAt: ago(2 * time.Hour), UpdatedAt: ago(3 * time.Minute)}),
		th(protocol.Thread{ID: galleryStreamThread, Code: "NOVA-91", ProjectID: "proj-nova", Title: "Build PR review queue", Status: protocol.ThreadStatusWorking, ActiveRunID: "run-stream-1", Branch: "feat/review-queue", WorktreeMode: "worktree", WorktreePath: "/Users/dev/glitched-nova", ProviderID: "codex", ModelID: "gpt-5.3-codex", Effort: protocol.EffortMedium, DiffStat: &protocol.DiffStat{FilesChanged: 5, Additions: 142, Deletions: 27}, Todos: []protocol.TodoItem{{ID: "t1", Title: "Model the review queue", Status: "completed"}, {ID: "t2", Title: "Render queue rows", Status: "in_progress"}, {ID: "t3", Title: "Keyboard shortcuts", Status: "pending"}}, CreatedAt: ago(40 * time.Minute), UpdatedAt: ago(time.Minute)}),
		th(protocol.Thread{ID: "th-sidebar", Code: "NOVA-85", ProjectID: "proj-nova", FolderID: "fld-polish", Title: "Redesign sidebar density", Status: protocol.ThreadStatusWorking, ActiveRunID: "run-sb", Pinned: true, Branch: "feat/sidebar-density", DiffStat: &protocol.DiffStat{FilesChanged: 4, Additions: 88, Deletions: 41}, Tags: []string{"tag-ui"}, CreatedAt: ago(5 * time.Hour), UpdatedAt: ago(2 * time.Minute)}),
		th(protocol.Thread{ID: "th-migrate", Code: "NOVA-86", ProjectID: "proj-nova", Title: "Approve SQLite schema migration", Status: protocol.ThreadStatusWaiting, ActiveRunID: "run-mig", NeedsAttention: true, AttentionReason: "Clarify: which index strategy?", Branch: "chore/schema-v14", CreatedAt: ago(3 * time.Hour), UpdatedAt: ago(12 * time.Minute)}),
		th(protocol.Thread{ID: "th-diffparse", Code: "NOVA-79", ProjectID: "proj-nova", Title: "Refactor diff parser", Status: protocol.ThreadStatusIdle, Settled: true, Branch: "refactor/diff-parser", DiffStat: &protocol.DiffStat{FilesChanged: 6, Additions: 210, Deletions: 304}, Tags: []string{"tag-perf"}, CreatedAt: ago(2 * 24 * time.Hour), UpdatedAt: ago(26 * time.Hour)}),
		th(protocol.Thread{ID: "th-relay", Code: "HUB-31", ProjectID: "proj-hub", Title: "Relay reconnect backoff", Status: protocol.ThreadStatusWorking, ActiveRunID: "run-relay", ProviderID: "codex", ModelID: "gpt-5.3-codex", Branch: "fix/reconnect-backoff", CreatedAt: ago(90 * time.Minute), UpdatedAt: ago(4 * time.Minute)}),
		th(protocol.Thread{ID: "th-tls", Code: "HUB-29", ProjectID: "proj-hub", Title: "Rotate TLS certificates on relay", Status: protocol.ThreadStatusError, LastError: "provider exited: rate limit exceeded", Branch: "ops/tls-rotation", CreatedAt: ago(7 * time.Hour), UpdatedAt: ago(6 * time.Hour)}),
		th(protocol.Thread{ID: "th-ratelimit", Code: "HUB-27", ProjectID: "proj-hub", Title: "Per-token rate limiting", Status: protocol.ThreadStatusIdle, UnreadCount: 3, Branch: "feat/token-rate-limit", CreatedAt: ago(20 * time.Hour), UpdatedAt: ago(9 * time.Hour)}),
		th(protocol.Thread{ID: "th-onboarding", Code: "DOCS-12", ProjectID: "proj-docs", Title: "Write onboarding guide", Status: protocol.ThreadStatusIdle, UnreadCount: 1, ProviderID: "codex", ModelID: "gpt-5.3-codex", CreatedAt: ago(30 * time.Hour), UpdatedAt: ago(28 * time.Hour)}),
		th(protocol.Thread{ID: "th-search", Code: "DOCS-10", ProjectID: "proj-docs", Title: "Docs search indexing", Status: protocol.ThreadStatusIdle, Settled: true, CreatedAt: ago(4 * 24 * time.Hour), UpdatedAt: ago(3 * 24 * time.Hour)}),
		th(protocol.Thread{ID: "th-metal", Code: "NOVA-52", ProjectID: "proj-nova", Title: "Spike: Metal text renderer", Status: protocol.ThreadStatusIdle, Archived: true, ArchivedAt: agoPtr(6 * 24 * time.Hour), CreatedAt: ago(14 * 24 * time.Hour), UpdatedAt: ago(6 * 24 * time.Hour)}),
		th(protocol.Thread{ID: "th-tray", Code: "NOVA-47", ProjectID: "proj-nova", Title: "Prototype menu bar tray", Status: protocol.ThreadStatusIdle, Archived: true, ArchivedAt: agoPtr(9 * 24 * time.Hour), CreatedAt: ago(16 * 24 * time.Hour), UpdatedAt: ago(9 * 24 * time.Hour)}),
		th(protocol.Thread{ID: "th-nightly", Kind: protocol.ThreadKindAutomation, AutomationID: galleryAutomationID, ProjectID: "proj-nova", Title: "Nightly dependency sweep", Status: protocol.ThreadStatusIdle, Settled: true, CreatedAt: ago(15 * time.Hour), UpdatedAt: ago(14 * time.Hour)}),
	}
}

func galleryIssues() []protocol.Issue {
	is := func(id, code string, n int, proj, title, stateID string, pri protocol.IssuePriority, labels []string, assignee string, age time.Duration) protocol.Issue {
		return protocol.Issue{ID: id, Code: code, Number: n, ProjectID: proj, Title: title, StateID: stateID, Priority: pri, LabelIDs: labels, Assignee: assignee, Position: n, CreatedAt: ago(age), UpdatedAt: ago(age / 3)}
	}
	issues := []protocol.Issue{
		is(galleryIssueID, "NOVA-12", 12, "proj-nova", "Chat list jumps while scrolling long threads", "st-progress", protocol.IssuePriorityUrgent, []string{"lbl-bug", "lbl-perf"}, "maya", 3*24*time.Hour),
		is("iss-nova-14", "NOVA-14", 14, "proj-nova", "Sidebar rows too tall at default density", "st-review", protocol.IssuePriorityHigh, []string{"lbl-ui"}, "Release Captain", 2*24*time.Hour),
		is("iss-nova-15", "NOVA-15", 15, "proj-nova", "Table cells clip wide code spans", "st-todo", protocol.IssuePriorityMedium, []string{"lbl-ui", "lbl-bug"}, "", 30*time.Hour),
		is("iss-nova-16", "NOVA-16", 16, "proj-nova", "Command palette ranks archived threads first", "st-todo", protocol.IssuePriorityHigh, []string{"lbl-bug"}, "devon", 20*time.Hour),
		is("iss-nova-17", "NOVA-17", 17, "proj-nova", "Add keyboard shortcut cheat sheet", "st-backlog", protocol.IssuePriorityLow, []string{"lbl-docs"}, "", 8*24*time.Hour),
		is("iss-nova-18", "NOVA-18", 18, "proj-nova", "Ship light theme contrast fixes", "st-done", protocol.IssuePriorityMedium, []string{"lbl-ui"}, "maya", 10*24*time.Hour),
		is("iss-hub-7", "HUB-7", 7, "proj-hub", "Relay drops WebSocket on sleep/wake", "st-progress", protocol.IssuePriorityUrgent, []string{"lbl-bug"}, "devon", 4*24*time.Hour),
		is("iss-hub-8", "HUB-8", 8, "proj-hub", "Expose p99 latency metric", "st-backlog", protocol.IssuePriorityNone, []string{"lbl-perf"}, "", 12*24*time.Hour),
		is("iss-docs-3", "DOCS-3", 3, "proj-docs", "Migrate guides to new navigation", "st-canceled", protocol.IssuePriorityLow, []string{"lbl-docs"}, "", 15*24*time.Hour),
		is("iss-docs-4", "DOCS-4", 4, "proj-docs", "Document hub pairing flow", "st-review", protocol.IssuePriorityMedium, []string{"lbl-docs"}, "Release Captain", 5*24*time.Hour),
	}
	issues[0].Description = "## Repro\n\n1. Open a thread with 400+ messages.\n2. Scroll quickly with a trackpad.\n3. The list jumps by one row every few frames.\n\n## Expected\n\nScrolling stays anchored to the content under the pointer.\n\n```go\nrow := list.Measure(i) // returns stale height after reflow\n```"
	issues[0].LinkedThreadIDs = []string{galleryChatThread}
	issues[0].LinkedPRURLs = []string{"https://github.com/glitched/nova/pull/214"}
	issues[0].GitHub = &protocol.IssueGitHub{Number: 12, URL: "https://github.com/glitched/nova/issues/12", Author: "octocat", Problem: "The description is too long for GitHub, which allows 65,536 characters."}
	issues[0].DueDate = agoPtr(-3 * 24 * time.Hour)
	issues[0].Relations = []protocol.IssueRelation{{ID: "rel-1", IssueID: galleryIssueID, TargetIssueID: "iss-nova-15", TargetCode: "NOVA-15", TargetTitle: "Table cells clip wide code spans", Kind: "related"}}
	return issues
}

func galleryChecks() []protocol.PullCheck {
	return []protocol.PullCheck{
		{Name: "build (macos-14)", Status: "completed", Conclusion: "success", StartedAt: agoPtr(4 * time.Hour), FinishedAt: agoPtr(230 * time.Minute)},
		{Name: "test (race)", Status: "completed", Conclusion: "success", StartedAt: agoPtr(4 * time.Hour), FinishedAt: agoPtr(225 * time.Minute)},
		{Name: "lint", Status: "completed", Conclusion: "success", StartedAt: agoPtr(4 * time.Hour), FinishedAt: agoPtr(238 * time.Minute)},
		{Name: "ui-gallery", Status: "in_progress", Conclusion: "pending", StartedAt: agoPtr(10 * time.Minute)},
	}
}

func galleryPulls() []protocol.PullRequest {
	return []protocol.PullRequest{
		{ID: galleryPullID, ProjectID: "proj-nova", RepoFullName: "glitched/nova", Number: 214, Title: "feat(ui): PR review queue with keyboard navigation", Body: "Adds a review queue to the Pulls page.\n\n- Queue ordered by requested-review time\n- `j`/`k` to move, `enter` to open\n- Badge in the sidebar", State: protocol.PullStateOpen, URL: "https://github.com/glitched/nova/pull/214", Author: "nelson", HeadBranch: "feat/review-queue", BaseBranch: "main", HeadSHA: "a41c9e2", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED", Labels: []string{"ui", "feature"}, Reviewers: []string{"maya"}, LinkedThreadID: galleryStreamThread, LinkedIssueIDs: []string{"iss-nova-14"}, Additions: 412, Deletions: 63, ChangedFiles: 9, Checks: galleryChecks(), Reviews: []protocol.PullReview{{ID: "rv-1", Author: "maya", State: "APPROVED", Body: "LGTM with one nit.", SubmittedAt: ago(5 * time.Hour)}}, CreatedAt: ago(26 * time.Hour), UpdatedAt: ago(10 * time.Minute)},
		{ID: "glitched/nova#211", ProjectID: "proj-nova", RepoFullName: "glitched/nova", Number: 211, Title: "fix(markdown): wrap long code spans inside table cells", State: protocol.PullStateOpen, Draft: true, URL: "https://github.com/glitched/nova/pull/211", Author: "nelson", HeadBranch: "feat/markdown-polish", BaseBranch: "main", Mergeable: "UNKNOWN", LinkedThreadID: galleryChatThread, Additions: 61, Deletions: 18, ChangedFiles: 3, CreatedAt: ago(2 * time.Hour), UpdatedAt: ago(20 * time.Minute)},
		{ID: "glitched/hub-relay#58", ProjectID: "proj-hub", RepoFullName: "glitched/hub-relay", Number: 58, Title: "fix: exponential backoff with jitter on reconnect", State: protocol.PullStateOpen, URL: "https://github.com/glitched/hub-relay/pull/58", Author: "devon", HeadBranch: "fix/reconnect-backoff", BaseBranch: "main", Mergeable: "CONFLICTING", ReviewDecision: "CHANGES_REQUESTED", Reviewers: []string{"nelson"}, Additions: 97, Deletions: 22, ChangedFiles: 4, Checks: []protocol.PullCheck{{Name: "test", Status: "completed", Conclusion: "failure"}}, CreatedAt: ago(3 * 24 * time.Hour), UpdatedAt: ago(5 * time.Hour)},
		{ID: "glitched/nova#205", ProjectID: "proj-nova", RepoFullName: "glitched/nova", Number: 205, Title: "refactor: split diff parser into hunks and lines", State: protocol.PullStateMerged, URL: "https://github.com/glitched/nova/pull/205", Author: "nelson", HeadBranch: "refactor/diff-parser", BaseBranch: "main", LinkedThreadID: "th-diffparse", Additions: 210, Deletions: 304, ChangedFiles: 6, CreatedAt: ago(3 * 24 * time.Hour), UpdatedAt: ago(26 * time.Hour)},
	}
}

func galleryAutomations() []protocol.Automation {
	return []protocol.Automation{
		{ID: galleryAutomationID, Name: "Nightly dependency sweep", Description: "Bump Go modules, run tests, open a PR when green", ProjectID: "proj-nova", Prompt: "Update go.mod dependencies, run go test ./..., and open a PR if everything passes.", CronExpr: "0 3 * * *", Timezone: "America/Los_Angeles", Enabled: true, ProviderID: "codex", ModelID: "gpt-5.3-codex", NextRunAt: agoPtr(-11 * time.Hour), LastRunAt: agoPtr(13 * time.Hour), LastRunStatus: "succeeded", CreatedAt: ago(30 * 24 * time.Hour), UpdatedAt: ago(13 * time.Hour)},
		{ID: "auto-triage", Name: "Morning issue triage", Description: "Label and prioritize new issues", ProjectID: "proj-nova", Prompt: "Triage issues created since yesterday. Set priority and labels.", CronExpr: "30 8 * * 1-5", Enabled: true, ProviderID: "claude", ModelID: "claude-opus-4-6", NextRunAt: agoPtr(-17 * time.Hour), LastRunAt: agoPtr(7 * time.Hour), LastRunStatus: "failed", CreatedAt: ago(14 * 24 * time.Hour), UpdatedAt: ago(7 * time.Hour)},
		{ID: "auto-relay-health", Name: "Relay health report", Description: "Weekly latency and error summary", ProjectID: "proj-hub", Prompt: "Summarize relay p50/p99 latency and error rates for the past week.", CronExpr: "0 9 * * 1", Enabled: false, ProviderID: "claude", ModelID: "claude-opus-4-6", LastRunAt: agoPtr(8 * 24 * time.Hour), LastRunStatus: "succeeded", CreatedAt: ago(40 * 24 * time.Hour), UpdatedAt: ago(8 * 24 * time.Hour)},
	}
}

func galleryAutomationRuns() []protocol.AutomationRun {
	return []protocol.AutomationRun{
		{ID: "ar-5", AutomationID: galleryAutomationID, ThreadID: "th-nightly", Trigger: "schedule", Status: protocol.AutomationRunSucceeded, StartedAt: ago(13 * time.Hour), FinishedAt: agoPtr(12*time.Hour + 41*time.Minute)},
		{ID: "ar-4", AutomationID: galleryAutomationID, Trigger: "schedule", Status: protocol.AutomationRunFailed, Error: "go test: 2 failures in internal/hub", StartedAt: ago(37 * time.Hour), FinishedAt: agoPtr(36*time.Hour + 50*time.Minute)},
		{ID: "ar-3", AutomationID: galleryAutomationID, Trigger: "manual", Status: protocol.AutomationRunSucceeded, StartedAt: ago(50 * time.Hour), FinishedAt: agoPtr(49*time.Hour + 30*time.Minute)},
	}
}

func galleryDriveEntries() []protocol.DriveEntry {
	e := func(p string, dir bool, size int64) protocol.DriveEntry {
		return protocol.DriveEntry{VolumeID: galleryVolumeID, Path: p, IsDir: dir, Size: size, UpdatedAt: ago(26 * time.Hour)}
	}
	return []protocol.DriveEntry{
		e("design", true, 0),
		e("design/sidebar-density.md", false, 6120),
		e("design/tokens.md", false, 4410),
		e("notes", true, 0),
		e("notes/roadmap.md", false, 9821),
		e("notes/release-checklist.md", false, 3302),
		e("research", true, 0),
		e("research/competitors.md", false, 12040),
		e("README.md", false, 2210),
		e("screenshots.png", false, 10320),
	}
}

func galleryFileEntries() []protocol.FileEntry {
	f := func(p string, dir bool, git string) protocol.FileEntry {
		name := p[strings.LastIndex(p, "/")+1:]
		return protocol.FileEntry{Name: name, Path: p, IsDir: dir, GitStatus: git, Size: 2048, ModTime: ago(time.Hour)}
	}
	return []protocol.FileEntry{
		f("cmd", true, ""),
		f("cmd/nova", true, ""),
		f("cmd/nova/main.go", false, ""),
		f("cmd/nova/gui.go", false, ""),
		f("internal", true, ""),
		f("internal/ui", true, ""),
		f("internal/ui/markdown", true, ""),
		f("internal/ui/markdown/table.go", false, "M"),
		f("internal/ui/markdown/view.go", false, "M"),
		f("internal/ui/markdown/code.go", false, "M"),
		f("internal/ui/markdown/table_wrap_test.go", false, "?"),
		f("internal/ui/thread", true, ""),
		f("internal/ui/thread/timeline.go", false, ""),
		f("internal/ui/thread/composer.go", false, ""),
		f("internal/ui/shell", true, ""),
		f("internal/ui/shell/sidebar.go", false, ""),
		f("go.mod", false, ""),
		f("README.md", false, ""),
	}
}

func galleryDiffFiles() []protocol.DiffFile {
	files := []protocol.DiffFile{
		{Path: "internal/ui/markdown/table.go", Status: "modified", Additions: 38, Deletions: 9, Patch: `@@ -112,14 +112,22 @@ func layoutTable(c *ui.Context, t *Table, width float32) []float32 {
 	cols := make([]float32, t.NumCols)
-	for i := range cols {
-		cols[i] = width / float32(t.NumCols)
-	}
+	// Measure the widest unbreakable run in each column first.
+	minW := measureMinWidths(c, t)
+	free := width
+	for i, w := range minW {
+		cols[i] = w
+		free -= w
+	}
+	if free > 0 {
+		distribute(cols, free, t.Weights())
+	}
 	return cols
 }
`},
		{Path: "internal/ui/markdown/code.go", Status: "modified", Additions: 17, Deletions: 9, Patch: `@@ -40,9 +40,17 @@ func codeBlock(c *ui.Context, src string, lang string) ui.Element {
-	return ui.Text(c, src).Font(mono).SingleLine()
+	block := ui.Column(c).Padding(12).Background(tk.Code)
+	block.Children(func() {
+		for _, line := range strings.Split(src, "\n") {
+			ui.Text(c, line).Font(mono).Wrap(wrapMode)
+		}
+	})
+	return block
`},
		{Path: "internal/ui/markdown/table_wrap_test.go", Status: "added", Additions: 6, Deletions: 0, Patch: `@@ -0,0 +1,6 @@
+func TestTableWrapsWideCodeSpans(t *testing.T) {
+	tt := ui.NewTester(tableView(wideFixture), 480, 320)
+	if !tt.HasText("internal/ui/markdown/table.go") {
+		t.Fatal("expected code span to wrap, not clip")
+	}
+}
`},
	}
	for i := range files {
		files[i].OldContent, files[i].NewContent = hunkSides(files[i].Patch)
		files[i].Patch = ""
	}
	return files
}

// hunkSides splits a single unified-diff hunk into its old and new file text.
func hunkSides(hunk string) (oldText, newText string) {
	var o, n strings.Builder
	for _, line := range strings.Split(strings.TrimSuffix(hunk, "\n"), "\n") {
		switch {
		case strings.HasPrefix(line, "@@"):
		case strings.HasPrefix(line, "-"):
			o.WriteString(line[1:] + "\n")
		case strings.HasPrefix(line, "+"):
			n.WriteString(line[1:] + "\n")
		default:
			ctx := strings.TrimPrefix(line, " ") + "\n"
			o.WriteString(ctx)
			n.WriteString(ctx)
		}
	}
	return o.String(), n.String()
}

func galleryProviders() []protocol.ProviderInfo {
	caps := protocol.ProviderCapabilities{Streaming: true, Reasoning: true, ToolUse: true, Images: true, SteerInFlight: true, EffortLevels: []string{"low", "medium", "high"}, PermissionModes: []string{"supervised", "auto_edit", "full_access", "plan"}}
	checked := ago(10 * time.Minute)
	return []protocol.ProviderInfo{
		{ID: "claude", Name: "Claude Code", Version: "2.4.1", BinaryPath: "/usr/local/bin/claude", Available: true, Authenticated: true, AccountLabel: "dev@example.com", PlanLabel: "Max", DefaultModel: "claude-opus-4-6", Capabilities: caps, CheckedAt: &checked, Models: []protocol.ModelInfo{
			{ID: "claude-opus-4-6", ProviderID: "claude", Name: "Claude Opus 4.6", Family: "opus", ContextWindow: 200_000, SupportsImages: true, SupportsEffort: true, Speeds: []protocol.ModelSpeed{protocol.ModelSpeedStandard, protocol.ModelSpeedFast}, Enabled: true, Favorite: true},
			{ID: "claude-sonnet-4-6", ProviderID: "claude", Name: "Claude Sonnet 4.6", Family: "sonnet", ContextWindow: 200_000, SupportsImages: true, SupportsEffort: true, Enabled: true},
			{ID: "claude-haiku-4-5", ProviderID: "claude", Name: "Claude Haiku 4.5", Family: "haiku", ContextWindow: 200_000, SupportsImages: true, Enabled: true},
		}},
		{ID: "codex", Name: "Codex", Version: "0.98.0", BinaryPath: "/usr/local/bin/codex", Available: true, Authenticated: true, AccountLabel: "dev@example.com", PlanLabel: "Pro", DefaultModel: "gpt-5.3-codex", Capabilities: caps, CheckedAt: &checked, Models: []protocol.ModelInfo{
			{ID: "gpt-5.3-codex", ProviderID: "codex", Name: "GPT-5.3 Codex", Family: "gpt-5", ContextWindow: 400_000, SupportsImages: true, SupportsEffort: true, Enabled: true, Favorite: true},
			{ID: "gpt-5.3", ProviderID: "codex", Name: "GPT-5.3", Family: "gpt-5", ContextWindow: 400_000, SupportsEffort: true, Enabled: true},
		}},
		{ID: "gemini", Name: "Gemini CLI", Available: false, Error: "gemini not found on PATH", Capabilities: protocol.ProviderCapabilities{}},
	}
}

// seedGalleryChat builds the long settled conversation that ends in a
// pending approval: user turns, assistant markdown with headings, lists, a
// table and code, reasoning, tool clusters, diff cards, and an error row.
func seedGalleryChat(st *state.AppState) {
	tid := galleryChatThread
	exit0, exit1 := 0, 1
	msg := func(id, run string, role protocol.MessageRole, status, text string, at time.Duration) protocol.Message {
		return protocol.Message{ID: id, ThreadID: tid, RunID: run, Role: role, Status: status, Text: text, ModelID: "claude-opus-4-6", CreatedAt: ago(at), UpdatedAt: ago(at)}
	}
	m := []protocol.Message{
		msg("m1", "", protocol.RoleUser, "complete", "Tables in assistant replies clip wide code spans, and long code blocks never wrap. Can you fix both in `internal/ui/markdown` and add a test?", 52*time.Minute),
		msg("m2", "run-chat-1", protocol.RoleAssistant, "complete", galleryAssistantReply1, 50*time.Minute),
		msg("m3", "", protocol.RoleUser, "complete", "Looks good. Go with option B, but keep horizontal scroll for blocks over 200 columns.", 30*time.Minute),
		msg("m4", "run-chat-2", protocol.RoleAssistant, "complete", galleryAssistantReply2, 28*time.Minute),
		msg("m5", "run-chat-2b", protocol.RoleAssistant, "error", "Provider rate limit exceeded. Retrying in 30s.", 22*time.Minute),
		msg("m6", "", protocol.RoleUser, "complete", "Retry worked. Now push the branch and open a draft PR.", 6*time.Minute),
		msg("m7", "run-chat-3", protocol.RoleAssistant, "complete", "Tests pass locally. I need approval to push `feat/markdown-polish` to origin before I can open the draft PR.", 4*time.Minute),
	}
	m[1].Reasoning = "The table layout splits width evenly, so a column holding a long code span gets the same share as a one-word column. Measure min widths first, then distribute free space by weight. For code blocks the Text is SingleLine, so wrapping never happens."
	m[1].Parts = []protocol.ContentPart{{Type: "diff_ref", Path: "internal/ui/markdown/table.go"}}
	m[1].Usage = &protocol.TokenUsage{TotalTokens: 18_240}
	m[3].Reasoning = "Option B: wrap by default, fall back to horizontal scroll past 200 columns."
	m[3].Parts = []protocol.ContentPart{{Type: "diff_ref", Path: "internal/ui/markdown/code.go"}, {Type: "diff_ref", Path: "internal/ui/markdown/table_wrap_test.go"}}
	m[3].Usage = &protocol.TokenUsage{TotalTokens: 9_870}
	st.ActiveMessages[tid] = m

	item := func(id, run, msgID string, ord int, kind protocol.TurnItemKind, tool, title, input, out string, exit *int, ms int64, paths ...string) protocol.TurnItem {
		return protocol.TurnItem{ID: id, ThreadID: tid, RunID: run, MessageID: msgID, Ordinal: ord, Kind: kind, Phase: protocol.TurnPhaseDone, ToolName: tool, Title: title, InputSummary: input, OutputPreview: out, ExitCode: exit, DurationMs: ms, TouchedPaths: paths, JournalLength: 512, CreatedAt: ago(50 * time.Minute), UpdatedAt: ago(50 * time.Minute)}
	}
	st.ActiveTurnItems[tid] = []protocol.TurnItem{
		item("ti-1", "run-chat-1", "m2", 1, protocol.TurnItemSearch, "grep", "Search for layoutTable", "layoutTable", "internal/ui/markdown/table.go:112", nil, 80),
		item("ti-2", "run-chat-1", "m2", 2, protocol.TurnItemFileRead, "read_file", "Read table.go", "internal/ui/markdown/table.go", "", nil, 30, "internal/ui/markdown/table.go"),
		item("ti-3", "run-chat-1", "m2", 3, protocol.TurnItemFileEdit, "edit_file", "Update table.go", "", "", nil, 120, "internal/ui/markdown/table.go"),
		item("ti-4", "run-chat-1", "m2", 4, protocol.TurnItemCommand, "bash", "go test ./internal/ui/markdown", "go test ./internal/ui/markdown", "--- FAIL: TestTableLayout (0.01s)", &exit1, 2410),
		item("ti-5", "run-chat-2", "m4", 1, protocol.TurnItemFileEdit, "edit_file", "Update code.go", "", "", nil, 140, "internal/ui/markdown/code.go"),
		item("ti-6", "run-chat-2", "m4", 2, protocol.TurnItemFileEdit, "write_file", "Create table_wrap_test.go", "", "", nil, 60, "internal/ui/markdown/table_wrap_test.go"),
		item("ti-7", "run-chat-2", "m4", 3, protocol.TurnItemCommand, "bash", "go test ./internal/ui/markdown", "go test ./internal/ui/markdown", "ok  \tglitched-nova/internal/ui/markdown\t0.412s", &exit0, 1980),
		item("ti-8", "run-chat-3", "m7", 1, protocol.TurnItemCommand, "bash", "go test ./...", "go test ./...", "ok  \tglitched-nova/...\t(41 packages)", &exit0, 38200),
	}
	st.CommandOutputs[state.ItemKey{ThreadID: tid, ItemID: "ti-7"}] = state.CommandOutput{Text: "ok  \tglitched-nova/internal/ui/markdown\t0.412s"}
	st.ActiveRequests[tid] = []protocol.RuntimeRequest{{
		ID: "req-push", ThreadID: tid, RunID: "run-chat-3", Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending,
		Title: "Allow shell command", ToolName: "bash", Command: "git push -u origin feat/markdown-polish", Description: "Push the branch so the draft PR can be opened", CreatedAt: ago(4 * time.Minute),
	}}
}

// seedGalleryStream builds a thread whose assistant reply is still streaming
// with a running tool.
func seedGalleryStream(st *state.AppState) {
	tid := galleryStreamThread
	st.ActiveMessages[tid] = []protocol.Message{
		{ID: "s1", ThreadID: tid, Role: protocol.RoleUser, Status: "complete", Text: "Add a review queue to the Pulls page. PRs where I'm a requested reviewer go first, oldest request first. Add j/k navigation.", CreatedAt: ago(38 * time.Minute), UpdatedAt: ago(38 * time.Minute)},
		{ID: "s2", ThreadID: tid, RunID: "run-stream-1", Role: protocol.RoleAssistant, Status: "streaming", ModelID: "gpt-5.3-codex", Reasoning: "Need a sort key: requested-review timestamp, then PR number. Rows reuse pullRow.", Text: "## Plan\n\n1. Add `reviewQueue(st)` that filters PRs where you are a requested reviewer.\n2. Sort by request time, oldest first.\n3. Render the queue above the PR list with a count badge.\n\nI have the model in place. Now wiring the row renderer:\n\n```go\nfunc reviewQueue(st *state.AppState) []protocol.PullRequest {\n\tvar q []protocol.PullRequest\n\tfor _, pr := range st.Pulls {\n\t\tif slices.Contains(pr.Reviewers, st.Me()) {\n\t\t\tq = append(q, pr)\n", CreatedAt: ago(37 * time.Minute), UpdatedAt: ago(time.Minute)},
	}
	exit0 := 0
	st.ActiveTurnItems[tid] = []protocol.TurnItem{
		{ID: "st-1", ThreadID: tid, RunID: "run-stream-1", MessageID: "s2", Ordinal: 1, Kind: protocol.TurnItemFileRead, Phase: protocol.TurnPhaseDone, ToolName: "read_file", Title: "Read pulls.go", TouchedPaths: []string{"internal/ui/pages/pulls.go"}, DurationMs: 40, CreatedAt: ago(36 * time.Minute)},
		{ID: "st-2", ThreadID: tid, RunID: "run-stream-1", MessageID: "s2", Ordinal: 2, Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone, ToolName: "bash", Title: "go build ./...", ExitCode: &exit0, DurationMs: 5200, CreatedAt: ago(30 * time.Minute)},
		{ID: "st-3", ThreadID: tid, RunID: "run-stream-1", MessageID: "s2", Ordinal: 3, Kind: protocol.TurnItemFileEdit, Phase: protocol.TurnPhaseRunning, ToolName: "edit_file", Title: "Update pulls.go", TouchedPaths: []string{"internal/ui/pages/pulls.go"}, CreatedAt: ago(time.Minute)},
	}
}

const galleryAssistantReply1 = `## What is wrong

Two separate bugs cause what you see:

1. **Tables** split width evenly across columns, so a column with a long code span gets the same share as a one-word column.
2. **Code blocks** render each block as one ` + "`SingleLine`" + ` text, so lines never wrap.

## Options

| Option | Tables | Code blocks | Risk |
| --- | --- | --- | --- |
| A | Min-width pass | Horizontal scroll only | Low |
| B | Min-width pass | Wrap, scroll past 200 cols | Medium |
| C | Full auto layout | Always wrap | High |

I recommend **B**. It fixes clipping without a full layout rewrite.

### First pass at the table fix

` + "```go" + `
func layoutTable(c *ui.Context, t *Table, width float32) []float32 {
	minW := measureMinWidths(c, t)
	free := width
	for i, w := range minW {
		cols[i] = w
		free -= w
	}
	if free > 0 {
		distribute(cols, free, t.Weights())
	}
	return cols
}
` + "```" + `

> [!WARNING]
> ` + "`TestTableLayout`" + ` fails with this change because it asserts equal column widths. I will update it once you pick an option.
`

const galleryAssistantReply2 = `Done. Option B is in place.

- Code blocks wrap at the container width.
- Blocks with any line over **200 columns** keep horizontal scroll.
- ` + "`table_wrap_test.go`" + ` covers the wide code span case.

` + "```diff" + `
-	return ui.Text(c, src).Font(mono).SingleLine()
+	block := ui.Column(c).Padding(12).Background(tk.Code)
` + "```" + `

All markdown tests pass.
`

const galleryRoadmapMarkdown = `# Nova roadmap

## Now

- Markdown polish: tables, code wrapping, alerts
- PR review queue on the Pulls page
- Sidebar density pass

## Next

| Area | Goal | Owner |
| --- | --- | --- |
| Hub relay | Reconnect with jitter | devon |
| Drive | Inline diff between versions | nelson |
| Issues | Board swimlanes by project | maya |

## Later

1. Multi-window support
2. Shared captains across hubs
3. Plugin API for custom panes

> [!NOTE]
> Dates move. Check the Release Captain thread for the current cut.
`
