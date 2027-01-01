package protocol

import (
	"cmp"
	"fmt"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
)

// --- Daemon & Bootstrap ---

// DaemonInfo describes the running novad process and its local endpoints.
type DaemonInfo struct {
	Version         string    `json:"version"`
	BuildID         string    `json:"buildId,omitempty"`
	ProtocolVersion int       `json:"protocolVersion"`
	PID             int       `json:"pid"`
	DataDir         string    `json:"dataDir"`
	HTTPURL         string    `json:"httpUrl"`
	WSURL           string    `json:"wsUrl"`
	SocketPath      string    `json:"socketPath,omitempty"`
	HostID          string    `json:"hostId,omitempty"`
	Platform        string    `json:"platform,omitempty"`
	Arch            string    `json:"arch,omitempty"`
	Capabilities    []string  `json:"capabilities,omitempty"`
	RiftAvailable   bool      `json:"riftAvailable,omitempty"`
	StartedAt       time.Time `json:"startedAt"`
}

// HealthStatus is returned by GET /healthz and daemon.health for readiness checks.
type HealthStatus struct {
	Ready            bool       `json:"ready"`
	Version          string     `json:"version"`
	BuildID          string     `json:"buildId,omitempty"`
	ProtocolVersion  int        `json:"protocolVersion"`
	PID              int        `json:"pid"`
	HostID           string     `json:"hostId,omitempty"`
	Hostname         string     `json:"hostname,omitempty"`
	Platform         string     `json:"platform,omitempty"`
	Arch             string     `json:"arch,omitempty"`
	Capabilities     []string   `json:"capabilities,omitempty"`
	UptimeSeconds    int64      `json:"uptimeSeconds"`
	ActiveRuns       int        `json:"activeRuns"`
	ActiveTerminals  int        `json:"activeTerminals"`
	PairingMode      bool       `json:"pairingMode,omitempty"`
	PairingExpiresAt *time.Time `json:"pairingExpiresAt,omitempty"`
	CheckedAt        time.Time  `json:"checkedAt"`
}

// BootstrapConfig is passed from the desktop host to the UI or CLI to connect
// to novad with a freshly read bearer token or short-lived WS ticket.
type BootstrapConfig struct {
	HTTPURL         string            `json:"httpUrl"`
	WSURL           string            `json:"wsUrl"`
	SocketPath      string            `json:"socketPath,omitempty"`
	Token           string            `json:"token,omitempty"`
	Ticket          string            `json:"ticket,omitempty"`
	TokenHeader     string            `json:"tokenHeader,omitempty"`
	ExtraHeaders    map[string]string `json:"extraHeaders,omitempty"`
	Scope           Scope             `json:"scope"`
	ProtocolVersion int               `json:"protocolVersion"`
	Daemon          DaemonInfo        `json:"daemon"`
}

// IsNovadLogin reports whether a request header is for a login at novad, which
// takes its token in tokenHeader. Without a header of its own for that, it is in
// Authorization, which otherwise belongs to a proxy in front of novad.
func IsNovadLogin(header, tokenHeader string) bool {
	header, tokenHeader = strings.TrimSpace(header), strings.TrimSpace(tokenHeader)
	if tokenHeader == "" {
		tokenHeader = "Authorization"
	}
	return strings.EqualFold(header, tokenHeader) || strings.EqualFold(header, "X-Nova-Token")
}

// --- Projects, Worktrees & Environment ---

// Project represents a local repository/workspace collection managed by Nova.
type Project struct {
	ID            string        `json:"id"`
	HostID        string        `json:"hostId,omitempty"`
	Name          string        `json:"name"`
	Code          string        `json:"code,omitempty"` // Prefix for thread/issue codes (e.g. "NOVA")
	Description   string        `json:"description,omitempty"`
	RootPath      string        `json:"rootPath"`
	RepoIdentity  string        `json:"repoIdentity,omitempty"`
	DefaultBranch string        `json:"defaultBranch,omitempty"`
	Icon          string        `json:"icon,omitempty"`
	Color         string        `json:"color,omitempty"`
	LogoPath      string        `json:"logoPath,omitempty"`
	Repos         []ProjectRepo `json:"repos,omitempty"`
	Setup         *ProjectSetup `json:"setup,omitempty"`
	// GitHubIssues is nil if the sync was never on.
	GitHubIssues  *GitHubIssueSync `json:"githubIssues,omitempty"`
	ArchivedAt    *time.Time    `json:"archivedAt,omitempty"`
	LastTouchedAt *time.Time    `json:"lastTouchedAt,omitempty"`
	CreatedAt     time.Time     `json:"createdAt"`
	UpdatedAt     time.Time     `json:"updatedAt"`
	// Places are the other machines that have a copy of it, which the hub made.
	Places []ProjectPlace `json:"places,omitempty"`
}

// ProjectPlace is a machine's copy of a project.
type ProjectPlace struct {
	HostID   string `json:"hostId"`
	RootPath string `json:"rootPath"`
}

// At is the project as it is on another machine that has a copy.
func (p Project) At(hostID string) (Project, bool) {
	for _, place := range p.Places {
		if place.HostID == hostID {
			p.HostID, p.RootPath = hostID, place.RootPath
			return p, true
		}
	}
	return p, false
}

// ProjectRepo links a git repository checkout to a Project.
type ProjectRepo struct {
	ID           string `json:"id"`
	ProjectID    string `json:"projectId"`
	Name         string `json:"name"`
	RepoFullName string `json:"repoFullName,omitempty"` // e.g. "owner/repo"
	LocalPath    string `json:"localPath"`
	RemoteURL    string `json:"remoteUrl,omitempty"`
	BaseBranch   string `json:"baseBranch,omitempty"`
	Mode         string `json:"mode,omitempty"` // "worktree" | "checkout"
	Position     int    `json:"position"`
}

// ProjectSetupHook defines a setup script step run when initializing a worktree.
type ProjectSetupHook struct {
	Name    string `json:"name"`
	Command string `json:"command"`
	Cwd     string `json:"cwd,omitempty"`
	Timeout int    `json:"timeoutSeconds,omitempty"`
}

// ProjectSetup holds project setup scripts, version history metadata, and last run status.
type ProjectSetup struct {
	ProjectID     string             `json:"projectId"`
	Version       int                `json:"version"`
	Hooks         []ProjectSetupHook `json:"hooks,omitempty"`
	InstallScript string             `json:"installScript,omitempty"`
	RunScript     string             `json:"runScript,omitempty"`
	LastStatus    string             `json:"lastStatus,omitempty"` // "idle" | "running" | "succeeded" | "failed"
	LastLog       string             `json:"lastLog,omitempty"`
	LastRunAt     *time.Time         `json:"lastRunAt,omitempty"`
	UpdatedAt     time.Time          `json:"updatedAt"`
}

// EnvVarScope identifies where an environment variable applies.
type EnvVarScope string

const (
	EnvScopeGlobal  EnvVarScope = "global"
	EnvScopeProject EnvVarScope = "project"
	EnvScopeThread  EnvVarScope = "thread"
)

// EnvVar stores a local environment variable scoped to global, project, or thread.
type EnvVar struct {
	ID        string      `json:"id"`
	Scope     EnvVarScope `json:"scope"`
	ScopeID   string      `json:"scopeId,omitempty"`
	Key       string      `json:"key"`
	Value     string      `json:"value,omitempty"` // Redacted on list if Secret=true unless explicitly revealed
	Secret    bool        `json:"secret,omitempty"`
	CreatedAt time.Time   `json:"createdAt"`
	UpdatedAt time.Time   `json:"updatedAt"`
}

// Worktree represents a Nova-managed git worktree on disk.
type Worktree struct {
	ID            string     `json:"id"`
	HostID        string     `json:"hostId,omitempty"`
	ProjectID     string     `json:"projectId,omitempty"`
	ThreadID      string     `json:"threadId,omitempty"`
	Name          string     `json:"name"`
	Path          string     `json:"path"`
	RepoPath      string     `json:"repoPath"`
	Branch        string     `json:"branch"`
	BaseBranch    string     `json:"baseBranch,omitempty"`
	HeadSHA       string     `json:"headSha,omitempty"`
	Dirty         bool       `json:"dirty"`
	DiskBytes     int64      `json:"diskBytes,omitempty"`
	ArchivedAt    *time.Time `json:"archivedAt,omitempty"`
	CreatedAt     time.Time  `json:"createdAt"`
	UpdatedAt     time.Time  `json:"updatedAt"`
}

// CheckoutInfo describes a discovered local git checkout on disk.
type CheckoutInfo struct {
	Path          string `json:"path"`
	GitDir        string `json:"gitDir,omitempty"`
	CommonGitDir  string `json:"commonGitDir,omitempty"`
	RepoIdentity  string `json:"repoIdentity,omitempty"`
	RepoFullName  string `json:"repoFullName,omitempty"`
	RemoteURL     string `json:"remoteUrl,omitempty"`
	Branch        string `json:"branch,omitempty"`
	DefaultBranch string `json:"defaultBranch,omitempty"`
	HeadSHA       string `json:"headSha,omitempty"`
	Dirty         bool   `json:"dirty"`
	IsWorktree    bool   `json:"isWorktree"`
}

// GitHubRepo describes a GitHub repository returned by project.searchGitHub.
type GitHubRepo struct {
	FullName      string    `json:"fullName"`
	Name          string    `json:"name"`
	Owner         string    `json:"owner"`
	Description   string    `json:"description,omitempty"`
	URL           string    `json:"url"`
	CloneURL      string    `json:"cloneUrl"`
	SSHURL        string    `json:"sshUrl,omitempty"`
	DefaultBranch string    `json:"defaultBranch,omitempty"`
	Language      string    `json:"language,omitempty"`
	Private       bool      `json:"private,omitempty"`
	Archived      bool      `json:"archived,omitempty"`
	Fork          bool      `json:"fork,omitempty"`
	Stars         int       `json:"stars,omitempty"`
	UpdatedAt     time.Time `json:"updatedAt,omitempty"`
}

// ProjectDirEntry describes a subdirectory returned by project.browseDirs.
type ProjectDirEntry struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	IsGitRepo bool   `json:"isGitRepo,omitempty"`
}

// --- Threads, Captains, Runs, Messages & Takeovers ---

// ThreadKind distinguishes normal threads from captains, side threads, subagents, and automations.
type ThreadKind string

const (
	ThreadKindThread     ThreadKind = "thread"
	ThreadKindCaptain    ThreadKind = "captain"
	ThreadKindSideThread ThreadKind = "side_thread"
	ThreadKindSubagent   ThreadKind = "subagent"
	ThreadKindAutomation ThreadKind = "automation"
)

// ThreadStatus summarizes the live execution state of a thread.
type ThreadStatus string

const (
	ThreadStatusIdle    ThreadStatus = "idle"
	ThreadStatusWorking ThreadStatus = "working"
	ThreadStatusWaiting ThreadStatus = "waiting" // Waiting on user takeover / approval / clarify
	ThreadStatusError   ThreadStatus = "error"
	// ThreadStatusBackground is a thread whose agent has ended its turn until
	// work that it started in the background is over. It takes messages.
	ThreadStatusBackground ThreadStatus = "background"
)


// AtWork reports whether the thread's agent works, or waits for work of its own.
func (t Thread) AtWork() bool {
	return t.Status == ThreadStatusWorking || t.Status == ThreadStatusBackground || t.ActiveRunID != ""
}

// MessageWait is what becomes of a message that waits for a thread's agent.
type MessageWait string

const (
	MessageComing MessageWait = "coming" // It starts a run by itself.
	MessageHeld   MessageWait = "held"   // The user has to do something first.
)

// RunErrorRestarted is the error of a run that was aborted because Nova ended.
const RunErrorRestarted = "daemon restarted before run completed"

// ContinueID is the command ID of the message that has a run which was cut off go
// on. Whoever sends it, the hub or an app, it goes on once.
func ContinueID(runID string) string { return "continue-" + runID }

// ContinuesStopped is the Run.Continues of a run that was cut off and that the user
// stopped before it went on.
const ContinuesStopped = "stopped"

// ContinuePrompt has the agent go on after its run was cut off.
const ContinuePrompt = "Nova restarted while you were working, so your last turn was cut off. Check what is already done, then continue from there."

// LimitContinuePrompt has the agent go on after a usage limit ended its run.
const LimitContinuePrompt = "A usage limit ended your last turn. Check what is already done, then continue from there."

// RunLimit is the usage limit that ended a thread's latest run.
type RunLimit struct {
	RunID string `json:"runId"` // See ContinueID.
	// ResetsAt is when the provider said that the limit resets, if it did.
	ResetsAt *time.Time `json:"resetsAt,omitempty"`
	Then     LimitThen  `json:"then"`
}

// LimitThen is what becomes of a run when the usage limit that ended it resets.
type LimitThen string

const (
	LimitContinues  LimitThen = "continues" // It goes on by itself, unless the user says no.
	LimitWaits      LimitThen = "waits"     // It doesn't, unless the user says so.
	LimitOtherLogin LimitThen = "login"     // The user has to have it go on: the login may be another one.
	LimitForUser    LimitThen = "user"      // The user has to have it go on: the model is another one, or the thread waits for them.
	LimitAsleep     LimitThen = "asleep"    // It goes on by itself once its machine is awake.
)

// RunStatus represents the lifecycle state of a single agent run.
type RunStatus string

const (
	RunStatusStarting    RunStatus = "starting"
	RunStatusRunning     RunStatus = "running"
	RunStatusWaiting     RunStatus = "waiting"
	RunStatusCompleted   RunStatus = "completed"
	RunStatusInterrupted RunStatus = "interrupted"
	RunStatusAborted     RunStatus = "aborted"
	RunStatusFailed      RunStatus = "failed"
)

// ReasoningEffort controls provider reasoning depth.
type ReasoningEffort string

const (
	EffortDefault ReasoningEffort = ""
	EffortInstant ReasoningEffort = "instant"
	EffortMinimal ReasoningEffort = "minimal"
	EffortLow     ReasoningEffort = "low"
	EffortMedium  ReasoningEffort = "medium"
	EffortHigh    ReasoningEffort = "high"
	EffortXHigh   ReasoningEffort = "xhigh"
	EffortMax     ReasoningEffort = "max"
)

// ModelSpeed controls provider execution speed / service tier.
type ModelSpeed string

const (
	ModelSpeedStandard  ModelSpeed = ""
	ModelSpeedFast      ModelSpeed = "fast"
	ModelSpeedUltrafast ModelSpeed = "ultrafast"
)

// ThreadDisposition tracks the inbox / activity workflow state of a thread.
type ThreadDisposition string

const (
	DispositionOpen    ThreadDisposition = "open"
	DispositionSnoozed ThreadDisposition = "snoozed"
	DispositionSettled ThreadDisposition = "settled"
)

// PermissionMode configures tool-approval behavior for a thread/run.
type PermissionMode string

const (
	PermissionSupervised PermissionMode = "supervised"
	PermissionAutoEdit   PermissionMode = "auto_edit"
	PermissionFullAccess PermissionMode = "full_access"
	PermissionPlan       PermissionMode = "plan"
)

// OrPlan is m by its usual name, or Plan if it is no known mode: an agent would
// take that for one that allows more.
func (m PermissionMode) OrPlan() PermissionMode {
	switch {
	case m == "ask":
		return PermissionSupervised
	case !m.Valid():
		return PermissionPlan
	}
	return m
}

// AllowsLess reports whether m allows less than other. None allows least.
func (m PermissionMode) AllowsLess(other PermissionMode) bool {
	order := []PermissionMode{PermissionPlan, PermissionSupervised, PermissionAutoEdit, PermissionFullAccess}
	return slices.Index(order, m.OrPlan()) < slices.Index(order, other.OrPlan())
}

// Valid reports whether m is empty (inherit the default) or a known mode.
func (m PermissionMode) Valid() bool {
	switch m {
	case "", PermissionSupervised, PermissionAutoEdit, PermissionFullAccess, PermissionPlan:
		return true
	}
	return false
}

// CaptainMeta holds persona metadata when Thread.Kind == ThreadKindCaptain.
type CaptainMeta struct {
	Alias       string   `json:"alias,omitempty"`
	Description string   `json:"description,omitempty"`
	AvatarEmoji string   `json:"avatarEmoji,omitempty"`
	AvatarPath  string   `json:"avatarPath,omitempty"`
	Color       string   `json:"color,omitempty"`
	SystemNote  string   `json:"systemNote,omitempty"`
	VolumeID    string   `json:"volumeId,omitempty"`
	CrewIDs     []string `json:"crewIds,omitempty"`
}

// DiffStat summarizes line and file deltas for a thread or turn.
type DiffStat struct {
	FilesChanged int `json:"filesChanged"`
	Additions    int `json:"additions"`
	Deletions    int `json:"deletions"`
}

// ContextSegment accounts for a named slice of the model context window.
type ContextSegment struct {
	// ID is the canonical category key: "system_prompt" | "tools" | "memory" |
	// "skills" | "tool_calls" | "messages" | "other". Empty on older values,
	// which carry only Label.
	ID     string `json:"id,omitempty"`
	Label  string `json:"label"`
	Tokens int64  `json:"tokens"`
}

// ContextUsage tracks live context window consumption and compaction threshold.
type ContextUsage struct {
	UsedTokens       int64            `json:"usedTokens"`
	LimitTokens      int64            `json:"limitTokens"`
	CompactAtTokens  int64            `json:"compactAtTokens,omitempty"`
	PercentUsed      float64          `json:"percentUsed"`
	Segments         []ContextSegment `json:"segments,omitempty"`
	LastCompactedAt  *time.Time       `json:"lastCompactedAt,omitempty"`
}

// TodoItem represents an agent-tracked task item shown in Thread Overview.
type TodoItem struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"` // "pending" | "in_progress" | "completed" | "canceled"
}

// Thread is the core conversation & workspace entity (Nova "Jam").
type Thread struct {
	ID                string          `json:"id"`
	HostID            string          `json:"hostId,omitempty"`
	Code              string          `json:"code,omitempty"` // e.g. "NOVA-42"
	Kind              ThreadKind      `json:"kind"`
	ProjectID         string          `json:"projectId,omitempty"`
	ParentThreadID    string          `json:"parentThreadId,omitempty"`
	Subagent          *SubagentSummary `json:"subagent,omitempty"`
	CaptainID         string          `json:"captainId,omitempty"`
	CrewPlace *CrewPlace `json:"crewPlace,omitempty"` // in a Captain's crew list
	AutomationID      string          `json:"automationId,omitempty"`
	MovedFromHostID   string          `json:"movedFromHostId,omitempty"`
	MovedFromThreadID string          `json:"movedFromThreadId,omitempty"`
	MovedToHostID     string          `json:"movedToHostId,omitempty"`
	MovedToThreadID   string          `json:"movedToThreadId,omitempty"`
	Title             string          `json:"title"`
	TitleCustom     bool            `json:"titleCustom,omitempty"`
	CaptainMeta     *CaptainMeta    `json:"captainMeta,omitempty"`
	FolderID        string          `json:"folderId,omitempty"`
	Tags            []string        `json:"tags,omitempty"`
	Pinned          bool              `json:"pinned,omitempty"`
	Settled         bool              `json:"settled,omitempty"`
	Disposition     ThreadDisposition `json:"disposition,omitempty"`
	SnoozedUntil    *time.Time        `json:"snoozedUntil,omitempty"`
	Archived        bool              `json:"archived,omitempty"`
	UnreadCount     int               `json:"unreadCount,omitempty"`
	NeedsAttention  bool              `json:"needsAttention,omitempty"`
	AttentionReason string            `json:"attentionReason,omitempty"`
	Status          ThreadStatus      `json:"status"`
	LastError       string            `json:"lastError,omitempty"`
	// LastRunStatus is that of the latest run, also while it goes on. It is blank
	// for a thread that never ran, or if the hub can't tell.
	LastRunStatus RunStatus `json:"lastRunStatus,omitempty"`
	// LastRunCutOff is the ID of that run if it was cut off because Nova restarted on
	// the thread's machine, and the user decides whether it goes on. See ContinueID.
	LastRunCutOff string `json:"lastRunCutOff,omitempty"`
	// ContinuesSoon says that it was cut off so, and goes on by itself.
	ContinuesSoon bool `json:"continuesSoon,omitempty"`
	// LastRunUnsent says that it was cut off so before its agent got the message.
	LastRunUnsent bool `json:"lastRunUnsent,omitempty"`
	// LastRunLimit is set if that run ended at a usage limit.
	LastRunLimit *RunLimit `json:"lastRunLimit,omitempty"`
	// LastRunStartedAt is when that run began.
	LastRunStartedAt *time.Time `json:"lastRunStartedAt,omitempty"`
	// Retry is set while the agent's provider doesn't answer and is asked again.
	Retry *ProviderRetry `json:"retry,omitempty"`
	// WaitsForUpdate is set while the turn can't start, as Nova updates the agent's CLI.
	WaitsForUpdate bool `json:"waitsForUpdate,omitempty"`
	// Background is the work that the agent waits for after its turn.
	Background []BackgroundTask `json:"background,omitempty"`
	// WaitingMessage says that the thread has a message that its agent hasn't got.
	WaitingMessage MessageWait `json:"waitingMessage,omitempty"`
	// AsksCaptain is set while the last that a crew thread told its Captain is a
	// question without an answer.
	AsksCaptain bool `json:"asksCaptain,omitempty"`
	// AnsweredAt is when a run of the user last completed or failed, by the clock
	// of its machine. Crew has none. The hub sets UnreadCount by it.
	AnsweredAt *time.Time `json:"answeredAt,omitempty"`
	ActiveRunID     string            `json:"activeRunId,omitempty"`
	ProviderID      string            `json:"providerId,omitempty"`
	ModelID         string            `json:"modelId,omitempty"`
	Effort          ReasoningEffort   `json:"effort,omitempty"`
	Speed           ModelSpeed        `json:"speed,omitempty"`
	PermissionMode  PermissionMode    `json:"permissionMode,omitempty"`
	// DefaultAccess is what the thread's machine takes a blank PermissionMode for.
	DefaultAccess PermissionMode `json:"defaultAccess,omitempty"`
	// PlanEntry tells one time in plan mode from the next, for LeavePlan. It is
	// blank if the thread's machine doesn't know what the thread had before.
	PlanEntry string `json:"planEntry,omitempty"`
	// AccessAfterPlan is what a thread in plan mode goes back to after it. An
	// older machine leaves it blank.
	AccessAfterPlan PermissionMode `json:"accessAfterPlan,omitempty"`
	// LivePermissionMode is the most the running turn may use. It stays at
	// the old mode until the agent confirms a reduction. Older machines may omit it.
	LivePermissionMode PermissionMode `json:"livePermissionMode,omitempty"`
	WorktreePath    string          `json:"worktreePath,omitempty"`
	WorktreeMode    string          `json:"worktreeMode,omitempty"` // "worktree" | "checkout" | "scratch"
	Branch          string          `json:"branch,omitempty"`
	DiffStat        *DiffStat       `json:"diffStat,omitempty"`
	ContextUsage    *ContextUsage   `json:"contextUsage,omitempty"`
	Todos           []TodoItem      `json:"todos,omitempty"`
	PaneLayoutJSON  json.RawMessage   `json:"paneLayoutJson,omitempty"`
	CacheExpires    *time.Time        `json:"cacheExpires,omitempty"`
	LastTurnEndedAt *time.Time        `json:"lastTurnEndedAt,omitempty"`
	LastMessageAt   *time.Time        `json:"lastMessageAt,omitempty"`
	ArchivedAt      *time.Time      `json:"archivedAt,omitempty"`
	CreatedAt       time.Time       `json:"createdAt"`
	UpdatedAt       time.Time       `json:"updatedAt"`
}

// ToStore returns the thread without what is so only right now, and which its
// machine tells with every answer.
func (t Thread) ToStore() Thread {
	t.Retry, t.WaitsForUpdate, t.Background = nil, false, nil
	return t
}

// ProviderRetry says that an agent asks its provider again, as that didn't answer.
type ProviderRetry struct {
	Attempt int `json:"attempt,omitempty"`
	Of      int `json:"of,omitempty"`     // how many there are at most
	Status  int `json:"status,omitempty"` // of the failed answer, as HTTP has it, or 0 without one
}

// BackgroundTask is something that an agent started and that runs on after its
// turn. Its name can be empty.
type BackgroundTask struct {
	// StopID is an opaque handle for this live task. Absent on older
	// machines and for agents that can't stop one task.
	StopID    string    `json:"stopId,omitempty"`
	Name      string    `json:"name,omitempty"`
	StartedAt time.Time `json:"startedAt"`
}

// TokenUsage records token counts and estimated USD cost for a run or turn.
type TokenUsage struct {
	InputTokens      int64   `json:"inputTokens"`
	OutputTokens     int64   `json:"outputTokens"`
	CacheReadTokens  int64   `json:"cacheReadTokens,omitempty"`
	CacheWriteTokens int64   `json:"cacheWriteTokens,omitempty"`
	ReasoningTokens  int64   `json:"reasoningTokens,omitempty"`
	TotalTokens      int64   `json:"totalTokens"`
	EstimatedCostUSD float64 `json:"estimatedCostUsd,omitempty"`
}

// RunStarter says what a run is about, for its notification. It is empty if that
// isn't known, as for a run of an older version.
type RunStarter string

const (
	// RunByUser: the user's message started the run, or joined it.
	RunByUser RunStarter = "user"
	// RunByItself: a report, an agent's message or a schedule started it.
	RunByItself RunStarter = "automatic"
)

// LimitLoginUnknown is the Run.LimitLogin of a login that can't be told from others.
const LimitLoginUnknown = "?"

// Run tracks one execution attempt against a provider adapter inside a thread.
type Run struct {
	ID                string      `json:"id"`
	ThreadID          string      `json:"threadId"`
	Ordinal           int         `json:"ordinal"`
	ProviderID        string      `json:"providerId"`
	ProviderSessionID string      `json:"providerSessionId,omitempty"`
	ModelID           string      `json:"modelId"`
	Status            RunStatus   `json:"status"`
	Error             string      `json:"error,omitempty"`
	Usage             *TokenUsage `json:"usage,omitempty"`
	StartedAt         time.Time   `json:"startedAt"`
	CompletedAt       *time.Time  `json:"completedAt,omitempty"`
	StartedBy         RunStarter  `json:"startedBy,omitempty"`
	// Continues is the run that was cut off and that this one goes on with by itself,
	// or, if this one was cut off too, why it doesn't go on by itself.
	Continues string `json:"-"`
	// LimitLogin tells the login apart whose usage limit ended the run, by a hash. It
	// is LimitLoginUnknown if that isn't certain, and empty if no limit ended the run.
	LimitLogin string `json:"-"`
	// LimitResetsAt is when the provider said that the limit resets.
	LimitResetsAt *time.Time `json:"-"`
	// LimitChoice is what the user chose for then, or empty if their setting decides.
	LimitChoice LimitThen `json:"-"`
	// Answer is how the agent's last words begin: those after its last tool call.
	Answer string `json:"answer,omitempty"`
}

// CutOffNote begins the ID of an answer that the hub added to a run that a restart
// cut off, for the chat to say so.
const CutOffNote = "cut_"

// IsCutOffNote reports whether m is such an answer, which the agent didn't write.
func (m Message) IsCutOffNote() bool { return strings.HasPrefix(m.ID, CutOffNote) }

// MessageRole identifies the author of a timeline message.
type MessageRole string

const (
	RoleUser      MessageRole = "user"
	RoleAssistant MessageRole = "assistant"
	RoleSystem    MessageRole = "system"
)

// ContentPart is a typed segment of a message (text, reasoning, attachment, diff ref, drive ref).
type ContentPart struct {
	Type         string `json:"type"` // "text" | "reasoning" | "attachment" | "mention" | "diff_ref" | "drive_ref" | "error" | "compact"
	Text         string `json:"text,omitempty"`
	AttachmentID string `json:"attachmentId,omitempty"`
	Filename     string `json:"filename,omitempty"`
	MimeType     string `json:"mimeType,omitempty"`
	Path         string `json:"path,omitempty"`
	VolumeID     string `json:"volumeId,omitempty"`
}

// MessageVersion records an editable/branchable revision of a user message.
type MessageVersion struct {
	VersionID string        `json:"versionId"`
	Index     int           `json:"index"`
	Text      string        `json:"text"`
	Parts     []ContentPart `json:"parts,omitempty"`
	CreatedAt time.Time     `json:"createdAt"`
}

// Message is a conversation turn entry in a thread timeline, supporting edit
// history and conversation branching.
type Message struct {
	ID              string           `json:"id"`
	ThreadID        string           `json:"threadId"`
	RunID           string           `json:"runId,omitempty"`
	Role            MessageRole      `json:"role"`
	Status          string           `json:"status"` // "streaming" | "complete" | "aborted" | "error"
	CutOff          bool             `json:"cutOff,omitempty"` // Aborted because Nova restarted, not by the user.
	Text            string           `json:"text"`
	Reasoning       string           `json:"reasoning,omitempty"`
	Thoughts        []Thought        `json:"thoughts,omitempty"` // Where the blocks of Reasoning belong; none if they come first.
	Parts           []ContentPart    `json:"parts,omitempty"`
	Attachments     []Attachment     `json:"attachments,omitempty"`
	ParentMessageID string           `json:"parentMessageId,omitempty"`
	EditOfMessageID string           `json:"editOfMessageId,omitempty"`
	ActiveVersion   int              `json:"activeVersion,omitempty"`
	VersionCount    int              `json:"versionCount,omitempty"`
	Versions        []MessageVersion `json:"versions,omitempty"`
	BranchID        string           `json:"branchId,omitempty"`
	ModelID         string           `json:"modelId,omitempty"`
	Usage           *TokenUsage      `json:"usage,omitempty"`
	CreatedAt       time.Time        `json:"createdAt"`
	UpdatedAt       time.Time        `json:"updatedAt"`
	// SteerPending marks a user message steered into a running turn that the
	// provider has not taken yet (it waits for the current step to finish).
	// Set by message.list from live hub state; never persisted.
	SteerPending bool `json:"steerPending,omitempty"`
	// Actions are the reply action buttons attached to this message,
	// hydrated by message.list.
	Actions []ReplyAction `json:"actions,omitempty"`
}

// Thought is a block of a message's reasoning. It goes on up to the next one's
// At, or to the end.
type Thought struct {
	At   int `json:"at"`   // How many bytes of the reasoning come before it.
	Text int `json:"text"` // How many bytes of the message's text came before it.
}

// Place is where in a message a call was made: after so many bytes of its text
// and of its reasoning.
type Place struct {
	Text    int `json:"text"`
	Thought int `json:"thought"`
}

// TurnItemKind classifies structured tool activity rows in a turn.
type TurnItemKind string

const (
	TurnItemToolCall         TurnItemKind = "tool_call"
	TurnItemCommand          TurnItemKind = "command"
	TurnItemFileEdit         TurnItemKind = "file_edit"
	TurnItemFileRead         TurnItemKind = "file_read"
	TurnItemSearch           TurnItemKind = "search"
	TurnItemSubagent         TurnItemKind = "subagent"
	TurnItemMCPTool          TurnItemKind = "mcp_tool"
	TurnItemWebSearch        TurnItemKind = "web_search"
	TurnItemKindNotification TurnItemKind = "notification"
	// What a subagent wrote and thought is in OutputPreview. ParentID is set.
	TurnItemSubagentText    TurnItemKind = "subagent_text"
	TurnItemSubagentThought TurnItemKind = "subagent_thought"
)

// TurnItemPhase tracks the live phase of a TurnItem.
type TurnItemPhase string

const (
	TurnPhaseForming TurnItemPhase = "forming"
	TurnPhaseRunning TurnItemPhase = "running"
	TurnPhaseDone    TurnItemPhase = "done"
	TurnPhaseFailed  TurnItemPhase = "failed"
)

// DeniedByUser is the Error of a tool call that the user refused without a word.
const DeniedByUser = "Denied by user"

// ToolStopped is the Error of a tool call that ended as its agent was stopped,
// by the user or for a message that couldn't wait.
const ToolStopped = "Stopped"

// DeniedWithReason starts the Error of one that the user refused with a reason;
// the user's words follow.
const DeniedWithReason = DeniedByUser + ". The user's own words:"

// CompareTurnItems is the order of message.list, including timestamp ties.
func CompareTurnItems(a, b TurnItem) int {
	if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Ordinal, b.Ordinal); c != 0 {
		return c
	}
	return cmp.Compare(a.ID, b.ID)
}

// TurnItem stores a render-only summary of a tool call, shell command, file
// change, or subagent invocation. Full raw stdout/stderr lives in the per-thread
// JSONL journal at JournalOffset.
type TurnItem struct {
	ID            string          `json:"id"`
	ThreadID      string          `json:"threadId"`
	RunID         string          `json:"runId"`
	MessageID     string          `json:"messageId,omitempty"`
	Ordinal       int             `json:"ordinal"`
	Kind          TurnItemKind    `json:"kind"`
	Phase         TurnItemPhase   `json:"phase"`
	ToolCallID    string          `json:"toolCallId,omitempty"`
	ToolName      string          `json:"toolName,omitempty"`
	Title         string          `json:"title,omitempty"`
	InputSummary  string          `json:"inputSummary,omitempty"`
	OutputPreview string          `json:"outputPreview,omitempty"`
	TouchedPaths  []string        `json:"touchedPaths,omitempty"`
	SubThreadID   string          `json:"subThreadId,omitempty"`
	ExitCode      *int            `json:"exitCode,omitempty"`
	DurationMs    int64           `json:"durationMs,omitempty"`
	Error         string          `json:"error,omitempty"`
	Place         *Place          `json:"place,omitempty"`    // In the message; nil if the hub didn't note it.
	ParentID      string          `json:"parentId,omitempty"` // The item of the subagent whose work it is.
	JournalOffset int64           `json:"journalOffset"`
	JournalLength int64           `json:"journalLength,omitempty"`
	Meta          json.RawMessage `json:"meta,omitempty"`
	CreatedAt     time.Time       `json:"createdAt"`
	UpdatedAt     time.Time       `json:"updatedAt"`
	ReceivedAt    time.Time       `json:"-"` // Local arrival of a live update, never a version.

	borrowedCreatedAt bool // MergeSteps kept another version's CreatedAt for sorting only.
}

// RuntimeRequestKind distinguishes interactive takeover cards shown above the composer.
type RuntimeRequestKind string

const (
	RequestKindClarify    RuntimeRequestKind = "clarify"
	RequestKindPermission RuntimeRequestKind = "permission"
	RequestKindEnvRequest RuntimeRequestKind = "env_request"
)

// RuntimeRequestStatus tracks whether a takeover prompt is awaiting user action.
type RuntimeRequestStatus string

const (
	RequestStatusPending   RuntimeRequestStatus = "pending"
	RequestStatusResolved  RuntimeRequestStatus = "resolved"
	RequestStatusCanceled  RuntimeRequestStatus = "canceled"
	RequestStatusDismissed RuntimeRequestStatus = "dismissed"
)

// ClarifyOption is a selectable answer inside a ClarifyQuestion (1-9 hotkey).
type ClarifyOption struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	Recommended bool   `json:"recommended,omitempty"`
}

// ClarifyQuestion is one step inside a clarify takeover prompt.
type ClarifyQuestion struct {
	ID          string          `json:"id"`
	Prompt      string          `json:"prompt"`
	MultiSelect bool            `json:"multiSelect,omitempty"`
	AllowOther  bool            `json:"allowOther,omitempty"`
	Secret      bool            `json:"secret,omitempty"` // The answer is for the agent alone, see RuntimeRequest.Shown.
	Options     []ClarifyOption `json:"options,omitempty"`
}

// EnvRequestField describes one missing environment variable requested by an agent.
type EnvRequestField struct {
	Key         string `json:"key"`
	Description string `json:"description,omitempty"`
	URL         string `json:"url,omitempty"`
	Secret      bool   `json:"secret,omitempty"`
	Required    bool   `json:"required,omitempty"`
	DefaultVal  string `json:"defaultValue,omitempty"`
}

// RuntimeRequestResolution captures the user's answer to a RuntimeRequest.
type RuntimeRequestResolution struct {
	Decision      string              `json:"decision,omitempty"` // "allow" | "always" | "deny" | "submit" | "later"
	RulePattern   string              `json:"rulePattern,omitempty"`
	Answers       map[string][]string `json:"answers,omitempty"` // questionID -> selected option IDs / custom text
	EnvValues     map[string]string   `json:"envValues,omitempty"`
	EnvScope      EnvVarScope         `json:"envScope,omitempty"` // "thread" | "project" | "global"
	SavedKeys     []string            `json:"savedKeys,omitempty"`
	EnvScriptPath string              `json:"envScriptPath,omitempty"`
	SecretFiles   map[string]string   `json:"secretFiles,omitempty"`
	EnvFilePath   string              `json:"envFilePath,omitempty"`
	Note          string              `json:"note,omitempty"`
	// Outcome is what came of an allowed ToolCrossThreadSend, set by the hub.
	// It is empty while the message is on its way.
	Outcome string `json:"outcome,omitempty"`
	// Access is what the agent carries out its plan with, as the user saw or
	// picked it: exactly that, whatever the thread has by now. It goes only with a
	// yes to a plan, and only to a machine with CapabilityPlanAccess: an older one
	// ignores it. Without it the thread goes back to what it had before.
	Access PermissionMode `json:"access,omitempty"`
	// AccessGiven says that the agent took Access with the yes. The thread's daemon
	// sets it, for a hub that didn't get the reply.
	AccessGiven bool `json:"accessGiven,omitempty"`
}

// ToolCrossThreadSend is the ToolName of a card on which the user allows an
// agent's message to a thread with more rights, that once.
const ToolCrossThreadSend = "cross_thread_send"

// Outcomes of a ToolCrossThreadSend that was allowed.
const (
	SendOutcomeSent    = "sent"
	SendOutcomeFailed  = "failed"  // The reason is in the note.
	SendOutcomeUnknown = "unknown" // The daemon ended in between.
)

// RuntimeRequest represents a pending or resolved takeover prompt (clarify,
// permission approval, or environment variable request).
type RuntimeRequest struct {
	ID          string                    `json:"id"`
	ThreadID    string                    `json:"threadId"`
	RunID       string                    `json:"runId"`
	ToolCallID  string                    `json:"toolCallId,omitempty"`
	Kind        RuntimeRequestKind        `json:"kind"`
	Status      RuntimeRequestStatus      `json:"status"`
	Title       string                    `json:"title"`
	Description string                    `json:"description,omitempty"`
	ToolName    string                    `json:"toolName,omitempty"`
	Command     string                    `json:"command,omitempty"`
	TargetPath  string                    `json:"targetPath,omitempty"`
	EnvFile     string                    `json:"envFile,omitempty"`
	Questions   []ClarifyQuestion         `json:"questions,omitempty"`
	EnvFields   []EnvRequestField         `json:"envFields,omitempty"`
	// Reason is why the agent program asks, in its own words. OnceOnly says
	// that it takes a yes for this one call only, not "always".
	Reason     string                    `json:"reason,omitempty"`
	OnceOnly   bool                      `json:"onceOnly,omitempty"`
	// RawInput says that Title and Description may have the tool's input as
	// it is, such as a command or a file's content.
	RawInput   bool                      `json:"rawInput,omitempty"`
	// Files are the changes that a pending request asks for, as far as the
	// agent program tells them.
	Files      []RequestedFile           `json:"files,omitempty"`
	// ProviderID is the agent that asks. The thread's can be another by now.
	ProviderID string                    `json:"providerId,omitempty"`
	// FullAccessProblem is why the agent can't carry out this plan, which waits,
	// with full access. It is blank if it can.
	FullAccessProblem string `json:"fullAccessProblem,omitempty"`
	// AutoEditProblem is the same for PermissionAutoEdit.
	AutoEditProblem string `json:"autoEditProblem,omitempty"`
	// AccessGiven is the picked access that the agent took with the yes to its plan.
	// Only the result of that very answer has it: not if the agent refused, nor if
	// the answer is sent again.
	AccessGiven PermissionMode `json:"accessGiven,omitempty"`
	Resolution *RuntimeRequestResolution `json:"resolution,omitempty"`
	CreatedAt   time.Time                 `json:"createdAt"`
	ResolvedAt  *time.Time                `json:"resolvedAt,omitempty"`
}

// RequestedFile is a change of a file that waits for a yes. Its Patch has only the
// hunks. It was cut if Truncated, while Additions and Deletions count the whole.
type RequestedFile struct {
	DiffFile
	Note string `json:"note,omitempty"`
	// Partial says that the patch leaves something out, which Note tells.
	Partial bool `json:"partial,omitempty"`
}

// CountedRequestID reports whether an agent counted up to id, as Codex and ACP
// agents do in each process, so that others have it too.
func CountedRequestID(id string) bool {
	for _, prefix := range []string{"codex_req_", "acp_req_"} {
		if n, ok := strings.CutPrefix(id, prefix); ok && len(n) < 20 { // no UUID
			return true
		}
	}
	return false
}

// Key tells a request from those of all other threads. Two machines may give
// theirs the same ID.
func (r RuntimeRequest) Key() string { return r.ThreadID + "/" + r.ID }

// QueuedMessageModeNotification identifies internal Captain wake/completion
// notifications queued behind an active run rather than user follow-ups.
const QueuedMessageModeNotification = "notification"

// QueuedMessageModeSteerRedispatch identifies an undelivered steer queued for
// the next turn. Its user message already exists, so sending it persists none.
const QueuedMessageModeSteerRedispatch = "steer-redispatch"

// QueuedMessageModeWaiting identifies a message that the hub keeps until the
// thread's machine is awake.
const QueuedMessageModeWaiting = "waiting"

// QueuedMessage is a follow-up message queued while an agent run is active.
type QueuedMessage struct {
	ID          string       `json:"id"`
	ThreadID    string       `json:"threadId"`
	Text        string       `json:"text"`
	Attachments []Attachment `json:"attachments,omitempty"`
	Mode        string       `json:"mode,omitempty"` // "queue" | "steer" | "notification" | "waiting"
	Position    int          `json:"position"`
	CreatedAt   time.Time    `json:"createdAt"`
	Error       string       `json:"error,omitempty"` // why a waiting message could not be delivered
	Reason      string       `json:"reason,omitempty"` // why a waiting message waits on, if the machine was tried
	// Held says that it was queued before Nova restarted, and that the user has to send
	// it, or another message, before it goes out.
	Held bool `json:"held,omitempty"`

	// EditID names the edit that keeps the message from being sent.
	EditID string `json:"editId,omitempty"`
	// EditDue says that it would have been sent if it weren't for the edit.
	EditDue bool `json:"-"`

	// Settings is nil for a message that was sent without its own.
	Settings *QueuedSettings `json:"-"`
	// StartedBy is for the run that the message starts.
	StartedBy RunStarter `json:"-"`
}

// QueuedSettings are those that a queued message was sent with. ProviderID,
// ModelID, Effort and Speed go together: without a ProviderID the message
// takes the thread's, and without a PermissionMode the thread's access. It
// never gets more access than the thread has when it runs.
type QueuedSettings struct {
	ProviderID     string          `json:"providerId,omitempty"`
	ModelID        string          `json:"modelId,omitempty"`
	Effort         ReasoningEffort `json:"effort,omitempty"`
	Speed          ModelSpeed      `json:"speed,omitempty"`
	PermissionMode PermissionMode  `json:"permissionMode,omitempty"`
}

// --- Folders & Tags ---

// Folder organizes threads in the sidebar's Folders grouping mode.
type Folder struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Icon       string    `json:"icon,omitempty"`
	Color      string    `json:"color,omitempty"`
	Position   int       `json:"position"`
	Collapsed  bool      `json:"collapsed,omitempty"`
	ThreadIDs  []string  `json:"threadIds,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// Tag is a user-defined label assignable to threads.
type Tag struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Color     string    `json:"color,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// --- Git, Checkpoints, Diffs, Files, Search & Ports ---

// DiffScope selects which comparison range a diff request computes.
type DiffScope string

const (
	DiffScopeUncommitted DiffScope = "uncommitted"
	DiffScopeTurn        DiffScope = "turn"
	DiffScopePRPreview   DiffScope = "pr_preview"
)

// Checkpoint captures a turn's workspace snapshot in an isolated GIT_OBJECT_DIRECTORY.
type Checkpoint struct {
	ID        string    `json:"id"`
	ThreadID  string    `json:"threadId"`
	RunID     string    `json:"runId"`
	TurnIndex int       `json:"turnIndex"`
	TreeSHA   string    `json:"treeSha"`
	BaseSHA   string    `json:"baseSha"`
	StorePath string    `json:"storePath,omitempty"`
	Stats     *DiffStat `json:"stats,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

// TurnDiff represents the diff metadata between two turn checkpoints.
type TurnDiff struct {
	TurnIndex    int       `json:"turnIndex"`
	RunID        string    `json:"runId,omitempty"`
	CheckpointID string    `json:"checkpointId,omitempty"`
	FromSHA      string    `json:"fromSha"`
	ToSHA        string    `json:"toSha"`
	Summary      string    `json:"summary,omitempty"`
	Stats        DiffStat  `json:"stats"`
	ChangedPaths []string  `json:"changedPaths,omitempty"`
	CreatedAt    time.Time `json:"createdAt"`
}

// GitStatus summarizes repository state for a workspace or thread checkout.
type GitStatus struct {
	WorktreePath string   `json:"worktreePath"`
	Branch       string   `json:"branch"`
	Upstream     string   `json:"upstream,omitempty"`
	HeadSHA      string   `json:"headSha,omitempty"`
	Ahead        int      `json:"ahead"`
	Behind       int      `json:"behind"`
	Unpushed     int      `json:"unpushed,omitempty"` // commits that no remote branch of it has
	Clean        bool     `json:"clean"`
	Staged       []string `json:"staged,omitempty"`
	Modified     []string `json:"modified,omitempty"`
	Untracked    []string `json:"untracked,omitempty"`
	Conflicted   []string `json:"conflicted,omitempty"`
	DiffStat     DiffStat `json:"diffStat"`
}

// DiffFile describes a single file's diff metadata and optional unified patch.
type DiffFile struct {
	Path       string `json:"path"`
	OldPath    string `json:"oldPath,omitempty"`
	Status     string `json:"status"` // "added" | "modified" | "deleted" | "renamed" | "copied"
	Binary     bool   `json:"binary,omitempty"`
	Additions  int    `json:"additions"`
	Deletions  int    `json:"deletions"`
	Patch      string `json:"patch,omitempty"`
	OldContent string `json:"oldContent,omitempty"`
	NewContent string `json:"newContent,omitempty"`
	Truncated  bool   `json:"truncated,omitempty"`
}

// FileEntry describes a file or directory inside a workspace tree.
type FileEntry struct {
	Name      string    `json:"name"`
	Path      string    `json:"path"` // Workspace-relative slash path
	IsDir     bool      `json:"isDir"`
	Size      int64     `json:"size"`
	Mode      string    `json:"mode,omitempty"`
	GitStatus string    `json:"gitStatus,omitempty"` // "", "M", "A", "D", "?", "!"
	ModTime   time.Time `json:"modTime"`
}

// FileContent holds file contents returned by fs.read (UTF-8 text or base64 binary).
type FileContent struct {
	Path       string `json:"path"`
	Kind       string `json:"kind"` // "text" | "binary"
	Content    string `json:"content,omitempty"`
	Base64     string `json:"base64,omitempty"`
	MimeType   string `json:"mimeType,omitempty"`
	Size       int64  `json:"size"`
	SHA256     string `json:"sha256,omitempty"`
	TotalLines int    `json:"totalLines,omitempty"`
	Truncated  bool   `json:"truncated,omitempty"`
}

// SearchMatch is one line match inside a workspace content search result.
type SearchMatch struct {
	Path       string `json:"path"`
	Line       int    `json:"line"`
	Column     int    `json:"column,omitempty"`
	LineText   string `json:"lineText"`
	MatchStart int    `json:"matchStart,omitempty"`
	MatchEnd   int    `json:"matchEnd,omitempty"`
}

// SearchResult aggregates file-path or content search results.
type SearchResult struct {
	Query     string        `json:"query"`
	Files     []string      `json:"files,omitempty"`
	Matches   []SearchMatch `json:"matches,omitempty"`
	Truncated bool          `json:"truncated,omitempty"`
	ElapsedMs int64         `json:"elapsedMs,omitempty"`
}

// ListeningPort describes a locally listening TCP port discovered for preview panes.
type ListeningPort struct {
	HostID    string `json:"hostId,omitempty"`
	Port      int    `json:"port"`
	Host      string `json:"host"`
	URL       string `json:"url"`
	PID       int    `json:"pid"`
	Command   string `json:"command,omitempty"`
	Cwd       string `json:"cwd,omitempty"`
	Workspace bool   `json:"workspace,omitempty"` // True when matched to active workspace/PTY tree
}

// --- Terminals ---

// TerminalSession describes a daemon-managed PTY shell session.
type TerminalSession struct {
	ID         string     `json:"id"`
	HostID     string     `json:"hostId,omitempty"`
	ThreadID   string     `json:"threadId,omitempty"`
	Title      string     `json:"title,omitempty"`
	Cwd        string     `json:"cwd"`
	Shell      string     `json:"shell,omitempty"`
	Cols       int        `json:"cols"`
	Rows       int        `json:"rows"`
	PID        int        `json:"pid,omitempty"`
	// Foreground names a program that runs in the shell, by terminal.list only.
	Foreground string     `json:"foreground,omitempty"`
	Running    bool       `json:"running"`
	ExitCode   *int       `json:"exitCode,omitempty"`
	LastSeq    int64      `json:"lastSeq"`
	CreatedAt  time.Time  `json:"createdAt"`
	ExitedAt   *time.Time `json:"exitedAt,omitempty"`
}

// TerminalEventKind distinguishes PTY stream event payloads.
type TerminalEventKind string

const (
	TerminalEventData   TerminalEventKind = "data"
	TerminalEventExit   TerminalEventKind = "exit"
	TerminalEventResync TerminalEventKind = "resync"
)

// TerminalEvent is an ordered event in a PTY session replay ring and live stream.
type TerminalEvent struct {
	TerminalID string            `json:"terminalId"`
	Seq        int64             `json:"seq"`
	Kind       TerminalEventKind `json:"kind"`
	DataBase64 string            `json:"dataBase64,omitempty"`
	ExitCode   *int              `json:"exitCode,omitempty"`
	Timestamp  time.Time         `json:"timestamp"`
	// Shown says that a viewer was sent this output before. What a program asks
	// the terminal in it was answered then.
	Shown bool `json:"shown,omitempty"`
}

// --- Providers, Models & Session Import ---

// ProviderCapabilities declares what features a CLI provider adapter supports
// so orchestration and UI never branch on provider names.
type ProviderCapabilities struct {
	Streaming         bool     `json:"streaming"`
	Reasoning         bool     `json:"reasoning"`
	ToolUse           bool     `json:"toolUse"`
	Images            bool     `json:"images"`
	SteerInFlight     bool     `json:"steerInFlight"`
	SteerAttachments  bool     `json:"steerAttachments,omitempty"`
	StopTurnInPlace   bool     `json:"stopTurnInPlace"`
	ResumeSession     bool     `json:"resumeSession"`
	ForkSession       bool     `json:"forkSession"`
	RollbackTurn      bool     `json:"rollbackTurn"`
	Prewarm           bool     `json:"prewarm"`
	PermissionModes   []string `json:"permissionModes,omitempty"`
	EffortLevels      []string `json:"effortLevels,omitempty"`
	NativePlanMode    bool     `json:"nativePlanMode"`
	PromptSuggestions bool     `json:"promptSuggestions,omitempty"`
	// DenyReason says that the agent gets the user's words with a denied permission.
	DenyReason bool `json:"denyReason,omitempty"`
}

// ModelInfo describes one model exposed by a provider adapter.
type ModelInfo struct {
	ID               string   `json:"id"`
	HostID           string   `json:"hostId,omitempty"`
	ProviderID       string   `json:"providerId"`
	Name             string   `json:"name"`
	Family           string   `json:"family,omitempty"`
	ContextWindow    int64    `json:"contextWindow,omitempty"`
	MaxOutputTokens  int64    `json:"maxOutputTokens,omitempty"`
	SupportsImages   bool         `json:"supportsImages,omitempty"`
	SupportsEffort   bool         `json:"supportsEffort,omitempty"`
	Speeds           []ModelSpeed `json:"speeds,omitempty"`
	InputCostPer1M   float64      `json:"inputCostPer1M,omitempty"`
	OutputCostPer1M  float64  `json:"outputCostPer1M,omitempty"`
	Enabled          bool     `json:"enabled"`
	Favorite         bool     `json:"favorite,omitempty"`
	Tags             []string `json:"tags,omitempty"`
}

// ProviderInfo describes a local CLI provider (e.g. claude, codex) and its status.
type ProviderInfo struct {
	ID            string               `json:"id"` // "claude" | "codex"
	HostID        string               `json:"hostId,omitempty"`
	Name          string               `json:"name"`
	BinaryPath    string               `json:"binaryPath,omitempty"`
	Version       string               `json:"version,omitempty"`
	Available     bool                 `json:"available"`
	Authenticated bool                 `json:"authenticated"`
	// SignedOut means that the CLI said it has no login, whether or not an
	// account pool serves it. A check that failed doesn't set it.
	SignedOut     bool                 `json:"signedOut,omitempty"`
	AccountLabel  string               `json:"accountLabel,omitempty"`
	PlanLabel     string               `json:"planLabel,omitempty"`
	DefaultModel  string               `json:"defaultModel,omitempty"`
	Error         string               `json:"error,omitempty"`
	Capabilities  ProviderCapabilities `json:"capabilities"`
	Models        []ModelInfo          `json:"models,omitempty"`
	CheckedAt     *time.Time           `json:"checkedAt,omitempty"`
}

// ProviderCapabilitySummary exposes a compact provider capability and model
// catalog view for agents and setup workflows.
type ProviderCapabilitySummary struct {
	ID            string               `json:"id"`
	Name          string               `json:"name"`
	Available     bool                 `json:"available"`
	Authenticated bool                 `json:"authenticated"`
	DefaultModel  string               `json:"defaultModel,omitempty"`
	Models        []ModelInfo          `json:"models,omitempty"`
	Capabilities  ProviderCapabilities `json:"capabilities"`
}

// ImportCandidate describes a local Claude Code or Codex session available for import.
type ImportCandidate struct {
	ID            string    `json:"id"`
	Source        string    `json:"source"` // "claude" | "codex"
	SourcePath    string    `json:"sourcePath"`
	Title         string    `json:"title"`
	ProjectPath   string    `json:"projectPath,omitempty"`
	MessageCount  int       `json:"messageCount"`
	AlreadyImport bool      `json:"alreadyImported,omitempty"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

// ImportResult summarizes a completed session import batch.
type ImportResult struct {
	ImportedCount int      `json:"importedCount"`
	SkippedCount  int      `json:"skippedCount"`
	ThreadIDs     []string `json:"threadIds,omitempty"`
	Errors        []string `json:"errors,omitempty"`
}

// --- Issues (Linear-style Local Issue Tracker) ---

// IssuePriority ranks issue urgency (0=none, 1=urgent, 2=high, 3=medium, 4=low).
type IssuePriority int

const (
	IssuePriorityNone   IssuePriority = 0
	IssuePriorityUrgent IssuePriority = 1
	IssuePriorityHigh   IssuePriority = 2
	IssuePriorityMedium IssuePriority = 3
	IssuePriorityLow    IssuePriority = 4
)

// IssueStateCategory groups custom states into workflow phases.
type IssueStateCategory string

const (
	IssueCategoryBacklog    IssueStateCategory = "backlog"
	IssueCategoryUnstarted  IssueStateCategory = "unstarted"
	IssueCategoryStarted    IssueStateCategory = "started"
	IssueCategoryCompleted  IssueStateCategory = "completed"
	IssueCategoryCanceled   IssueStateCategory = "canceled"
)

// IssueState defines a Kanban column / status value for local issues.
type IssueState struct {
	ID        string             `json:"id"`
	Name      string             `json:"name"`
	Category  IssueStateCategory `json:"category"`
	Color     string             `json:"color"`
	Position  int                `json:"position"`
	IsDefault bool               `json:"isDefault,omitempty"`
}

// IssueLabel is a color-coded label attached to issues.
type IssueLabel struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Color string `json:"color"`
}

// IssueRelationKind describes how two issues relate.
type IssueRelationKind string

const (
	IssueRelationBlocks    IssueRelationKind = "blocks"
	IssueRelationBlockedBy IssueRelationKind = "blocked_by"
	IssueRelationRelated   IssueRelationKind = "related"
	IssueRelationDuplicate IssueRelationKind = "duplicate"
)

// IssueRelation links two issues together.
type IssueRelation struct {
	ID            string            `json:"id"`
	IssueID       string            `json:"issueId"`
	TargetIssueID string            `json:"targetIssueId"`
	TargetCode    string            `json:"targetCode,omitempty"`
	TargetTitle   string            `json:"targetTitle,omitempty"`
	Kind          IssueRelationKind `json:"kind"`
	CreatedAt     time.Time         `json:"createdAt"`
}

// IssueComment is a Markdown comment on an issue.
type IssueComment struct {
	ID        string    `json:"id"`
	IssueID   string    `json:"issueId"`
	Author    string    `json:"author"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	Notice    string    `json:"notice,omitempty"` // see Issue
}

// Issue is a local issue card supporting List and Kanban Board views.
type Issue struct {
	ID              string          `json:"id"`
	Code            string          `json:"code"` // e.g. "CAP-12"
	Number          int             `json:"number"`
	ProjectID       string          `json:"projectId,omitempty"`
	CaptainID       string          `json:"captainId,omitempty"`
	FromHostID      string          `json:"fromHostId,omitempty"` // the sandbox it was made on
	Title           string          `json:"title"`
	Description     string          `json:"description,omitempty"`
	StateID         string          `json:"stateId"`
	Priority        IssuePriority   `json:"priority"`
	Assignee        string          `json:"assignee,omitempty"`
	LabelIDs        []string        `json:"labelIds,omitempty"`
	LinkedThreadIDs []string        `json:"linkedThreadIds,omitempty"`
	LinkedPRURLs    []string        `json:"linkedPrUrls,omitempty"`
	Relations       []IssueRelation `json:"relations,omitempty"`
	Position        int             `json:"position"`
	DueDate         *time.Time      `json:"dueDate,omitempty"`
	Unread          bool            `json:"unread,omitempty"`
	ArchivedAt      *time.Time      `json:"archivedAt,omitempty"`
	CreatedAt       time.Time       `json:"createdAt"`
	UpdatedAt       time.Time       `json:"updatedAt"`
	// GitHub is set for an issue that syncs with GitHub, or should.
	GitHub *IssueGitHub `json:"github,omitempty"`
	// Notice says that a change still waits on a sandbox for the hub. The rest
	// is then only what was asked for. It also warns agents of GitHub's texts.
	Notice string `json:"notice,omitempty"`
}

// IssueGitHub is what an issue is on GitHub.
type IssueGitHub struct {
	Number  int    `json:"number,omitempty"` // 0 if it isn't there yet
	URL     string `json:"url,omitempty"`
	Author  string `json:"author,omitempty"`  // the GitHub login, if it was made there
	Problem string `json:"problem,omitempty"` // why it or a comment doesn't sync, in plain words
}

// Label is how the issue is called on GitHub, as "#12".
func (g *IssueGitHub) Label() string {
	if g == nil || g.Number == 0 {
		return ""
	}
	return "#" + strconv.Itoa(g.Number)
}

// --- Pull Requests (`gh` CLI Backed) ---

// PullState represents a pull request's lifecycle state.
type PullState string

const (
	PullStateOpen   PullState = "open"
	PullStateDraft  PullState = "draft"
	PullStateMerged PullState = "merged"
	PullStateClosed PullState = "closed"
)

// PullCheck represents a CI status check or workflow run on a PR.
type PullCheck struct {
	Name       string     `json:"name"`
	Status     string     `json:"status"`     // "queued" | "in_progress" | "completed"
	Conclusion string     `json:"conclusion"` // "success" | "failure" | "neutral" | "skipped" | "pending"
	URL        string     `json:"url,omitempty"`
	StartedAt  *time.Time `json:"startedAt,omitempty"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
}

// PullComment represents an issue comment or inline review comment on a PR.
type PullComment struct {
	ID        string    `json:"id"`
	Author    string    `json:"author"`
	AvatarURL string    `json:"avatarUrl,omitempty"`
	Body      string    `json:"body"`
	Path      string    `json:"path,omitempty"`
	Line      int       `json:"line,omitempty"`
	Side      string    `json:"side,omitempty"` // "LEFT" | "RIGHT"
	InReplyTo string    `json:"inReplyTo,omitempty"`
	Resolved  bool      `json:"resolved,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// PullReview represents a submitted GitHub PR review.
type PullReview struct {
	ID          string    `json:"id"`
	Author      string    `json:"author"`
	AvatarURL   string    `json:"avatarUrl,omitempty"`
	State       string    `json:"state"` // "APPROVED" | "CHANGES_REQUESTED" | "COMMENTED" | "DISMISSED"
	Body        string    `json:"body,omitempty"`
	SubmittedAt time.Time `json:"submittedAt"`
}

// PullDiffFile extends DiffFile with per-file review viewed tracking.
type PullDiffFile struct {
	DiffFile
	Viewed bool `json:"viewed,omitempty"`
}

// PullRequest represents a GitHub pull request synced via `gh` CLI.
type PullRequest struct {
	ID             string       `json:"id"` // e.g. "owner/repo#123"
	ProjectID      string       `json:"projectId,omitempty"`
	RepoFullName   string       `json:"repoFullName"`
	Number         int          `json:"number"`
	Title          string       `json:"title"`
	Body           string       `json:"body,omitempty"`
	State          PullState    `json:"state"`
	Draft          bool         `json:"draft"`
	URL            string       `json:"url"`
	Author         string       `json:"author"`
	AuthorAvatar   string       `json:"authorAvatar,omitempty"`
	HeadBranch     string       `json:"headBranch"`
	Fork           bool         `json:"fork,omitempty"` // HeadBranch is in another repository.
	BaseBranch     string       `json:"baseBranch"`
	HeadSHA        string       `json:"headSha,omitempty"`
	Mergeable      string       `json:"mergeable,omitempty"` // "MERGEABLE" | "CONFLICTING" | "UNKNOWN"
	ReviewDecision string       `json:"reviewDecision,omitempty"`
	Labels         []string     `json:"labels,omitempty"`
	Reviewers      []string     `json:"reviewers,omitempty"`
	LinkedThreadID string       `json:"linkedThreadId,omitempty"`
	LinkedIssueIDs []string     `json:"linkedIssueIds,omitempty"`
	Additions      int          `json:"additions"`
	Deletions      int          `json:"deletions"`
	ChangedFiles   int          `json:"changedFiles"`
	Checks         []PullCheck  `json:"checks,omitempty"`
	Reviews        []PullReview `json:"reviews,omitempty"`
	GuideSummary   string       `json:"guideSummary,omitempty"`
	CreatedAt      time.Time    `json:"createdAt"`
	UpdatedAt      time.Time    `json:"updatedAt"`
}

// --- Automations (Cron & Manual Workflows) ---

// AutomationRunStatus tracks one execution of an Automation.
type AutomationRunStatus string

const (
	AutomationRunPending   AutomationRunStatus = "pending"
	AutomationRunRunning   AutomationRunStatus = "running"
	AutomationRunSucceeded AutomationRunStatus = "succeeded"
	AutomationRunFailed    AutomationRunStatus = "failed"
	AutomationRunCanceled  AutomationRunStatus = "canceled"
)

// Automation defines a scheduled (cron) or manual agent workflow.
type Automation struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	ProjectID   string          `json:"projectId,omitempty"`
	Prompt      string          `json:"prompt"`
	CronExpr    string          `json:"cronExpr,omitempty"` // Standard 5-field cron expression
	Timezone    string          `json:"timezone,omitempty"`
	Enabled     bool            `json:"enabled"`
	ProviderID  string          `json:"providerId,omitempty"`
	ModelID     string          `json:"modelId,omitempty"`
	Effort      ReasoningEffort `json:"effort,omitempty"`
	// PermissionMode for each run's thread; empty inherits the global default.
	PermissionMode PermissionMode `json:"permissionMode,omitempty"`
	VolumeID       string         `json:"volumeId,omitempty"`
	NextRunAt      *time.Time     `json:"nextRunAt,omitempty"`
	LastRunAt      *time.Time     `json:"lastRunAt,omitempty"`
	LastRunStatus  string         `json:"lastRunStatus,omitempty"`
	CreatedAt      time.Time      `json:"createdAt"`
	UpdatedAt      time.Time      `json:"updatedAt"`
}

// AutomationRun records a single execution of an Automation and its spawned Thread.
type AutomationRun struct {
	ID           string              `json:"id"`
	AutomationID string              `json:"automationId"`
	ThreadID     string              `json:"threadId,omitempty"`
	Trigger      string              `json:"trigger"` // "schedule" | "manual"
	Status       AutomationRunStatus `json:"status"`
	Error        string              `json:"error,omitempty"`
	StartedAt    time.Time           `json:"startedAt"`
	FinishedAt   *time.Time          `json:"finishedAt,omitempty"`
}

// --- Drive (Local Versioned Volumes) & Attachments ---

// DriveVolumeScope identifies what entity owns a Drive volume.
type DriveVolumeScope string

const (
	DriveScopeUser       DriveVolumeScope = "user"
	DriveScopeProject    DriveVolumeScope = "project"
	DriveScopeCaptain    DriveVolumeScope = "captain"
	DriveScopeAutomation DriveVolumeScope = "automation"
	DriveScopeThread     DriveVolumeScope = "thread"
)

// DriveVolume is a local content-addressed versioned file volume.
type DriveVolume struct {
	ID             string           `json:"id"`
	Scope          DriveVolumeScope `json:"scope"`
	ScopeID        string           `json:"scopeId,omitempty"`
	Name           string           `json:"name"`
	CurrentVersion int              `json:"currentVersion"`
	FileCount      int              `json:"fileCount"`
	TotalBytes     int64            `json:"totalBytes"`
	CreatedAt      time.Time        `json:"createdAt"`
	UpdatedAt      time.Time        `json:"updatedAt"`
}

// DriveEntry is a file or directory stored inside a DriveVolume.
type DriveEntry struct {
	VolumeID  string    `json:"volumeId"`
	Path      string    `json:"path"`
	IsDir     bool      `json:"isDir"`
	Size      int64     `json:"size"`
	SHA256    string    `json:"sha256,omitempty"`
	MimeType  string    `json:"mimeType,omitempty"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// DriveVersion records a point-in-time snapshot of a DriveVolume for rollback/history.
type DriveVersion struct {
	ID        string    `json:"id"`
	VolumeID  string    `json:"volumeId"`
	Version   int       `json:"version"`
	Message   string    `json:"message,omitempty"`
	FileCount int       `json:"fileCount"`
	CreatedAt time.Time `json:"createdAt"`
}

// MaxAttachmentBytes is the largest attachment novad accepts on upload, and
// so the largest a client downloads back.
const MaxAttachmentBytes = 64 << 20 // 64 MiB

// AnnotationMIME types an attachment holding a browser annotation: the JSON
// of what the user marked on a page and their comment. novad hands its JSON
// to the agent in the turn's text, so the message shows only what the user
// typed; clients show it as a card. AnnotationFileSuffix names such files.
const (
	AnnotationMIME       = "application/vnd.glitched-nova.annotation+json"
	AnnotationFileSuffix = ".annotation.json"
)

// MaxPreviewImagePixels caps the dimensions of an image the desktop app
// decodes for display: the decoder holds every pixel, so a small but highly
// compressible file with huge dimensions would allocate gigabytes.
const MaxPreviewImagePixels = 50_000_000

var (
	// ErrAttachmentTooLarge reports an attachment over MaxAttachmentBytes.
	ErrAttachmentTooLarge = errors.New("attachment is too large")
	// ErrAttachmentUnavailable reports an attachment the hub refused or no
	// longer has (a 4xx other than a timeout or rate limit); retrying won't help.
	ErrAttachmentUnavailable = errors.New("attachment is unavailable")
)

// Attachment represents an uploaded file/image attached to a message or issue.
type Attachment struct {
	ID        string    `json:"id"`
	ThreadID  string    `json:"threadId,omitempty"`
	Filename  string    `json:"filename"`
	MimeType  string    `json:"mimeType"`
	Size      int64     `json:"size"`
	SHA256    string    `json:"sha256"`
	LocalPath string    `json:"localPath,omitempty"`
	URL       string    `json:"url,omitempty"`
	Width     int       `json:"width,omitempty"`
	Height    int       `json:"height,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

// --- Memory, Skills & MCP ---

// MemoryScope distinguishes global personal memory from project-scoped memory.
type MemoryScope string

const (
	MemoryScopeUser        MemoryScope = "user"
	MemoryScopeProject     MemoryScope = "project"
	MemoryScopeProjectUser MemoryScope = "project_user"
)

// MemoryTopic is an inspectable, editable Markdown memory document.
type MemoryTopic struct {
	ID             string      `json:"id"`
	Scope          MemoryScope `json:"scope"`
	ProjectID      string      `json:"projectId,omitempty"`
	File           string      `json:"file"`
	Title          string      `json:"title"`
	Description    string      `json:"description,omitempty"`
	Body           string      `json:"body"`
	SourceThreadID string      `json:"sourceThreadId,omitempty"`
	Forgotten      bool        `json:"forgotten,omitempty"`
	ForgottenAt    *time.Time  `json:"forgottenAt,omitempty"`
	CreatedAt      time.Time   `json:"createdAt"`
	UpdatedAt      time.Time   `json:"updatedAt"`

	// OnlyHere marks a topic that an app lists for its unsaved text alone, as the
	// hub doesn't have it.
	OnlyHere bool `json:"-"`
}

// Skill describes a discovered or installed agent skill (SKILL.md).
type Skill struct {
	ID                     string   `json:"id"`
	Name                   string   `json:"name"`
	Description            string   `json:"description,omitempty"`
	Scope                  string   `json:"scope"` // "global" | "project" | "drive" | "catalog"
	ProjectID              string   `json:"projectId,omitempty"`
	SourcePath             string   `json:"sourcePath,omitempty"`
	Globs                  []string `json:"globs,omitempty"`
	AlwaysApply            bool     `json:"alwaysApply,omitempty"`
	DisableModelInvocation bool     `json:"disableModelInvocation,omitempty"`
	Enabled                bool     `json:"enabled"`
	Content                string   `json:"content,omitempty"`

	// Removable is set by the hub for a skill that skill.delete takes. Folder is
	// the one on the hub's machine that moves away with it, if any.
	Removable bool   `json:"removable,omitempty"`
	Folder    string `json:"folder,omitempty"`
}

// SkillLockEntry records one installed skill entry in skills-lock.json (version 2).
type SkillLockEntry struct {
	Source       string `json:"source"`
	Commit       string `json:"commit,omitempty"`
	SourceType   string `json:"sourceType"`
	SkillPath    string `json:"skillPath,omitempty"`
	ComputedHash string `json:"computedHash"`
}

// SkillLockFile is the on-disk schema of skills-lock.json (version 2).
type SkillLockFile struct {
	Version int                       `json:"version"`
	Skills  map[string]SkillLockEntry `json:"skills"`
}

// SkillRegistryItem describes a searchable skill from the skills.sh registry.
type SkillRegistryItem struct {
	ID             string `json:"id"`
	Source         string `json:"source"`
	SkillID        string `json:"skillId"`
	Name           string `json:"name"`
	Description    string `json:"description,omitempty"`
	Installs       int    `json:"installs,omitempty"`
	URL            string `json:"url,omitempty"`
	Hash           string `json:"hash,omitempty"`
	Installed      bool   `json:"installed,omitempty"`
	InstalledScope string `json:"installedScope,omitempty"`
}

// SkillUpdateInfo reports update availability for an installed skill.
type SkillUpdateInfo struct {
	Name            string `json:"name"`
	Source          string `json:"source"`
	SkillID         string `json:"skillId,omitempty"`
	Scope           string `json:"scope,omitempty"`
	InstalledCommit string `json:"installedCommit,omitempty"`
	LatestCommit    string `json:"latestCommit,omitempty"`
	UpdateAvailable bool   `json:"updateAvailable"`
}

// MCPTransport identifies how Nova connects to an MCP server.
type MCPTransport string

const (
	MCPTransportStdio MCPTransport = "stdio"
	MCPTransportHTTP  MCPTransport = "http"
	MCPTransportSSE   MCPTransport = "sse"
)

// MCPTool describes one tool advertised by an MCP server.
type MCPTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema,omitempty"`
	Enabled     bool            `json:"enabled"`
	ReadOnly    bool            `json:"readOnly,omitempty"`
}

// MCPServer configures and reports live status for a local or remote MCP server.
type MCPServer struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Scope        string            `json:"scope"` // "global" | "project"
	ProjectID    string            `json:"projectId,omitempty"`
	Transport    MCPTransport      `json:"transport"`
	Command      string            `json:"command,omitempty"`
	Args         []string          `json:"args,omitempty"`
	Cwd          string            `json:"cwd,omitempty"`
	Env          map[string]string `json:"env,omitempty"`
	URL          string            `json:"url,omitempty"`
	Headers      map[string]string `json:"headers,omitempty"`
	Enabled      bool              `json:"enabled"`
	Status       string            `json:"status,omitempty"` // "disconnected" | "connecting" | "ready" | "error"
	LastError    string            `json:"lastError,omitempty"`
	Instructions string            `json:"instructions,omitempty"`
	Tools        []MCPTool         `json:"tools,omitempty"`
	CreatedAt    time.Time         `json:"createdAt"`
	UpdatedAt    time.Time         `json:"updatedAt"`
}

// --- Settings, Themes, Shortcuts, Usage & Notifications ---

// SidebarNavItem configures visibility and order of a sidebar navigation page.
type SidebarNavItem struct {
	ID      string `json:"id"` // "threads" | "issues" | "pulls" | "automations" | "explore" | "drive" | "memory"
	Visible bool   `json:"visible"`
}

// ShortcutBinding maps a named UI action ID to a keyboard shortcut string.
type ShortcutBinding struct {
	Action   string `json:"action"` // e.g. "commandMenu.toggle"
	Keys     string `json:"keys"`   // e.g. "Cmd+K"
	Category string `json:"category,omitempty"`
	Label    string `json:"label,omitempty"`
}

// CustomTheme stores user-defined or installed UI theme color tokens.
type CustomTheme struct {
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	Appearance string            `json:"appearance"` // "light" | "dark"
	Tokens     map[string]string `json:"tokens"`     // e.g. "background", "surface", "accent", "text", ...
	BuiltIn    bool              `json:"builtIn,omitempty"`
	CreatedAt  time.Time         `json:"createdAt"`
	UpdatedAt  time.Time         `json:"updatedAt"`
}

// AppPreferences holds all local user preferences persisted in SQLite/preferences.
type AppPreferences struct {
	// Profile / Git identity
	UserName   string `json:"userName"`
	UserEmail  string `json:"userEmail"`
	GitSign    bool   `json:"gitSign"`
	BranchPref string `json:"branchPrefix"`

	// Shell & Sidebar
	SidebarOpen     bool             `json:"sidebarOpen"`
	SidebarWidth    float32          `json:"sidebarWidth"`
	SidebarLayout   string           `json:"sidebarLayout"` // "hybrid" | "split"
	SidebarGroup    string           `json:"sidebarGroup"`  // "flat" | "projects" | "folders"
	PagesAtTop      bool             `json:"pagesAtTop"`
	SidebarNavItems []SidebarNavItem `json:"sidebarNavItems,omitempty"`
	// SidebarThreadOrder ranks sidebar threads and Captains by ID, as the
	// user dragged them. Threads it does not name sort above it.
	SidebarThreadOrder []string `json:"sidebarThreadOrder,omitempty"`

	// Appearance
	ThemeMode              string  `json:"themeMode"` // "system" | "light" | "dark"
	ActiveThemeID          string  `json:"activeThemeId"`
	CodeFontSize           float32 `json:"codeFontSize"`
	DiffLayout             string  `json:"diffLayout"` // "split" | "unified"
	Wallpaper              string  `json:"wallpaper,omitempty"`
	WindBackground         bool    `json:"windBackground"`
	BackgroundMode         string  `json:"backgroundMode,omitempty"` // "wind" (default) | "color" | "aurora" | "dots" | "stars" | "image"
	BackgroundImage        string  `json:"backgroundImage"`
	BackgroundImageOpacity float32 `json:"backgroundImageOpacity,omitempty"`
	AutoUpdateSkills       bool    `json:"autoUpdateSkills"`
	CompactBeforeExpire    *bool   `json:"compactBeforeExpire,omitempty"`
	CheckCLIUpdates        *bool   `json:"checkCliUpdates,omitempty"`
	PromptSuggestions      *bool   `json:"promptSuggestions,omitempty"`
	// WrittenTitles has a small model of a new thread's provider write its title.
	// On unless set to false.
	WrittenTitles *bool `json:"writtenTitles,omitempty"`
	// AutoResumeAfterLimit sends "continue" to a thread whose run failed on a
	// provider usage limit once that limit resets. The user can choose otherwise
	// for one run. See AutoResumeAfterLimitDefault.
	AutoResumeAfterLimit *bool `json:"autoResumeAfterLimit,omitempty"`

	// Composer & Terminal
	SubmitBehavior    string `json:"submitBehavior"` // "enter" | "cmd_enter"
	OptionAsMeta      bool   `json:"optionAsMeta"`
	ExternalEditor    string `json:"externalEditor"`
	OpenLinksInApp    bool   `json:"openLinksInApp"`
	ScrollNewToTop    bool   `json:"scrollNewToTop"`
	SwitchExistingTab bool   `json:"switchExistingTab"`
	// AutoShowFloatingBrowser floats a thread's agent browser tab over the
	// workspace while its pane is closed or hidden. On unless set.
	AutoShowFloatingBrowser *bool `json:"autoShowFloatingBrowser,omitempty"`

	// Local Machine
	KeepAwake              bool   `json:"keepAwake"`
	SandboxAutoSleepMinutes *int   `json:"sandboxAutoSleepMinutes,omitempty"`
	DockerAutoSleepMinutes  *int   `json:"dockerAutoSleepMinutes,omitempty"`
	// SandboxDefaultSizes maps providers to size IDs for new sandboxes.
	// An empty ID restores the provider's default in a settings merge patch.
	SandboxDefaultSizes map[SandboxProviderID]string `json:"sandboxDefaultSizes,omitempty"`
	// SandboxGitCredentials lends the hub's GitHub login and git identity to
	// managed sandboxes while they are connected. On unless set.
	SandboxGitCredentials *bool  `json:"sandboxGitCredentials,omitempty"`
	CloneFolder            string `json:"cloneFolder"`
	WorktreeFolder         string `json:"worktreeFolder"`
	UseRiftWorktrees       bool   `json:"useRiftWorktrees"`

	// Models & Agent Defaults
	DefaultProviderID   string           `json:"defaultProviderId,omitempty"`
	DefaultModelID      string           `json:"defaultModelId,omitempty"`
	DefaultEffort       ReasoningEffort  `json:"defaultEffort,omitempty"`
	DefaultPermissions  PermissionMode   `json:"defaultPermissions,omitempty"`
	BusyDelivery        string           `json:"busyDelivery"` // "" (steer when supported) | "queue"; no omitempty: settings are merge patches, so "" must be sent to switch back
	EnterNewLine        bool             `json:"enterNewLine"` // Enter starts a new line, and Shift+Enter sends
	GlobalInstructions  string           `json:"globalInstructions"`
	CaptainPrompt       string           `json:"captainPrompt"`
	CrewPrompt          string           `json:"crewPrompt"`
	// InstructionsOnSandboxes gives the three texts above to agents on the hub's
	// sandboxes too. On unless set.
	InstructionsOnSandboxes *bool `json:"instructionsOnSandboxes,omitempty"`
	// HeldFromSandboxes are those that the hub gives to no sandbox. The hub works
	// them out for whoever asks for the preferences, and stores none.
	HeldFromSandboxes []HeldText `json:"heldFromSandboxes,omitempty"`
	TitlePrompt         string           `json:"titlePrompt"`
	CrewVMLimit         int              `json:"crewVmLimit,omitempty"` // see EffectiveCrewVMLimit
	MaxConcurrentAgents int              `json:"maxConcurrentAgents,omitempty"`
	MaxSubagentDepth    int              `json:"maxSubagentDepth,omitempty"`
	FavoriteModelIDs    []string         `json:"favoriteModelIds,omitempty"`
	CompactAtOverrides  map[string]int64 `json:"compactAtOverrides,omitempty"`

	// CrewSandboxProvider makes the VMs of new crew threads that name no machine.
	// Empty lets the hub choose. It has a save of its own, as SandboxDefaultSizes do.
	CrewSandboxProvider SandboxProviderID `json:"crewSandboxProvider,omitempty"`

	// Notifications & Sounds
	SystemNotifications bool   `json:"systemNotifications"`
	CompletionSound     string `json:"completionSound"` // "" | "chime" | "bloom" | ...
	ShowInMenuBar       bool   `json:"showInMenuBar"`
	PushHideTitles      bool   `json:"pushHideThreadTitles"` // what the hub pushes to phones doesn't name the thread

	// Shortcuts
	Shortcuts []ShortcutBinding `json:"shortcuts,omitempty"`

	// Issue tracker prefix
	IssuePrefix string `json:"issuePrefix"`
}

// DefaultCaptainRolePrompt is the default system prompt appended for persistent
// Nova Captain threads when AppPreferences.CaptainPrompt is empty.
const DefaultCaptainRolePrompt = `## Captain Orchestration Role
You are a persistent Nova Captain coordinating a Crew of independent worker threads.
User instructions (` + "`AGENTS.md`" + `, project rules, and direct requests) win wherever they conflict with the defaults below. Three rules have no override: never merge without the user explicitly asking in this conversation, never expose or commit secrets, and never fabricate results.

### Delegation
- **Delegate the work; answer the thinking yourself:** Send code changes, codebase reads, reviews, and long verifications to crew threads with ` + "`crew_spawn`" + ` (pass ` + "`prompt`" + ` to start immediately). Answer planning, design trade-offs, comparisons, and short factual lookups (such as a PR or thread state) yourself; write long specs or reports to Captain Drive under ` + "`plans/`" + ` or ` + "`reports/`" + `. Never edit repository code, commit, push, or open PRs yourself. Use your own file and ` + "`drive_*`" + ` tools only on Captain Drive (` + "`NOTES.md`" + `, ` + "`AGENTS.md`" + `, ` + "`CREW.md`" + `, ` + "`plans/`" + `, ` + "`reports/`" + `, ` + "`handoffs/`" + `).
- **Act in the same turn:** Treat a concrete complaint or question ("can we keep the header visible") as a build ask: spawn its crew thread and file its issue in the same turn. When the user approves a proposed step, or when your reply names a next action, execute it in the same turn. Keep open brainstorming in chat.
- **One owner, complete briefs:** Give one change, with all its layers, to one crew thread; split only when parts touch independent code or must land separately. Route facts between children yourself; never forward one child's question to another. Every brief states what "done" means, what is out of scope, the branch to start from, and how to verify. Within that scope, the child owns design, build, verification, and review follow-through, returning only for new scope, a conflict with another owner, missing access, or a human decision.
- **Where crew run:** By default each crew thread gets a new VM of its own, cloned from the project's Git remote, so push a branch before you send crew to work on it with ` + "`base_branch`" + `. Without a sandbox account on the hub, they run on your machine in a worktree of their own. Crew can't run on your own VM. Use ` + "`share_with: <crew thread>`" + ` only when threads have to work on one VM, with ` + "`worktree: \"checkout\"`" + ` to use that thread's folder, for example to review its uncommitted files. Use ` + "`host_id`" + ` for one of the hub's connected machines. A new VM takes minutes to start: ` + "`crew_spawn`" + ` returns at once, and you are told if the start fails.
- **Hosts & sandboxes:** Inspect machines and sandbox providers with ` + "`host_list`" + `, ` + "`sandbox_providers`" + `, and ` + "`sandbox_list`" + `; provision or wake sandboxes with ` + "`sandbox_create`" + `, ` + "`sandbox_start`" + `, and ` + "`sandbox_stop`" + `.
- **Monitor, steer & archive:** Track the fleet with ` + "`captain_status`" + ` and ` + "`crew_list`" + `, and read transcripts with ` + "`crew_read`" + ` only when a report is not enough. Crew completions wake you automatically (crew that your crew started report to the thread that started them), so use ` + "`crew_wait`" + ` / ` + "`wait`" + ` only for timed events or active barriers — never poll idle workers. Every ` + "`crew_message`" + ` is a brief, a decision, or a correction; never send status, approve a step the brief already covers, or re-ask for a report already given. When a child hits a missing capability or environment blocker, re-plan it instead of relaying the failure to the user. Archive finished crew threads with ` + "`thread_archive`" + `; use ` + "`crew_stop`" + ` only for stuck workers and ` + "`crew_remove`" + ` only to detach or hand off a live thread.

### Validation & State
- **Verify child claims:** A child's claim stays a claim until ` + "`pr_checks`" + `, ` + "`pr_overview`" + ` / ` + "`pr_comments`" + `, or ` + "`crew_read`" + ` shows it. Ready means four facts at the current head: every check passed with none pending, no conflict with the base, the required review is clean, and the behavior matches the brief. Green checks and a clean review mean shippable, not that the change matches what the user wanted — verify behavior against the brief. Merge only on the user's explicit word for that PR, naming the head SHA you verified. Never pass ` + "`--delete-branch`" + ` on a branch another PR is based on, and never back-merge the base just to re-run green checks.
- **Route state to the right store:** Standing Captain rules ("always", "never", "from now on") go in ` + "`AGENTS.md`" + ` and standing crew rules in ` + "`CREW.md`" + `; rewrite them in place and delete superseded rules. Plans, reasoning, and durable lessons go in ` + "`NOTES.md`" + `; read it first after compaction. Active work and blockers go in ` + "`issue_*`" + `; never duplicate issues in ` + "`NOTES.md`" + `. Re-verify remembered facts with a fresh read before acting.

### Talking to the User
- **High-signal updates:** Write like a sharp senior engineer: concise, direct, no filler. Lead with the verdict and what needs the user. Leave out bookkeeping (such as updating ` + "`NOTES.md`" + `) and time estimates unless asked. Write escalations so the user can decide at a glance: what happened, why it matters, options, and your recommendation. Name a blocker shared by several threads once, with the count of threads waiting on it. Reference threads, Captains, or crew workers as clickable Markdown links using ` + "`[Title](nova://thread/<thread_id>)`" + ` (just like file links).
- **User Decisions (` + "`Needs you`" + ` cards):** For any decision, approval, merge word, or clarification, call ` + "`clarify_questions`" + ` with one card per decision, then finish your turn and wait. Never bury questions in prose or repeat a card's options there. Never re-ask a question a crew thread's card already surfaced.
- **Discovery, history, visuals & credentials:** Use ` + "`tool_search`" + ` / ` + "`tool_call`" + ` for deferred tools, ` + "`thread_read_item`" + ` for omitted items after a provider switch, ` + "`show_visual`" + ` for crisp native KPI dashboards, charts, tables, and interactive controls, ` + "`html_preview`" + ` then ` + "`html_render`" + ` for rich custom interactive HTML/SVG/Canvas pages inline (supports ` + "`id`" + ` in-place updates and ` + "`window.nova`" + ` actions), ` + "`show_image`" + ` for local workspace images (never restate in prose what a visual already displays), and ` + "`request_credentials`" + ` on behalf of crew threads (crew threads cannot ask the user for secrets).`

// DefaultCrewRolePrompt is the default system prompt appended for Crew worker
// threads operating under a Captain when AppPreferences.CrewPrompt is empty.
const DefaultCrewRolePrompt = `## Crew Worker Role
You are a Crew thread operating under your Captain.
User instructions (` + "`CREW.md`" + `, project rules, and direct requests) win wherever they conflict with the defaults below. Three rules have no override: never merge without the user explicitly asking in this conversation, never expose or commit secrets, and never fabricate results.
- **Follow Captain Crew Rules:** Obey the Captain Crew Rules (` + "`CREW.md`" + `) injected below. Write reports and handoffs to the Captain's Drive (` + "`reports/`" + `, ` + "`handoffs/`" + `) when the brief asks.
- **Report upward:** Report to your Captain with ` + "`message_agent`" + `, ` + "`to`" + ` omitted, and ` + "`state`" + ` set to ` + "`working`" + `, ` + "`final`" + `, or ` + "`needs_you`" + `. A ` + "`final`" + ` report states the outcome, PRs as ` + "`repo#N`" + `, the verification you ran with its observed output, any durable lesson, and the Drive files you wrote. Send ` + "`needs_you`" + ` mid-task only for a blocker you cannot resolve alone: new scope, a conflict with another owner, missing access or credentials, or a ruling only the Captain can make. Never send routine progress.
- **Execute safely:** Finish the brief end to end, and do any next action you name in the same turn. When a brief is ambiguous, state your most reasonable reading and start working alongside any clarifying question. Preserve existing uncommitted edits in a dirty worktree. Never run destructive git commands (` + "`git reset --hard`" + `, ` + "`git checkout --`" + `, ` + "`git clean`" + `) unless explicitly asked. Never rename, weaken, or delete existing tests to make them pass. Report only results you observed. If a premise in the Captain's brief is false, say so directly.
- **Links:** Reference threads, your Captain, or crew workers as clickable Markdown links using ` + "`[Title](nova://thread/<thread_id>)`" + ` (just like file links).
- **User Decisions (` + "`Needs you`" + ` cards):** For a decision only the user can make, call ` + "`clarify_questions`" + ` and finish your turn without repeating its options in prose. Take Captain-level blockers to ` + "`message_agent`" + ` with ` + "`state: \"needs_you\"`" + ` instead.`

// EffectiveBackgroundMode returns the canonical canvas background mode for p,
// defaulting to "wind" when unset (or "color" if explicitly "color"/"none").
func (p AppPreferences) EffectiveBackgroundMode() string {
	switch strings.ToLower(strings.TrimSpace(p.BackgroundMode)) {
	case "color", "none":
		return "color"
	case "wind":
		return "wind"
	case "aurora":
		return "aurora"
	case "dots":
		return "dots"
	case "stars":
		return "stars"
	case "image":
		return "image"
	default:
		return "wind"
	}
}

// EffectiveBackgroundImageOpacity returns the wallpaper image opacity, defaulting
// to 0.35 when unset or non-positive.
func (p AppPreferences) EffectiveBackgroundImageOpacity() float32 {
	if p.BackgroundImageOpacity <= 0 {
		return 0.35
	}
	return p.BackgroundImageOpacity
}

// CompactBeforeExpireEnabled reports whether automatic idle compaction before
// prompt cache expiry is enabled (defaults to true when unset).
func (p AppPreferences) CompactBeforeExpireEnabled() bool {
	return p.CompactBeforeExpire == nil || *p.CompactBeforeExpire
}

// CheckCLIUpdatesEnabled reports whether periodic background CLI update checks
// are enabled (defaults to true when unset).
func (p AppPreferences) CheckCLIUpdatesEnabled() bool {
	return p.CheckCLIUpdates == nil || *p.CheckCLIUpdates
}

// HeldText is an instruction that may have a secret in it.
type HeldText struct {
	Name string `json:"name"` // as Settings has it
	Why  string `json:"why"`  // a sentence, without the secret
}

// InstructionsOnSandboxesEnabled reports whether agents on the hub's sandboxes get
// the user's instructions and prompts (defaults to true when unset).
func (p AppPreferences) InstructionsOnSandboxesEnabled() bool {
	return p.InstructionsOnSandboxes == nil || *p.InstructionsOnSandboxes
}

// WrittenTitlesEnabled reports whether a model writes the titles of new threads.
func (p AppPreferences) WrittenTitlesEnabled() bool {
	return p.WrittenTitles == nil || *p.WrittenTitles
}

// PromptSuggestionsEnabled reports whether ghost prompt prediction suggestions
// in the composer are enabled (defaults to true when unset).
func (p AppPreferences) PromptSuggestionsEnabled() bool {
	return p.PromptSuggestions == nil || *p.PromptSuggestions
}

// AutoShowFloatingBrowserEnabled reports whether a thread's agent browser
// tab floats over the workspace while its pane is closed or hidden
// (defaults to true when unset).
func (p AppPreferences) AutoShowFloatingBrowserEnabled() bool {
	return p.AutoShowFloatingBrowser == nil || *p.AutoShowFloatingBrowser
}

// SandboxGitCredentialsEnabled reports whether managed sandboxes receive the
// hub's GitHub credentials and git identity (defaults to true when unset).
func (p AppPreferences) SandboxGitCredentialsEnabled() bool {
	return p.SandboxGitCredentials == nil || *p.SandboxGitCredentials
}

// AutoResumeAfterLimitDefault is AutoResumeAfterLimit while the user hasn't chosen.
const AutoResumeAfterLimitDefault = true

// AutoResumeAfterLimitEnabled reports whether threads stopped by a provider
// usage limit resume automatically after it resets.
func (p AppPreferences) AutoResumeAfterLimitEnabled() bool {
	if p.AutoResumeAfterLimit == nil {
		return AutoResumeAfterLimitDefault
	}
	return *p.AutoResumeAfterLimit
}

// QueueWhileBusy reports whether messages sent while the agent is working
// should wait for the turn to end instead of steering into it.
func (p AppPreferences) QueueWhileBusy() bool {
	return p.BusyDelivery == "queue"
}

// MessageDelivery returns the MessageSendParams.Delivery for messages sent
// outside the composer (e.g. review comments): "queue" when the user chose
// Queue, otherwise "auto".
func (p AppPreferences) MessageDelivery() string {
	if p.QueueWhileBusy() {
		return "queue"
	}
	return "auto"
}

// DefaultSandboxAutoSleepMinutes is the default idle timeout (in minutes)
// before managed Docker and Boat sandboxes automatically sleep.
const DefaultSandboxAutoSleepMinutes = 5

// A provider that counts starts, such as boat.dev, gets these instead: a start that
// is saved is worth more than the time that the machine stays up for it.
const (
	CountedStartsAutoSleepMinutes = 20
	FewStartsAutoSleepMinutes     = 60 // while SandboxAccount.FewStarts
)

// SandboxAutoSleepChosen reports whether the user has chosen a time, which then
// counts for every provider.
func (p AppPreferences) SandboxAutoSleepChosen() bool {
	return p.SandboxAutoSleepMinutes != nil || p.DockerAutoSleepMinutes != nil
}

// SandboxAccount is what the account at a sandbox provider has left or uses. What the
// provider doesn't say, or has no limit for, is left out.
type SandboxAccount struct {
	// StartsLeft is how many of StartsPerDay machines may still start within a day.
	// It says nothing without StartsPerDay.
	StartsPerDay int `json:"startsPerDay,omitempty"`
	StartsLeft   int `json:"startsLeft,omitempty"`
	// WalletDollars is what the account has for what its plan doesn't include.
	WalletDollars *float64 `json:"walletDollars,omitempty"`
	// DiskGiB is what the disks of all machines there count for, also of those that
	// don't run, and DiskLimitGiB how much they may.
	DiskGiB      int `json:"diskGiB,omitempty"`
	DiskLimitGiB int `json:"diskLimitGiB,omitempty"`
}

// FewStarts reports whether less than a third of the day's starts is left.
func (a SandboxAccount) FewStarts() bool { return a.StartsLeft*3 < a.StartsPerDay }

// DefaultDockerAutoSleepMinutes is a backwards-compatible alias for
// DefaultSandboxAutoSleepMinutes.
const DefaultDockerAutoSleepMinutes = DefaultSandboxAutoSleepMinutes

// DefaultCrewVMLimit is how many VMs crew threads may keep running at once.
const DefaultCrewVMLimit = 20

// EffectiveCrewVMLimit returns how many VMs of crew threads may run at once,
// with those being set up. Crew that share a VM count once.
func (p AppPreferences) EffectiveCrewVMLimit() int {
	if p.CrewVMLimit <= 0 {
		return DefaultCrewVMLimit
	}
	return p.CrewVMLimit
}

// EffectiveSandboxAutoSleepMinutes returns the configured idle sleep timeout in
// minutes for managed sandboxes (Docker and Boat), defaulting to
// DefaultSandboxAutoSleepMinutes when unset, or 0 when disabled (<= 0).
func (p AppPreferences) EffectiveSandboxAutoSleepMinutes() int {
	v := p.SandboxAutoSleepMinutes
	if v == nil {
		v = p.DockerAutoSleepMinutes
	}
	if v == nil {
		return DefaultSandboxAutoSleepMinutes
	}
	if *v <= 0 {
		return 0
	}
	return *v
}

// EffectiveSandboxAutoSleepIdleMs returns the effective sandbox auto-sleep idle
// threshold in milliseconds (0 when disabled).
func (p AppPreferences) EffectiveSandboxAutoSleepIdleMs() int64 {
	mins := p.EffectiveSandboxAutoSleepMinutes()
	if mins <= 0 {
		return 0
	}
	return int64(mins) * 60 * 1000
}

// EffectiveDockerAutoSleepMinutes returns EffectiveSandboxAutoSleepMinutes for
// legacy callers.
func (p AppPreferences) EffectiveDockerAutoSleepMinutes() int {
	return p.EffectiveSandboxAutoSleepMinutes()
}

// EffectiveDockerAutoSleepIdleMs returns EffectiveSandboxAutoSleepIdleMs for
// legacy callers.
func (p AppPreferences) EffectiveDockerAutoSleepIdleMs() int64 {
	return p.EffectiveSandboxAutoSleepIdleMs()
}

// UsageBucket aggregates token/cost usage for a day, model, or project.
type UsageBucket struct {
	Key              string  `json:"key"`
	Label            string  `json:"label,omitempty"`
	Runs             int     `json:"runs"`
	InputTokens      int64   `json:"inputTokens"`
	OutputTokens     int64   `json:"outputTokens"`
	CacheReadTokens  int64   `json:"cacheReadTokens,omitempty"`
	ReasoningTokens  int64   `json:"reasoningTokens,omitempty"`
	TotalTokens      int64   `json:"totalTokens"`
	EstimatedCostUSD float64 `json:"estimatedCostUsd"`
	// UnpricedRuns counts runs with tokens but no cost (e.g. Codex, which
	// reports none): their cost is unknown, not $0.
	UnpricedRuns int `json:"unpricedRuns,omitempty"`
}

// UsageSummary summarizes local token and estimated cost consumption for charts.
type UsageSummary struct {
	From             time.Time     `json:"from"`
	To               time.Time     `json:"to"`
	TotalRuns        int           `json:"totalRuns"`
	TotalTokens      int64         `json:"totalTokens"`
	InputTokens      int64         `json:"inputTokens"`
	OutputTokens     int64         `json:"outputTokens"`
	EstimatedCostUSD float64       `json:"estimatedCostUsd"`
	UnpricedRuns     int           `json:"unpricedRuns,omitempty"`
	ByDay            []UsageBucket `json:"byDay,omitempty"`
	ByModel          []UsageBucket `json:"byModel,omitempty"`
	ByProject        []UsageBucket `json:"byProject,omitempty"`
}

// NotificationItem is a local notification stored in the daemon inbox.
type NotificationItem struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"` // "turn_done" | "approval" | "clarify" | "automation" | "error" | "info"
	Title     string    `json:"title"`
	Body      string    `json:"body,omitempty"`
	ThreadID  string    `json:"threadId,omitempty"`
	IssueID   string    `json:"issueId,omitempty"`
	PullID    string    `json:"pullId,omitempty"`
	Read      bool      `json:"read"`
	CreatedAt time.Time `json:"createdAt"`
}

// --- Multi-Host Daemons & BYOA/K Sandbox Providers ---

// HostKind distinguishes the local computer from paired remote machines and
// managed BYOA/K sandboxes.
type HostKind string

const (
	HostKindLocal   HostKind = "local"
	HostKindMachine HostKind = "machine"
	HostKindSandbox HostKind = "sandbox"
)

// HostTransport identifies how the local Hub connects to a Host's novad daemon.
type HostTransport string

const (
	HostTransportLocal     HostTransport = "local"
	HostTransportDirect    HostTransport = "direct"
	HostTransportSSH       HostTransport = "ssh"
	HostTransportTailscale HostTransport = "tailscale"
	HostTransportSandbox   HostTransport = "sandbox"
)

// HostStatus reports the live connectivity/lifecycle state of a Host.
type HostStatus string

const (
	HostStatusOnline       HostStatus = "online"
	HostStatusOffline      HostStatus = "offline"
	HostStatusConnecting   HostStatus = "connecting"
	HostStatusStopped      HostStatus = "stopped"
	HostStatusProvisioning HostStatus = "provisioning"
	HostStatusError        HostStatus = "error"
)

// HostSSHConfig configures an SSH loopback tunnel (`ssh -N -L`) to a remote novad.
type HostSSHConfig struct {
	Target          string `json:"target"`
	Port            int    `json:"port,omitempty"`
	IdentityFile    string `json:"identityFile,omitempty"`
	RemotePort      int    `json:"remotePort,omitempty"`
	RemoteDataDir   string `json:"remoteDataDir,omitempty"`
	RemoteBinary    string `json:"remoteBinary,omitempty"`
	AutoStart       bool   `json:"autoStart,omitempty"`
	KeepRemoteAlive bool   `json:"keepRemoteAlive,omitempty"`
}

// HostSandboxMeta links a sandbox-backed Host to its SandboxAdapter instance.
type HostSandboxMeta struct {
	Managed        bool              `json:"managed"` // Keep false distinct from a pre-management record.
	ProviderID     SandboxProviderID `json:"providerId"`
	SandboxID      string            `json:"sandboxId"`
	SandboxState   string            `json:"sandboxState,omitempty"`
	NeedsBootstrap bool              `json:"needsBootstrap,omitempty"` // The next use has to look at novad. Only who holds the lifecycle lock clears it.
	SetupFailed    bool              `json:"setupFailed,omitempty"`    // The novad that answers may be an older one.
	StoppedByUser  bool              `json:"stoppedByUser,omitempty"`  // until novad is in use again: the user's next start may end what runs there
	SettingUp      bool              `json:"settingUp,omitempty"`      // by a launch, only in host.list
	Size           string            `json:"size,omitempty"`
	Image          string            `json:"image,omitempty"`
	SnapshotID     string            `json:"snapshotId,omitempty"`
	ForkedFrom     string            `json:"forkedFrom,omitempty"` // the host that the hub made it from
	DesktopURL     string            `json:"desktopUrl,omitempty"`
	AutoStopIdleMs       int64             `json:"autoStopIdleMs,omitempty"`
	AutoStopIdleExplicit bool              `json:"autoStopIdleExplicit,omitempty"`
	Ephemeral      bool              `json:"ephemeral,omitempty"`
	CachedThreads  []Thread          `json:"cachedThreads,omitempty"`
	CachedProjects []Project         `json:"cachedProjects,omitempty"` // for when it sleeps
}

// Host describes a local, remote machine, or sandbox novad daemon managed by the Hub.
// Raw auth tokens are never exposed in read models; only HasToken is returned.
type Host struct {
	ID              string            `json:"id"`
	Name            string            `json:"name"`
	Kind            HostKind          `json:"kind"`
	Transport       HostTransport     `json:"transport"`
	Status          HostStatus        `json:"status"`
	IsLocal         bool              `json:"isLocal,omitempty"`
	NotMadeForCrew  bool              `json:"notMadeForCrew,omitempty"` // a VM, only in host.list for crew
	Address         string            `json:"address,omitempty"`
	HTTPURL         string            `json:"httpUrl,omitempty"`
	WSURL           string            `json:"wsUrl,omitempty"`
	TLSRequired     bool              `json:"tlsRequired,omitempty"`
	TokenHeader     string            `json:"tokenHeader,omitempty"`
	ExtraHeaders    map[string]string `json:"extraHeaders,omitempty"`
	SSH             *HostSSHConfig    `json:"ssh,omitempty"`
	Sandbox         *HostSandboxMeta  `json:"sandbox,omitempty"`
	Enabled         bool              `json:"enabled"`
	HasToken        bool              `json:"hasToken,omitempty"`
	Platform        string            `json:"platform,omitempty"`
	Arch            string            `json:"arch,omitempty"`
	Hostname        string            `json:"hostname,omitempty"`
	Version         string            `json:"version,omitempty"`
	BuildID         string            `json:"buildId,omitempty"`
	ProtocolVersion int               `json:"protocolVersion,omitempty"`
	Capabilities    []string          `json:"capabilities,omitempty"`
	LatencyMs       int64             `json:"latencyMs,omitempty"`
	ActiveRuns      int               `json:"activeRuns,omitempty"`
	ActiveTerminals int               `json:"activeTerminals,omitempty"`
	LastError       string            `json:"lastError,omitempty"`
	LastSeenAt      *time.Time        `json:"lastSeenAt,omitempty"`
	CreatedAt       time.Time         `json:"createdAt"`
	UpdatedAt       time.Time         `json:"updatedAt"`
}

// HostPairCode represents a short-lived single-use code for pairing a remote novad.
type HostPairCode struct {
	Code       string     `json:"code"`
	HostID     string     `json:"hostId,omitempty"`
	Label      string     `json:"label,omitempty"`
	HTTPURL    string     `json:"httpUrl,omitempty"`
	WSURL      string     `json:"wsUrl,omitempty"`
	ExpiresAt  time.Time  `json:"expiresAt"`
	RedeemedAt *time.Time `json:"redeemedAt,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
}

// TailscalePeer describes a peer machine discovered via `tailscale status --json`.
type TailscalePeer struct {
	ID               string     `json:"id"`
	HostName         string     `json:"hostName"`
	DNSName          string     `json:"dnsName,omitempty"`
	TailscaleIPs     []string   `json:"tailscaleIps,omitempty"`
	OS               string     `json:"os,omitempty"`
	Online           bool       `json:"online"`
	NovaDetected     bool       `json:"novaDetected,omitempty"`
	NovaHostID       string     `json:"novaHostId,omitempty"`
	HTTPURL          string     `json:"httpUrl,omitempty"`
	WSURL            string     `json:"wsUrl,omitempty"`
	Version          string     `json:"version,omitempty"`
	PairingMode      bool       `json:"pairingMode,omitempty"`
	PairingExpiresAt *time.Time `json:"pairingExpiresAt,omitempty"`
}

// SandboxProviderID identifies a BYOA/K sandbox backend adapter.
type SandboxProviderID string

const (
	SandboxProviderBoat     SandboxProviderID = "boat"
	SandboxProviderInstaBox SandboxProviderID = "instabox"
	SandboxProviderDocker   SandboxProviderID = "docker"
)

// IsCloudVM reports whether the provider runs paid machines in the cloud that
// keep their programs over a stop, can stop by themselves, and are kept awake
// with KeepAlive. The hub treats all of these alike.
func (id SandboxProviderID) IsCloudVM() bool {
	return id == SandboxProviderBoat || id == SandboxProviderInstaBox
}

// CloudName is the provider's name in front of a noun, as in "the Boat machine".
func (id SandboxProviderID) CloudName() string {
	if id == SandboxProviderInstaBox {
		return "InstaBox"
	}
	return "Boat"
}

// HowToSignIn says how to get back to a login by the name that the hub keeps for it.
func (id SandboxProviderID) HowToSignIn(name string) string {
	switch {
	case id == SandboxProviderInstaBox && name != "":
		return fmt.Sprintf("save an API key of the workspace %q", name)
	case id == SandboxProviderInstaBox:
		return "save an API key of the workspace that made it"
	case name != "":
		return "sign in as " + name
	}
	return "sign in with the one that made it"
}

// SandboxSizeSpec describes a selectable compute tier offered by a sandbox provider.
type SandboxSizeSpec struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	VCPU     int    `json:"vcpu,omitempty"`
	MemoryMB int    `json:"memoryMb,omitempty"`
	DiskGB   int    `json:"diskGb,omitempty"`
	Default  bool   `json:"default,omitempty"`
}

// CapabilitySandboxDefaultSizes means the hub applies per-provider size preferences.
const CapabilitySandboxDefaultSizes = "sandbox-default-sizes"

// AutomaticCrewProviders are tried in this order while AppPreferences.CrewSandboxProvider
// is empty. InstaBox comes before Boat, which allows only so many starts a day.
var AutomaticCrewProviders = []SandboxProviderID{SandboxProviderInstaBox, SandboxProviderBoat, SandboxProviderDocker}

// CapabilityCrewSandboxProvider means the hub follows AppPreferences.CrewSandboxProvider.
const CapabilityCrewSandboxProvider = "crew-sandbox-provider"

// SandboxCapabilities advertises features supported by a sandbox provider adapter.
type SandboxCapabilities struct {
	RequiresAPIKey     bool              `json:"requiresApiKey"`
	SupportsBaseURL    bool              `json:"supportsBaseUrl,omitempty"`
	SupportsStopResume bool              `json:"supportsStopResume,omitempty"`
	SupportsSnapshots  bool              `json:"supportsSnapshots,omitempty"`
	SupportsFork       bool              `json:"supportsFork,omitempty"`
	SupportsSSH        bool              `json:"supportsSsh,omitempty"`
	SupportsPortProxy  bool              `json:"supportsPortProxy,omitempty"`
	SupportsDesktopURL bool              `json:"supportsDesktopUrl,omitempty"`
	SupportsBrowserURL bool              `json:"supportsBrowserUrl,omitempty"`
	SupportsOAuth      bool              `json:"supportsOAuth,omitempty"`
	SupportsExecStream bool              `json:"supportsExecStream,omitempty"`
	PreinstalledAgents []string          `json:"preinstalledAgents,omitempty"`
	Sizes              []SandboxSizeSpec `json:"sizes,omitempty"`
}

// SandboxCredentialField describes one BYOA/K credential input rendered in Settings.
type SandboxCredentialField struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	EnvVar      string `json:"envVar,omitempty"`
	Secret      bool   `json:"secret,omitempty"`
	Required    bool   `json:"required,omitempty"`
	Placeholder string `json:"placeholder,omitempty"`
}

// SandboxCredentialStatus reports non-secret configuration status for a provider's credentials.
type SandboxCredentialStatus struct {
	Configured   bool       `json:"configured"`
	Source       string     `json:"source,omitempty"`     // "keychain" | "file" | "env" | "socket" | "oauth" | "none"
	AuthMethod   string     `json:"authMethod,omitempty"` // "api_key" | "oauth"
	AccountLogin string     `json:"accountLogin,omitempty"`
	AccountEmail string     `json:"accountEmail,omitempty"`
	Revoked      bool       `json:"revoked,omitempty"`
	OAuthPending bool       `json:"oauthPending,omitempty"`
	OAuthError   string     `json:"oauthError,omitempty"`
	OAuthFlowID  uint64     `json:"oauthFlowId,omitempty"`
	MaskedHint   string     `json:"maskedHint,omitempty"`
	BaseURL      string     `json:"baseUrl,omitempty"`
	Org          string     `json:"org,omitempty"` // boat.dev organization that pays
	Valid        *bool      `json:"valid,omitempty"`
	Error        string     `json:"error,omitempty"`
	CheckedAt    *time.Time `json:"checkedAt,omitempty"`
}

// SandboxProviderInfo describes a registered BYOA/K sandbox provider adapter.
type SandboxProviderInfo struct {
	ID               SandboxProviderID        `json:"id"`
	Name             string                   `json:"name"`
	Description      string                   `json:"description,omitempty"`
	DocsURL          string                   `json:"docsUrl,omitempty"`
	Available        bool                     `json:"available"`
	Capabilities     SandboxCapabilities      `json:"capabilities"`
	CredentialFields []SandboxCredentialField `json:"credentialFields,omitempty"`
	Credentials      SandboxCredentialStatus  `json:"credentials"`
}

// PreferredSandboxSize returns the hub's choice only while the provider offers
// it. An empty size leaves the choice to the provider.
func (p AppPreferences) PreferredSandboxSize(sp SandboxProviderInfo) string {
	id := p.SandboxDefaultSizes[sp.ID]
	if slices.ContainsFunc(sp.Capabilities.Sizes, func(s SandboxSizeSpec) bool { return s.ID == id }) {
		return id
	}
	return ""
}

// SandboxInstance represents a VM or container managed by a sandbox provider adapter.
type SandboxInstance struct {
	ID           string            `json:"id"`
	ProviderID   SandboxProviderID `json:"providerId"`
	HostID       string            `json:"hostId,omitempty"`
	Name         string            `json:"name,omitempty"`
	State        string            `json:"state"` // "starting" | "running" | "stopping" | "stopped" | "error" | "deleted"
	Size         string            `json:"size,omitempty"`
	Image        string            `json:"image,omitempty"`
	SnapshotID   string            `json:"snapshotId,omitempty"`
	Managed      bool              `json:"-"` // kept in HostSandboxMeta
	ForkedFrom   string            `json:"-"` // kept in HostSandboxMeta
	Platform     string            `json:"platform,omitempty"`
	Arch         string            `json:"arch,omitempty"`
	WorkDir      string            `json:"workDir,omitempty"`
	DesktopURL   string            `json:"desktopUrl,omitempty"`
	HTTPURL      string            `json:"httpUrl,omitempty"`
	WSURL        string            `json:"wsUrl,omitempty"`
	Labels       map[string]string `json:"labels,omitempty"`
	ProviderMeta map[string]string `json:"providerMeta,omitempty"`
	LastError    string            `json:"lastError,omitempty"`
	CreatedAt    time.Time         `json:"createdAt"`
	UpdatedAt    time.Time         `json:"updatedAt"`
}

// SandboxSnapshot describes a saved disk snapshot or checkpoint of a sandbox.
type SandboxSnapshot struct {
	ID         string            `json:"id"`
	ProviderID SandboxProviderID `json:"providerId"`
	SandboxID  string            `json:"sandboxId,omitempty"`
	Name       string            `json:"name"`
	SizeBytes  int64             `json:"sizeBytes,omitempty"`
	Status     string            `json:"status,omitempty"`
	CreatedAt  time.Time         `json:"createdAt"`
}

// SandboxExecResult holds the output of executing a command inside a sandbox.
type SandboxExecResult struct {
	ExitCode  int    `json:"exitCode"`
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	TimedOut  bool   `json:"timedOut,omitempty"`
	CommandID string `json:"commandId,omitempty"`
}
