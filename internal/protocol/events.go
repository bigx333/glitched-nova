package protocol

import (
	"encoding/json"
	"time"
)

// HintOp classifies the mutation operation for a CDC invalidation hint.
type HintOp string

const (
	HintInsert HintOp = "insert"
	HintUpdate HintOp = "update"
	HintDelete HintOp = "delete"
)

// Table constants for CDC invalidation hints matching Nova's local SQLite schema.
const (
	TableProjects         = "projects"
	TableProjectRepos     = "project_repos"
	TableProjectSetups    = "project_setups"
	TableEnvVars          = "env_vars"
	TableWorktrees        = "worktrees"
	TableThreads          = "threads"
	TableRuns             = "runs"
	TableMessages         = "messages"
	TableTurnItems        = "turn_items"
	TableRuntimeRequests  = "runtime_requests"
	TableQueuedMessages   = "queued_messages"
	TableFolders          = "folders"
	TableFolderItems      = "folder_items"
	TableTags             = "tags"
	TableThreadTags       = "thread_tags"
	TableCheckpoints      = "checkpoints"
	TableTurnDiffs        = "turn_diffs"
	TableIssues           = "issues"
	TableIssueStates      = "issue_states"
	TableIssueLabels      = "issue_labels"
	TableIssueComments    = "issue_comments"
	TableIssueRelations   = "issue_relations"
	TablePRAutopilot      = "pr_autopilot"
	TablePullRequests     = "pull_requests"
	TablePullChecks       = "pull_checks"
	TablePullComments     = "pull_comments"
	TablePullReviews      = "pull_reviews"
	TableAutomations      = "automations"
	TableAutomationRuns   = "automation_runs"
	TableDriveVolumes     = "drive_volumes"
	TableDriveEntries     = "drive_entries"
	TableDriveVersions    = "drive_versions"
	TableMemoryTopics     = "memory_topics"
	TableSkills           = "skills"
	TableMCPServers       = "mcp_servers"
	TableProviders        = "providers"
	TablePreferences      = "preferences"
	TableCustomThemes     = "custom_themes"
	TableUsage            = "usage"
	TableNotifications    = "notifications"
	TableHosts            = "hosts"
	TableSandboxes        = "sandboxes"
	TableLaunches         = "launches"
	TableAccountPool      = "account_pool"
	TableReplyActions     = "reply_actions"
	TableVisualArtifacts  = "visual_artifacts"
	TableThreadArtifacts  = "thread_artifacts"
)

// HintScopes identifies the entity scopes touched by a HintEvent so UI stores
// can invalidate only affected queries.
type HintScopes struct {
	HostID       string `json:"hostId,omitempty"`
	ProjectID    string `json:"projectId,omitempty"`
	ThreadID     string `json:"threadId,omitempty"`
	RootThreadID string `json:"rootThreadId,omitempty"`
	RunID        string `json:"runId,omitempty"`
	FolderID     string `json:"folderId,omitempty"`
	TagID        string `json:"tagId,omitempty"`
	IssueID      string `json:"issueId,omitempty"`
	PullID       string `json:"pullId,omitempty"`
	AutomationID string `json:"automationId,omitempty"`
	VolumeID     string `json:"volumeId,omitempty"`
	MemoryID     string `json:"memoryId,omitempty"`
	MCPServerID  string `json:"mcpServerId,omitempty"`
}

// HintEvent is a lightweight invalidation signal emitted after a SQLite
// transaction commits. UI subscribers refetch or patch affected views rather
// than pushing whole database tables over the wire.
type HintEvent struct {
	Seq            int64      `json:"seq"`
	Table          string     `json:"table"`
	Op             HintOp     `json:"op"`
	EntityID       string     `json:"entityId,omitempty"`
	Scopes         HintScopes `json:"scopes,omitempty"`
	ChangedColumns []string   `json:"changedColumns,omitempty"`
	// NeverStarted is set when a new Captain was deleted because its first turn failed.
	NeverStarted   bool       `json:"neverStarted,omitempty"`
	// HostIsBack is set when events of the host in Scopes begin to arrive, after
	// some may have been missed: chats on it that were read before may lack them.
	HostIsBack     bool       `json:"hostIsBack,omitempty"`
	Timestamp      time.Time  `json:"timestamp"`
}

// DeltaKind discriminates live streaming DeltaEvent payloads.
type DeltaKind string

const (
	DeltaRunStart       DeltaKind = "run_start"
	DeltaRunEnd         DeltaKind = "run_end"
	DeltaTurnStart      DeltaKind = "turn_start"
	DeltaTurnEnd        DeltaKind = "turn_end"
	DeltaTextDelta      DeltaKind = "text_delta"
	DeltaReasoningDelta DeltaKind = "reasoning_delta"
	DeltaToolActivity   DeltaKind = "tool_activity"
	DeltaCommandOutput  DeltaKind = "command_output"
	DeltaRuntimeRequest DeltaKind = "runtime_request"
	DeltaTerminalData   DeltaKind = "terminal_data"
	DeltaTerminalExit   DeltaKind = "terminal_exit"
	DeltaGitChange      DeltaKind = "git_change"
	DeltaFSChange       DeltaKind = "fs_change"
	DeltaAutomationRun       DeltaKind = "automation_run"
	DeltaNotification        DeltaKind = "notification"
	EventCLIUpdatesAvailable DeltaKind = "cli.updates"
	DeltaSetupProgress       DeltaKind = "setup_progress"
	DeltaPromptSuggestion    DeltaKind = "prompt_suggestion"
	// DeltaProviderRateLimits pushes the latest subscription usage of one
	// provider; ThreadID is empty. Without RateLimits it says that accounts of
	// the account pool changed: ask for provider.rateLimits again.
	DeltaProviderRateLimits DeltaKind = "provider_rate_limits"
	// DeltaReplyAction pushes the latest snapshot of one reply action.
	DeltaReplyAction DeltaKind = "reply_action"
	// DeltaLaunch pushes the latest record of one launch.
	DeltaLaunch DeltaKind = "launch"
)

// DeltaEvent carries a live streaming update over a subscription stream.
// Exactly one kind-specific payload (or raw Payload) is populated according to Kind.
type DeltaEvent struct {
	Seq       int64           `json:"seq"`
	Kind      DeltaKind       `json:"kind"`
	HostID    string          `json:"hostId,omitempty"`
	ThreadID  string          `json:"threadId,omitempty"`
	RunID     string          `json:"runId,omitempty"`
	Timestamp time.Time       `json:"timestamp"`
	Payload   json.RawMessage `json:"payload,omitempty"`

	// Typed convenience fields for direct Go consumers; when constructing a
	// DeltaEvent with NewDeltaEvent, Payload is populated automatically.
	RunStart       *RunStartDelta       `json:"runStart,omitempty"`
	RunEnd         *RunEndDelta         `json:"runEnd,omitempty"`
	TurnStart      *TurnStartDelta      `json:"turnStart,omitempty"`
	TurnEnd        *TurnEndDelta        `json:"turnEnd,omitempty"`
	Text           *TextDelta           `json:"text,omitempty"`
	Reasoning      *ReasoningDelta      `json:"reasoning,omitempty"`
	ToolActivity   *ToolActivityDelta   `json:"toolActivity,omitempty"`
	CommandOutput  *CommandOutputDelta  `json:"commandOutput,omitempty"`
	RuntimeRequest *RuntimeRequestDelta `json:"runtimeRequest,omitempty"`
	TerminalData   *TerminalDataDelta   `json:"terminalData,omitempty"`
	TerminalExit   *TerminalExitDelta   `json:"terminalExit,omitempty"`
	GitChange      *GitChangeDelta      `json:"gitChange,omitempty"`
	FSChange       *FSChangeDelta       `json:"fsChange,omitempty"`
	AutomationRun  *AutomationRunDelta         `json:"automationRun,omitempty"`
	Notification   *NotificationDelta          `json:"notification,omitempty"`
	CLIUpdates       *ProviderCheckUpdatesResult `json:"cliUpdates,omitempty"`
	SetupProgress    *SetupProgressDelta         `json:"setupProgress,omitempty"`
	PromptSuggestion *PromptSuggestionDelta      `json:"promptSuggestion,omitempty"`
	RateLimits       *ProviderRateLimits         `json:"rateLimits,omitempty"`
	ReplyAction      *ReplyActionDelta           `json:"replyAction,omitempty"`
	Launch           *Launch                     `json:"launch,omitempty"`
}

// RealtimeEventKind discriminates top-level messages pushed on subscription streams.
type RealtimeEventKind string

const (
	RealtimeHint  RealtimeEventKind = "hint"
	RealtimeDelta RealtimeEventKind = "delta"
)

// RealtimeEvent wraps either a HintEvent or a DeltaEvent on a unified
// subscription stream (`subscribe.events`, `subscribe.thread`).
type RealtimeEvent struct {
	Type  RealtimeEventKind `json:"type"`
	Hint  *HintEvent        `json:"hint,omitempty"`
	Delta *DeltaEvent       `json:"delta,omitempty"`
}

// RunStartDelta is emitted when a provider run begins.
type RunStartDelta struct {
	RunID              string         `json:"runId"`
	Ordinal            int            `json:"ordinal"`
	ProviderID         string         `json:"providerId"`
	ModelID            string         `json:"modelId"`
	ProviderSessionID  string         `json:"providerSessionId,omitempty"`
	LivePermissionMode PermissionMode `json:"livePermissionMode,omitempty"`
}

// RunEndDelta is emitted when a provider run terminates.
type RunEndDelta struct {
	RunID  string      `json:"runId"`
	Status RunStatus   `json:"status"`
	Error  string      `json:"error,omitempty"`
	Usage  *TokenUsage `json:"usage,omitempty"`
	// As in Run.
	StartedBy RunStarter `json:"startedBy,omitempty"`
	Answer    string     `json:"answer,omitempty"`
}

// TurnStartDelta is emitted at the start of an assistant turn inside a run.
type TurnStartDelta struct {
	TurnID    string `json:"turnId"`
	MessageID string `json:"messageId,omitempty"`
}

// TurnEndDelta is emitted when an assistant turn settles or aborts.
type TurnEndDelta struct {
	TurnID    string      `json:"turnId"`
	MessageID string      `json:"messageId,omitempty"`
	Outcome   string      `json:"outcome"` // "settled" | "aborted" | "error"
	Usage     *TokenUsage `json:"usage,omitempty"`
}

// TextDelta streams incremental assistant Markdown text.
type TextDelta struct {
	MessageID string `json:"messageId"`
	Index     int    `json:"index,omitempty"`
	Delta     string `json:"delta"`
	Done      bool   `json:"done,omitempty"`
	// Offset is how many bytes of the message's text come before Delta.
	Offset *int `json:"offset,omitempty"`
}

// SameThought reports whether two pieces, one after the other, are of one block.
func (d *ReasoningDelta) SameThought(next *ReasoningDelta) bool {
	return d.Thought == nil || next.Thought == nil || *d.Thought == *next.Thought
}

// ReasoningDelta streams incremental reasoning / thinking text.
type ReasoningDelta struct {
	MessageID string `json:"messageId"`
	Index     int    `json:"index,omitempty"`
	Delta     string `json:"delta"`
	Done      bool   `json:"done,omitempty"`
	// Offset is how many bytes of the message's text come before Delta.
	Offset *int `json:"offset,omitempty"`
	// Thought is the block that Delta belongs to.
	Thought *Thought `json:"thought,omitempty"`
}

// ToolActivityDelta reports progress on a tool call, edit, or subagent item.
type ToolActivityDelta struct {
	ItemID      string         `json:"itemId"`
	ToolCallID  string         `json:"toolCallId,omitempty"`
	Kind        TurnItemKind   `json:"kind"`
	Phase       TurnItemPhase  `json:"phase"`
	Title       string         `json:"title,omitempty"`
	ToolName    string         `json:"toolName,omitempty"`
	Input       string         `json:"input,omitempty"`
	Preview     string         `json:"preview,omitempty"`
	Error       string         `json:"error,omitempty"`
	DurationMs  int64          `json:"durationMs,omitempty"`
	TouchedPath []string       `json:"touchedPaths,omitempty"`
	// MessageID, Place, ParentID and Meta are those of the TurnItem.
	MessageID string `json:"messageId,omitempty"`
	Place     *Place `json:"place,omitempty"`
	ParentID  string `json:"parentId,omitempty"`
	Meta json.RawMessage `json:"meta,omitempty"`
}

// CommandOutputDelta streams live stdout/stderr from CommandOutputHub (bypassing SQLite).
type CommandOutputDelta struct {
	ItemID    string `json:"itemId"`
	Stream    string `json:"stream,omitempty"` // "stdout" | "stderr" | "combined"
	Chunk     string `json:"chunk"`
	Offset    int64  `json:"offset"`
	Replace   bool   `json:"replace,omitempty"` // true when tail-replaced after overflow
	Truncated bool   `json:"truncated,omitempty"`
	Finished  bool   `json:"finished,omitempty"`
	ExitCode  *int   `json:"exitCode,omitempty"`
}

// RuntimeRequestDelta reports a newly raised or resolved takeover prompt
// (clarify, permission, or env_request).
type RuntimeRequestDelta struct {
	Request RuntimeRequest `json:"request"`
}

// TerminalDataDelta streams base64-encoded PTY output bytes.
type TerminalDataDelta struct {
	TerminalID string `json:"terminalId"`
	Seq        int64  `json:"seq"`
	DataBase64 string `json:"dataBase64"`
	Resync     bool   `json:"resync,omitempty"`
}

// TerminalExitDelta reports PTY process termination.
type TerminalExitDelta struct {
	TerminalID string `json:"terminalId"`
	Seq        int64  `json:"seq"`
	ExitCode   int    `json:"exitCode"`
	Signal     string `json:"signal,omitempty"`
}

// GitChangeDelta notifies viewers that a checkout's HEAD, dirty state, or turn
// snapshot changed.
type GitChangeDelta struct {
	ProjectID    string    `json:"projectId,omitempty"`
	WorktreePath string    `json:"worktreePath"`
	Branch       string    `json:"branch,omitempty"`
	HeadSHA      string    `json:"headSha,omitempty"`
	Cause        string    `json:"cause,omitempty"` // "watch" | "invocation" | "explicit" | "turn"
	DiffStat     *DiffStat `json:"diffStat,omitempty"`
	DirtyPaths   []string  `json:"dirtyPaths,omitempty"`
	Overflow     bool      `json:"overflow,omitempty"` // DirtyPaths leaves out changes
}

// FSChangeDelta notifies viewers of debounced workspace filesystem changes.
// With Overflow, Paths leaves out changes: anything under RootPath may differ.
type FSChangeDelta struct {
	RootPath string   `json:"rootPath"`
	Paths    []string `json:"paths"`
	Overflow bool     `json:"overflow,omitempty"`
}

// AutomationRunDelta reports status updates for a scheduled or manual automation run.
type AutomationRunDelta struct {
	Run AutomationRun `json:"run"`
}

// NotificationDelta delivers a local desktop notification / inbox item.
type NotificationDelta struct {
	Notification NotificationItem `json:"notification"`
}

// SetupProgressDelta streams live environment provisioning steps (VM/Docker
// sandbox, novad bootstrap, repo clone, git worktree) correlated by LaunchID.
type SetupProgressDelta struct {
	LaunchID string `json:"launchId"`
	Step     string `json:"step"`
	Label    string `json:"label"`
	Detail   string `json:"detail,omitempty"`
	Phase    string `json:"phase"` // "running" | "done" | "error"
	Error    string `json:"error,omitempty"`
}

// PromptSuggestionDelta carries an ephemeral predicted next user prompt for a
// thread composer. An empty Text clears any cached suggestion for ThreadID.
type PromptSuggestionDelta struct {
	ThreadID string `json:"threadId"`
	RunID    string `json:"runId,omitempty"`
	Text     string `json:"text"`
}
