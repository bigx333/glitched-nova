package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"glitched-nova/internal/daemon/toolinput"
	"glitched-nova/internal/protocol"

	"github.com/google/uuid"
)

const (
	// DefaultKillGrace is the SIGTERM-to-SIGKILL grace window when terminating
	// a provider subprocess group.
	DefaultKillGrace = 5 * time.Second

	// DefaultHeartbeatInterval is the periodic liveness heartbeat cadence while
	// a provider subprocess is alive. Providers never use silence-based stall
	// timeouts.
	DefaultHeartbeatInterval = 15 * time.Second

	// DefaultProbeTimeout bounds passive CLI version/auth probes.
	DefaultProbeTimeout = 5 * time.Second

	// DefaultModelDiscoveryTimeout bounds short-lived CLI initialize / model/list
	// discovery probes.
	DefaultModelDiscoveryTimeout = 15 * time.Second
)

var (
	ErrNotAvailable     = errors.New("provider binary not available")
	ErrNotAuthenticated = errors.New("provider not authenticated")
	ErrUnsupported      = errors.New("provider capability unsupported")
	ErrSessionClosed    = errors.New("provider session closed")
	ErrTurnInProgress   = errors.New("provider turn already in progress")
	ErrNoActiveTurn     = errors.New("no active turn")
	ErrTurnStopped      = errors.New("the turn was stopped")
	ErrUnknownProvider  = errors.New("unknown provider")
	ErrRequestNotFound  = errors.New("runtime request not found")
	ErrCompactDeclined  = errors.New("provider: agent declines idle compaction")
)

// ProviderAdapter defines the capability-driven interface implemented by each
// CLI provider driver (Claude Code, Codex, and test mocks).
type ProviderAdapter interface {
	DriverID() string
	Capabilities() protocol.ProviderCapabilities
	Probe(ctx context.Context) (protocol.ProviderInfo, error)
	Models(ctx context.Context) ([]protocol.ModelInfo, error)
	StartSession(ctx context.Context, req SessionRequest, ctrl *TurnControl) (Session, error)
}

// Session represents a live provider subprocess session.
type Session interface {
	Events() <-chan AgentEvent
	SendTurn(ctx context.Context, input TurnInput) error
	// Steer injects a user message into the running turn. Adapters whose
	// capabilities lack SteerAttachments may ignore attachments; the
	// orchestrator queues such messages instead of steering them. The
	// provider gets text; a steer ledger entry already recorded for steerID
	// keeps its own text for redelivery.
	Steer(ctx context.Context, steerID, text string, attachments []TurnAttachment) error
	StopTurn(ctx context.Context) error
	RespondRequest(ctx context.Context, reqID string, resolution map[string]any) error
	Close() error
	ProviderSessionID() string
}

// Copier is a session that may go on in a copy of its conversation, which has all that
// was said but an ID of its own.
type Copier interface {
	// CopiedFrom is the conversation that it has copied, or "".
	CopiedFrom() string
}

// PermissionLowerer is a session that can restrict the running turn. A nil
// error means it recorded the confirmed mode in SessionRequest.Access.
// Codex turn/settings/update can only change the reviewer.
type PermissionLowerer interface {
	LowerPermission(context.Context, protocol.PermissionMode) error
}

// permissionCards orders answers and reductions on the wire. A card can
// grant session rights only under the access it was opened with. The
// session state lock protects revision, including agent-initiated changes.
type permissionCards struct {
	wire     sync.Mutex
	revision uint64
}

func (c *permissionCards) canGrant(access *SessionAccess, opened uint64, req protocol.RuntimeRequest) bool {
	return opened == c.revision && !req.OnceOnly && !access.State().Stopping
}

// ErrPlanAccess is the answer of RespondRequest if the agent didn't confirm the
// access that the user picked for its plan. What the process has now isn't known, so it must not go on.
var ErrPlanAccess = errors.New("Nova could not confirm the access for this plan and stopped the agent.")

// PlanAccessSession is implemented by sessions that may not be able to carry out
// a plan with some access.
type PlanAccessSession interface {
	// PlanAccessProblem says to the user, beside the name of access, why the plan
	// that waits can't be carried out with it, or "".
	PlanAccessProblem(access protocol.PermissionMode) string
}

// PromptSuggestionController is an optional interface implemented by live
// provider sessions that support runtime toggling of prompt prediction.
type PromptSuggestionController interface {
	SetPromptSuggestionsEnabled(enabled bool)
}

const (
	// PromptSuggestionUserPrompt instructs a provider to predict the next user
	// message for a standard thread.
	PromptSuggestionUserPrompt = "Predict the next message the user will send in this conversation. Reply with only that message, written as the user would type it, in under 20 words. Do not use tools. If there is no clear next step, reply with nothing."

	// PromptSuggestionCaptainPrompt instructs a provider to predict the next
	// human operator message for a Captain thread without imitating crew reports.
	PromptSuggestionCaptainPrompt = "Predict the next message the human operator will send to this Captain. Reply with only that short operator message, in under 20 words. Never imitate a crew report or system notification. Do not use tools. If there is no clear next step, reply with nothing."
)

// SessionSkill identifies one staged Nova skill available to a session.
type SessionSkill struct {
	Name                   string `json:"name"`
	Description            string `json:"description,omitempty"`
	Path                   string `json:"path"`
	DisableModelInvocation bool   `json:"disableModelInvocation,omitempty"`
}

// SessionSkills describes the staged skill plugin overlay for StartSession.
type SessionSkills struct {
	Root string         `json:"root,omitempty"`
	List []SessionSkill `json:"list,omitempty"`
	// Off are skills that the CLI finds by itself and mustn't use.
	Off []SkillOff `json:"off,omitempty"`
}

// SkillOff is a skill that the user has turned off.
type SkillOff struct {
	Folder string `json:"folder"`
	Path   string `json:"path"` // Its SKILL.md.
}

// FormatPromptSkillList formats staged skills for prompt-based harnesses (ACP
// and Codex fallback when skills/extraRoots/set is refused). Skills with
// DisableModelInvocation are omitted from the prompt list while remaining
// staged on disk for relative references.
func FormatPromptSkillList(s SessionSkills) string {
	var visible []SessionSkill
	for _, sk := range s.List {
		if !sk.DisableModelInvocation {
			visible = append(visible, sk)
		}
	}
	if len(visible) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<glitched-nova-skills>\nGlitched Nova gives you these skills. When a task matches one, read its SKILL.md and follow it.\n")
	for _, sk := range visible {
		desc := strings.Join(strings.Fields(sk.Description), " ")
		if desc != "" {
			fmt.Fprintf(&b, "- %s: %s (SKILL.md: %s)\n", sk.Name, desc, sk.Path)
		} else {
			fmt.Fprintf(&b, "- %s (SKILL.md: %s)\n", sk.Name, sk.Path)
		}
	}
	b.WriteString("</glitched-nova-skills>")
	return b.String()
}

// QuestionAdapter is a ProviderAdapter that supports SessionRequest.OneQuestion.
type QuestionAdapter interface{ AnswersQuestions() }

// SessionRequest carries launch configuration for StartSession.
type SessionRequest struct {
	Access            *SessionAccess           `json:"-"` // Shared with the run for this process only.
	ThreadID          string                   `json:"threadId,omitempty"`
	RunID             string                   `json:"runId,omitempty"`
	ProviderSessionID string                   `json:"providerSessionId,omitempty"`
	Cwd               string                   `json:"cwd,omitempty"`
	Model             string                   `json:"model,omitempty"`
	Effort            protocol.ReasoningEffort `json:"effort,omitempty"`
	Speed             protocol.ModelSpeed      `json:"speed,omitempty"`
	PermissionMode    protocol.PermissionMode  `json:"permissionMode,omitempty"`
	SystemPrompt      string                   `json:"systemPrompt,omitempty"`
	// Instructions is SystemPrompt in sections, and InstructionsTold what the
	// conversation ProviderSessionID last got of them. A provider that keeps
	// instructions in the conversation tells it of the changes, and sends an
	// EventInstructionsTold once the conversation has them.
	Instructions     []InstructionSection `json:"instructions,omitempty"`
	InstructionsTold InstructionsTold     `json:"instructionsTold,omitempty"`
	MCPConfigPath     string                   `json:"mcpConfigPath,omitempty"`
	CodexMCPArgs      []string                 `json:"codexMcpArgs,omitempty"`
	Skills            SessionSkills            `json:"skills,omitempty"`
	Env               map[string]string        `json:"env,omitempty"`
	ExtraArgs         []string                 `json:"extraArgs,omitempty"`
	ResumeOnly        bool                     `json:"resumeOnly,omitempty"`
	// CompactAsked says that the user asked for the compaction a ResumeOnly
	// session is for: it runs whatever the prompt cache is worth.
	CompactAsked bool `json:"compactAsked,omitempty"`
	// FullAfterPlan is set in plan mode if the thread has full access after it.
	FullAfterPlan bool `json:"fullAfterPlan,omitempty"`
	// Rights are what the user allowed for the session that this one resumes.
	Rights SessionRights `json:"rights,omitzero"`
	// Hub is what the user chose on the hub, on a sandbox of it.
	Hub AgentSettings `json:"hub,omitzero"`
	PromptSuggestions bool                     `json:"promptSuggestions,omitempty"`
	IsCaptain         bool                     `json:"isCaptain,omitempty"`
	DisableTools      bool                     `json:"disableTools,omitempty"`
	// OneQuestion is for a session that Nova asks something itself: SystemPrompt is
	// all that the model is told, it can change nothing, and the provider keeps no
	// record of the conversation. Only a QuestionAdapter can do that.
	OneQuestion       bool                     `json:"oneQuestion,omitempty"`
	CacheExpires      time.Time                `json:"cacheExpires,omitempty"`
	HeartbeatInterval time.Duration            `json:"-"`
}

// MayHaveFull reports whether the session can have full access, now or once its
// plan is allowed. Claude Code has to know that as it starts.
func (r SessionRequest) MayHaveFull() bool {
	return r.PermissionMode == protocol.PermissionFullAccess || r.PermissionMode == protocol.PermissionPlan && r.FullAfterPlan
}

// TurnAttachment references a local file or inline attachment included in a turn.
type TurnAttachment struct {
	ID       string `json:"id,omitempty"`
	Path     string `json:"path,omitempty"`
	Filename string `json:"filename,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
	Data     []byte `json:"-"`
}

// TurnInput describes a user turn submitted to a running Session.
type TurnInput struct {
	RunID       string                   `json:"runId,omitempty"`
	TurnID      string                   `json:"turnId,omitempty"`
	MessageID   string                   `json:"messageId,omitempty"`
	Text        string                   `json:"text"`
	Attachments []TurnAttachment         `json:"attachments,omitempty"`
	Model       string                   `json:"model,omitempty"`
	Effort      protocol.ReasoningEffort `json:"effort,omitempty"`
	Speed       protocol.ModelSpeed      `json:"speed,omitempty"`
	// Compact asks for the conversation to be compacted, with the
	// instructions in Text for a provider that takes them. An
	// EventCompacted says how it went, before the turn ends.
	Compact bool `json:"compact,omitempty"`
}

// CompactSupport says how a provider compacts a conversation on request.
type CompactSupport struct {
	Instructions bool // It takes some.
}

// Compacter is an adapter whose agent compacts on request, and says that it
// has.
type Compacter interface {
	CompactSupport() CompactSupport
}

// CompactedEvent reports that the agent has compacted its conversation, or
// why it couldn't.
type CompactedEvent struct {
	Error string `json:"error,omitempty"`
	// The tokens in the context before and after, or 0 if the agent doesn't say.
	Before int64 `json:"before,omitempty"`
	After  int64 `json:"after,omitempty"`
}

// AgentEventKind discriminates normalized provider session stream events.
type AgentEventKind string

const (
	EventSessionStarted     AgentEventKind = "session_started"
	EventTurnStarted        AgentEventKind = "turn_started"
	EventTextDelta          AgentEventKind = "text_delta"
	EventReasoningDelta     AgentEventKind = "reasoning_delta"
	EventToolCallUpdate     AgentEventKind = "tool_call_update"
	EventCommandOutputChunk AgentEventKind = "command_output_chunk"
	EventRuntimeRequest     AgentEventKind = "runtime_request"
	EventSteered            AgentEventKind = "steered"
	EventSteerDropped       AgentEventKind = "steer_dropped"
	EventTurnCompleted      AgentEventKind = "turn_completed"
	EventUsageUpdate        AgentEventKind = "usage_update"
	EventError              AgentEventKind = "error"
	EventHeartbeat          AgentEventKind = "heartbeat"
	EventPromptSuggestion   AgentEventKind = "prompt_suggestion"
	EventCompacting         AgentEventKind = "compacting" // It begins to; an EventCompacted follows.
	EventCompacted          AgentEventKind = "compacted"
	EventUsageLimits        AgentEventKind = "usage_limits"
	EventBackgroundWork     AgentEventKind = "background_work"
	EventProviderRetry      AgentEventKind = "provider_retry"
	EventPlanUpdated        AgentEventKind = "plan_updated"
	EventNotice             AgentEventKind = "notice"
	EventPermissionMode     AgentEventKind = "permission_mode"
	// The conversation has the session's Instructions.
	EventInstructionsTold AgentEventKind = "instructions_told"
)

// HubRulesUnknown is the notice that an agent on a sandbox started without all of
// the hub's rules for Claude Code.
const HubRulesUnknown = "The hub's rules aren't fully known yet\n\nThis sandbox hasn't heard from the hub everything that Claude Code may not do, or has to ask for first. Until it does, some of those rules may not hold here."

// HubRulesOff is the notice that Claude Code accepts only managed permission rules.
const HubRulesOff = "The hub's rules don't apply here\n\nYour organisation's policy stops Claude Code from using the hub's rules about what to block and when to ask you first."

// FullAccessOff is the notice that Claude Code doesn't give full access. Its first
// line has to fit on a phone.
const FullAccessOff = "Full access is turned off\n\nThe Claude Code settings don't allow it, so Claude asks before it changes something."

// AgentEvent is the normalized event union emitted by all provider sessions.
type AgentEvent struct {
	Kind      AgentEventKind  `json:"kind"`
	Timestamp time.Time       `json:"timestamp"`
	ThreadID  string          `json:"threadId,omitempty"`
	RunID     string          `json:"runId,omitempty"`
	Raw       json.RawMessage `json:"raw,omitempty"`
	// MidBlock tells that this output came while another block of the agent's
	// text streams, which goes on after it, such as a background subagent's.
	MidBlock bool `json:"midBlock,omitempty"`

	// Notice is for the user, who is told once in a thread.
	Notice string `json:"notice,omitempty"`
	PermissionMode protocol.PermissionMode `json:"permissionMode,omitempty"`

	// BackgroundWork is all that runs in the background after such a change.
	BackgroundWork []BackgroundWork `json:"backgroundWork,omitempty"`

	// ProviderRetry says that the provider didn't answer and is asked again. It
	// is nil once it has.
	ProviderRetry *protocol.ProviderRetry `json:"providerRetry,omitempty"`

	SessionStarted     *SessionStartedEvent     `json:"sessionStarted,omitempty"`
	TurnStarted        *TurnStartedEvent        `json:"turnStarted,omitempty"`
	TextDelta          *TextDeltaEvent          `json:"textDelta,omitempty"`
	ReasoningDelta     *ReasoningDeltaEvent     `json:"reasoningDelta,omitempty"`
	ToolCallUpdate     *ToolCallUpdateEvent     `json:"toolCallUpdate,omitempty"`
	CommandOutputChunk *CommandOutputChunkEvent `json:"commandOutputChunk,omitempty"`
	RuntimeRequest     *RuntimeRequestEvent     `json:"runtimeRequest,omitempty"`
	Steered            *SteeredEvent            `json:"steered,omitempty"`
	SteerDropped       *SteerDroppedEvent       `json:"steerDropped,omitempty"`
	TurnCompleted      *TurnCompletedEvent      `json:"turnCompleted,omitempty"`
	UsageUpdate        *UsageUpdateEvent        `json:"usageUpdate,omitempty"`
	Error              *ErrorEvent              `json:"error,omitempty"`
	Heartbeat          *HeartbeatEvent          `json:"heartbeat,omitempty"`
	PromptSuggestion   *PromptSuggestionEvent   `json:"promptSuggestion,omitempty"`
	Compacted          *CompactedEvent          `json:"compacted,omitempty"`
	PlanUpdated        *PlanUpdatedEvent        `json:"planUpdated,omitempty"`
	UsageLimits        *RateLimitUpdate         `json:"-"`
}

// PartOfInput reports whether ev only tells how much of a tool call's input has
// come so far. The call's next updates replace all of it.
func (ev *AgentEvent) PartOfInput() bool {
	tc := ev.ToolCallUpdate
	return tc != nil && tc.Phase == protocol.TurnPhaseForming && tc.InputJSON != "" &&
		tc.OutputPreview == "" && tc.Error == "" && len(ev.Raw) == 0
}

// SessionStartedEvent reports that a provider subprocess initialized a session.
type SessionStartedEvent struct {
	ProviderID        string   `json:"providerId"`
	ProviderSessionID string   `json:"providerSessionId"`
	Model             string   `json:"model,omitempty"`
	Tools             []string `json:"tools,omitempty"`
	Cwd               string   `json:"cwd,omitempty"`
	Resumed           bool     `json:"resumed,omitempty"`
}

// TurnStartedEvent signals the start of an assistant turn inside a session.
type TurnStartedEvent struct {
	TurnID    string `json:"turnId"`
	MessageID string `json:"messageId,omitempty"`
}

// TextDeltaEvent streams incremental assistant text.
type TextDeltaEvent struct {
	MessageID string `json:"messageId,omitempty"`
	// BlockID names the block of text that Delta is a piece of. Pieces of one
	// block join as sent; another block starts a new paragraph. Without a
	// BlockID, Delta goes on with the block before it.
	BlockID string `json:"blockId,omitempty"`
	Index     int    `json:"index,omitempty"`
	Delta     string `json:"delta"`
	Done      bool   `json:"done,omitempty"`
}

// ReasoningDeltaEvent streams incremental thinking / reasoning text.
type ReasoningDeltaEvent struct {
	MessageID string `json:"messageId,omitempty"`
	BlockID   string `json:"blockId,omitempty"` // As in TextDeltaEvent.
	Index     int    `json:"index,omitempty"`
	Delta     string `json:"delta"`
	Done      bool   `json:"done,omitempty"`
}

// ToolCallUpdateEvent reports lifecycle transitions for a tool call, command,
// file edit, or subagent item.
type ToolCallUpdateEvent struct {
	// MessageID is the provider message that opened the tool call, when known.
	MessageID     string                 `json:"messageId,omitempty"`
	ItemID        string                 `json:"itemId"`
	ToolCallID    string                 `json:"toolCallId,omitempty"`
	Kind          protocol.TurnItemKind  `json:"kind"`
	Phase         protocol.TurnItemPhase `json:"phase"`
	ToolName      string                 `json:"toolName,omitempty"`
	Title         string                 `json:"title,omitempty"`
	InputSummary  string                 `json:"inputSummary,omitempty"`
	InputJSON     string                 `json:"inputJson,omitempty"`
	OutputPreview string                 `json:"outputPreview,omitempty"`
	TouchedPaths  []string               `json:"touchedPaths,omitempty"`
	ExitCode      *int                   `json:"exitCode,omitempty"`
	DurationMs    int64                  `json:"durationMs,omitempty"`
	Error         string                 `json:"error,omitempty"`
	Meta          json.RawMessage        `json:"meta,omitempty"` // as in protocol.TurnItem
	ParentID      string                 `json:"parentId,omitempty"` // the ItemID of the subagent whose work it is
	// Formed says that some of it may be from a time when the call was still
	// coming in, and end anywhere.
	Formed bool `json:"formed,omitempty"`
}

// CommandOutputChunkEvent carries live raw stdout/stderr bytes from a tool command.
type CommandOutputChunkEvent struct {
	ItemID     string `json:"itemId"`
	ToolCallID string `json:"toolCallId,omitempty"`
	Stream     string `json:"stream,omitempty"` // "stdout" | "stderr" | "combined"
	Chunk      string `json:"chunk"`
	Offset     int64  `json:"offset"`
	Finished   bool   `json:"finished,omitempty"`
	ExitCode   *int   `json:"exitCode,omitempty"`
}

// RuntimeRequestEvent wraps an interactive approval, clarify, or env prompt.
type RuntimeRequestEvent struct {
	Request protocol.RuntimeRequest `json:"request"`
	// Edits are what it wants to change in files. The engine makes the
	// request's Files of them, once the secrets in them are hidden.
	Edits []FileEdit `json:"-"`
	// Input is the JSON that the request was made of, if the agent may have cut
	// texts in it. The engine looks for the beginnings of secrets there.
	Input json.RawMessage `json:"-"`
}

// canceledRequestEvent tells that the agent took a request back.
func canceledRequestEvent(req protocol.RuntimeRequest) AgentEvent {
	now := time.Now().UTC()
	req.Status, req.ResolvedAt = protocol.RequestStatusCanceled, &now
	return AgentEvent{Kind: EventRuntimeRequest, RuntimeRequest: &RuntimeRequestEvent{Request: req}}
}

// SteeredEvent confirms that a queued in-flight steer was consumed by the runtime.
type SteeredEvent struct {
	SteerID string `json:"steerId"`
	Text    string `json:"text,omitempty"`
	TurnID  string `json:"turnId,omitempty"`
}

// SteerDroppedEvent reports a steer the runtime discarded before delivering it
// (e.g. cancelled by a Stop). The session already removed it from the steer
// ledger; the orchestrator re-dispatches it.
type SteerDroppedEvent struct {
	Steer RoutedSteer `json:"steer"`
	State string      `json:"state,omitempty"`
}

// TurnCompletedEvent signals that the active turn reached a terminal state.
type TurnCompletedEvent struct {
	TurnID     string               `json:"turnId,omitempty"`
	MessageID  string               `json:"messageId,omitempty"`
	Outcome    string               `json:"outcome"` // "settled" | "interrupted" | "aborted" | "error"
	StopReason string               `json:"stopReason,omitempty"`
	Usage      *protocol.TokenUsage `json:"usage,omitempty"`
	Error      string               `json:"error,omitempty"`
	// QueuedSteerIDs are steers the runtime still holds queued at the turn's
	// end; it answers them in a follow-up turn of its own.
	QueuedSteerIDs []string `json:"queuedSteerIds,omitempty"`
}

// UsageUpdateEvent reports updated token consumption and optional context usage.
type UsageUpdateEvent struct {
	Usage        protocol.TokenUsage    `json:"usage"`
	ContextUsage *protocol.ContextUsage `json:"contextUsage,omitempty"`
	CacheExpires time.Time              `json:"cacheExpires,omitempty"`
}

// ErrorEvent surfaces a protocol, subprocess, or runtime error.
type ErrorEvent struct {
	Code      string `json:"code,omitempty"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable,omitempty"`
	Fatal     bool   `json:"fatal,omitempty"`
	Stderr    string `json:"stderr,omitempty"`
}

// HeartbeatEvent is emitted periodically while a provider subprocess is alive.
type HeartbeatEvent struct {
	PID          int    `json:"pid,omitempty"`
	Alive        bool   `json:"alive"`
	ActiveTurnID string `json:"activeTurnId,omitempty"`
	UptimeMs     int64  `json:"uptimeMs"`
}

// PromptSuggestionEvent carries an ephemeral predicted next user prompt
// emitted by a provider after a turn settles cleanly.
type PromptSuggestionEvent struct {
	RunID string `json:"runId,omitempty"`
	Text  string `json:"text"`
}

const maxPromptSuggestionRunes = 180

var promptSuggestionAccidentalPrefixes = []string{
	"suggested prompt:",
	"next prompt:",
	"user:",
}

var promptSuggestionBlockedPrefixes = []string{
	"delegated task",
	"[agent report",
	"[crew notification",
	"[captain",
	"captainreactor",
	"none",
	"n/a",
	"no suggestion",
}

// SanitizePromptSuggestion normalizes and validates a raw predicted prompt.
// Returns "" when the input is empty, overly long, or looks like an internal
// system/captain notification or a model refusal.
func SanitizePromptSuggestion(raw string) string {
	s := strings.Join(strings.Fields(raw), " ")
	if s == "" {
		return ""
	}

	for {
		before := s
		s = strings.TrimSpace(s)

		for _, pair := range [][2]string{
			{"```", "```"},
			{"`", "`"},
			{"\"", "\""},
			{"'", "'"},
			{"\u201c", "\u201d"}, // “...”
			{"\u2018", "\u2019"}, // ‘...’
		} {
			if stripped, ok := stripWrappedPair(s, pair[0], pair[1]); ok {
				s = stripped
			}
		}

		for _, bullet := range []string{"- ", "* "} {
			if strings.HasPrefix(s, bullet) {
				s = strings.TrimSpace(s[len(bullet):])
			}
		}

		lower := strings.ToLower(s)
		for _, pref := range promptSuggestionAccidentalPrefixes {
			if strings.HasPrefix(lower, pref) {
				s = strings.TrimSpace(s[len(pref):])
				lower = strings.ToLower(s)
			}
		}

		s = strings.Join(strings.Fields(s), " ")
		if s == before || s == "" {
			break
		}
	}

	if s == "" || utf8.RuneCountInString(s) > maxPromptSuggestionRunes {
		return ""
	}
	lower := strings.ToLower(s)
	for _, blocked := range promptSuggestionBlockedPrefixes {
		if strings.HasPrefix(lower, blocked) {
			return ""
		}
	}
	return s
}

func stripWrappedPair(s, open, close string) (string, bool) {
	if len(s) < len(open)+len(close) {
		return s, false
	}
	if !strings.HasPrefix(s, open) || !strings.HasSuffix(s, close) {
		return s, false
	}
	inner := s[len(open) : len(s)-len(close)]
	if strings.Contains(inner, close) {
		return s, false
	}
	return strings.TrimSpace(inner), true
}

// RoutedSteer tracks a steer message submitted to a live runtime until the
// driver emits a Steered confirmation event (Zeron's at-least-once steer ledger).
type RoutedSteer struct {
	ID          string           `json:"id"`
	Text        string           `json:"text"`
	Attachments []TurnAttachment `json:"attachments,omitempty"`
	QueuedAt    time.Time        `json:"queuedAt"`
}

// TurnControl separates in-place turn stopping (StopTurn) from full runtime
// teardown (Cancel), tracks the subprocess PID/PGID for clean process-group
// termination, and maintains the at-least-once steer ledger.
type TurnControl struct {
	mu sync.Mutex

	cancelCtx context.Context
	cancelFn  context.CancelFunc

	stopCh        chan struct{}
	stopRequested bool
	activeTurnID  string
	turnStarted   bool
	onStopTurn    func(ctx context.Context) error

	pid       int
	pgid      int
	startedAt time.Time
	exited    bool
	killGrace time.Duration

	routedSteers []RoutedSteer

	roomLimit  time.Duration
	limitRoom  func()        // Starts roomLimit, once.
	noRoom     chan struct{} // Closed at its end.
	eventsLost atomic.Int64

	Redact func(string) string // Hides the secrets that Nova knows; set before the start, or nil.
}

// NewTurnControl creates a TurnControl bound to parent (or context.Background() if nil).
func NewTurnControl(parent context.Context) *TurnControl {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	tc := &TurnControl{
		cancelCtx: ctx,
		cancelFn:  cancel,
		stopCh:    make(chan struct{}),
		killGrace: DefaultKillGrace,
		roomLimit: 10 * time.Second,
		noRoom:    make(chan struct{}),
	}
	tc.limitRoom = sync.OnceFunc(func() { time.AfterFunc(tc.roomLimit, func() { close(tc.noRoom) }) })
	return tc
}

// emit puts ev into the events of a session, whose reader ends with done. Close
// waits for that reader, so it must not wait for somebody to take the events
// without a limit: from the cancel or the close on, all of them together have
// roomLimit to find room. The rest is lost.
func (tc *TurnControl) emit(events chan<- AgentEvent, done <-chan struct{}, ev AgentEvent) {
	select {
	case events <- ev:
		return
	default:
	}
	var noRoom chan struct{}
	if tc != nil {
		noRoom = tc.noRoom
	}
	select {
	case events <- ev:
	case <-done:
	case <-noRoom:
		tc.eventsLost.Add(1)
	}
}

func (tc *TurnControl) logLostEvents(threadID string) {
	if tc == nil {
		return
	}
	if n := tc.eventsLost.Swap(0); n > 0 {
		log.Printf("provider: the last %d events of the session on thread %s were lost, as nobody took them", n, threadID)
	}
}

// Context returns the runtime teardown context. It is canceled by Cancel() or
// parent cancellation, never by StopTurn().
func (tc *TurnControl) Context() context.Context {
	return tc.cancelCtx
}

// SetKillGrace overrides the SIGTERM-to-SIGKILL grace period (primarily for tests).
func (tc *TurnControl) SetKillGrace(d time.Duration) {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if d > 0 {
		tc.killGrace = d
	}
}

// SetStopHook registers the driver's in-place turn-stop callback.
func (tc *TurnControl) SetStopHook(fn func(ctx context.Context) error) {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	tc.onStopTurn = fn
}

// BeginTurn prepares turn-scoped stop signaling for a new turn. It is
// idempotent for the same non-empty turnID so a stop requested between
// engine registration and adapter SendTurn is never cleared.
func (tc *TurnControl) BeginTurn(turnID string) {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if turnID != "" && tc.activeTurnID == turnID {
		return
	}
	tc.activeTurnID = turnID
	tc.turnStarted = false
	if tc.stopRequested {
		tc.stopCh = make(chan struct{})
		tc.stopRequested = false
	}
}

// MarkTurnStarted marks that the provider confirmed turn start. If StopTurn was
// requested before turn start, it returns true so the caller can dispatch the
// gated interrupt immediately.
func (tc *TurnControl) MarkTurnStarted(turnID string) bool {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if turnID != "" {
		tc.activeTurnID = turnID
	}
	tc.turnStarted = true
	return tc.stopRequested
}

// EndTurn clears the active turn ID without tearing down the runtime.
func (tc *TurnControl) EndTurn() {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	tc.activeTurnID = ""
	tc.turnStarted = false
}

// ActiveTurnID returns the ID of the currently running turn, if any.
func (tc *TurnControl) ActiveTurnID() string {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	return tc.activeTurnID
}

// StopCh returns a channel that closes when StopTurn is requested for the current turn.
func (tc *TurnControl) StopCh() <-chan struct{} {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	return tc.stopCh
}

// StopRequested reports whether StopTurn was invoked for the active turn.
func (tc *TurnControl) StopRequested() bool {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	return tc.stopRequested
}

// StopTurn stops only the in-flight turn while preserving the underlying runtime
// process and background state.
func (tc *TurnControl) StopTurn(ctx context.Context) error {
	tc.mu.Lock()
	if !tc.stopRequested {
		tc.stopRequested = true
		close(tc.stopCh)
	}
	hook := tc.onStopTurn
	tc.mu.Unlock()

	if hook != nil {
		return hook(ctx)
	}
	return nil
}

// Cancel performs full runtime teardown: cancels the runtime context and kills
// the tracked subprocess group (SIGTERM -> grace -> SIGKILL).
func (tc *TurnControl) Cancel() {
	tc.cancelSession()
	_ = tc.KillProcessGroup()
}

// The session watches this context to close stdin and kill the process
// group. Its reader must remain free to reap the child during teardown.
func (tc *TurnControl) cancelSession() {
	tc.mu.Lock()
	if !tc.stopRequested {
		tc.stopRequested = true
		close(tc.stopCh)
	}
	tc.mu.Unlock()

	tc.limitRoom()
	tc.cancelFn()
}

// ConfigureProcessGroup configures cmd to run in its own Unix process group so
// teardown terminates all descendants (subshells, MCP servers, test runners).
func ConfigureProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// TrackProcess records the started subprocess PID and resolves its PGID.
func (tc *TurnControl) TrackProcess(pid int) {
	if pid <= 0 {
		return
	}
	pgid, err := syscall.Getpgid(pid)
	if err != nil || pgid <= 0 {
		pgid = pid
	}
	tc.mu.Lock()
	defer tc.mu.Unlock()
	tc.pid = pid
	tc.pgid = pgid
	tc.startedAt = time.Now()
	tc.exited = false
}

// MarkProcessExited records that the tracked process has been reaped.
func (tc *TurnControl) MarkProcessExited() {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	tc.exited = true
}

// PID returns the tracked subprocess PID.
func (tc *TurnControl) PID() int {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	return tc.pid
}

// PGID returns the tracked subprocess process group ID.
func (tc *TurnControl) PGID() int {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	return tc.pgid
}

// IsAlive reports whether the tracked subprocess is currently alive.
func (tc *TurnControl) IsAlive() bool {
	tc.mu.Lock()
	pid := tc.pid
	exited := tc.exited
	tc.mu.Unlock()
	if pid <= 0 || exited {
		return false
	}
	return isProcessAlive(pid)
}

// Uptime returns the elapsed duration since the tracked process started.
func (tc *TurnControl) Uptime() time.Duration {
	tc.mu.Lock()
	started := tc.startedAt
	tc.mu.Unlock()
	if started.IsZero() {
		return 0
	}
	return time.Since(started)
}

// KillProcessGroup terminates the tracked subprocess group via SIGTERM, waits
// up to killGrace (default 5s) for the group to exit, and escalates to SIGKILL.
func (tc *TurnControl) KillProcessGroup() error {
	tc.mu.Lock()
	pgid := tc.pgid
	exited := tc.exited
	grace := tc.killGrace
	tc.mu.Unlock()

	if pgid <= 0 || exited {
		return nil
	}
	if grace <= 0 {
		grace = DefaultKillGrace
	}

	if err := syscall.Kill(-pgid, syscall.SIGTERM); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		// Fallback to direct SIGKILL if SIGTERM failed unexpectedly.
		if kerr := syscall.Kill(-pgid, syscall.SIGKILL); kerr != nil && !errors.Is(kerr, syscall.ESRCH) {
			return kerr
		}
		return nil
	}

	deadline := time.Now().Add(grace)
	for time.Now().Before(deadline) {
		tc.mu.Lock()
		done := tc.exited
		tc.mu.Unlock()
		if done || !isProcessGroupAlive(pgid) {
			return nil
		}
		time.Sleep(25 * time.Millisecond)
	}

	if isProcessGroupAlive(pgid) {
		if err := syscall.Kill(-pgid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return err
		}
	}
	return nil
}

func isProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func isProcessGroupAlive(pgid int) bool {
	if pgid <= 0 {
		return false
	}
	err := syscall.Kill(-pgid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// RecordSteer adds a steer message to the at-least-once ledger prior to writing
// it to the provider runtime.
func (tc *TurnControl) RecordSteer(steerID, text string, attachments []TurnAttachment) RoutedSteer {
	if strings.TrimSpace(steerID) == "" {
		steerID = uuid.NewString()
	}
	tc.mu.Lock()
	defer tc.mu.Unlock()
	for _, existing := range tc.routedSteers {
		if existing.ID == steerID {
			return existing
		}
	}
	entry := RoutedSteer{
		ID:          steerID,
		Text:        text,
		Attachments: attachments,
		QueuedAt:    time.Now().UTC(),
	}
	tc.routedSteers = append(tc.routedSteers, entry)
	return entry
}

// AckSteer removes an acknowledged steer from the ledger. If steerID is empty
// and at least one steer is pending, it acknowledges the oldest queued steer.
func (tc *TurnControl) AckSteer(steerID string) (RoutedSteer, bool) {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if len(tc.routedSteers) == 0 {
		return RoutedSteer{}, false
	}
	if steerID == "" {
		head := tc.routedSteers[0]
		tc.routedSteers = tc.routedSteers[1:]
		return head, true
	}
	for i, s := range tc.routedSteers {
		if s.ID == steerID {
			tc.routedSteers = append(tc.routedSteers[:i], tc.routedSteers[i+1:]...)
			return s, true
		}
	}
	return RoutedSteer{}, false
}

// PendingSteers returns a snapshot copy of steers not yet confirmed by the runtime.
func (tc *TurnControl) PendingSteers() []RoutedSteer {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if len(tc.routedSteers) == 0 {
		return nil
	}
	out := make([]RoutedSteer, len(tc.routedSteers))
	copy(out, tc.routedSteers)
	return out
}

// DrainSteers atomically removes and returns all unacknowledged steers so the
// orchestrator can re-dispatch them as a fresh turn if the process died before
// confirming delivery.
func (tc *TurnControl) DrainSteers() []RoutedSteer {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if len(tc.routedSteers) == 0 {
		return nil
	}
	out := make([]RoutedSteer, len(tc.routedSteers))
	copy(out, tc.routedSteers)
	tc.routedSteers = nil
	return out
}

// StartHeartbeat emits periodic liveness Heartbeat events while the tracked
// subprocess is alive. It never cancels or kills a silent process.
// Call the returned stop function when the session exits.
func StartHeartbeat(ctx context.Context, ctrl *TurnControl, interval time.Duration, emit func(AgentEvent)) func() {
	if interval <= 0 {
		interval = DefaultHeartbeatInterval
	}
	hbCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-ticker.C:
				if ctrl != nil && ctrl.PID() > 0 && !ctrl.IsAlive() {
					return
				}
				var pid int
				var activeTurn string
				var uptimeMs int64
				alive := true
				if ctrl != nil {
					pid = ctrl.PID()
					activeTurn = ctrl.ActiveTurnID()
					uptimeMs = ctrl.Uptime().Milliseconds()
					if pid > 0 {
						alive = ctrl.IsAlive()
					}
				}
				emit(AgentEvent{
					Kind:      EventHeartbeat,
					Timestamp: time.Now().UTC(),
					Heartbeat: &HeartbeatEvent{
						PID:          pid,
						Alive:        alive,
						ActiveTurnID: activeTurn,
						UptimeMs:     uptimeMs,
					},
				})
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			cancel()
			<-done
		})
	}
}

// normalizeWireModel converts UI sentinel values ("Default", "CLI Default",
// "auto") into empty string so they are never sent verbatim as a wire model ID.
func normalizeWireModel(model string) string {
	m := strings.TrimSpace(model)
	if m == "" || strings.EqualFold(m, "default") || strings.EqualFold(m, "cli default") || strings.EqualFold(m, "auto") {
		return ""
	}
	return m
}

// lookupEnvLayer resolves key from the last non-empty override in layers,
// falling back to the current process environment.
func lookupEnvLayer(key string, layers ...map[string]string) string {
	for i := len(layers) - 1; i >= 0; i-- {
		if layers[i] == nil {
			continue
		}
		if v, ok := layers[i][key]; ok {
			return v
		}
	}
	return os.Getenv(key)
}

var scrubbedBaseEnv = map[string]bool{
	"NOVA_REMOTE_TOKEN": true,
	"NOVA_HUB_TOKEN":    true,
}

// buildCommandEnv merges base OS environment variables with per-adapter and
// per-session overrides without duplicating keys, and enriches PATH so GUI-launched
// daemons with minimal macOS launchd PATHs can still run Node/Bun/Homebrew CLIs.
func buildCommandEnv(layers ...map[string]string) []string {
	merged := make(map[string]string)
	for _, entry := range os.Environ() {
		k, v, ok := strings.Cut(entry, "=")
		if !ok || k == "" || scrubbedBaseEnv[k] {
			continue
		}
		merged[k] = v
	}
	for _, layer := range layers {
		for k, v := range layer {
			if k == "" {
				continue
			}
			merged[k] = v
		}
	}
	merged["PATH"] = enrichedPATH(merged["PATH"], merged["HOME"])
	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+merged[k])
	}
	return out
}

var (
	loginShellPathOnce sync.Once
	loginShellPathDirs []string
)

// loginShellPATH resolves the user's login shell PATH once (macOS/Linux) so a
// Finder-launched .app bundle inheriting /usr/bin:/bin:/usr/sbin:/sbin can still
// locate Homebrew, Node, Bun, nvm, mise, volta, and ~/.local/bin tools.
func loginShellPATH() []string {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		return nil
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("NOVA_SKIP_SHELL_PATH")), "1") {
		return nil
	}
	loginShellPathOnce.Do(func() {
		shell := strings.TrimSpace(os.Getenv("SHELL"))
		if shell == "" {
			shell = "/bin/zsh"
			if _, err := os.Stat(shell); err != nil {
				shell = "/bin/sh"
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, shell, "-lc", `printf '%s' "$PATH"`)
		base := os.Environ()
		env := make([]string, 0, len(base))
		for _, entry := range base {
			k, _, ok := strings.Cut(entry, "=")
			if !ok || k == "" || scrubbedBaseEnv[k] {
				continue
			}
			env = append(env, entry)
		}
		cmd.Env = env
		out, err := cmd.Output()
		if err != nil {
			return
		}
		for _, dir := range filepath.SplitList(strings.TrimSpace(string(out))) {
			if dir != "" {
				loginShellPathDirs = append(loginShellPathDirs, dir)
			}
		}
	})
	return loginShellPathDirs
}

// enrichedPATH preserves every entry in basePath first, then appends common
// macOS/Linux user tool directories and the user's login shell PATH without duplicates.
func enrichedPATH(basePath, homeOverride string) string {
	seen := make(map[string]struct{})
	var dirs []string
	add := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		if _, dup := seen[dir]; dup {
			return
		}
		seen[dir] = struct{}{}
		dirs = append(dirs, dir)
	}

	for _, dir := range filepath.SplitList(basePath) {
		add(dir)
	}

	home := strings.TrimSpace(homeOverride)
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	for _, dir := range commonBinDirs(home) {
		add(dir)
	}
	for _, dir := range loginShellPATH() {
		add(dir)
	}
	return strings.Join(dirs, string(os.PathListSeparator))
}

func commonBinDirs(home string) []string {
	var dirs []string
	if home != "" {
		dirs = append(dirs,
			filepath.Join(home, ".local", "bin"),
			filepath.Join(home, ".bun", "bin"),
			filepath.Join(home, ".npm-global", "bin"),
			filepath.Join(home, "Library", "pnpm", "bin"),
			filepath.Join(home, ".volta", "bin"),
			filepath.Join(home, ".local", "share", "mise", "shims"),
			filepath.Join(home, ".asdf", "shims"),
			filepath.Join(home, ".cargo", "bin"),
			filepath.Join(home, ".claude", "local"),
			filepath.Join(home, ".codex", "bin"),
			filepath.Join(home, ".gemini", "antigravity", "bin"),
			filepath.Join(home, ".nix-profile", "bin"),
		)
	}
	dirs = append(dirs,
		"/opt/homebrew/bin",
		"/opt/homebrew/sbin",
		"/opt/homebrew/opt/node/bin",
		"/opt/homebrew/opt/node@24/bin",
		"/opt/homebrew/opt/node@22/bin",
		"/opt/homebrew/opt/node@20/bin",
		"/usr/local/bin",
		"/usr/local/sbin",
		"/opt/local/bin",
		"/home/linuxbrew/.linuxbrew/bin",
		"/snap/bin",
		"/nix/var/nix/profiles/default/bin",
		"/run/current-system/sw/bin",
	)
	return dirs
}

// classifyToolKind maps provider tool names to normalized protocol.TurnItemKind.
func classifyToolKind(toolName string) protocol.TurnItemKind {
	n := strings.ToLower(strings.TrimSpace(toolName))
	switch {
	case n == "":
		return protocol.TurnItemToolCall
	case strings.HasPrefix(n, "mcp__"), strings.HasPrefix(n, "mcp:"):
		return protocol.TurnItemMCPTool
	case n == "bash" || n == "shell" || n == "exec" || n == "command" || n == "commandexecution" || n == "run_command" || n == "shell_command":
		return protocol.TurnItemCommand
	case n == "edit" || n == "write" || n == "multiedit" || n == "notebookedit" || n == "apply_patch" || n == "filechange" || n == "file_edit" || n == "str_replace_editor":
		return protocol.TurnItemFileEdit
	case n == "read" || n == "view" || n == "file_read" || n == "read_file":
		return protocol.TurnItemFileRead
	case n == "grep" || n == "glob" || n == "find" || n == "search" || n == "ls" || n == "list_dir":
		return protocol.TurnItemSearch
	case n == "websearch" || n == "web_search" || n == "webfetch" || n == "web_fetch":
		return protocol.TurnItemWebSearch
	case n == "task" || n == "agent" || n == "subagent":
		return protocol.TurnItemSubagent
	default:
		return protocol.TurnItemToolCall
	}
}

// truncatePreview trims long tool inputs/outputs for render-only summaries.
func truncatePreview(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if maxLen <= 0 || len(s) <= maxLen {
		return s
	}
	if maxLen <= 3 {
		return s[:maxLen]
	}
	return s[:maxLen-3] + "..."
}

// extractTouchedPaths pulls common path keys from a JSON tool input object.
func extractTouchedPaths(input map[string]any) []string {
	if len(input) == 0 {
		return nil
	}
	seen := make(map[string]struct{})
	var paths []string
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" {
			return
		}
		if _, ok := seen[v]; ok {
			return
		}
		seen[v] = struct{}{}
		paths = append(paths, v)
	}
	for _, key := range []string{"file_path", "filePath", "path", "target_path", "targetPath", "notebook_path"} {
		if raw, ok := input[key]; ok {
			if s, ok := raw.(string); ok {
				add(s)
			}
		}
	}
	if list, ok := input["paths"].([]any); ok {
		for _, item := range list {
			if s, ok := item.(string); ok {
				add(s)
			}
		}
	}
	return paths
}

// summarizeToolInput extracts a short human-readable summary from tool args.
func summarizeToolInput(toolName string, input map[string]any, rawJSON string) string {
	if len(input) > 0 {
		for _, key := range toolinput.MainKeys {
			if raw, ok := input[key]; ok {
				if s, ok := raw.(string); ok && strings.TrimSpace(s) != "" {
					return truncatePreview(s, 200)
				}
			}
		}
	}
	if rawJSON != "" {
		return truncatePreview(rawJSON, 200)
	}
	return strings.TrimSpace(toolName)
}

// resolveBinary locates a CLI binary without executing it.
func resolveBinary(configured, defaultName string) (string, error) {
	target := strings.TrimSpace(configured)
	if target == "" {
		target = defaultName
	}
	if strings.ContainsRune(target, os.PathSeparator) {
		info, err := os.Stat(target)
		if err != nil {
			return "", fmt.Errorf("%w: %v", ErrNotAvailable, err)
		}
		if info.IsDir() {
			return "", fmt.Errorf("%w: %s is a directory", ErrNotAvailable, target)
		}
		return target, nil
	}
	if path, err := exec.LookPath(target); err == nil {
		return path, nil
	}
	// GUI launches on macOS/Linux often inherit a minimal PATH without user bin dirs.
	for _, candidate := range commonBinaryPaths(target) {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	for _, dir := range filepath.SplitList(enrichedPATH(os.Getenv("PATH"), "")) {
		candidate := filepath.Join(dir, target)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("%w: %s not found in PATH", ErrNotAvailable, target)
}

// ResolveTool locates the command-line tool name, also in the usual install
// directories and the login shell's PATH, which a daemon started by a desktop app
// does not inherit.
func ResolveTool(name string) (string, error) { return resolveBinary("", name) }

// ToolPATH is the process PATH with those directories after it.
func ToolPATH() string { return enrichedPATH(os.Getenv("PATH"), "") }

func commonBinaryPaths(name string) []string {
	var paths []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		paths = append(paths,
			filepath.Join(home, ".local", "bin", name),
			filepath.Join(home, ".npm-global", "bin", name),
		)
		switch name {
		case "claude":
			paths = append(paths, filepath.Join(home, ".claude", "local", name))
		case "codex":
			paths = append(paths, filepath.Join(home, ".codex", "bin", name))
		case "agy":
			paths = append(paths, filepath.Join(home, ".gemini", "antigravity", "bin", name))
		}
	}
	paths = append(paths,
		filepath.Join("/opt/homebrew/bin", name),
		filepath.Join("/usr/local/bin", name),
	)
	return paths
}

// tailBuffer captures the tail of stderr up to maxBytes for diagnostics.
type tailBuffer struct {
	mu       sync.Mutex
	maxBytes int
	buf      []byte
	cut      bool
}

func newTailBuffer(maxBytes int) *tailBuffer {
	if maxBytes <= 0 {
		maxBytes = 8192
	}
	return &tailBuffer{maxBytes: maxBytes}
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if len(b.buf) > b.maxBytes {
		b.buf = append([]byte(nil), b.buf[len(b.buf)-b.maxBytes:]...)
		b.cut = true
	}
	return len(p), nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	text := strings.TrimSpace(string(b.buf))
	if b.cut {
		// The first line, or word of a single line, may begin in the middle of
		// a secret, which can't be recognised in a longer message.
		at := strings.IndexByte(text, '\n')
		if at < 0 {
			at = strings.IndexAny(text, " \t")
		}
		if at < 0 {
			return ""
		}
		text = strings.TrimSpace(text[at:])
	}
	return text
}

func asString(v any) string {
	if v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return t
	case fmt.Stringer:
		return t.String()
	default:
		return fmt.Sprintf("%v", v)
	}
}
