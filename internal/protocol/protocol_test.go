package protocol

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func roundTrip[T any](t *testing.T, in T) T {
	t.Helper()
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("marshal %T: %v", in, err)
	}
	var out T
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("unmarshal %T (%s): %v", in, string(b), err)
	}
	return out
}

func TestRPCEnvelopeRoundTrip(t *testing.T) {
	paramsRaw, err := MarshalParams(ThreadListParams{
		ProjectID: "proj_1",
		Query:     "auth",
		Limit:     50,
	})
	if err != nil {
		t.Fatalf("MarshalParams: %v", err)
	}
	req := Request{
		ID:        42,
		Method:    MethodThreadList,
		Params:    paramsRaw,
		CommandID: "cmd_abc",
	}
	gotReq := roundTrip(t, req)
	if gotReq.ID != 42 || gotReq.Method != MethodThreadList || gotReq.CommandID != "cmd_abc" {
		t.Fatalf("unexpected request: %+v", gotReq)
	}
	var decodedParams ThreadListParams
	if err := UnmarshalParams(gotReq.Params, &decodedParams); err != nil {
		t.Fatalf("UnmarshalParams: %v", err)
	}
	if decodedParams.ProjectID != "proj_1" || decodedParams.Query != "auth" || decodedParams.Limit != 50 {
		t.Fatalf("unexpected decoded params: %+v", decodedParams)
	}

	okResp, err := NewOKResponse(42, OKResult{OK: true})
	if err != nil {
		t.Fatalf("NewOKResponse: %v", err)
	}
	gotOK := roundTrip(t, okResp)
	if gotOK.ID != 42 || gotOK.Err != nil || gotOK.Done {
		t.Fatalf("unexpected ok response: %+v", gotOK)
	}

	itemResp, err := NewStreamItem(42, RealtimeEvent{
		Type: RealtimeHint,
		Hint: &HintEvent{
			Seq:       10,
			Table:     TableThreads,
			Op:        HintUpdate,
			EntityID:  "thr_1",
			Scopes:    HintScopes{ThreadID: "thr_1", ProjectID: "proj_1"},
			Timestamp: time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC),
		},
	})
	if err != nil {
		t.Fatalf("NewStreamItem: %v", err)
	}
	gotItem := roundTrip(t, itemResp)
	if gotItem.ID != 42 || len(gotItem.Item) == 0 {
		t.Fatalf("unexpected stream item: %+v", gotItem)
	}

	doneResp := roundTrip(t, NewStreamDone(42))
	if !doneResp.Done || doneResp.ID != 42 {
		t.Fatalf("unexpected done response: %+v", doneResp)
	}

	errResp := roundTrip(t, NewErrorResponse(42, NewRPCError(ErrCodeNotFound, "thread missing", false)))
	if errResp.Err == nil || errResp.Err.Code != ErrCodeNotFound || errResp.Err.Error() != "thread missing" {
		t.Fatalf("unexpected err response: %+v", errResp)
	}

	cancel := roundTrip(t, NewCancel(42))
	if cancel.ID != 42 || !cancel.Cancel {
		t.Fatalf("unexpected cancel frame: %+v", cancel)
	}

	ack := roundTrip(t, NewAck(42, 8))
	if ack.ID != 42 || ack.Ack != 8 {
		t.Fatalf("unexpected ack frame: %+v", ack)
	}
}

func TestMethodScopes(t *testing.T) {
	if got := RequiredScope(MethodMemorySave); got != ScopeAgent {
		t.Fatalf("memory.save scope = %q, want %q", got, ScopeAgent)
	}
	if got := RequiredScope(MethodAutomationUpdate); got != ScopeAgent {
		t.Fatalf("automation.update scope = %q, want %q", got, ScopeAgent)
	}
	if got := RequiredScope(MethodThreadNotify); got != ScopeAgent {
		t.Fatalf("thread.notify scope = %q, want %q", got, ScopeAgent)
	}
	if got := RequiredScope(MethodDaemonShutdown); got != ScopeFull {
		t.Fatalf("daemon.shutdown scope = %q, want %q", got, ScopeFull)
	}
	if got := RequiredScope(MethodSettingsUpdate); got != ScopeFull {
		t.Fatalf("settings.update scope = %q, want %q", got, ScopeFull)
	}
	// They have the key for notifications, and where the user's phones are.
	for _, m := range []string{MethodPushStatus, MethodPushSetKeys, MethodPushRemoveKeys, MethodPushSetAppleKey, MethodPushRemoveAppleKey, MethodPushRegister, MethodPushUnregister, MethodPushTest, MethodPushSignOut} {
		if got := RequiredScope(m); got != ScopeFull {
			t.Fatalf("%s scope = %q, want %q", m, got, ScopeFull)
		}
	}
	// Agents work in folders that the user chose.
	if got := RequiredScope(MethodProjectSetFolder); got != ScopeFull {
		t.Fatalf("project.setFolder scope = %q, want %q", got, ScopeFull)
	}
	// Turning it on publishes what is private, so only the user may.
	for _, m := range []string{MethodProjectGitHubSyncOffer, MethodProjectGitHubSyncStart, MethodProjectGitHubSyncStop} {
		if got := RequiredScope(m); got != ScopeFull {
			t.Fatalf("%s scope = %q, want %q", m, got, ScopeFull)
		}
	}
}

func TestCoreModelsRoundTrip(t *testing.T) {
	now := time.Date(2026, 11, 29, 1, 2, 3, 0, time.UTC)
	exitZero := 0

	bootstrap := BootstrapConfig{
		HTTPURL:         "http://127.0.0.1:27480",
		WSURL:           "ws://127.0.0.1:27480/ws",
		SocketPath:      "/tmp/novad.sock",
		Token:           "secret-token",
		Scope:           ScopeFull,
		ProtocolVersion: ProtocolVersion,
		Daemon: DaemonInfo{
			Version:         "0.1.0",
			ProtocolVersion: ProtocolVersion,
			PID:             1234,
			DataDir:         "/Users/test/.glitched-nova",
			HTTPURL:         "http://127.0.0.1:27480",
			WSURL:           "ws://127.0.0.1:27480/ws",
			StartedAt:       now,
		},
	}
	if got := roundTrip(t, bootstrap); !reflect.DeepEqual(got, bootstrap) {
		t.Fatalf("BootstrapConfig mismatch:\ngot:  %+v\nwant: %+v", got, bootstrap)
	}

	health := HealthStatus{
		Ready:           true,
		Version:         "0.1.0",
		ProtocolVersion: ProtocolVersion,
		PID:             1234,
		UptimeSeconds:   42,
		ActiveRuns:      2,
		ActiveTerminals: 1,
		CheckedAt:       now,
	}
	if got := roundTrip(t, health); !reflect.DeepEqual(got, health) {
		t.Fatalf("HealthStatus mismatch")
	}

	proj := Project{
		ID:            "proj_1",
		Name:          "glitched-nova",
		Code:          "NOVA",
		RootPath:      "/Users/test/Projects/glitched-nova",
		DefaultBranch: "main",
		Repos: []ProjectRepo{{
			ID:           "repo_1",
			ProjectID:    "proj_1",
			Name:         "glitched-nova",
			RepoFullName: "acme/glitched-nova",
			LocalPath:    "/Users/test/Projects/glitched-nova",
			BaseBranch:   "main",
			Mode:         "worktree",
		}},
		Setup: &ProjectSetup{
			ProjectID: "proj_1",
			Version:   1,
			Hooks:     []ProjectSetupHook{{Name: "deps", Command: "go mod download"}},
			UpdatedAt: now,
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if got := roundTrip(t, proj); !reflect.DeepEqual(got, proj) {
		t.Fatalf("Project mismatch")
	}

	thread := Thread{
		ID:             "thr_1",
		Code:           "NOVA-1",
		Kind:           ThreadKindCaptain,
		ProjectID:      "proj_1",
		Title:          "Release Captain",
		CaptainMeta:    &CaptainMeta{Alias: "cap", AvatarEmoji: "🦫", CrewIDs: []string{"thr_2"}},
		FolderID:       "fld_1",
		Tags:           []string{"tag_1"},
		Pinned:         true,
		UnreadCount:    3,
		Status:         ThreadStatusWorking,
		ProviderID:     "claude",
		ModelID:        "claude-sonnet-4-6",
		Effort:         EffortHigh,
		PermissionMode: PermissionSupervised,
		WorktreePath:   "/Users/test/.glitched-nova/worktrees/glitched-nova/release",
		Branch:         "glitched-nova/release",
		DiffStat:       &DiffStat{FilesChanged: 4, Additions: 120, Deletions: 18},
		ContextUsage: &ContextUsage{
			UsedTokens:      45000,
			LimitTokens:     200000,
			CompactAtTokens: 160000,
			PercentUsed:     22.5,
			Segments:        []ContextSegment{{Label: "messages", Tokens: 30000}},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if got := roundTrip(t, thread); !reflect.DeepEqual(got, thread) {
		t.Fatalf("Thread mismatch")
	}

	msg := Message{
		ID:            "msg_1",
		ThreadID:      "thr_1",
		RunID:         "run_1",
		Role:          RoleUser,
		Status:        "complete",
		Text:          "Implement protocol",
		ActiveVersion: 1,
		VersionCount:  2,
		Versions: []MessageVersion{
			{VersionID: "v0", Index: 0, Text: "Draft", CreatedAt: now},
			{VersionID: "v1", Index: 1, Text: "Implement protocol", CreatedAt: now},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if got := roundTrip(t, msg); !reflect.DeepEqual(got, msg) {
		t.Fatalf("Message mismatch")
	}

	turnItem := TurnItem{
		ID:            "item_1",
		ThreadID:      "thr_1",
		RunID:         "run_1",
		Ordinal:       1,
		Kind:          TurnItemCommand,
		Phase:         TurnPhaseDone,
		ToolName:      "bash",
		Title:         "go test ./...",
		ExitCode:      &exitZero,
		DurationMs:    412,
		JournalOffset: 4096,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if got := roundTrip(t, turnItem); !reflect.DeepEqual(got, turnItem) {
		t.Fatalf("TurnItem mismatch")
	}

	req := RuntimeRequest{
		ID:       "req_1",
		ThreadID: "thr_1",
		RunID:    "run_1",
		Kind:     RequestKindClarify,
		Status:   RequestStatusResolved,
		Title:    "Choose SQLite driver",
		Questions: []ClarifyQuestion{{
			ID:     "q1",
			Prompt: "Driver?",
			Options: []ClarifyOption{
				{ID: "plugins", Label: "plugins/sqlite", Recommended: true},
				{ID: "modernc", Label: "modernc.org/sqlite"},
			},
		}},
		Resolution: &RuntimeRequestResolution{
			Decision: "submit",
			Answers:  map[string][]string{"q1": {"plugins"}},
		},
		CreatedAt:  now,
		ResolvedAt: &now,
	}
	if got := roundTrip(t, req); !reflect.DeepEqual(got, req) {
		t.Fatalf("RuntimeRequest mismatch")
	}

	// Verify remaining domain structs round-trip cleanly.
	_ = roundTrip(t, EnvVar{ID: "env_1", Scope: EnvScopeProject, ScopeID: "proj_1", Key: "FOO", Value: "bar", CreatedAt: now, UpdatedAt: now})
	_ = roundTrip(t, Worktree{ID: "wt_1", ProjectID: "proj_1", Name: "feat", Path: "/tmp/wt", RepoPath: "/tmp/repo", Branch: "glitched-nova/feat", CreatedAt: now, UpdatedAt: now})
	_ = roundTrip(t, CheckoutInfo{Path: "/tmp/repo", Branch: "main", Dirty: true})
	_ = roundTrip(t, Run{ID: "run_1", ThreadID: "thr_1", Ordinal: 1, ProviderID: "claude", ModelID: "claude-sonnet-4-6", Status: RunStatusCompleted, Usage: &TokenUsage{InputTokens: 100, OutputTokens: 50, TotalTokens: 150}, StartedAt: now})
	_ = roundTrip(t, QueuedMessage{ID: "qm_1", ThreadID: "thr_1", Text: "follow up", Mode: "queue", CreatedAt: now})
	_ = roundTrip(t, Folder{ID: "fld_1", Name: "Backend", Position: 0, ThreadIDs: []string{"thr_1"}, CreatedAt: now, UpdatedAt: now})
	_ = roundTrip(t, Tag{ID: "tag_1", Name: "p0", Color: "#ef4444", CreatedAt: now, UpdatedAt: now})
	_ = roundTrip(t, Checkpoint{ID: "ck_1", ThreadID: "thr_1", RunID: "run_1", TurnIndex: 1, TreeSHA: "abc", BaseSHA: "def", CreatedAt: now})
	_ = roundTrip(t, TurnDiff{TurnIndex: 1, FromSHA: "def", ToSHA: "abc", Stats: DiffStat{FilesChanged: 1, Additions: 5}, CreatedAt: now})
	_ = roundTrip(t, GitStatus{WorktreePath: "/tmp/wt", Branch: "main", Clean: false, Modified: []string{"main.go"}})
	_ = roundTrip(t, DiffFile{Path: "main.go", Status: "modified", Additions: 5, Deletions: 1, Patch: "@@ -1 +1 @@"})
	_ = roundTrip(t, FileEntry{Name: "main.go", Path: "cmd/nova/main.go", Size: 512, ModTime: now})
	_ = roundTrip(t, FileContent{Path: "cmd/nova/main.go", Kind: "text", Content: "package main", Size: 12})
	_ = roundTrip(t, SearchResult{Query: "main", Files: []string{"cmd/nova/main.go"}, Matches: []SearchMatch{{Path: "cmd/nova/main.go", Line: 1, LineText: "package main"}}})
	_ = roundTrip(t, ListeningPort{Port: 3000, Host: "127.0.0.1", URL: "http://127.0.0.1:3000", PID: 99, Workspace: true})
	_ = roundTrip(t, TerminalSession{ID: "term_1", Cwd: "/tmp", Cols: 120, Rows: 40, Running: true, CreatedAt: now})
	_ = roundTrip(t, TerminalEvent{TerminalID: "term_1", Seq: 1, Kind: TerminalEventData, DataBase64: "aGVsbG8=", Timestamp: now})
	_ = roundTrip(t, ProviderInfo{ID: "claude", Name: "Claude Code", Available: true, Authenticated: true, Capabilities: ProviderCapabilities{Streaming: true, ToolUse: true}, Models: []ModelInfo{{ID: "claude-sonnet-4-6", ProviderID: "claude", Name: "Claude Sonnet 4.6", Enabled: true}}})
	_ = roundTrip(t, ImportCandidate{ID: "imp_1", Source: "claude", SourcePath: "~/.claude/projects/x.jsonl", Title: "Old chat", MessageCount: 12, UpdatedAt: now})
	_ = roundTrip(t, ImportResult{ImportedCount: 1, ThreadIDs: []string{"thr_9"}})
	_ = roundTrip(t, Issue{ID: "iss_1", Code: "CAP-1", Number: 1, Title: "Build shell", StateID: "st_1", Priority: IssuePriorityHigh, Relations: []IssueRelation{{ID: "rel_1", IssueID: "iss_1", TargetIssueID: "iss_2", Kind: IssueRelationBlocks, CreatedAt: now}}, CreatedAt: now, UpdatedAt: now})
	_ = roundTrip(t, IssueState{ID: "st_1", Name: "In Progress", Category: IssueCategoryStarted, Color: "#3b82f6", Position: 1})
	_ = roundTrip(t, IssueLabel{ID: "lbl_1", Name: "ui", Color: "#8b5cf6"})
	_ = roundTrip(t, IssueComment{ID: "cmt_1", IssueID: "iss_1", Author: "nelson", Body: "Looks good", CreatedAt: now, UpdatedAt: now})
	_ = roundTrip(t, PullRequest{ID: "acme/nova#1", RepoFullName: "acme/nova", Number: 1, Title: "Scaffold", State: PullStateOpen, URL: "https://github.com/acme/nova/pull/1", Author: "nelson", HeadBranch: "feat", BaseBranch: "main", Checks: []PullCheck{{Name: "test", Status: "completed", Conclusion: "success"}}, Reviews: []PullReview{{ID: "rev_1", Author: "bot", State: "APPROVED", SubmittedAt: now}}, CreatedAt: now, UpdatedAt: now})
	_ = roundTrip(t, PullComment{ID: "pc_1", Author: "nelson", Body: "Nice", Path: "main.go", Line: 10, CreatedAt: now, UpdatedAt: now})
	_ = roundTrip(t, PullDiffFile{DiffFile: DiffFile{Path: "main.go", Status: "added", Additions: 20}, Viewed: true})
	_ = roundTrip(t, Automation{ID: "auto_1", Name: "Nightly audit", Prompt: "Run tests", CronExpr: "0 2 * * *", Enabled: true, CreatedAt: now, UpdatedAt: now})
	_ = roundTrip(t, AutomationRun{ID: "ar_1", AutomationID: "auto_1", Trigger: "schedule", Status: AutomationRunSucceeded, StartedAt: now})
	_ = roundTrip(t, DriveVolume{ID: "vol_1", Scope: DriveScopeUser, Name: "Personal", CurrentVersion: 2, CreatedAt: now, UpdatedAt: now})
	_ = roundTrip(t, DriveEntry{VolumeID: "vol_1", Path: "notes.md", Size: 42, UpdatedAt: now})
	_ = roundTrip(t, DriveVersion{ID: "dv_1", VolumeID: "vol_1", Version: 2, CreatedAt: now})
	_ = roundTrip(t, Attachment{ID: "att_1", Filename: "screen.png", MimeType: "image/png", Size: 1024, SHA256: "deadbeef", CreatedAt: now})
	_ = roundTrip(t, MemoryTopic{ID: "mem_1", Scope: MemoryScopeUser, File: "prefs.md", Title: "Preferences", Body: "Use Go.", CreatedAt: now, UpdatedAt: now})
	_ = roundTrip(t, Skill{ID: "sk_1", Name: "mygo", Scope: "project", Enabled: true})
	_ = roundTrip(t, MCPServer{ID: "mcp_1", Name: "fs", Scope: "global", Transport: MCPTransportStdio, Command: "npx", Enabled: true, Tools: []MCPTool{{Name: "read", Enabled: true}}, CreatedAt: now, UpdatedAt: now})
	_ = roundTrip(t, AppPreferences{SidebarOpen: true, SidebarWidth: 240, SidebarLayout: "hybrid", SidebarGroup: "projects", ThemeMode: "system", CodeFontSize: 13, DiffLayout: "split", SubmitBehavior: "enter", Shortcuts: []ShortcutBinding{{Action: "commandMenu.toggle", Keys: "Cmd+K"}}})
	_ = roundTrip(t, CustomTheme{ID: "thm_1", Name: "Nova Warm", Appearance: "dark", Tokens: map[string]string{"accent": "#f59e0b"}, CreatedAt: now, UpdatedAt: now})
	_ = roundTrip(t, UsageSummary{From: now, To: now, TotalRuns: 3, TotalTokens: 9000, ByDay: []UsageBucket{{Key: "2026-11-29", TotalTokens: 9000}}})
	_ = roundTrip(t, NotificationItem{ID: "ntf_1", Kind: "turn_done", Title: "Done", ThreadID: "thr_1", CreatedAt: now})
}

func TestDeltaEventsRoundTrip(t *testing.T) {
	now := time.Date(2026, 11, 29, 2, 0, 0, 0, time.UTC)
	events := []DeltaEvent{
		{Seq: 1, Kind: DeltaRunStart, ThreadID: "thr_1", RunID: "run_1", Timestamp: now, RunStart: &RunStartDelta{RunID: "run_1", Ordinal: 1, ProviderID: "claude", ModelID: "claude-sonnet-4-6"}},
		{Seq: 2, Kind: DeltaTurnStart, ThreadID: "thr_1", RunID: "run_1", Timestamp: now, TurnStart: &TurnStartDelta{TurnID: "turn_1", MessageID: "msg_2"}},
		{Seq: 3, Kind: DeltaReasoningDelta, ThreadID: "thr_1", RunID: "run_1", Timestamp: now, Reasoning: &ReasoningDelta{MessageID: "msg_2", Delta: "Thinking..."}},
		{Seq: 4, Kind: DeltaTextDelta, ThreadID: "thr_1", RunID: "run_1", Timestamp: now, Text: &TextDelta{MessageID: "msg_2", Delta: "Hello"}},
		{Seq: 5, Kind: DeltaToolActivity, ThreadID: "thr_1", RunID: "run_1", Timestamp: now, ToolActivity: &ToolActivityDelta{ItemID: "item_1", Kind: TurnItemCommand, Phase: TurnPhaseRunning, ToolName: "bash"}},
		{Seq: 6, Kind: DeltaCommandOutput, ThreadID: "thr_1", RunID: "run_1", Timestamp: now, CommandOutput: &CommandOutputDelta{ItemID: "item_1", Stream: "stdout", Chunk: "ok\n", Offset: 0}},
		{Seq: 7, Kind: DeltaRuntimeRequest, ThreadID: "thr_1", RunID: "run_1", Timestamp: now, RuntimeRequest: &RuntimeRequestDelta{Request: RuntimeRequest{ID: "req_1", Kind: RequestKindPermission, Status: RequestStatusPending, Title: "Allow bash?"}}},
		{Seq: 8, Kind: DeltaTurnEnd, ThreadID: "thr_1", RunID: "run_1", Timestamp: now, TurnEnd: &TurnEndDelta{TurnID: "turn_1", Outcome: "settled"}},
		{Seq: 9, Kind: DeltaRunEnd, ThreadID: "thr_1", RunID: "run_1", Timestamp: now, RunEnd: &RunEndDelta{RunID: "run_1", Status: RunStatusCompleted}},
		{Seq: 10, Kind: DeltaTerminalData, Timestamp: now, TerminalData: &TerminalDataDelta{TerminalID: "term_1", Seq: 1, DataBase64: "cHM="}},
		{Seq: 11, Kind: DeltaTerminalExit, Timestamp: now, TerminalExit: &TerminalExitDelta{TerminalID: "term_1", Seq: 2, ExitCode: 0}},
		{Seq: 12, Kind: DeltaGitChange, Timestamp: now, GitChange: &GitChangeDelta{WorktreePath: "/tmp/wt", Branch: "main", Cause: "watch"}},
		{Seq: 13, Kind: DeltaFSChange, Timestamp: now, FSChange: &FSChangeDelta{RootPath: "/tmp/wt", Paths: []string{"main.go"}}},
		{Seq: 14, Kind: DeltaAutomationRun, Timestamp: now, AutomationRun: &AutomationRunDelta{Run: AutomationRun{ID: "ar_1", AutomationID: "auto_1", Status: AutomationRunRunning, StartedAt: now}}},
		{Seq: 15, Kind: DeltaNotification, Timestamp: now, Notification: &NotificationDelta{Notification: NotificationItem{ID: "n1", Kind: "info", Title: "Ready", CreatedAt: now}}},
		{Seq: 16, Kind: DeltaSetupProgress, Timestamp: now, SetupProgress: &SetupProgressDelta{LaunchID: "pending-1", Step: "base_image", Label: "Preparing Docker environment", Detail: "Pulling ubuntu:24.04…", Phase: "running"}},
		{Seq: 17, Kind: DeltaPromptSuggestion, ThreadID: "thr_1", RunID: "run_1", Timestamp: now, PromptSuggestion: &PromptSuggestionDelta{ThreadID: "thr_1", RunID: "run_1", Text: "Run the unit tests"}},
	}

	for _, ev := range events {
		got := roundTrip(t, ev)
		if !reflect.DeepEqual(got, ev) {
			t.Fatalf("DeltaEvent(%s) mismatch:\ngot:  %+v\nwant: %+v", ev.Kind, got, ev)
		}
	}
}

func TestMultiHostAndSandboxMethodScopes(t *testing.T) {
	agentAllowed := []string{
		MethodHostList,
		MethodHostGet,
		MethodSandboxProviders,
		MethodSandboxList,
		MethodSandboxCreate,
		MethodSandboxStart,
		MethodSandboxStop,
	}
	for _, m := range agentAllowed {
		if got := RequiredScope(m); got != ScopeAgent {
			t.Fatalf("%s scope = %q, want %q", m, got, ScopeAgent)
		}
	}

	fullOnly := []string{
		MethodHostAdd,
		MethodHostUpdate,
		MethodHostRemove,
		MethodHostTest,
		MethodHostConnect,
		MethodHostDisconnect,
		MethodHostPairCreate,
		MethodHostPairRedeem,
		MethodHostPairRevoke,
		MethodHostDiscoverTailscale,
		MethodSandboxSetCredentials,
		MethodSandboxDeleteCredentials,
		MethodSandboxTestCredentials,
		MethodSandboxDelete,
		MethodSandboxDeletePreview,
		MethodHostForgetDeleted,
		MethodSandboxFork,
		MethodSandboxSnapshotCreate,
		MethodSandboxSnapshotList,
		MethodSandboxExec,
		MethodSandboxGitHubAccess,
		MethodSandboxAccount,
		MethodThreadMoveHost,
	}
	for _, m := range fullOnly {
		if got := RequiredScope(m); got != ScopeFull {
			t.Fatalf("%s scope = %q, want %q (must never be ScopeAgent)", m, got, ScopeFull)
		}
	}
}

func TestMultiHostAndSandboxModelsRoundTrip(t *testing.T) {
	now := time.Date(2026, 11, 29, 3, 4, 5, 0, time.UTC)
	validTrue := true

	info := DaemonInfo{
		Version:         "0.2.0",
		ProtocolVersion: ProtocolVersion,
		PID:             100,
		DataDir:         "/tmp/nova",
		HTTPURL:         "http://127.0.0.1:27480",
		WSURL:           "ws://127.0.0.1:27480/ws",
		HostID:          "host-uuid-1",
		Platform:        "linux",
		Arch:            "amd64",
		Capabilities:    []string{"multihost", "sandbox"},
		StartedAt:       now,
	}
	if got := roundTrip(t, info); !reflect.DeepEqual(got, info) {
		t.Fatalf("DaemonInfo mismatch:\ngot:  %+v\nwant: %+v", got, info)
	}

	health := HealthStatus{
		Ready:           true,
		Version:         "0.2.0",
		ProtocolVersion: ProtocolVersion,
		PID:             100,
		HostID:          "host-uuid-1",
		Platform:        "linux",
		Arch:            "amd64",
		Capabilities:    []string{"multihost"},
		CheckedAt:       now,
	}
	if got := roundTrip(t, health); !reflect.DeepEqual(got, health) {
		t.Fatalf("HealthStatus mismatch:\ngot:  %+v\nwant: %+v", got, health)
	}

	host := Host{
		ID:          "host-sandbox-1",
		Name:        "Boat VM #1",
		Kind:        HostKindSandbox,
		Transport:   HostTransportSandbox,
		Status:      HostStatusOnline,
		HTTPURL:     "https://bx-27480.on.boat.dev",
		WSURL:       "wss://bx-27480.on.boat.dev/ws",
		TLSRequired: true,
		TokenHeader: "X-Nova-Token",
		ExtraHeaders: map[string]string{
			"X-Proxy-Token": "tok",
		},
		SSH: &HostSSHConfig{
			Target:          "user@ssh.boat.dev",
			Port:            2222,
			RemotePort:      27480,
			KeepRemoteAlive: true,
		},
		Sandbox: &HostSandboxMeta{
			ProviderID:     SandboxProviderBoat,
			SandboxID:      "bx_12345",
			SandboxState:   "running",
			Size:           "default",
			AutoStopIdleMs: 1200000,
		},
		Enabled:         true,
		HasToken:        true,
		Platform:        "linux",
		Arch:            "amd64",
		Capabilities:    []string{"multihost", "sandbox"},
		ProtocolVersion: ProtocolVersion,
		LastSeenAt:      &now,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if got := roundTrip(t, host); !reflect.DeepEqual(got, host) {
		t.Fatalf("Host mismatch:\ngot:  %+v\nwant: %+v", got, host)
	}

	pair := HostPairCode{
		Code:      "NOVA-ABCD-EFGH",
		HostID:    "host-1",
		Label:     "MacBook",
		HTTPURL:   "https://box.ts.net:27480",
		ExpiresAt: now.Add(10 * time.Minute),
		CreatedAt: now,
	}
	if got := roundTrip(t, pair); !reflect.DeepEqual(got, pair) {
		t.Fatalf("HostPairCode mismatch:\ngot:  %+v\nwant: %+v", got, pair)
	}

	peer := TailscalePeer{
		ID:           "node-1",
		HostName:     "gpu-box",
		DNSName:      "gpu-box.tailnet.ts.net.",
		TailscaleIPs: []string{"100.64.0.2"},
		OS:           "linux",
		Online:       true,
		NovaDetected: true,
		NovaHostID:   "host-gpu",
	}
	if got := roundTrip(t, peer); !reflect.DeepEqual(got, peer) {
		t.Fatalf("TailscalePeer mismatch:\ngot:  %+v\nwant: %+v", got, peer)
	}

	provider := SandboxProviderInfo{
		ID:        SandboxProviderBoat,
		Name:      "Boat.dev",
		Available: true,
		Capabilities: SandboxCapabilities{
			RequiresAPIKey:     true,
			SupportsStopResume: true,
			SupportsSnapshots:  true,
			SupportsFork:       true,
			SupportsSSH:        true,
			SupportsPortProxy:  true,
			SupportsDesktopURL: true,
			PreinstalledAgents: []string{"claude", "codex"},
			Sizes:              []SandboxSizeSpec{{ID: "default", Label: "Default (4 vCPU / 8 GB)", VCPU: 4, MemoryMB: 8192, Default: true}},
		},
		CredentialFields: []SandboxCredentialField{
			{Key: "apiKey", Label: "Boat API Key", EnvVar: "BOAT_API_KEY", Secret: true, Required: true},
		},
		Credentials: SandboxCredentialStatus{
			Configured: true,
			Source:     "keychain",
			MaskedHint: "boat_...a1b2",
			Valid:      &validTrue,
			CheckedAt:  &now,
		},
	}
	if got := roundTrip(t, provider); !reflect.DeepEqual(got, provider) {
		t.Fatalf("SandboxProviderInfo mismatch:\ngot:  %+v\nwant: %+v", got, provider)
	}

	sb := SandboxInstance{
		ID:         "bx_12345",
		ProviderID: SandboxProviderBoat,
		HostID:     "host-sandbox-1",
		Name:       "dev-vm",
		State:      "running",
		Size:       "default",
		Platform:   "linux",
		Arch:       "amd64",
		WorkDir:    "/home/user",
		Labels:     map[string]string{"nova.managed": "true"},
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if got := roundTrip(t, sb); !reflect.DeepEqual(got, sb) {
		t.Fatalf("SandboxInstance mismatch:\ngot:  %+v\nwant: %+v", got, sb)
	}

	snap := SandboxSnapshot{
		ID:         "snap_1",
		ProviderID: SandboxProviderBoat,
		SandboxID:  "bx_12345",
		Name:       "nova-base",
		SizeBytes:  1024 * 1024,
		Status:     "ready",
		CreatedAt:  now,
	}
	if got := roundTrip(t, snap); !reflect.DeepEqual(got, snap) {
		t.Fatalf("SandboxSnapshot mismatch:\ngot:  %+v\nwant: %+v", got, snap)
	}

	execRes := SandboxExecResult{
		ExitCode:  0,
		Stdout:    "ok\n",
		Stderr:    "",
		CommandID: "cmd_1",
	}
	if got := roundTrip(t, execRes); !reflect.DeepEqual(got, execRes) {
		t.Fatalf("SandboxExecResult mismatch:\ngot:  %+v\nwant: %+v", got, execRes)
	}

	moveParams := ThreadMoveHostParams{
		ThreadID:          "thr_1",
		TargetHostID:      "host-sandbox-1",
		TargetProjectID:   "proj_2",
		TargetPath:        "/home/user/repo",
		WorktreeMode:      "worktree",
		IncludeDirtyPatch: true,
		ArchiveSource:     true,
	}
	if got := roundTrip(t, moveParams); !reflect.DeepEqual(got, moveParams) {
		t.Fatalf("ThreadMoveHostParams mismatch:\ngot:  %+v\nwant: %+v", got, moveParams)
	}

	moveRes := ThreadMoveHostResult{
		SourceThreadID: "thr_1",
		TargetThread:   Thread{ID: "thr_2", HostID: "host-sandbox-1", Kind: ThreadKindThread, Title: "Moved", Status: ThreadStatusIdle, CreatedAt: now, UpdatedAt: now},
		TargetHostID:   "host-sandbox-1",
		PatchApplied:   true,
		Warnings:       []string{"session restarted"},
	}
	if got := roundTrip(t, moveRes); !reflect.DeepEqual(got, moveRes) {
		t.Fatalf("ThreadMoveHostResult mismatch:\ngot:  %+v\nwant: %+v", got, moveRes)
	}

	// Verify additive HostID on existing domain structs & CDC/Delta events.
	if got := roundTrip(t, HintEvent{Seq: 1, Table: TableHosts, Op: HintUpdate, EntityID: "h1", Scopes: HintScopes{HostID: "h1"}, Timestamp: now}); got.Scopes.HostID != "h1" || got.Table != TableHosts {
		t.Fatalf("unexpected HintEvent: %+v", got)
	}
	if got := roundTrip(t, HintEvent{Seq: 2, Table: TableSandboxes, Op: HintInsert, EntityID: "bx_1", Scopes: HintScopes{HostID: "h1"}, Timestamp: now}); got.Table != TableSandboxes {
		t.Fatalf("unexpected sandbox HintEvent: %+v", got)
	}
	if got := roundTrip(t, DeltaEvent{Seq: 3, Kind: DeltaTextDelta, HostID: "h1", ThreadID: "thr_1", Timestamp: now}); got.HostID != "h1" {
		t.Fatalf("unexpected DeltaEvent HostID: %+v", got)
	}
	if got := roundTrip(t, ProviderListParams{HostID: "h1"}); got.HostID != "h1" {
		t.Fatalf("unexpected ProviderListParams: %+v", got)
	}
	if got := roundTrip(t, ProjectCreateParams{HostID: "h1", Name: "P", RootPath: "/repo"}); got.HostID != "h1" {
		t.Fatalf("unexpected ProjectCreateParams: %+v", got)
	}
}

func TestAddProjectProtocolRoundTrip(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

	for _, method := range []string{
		MethodProjectSearchGitHub,
		MethodProjectBrowseDirs,
		MethodProjectInspectDir,
	} {
		if got := RequiredScope(method); got != ScopeFull {
			t.Fatalf("%s scope = %q, want %q", method, got, ScopeFull)
		}
	}

	createParams := ProjectCreateParams{
		HostID:   "local",
		Name:     "New App",
		RootPath: "~/Projects/new-app",
		InitGit:  true,
	}
	if got := roundTrip(t, createParams); !reflect.DeepEqual(got, createParams) {
		t.Fatalf("ProjectCreateParams mismatch:\ngot:  %+v\nwant: %+v", got, createParams)
	}

	cloneParams := ProjectCloneParams{
		HostID:    "local",
		RemoteURL: "acme/widget",
		BaseDir:   "~/Projects",
		Branch:    "main",
		LaunchID:  "launch-1",
	}
	if got := roundTrip(t, cloneParams); !reflect.DeepEqual(got, cloneParams) {
		t.Fatalf("ProjectCloneParams mismatch:\ngot:  %+v\nwant: %+v", got, cloneParams)
	}

	searchParams := ProjectSearchGitHubParams{
		HostID: "local",
		Query:  "acme/widget",
		Limit:  25,
	}
	if got := roundTrip(t, searchParams); !reflect.DeepEqual(got, searchParams) {
		t.Fatalf("ProjectSearchGitHubParams mismatch:\ngot:  %+v\nwant: %+v", got, searchParams)
	}

	searchRes := ProjectSearchGitHubResult{
		Repos: []GitHubRepo{{
			FullName:      "acme/widget",
			Name:          "widget",
			Owner:         "acme",
			Description:   "Core widget repo",
			URL:           "https://github.com/acme/widget",
			CloneURL:      "https://github.com/acme/widget.git",
			SSHURL:        "git@github.com:acme/widget.git",
			DefaultBranch: "main",
			Language:      "Go",
			Private:       true,
			Archived:      false,
			Fork:          false,
			Stars:         42,
			UpdatedAt:     now,
		}},
		GHAvailable:     true,
		GHAuthenticated: true,
		Account:         "octocat",
	}
	if got := roundTrip(t, searchRes); !reflect.DeepEqual(got, searchRes) {
		t.Fatalf("ProjectSearchGitHubResult mismatch:\ngot:  %+v\nwant: %+v", got, searchRes)
	}

	browseParams := ProjectBrowseDirsParams{
		HostID:     "local",
		Path:       "~/Projects",
		ShowHidden: true,
	}
	if got := roundTrip(t, browseParams); !reflect.DeepEqual(got, browseParams) {
		t.Fatalf("ProjectBrowseDirsParams mismatch:\ngot:  %+v\nwant: %+v", got, browseParams)
	}

	browseRes := ProjectBrowseDirsResult{
		Path:       "/Users/test/Projects",
		ParentPath: "/Users/test",
		HomePath:   "/Users/test",
		QuickRoots: []string{"/Users/test/Projects", "/Users/test/Code"},
		Entries: []ProjectDirEntry{
			{Name: "widget", Path: "/Users/test/Projects/widget", IsGitRepo: true},
			{Name: "notes", Path: "/Users/test/Projects/notes"},
		},
	}
	if got := roundTrip(t, browseRes); !reflect.DeepEqual(got, browseRes) {
		t.Fatalf("ProjectBrowseDirsResult mismatch:\ngot:  %+v\nwant: %+v", got, browseRes)
	}

	inspectParams := ProjectInspectDirParams{
		HostID: "local",
		Path:   "~/Projects/widget",
	}
	if got := roundTrip(t, inspectParams); !reflect.DeepEqual(got, inspectParams) {
		t.Fatalf("ProjectInspectDirParams mismatch:\ngot:  %+v\nwant: %+v", got, inspectParams)
	}

	inspectRes := ProjectInspectDirResult{
		Path:                   "/Users/test/Projects/widget",
		Exists:                 true,
		IsDir:                  true,
		IsGitRepo:              true,
		SuggestedName:          "widget",
		RepoFullName:           "acme/widget",
		RemoteURL:              "git@github.com:acme/widget.git",
		Branch:                 "main",
		DefaultBranch:          "main",
		DetectedStack:          []string{"Go", "Docker"},
		SuggestedInstallScript: "go mod download",
		SuggestedRunScript:     "go test ./...",
		SuggestedSetupNote:     "Detected Go module · Tip: .env.example found",
	}
	if got := roundTrip(t, inspectRes); !reflect.DeepEqual(got, inspectRes) {
		t.Fatalf("ProjectInspectDirResult mismatch:\ngot:  %+v\nwant: %+v", got, inspectRes)
	}
}

func TestPromptPredictionProtocolRoundTrip(t *testing.T) {
	if got := RequiredScope(MethodThreadPromptSuggestion); got != ScopeFull {
		t.Fatalf("MethodThreadPromptSuggestion scope = %q, want %q", got, ScopeFull)
	}

	var defaultPrefs AppPreferences
	if !defaultPrefs.PromptSuggestionsEnabled() {
		t.Fatalf("expected AppPreferences.PromptSuggestionsEnabled() default true when nil")
	}
	f := false
	tr := true
	offPrefs := roundTrip(t, AppPreferences{PromptSuggestions: &f})
	if offPrefs.PromptSuggestionsEnabled() {
		t.Fatalf("expected PromptSuggestionsEnabled() == false when explicitly false")
	}
	onPrefs := roundTrip(t, AppPreferences{PromptSuggestions: &tr})
	if !onPrefs.PromptSuggestionsEnabled() {
		t.Fatalf("expected PromptSuggestionsEnabled() == true when explicitly true")
	}

	caps := roundTrip(t, ProviderCapabilities{Streaming: true, PromptSuggestions: true})
	if !caps.PromptSuggestions {
		t.Fatalf("expected ProviderCapabilities.PromptSuggestions true after round-trip")
	}

	res := ThreadPromptSuggestionResult{
		Suggestion: &PromptSuggestionDelta{
			ThreadID: "thr_1",
			RunID:    "run_7",
			Text:     "Commit the changes",
		},
	}
	if got := roundTrip(t, res); !reflect.DeepEqual(got, res) {
		t.Fatalf("ThreadPromptSuggestionResult mismatch:\ngot:  %+v\nwant: %+v", got, res)
	}
	emptyRes := roundTrip(t, ThreadPromptSuggestionResult{})
	if emptyRes.Suggestion != nil {
		t.Fatalf("expected nil Suggestion on empty ThreadPromptSuggestionResult, got %+v", emptyRes.Suggestion)
	}
}

func TestAutoResumeAfterLimitDefaultsOn(t *testing.T) {
	var defaultPrefs AppPreferences
	if !defaultPrefs.AutoResumeAfterLimitEnabled() {
		t.Fatalf("expected AutoResumeAfterLimitEnabled() default true when nil")
	}
	f := false
	tr := true
	if roundTrip(t, AppPreferences{AutoResumeAfterLimit: &f}).AutoResumeAfterLimitEnabled() {
		t.Fatalf("expected AutoResumeAfterLimitEnabled() == false when explicitly false")
	}
	if !roundTrip(t, AppPreferences{AutoResumeAfterLimit: &tr}).AutoResumeAfterLimitEnabled() {
		t.Fatalf("expected AutoResumeAfterLimitEnabled() == true when explicitly true")
	}
}

func TestSandboxGitCredentialsDefaultsOn(t *testing.T) {
	var defaultPrefs AppPreferences
	if !defaultPrefs.SandboxGitCredentialsEnabled() {
		t.Fatalf("expected SandboxGitCredentialsEnabled() default true when nil")
	}
	if raw, err := json.Marshal(defaultPrefs); err != nil || bytes.Contains(raw, []byte("sandboxGitCredentials")) {
		t.Fatalf("unset sandboxGitCredentials must be omitted, got %s (err=%v)", raw, err)
	}
	f := false
	tr := true
	if roundTrip(t, AppPreferences{SandboxGitCredentials: &f}).SandboxGitCredentialsEnabled() {
		t.Fatalf("expected SandboxGitCredentialsEnabled() == false when explicitly false")
	}
	if !roundTrip(t, AppPreferences{SandboxGitCredentials: &tr}).SandboxGitCredentialsEnabled() {
		t.Fatalf("expected SandboxGitCredentialsEnabled() == true when explicitly true")
	}
	var decoded AppPreferences
	if err := json.Unmarshal([]byte(`{"sandboxGitCredentials":false}`), &decoded); err != nil || decoded.SandboxGitCredentialsEnabled() {
		t.Fatalf("decode sandboxGitCredentials=false: %+v err=%v", decoded, err)
	}
}

func TestDockerAutoSleepProtocolRoundTrip(t *testing.T) {
	var defaultPrefs AppPreferences
	if got := defaultPrefs.EffectiveDockerAutoSleepMinutes(); got != DefaultDockerAutoSleepMinutes {
		t.Fatalf("default EffectiveDockerAutoSleepMinutes() = %d, want %d", got, DefaultDockerAutoSleepMinutes)
	}
	if got := defaultPrefs.EffectiveDockerAutoSleepIdleMs(); got != int64(DefaultDockerAutoSleepMinutes)*60*1000 {
		t.Fatalf("default EffectiveDockerAutoSleepIdleMs() = %d, want %d", got, int64(DefaultDockerAutoSleepMinutes)*60*1000)
	}

	zero := 0
	neg := -5
	thirty := 30

	offPrefs := roundTrip(t, AppPreferences{DockerAutoSleepMinutes: &zero})
	if offPrefs.DockerAutoSleepMinutes == nil || *offPrefs.DockerAutoSleepMinutes != 0 {
		t.Fatalf("expected DockerAutoSleepMinutes == 0 after round-trip, got %+v", offPrefs.DockerAutoSleepMinutes)
	}
	if offPrefs.EffectiveDockerAutoSleepMinutes() != 0 || offPrefs.EffectiveDockerAutoSleepIdleMs() != 0 {
		t.Fatalf("expected 0 effective auto-sleep when set to 0, got %d min / %d ms",
			offPrefs.EffectiveDockerAutoSleepMinutes(), offPrefs.EffectiveDockerAutoSleepIdleMs())
	}

	negPrefs := roundTrip(t, AppPreferences{DockerAutoSleepMinutes: &neg})
	if negPrefs.EffectiveDockerAutoSleepMinutes() != 0 || negPrefs.EffectiveDockerAutoSleepIdleMs() != 0 {
		t.Fatalf("expected 0 effective auto-sleep when set to negative, got %d min / %d ms",
			negPrefs.EffectiveDockerAutoSleepMinutes(), negPrefs.EffectiveDockerAutoSleepIdleMs())
	}

	customPrefs := roundTrip(t, AppPreferences{DockerAutoSleepMinutes: &thirty})
	if customPrefs.EffectiveDockerAutoSleepMinutes() != 30 {
		t.Fatalf("expected 30 min, got %d", customPrefs.EffectiveDockerAutoSleepMinutes())
	}
	if customPrefs.EffectiveDockerAutoSleepIdleMs() != 30*60*1000 {
		t.Fatalf("expected 1800000 ms, got %d", customPrefs.EffectiveDockerAutoSleepIdleMs())
	}

	fifteen := 15
	unifiedPrefs := roundTrip(t, AppPreferences{SandboxAutoSleepMinutes: &fifteen, DockerAutoSleepMinutes: &thirty})
	if unifiedPrefs.EffectiveSandboxAutoSleepMinutes() != 15 {
		t.Fatalf("expected SandboxAutoSleepMinutes=15 to take precedence, got %d min",
			unifiedPrefs.EffectiveSandboxAutoSleepMinutes())
	}
	offUnified := roundTrip(t, AppPreferences{SandboxAutoSleepMinutes: &zero, DockerAutoSleepMinutes: &thirty})
	if offUnified.EffectiveSandboxAutoSleepMinutes() != 0 {
		t.Fatalf("expected SandboxAutoSleepMinutes=0 to disable auto-sleep, got %d min",
			offUnified.EffectiveSandboxAutoSleepMinutes())
	}

	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	meta := HostSandboxMeta{
		ProviderID:     SandboxProviderDocker,
		SandboxID:      "sbx-docker-1",
		SandboxState:   "stopped",
		AutoStopIdleMs: 900000,
		CachedThreads: []Thread{
			{
				ID:        "thr_cap_1",
				HostID:    "sbx_docker_sbx-docker-1",
				Kind:      ThreadKindCaptain,
				ProjectID: "proj_1",
				Title:     "Sleeping Captain",
				Status:    ThreadStatusIdle,
				CaptainMeta: &CaptainMeta{
					Alias: "sleeper",
				},
				CreatedAt: now,
				UpdatedAt: now,
			},
		},
	}
	gotMeta := roundTrip(t, meta)
	if !reflect.DeepEqual(gotMeta, meta) {
		t.Fatalf("HostSandboxMeta mismatch:\ngot:  %+v\nwant: %+v", gotMeta, meta)
	}
}
