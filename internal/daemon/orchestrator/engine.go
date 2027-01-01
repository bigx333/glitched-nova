package orchestrator

import (
	"cmp"
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/google/uuid"

	"glitched-nova/internal/browsermcp"
	"glitched-nova/internal/daemon/mcp"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/runtime/workspace"
	"glitched-nova/internal/daemon/secrets"
	"glitched-nova/internal/daemon/skills"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/daemon/toolinput"
	"glitched-nova/internal/protocol"
)

// Durable effect kinds persisted in effect_outbox.
const (
	EffectProviderTurnStart     = store.EffectTurnStart
	EffectProviderTurnSteer     = "provider_turn.steer"
	EffectProviderTurnInterrupt = "provider_turn.interrupt"
	EffectCheckpointCapture     = store.EffectCheckpointCapture
	EffectThreadTitleGenerate   = "thread_title.generate"
	EffectAutomationRun         = "automation.run"
)

const (
	defaultEffectPollInterval = 200 * time.Millisecond
	streamMessageFlushPeriod  = 120 * time.Millisecond
	maxToolPreviewBytes       = 4096
	maxAutoTitleLen           = 60
)

// Config configures an Engine instance.
type Config struct {
	Store              *store.Store
	Registry           *provider.Registry
	Git                *git.Runner
	Snapshots          *git.SnapshotManager
	Worktrees          *git.WorktreeManager
	FS                 *workspace.FS
	Drive              *workspace.DriveStore
	Memory             *workspace.MemoryStore
	Skills             *workspace.SkillStore
	Hub                *EventPubSub
	CmdHub             *CommandOutputHub
	KeepAwake          *KeepAwakeController
	EffectPollInterval time.Duration
	Now                func() time.Time
}

// KeyedLock provides a per-key mutex map with reference counting so idle
// thread locks are freed automatically and commands on the same thread never race.
type KeyedLock struct {
	mu    sync.Mutex
	locks map[string]*keyedMutex
}

type keyedMutex struct {
	mu   sync.Mutex
	refs int
}

// NewKeyedLock creates a new KeyedLock.
func NewKeyedLock() *KeyedLock {
	return &KeyedLock{locks: make(map[string]*keyedMutex)}
}

// Lock acquires the exclusive lock for key and returns an unlock function.
func (kl *KeyedLock) Lock(key string) func() {
	kl.mu.Lock()
	km, ok := kl.locks[key]
	if !ok {
		km = &keyedMutex{}
		kl.locks[key] = km
	}
	km.refs++
	kl.mu.Unlock()

	km.mu.Lock()
	return func() {
		km.mu.Unlock()
		kl.mu.Lock()
		km.refs--
		if km.refs <= 0 {
			delete(kl.locks, key)
		}
		kl.mu.Unlock()
	}
}

// Waiting returns how many calls of Lock wait for key. The count is valid while
// the caller holds the key after acquiring it uncontended, as the placement
// tests do.
func (kl *KeyedLock) Waiting(key string) int {
	kl.mu.Lock()
	defer kl.mu.Unlock()
	if km, ok := kl.locks[key]; ok {
		return km.refs - 1
	}
	return 0
}

// TryLock is Lock, but reports false instead of waiting when key is locked.
func (kl *KeyedLock) TryLock(key string) (unlock func(), ok bool) {
	kl.mu.Lock()
	_, busy := kl.locks[key]
	if busy {
		kl.mu.Unlock()
		return nil, false
	}
	km := &keyedMutex{refs: 1}
	km.mu.Lock()
	kl.locks[key] = km
	kl.mu.Unlock()
	return func() {
		km.mu.Unlock()
		kl.mu.Lock()
		km.refs--
		if km.refs <= 0 {
			delete(kl.locks, key)
		}
		kl.mu.Unlock()
	}, true
}

// Engine owns per-thread serialized command execution, atomic EventSink commits,
// durable EffectWorker lanes, provider session lifecycles, crash recovery, and
// realtime publication to EventPubSub and CommandOutputHub.
type Engine struct {
	store      *store.Store
	registry   *provider.Registry
	limitWake  chan struct{} // See continueAtLimitResets.
	limitGrace atomic.Int64
	cutOff     []protocol.Run // Those that went on soon when the daemon started.
	git        *git.Runner
	snapshots  *git.SnapshotManager
	worktrees  *git.WorktreeManager
	fs         *workspace.FS
	drive      *workspace.VersionedDrive
	driveLocks *KeyedLock
	memory     *workspace.MemoryStore
	skills     *workspace.SkillStore

	poolRouterMu sync.RWMutex
	poolRouter   AccountPoolRouter

	extraRedactions atomic.Pointer[func() map[string]string] // SetExtraRedactions
	shutdownFailed  atomic.Bool
	unstoredEnds    sync.Map                                 // By thread ID, see untilStored.
	unstoredMu      sync.Mutex
	unstored        map[string][]protocol.Message // By run ID: texts that are only here, see storeText.
	secretAnswers   sync.Map                                 // thread ID to a map[string]string that nobody changes, see hideAnswers
	onTurnFiles     atomic.Pointer[func(dir string)]         // SetOnTurnFiles
	hubSettings     atomic.Pointer[func(ctx context.Context, driverID, model string) provider.AgentSettings]
	hubChoices      atomic.Pointer[func(own protocol.AppPreferences) protocol.AppPreferences]

	hub       *EventPubSub
	cmdHub    *CommandOutputHub
	keepAwake *KeepAwakeController
	vault     *secrets.Vault
	nowFn     func() time.Time // Config.Now. Not to be set later, also not in tests: loops read it.
	// followUpWindow bounds the wait for a provider's follow-up turn.
	followUpWindow time.Duration
	// workLimit is backgroundWorkLimit, except in tests.
	workLimit  time.Duration
	beforeHold func() // Tests only.
	// atStart runs at each step of a run's start, without a lock. Tests only.
	atStart func(step, runID string)
	// beforeTurnSent runs between the begin of a turn and its message to the agent. Tests only.
	beforeTurnSent func(as *activeSession)
	// afterTurnEndSeen runs once the pump has seen which turn a result ends. Tests only.
	afterTurnEndSeen func()
	// carriedRuns has, by thread, the runs that ended because another one
	// began, until that one is reported.
	carriedRuns map[string][]string
	carriedMu   sync.Mutex
	// turnStartWatch bounds how long a provider turn start may wait for
	// its first output, see armProviderTurnLocked.
	turnStartWatch time.Duration
	// beforeFollowUpReopen, when set (tests only), runs between writing a
	// reopened follow-up's message and claiming the run.
	beforeFollowUpReopen func()
	// lastTextLimit bounds the write of a session's text when it is removed.
	lastTextLimit time.Duration
	// settleLimit bounds how long an interrupt-and-resend waits for the
	// provider to end the interrupted turn before tearing the session down.
	settleLimit time.Duration
	// beforeTextWrite, when set (tests only), runs between reading the
	// text of a session's reply and storing it.
	beforeTextWrite func()
	// beforeFollowUpFinishSet, when set (tests only), runs after a settle
	// armed a follow-up and before it attaches the run's finish.
	beforeFollowUpFinishSet func()

	// beforeLateSuggestionSet, when set (tests only), runs just before a
	// provider's prompt suggestion is stored.
	beforeLateSuggestionSet func()
	// afterRunFinish, when set (tests only), runs once a settled run's end
	// work, including its queue drain, is done.
	afterRunFinish func()

	// Unsupported-steer fallback seams; tests swap them to inject failures.
	enqueueMessage       func(context.Context, protocol.QueuedMessage) (protocol.QueuedMessage, error)
	enqueueMessageForRun func(context.Context, protocol.QueuedMessage, string) (protocol.QueuedMessage, error)
	steerEnqueueBackoff  time.Duration
	// interruptSteerSend delivers a taken-back steer for InterruptSteer;
	// tests swap it to inject failures. Nil means sendWithoutUserMessage.
	interruptSteerSend func(ctx context.Context, threadID, text string, attachmentIDs []string) (protocol.MessageSendResult, error)

	threadLocks  *KeyedLock
	deleting     sync.Map   // Thread IDs, from the check for rollback copies through deletion. True once they start nothing more.
	commandLocks *KeyedLock // by command ID, for calls that create a thread

	folderUse folderUse

	sessionsMu sync.Mutex
	sessions   map[string]*activeSession
	starting   map[string]int            // Sessions that are starting, by provider.
	updating   map[string]chan time.Time // Closed when the provider's program is replaced.
	waitUpdate map[string]int            // Starts that wait for that, by thread.

	// Messages that the user is asked about, see ask_to_send.go.
	asksMu       sync.Mutex
	asks         []*askToSend
	answeredAsks []*askToSend

	restedMu sync.Mutex
	rested   map[string]restedSession // by thread, see rest.go

	defaultAccessMu sync.RWMutex // Order inherited access changes with plan delivery.
	turnModes       sync.Map     // Run ID to its *provider.SessionAccess, until it ends.

	stopEpochsMu sync.Mutex
	stopEpochs   map[string]uint64
	stoppedRuns  map[string]string // The run of each thread that was last stopped.
	turnEpochs   map[string]uint64 // The stop count of each thread as its last turn began.
	askedNow     sync.Map          // Thread ID to askedNow.

	staleSessionsMu sync.Mutex
	staleSessions   map[string]map[string]bool

	lanesMu    sync.Mutex
	lanes      map[string]chan struct{}
	workersCtx context.Context
	workersCan context.CancelFunc
	workersWG  workers
	started    atomic.Bool
	closed     atomic.Bool
	forGood    atomic.Bool // No start follows that could go on with the runs.
	closing    chan struct{} // Closed with closed.

	pollInterval time.Duration

	// Optional hooks invoked when a thread run reaches a terminal state or stops.
	onThreadRunEndMu    sync.RWMutex
	onThreadRunEnd      func(threadID string, status protocol.RunStatus, errMsg string)
	onThreadRunEndHooks []func(threadID, runID string, status protocol.RunStatus, errMsg string)
	onHint atomic.Pointer[func(protocol.HintEvent)]
	onThreadStopHooks   []func(threadID string) string

	// Automatic idle compaction before prompt cache expiry.
	idleCompactEnabled atomic.Bool
	compactCheck       chan string
	compactRescan      chan struct{}
	compactDueCh       chan compactDue
	compactClock       <-chan time.Time // in tests, instead of every compactClockCheck
	compactDone        chan string
	compactMu          sync.Mutex
	activeCompactions  map[string]*activeIdleCompaction
	silentCompactedRun map[string]string

	// Optional automatic crew-completion reactor attached via EnableCaptainReactor.
	captainReactorMu sync.Mutex
	captainReactor   *CaptainReactor

	// Optional override for mid-thread provider-switch context handoff synthesis.
	handoffCfgMu sync.RWMutex
	handoffCfg   HandoffConfig

	// Ephemeral in-memory prompt prediction state (never persisted to SQLite).
	promptSuggestionsEnabled atomic.Bool
	promptSugFallbackSeq     atomic.Uint64
	promptSugMu              sync.Mutex
	promptSugSwitch sync.Mutex // one promptSuggestionsSwitched at a time
	promptSugOrder           *list.List
	promptSugByThread        map[string]*list.Element
	promptSugFallbacks       map[string]*promptSugFallback
	promptSugEpochs          map[string]uint64 // raised by outdatePromptSuggestions

	// steerMsgs maps a user steer still waiting for the provider to its user
	// message; see steer_pending.go.
	steerMsgMu sync.Mutex
	steerMsgs  map[string]steerMessage

	// Answers to cards, see card_answers.go.
	answerSteers       sync.Map // Steers that carry one, until the provider takes them.

	// Crew news, see crew_news.go.
	toldNews     sync.Map // IDs of unread news that was signalled: whom to, or "" if it has to be again.
	newsRuns     sync.Map // Runs with news, until the provider has it: their IDs.
	steeredNews  sync.Map // Steers with news, until the provider has it: their IDs.
	newsWaits    sync.Map // By thread, what its running crew_wait asks (protocol.CrewNewsParams).
	finalReports sync.Map // By thread, the run it last reported as final in, and to whom. A later steer ends it.
	turnEnds     sync.Map // By thread, how many of its turns are at their end (*atomic.Int32), see endTurn.
	answerCollectGrace time.Duration
}

// activeSession tracks a live provider subprocess session attached to one thread.
type activeSession struct {
	mu       sync.Mutex
	accessMu sync.Mutex // Serializes mode requests and answers that end plan mode.

	promptSugEpoch    uint64 // of the thread, as the session began
	givenPlan         string // The request of the last plan that the agent took with a picked access.
	threadID          string
	providerID        string
	modelID           string
	effort            protocol.ReasoningEffort
	speed             protocol.ModelSpeed
	access            *provider.SessionAccess
	lowerCancel       context.CancelFunc
	mayHaveFull       bool // provider.SessionRequest.MayHaveFull, as it started
	cwd               string
	folder            string // cwd without links, as its process keeps it.
	providerSessionID string
	mcpConfigHash     string
	skillsRoot        string
	skillsOff []provider.SkillOff
	poolSignature     string
	poolNotices       poolNotices
	hubSignature      string
	session           provider.Session
	ctrl              *provider.TurnControl

	resumedFrom     string
	instructions    map[string]string // Fingerprints of what the session started with.
	resumeConfirmed bool
	// secondResume: the conversation was resumed once more after a failure
	// that didn't say it is gone.
	secondResume bool
	// replaces is the conversation this new one takes the place of, until it
	// has had output. Until then its own ID isn't stored, and the next turn
	// tries the old one first.
	replaces string
	resumeRetried   bool
	resumeRetry     *resumeRetryState
	handoffNeeded   bool
	handoffInjected bool

	// unconfirmedAnswers is the run that began with answers to cards, until
	// the provider says something in it.
	unconfirmedAnswers string
	// unconfirmedOwn are the cards of the agent's own process whose answers it
	// took, until the provider says something in the turn.
	unconfirmedOwn []string
	activeRunID      string
	activeMessageID  string
	activeTurnID     string
	isolatedWorktree bool
	managedSubagent  bool
	runStopEpoch     uint64
	settling         bool
	turnOrdinal     int
	assistantText    strings.Builder
	assistantReason  strings.Builder
	textRedactHeld   string
	reasonRedactHeld string
	thoughts         []protocol.Thought // Of assistantReason.
	textBlockAt      int                // Where in assistantText its last block begins.
	textBlocks       textBlocks
	reasonBlocks     textBlocks
	calls            map[string]callName   // The calls of this process, by the agent's names.
	outputRedactHeld map[string]heldOutput // Command output that may start a secret, by item ID and stream.
	outputShown      map[string]int64      // Bytes of output shown, by item ID.
	lastFlush          time.Time
	unsavedText        bool       // Text came since lastFlush.
	textMu             sync.Mutex // See lockText.
	latestUsage        *protocol.TokenUsage
	latestContext      *protocol.ContextUsage
	hasLastCompactAt   bool
	lastCompactAt      int64
	latestCacheExpires time.Time

	openItems    map[string]*protocol.TurnItem
	openRequests map[string]protocol.RuntimeRequest
	// requestNames has the agent's own ID for each open request, by Nova's.
	// Agents count from the start in every process, so theirs aren't unique.
	requestNames map[string]string
	itemOrdinal  int
	// Steered-reply and interleaved-card tracking; see steer_followup.go and
	// interleave_split.go. splitSteers dedupes steer confirmations.
	// pendingSteerID is the latest steer written into the running turn and not
	// yet answered; pendingSteerSplit is set when any of those is a user steer.
	// activeMsgItems counts turn items opened under activeMessageID.
	// streamingBlock is the provider's name for the block of text or reasoning
	// that came last, until the output after it: a split waits for its end.
	splitBeforeOutput   bool
	answerAt            int  // Where in assistantText the text after the last tool call begins.
	toolSinceText       bool // A tool was called after the text so far.
	streamingBlock      string
	interleavedAt       time.Time
	compaction          compactionNote
	splitSteers         map[string]bool
	notificationSteers  map[string]bool
	pendingSteerID      string
	pendingSteerIDs     []string
	pendingSteerSplit   bool
	pendingSteerBaseMsg string
	lastProviderMsgID   string
	activeMsgItems      int
	lastSettledRunID    string
	limits              sessionLimits
	followUp            *followUpTurn
	reopenBaseUsage     *protocol.TokenUsage
	// turnUnsent is set while the agent hasn't been given the active turn yet.
	// A result that comes then is of an earlier one.
	turnUnsent bool
	// gaveBack is set once the session's turn goes to another one, see noteTaken.
	gaveBackMu sync.Mutex
	gaveBack   bool
	// neverBegan is set if this only stands for a run that ends without a session.
	neverBegan bool
	// inferredSteerRunID is the run in which steers (inferredSteerIDs) were
	// taken as answered only because output came from a later provider
	// message. Run-less output within followUpWindow of lastSettledAt may
	// reopen it.
	inferredSteerRunID string
	inferredSteerIDs   []string
	lastSettledAt      time.Time
	// turnEnded is set once a run of this session has ended, see
	// armProviderTurnLocked.
	turnEnded bool
	// work runs in the background. If some of it ended and the agent may not
	// know yet, it goes on by wakeBy. held is the run held for it, from the end
	// of its turn until its own end is stored, and waiting is the same run while
	// only the work can end it, see background.go. Work from before stoppedAt
	// holds no run. stoppedRunID is the run that was active then.
	work      []provider.BackgroundWork
	wakeBy    time.Time
	held      *waitingRun
	waiting   *waitingRun
	stoppedAt time.Time
	stoppedRunID string
	// stop is the user's: from before it is carried out, any end of the turn is
	// that stop's. See whyTurnEnded.
	stop userStop
	// idleSince is when its last run ended, and toolsSince when its first
	// tool began, see rest.go.
	idleSince  time.Time
	toolsSince time.Time
	// retry is set while the provider doesn't answer and is asked again.
	retry *protocol.ProviderRetry

	// ledgerNotifications marks Captain notification steers while they are
	// in the steer ledger (across turns), so a re-dispatch keeps them internal.
	ledgerNotifications map[string]bool
	// automaticSteers are the steers that weren't the user's.
	automaticSteers map[string]bool

	// pumpDone closes once the session event pump goroutine exits.
	pumpDone chan struct{}
	closed   bool
}

// turnRef is what a session works on: a run, or the follow-up that it awaits.
type turnRef struct {
	runID, turnID string
	followUp      *followUpTurn
}

func (as *activeSession) turnLocked() turnRef {
	return turnRef{as.activeRunID, as.activeTurnID, as.followUp}
}

type resumeRetryState struct {
	payload        turnStartEffectPayload
	assistantMsgID string
	turnID         string
}

// NewEngine constructs an Engine from cfg.
func NewEngine(cfg Config) (*Engine, error) {
	if cfg.Store == nil {
		return nil, errors.New("orchestrator: Store is required")
	}
	if cfg.Hub == nil {
		cfg.Hub = NewEventPubSub(DefaultCoalesceWindow)
	}
	if cfg.CmdHub == nil {
		cfg.CmdHub = NewCommandOutputHub()
	}
	if cfg.KeepAwake == nil {
		cfg.KeepAwake = NewKeepAwakeController(KeepAwakeOptions{})
	}
	if cfg.EffectPollInterval <= 0 {
		cfg.EffectPollInterval = defaultEffectPollInterval
	}
	if cfg.Now == nil {
		cfg.Now = func() time.Time { return time.Now().UTC() }
	}
	if cfg.Registry == nil {
		cfg.Registry = provider.NewDefaultRegistry()
	}

	idleCompact := true
	promptSuggestions := true
	if prefs, err := cfg.Store.GetPreferences(context.Background()); err == nil {
		cfg.KeepAwake.SetEnabled(prefs.KeepAwake)
		idleCompact = prefs.CompactBeforeExpireEnabled()
		promptSuggestions = prefs.PromptSuggestionsEnabled()
	}

	var vault *secrets.Vault
	if dataDir := strings.TrimSpace(cfg.Store.DataDir()); dataDir != "" {
		vault = secrets.New(secrets.Under(dataDir))
		_ = skills.ClearOverlays(dataDir)
	}

	eng := &Engine{
		store:              cfg.Store,
		registry:           cfg.Registry,
		limitWake:          make(chan struct{}, 1),
		git:                cfg.Git,
		snapshots:          cfg.Snapshots,
		worktrees:          cfg.Worktrees,
		fs:                 cfg.FS,
		drive:              workspace.NewVersionedDrive(cfg.Store, cfg.Drive),
		memory:             cfg.Memory,
		skills:             cfg.Skills,
		hub:                cfg.Hub,
		cmdHub:             cfg.CmdHub,
		keepAwake:          cfg.KeepAwake,
		vault:              vault,
		nowFn:              cfg.Now,
		followUpWindow:     defaultFollowUpWindow,
		lastTextLimit:      10 * time.Second,
		settleLimit:        15 * time.Second,
		workLimit:          backgroundWorkLimit,
		answerCollectGrace: defaultAnswerCollectGrace,
		turnStartWatch:     defaultProviderTurnWatchdog,
		threadLocks:        NewKeyedLock(),
		commandLocks:       NewKeyedLock(),
		driveLocks:         NewKeyedLock(),
		sessions:           make(map[string]*activeSession),
		starting:           make(map[string]int),
		updating:           make(map[string]chan time.Time),
		waitUpdate:         make(map[string]int),
		closing:            make(chan struct{}),
		rested:             make(map[string]restedSession),
		staleSessions:      make(map[string]map[string]bool),
		lanes:              make(map[string]chan struct{}),
		pollInterval:       cfg.EffectPollInterval,
		compactCheck:       make(chan string, 64),
		compactRescan:      make(chan struct{}, 1),
		compactDueCh:       make(chan compactDue, 64),
		compactDone:        make(chan string, 64),
		activeCompactions:  make(map[string]*activeIdleCompaction),
		silentCompactedRun: make(map[string]string),
		promptSugOrder:     list.New(),
		promptSugByThread:  make(map[string]*list.Element),
		promptSugFallbacks: make(map[string]*promptSugFallback),
		promptSugEpochs:    make(map[string]uint64),
	}
	eng.limitGrace.Store(int64(limitGrace))
	eng.AddOnThreadRunEnd(eng.subagentRunEnded)
	eng.enqueueMessage = cfg.Store.EnqueueMessage
	eng.enqueueMessageForRun = cfg.Store.EnqueueMessageForRun
	eng.steerEnqueueBackoff = 50 * time.Millisecond
	eng.idleCompactEnabled.Store(idleCompact)
	eng.promptSuggestionsEnabled.Store(promptSuggestions)
	return eng, nil
}

// Hub returns the Engine's EventPubSub.
func (e *Engine) Hub() *EventPubSub { return e.hub }

// CommandOutputHub returns the Engine's CommandOutputHub.
func (e *Engine) CommandOutputHub() *CommandOutputHub { return e.cmdHub }

// Vault returns the Engine's per-thread secrets vault, or nil when Store has no DataDir.
func (e *Engine) Vault() *secrets.Vault { return e.vault }

// DeleteThreadSecrets permanently deletes any stored secrets for threadID.
func (e *Engine) DeleteThreadSecrets(threadID string) {
	if e.vault == nil || strings.TrimSpace(threadID) == "" {
		return
	}
	_ = e.vault.Delete(threadID)
}

// Store returns the Engine's Store.
func (e *Engine) Store() *store.Store { return e.store }

// Registry returns the Engine's provider Registry.
func (e *Engine) Registry() *provider.Registry { return e.registry }

// KeepAwake returns the Engine's KeepAwakeController.
func (e *Engine) KeepAwake() *KeepAwakeController { return e.keepAwake }

// SetKeepAwakeEnabled updates runtime keep-awake enforcement from Preferences.KeepAwake.
func (e *Engine) SetKeepAwakeEnabled(enabled bool) {
	if e.keepAwake != nil {
		e.keepAwake.SetEnabled(enabled)
	}
}

func (e *Engine) syncKeepAwake() {
	if e.keepAwake != nil {
		e.keepAwake.SetActiveRuns(e.ActiveRunCount())
	}
}

// AccountPoolRouter supplies the env and CLI args that route one provider
// session through the account pool. signature changes whenever that routing
// does, so a live session restarts when its routing goes stale. pool tells the pool that
// it uses apart from others, and is empty if it uses none.
type AccountPoolRouter interface {
	SessionRouting(ctx context.Context, providerID, threadID string) (env map[string]string, extraArgs []string, signature, pool string)
	// WaitForAccounts returns once a session can start, or with why it can't.
	WaitForAccounts(ctx context.Context, adapter provider.ProviderAdapter, threadID string) error
}

// SetAccountPoolRouter installs r; nil turns pool routing off.
func (e *Engine) SetAccountPoolRouter(r AccountPoolRouter) {
	e.poolRouterMu.Lock()
	e.poolRouter = r
	e.poolRouterMu.Unlock()
}

// SetHubSettings has ask tell what the user chose on the hub, on a sandbox of it,
// for an agent of driverID that runs model.
// Every turn and compaction asks, so it must not take long.
func (e *Engine) SetHubSettings(ask func(ctx context.Context, driverID, model string) provider.AgentSettings) {
	e.hubSettings.Store(&ask)
}

// SetHubChoices has over put what the user chose on the hub in place of a sandbox's
// own preferences, as last heard.
func (e *Engine) SetHubChoices(over func(own protocol.AppPreferences) protocol.AppPreferences) {
	e.hubChoices.Store(&over)
}

// agentPreferences are the preferences that hold for agents here.
func (e *Engine) agentPreferences(ctx context.Context) protocol.AppPreferences {
	prefs, _ := e.store.GetPreferences(ctx)
	if over := e.hubChoices.Load(); over != nil {
		prefs = (*over)(prefs)
	}
	return prefs
}

// SecretsEver is every secret that a thread here has held, and whether the vault
// could read them all.
func (e *Engine) SecretsEver() (values []string, all bool) {
	all = true
	if e.vault != nil {
		held := e.vault.HeldByAll()
		values, all = slices.Clone(held.Values), held.Complete
	}
	if extra := e.extraRedactions.Load(); extra != nil {
		values = slices.AppendSeq(values, maps.Values((*extra)()))
	}
	return values, all
}

func (e *Engine) askHubSettings(ctx context.Context, adapter provider.ProviderAdapter, model string) provider.AgentSettings {
	if ask := e.hubSettings.Load(); ask != nil {
		return (*ask)(ctx, adapter.DriverID(), model)
	}
	return provider.AgentSettings{}
}

// SetExtraRedactions adds secrets that no thread's vault holds to what is kept
// out of transcripts, events and requests. values is asked each time.
func (e *Engine) SetExtraRedactions(values func() map[string]string) {
	e.extraRedactions.Store(&values)
}

// SetOnTurnFiles sets what runs after a turn in a repository, whose files it may
// have changed. fn must not wait.
func (e *Engine) SetOnTurnFiles(fn func(dir string)) { e.onTurnFiles.Store(&fn) }

// redactValues returns every secret to hide in what threadID says, by name.
func (e *Engine) redactValues(threadID string) map[string]string {
	var vals map[string]string
	if e.vault != nil {
		vals = e.vault.RedactValues(threadID)
	}
	if extra := e.extraRedactions.Load(); extra != nil {
		if more := (*extra)(); len(more) > 0 {
			if vals == nil {
				return more
			}
			maps.Copy(vals, more)
		}
	}
	if answers, ok := e.secretAnswers.Load(threadID); ok {
		if vals == nil {
			vals = make(map[string]string)
		}
		maps.Copy(vals, answers.(map[string]string))
	}
	return vals
}

func (e *Engine) poolRouting(ctx context.Context, providerID, threadID string) (env map[string]string, args []string, signature, pool string) {
	e.poolRouterMu.RLock()
	r := e.poolRouter
	e.poolRouterMu.RUnlock()
	if r == nil {
		return nil, nil, "", ""
	}
	return r.SessionRouting(ctx, providerID, threadID)
}

func (e *Engine) waitForAccounts(ctx context.Context, adapter provider.ProviderAdapter, threadID string) error {
	e.poolRouterMu.RLock()
	r := e.poolRouter
	e.poolRouterMu.RUnlock()
	if r == nil {
		return nil
	}
	return r.WaitForAccounts(ctx, adapter, threadID)
}

func applyPoolRouting(req *provider.SessionRequest, env map[string]string, args []string) {
	if len(env) > 0 && req.Env == nil {
		req.Env = make(map[string]string, len(env))
	}
	for k, v := range env {
		req.Env[k] = v
	}
	req.ExtraArgs = append(req.ExtraArgs, args...)
}

// SetOnThreadRunEnd registers a callback invoked whenever a thread run reaches
// a terminal state (used by Scheduler to update AutomationRun status).
func (e *Engine) SetOnThreadRunEnd(fn func(threadID string, status protocol.RunStatus, errMsg string)) {
	e.onThreadRunEndMu.Lock()
	e.onThreadRunEnd = fn
	e.onThreadRunEndMu.Unlock()
}

// AddOnThreadRunEnd appends an additional callback invoked whenever any thread
// run reaches a terminal state (both settleTurnTerminal and failRunImmediately).
func (e *Engine) AddOnThreadRunEnd(fn func(threadID, runID string, status protocol.RunStatus, errMsg string)) {
	if fn == nil {
		return
	}
	e.onThreadRunEndMu.Lock()
	e.onThreadRunEndHooks = append(e.onThreadRunEndHooks, fn)
	e.onThreadRunEndMu.Unlock()
}

// AddOnThreadStop registers a callback invoked under threadLocks inside
// StopThread. A non-empty returned run ID identifies a preparing automatic run
// that StopThread must atomically invalidate.
func (e *Engine) AddOnThreadStop(fn func(threadID string) string) {
	if fn == nil {
		return
	}
	e.onThreadRunEndMu.Lock()
	e.onThreadStopHooks = append(e.onThreadStopHooks, fn)
	e.onThreadRunEndMu.Unlock()
}

func (e *Engine) notifyThreadStop(threadID string) string {
	e.onThreadRunEndMu.RLock()
	var hooks []func(threadID string) string
	if len(e.onThreadStopHooks) > 0 {
		hooks = make([]func(threadID string) string, len(e.onThreadStopHooks))
		copy(hooks, e.onThreadStopHooks)
	}
	e.onThreadRunEndMu.RUnlock()

	var prepRunID string
	for _, fn := range hooks {
		if id := fn(threadID); id != "" && prepRunID == "" {
			prepRunID = id
		}
	}
	return prepRunID
}

func (e *Engine) notifyThreadRunEnd(threadID, runID string, status protocol.RunStatus, errMsg string) {
	e.turnModes.Delete(runID)
	e.newsRuns.Delete(runID)
	if status == protocol.RunStatusFailed {
		e.wakeAtLimitReset()
	}
	e.onThreadRunEndMu.RLock()
	hook := e.onThreadRunEnd
	var hooks []func(threadID, runID string, status protocol.RunStatus, errMsg string)
	if len(e.onThreadRunEndHooks) > 0 {
		hooks = make([]func(threadID, runID string, status protocol.RunStatus, errMsg string), len(e.onThreadRunEndHooks))
		copy(hooks, e.onThreadRunEndHooks)
	}
	e.onThreadRunEndMu.RUnlock()

	carried := e.carriedBy(threadID)
	if hook != nil {
		hook(threadID, status, errMsg)
	}
	for _, fn := range hooks {
		fn(threadID, runID, status, errMsg)
	}
	if (status == protocol.RunStatusCompleted || status == protocol.RunStatusFailed) && !slices.Contains(carried, runID) {
		e.dropCarried(threadID, carried...) // They are in the report.
	}
}

// ActiveRunCount returns the number of threads with an active in-flight run or
// one held open for work in the background: neither may lose its machine.
func (e *Engine) ActiveRunCount() int {
	e.sessionsMu.Lock()
	defer e.sessionsMu.Unlock()
	count := 0
	for _, s := range e.sessions {
		s.mu.Lock()
		if s.activeRunID != "" || s.held != nil {
			count++
		}
		s.mu.Unlock()
	}
	return count
}

// ActiveRunCountForProvider returns how much of providerID, trimmed and in any
// case, is at work: threads with an active in-flight run, and turns and sessions
// that start. There is no gap between those, but one may count twice meanwhile.
func (e *Engine) ActiveRunCountForProvider(providerID string) int {
	target := strings.TrimSpace(providerID)
	if target == "" {
		return e.ActiveRunCount()
	}
	e.sessionsMu.Lock()
	defer e.sessionsMu.Unlock()
	count := e.starting[strings.ToLower(target)]
	for _, s := range e.sessions {
		s.mu.Lock()
		if (s.activeRunID != "" || s.held != nil) && strings.EqualFold(strings.TrimSpace(s.providerID), target) {
			count++
		}
		s.mu.Unlock()
	}
	return count
}

// ActiveTurnContext returns the run and assistant message IDs of threadID's
// in-flight turn, or empty strings when it has none.
func (e *Engine) ActiveTurnContext(threadID string) (runID, messageID string) {
	e.sessionsMu.Lock()
	as := e.sessions[threadID]
	e.sessionsMu.Unlock()
	if as == nil {
		return "", ""
	}
	as.mu.Lock()
	defer as.mu.Unlock()
	return as.activeRunID, as.activeMessageID
}

// RecoveryReport summarizes actions taken by RecoverOnBoot.
type RecoveryReport struct {
	AbortedRuns     int64
	ClosedJournals  int
	RetiredEffects  int64
	PendingReplayOK int
}

// RecoverOnBoot performs startup crash recovery before HTTP readiness:
//   - Aborts dangling running/starting runs from dead PIDs and resets their threads to idle.
//   - Closes unfinished RunJournal files cleanly (tolerating torn trailing lines).
//   - Retires non-replay_safe outbox effects (e.g. process-bound provider_turn.start).
//   - Leaves replay_safe effects (e.g. checkpoint.capture, thread_title.generate) pending
//     to be resumed once StartEffectWorkers is called after server readiness.
func (e *Engine) RecoverOnBoot(ctx context.Context) (RecoveryReport, error) {
	var report RecoveryReport

	if err := e.store.RecoverAnswers(ctx); err != nil {
		return report, fmt.Errorf("recover card answers: %w", err)
	}

	lost, err := e.store.LostSecrets(ctx)
	if err != nil {
		return report, fmt.Errorf("read lost secret answers: %w", err)
	}
	for _, r := range lost {
		e.closeUnusedAnswer(ctx, r, e.nowFn())
	}

	cut, err := e.store.ThreadsWithRuns(ctx)
	if err != nil {
		return report, fmt.Errorf("find active runs: %w", err)
	}
	// The checkpoint of a turn that was cut off is made like any other, by the lane
	// of its thread, and so before the turn that the thread goes on with. It has the
	// folder as it is by then, also what others changed since the daemon died.
	recovered, aborted, err := e.store.RecoverActiveRuns(ctx, protocol.RunErrorRestarted, func(run protocol.Run, folder string) *store.EffectInput {
		return e.checkpointRequest(checkpointCaptureEffectPayload{ThreadID: run.ThreadID, RunID: run.ID, TurnIndex: run.Ordinal, WorktreePath: folder, Folder: folder}, e.nowFn())
	})
	if err != nil {
		return report, fmt.Errorf("abort active runs: %w", err)
	}
	report.AbortedRuns = aborted
	e.publishStored(recovered)

	// Cancel any pending process-bound runtime requests from dead runs.
	// Persistent clarify ("Needs you") cards survive daemon restarts so the
	// user can still answer later and auto-wake the thread.
	pendingReqs, err := e.store.ListRuntimeRequests(ctx, protocol.RequestListParams{
		Status: protocol.RequestStatusPending,
	})
	if err == nil {
		clarifyThreads := make(map[string]bool)
		for _, r := range pendingReqs {
			was, _ := e.store.RequestAnswerState(ctx, r.ID)
			if r.Kind == protocol.RequestKindClarify && !r.AsksSecret() || was == store.AnswerWithdrawn {
				clarifyThreads[r.ThreadID] = true
				continue
			}
			state := store.AnswerLost
			if r.ToolName == protocol.ToolCrossThreadSend || r.AsksSecret() {
				state = store.AnswerNone
			}
			_ = e.store.DismissRuntimeRequestAs(ctx, r.ID, state)
		}
		for tid := range clarifyThreads {
			_ = e.store.UpdateThreadRuntimeState(ctx, tid, protocol.ThreadStatusWaiting, "", true)
		}
	}
	if err := e.store.ClearLeftAttention(ctx); err != nil {
		return report, fmt.Errorf("clear left attention: %w", err)
	}
	shown, err := e.store.ShowCutOff(ctx)
	if err != nil {
		return report, fmt.Errorf("show the runs that were cut off: %w", err)
	}
	for _, id := range shown {
		if !slices.Contains(cut, id) {
			cut = append(cut, id)
		}
	}
	// An app that has the chat learns by it that its end is new. It comes before the
	// runs are settled: a start that ends in between leaves them for the next to tell of.
	for _, id := range cut {
		e.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, id, protocol.HintScopes{ThreadID: id})
	}
	if e.cutOff, err = e.store.RunsToContinue(ctx); err != nil {
		return report, fmt.Errorf("sort the runs that were cut off: %w", err)
	}

	e.recoverSentAsks(ctx)

	// Scan journals directory and cleanly close unfinished JSONL files.
	if j := e.store.Journal(); j != nil && j.Dir() != "" {
		entries, err := os.ReadDir(j.Dir())
		if err == nil {
			for _, ent := range entries {
				if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".jsonl") {
					continue
				}
				threadID := strings.TrimSuffix(ent.Name(), ".jsonl")
				closed, cerr := j.CloseUnfinished(threadID, "daemon restarted")
				if cerr == nil && closed {
					report.ClosedJournals++
				}
				_ = j.ClearShutdownMarker(threadID)
			}
		}
	}

	// Retire process-bound effects; replay_safe effects stay pending.
	retired, err := e.store.EventSink().RetireProcessBoundEffects(ctx, "process lost on daemon restart")
	if err != nil {
		return report, fmt.Errorf("retire process-bound effects: %w", err)
	}
	report.RetiredEffects = retired

	pending, err := e.store.EventSink().ListOutboxEffects(ctx, "", store.OutboxStatusPending)
	if err == nil {
		for _, ef := range pending {
			if ef.ReplaySafe {
				report.PendingReplayOK++
			}
		}
	}
	ends, err := e.store.UntoldRunEnds(ctx)
	if err != nil {
		return report, err
	}
	for i, run := range ends {
		if run.Status == protocol.RunStatusCompleted && slices.ContainsFunc(ends[i+1:], func(r protocol.Run) bool { return r.ThreadID == run.ThreadID }) {
			e.carryRun(run.ThreadID, run.ID) // The next one's report is about it too.
			continue
		}
		e.EnableCaptainReactor().handleThreadRunEnd(run.ThreadID, run.ID, run.Status, run.Error)
		e.dropCarried(run.ThreadID, e.carriedBy(run.ThreadID)...)
	}
	parents, err := e.store.RecoverSubagentReports(ctx)
	if err != nil {
		return report, err
	}
	for _, parent := range parents {
		e.deliverSubagentReports(ctx, parent)
	}
	return report, nil
}

// StartEffectWorkers activates background outbox processing (should be called
// after the HTTP/WS server is listening and /healthz is ready so replay_safe
// effects resume cleanly without delaying startup).
func (e *Engine) StartEffectWorkers(ctx context.Context) {
	if !e.started.CompareAndSwap(false, true) {
		return
	}
	wctx, cancel := context.WithCancel(ctx)
	e.lanesMu.Lock()
	e.workersCtx = wctx
	e.workersCan = cancel
	e.lanesMu.Unlock()

	e.workersWG.Add(5)
	go e.deliverOwedAnswers(wctx)
	go e.continueAtLimitResets(wctx)
	go e.outboxPoller(wctx)
	go e.restLoop(wctx)
	go e.compactLoop(wctx)
}

// Timers can fire after the last worker exits. Register a firing callback
// under the same lock shutdown takes after closing admission and before Wait.
func (e *Engine) afterFunc(wait time.Duration, fn func()) *time.Timer {
	return time.AfterFunc(wait, func() {
		e.lanesMu.Lock()
		if e.closed.Load() {
			e.lanesMu.Unlock()
			return
		}
		e.workersWG.Add(1)
		e.lanesMu.Unlock()
		defer e.workersWG.Done()
		fn()
	})
}

// Wait returns once the engine writes nothing more. It is for after Shutdown, when
// nobody calls the engine any more.
func (e *Engine) Wait() { e.workersWG.Wait() }

// Shutdown gracefully terminates all active sessions, writes shutdown markers
// to RunJournal, stops EffectWorkers, and closes the realtime hubs.
func (e *Engine) Shutdown(ctx context.Context) error {
	return e.shutdown(ctx, nil)
}

// ShutdownForDeletion also records which turns it interrupted. FinishDeletion has
// to follow.
func (e *Engine) ShutdownForDeletion(ctx context.Context) ([]protocol.Thread, error) {
	e.forGood.Store(true)
	var interrupted []protocol.Thread
	err := e.shutdown(ctx, &interrupted)
	return interrupted, err
}

func (e *Engine) shutdown(ctx context.Context, interrupted *[]protocol.Thread) error {
	if !e.closed.CompareAndSwap(false, true) {
		return nil
	}
	close(e.closing)

	// Stop automatic crew-completion reactor before tearing down sessions/hubs.
	e.captainReactorMu.Lock()
	reactor := e.captainReactor
	e.captainReactorMu.Unlock()
	if reactor != nil {
		reactor.Stop()
	}

	// Cancel background effect workers and any in-flight fallback prompt predictors.
	e.cancelAllPromptSuggestionFallbacks()
	e.lanesMu.Lock()
	cancel := e.workersCan
	e.lanesMu.Unlock()
	if cancel != nil {
		cancel()
	}

	// New sessions and queued starts are now disabled. Remember the work
	// before cancelling it, while the agent still has its live facts.
	var listErr error
	if interrupted != nil {
		var list protocol.ThreadListResult
		list, listErr = e.store.ListThreads(ctx, protocol.ThreadListParams{IncludeArchived: true, IncludeSubagent: true})
		for _, th := range list.Threads {
			if th.AtWork() {
				e.AddLiveFacts(&th)
				*interrupted = append(*interrupted, th)
			}
		}
	}

	// Teardown active provider sessions and write graceful shutdown markers.
	e.sessionsMu.Lock()
	active := make([]*activeSession, 0, len(e.sessions))
	for _, s := range e.sessions {
		active = append(active, s)
	}
	e.sessions = make(map[string]*activeSession)
	e.sessionsMu.Unlock()

	for _, s := range active {
		e.finishFollowUp(s, false)
		if j := e.store.Journal(); j != nil {
			_ = j.WriteShutdownMarker(s.threadID)
		}
		if s.ctrl != nil {
			s.ctrl.Cancel()
		}
		if s.session != nil {
			if err := s.session.Close(); err != nil {
				e.shutdownFailed.Store(true)
			}
		}
	}

	// Wait for effect workers and all session pumps with context bound: one
	// whose session has ended leaves e.sessions before it stores the run's end.
	done := make(chan struct{})
	go func() {
		e.workersWG.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-ctx.Done():
		if interrupted != nil {
			listErr = ctx.Err()
		}
	}

	if j := e.store.Journal(); j != nil {
		_ = j.FlushAll()
	}
	if e.keepAwake != nil {
		e.keepAwake.Close()
	}
	e.hub.Close()
	e.cmdHub.Close()
	if dataDir := strings.TrimSpace(e.store.DataDir()); dataDir != "" {
		_ = skills.ClearOverlays(dataDir)
	}
	return listErr
}

// After shutdown has joined the session pumps, finish their checkpoints. A normal
// restart can replay their checkpoint requests. A deletion cannot.
func (e *Engine) FinishDeletion(ctx context.Context) error {
	e.Wait()
	e.unstoredMu.Lock()
	unsaved := len(e.unstored) != 0
	e.unstoredMu.Unlock()
	if e.shutdownFailed.Load() || unsaved {
		return errEndNotStored()
	}
	if runs, err := e.store.ThreadsWithRuns(ctx); err != nil {
		return err
	} else if len(runs) != 0 {
		return errEndNotStored()
	}
	sink := e.store.EventSink()
	for _, status := range []store.OutboxStatus{store.OutboxStatusClaimed, store.OutboxStatusPending} {
		effects, err := sink.ListOutboxEffects(ctx, "", status)
		if err != nil {
			return err
		}
		for _, ef := range effects {
			if ef.Kind != EffectCheckpointCapture {
				continue
			}
			switch err = e.executeEffect(ctx, ef); err {
			case errNoCheckpoint:
				err = sink.RetireOutboxEffect(ctx, ef.ID)
			case nil:
				err = sink.CompleteOutboxEffect(ctx, ef.ID)
			}
			if err != nil {
				return fmt.Errorf("save final checkpoint: %w", err)
			}
		}
	}
	return nil
}

// --- Post-Commit Hint / Event Recording Helpers ---

// EmitHint persists a lightweight HintEvent to EventSink and broadcasts it to
// EventPubSub AFTER commit so SubscribeEvents(afterSeq) stays race-free.
func (e *Engine) EmitHint(ctx context.Context, table string, op protocol.HintOp, entityID string, scopes protocol.HintScopes) int64 {
	return e.EmitHintEvent(ctx, protocol.HintEvent{Table: table, Op: op, EntityID: entityID, Scopes: scopes})
}

// SetOnHint has fn called with each hint of EmitHint, for a part of the hub that
// follows changes. It must not block.
func (e *Engine) SetOnHint(fn func(protocol.HintEvent)) { e.onHint.Store(&fn) }

// EmitHintEvent is EmitHint for a hint with more to say.
func (e *Engine) EmitHintEvent(ctx context.Context, hint protocol.HintEvent) int64 {
	now, scopes := e.nowFn(), hint.Scopes
	hint.Timestamp = now
	payload, _ := json.Marshal(hint)
	res, err := e.store.EventSink().Commit(ctx, store.CommitRequest{
		ThreadID: scopes.ThreadID,
		Events: []store.EventInput{
			{
				ThreadID:   scopes.ThreadID,
				RunID:      scopes.RunID,
				EventType:  string(protocol.RealtimeHint),
				Payload:    payload,
				OccurredAt: now,
				HostID:     scopes.HostID,
				OfDeletion: hint.Table == protocol.TableThreads && hint.Op == protocol.HintDelete,
			},
		},
	})
	if err == nil && len(res.Events) > 0 {
		hint.Seq = res.Events[0].Seq
	}
	e.hub.PublishHint(hint)
	if fn := e.onHint.Load(); fn != nil {
		(*fn)(hint)
	}
	return hint.Seq
}

// PublishRealtime publishes a pre-built RealtimeEvent (for example, peer host
// hints or deltas fanned in by hosts.Manager) directly onto EventPubSub.
func (e *Engine) PublishRealtime(ev protocol.RealtimeEvent) {
	if e == nil || e.hub == nil {
		return
	}
	e.hub.Publish(ev)
}

// StoredEventToRealtime converts a persisted EventSink row back into a
// protocol.RealtimeEvent for afterSeq replay.
func StoredEventToRealtime(se store.StoredEvent) (protocol.RealtimeEvent, bool) {
	switch protocol.RealtimeEventKind(se.EventType) {
	case protocol.RealtimeHint:
		var h protocol.HintEvent
		if err := json.Unmarshal(se.Payload, &h); err != nil {
			return protocol.RealtimeEvent{}, false
		}
		h.Seq = se.Seq
		if h.Timestamp.IsZero() {
			h.Timestamp = se.OccurredAt
		}
		return protocol.RealtimeEvent{Type: protocol.RealtimeHint, Hint: &h}, true

	case protocol.RealtimeDelta:
		var d protocol.DeltaEvent
		if err := json.Unmarshal(se.Payload, &d); err != nil {
			return protocol.RealtimeEvent{}, false
		}
		d.Seq = se.Seq
		if d.Timestamp.IsZero() {
			d.Timestamp = se.OccurredAt
		}
		return protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &d}, true

	default:
		return protocol.RealtimeEvent{}, false
	}
}

func (e *Engine) commitAndPublish(
	ctx context.Context,
	req store.CommitRequest,
	publishAfter func(events []store.StoredEvent),
) (store.CommitResult, error) {
	var res store.CommitResult
	var err error
	if req.RunUpdate != nil {
		res, err = e.commitRun(ctx, req)
	} else {
		res, err = e.store.EventSink().Commit(ctx, req)
	}
	if err != nil {
		return res, err
	}
	e.publishCommit(req.ThreadID, res, publishAfter)
	return res, nil
}

func (e *Engine) publishCommit(threadID string, res store.CommitResult, publishAfter func([]store.StoredEvent)) {
	if res.Duplicate {
		return
	}
	if publishAfter != nil {
		publishAfter(res.Events)
	}
	if len(res.EffectIDs) > 0 {
		e.wakeLane(threadID)
	}
}

// --- Serialized Per-Thread Orchestration Commands ---

type turnStartEffectPayload struct {
	ThreadID      string   `json:"threadId"`
	RunID         string   `json:"runId"`
	UserMessageID string   `json:"userMessageId"`
	Text          string   `json:"text"`
	AttachmentIDs []string `json:"attachmentIds,omitempty"`
	ProviderID    string   `json:"providerId"`
	ModelID       string   `json:"modelId"`
	Effort        string   `json:"effort,omitempty"`
	Speed         string   `json:"speed,omitempty"`
	Permission    string   `json:"permissionMode,omitempty"`
	RunOrdinal    int      `json:"runOrdinal"`
	Notification  bool     `json:"notification,omitempty"`
	CwdOverride   string   `json:"cwdOverride,omitempty"`
	News          bool     `json:"news,omitempty"`      // Crew news, see carryNews.
	Limited       bool     `json:"limited,omitempty"`   // Permission is less than the thread's.
	Unsent        bool     `json:"unsent,omitempty"`    // Until the agent has taken the turn.
	TakenBy       string   `json:"takenBy,omitempty"`   // The run that is to send this instead.
	InPlaceOf     string   `json:"inPlaceOf,omitempty"` // The run whose content this is again, see neverSent.

	startID int64 // Of the effect.
	// Set as the turn starts, see carryAnswers and carryUnsent.
	carried    string // Answers to cards, and what an earlier run was to send, that go along with Text.
	hasAnswers bool   // Text or carried has any answer.
}

type turnSteerEffectPayload struct {
	ThreadID      string   `json:"threadId"`
	SteerID       string   `json:"steerId"`
	Text          string   `json:"text"`
	AttachmentIDs []string `json:"attachmentIds,omitempty"`
	Notification  bool     `json:"notification,omitempty"`
	StopEpoch     uint64   `json:"stopEpoch,omitempty"` // The thread's stops when it was sent.
	News          bool     `json:"news,omitempty"`      // Crew news, which stays unread until the provider has it.
	// StartedBy tells whose the steer is. Empty is the user's.
	StartedBy protocol.RunStarter `json:"startedBy,omitempty"`
}

type turnInterruptEffectPayload struct {
	ThreadID string `json:"threadId"`
	Teardown bool   `json:"teardown"`
	// StopEpoch is the thread's stop count from this stop on. A turn that
	// began at that count or later came after it.
	StopEpoch uint64 `json:"stopEpoch"`
}

type checkpointCaptureEffectPayload struct {
	ThreadID     string `json:"threadId"`
	RunID        string `json:"runId"`
	TurnIndex    int    `json:"turnIndex"`
	WorktreePath string `json:"worktreePath"`
	// Folder is where WorktreePath led when the agent began to work there.
	Folder string `json:"folder,omitempty"`
}

type titleGenerateEffectPayload struct {
	ThreadID string `json:"threadId"`
	Prompt   string `json:"prompt"`
}

func (e *Engine) threadStopEpoch(threadID string) uint64 {
	e.stopEpochsMu.Lock()
	defer e.stopEpochsMu.Unlock()
	return e.stopEpochs[threadID]
}

// noteTurnBegins returns the thread's stop count and remembers that a turn
// began with it.
func (e *Engine) noteTurnBegins(threadID string) uint64 {
	e.stopEpochsMu.Lock()
	defer e.stopEpochsMu.Unlock()
	if e.turnEpochs == nil {
		e.turnEpochs = make(map[string]uint64)
	}
	e.turnEpochs[threadID] = e.stopEpochs[threadID]
	return e.turnEpochs[threadID]
}

// stillStopped reports whether the thread was stopped after its stop count was
// epoch, and has begun no turn since.
func (e *Engine) stillStopped(threadID string, epoch uint64) bool {
	e.stopEpochsMu.Lock()
	defer e.stopEpochsMu.Unlock()
	now := e.stopEpochs[threadID]
	began, ok := e.turnEpochs[threadID]
	return now != epoch && !(ok && began == now)
}

// noteStoppedRun remembers that runID was stopped, so that it neither begins on
// another session nor takes in messages while it ends.
func (e *Engine) noteStoppedRun(threadID, runID string) {
	if runID == "" {
		return
	}
	e.stopEpochsMu.Lock()
	defer e.stopEpochsMu.Unlock()
	if e.stoppedRuns == nil {
		e.stoppedRuns = make(map[string]string)
	}
	e.stoppedRuns[threadID] = runID
}

func (e *Engine) wasStopped(threadID, runID string) bool {
	e.stopEpochsMu.Lock()
	defer e.stopEpochsMu.Unlock()
	return runID != "" && e.stoppedRuns[threadID] == runID
}

// stoppedTurnEnds reports whether what keeps the thread busy was stopped: its
// run, or the turn that is to follow that for a steer.
func (e *Engine) stoppedTurnEnds(thread protocol.Thread) bool {
	if e.wasStopped(thread.ID, thread.ActiveRunID) {
		return true
	}
	as := e.liveSession(thread.ID)
	if as == nil {
		return false
	}
	as.mu.Lock()
	defer as.mu.Unlock()
	return e.wasStopped(thread.ID, as.activeRunID) || as.followUp != nil && e.wasStopped(thread.ID, as.followUp.runID)
}

// runMayBegin reports whether runID, which has no turn yet, is still what the
// thread works on: neither stopped nor followed by a newer message. The caller
// holds the thread's lock.
func (e *Engine) runMayBegin(ctx context.Context, threadID, runID string) bool {
	th, err := e.store.GetThread(ctx, threadID)
	return err == nil && (th.Subagent == nil || !th.Archived) && th.ActiveRunID == runID && !e.wasStopped(threadID, runID)
}

func (e *Engine) bumpThreadStopEpoch(threadID string) uint64 {
	e.stopEpochsMu.Lock()
	defer e.stopEpochsMu.Unlock()
	if e.stopEpochs == nil {
		e.stopEpochs = make(map[string]uint64)
	}
	e.stopEpochs[threadID]++
	return e.stopEpochs[threadID]
}

// SendMessage validates, commits atomically via EventSink (with optional
// commandID idempotence), and schedules either a fresh turn, an in-flight
// steer, an interrupt-and-send, or a queued follow-up message.
func (e *Engine) SendMessage(ctx context.Context, commandID string, p protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	return e.sendMessageWithExistingUser(ctx, commandID, p, nil)
}

func (e *Engine) sendMessageWithExistingUser(ctx context.Context, commandID string, p protocol.MessageSendParams, existingUserMsg *protocol.Message) (protocol.MessageSendResult, error) {
	if strings.TrimSpace(p.ThreadID) == "" {
		return protocol.MessageSendResult{}, fmt.Errorf("%w: threadId is required", store.ErrInvalidInput)
	}
	if strings.TrimSpace(p.Text) == "" && len(p.AttachmentIDs) == 0 {
		return protocol.MessageSendResult{}, fmt.Errorf("%w: message text or attachment is required", store.ErrInvalidInput)
	}

	unlock := e.threadLocks.Lock(p.ThreadID)
	var as *activeSession
	var change protocol.Thread
	res, err := e.prepareSendLocked(ctx, commandID, p, existingUserMsg, func(th protocol.Thread) {
		as, change = e.session(th.ID), th
	})
	unlock()
	// The queue and command receipt are durable before the old process can
	// exit in response to the change. Stop remains available during the wait.
	if as != nil {
		e.lowerSessionAccess(ctx, as, change)
	}
	return res, err
}

func (e *Engine) sendMessageWithExistingUserLocked(ctx context.Context, commandID string, p protocol.MessageSendParams, existingUserMsg *protocol.Message) (protocol.MessageSendResult, error) {
	return e.prepareSendLocked(ctx, commandID, p, existingUserMsg, nil)
}

func (e *Engine) prepareSendLocked(ctx context.Context, commandID string, p protocol.MessageSendParams, existingUserMsg *protocol.Message, lower func(protocol.Thread)) (_ protocol.MessageSendResult, err error) {
	// A repeat is no new input, so this comes before anything else.
	if rec, err := e.receiptOf(ctx, commandID, p.ThreadID, sendReceiptTypes...); err != nil {
		return protocol.MessageSendResult{}, err
	} else if rec != nil {
		return e.answerSendAgain(ctx, rec, p.Text)
	}
	// Preempt any in-flight silent idle compaction before handling a user message.
	e.preemptIdleCompaction(p.ThreadID)
	e.ClearPromptSuggestion(p.ThreadID)
	e.NotifyThreadChanged(p.ThreadID)

	thread, err := e.store.GetThread(ctx, p.ThreadID)
	if err != nil {
		return protocol.MessageSendResult{}, err
	}

	if thread.Subagent != nil {
		if thread.Subagent.Status == protocol.SubagentStatusDraft {
			return protocol.MessageSendResult{}, fmt.Errorf("%w: start the draft with subagent.start", store.ErrInvalidInput)
		}
		if thread.Subagent.Placement == protocol.SubagentPlacementShared {
			p.PermissionMode = protocol.PermissionPlan
		}
	}
	if p.AfterRun != "" {
		if runs, err := e.store.ListRuns(ctx, thread.ID); err != nil {
			return protocol.MessageSendResult{}, err
		} else if len(runs) == 0 || runs[len(runs)-1].ID != p.AfterRun {
			return protocol.MessageSendResult{}, fmt.Errorf("%w: the chat has gone on since", store.ErrConflict)
		}
	}
	var again *turnStartEffectPayload
	if p.Text == protocol.ContinuePrompt && existingUserMsg == nil {
		if again, existingUserMsg, err = e.neverSent(ctx, thread.ID, cmp.Or(p.Continues, p.AfterRun)); err != nil {
			return protocol.MessageSendResult{}, err
		} else if again != nil {
			if e.threadBusy(thread) {
				return protocol.MessageSendResult{}, fmt.Errorf("%w: thread %s is at work", store.ErrInvalidInput, thread.ID)
			}
			p.Text, p.AttachmentIDs = again.Text, again.AttachmentIDs
		}
	}
	if p.FromQueue != "" {
		_, _, _, _, _, thread = e.resolveThreadExecutionConfigLocked(ctx, thread)
	}
	// Resolve provider/model/effort/permission overrides cleanly.
	prefs, _ := e.store.GetPreferences(ctx)
	providerID := firstNonEmpty(p.ProviderID, thread.ProviderID, prefs.DefaultProviderID, e.defaultProviderID())
	modelID := firstNonEmpty(p.ModelID, e.modelForThread(ctx, thread, prefs, providerID))
	effort, speed := p.Effort, p.Speed
	if p.FromQueue == "" || p.ProviderID == "" { // A queued message has all of them or none.
		if effort == "" {
			effort = thread.Effort
		}
		if effort == "" {
			effort = prefs.DefaultEffort
		}
		if speed == "" {
			speed = thread.Speed
		}
	}
	if p.Continues != "" {
		if err := e.sameAsLimited(ctx, thread, p.Continues, providerID, modelID); err != nil {
			return protocol.MessageSendResult{}, err
		}
	}
	upd := settingsNamedIn(p, providerID, modelID)
	if p.ProviderID != "" || p.ModelID != "" || p.Effort != "" || p.Speed != "" {
		p.ProviderID, p.ModelID, p.Effort, p.Speed = providerID, modelID, effort, speed // For the queue.
	}
	permMode := cmp.Or(thread.PermissionMode, prefs.DefaultPermissions, protocol.PermissionSupervised)
	lowers := p.PermissionMode != "" && p.PermissionMode.AllowsLess(permMode) // It can't raise the thread's.
	if lowers {
		permMode = p.PermissionMode
	}

	if p.FromQueue == "" {
		if lowers { // A thread without an access of its own goes on following the default.
			upd.PermissionMode, upd.KeepLowerAccess = &permMode, true
		}
		thread, permMode = e.storeForTurnLocked(ctx, thread, upd, providerID, modelID, effort, permMode)
	}

	if p.StartedBy != protocol.RunByItself && p.Continues == "" && p.AfterRun == "" && p.FromQueue == "" {
		defer func() {
			if err == nil {
				e.releaseQueue(ctx, p.ThreadID)
			}
		}()
	}

	delivery := strings.ToLower(strings.TrimSpace(p.Delivery))
	if delivery == "" {
		delivery = "auto"
	}
	if existingUserMsg != nil {
		delivery = "interrupt"
	}

	if e.threadBusy(thread) {
		if p.Continues != "" { // The thread has gone on without it.
			return protocol.MessageSendResult{}, fmt.Errorf("%w: thread %s is at work", store.ErrInvalidInput, thread.ID)
		}
		// Managed subagents run atomic turns with durable reports, so busy
		// input queues cleanly instead of steering in-flight or reopening a
		// settled run across a provider follow-up window.
		if thread.Subagent != nil && delivery != "interrupt" {
			delivery = "queue"
		}
		if p.FromQueue != "" && delivery == "steer" && !e.turnHasSettingsOf(thread, p, permMode) {
			delivery = "interrupt" // Send now needs a turn with the message's settings.
		}
		if e.stoppedTurnEnds(thread) {
			// The turn that runs is ending: this message gets one of its own.
			delivery = "interrupt"
		}
		// A message that lowers access always gets its own turn. Even if
		// the agent confirms, a plan answer may raise access before a steer.
		if lowers && p.FromQueue == "" && delivery != "interrupt" {
			if lower != nil {
				lower(thread)
			}
			p.PermissionMode = permMode
			return e.enqueueMessageLocked(ctx, commandID, thread, p)
		}
		enqueue := func() (protocol.MessageSendResult, error) {
			p.PermissionMode = permMode // It gets no more later on.
			return e.enqueueMessageLocked(ctx, commandID, thread, p)
		}
		if e.retryingEnd(thread.ID) || delivery == "interrupt" && e.endingWait(thread.ID) {
			res, err := enqueue()
			if err == nil && delivery == "interrupt" {
				e.sendsNext(thread.ID, res.Queued.ID, e.threadStopEpoch(thread.ID))
			}
			return res, err
		}
		switch delivery {
		case "queue":
			return enqueue()
		case "interrupt":
			if err := e.interruptAndAwaitSettleLocked(ctx, thread); err != nil {
				return protocol.MessageSendResult{}, err
			}
			// Fall through to start a fresh turn.
		default: // "steer" or "auto"
			// Steer if the live session's adapter can take this message; else queue cleanly.
			if e.canSteer(thread.ID, p.AttachmentIDs) {
				return e.steerLocked(ctx, commandID, thread, p)
			}
			return enqueue()
		}
	}

	inPlaceOf := ""
	if again != nil {
		inPlaceOf = again.RunID
		if p.Continues != "" { // By itself, so as it was to be.
			providerID, modelID, effort, speed = again.ProviderID, again.ModelID, protocol.ReasoningEffort(again.Effort), protocol.ModelSpeed(again.Speed)
		}
	}
	if again != nil && existingUserMsg == nil {
		return e.startNotificationTurnAsLocked(ctx, thread, uuid.NewString(), p.Text, p.AttachmentIDs, providerID, modelID, effort, speed, permMode, again.Notification,
			notificationStart{commandID: commandID, continues: p.Continues, startedBy: p.StartedBy, news: again.News, inPlaceOf: inPlaceOf})
	}
	var also []sqlite.Statement
	if existingUserMsg != nil && isAnswer(existingUserMsg.ID) {
		also = append(also, answerSent(thread.ID, existingUserMsg.ID))
	}
	return e.startTurnAsLocked(ctx, commandID, thread, p, providerID, modelID, effort, speed, permMode, existingUserMsg, inPlaceOf, also...)
}

// settingsNamedIn is what p asks to change in its thread, where it runs with modelID
// of providerID.
func settingsNamedIn(p protocol.MessageSendParams, providerID, modelID string) (upd protocol.ThreadUpdateParams) {
	if p.ProviderID != "" || p.ModelID != "" {
		upd.ProviderID, upd.ModelID = &providerID, &modelID // A model is one of its provider's.
	}
	if p.Effort != "" {
		upd.Effort = &p.Effort
	}
	if p.Speed != "" {
		upd.Speed = &p.Speed
	}
	return upd
}

// turnHasSettingsOf reports whether the turn that runs has the settings that
// the queued message p was sent with, if any, and no more than access.
func (e *Engine) turnHasSettingsOf(thread protocol.Thread, p protocol.MessageSendParams, access protocol.PermissionMode) bool {
	plain := p.ProviderID == "" && p.PermissionMode == ""
	as := e.liveSession(thread.ID)
	if as == nil {
		return plain
	}
	begun, _ := e.LivePermissionModes(thread) // Of a turn that may still be starting.
	as.mu.Lock()
	defer as.mu.Unlock()
	state := as.access.State()
	return !state.Stopping && !access.AllowsLess(begun) && (plain || as.activeRunID == thread.ActiveRunID) && // Else it is the session of the turn before.
		!access.AllowsLess(state.Upper) &&
		(p.PermissionMode == "" || state.Limit == access) &&
		(p.ProviderID == "" || as.providerID == p.ProviderID && as.modelID == p.ModelID && as.effort == p.Effort && as.speed == p.Speed)
}

// cappedAccess is mode, or the thread's access if that allows less by now. One
// that Nova doesn't know counts as Plan.
func (e *Engine) cappedAccess(ctx context.Context, threadID string, mode protocol.PermissionMode) protocol.PermissionMode {
	th, err := e.store.GetThread(ctx, threadID)
	if err != nil {
		return mode.OrPlan()
	}
	now := th.PermissionMode
	if now == "" {
		prefs, _ := e.store.GetPreferences(ctx)
		now = cmp.Or(prefs.DefaultPermissions, protocol.PermissionSupervised)
	}
	if mode == "" || now.AllowsLess(mode) {
		mode = now
	}
	return mode.OrPlan()
}

// hasMoreAccess reports whether a session runs with more access than its
// thread has by now. It gets no more messages.
func (e *Engine) hasMoreAccess(as *activeSession) bool {
	state := as.access.State()
	return state.Stopping || e.cappedAccess(context.Background(), as.threadID, state.Upper).AllowsLess(state.Upper)
}

// canSteer reports whether a message can be steered into the thread's live
// session. Capabilities come from the session's provider, which may differ from
// a per-message provider override. Messages with attachments need
// SteerAttachments so they are queued for the next turn rather than steered
// without their images.
func (e *Engine) canSteer(threadID string, attachmentIDs []string) bool {
	e.sessionsMu.Lock()
	as := e.sessions[threadID]
	e.sessionsMu.Unlock()
	if as == nil {
		return false
	}
	as.mu.Lock()
	// Even before the first write returns, only a follow-up can take
	// input once the current turn is ending.
	live := !as.closed && as.session != nil && !as.managedSubagent && !as.endingWaitLocked() && (!as.settling || as.followUp != nil)
	providerID := as.providerID
	as.mu.Unlock()
	if !live || e.retryingEnd(threadID) || e.hasMoreAccess(as) {
		return false
	}
	adapter, err := e.registry.Get(providerID)
	if err != nil || !adapter.Capabilities().SteerInFlight {
		return false
	}
	return len(attachmentIDs) == 0 || adapter.Capabilities().SteerAttachments
}

// queueEnd is the place behind all of a thread's queue as the message is
// stored. The messages before it may have gone, so their number doesn't tell.
const queueEnd = `(SELECT COALESCE(MAX(position), -1) + 1 FROM queued_messages WHERE thread_id = ?)`

// withPosition is qm with the position it was stored at.
func (e *Engine) withPosition(ctx context.Context, qm protocol.QueuedMessage) *protocol.QueuedMessage {
	queue, _ := e.store.ListQueuedMessages(ctx, qm.ThreadID)
	if i := slices.IndexFunc(queue, func(q protocol.QueuedMessage) bool { return q.ID == qm.ID }); i >= 0 {
		qm.Position = queue[i].Position
	}
	return &qm
}

func (e *Engine) enqueueMessageLocked(ctx context.Context, commandID string, thread protocol.Thread, p protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	now := e.nowFn()
	existingQueue, _ := e.store.ListQueuedMessages(ctx, thread.ID)
	if i := slices.IndexFunc(existingQueue, func(qm protocol.QueuedMessage) bool { return qm.ID == p.FromQueue }); i >= 0 {
		return protocol.MessageSendResult{Queued: &existingQueue[i]}, nil // It stays where it is.
	}
	attachments := e.resolveAttachments(ctx, p.AttachmentIDs)
	attJSON, _ := json.Marshal(attachments)

	qm := protocol.QueuedMessage{
		ID:          uuid.NewString(),
		ThreadID:    thread.ID,
		Text:        p.Text,
		Attachments: attachments,
		Mode:        "queue",
		CreatedAt:   now,
	}
	var settingsJSON []byte
	if p.ProviderID != "" || p.PermissionMode != "" {
		qm.Settings = &protocol.QueuedSettings{ProviderID: p.ProviderID, ModelID: p.ModelID, Effort: p.Effort, Speed: p.Speed, PermissionMode: p.PermissionMode}
		settingsJSON, _ = json.Marshal(qm.Settings)
	}

	hint := protocol.HintEvent{
		Table:     protocol.TableQueuedMessages,
		Op:        protocol.HintInsert,
		EntityID:  qm.ID,
		Scopes:    protocol.HintScopes{ProjectID: thread.ProjectID, ThreadID: thread.ID},
		Timestamp: now,
	}
	hintPayload, _ := json.Marshal(hint)

	_, err := e.commitAndPublish(ctx, store.CommitRequest{
		CommandID:   commandID,
		CommandType: "message.queue",
		ThreadID:    thread.ID,
		AcceptedAt:  now,
		ProjectionStatements: []sqlite.Statement{
			{
				SQL: `UPDATE threads SET subagent_report_turns=0 WHERE id=?`, Args: []any{thread.ID},
			},
			{
				SQL: `INSERT INTO queued_messages (id, thread_id, text, attachments_json, mode, position, created_at, settings_json, started_by)
				        VALUES (?, ?, ?, ?, ?, ` + queueEnd + `, ?, ?, ?)`,
				Args: []any{qm.ID, qm.ThreadID, qm.Text, nullableJSON(attJSON), qm.Mode, qm.ThreadID, now.UnixNano(), nullableJSON(settingsJSON), string(p.StartedBy)},
			},
		},
		Events: []store.EventInput{
			{
				ThreadID:   thread.ID,
				EventType:  string(protocol.RealtimeHint),
				Payload:    hintPayload,
				OccurredAt: now,
			},
		},
	}, func(events []store.StoredEvent) {
		if len(events) > 0 {
			hint.Seq = events[0].Seq
		}
		e.hub.PublishHint(hint)
	})
	if err != nil {
		return protocol.MessageSendResult{}, err
	}
	return protocol.MessageSendResult{Queued: e.withPosition(ctx, qm)}, nil
}

func (e *Engine) steerLocked(ctx context.Context, commandID string, thread protocol.Thread, p protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	now := e.nowFn()
	steerID := uuid.NewString()
	msgID := uuid.NewString()
	attachments := e.resolveAttachments(ctx, p.AttachmentIDs)
	attJSON, _ := json.Marshal(attachments)

	userMsg := protocol.Message{
		ID:          msgID,
		ThreadID:    thread.ID,
		RunID:       thread.ActiveRunID,
		Role:        protocol.RoleUser,
		Status:      "complete",
		Text:        p.Text,
		Attachments: attachments,
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	var attIDs []string
	for _, a := range attachments {
		attIDs = append(attIDs, a.ID)
	}
	effectPayload, _ := json.Marshal(turnSteerEffectPayload{
		ThreadID:      thread.ID,
		SteerID:       steerID,
		Text:          p.Text,
		AttachmentIDs: attIDs,
		StopEpoch:     e.threadStopEpoch(thread.ID),
		StartedBy:     p.StartedBy,
	})

	hint := protocol.HintEvent{
		Table:     protocol.TableMessages,
		Op:        protocol.HintInsert,
		EntityID:  userMsg.ID,
		Scopes:    protocol.HintScopes{ProjectID: thread.ProjectID, ThreadID: thread.ID, RunID: thread.ActiveRunID},
		Timestamp: now,
	}
	hintPayload, _ := json.Marshal(hint)

	// Track before commit: the commit schedules the steer, which the provider
	// may confirm before commitAndPublish returns.
	e.trackSteerMessage(steerID, steerMessage{
		threadID:      thread.ID,
		messageID:     userMsg.ID,
		text:          p.Text,
		attachmentIDs: attIDs,
		startedBy:     p.StartedBy,
	})
	commit, err := e.commitAndPublish(ctx, store.CommitRequest{
		CommandID:   commandID,
		CommandType: "message.steer",
		ThreadID:    thread.ID,
		ProjectionStatements: []sqlite.Statement{
			{
				SQL: `INSERT INTO messages (
					id, thread_id, run_id, role, status, text, reasoning, parts_json, attachments_json,
					parent_id, edit_of_message_id, version_group_id, version_index, is_active,
					branch_id, model_id, usage_json, created_at, updated_at
				) VALUES (?, ?, ?, ?, ?, ?, '', NULL, ?, '', '', ?, 1, 1, '', '', NULL, ?, ?)`,
				Args: []any{
					userMsg.ID, userMsg.ThreadID, userMsg.RunID, string(userMsg.Role), userMsg.Status,
					userMsg.Text, nullableJSON(attJSON), userMsg.ID, now.UnixNano(), now.UnixNano(),
				},
			},
			{
				SQL:  `UPDATE threads SET subagent_report_turns=0,last_message_at = ?, updated_at = ? WHERE id = ?`,
				Args: []any{now.UnixNano(), now.UnixNano(), thread.ID},
			},
			dequeue(p),
			joins(p.StartedBy, thread.ActiveRunID),
		},
		Events: []store.EventInput{
			{
				ThreadID:   thread.ID,
				RunID:      thread.ActiveRunID,
				EventType:  string(protocol.RealtimeHint),
				Payload:    hintPayload,
				OccurredAt: now,
			},
		},
		Effects: []store.EffectInput{
			{
				ThreadID:    thread.ID,
				Kind:        EffectProviderTurnSteer,
				Payload:     effectPayload,
				ReplaySafe:  false,
				MaxAttempts: 1,
				AvailableAt: now,
			},
		},
	}, func(events []store.StoredEvent) {
		if len(events) > 0 {
			hint.Seq = events[0].Seq
		}
		e.hub.PublishHint(hint)
	})
	if err != nil || commit.Duplicate {
		// A duplicate commandID schedules no steer, so nothing would clear it.
		e.untrackSteerMessage(steerID)
	}
	if err != nil {
		return protocol.MessageSendResult{}, err
	}
	return protocol.MessageSendResult{Message: &userMsg}, nil
}

func (e *Engine) startTurnLocked(
	ctx context.Context,
	commandID string,
	thread protocol.Thread,
	p protocol.MessageSendParams,
	providerID, modelID string,
	effort protocol.ReasoningEffort,
	speed protocol.ModelSpeed,
	permMode protocol.PermissionMode,
	existingUserMsg *protocol.Message,
	projections ...sqlite.Statement,
) (protocol.MessageSendResult, error) {
	return e.startTurnAsLocked(ctx, commandID, thread, p, providerID, modelID, effort, speed, permMode, existingUserMsg, "", projections...)
}

// startTurnAsLocked is startTurnLocked that can send the content of the run inPlaceOf
// again.
func (e *Engine) startTurnAsLocked(
	ctx context.Context,
	commandID string,
	thread protocol.Thread,
	p protocol.MessageSendParams,
	providerID, modelID string,
	effort protocol.ReasoningEffort,
	speed protocol.ModelSpeed,
	permMode protocol.PermissionMode,
	existingUserMsg *protocol.Message,
	inPlaceOf string,
	projections ...sqlite.Statement,
) (protocol.MessageSendResult, error) {
	if err := e.mayWork(thread.ID); err != nil {
		return protocol.MessageSendResult{}, err
	}
	now := e.nowFn()
	existingRuns, _ := e.store.ListRuns(ctx, thread.ID)
	ordinal := len(existingRuns) + 1

	runID := uuid.NewString()
	var userMsg protocol.Message
	var msgStmt sqlite.Statement
	msgHintOp := protocol.HintInsert
	if existingUserMsg != nil {
		userMsg = *existingUserMsg
		userMsg.RunID = runID
		userMsg.UpdatedAt = now
		msgHintOp = protocol.HintUpdate
		msgStmt = sqlite.Statement{
			SQL:  `UPDATE messages SET run_id = ?, updated_at = ? WHERE id = ?`,
			Args: []any{runID, now.UnixNano(), userMsg.ID},
		}
	} else {
		msgID := uuid.NewString()
		attachments := e.resolveAttachments(ctx, p.AttachmentIDs)
		attJSON, _ := json.Marshal(attachments)
		userMsg = protocol.Message{
			ID:          msgID,
			ThreadID:    thread.ID,
			RunID:       runID,
			Role:        protocol.RoleUser,
			Status:      "complete",
			Text:        p.Text,
			Attachments: attachments,
			ModelID:     modelID,
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		msgStmt = sqlite.Statement{
			SQL: `INSERT INTO messages (
				id, thread_id, run_id, role, status, text, reasoning, parts_json, attachments_json,
				parent_id, edit_of_message_id, version_group_id, version_index, is_active,
				branch_id, model_id, usage_json, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, '', NULL, ?, '', '', ?, 1, 1, '', ?, NULL, ?, ?)`,
			Args: []any{
				userMsg.ID, userMsg.ThreadID, userMsg.RunID, string(userMsg.Role), userMsg.Status,
				userMsg.Text, nullableJSON(attJSON), userMsg.ID, userMsg.ModelID, now.UnixNano(), now.UnixNano(),
			},
		}
	}

	run := protocol.Run{
		ID:         runID,
		ThreadID:   thread.ID,
		Ordinal:    ordinal,
		ProviderID: providerID,
		ModelID:    modelID,
		Status:     protocol.RunStatusStarting,
		StartedAt:  now,
		StartedBy:  p.StartedBy,
		Continues:  p.Continues,
	}

	// The thread's settings aren't among them: they were stored if they were
	// chosen, and the user may have changed them since.
	projections = append(projections, dequeue(p))

	permMode = e.accessForUnsent(ctx, existingRuns, permMode, !isAnswer(userMsg.ID), p.Continues != "")
	e.turnModes.Store(run.ID, provider.NewSessionAccess(permMode, nil))
	startPayload, _ := json.Marshal(turnStartEffectPayload{
		ThreadID:      thread.ID,
		RunID:         run.ID,
		UserMessageID: userMsg.ID,
		Text:          p.Text,
		AttachmentIDs: p.AttachmentIDs,
		ProviderID:    providerID,
		ModelID:       modelID,
		Effort:        string(effort),
		Speed:         string(speed),
		Permission:    string(permMode),
		Limited:       permMode.AllowsLess(e.cappedAccess(ctx, thread.ID, "")),
		RunOrdinal:    ordinal,
		InPlaceOf:     inPlaceOf,
		Unsent:        true,
	})

	effects := []store.EffectInput{
		{
			ThreadID:    thread.ID,
			Kind:        EffectProviderTurnStart,
			Payload:     startPayload,
			ReplaySafe:  false,
			MaxAttempts: 1,
			AvailableAt: now,
		},
	}

	// A thread without a title gets one from its first message, which Nova's own to go
	// on after a restart isn't, at once so that no
	// client shows it without. The effect then has a model write a better one.
	if title := PromptTitle(p.Text); title != "" && p.Text != protocol.ContinuePrompt && untitled(thread) {
		projections = append(projections, sqlite.Statement{
			SQL:  `UPDATE threads SET title = ? WHERE id = ? AND title = ? AND title_custom = 0`,
			Args: []any{title, thread.ID, thread.Title},
		})
		titlePayload, _ := json.Marshal(titleGenerateEffectPayload{
			ThreadID: thread.ID,
			Prompt:   p.Text,
		})
		// First: the turn's own effect takes until its agent has started.
		effects = append([]store.EffectInput{{
			ThreadID:    thread.ID,
			Kind:        EffectThreadTitleGenerate,
			Payload:     titlePayload,
			ReplaySafe:  true,
			MaxAttempts: 3,
			AvailableAt: now,
		}}, effects...)
	}

	msgHint := protocol.HintEvent{
		Table:     protocol.TableMessages,
		Op:        msgHintOp,
		EntityID:  userMsg.ID,
		Scopes:    protocol.HintScopes{ProjectID: thread.ProjectID, ThreadID: thread.ID, RunID: run.ID},
		Timestamp: now,
	}
	threadHint := protocol.HintEvent{
		Table:     protocol.TableThreads,
		Op:        protocol.HintUpdate,
		EntityID:  thread.ID,
		Scopes:    protocol.HintScopes{ProjectID: thread.ProjectID, ThreadID: thread.ID, RunID: run.ID},
		Timestamp: now,
	}
	runDelta := protocol.DeltaEvent{
		Kind:      protocol.DeltaRunStart,
		ThreadID:  thread.ID,
		RunID:     run.ID,
		Timestamp: now,
		RunStart: &protocol.RunStartDelta{
			RunID:              run.ID,
			Ordinal:            run.Ordinal,
			ProviderID:         run.ProviderID,
			ModelID:            run.ModelID,
			LivePermissionMode: permMode,
		},
	}

	msgHintRaw, _ := json.Marshal(msgHint)
	threadHintRaw, _ := json.Marshal(threadHint)
	runDeltaRaw, _ := json.Marshal(runDelta)

	var admit []sqlite.Statement
	if run.Continues != "" {
		admit = []sqlite.Statement{e.store.AdmitContinuation(run.Continues)}
	}
	_, err := e.commitAndPublish(ctx, store.CommitRequest{
		CommandID:   commandID,
		CommandType: "message.send",
		ThreadID:    thread.ID,
		ProjectionStatements: slices.Concat(admit, []sqlite.Statement{
			{
				SQL: `INSERT INTO runs (
					id, thread_id, ordinal, provider_id, provider_session_id, model_id,
					status, error, usage_json, started_at, completed_at, started_by, continues
				) VALUES (?, ?, ?, ?, '', ?, ?, '', NULL, ?, NULL, ?, ?)`,
				Args: []any{
					run.ID, run.ThreadID, run.Ordinal, run.ProviderID, run.ModelID,
					string(run.Status), now.UnixNano(), string(run.StartedBy), run.Continues,
				},
			},
			msgStmt,
			{
				SQL: `UPDATE threads
				        SET status = ?, active_run_id = ?, needs_attention = 0,
				            subagent_report_turns=0, settled = 0, disposition = 'open', snoozed_until = NULL,
				            last_message_at = ?, updated_at = ?
				        WHERE id = ?`,
				Args: []any{
					string(protocol.ThreadStatusWorking), run.ID,
					now.UnixNano(), now.UnixNano(), thread.ID,
				},
			},
		}, projections),
		Events: []store.EventInput{
			{ThreadID: thread.ID, RunID: run.ID, EventType: string(protocol.RealtimeHint), Payload: msgHintRaw, OccurredAt: now},
			{ThreadID: thread.ID, RunID: run.ID, EventType: string(protocol.RealtimeHint), Payload: threadHintRaw, OccurredAt: now},
			{ThreadID: thread.ID, RunID: run.ID, EventType: string(protocol.RealtimeDelta), Payload: runDeltaRaw, OccurredAt: now},
		},
		Effects: effects,
	}, func(events []store.StoredEvent) {
		if len(events) >= 3 {
			msgHint.Seq = events[0].Seq
			threadHint.Seq = events[1].Seq
			runDelta.Seq = events[2].Seq
		}
		e.hub.PublishHint(msgHint)
		e.hub.PublishHint(threadHint)
		e.hub.PublishDelta(runDelta)
	})
	if err != nil {
		return protocol.MessageSendResult{}, err
	}
	return protocol.MessageSendResult{Message: &userMsg, Run: &run}, nil
}

// SteerMessage sends an explicit in-flight steer (or starts a new turn if idle).
func (e *Engine) SteerMessage(ctx context.Context, commandID string, p protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	p.Delivery = "steer"
	return e.SendMessage(ctx, commandID, p)
}

// StopThread interrupts an in-flight turn (Teardown=false -> TurnControl.StopTurn)
// or tears down the whole provider subprocess (Teardown=true -> TurnControl.Cancel).
// Without a teardown, it returns once the agent is told. A teardown also waits
// until the end of the run is stored, or says that it isn't.
//
// A run is ended by whoever has claimed its start: that lane, or the session it
// passes the run on to. A stop only marks it, see store.StopRuns. If nobody has
// claimed the start yet, the stop does, and so ends the run itself.
func (e *Engine) StopThread(ctx context.Context, commandID string, p protocol.ThreadStopParams) (err error) {
	if strings.TrimSpace(p.ThreadID) == "" {
		return fmt.Errorf("%w: threadId is required", store.ErrInvalidInput)
	}
	unlock := e.threadLocks.Lock(p.ThreadID)
	var finish func(context.Context)
	defer func() {
		unlock() // What ends the run may need the lock.
		if finish != nil {
			finish(ctx)
		}
		if err == nil && p.Teardown {
			err = e.awaitStoppedRuns(ctx, p.ThreadID)
		}
	}()

	if rec, err := e.receiptOf(ctx, commandID, p.ThreadID, "thread.stop"); err != nil || rec != nil {
		return err // stopped before; what runs by now came after it
	}

	// Preempt any in-flight silent idle compaction before handling a user message.
	e.preemptIdleCompaction(p.ThreadID)
	e.ClearPromptSuggestion(p.ThreadID)
	e.NotifyThreadChanged(p.ThreadID)

	target, err := e.store.GetThread(ctx, p.ThreadID)
	if err != nil {
		return err
	}
	var backgroundErr error
	if !p.Teardown && (target.Status == protocol.ThreadStatusBackground || target.Status == protocol.ThreadStatusIdle) {
		backgroundErr = e.stopBackground(ctx, p.ThreadID, "")
		if backgroundErr != nil && target.Status == protocol.ThreadStatusIdle {
			return backgroundErr // No turn remains to interrupt.
		}
		// Still interrupt a held turn even if an individual request failed.
	}
	e.withdrawAsksOf(ctx, p.ThreadID, "")
	// After it, as a thread that waits no more may hear from its subagents.
	e.cancelSubagentWake(p.ThreadID)

	// Before all that ends the turn, which may also end by itself meanwhile.
	as := e.session(p.ThreadID)
	unmark := as.markStop(p.Teardown)
	stoppedPrepRunID := e.notifyThreadStop(p.ThreadID)
	if err := ctx.Err(); err != nil {
		unmark()
		return err
	}
	finish = e.stopWait(as)
	if finish != nil {
		// Stop the agent before trying to store the end of the wait.
		e.stopSession(ctx, as, p.Teardown)
	}

	now := e.nowFn()
	payload, _ := json.Marshal(turnInterruptEffectPayload{
		ThreadID:  p.ThreadID,
		Teardown:  p.Teardown,
		StopEpoch: e.threadStopEpoch(p.ThreadID) + 1,
	})

	req := store.CommitRequest{
		CommandID:            commandID,
		CommandType:          "thread.stop",
		ProjectionStatements: append(store.StopRuns(p.ThreadID), store.StopPRAutopilot(p.ThreadID, stoppedPrepRunID, now), store.HoldAnswers(p.ThreadID), pauseEdited(p.ThreadID)),
		ThreadID:             p.ThreadID,
		Effects: []store.EffectInput{
			{
				ThreadID:    p.ThreadID,
				Kind:        EffectProviderTurnInterrupt,
				Payload:     payload,
				ReplaySafe:  false,
				MaxAttempts: 1,
				AvailableAt: now,
			},
		},
	}
	if target.ActiveRunID != "" {
		req.TakeStart = e.unsentEnd(ctx, target)
	}
	res, err := e.commitAndPublish(ctx, req, e.publishStored)
	if err != nil && finish == nil && ctx.Err() != nil {
		// A canceled request never reached the agent.
		unmark()
		return err
	}
	if err == nil && stoppedPrepRunID != "" {
		e.EmitHint(ctx, protocol.TablePRAutopilot, protocol.HintUpdate, p.ThreadID, protocol.HintScopes{ThreadID: p.ThreadID})
	}

	// Advance the stop epoch after stop actions while still holding threadLocks
	// (LIFO before defer unlock) so any turn accepted before or during Stop
	// cannot drain queued input after Stop returns.
	defer e.bumpThreadStopEpoch(p.ThreadID)

	// Execute stop immediately as well so StopTurn is responsive even if an effect
	// lane is waiting on a blocking TurnControl hook.
	e.noteStoppedRun(p.ThreadID, target.ActiveRunID)
	if finish == nil {
		e.stopActiveSessionLocked(ctx, p.ThreadID, p.Teardown)
	}
	if res.TookStart {
		held := finish
		finish = func(ctx context.Context) {
			e.unsentEnded(target, req.TakeStart.Status)
			if held != nil {
				held(ctx)
			}
		}
	}
	if err != nil {
		return err
	}
	return backgroundErr
}

// awaitStoppedRuns waits until the thread has no stopped run whose end isn't stored.
func (e *Engine) awaitStoppedRuns(ctx context.Context, threadID string) error {
	ctx, cancel := context.WithTimeout(ctx, e.lastTextLimit)
	defer cancel()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if left, err := e.store.StoppedRunsLeft(ctx, threadID); err == nil && !left {
			return nil
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			return errEndNotStored()
		}
	}
}

func errEndNotStored() error {
	return protocol.NewRPCError(protocol.ErrCodePrecondition, "the agent was told to stop, but the end of its run isn't saved yet", true)
}

// CreateRuntimeRequest creates a pending clarify/permission/env_request takeover
// card on a thread (for example from the built-in clarify_questions MCP tool),
// marks the thread as waiting/needs-attention, and notifies subscribed UI clients.
func (e *Engine) CreateRuntimeRequest(ctx context.Context, p protocol.RequestCreateParams) (protocol.RuntimeRequest, error) {
	threadID := strings.TrimSpace(p.ThreadID)
	if threadID == "" {
		return protocol.RuntimeRequest{}, fmt.Errorf("%w: threadId is required", store.ErrInvalidInput)
	}
	kind := p.Kind
	if kind == "" {
		kind = protocol.RequestKindClarify
	}
	switch kind {
	case protocol.RequestKindClarify, protocol.RequestKindPermission, protocol.RequestKindEnvRequest:
	default:
		return protocol.RuntimeRequest{}, fmt.Errorf("%w: invalid request kind %q", store.ErrInvalidInput, kind)
	}

	thread, err := e.store.GetThread(ctx, threadID)
	if err != nil {
		return protocol.RuntimeRequest{}, err
	}

	if strings.EqualFold(strings.TrimSpace(p.ToolName), protocol.ToolExitPlan) {
		return protocol.RuntimeRequest{}, fmt.Errorf("%w: only the agent's own tool hands in a plan", store.ErrInvalidInput)
	}

	runID := strings.TrimSpace(p.RunID)
	if runID == "" {
		runID = thread.ActiveRunID
	}
	title := strings.TrimSpace(p.Title)
	if title == "" {
		if kind == protocol.RequestKindClarify {
			title = "Clarification needed"
		} else {
			title = "Action required"
		}
	}

	envFile := strings.TrimSpace(p.EnvFile)
	if envFile == "" && len(p.Payload) > 0 {
		var payloadMeta struct {
			EnvFile      string `json:"envFile"`
			EnvFileSnake string `json:"env_file"`
		}
		if json.Unmarshal(p.Payload, &payloadMeta) == nil {
			envFile = strings.TrimSpace(payloadMeta.EnvFile)
			if envFile == "" {
				envFile = strings.TrimSpace(payloadMeta.EnvFileSnake)
			}
		}
	}

	questions := slices.Clone(p.Questions)
	for i := range questions { // An answer names its question.
		questions[i].ID = cmp.Or(strings.TrimSpace(questions[i].ID), fmt.Sprintf("q-%d", i))
	}
	now := e.nowFn()
	request := protocol.RuntimeRequest{
		ThreadID:    threadID,
		RunID:       runID,
		ToolCallID:  strings.TrimSpace(p.ToolCallID),
		Kind:        kind,
		Status:      protocol.RequestStatusPending,
		Title:       title,
		Description: strings.TrimSpace(p.Description),
		ToolName:    strings.TrimSpace(p.ToolName),
		EnvFile:     envFile,
		Questions:   questions,
		EnvFields:   p.EnvFields,
		CreatedAt:   now,
	}
	if vals := e.redactValues(threadID); len(vals) > 0 {
		request = redactRequest(request, vals)
	}
	answer := store.AnswerNone
	if p.Awaited {
		answer = store.AnswerAwaited
	}
	created, err := e.store.CreateRuntimeRequestAs(ctx, request, answer)
	if err != nil {
		return protocol.RuntimeRequest{}, err
	}
	e.ClearPromptSuggestion(threadID)

	e.EmitHint(ctx, protocol.TableRuntimeRequests, protocol.HintInsert, created.ID, protocol.HintScopes{
		ProjectID: thread.ProjectID,
		ThreadID:  threadID,
		RunID:     runID,
	})
	e.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, threadID, protocol.HintScopes{
		ProjectID: thread.ProjectID,
		ThreadID:  threadID,
	})
	e.hub.PublishDelta(protocol.DeltaEvent{
		Kind:           protocol.DeltaRuntimeRequest,
		ThreadID:       threadID,
		RunID:          runID,
		Timestamp:      now,
		RuntimeRequest: &protocol.RuntimeRequestDelta{Request: created},
	})
	return created, nil
}

// RespondRequest resolves a pending RuntimeRequest (permission, clarify, or
// env_request), persists any submitted env vars, commits via EventSink, and
// dispatches the response to the live provider session.
func (e *Engine) RespondRequest(ctx context.Context, commandID string, p protocol.RequestResolveParams) (protocol.RuntimeRequest, error) {
	req, _, err := e.AnswerRequest(ctx, commandID, p)
	return req, err
}

// AnswerRequest is RespondRequest and also says whether this call answered the
// request. One that isn't open any more, as after a double click or an answer
// from another device, stays as it is.
func (e *Engine) AnswerRequest(ctx context.Context, commandID string, p protocol.RequestResolveParams) (_ protocol.RuntimeRequest, answered bool, _ error) {
	if strings.TrimSpace(p.ID) == "" {
		return protocol.RuntimeRequest{}, false, fmt.Errorf("%w: request id is required", store.ErrInvalidInput)
	}
	if commandID != "" {
		defer e.commandLocks.Lock(commandID)() // An answer on another thread may have the same one.
	}
	existing, unlock, err := e.lockRequest(ctx, p.ID)
	if err != nil {
		return protocol.RuntimeRequest{}, false, err
	}
	defer unlock()
	if p.ThreadID != "" && p.ThreadID != existing.ThreadID {
		return protocol.RuntimeRequest{}, false, fmt.Errorf("%w: request %s is not of thread %s", store.ErrNotFound, p.ID, p.ThreadID)
	}
	command, late := "request.resolve "+existing.ID, false
	if rec, err := e.receiptOf(ctx, commandID, existing.ThreadID, command); err != nil || rec != nil {
		if err == nil && existing.AsksSecret() && !isDismissDecision(p.Resolution.Decision) {
			state, err := e.store.RequestAnswerState(ctx, existing.ID)
			return existing, existing.Status == protocol.RequestStatusResolved && state != store.AnswerLost, err
		}
		return existing, rec != nil, err // This very answer, sent again.
	}
	if existing.Status != protocol.RequestStatusPending {
		if late, err = e.store.TakesLateAnswer(ctx, existing.ID); err != nil || !late || existing.AsksSecret() {
			return existing, false, err
		}
	}
	if err := checkEnv(existing, p.Resolution); err != nil {
		return protocol.RuntimeRequest{}, false, err
	}
	if err := checkPlanAccess(existing, p.Resolution); err != nil {
		return protocol.RuntimeRequest{}, false, err
	}
	if p.Resolution, err = e.checkSendAnswer(existing, p.Resolution); err != nil {
		return protocol.RuntimeRequest{}, false, err
	}

	if existing.OnceOnly && strings.EqualFold(strings.TrimSpace(p.Resolution.Decision), "always") {
		// An older app also offers "Always allow".
		p.Resolution.Decision, p.Resolution.RulePattern = "allow", ""
	}

	thread, _ := e.store.GetThread(ctx, existing.ThreadID)
	p.Resolution.AccessGiven = false // That isn't for the one who answers to say.
	resCopy := existing.Shown(p.Resolution)

	// If env_request provides env values, validate names & optional git-ignored
	// envFile BEFORE marking resolved, and persist into the private 0600 Vault.
	if existing.Kind == protocol.RequestKindEnvRequest {
		resCopy = CredentialsAnswer(existing, p.Resolution)
		if len(p.Resolution.EnvValues) > 0 {
			for k := range p.Resolution.EnvValues {
				if !secrets.ValidEnvName(k) {
					return protocol.RuntimeRequest{}, false, fmt.Errorf("%w: invalid environment variable name", store.ErrInvalidInput)
				}
			}

			var dotenvCwd string
			if existing.EnvFile != "" {
				dotenvCwd = e.resolveThreadCwd(ctx, thread)
				if _, ferr := secrets.EnvFile(dotenvCwd, existing.EnvFile); ferr != nil {
					return protocol.RuntimeRequest{}, false, fmt.Errorf("%w: %v", store.ErrInvalidInput, ferr)
				}
			}

			scope := p.Resolution.EnvScope
			if scope == "" {
				scope = protocol.EnvScopeThread
			}
			scopeID := existing.ThreadID
			if scope == protocol.EnvScopeProject && thread.ProjectID != "" {
				scopeID = thread.ProjectID
			} else if scope == protocol.EnvScopeGlobal {
				scopeID = ""
			}
			if e.vault != nil {
				if verr := e.vault.Put(existing.ThreadID, p.Resolution.EnvValues); verr != nil {
					return protocol.RuntimeRequest{}, false, fmt.Errorf("save thread secrets: %w", verr)
				}
				// Which instructions may go to sandboxes depends on the secrets.
				e.EmitHint(ctx, protocol.TablePreferences, protocol.HintUpdate, "preferences", protocol.HintScopes{})
				if scope == protocol.EnvScopeProject && thread.ProjectID != "" {
					if verr := e.vault.PutProject(thread.ProjectID, p.Resolution.EnvValues); verr != nil {
						return protocol.RuntimeRequest{}, false, fmt.Errorf("save project secrets: %w", verr)
					}
				} else if scope == protocol.EnvScopeGlobal {
					if verr := e.vault.PutGlobal(p.Resolution.EnvValues); verr != nil {
						return protocol.RuntimeRequest{}, false, fmt.Errorf("save global secrets: %w", verr)
					}
				}
			} else {
				for k := range p.Resolution.EnvValues {
					_, _ = e.store.SetEnvVar(ctx, protocol.ProjectEnvSetParams{
						Scope:   scope,
						ScopeID: scopeID,
						Key:     k,
						Value:   p.Resolution.EnvValues[k],
						Secret:  true,
					})
				}
			}

			if existing.EnvFile != "" {
				writtenPath, werr := secrets.WriteDotenvInWorkspace(dotenvCwd, existing.EnvFile, p.Resolution.EnvValues)
				if werr != nil {
					return protocol.RuntimeRequest{}, false, fmt.Errorf("write env file %q: %w", existing.EnvFile, werr)
				}
				resCopy.EnvFilePath = writtenPath
			}

			if e.vault != nil {
				resCopy.EnvScriptPath = e.vault.EnvScriptPath(existing.ThreadID)
				secretFiles := make(map[string]string, len(resCopy.SavedKeys))
				for _, k := range resCopy.SavedKeys {
					if fp := e.vault.FilePath(existing.ThreadID, k); fp != "" {
						secretFiles[k] = fp
					}
				}
				if len(secretFiles) > 0 {
					resCopy.SecretFiles = secretFiles
				}
			}
		}
	}

	answerState, err := e.answerStateFor(ctx, thread, existing)
	if err != nil {
		return protocol.RuntimeRequest{}, false, err
	}
	if existing.EndsPlan() && protocol.Allows(resCopy.Decision) && (late || !e.waitsForPlan(existing)) {
		return existing, false, nil // Nobody would carry it out.
	}
	if resCopy.Access != "" {
		if err := e.canCarryOut(ctx, existing.ThreadID, resCopy.Access); err != nil {
			return protocol.RuntimeRequest{}, false, err
		}
	}
	if late {
		answerState = store.AnswerOwed // The turn that asked is gone.
	}
	now := e.nowFn()
	resJSON, _ := json.Marshal(resCopy)
	newStatus := protocol.RequestStatusResolved
	dec := strings.ToLower(strings.TrimSpace(resCopy.Decision))
	if dec == "later" || dec == "dismiss" || (existing.Kind == protocol.RequestKindClarify && (dec == "cancel" || dec == "deny" || dec == "rejected")) {
		newStatus = protocol.RequestStatusDismissed
	}
	resolved := existing
	resolved.Status = newStatus
	resolved.Resolution = &resCopy
	resolved.ResolvedAt = &now
	var answeredBy protocol.RunStarter // An answer is the user's words. A permission isn't.
	if resolved.Kind == protocol.RequestKindClarify && newStatus == protocol.RequestStatusResolved {
		answeredBy = protocol.RunByUser
	}

	hint := protocol.HintEvent{
		Table:     protocol.TableRuntimeRequests,
		Op:        protocol.HintUpdate,
		EntityID:  resolved.ID,
		Scopes:    protocol.HintScopes{ProjectID: thread.ProjectID, ThreadID: resolved.ThreadID, RunID: resolved.RunID},
		Timestamp: now,
	}
	threadHint := protocol.HintEvent{
		Table:     protocol.TableThreads,
		Op:        protocol.HintUpdate,
		EntityID:  resolved.ThreadID,
		Scopes:    protocol.HintScopes{ProjectID: thread.ProjectID, ThreadID: resolved.ThreadID, RunID: resolved.RunID},
		Timestamp: now,
	}
	delta := protocol.DeltaEvent{
		Kind:           protocol.DeltaRuntimeRequest,
		ThreadID:       resolved.ThreadID,
		RunID:          resolved.RunID,
		Timestamp:      now,
		RuntimeRequest: &protocol.RuntimeRequestDelta{Request: resolved},
	}
	hintRaw, _ := json.Marshal(hint)
	threadHintRaw, _ := json.Marshal(threadHint)
	deltaRaw, _ := json.Marshal(delta)
	own, secret := answerState == store.AnswerSent, existing.AsksSecret() && !isDismissDecision(p.Resolution.Decision)
	if secret {
		answerState = store.AnswerLost
	}
	commit, err := e.commitAndPublish(ctx, store.CommitRequest{
		CommandID:   commandID,
		CommandType: command,
		ThreadID:    resolved.ThreadID,
		ProjectionStatements: []sqlite.Statement{
			store.SetAsideAnswer(resolved.ID),
			store.AnswerProjection(resolved.ID, newStatus, string(resJSON), now, answerState),
			joins(answeredBy, resolved.RunID),
			{
				SQL: `UPDATE threads
				        SET status = CASE
				                WHEN EXISTS (SELECT 1 FROM runtime_requests WHERE thread_id = ? AND status = 'pending' AND id != ?) THEN 'waiting'
				                WHEN active_run_id != '' THEN 'working'
				                ELSE 'idle'
				            END,
				            needs_attention = CASE
				                WHEN EXISTS (SELECT 1 FROM runtime_requests WHERE thread_id = ? AND status = 'pending' AND id != ?) THEN 1
				                ELSE 0
				            END,
				            updated_at = ?
				        WHERE id = ?`,
				Args: []any{resolved.ThreadID, resolved.ID, resolved.ThreadID, resolved.ID, now.UnixNano(), resolved.ThreadID},
			},
		},
		Events: []store.EventInput{
			{ThreadID: resolved.ThreadID, RunID: resolved.RunID, EventType: string(protocol.RealtimeHint), Payload: hintRaw, OccurredAt: now},
			{ThreadID: resolved.ThreadID, RunID: resolved.RunID, EventType: string(protocol.RealtimeHint), Payload: threadHintRaw, OccurredAt: now},
			{ThreadID: resolved.ThreadID, RunID: resolved.RunID, EventType: string(protocol.RealtimeDelta), Payload: deltaRaw, OccurredAt: now},
		},
	}, func(events []store.StoredEvent) {
		if len(events) >= 3 {
			hint.Seq = events[0].Seq
			threadHint.Seq = events[1].Seq
			delta.Seq = events[2].Seq
		}
		e.hub.PublishHint(hint)
		e.hub.PublishHint(threadHint)
		e.hub.PublishDelta(delta)
	})
	if err == nil && commit.Duplicate { // It changed nothing, so nobody may hear of the answer.
		err = fmt.Errorf("%w: command ID was used for another call", store.ErrInvalidInput)
	}
	if err != nil {
		return protocol.RuntimeRequest{}, false, err
	}

	e.answerAsk(resolved, dec == "allow")

	unused := false
	ctx = context.WithoutCancel(ctx) // Nobody else gives the agent the answer.
	if secret {
		e.hideAnswers(existing, p.Resolution)
		// Only the call that asked takes a secret: any other way would store it.
		unused = !own || !e.giveOwnAnswer(ctx, resolved, p.Resolution)
	} else if own {
		as := e.liveSession(resolved.ThreadID)
		took := e.giveOwnAnswer(ctx, resolved, resCopy)
		if as != nil && resCopy.Access != "" {
			as.mu.Lock()
			given := as.givenPlan == resolved.ID
			as.mu.Unlock()
			if given {
				resolved.AccessGiven = resCopy.Access
				if err := e.store.NoteAccessGiven(ctx, resolved.ID); err != nil { // The reply still says it.
					log.Printf("orchestrator: note the access given with plan %s: %v", resolved.ID, err)
				}
			}
		}
		// A permission cannot be delivered later. For example, ACP may
		// have cancelled a stale card with no one-time approval option.
		unused = !took && resolved.Kind == protocol.RequestKindPermission && protocol.Allows(resCopy.Decision)
	}
	if unused {
		resolved = e.closeUnusedAnswer(ctx, resolved, now)
		p.Resolution = *resolved.Resolution
		e.publishRequest(ctx, resolved, protocol.HintUpdate, now)
	}
	// Before the subagents' reports: the user goes first.
	e.cardAnsweredLocked(ctx, resolved)
	switch strings.ToLower(strings.TrimSpace(p.Resolution.Decision)) {
	case "dismiss", "cancel", "deny", "rejected", "later":
		e.scheduleSubagentWake(ctx, resolved.ThreadID)
	default:
		if resolved.Kind != protocol.RequestKindClarify {
			e.scheduleSubagentWake(ctx, resolved.ThreadID)
		}
	}
	return resolved, !unused, nil
}

// lockRequest reads a request under its thread's lock.
func (e *Engine) lockRequest(ctx context.Context, id string) (protocol.RuntimeRequest, func(), error) {
	req, err := e.store.GetRuntimeRequest(ctx, id)
	if err != nil {
		return req, nil, err
	}
	unlock := e.threadLocks.Lock(req.ThreadID)
	if req, err = e.store.GetRuntimeRequest(ctx, id); err != nil {
		unlock()
		return req, nil, err
	}
	return req, unlock, nil
}

// checkEnv refuses an answer without a value for a required field. The request
// then goes on waiting, instead of telling the agent that it was saved. Only an
// answer to a credentials card may have values: that of another card is stored.
func checkEnv(req protocol.RuntimeRequest, res protocol.RuntimeRequestResolution) error {
	if req.Kind != protocol.RequestKindEnvRequest {
		if len(res.EnvValues) > 0 {
			return fmt.Errorf("%w: only a credentials request takes values", store.ErrInvalidInput)
		}
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(res.Decision)) {
	case "deny", "rejected", "cancel", "later", "dismiss":
		return nil
	}
	for _, f := range req.EnvFields {
		if f.Required && strings.TrimSpace(res.EnvValues[f.Key]) == "" {
			return fmt.Errorf("%w: %s needs a value", store.ErrInvalidInput, f.Key)
		}
	}
	return nil
}

// DismissRequest dismisses a pending RuntimeRequest and notifies the provider session.
func (e *Engine) DismissRequest(ctx context.Context, commandID, requestID string) (protocol.RuntimeRequest, error) {
	existing, unlock, err := e.lockRequest(ctx, requestID)
	if err != nil {
		return protocol.RuntimeRequest{}, err
	}
	defer unlock()
	if existing.Status != protocol.RequestStatusPending {
		return existing, nil // answered before
	}

	thread, _ := e.store.GetThread(ctx, existing.ThreadID)
	answerState, err := e.answerStateFor(ctx, thread, existing)
	if err != nil {
		return protocol.RuntimeRequest{}, err
	}
	if err := e.store.DismissRuntimeRequestAs(ctx, requestID, answerState); errors.Is(err, store.ErrNotFound) {
		return e.store.GetRuntimeRequest(ctx, requestID) // Its agent took it back just now.
	} else if err != nil {
		return protocol.RuntimeRequest{}, err
	}
	e.answerAsk(existing, false)
	updated, err := e.store.GetRuntimeRequest(ctx, requestID)
	if err != nil {
		return protocol.RuntimeRequest{}, err
	}
	thread, _ = e.store.GetThread(ctx, updated.ThreadID)
	remaining, rerr := e.store.ListRuntimeRequests(ctx, protocol.RequestListParams{
		ThreadID: updated.ThreadID,
		Status:   protocol.RequestStatusPending,
	})
	if rerr == nil && len(remaining) == 0 {
		nextStatus := protocol.ThreadStatusIdle
		if thread.ActiveRunID != "" || e.hasActiveRun(updated.ThreadID) {
			nextStatus = protocol.ThreadStatusWorking
		}
		// The run may end meanwhile, so this leaves the active run alone.
		_, _ = e.store.WriteTx(ctx, []sqlite.Statement{{
			SQL: `UPDATE threads SET needs_attention = 0, updated_at = ?,
				status = CASE WHEN active_run_id != '' OR ? THEN 'working' ELSE ? END WHERE id = ?`,
			Args: []any{e.nowFn().UnixNano(), nextStatus == protocol.ThreadStatusWorking && thread.ActiveRunID == "", string(e.RestingStatus(updated.ThreadID)), updated.ThreadID},
		}})
		if nextStatus == protocol.ThreadStatusIdle {
			e.scheduleSubagentWake(ctx, updated.ThreadID)
		}
	}
	// After the update above, which would undo the start of a turn.
	e.cardAnsweredLocked(ctx, updated)
	if answerState == store.AnswerSent {
		e.giveOwnAnswer(context.WithoutCancel(ctx), updated, protocol.RuntimeRequestResolution{
			Decision: "deny", // Without a note, which would be the user's words.
		})
	}
	e.EmitHint(ctx, protocol.TableRuntimeRequests, protocol.HintUpdate, updated.ID, protocol.HintScopes{
		ProjectID: thread.ProjectID,
		ThreadID:  updated.ThreadID,
		RunID:     updated.RunID,
	})
	e.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, updated.ThreadID, protocol.HintScopes{
		ProjectID: thread.ProjectID,
		ThreadID:  updated.ThreadID,
		RunID:     updated.RunID,
	})
	e.hub.PublishDelta(protocol.DeltaEvent{
		Kind:           protocol.DeltaRuntimeRequest,
		ThreadID:       updated.ThreadID,
		RunID:          updated.RunID,
		Timestamp:      e.nowFn(),
		RuntimeRequest: &protocol.RuntimeRequestDelta{Request: updated},
	})
	return updated, nil
}

// CompactThread has the thread's agent compact its conversation, and returns
// once it has: the note in the chat says so only then. A message sent
// meanwhile goes first, and calls it off.
func (e *Engine) CompactThread(ctx context.Context, commandID string, p protocol.ThreadCompactParams) error {
	if strings.TrimSpace(p.ThreadID) == "" {
		return fmt.Errorf("%w: threadId is required", store.ErrInvalidInput)
	}
	refuse := func(code protocol.ErrorCode, message string) error { return protocol.NewRPCError(code, message, false) }
	unlock := e.threadLocks.Lock(p.ThreadID)
	defer func() { unlock() }()
	if rec, err := e.receiptOf(ctx, commandID, p.ThreadID, "thread.compact"); err != nil || rec != nil {
		return err
	}
	thread, err := e.store.GetThread(ctx, p.ThreadID)
	if err != nil {
		return err
	}
	if thread.Kind == protocol.ThreadKindSubagent {
		return refuse(protocol.ErrCodeUnsupported, "A subagent's conversation can't be compacted on request.")
	}
	adapter, err := e.registry.Get(thread.ProviderID)
	if err != nil {
		return err
	}
	instructions := strings.TrimSpace(p.Instructions)
	if c, ok := adapter.(provider.Compacter); !ok {
		return refuse(protocol.ErrCodeUnsupported, "This thread's agent can't compact a conversation on request.")
	} else if instructions != "" && !c.CompactSupport().Instructions {
		return refuse(protocol.ErrCodeUnsupported, "This thread's agent takes no instructions for compacting.")
	}
	if thread.ActiveRunID != "" || e.hasActiveRun(thread.ID) || e.followUpPending(thread.ID) {
		return refuse(protocol.ErrCodeConflict, "The agent is still working. Compact the conversation once it is done.")
	}
	sessionID := e.latestProviderSessionID(ctx, thread.ID, thread.ProviderID)
	if sessionID == "" {
		return refuse(protocol.ErrCodeConflict, "There is nothing to compact: the agent has no conversation in this thread that it could go on with.")
	}

	// Preempt any in-flight silent idle compaction, and take its place.
	e.preemptIdleCompaction(p.ThreadID)
	if e.compacting(p.ThreadID) {
		return protocol.NewRPCError(protocol.ErrCodeUnavailable, "The compaction before this one is still being called off. Try again in a moment.", true)
	}
	e.outdatePromptSuggestions(p.ThreadID)
	compactCtx, cancel := context.WithTimeout(ctx, askedCompactionTimeout)
	defer cancel()
	active := &activeIdleCompaction{cancel: cancel, done: make(chan struct{})}
	e.compactMu.Lock()
	e.activeCompactions[thread.ID] = active
	e.compactMu.Unlock()
	ended := sync.OnceFunc(func() {
		e.compactMu.Lock()
		if e.activeCompactions[thread.ID] == active {
			delete(e.activeCompactions, thread.ID)
		}
		e.compactMu.Unlock()
		close(active.done)
		e.NotifyThreadChanged(thread.ID)
	})
	defer ended()
	e.sessionsMu.Lock()
	idle := e.sessions[thread.ID]
	e.sessionsMu.Unlock()
	if idle != nil {
		e.removeSession(ctx, idle)
		// The user asked for it, so whatever runs ends; what they allowed stays.
		e.keepRights(idle)
		if idle.ctrl != nil {
			idle.ctrl.Cancel()
		}
		if idle.session != nil {
			_ = idle.session.Close()
		}
	}
	unlock()
	unlock = func() {}

	out, err := e.compactConversation(compactCtx, adapter, thread, sessionID, thread.ModelID, instructions, true, func() bool { return compactCtx.Err() == nil })
	if compactCtx.Err() != nil {
		if errors.Is(compactCtx.Err(), context.DeadlineExceeded) {
			return refuse(protocol.ErrCodeUnavailable, "The agent didn't finish compacting in time.")
		}
		return refuse(protocol.ErrCodeConflict, "Compacting was called off, as the thread has something else to do.")
	}
	if err != nil {
		return fmt.Errorf("compact the conversation: %w", err)
	}
	if !out.compacted {
		return refuse(protocol.ErrCodeUnavailable, "The agent did not compact the conversation: "+cmp.Or(out.problem, "it gives no reason")+".")
	}
	if last, ok := e.loadIdleCompactLastTurn(ctx, thread); ok {
		e.markSilentCompacted(thread.ID, last.RunID)
	}
	_ = e.store.UpdateThreadCacheExpires(ctx, thread.ID, nil)
	ended()
	unlock = e.threadLocks.Lock(p.ThreadID)
	return e.noteCompaction(ctx, commandID, p, out)
}

// askedCompactionTimeout is the most a compaction may take. Long
// conversations take minutes.
const askedCompactionTimeout = 10 * time.Minute

// noteCompaction puts the note into the chat, with how full the context is
// now, as the agent says.
func (e *Engine) noteCompaction(ctx context.Context, commandID string, p protocol.ThreadCompactParams, out compactOutcome) error {
	thread, err := e.store.GetThread(ctx, p.ThreadID)
	if err != nil {
		return err
	}
	now := e.nowFn()
	msgID := uuid.NewString()
	note := protocol.CompactionText(out.before, out.after, false, p.Instructions)
	partsJSON, _ := json.Marshal([]protocol.ContentPart{{Type: protocol.PartCompact, Text: note}})

	cu := thread.ContextUsage
	if out.context != nil {
		cu = out.context
	}
	if cu == nil {
		cu = &protocol.ContextUsage{LimitTokens: 200000}
	}
	cu.LastCompactedAt = &now
	cuJSON, _ := json.Marshal(cu)

	hint := protocol.HintEvent{
		Table:     protocol.TableMessages,
		Op:        protocol.HintInsert,
		EntityID:  msgID,
		Scopes:    protocol.HintScopes{ProjectID: thread.ProjectID, ThreadID: thread.ID},
		Timestamp: now,
	}
	hintRaw, _ := json.Marshal(hint)
	usageHint := hint // The thread itself has how full the context is.
	usageHint.Table, usageHint.Op, usageHint.EntityID = protocol.TableThreads, protocol.HintUpdate, thread.ID
	usageHintRaw, _ := json.Marshal(usageHint)

	_, err = e.commitAndPublish(ctx, store.CommitRequest{
		CommandID:   commandID,
		CommandType: "thread.compact",
		ThreadID:    thread.ID,
		ProjectionStatements: []sqlite.Statement{
			{
				SQL: `INSERT INTO messages (
					id, thread_id, run_id, role, status, text, reasoning, parts_json, attachments_json,
					parent_id, edit_of_message_id, version_group_id, version_index, is_active,
					branch_id, model_id, usage_json, created_at, updated_at
				) VALUES (?, ?, '', 'system', 'complete', ?, '', ?, NULL, '', '', ?, 1, 1, '', '', NULL, ?, ?)`,
				Args: []any{msgID, thread.ID, note, string(partsJSON), msgID, now.UnixNano(), now.UnixNano()},
			},
			{
				SQL: `UPDATE threads SET context_usage_json = ?, updated_at = ? WHERE id = ?`,
				Args:  []any{string(cuJSON), now.UnixNano(), thread.ID},
			},
		},
		Events: []store.EventInput{
			{ThreadID: thread.ID, EventType: string(protocol.RealtimeHint), Payload: hintRaw, OccurredAt: now},
			{ThreadID: thread.ID, EventType: string(protocol.RealtimeHint), Payload: usageHintRaw, OccurredAt: now},
		},
	}, func(events []store.StoredEvent) {
		if len(events) > 1 {
			hint.Seq, usageHint.Seq = events[0].Seq, events[1].Seq
		}
		e.hub.PublishHint(hint)
		e.hub.PublishHint(usageHint)
	})
	return err
}

// QueueCancel removes a queued follow-up message from a thread.
func (e *Engine) QueueCancel(ctx context.Context, commandID, threadID, itemID string) error {
	unlock := e.threadLocks.Lock(threadID)
	defer unlock()

	if rec, err := e.receiptOf(ctx, commandID, threadID, "message.queueCancel"); err != nil || rec != nil {
		return err
	}
	queue, err := e.store.ListQueuedMessages(ctx, threadID)
	if err != nil {
		return err
	}
	if err := e.store.DeleteQueuedMessage(ctx, threadID, itemID); err != nil {
		return err
	}
	e.EmitHint(ctx, protocol.TableQueuedMessages, protocol.HintDelete, itemID, protocol.HintScopes{ThreadID: threadID})
	if err := e.RecordCommand(ctx, commandID, "message.queueCancel", threadID); err != nil {
		return err
	}
	if slices.ContainsFunc(queue, func(qm protocol.QueuedMessage) bool { return qm.ID == itemID && qm.EditDue }) {
		e.sendAfterEditLocked(context.WithoutCancel(ctx), threadID) // Its edit held up those behind it.
	}
	return nil
}

// QueueSendNow promotes a queued item and dispatches it immediately (interrupting
// or steering if a run is active, or starting a turn if idle).
func (e *Engine) QueueSendNow(ctx context.Context, commandID, threadID, itemID string) (_ protocol.MessageSendResult, err error) {
	defer e.threadLocks.Lock(threadID)()
	defer func() {
		if err == nil {
			e.releaseQueue(context.WithoutCancel(ctx), threadID)
		} else if endNotStored(err) { // It is still in the queue, and the turn was told to stop.
			e.sendsNext(threadID, itemID, e.threadStopEpoch(threadID))
		}
	}()

	if rec, err := e.receiptOf(ctx, commandID, threadID, append([]string{"message.queueSendNow"}, sendReceiptTypes...)...); err != nil || rec != nil {
		if err != nil || rec.CommandType == "message.queueSendNow" {
			return protocol.MessageSendResult{}, err
		}
		return e.answerSendAgain(ctx, rec, "")
	}
	items, err := e.store.ListQueuedMessages(ctx, threadID)
	if err != nil {
		return protocol.MessageSendResult{}, err
	}
	var target *protocol.QueuedMessage
	for i := range items {
		if items[i].ID == itemID {
			target = &items[i]
			break
		}
	}
	if target == nil {
		return protocol.MessageSendResult{}, store.ErrNotFound
	}
	if target.EditID != "" {
		return protocol.MessageSendResult{}, protocol.NewRPCError(protocol.ErrCodeConflict, "This message is being edited. Save or cancel the edit first.", false)
	}
	var attIDs []string
	for _, a := range target.Attachments {
		attIDs = append(attIDs, a.ID)
	}
	thread, err := e.store.GetThread(ctx, threadID)
	if err != nil {
		return protocol.MessageSendResult{}, err
	}
	// Steer the item into the running turn when the provider supports it;
	// interrupting is only the fallback, since it tears the turn down. A turn
	// that was stopped takes nothing more while it ends.
	delivery := "interrupt"
	if e.canSteer(threadID, attIDs) && !e.stoppedTurnEnds(thread) {
		delivery = "steer"
	}
	gone := func() {
		e.EmitHint(ctx, protocol.TableQueuedMessages, protocol.HintDelete, itemID, protocol.HintScopes{ThreadID: threadID})
	}
	p := queuedSendParams(*target, attIDs, delivery)
	if target.Mode != queuedMessageModeSteerRedispatch {
		res, err := e.sendMessageWithExistingUserLocked(context.WithoutCancel(ctx), commandID, p, nil)
		if err == nil && res.Queued == nil {
			gone()
		}
		return res, err
	}
	taken := []sqlite.Statement{dequeue(p)}
	if commandID != "" {
		taken = append(taken, store.ReceiptStatement(commandID, threadID, "message.queueSendNow", e.nowFn()))
	}
	res, err := e.sendWithoutUserMessageLocked(startedFor(ctx, p.StartedBy), threadID, strings.TrimSpace(p.Text), attIDs, delivery, target.Mode, taken...)
	if err == nil {
		gone()
	}
	return res, err
}

// joins has the run that a message goes into count as the user's, if the
// message is.
func joins(by protocol.RunStarter, runID string) sqlite.Statement {
	if by != protocol.RunByUser {
		runID = ""
	}
	return store.RunIsByUser(runID)
}

// dequeue takes p out of the queue, if it is there, along with its sending.
func dequeue(p protocol.MessageSendParams) sqlite.Statement {
	return sqlite.Statement{SQL: `DELETE FROM queued_messages WHERE id = ?`, Args: []any{p.FromQueue}}
}

// queuedSendParams sends qm, which is still in its queue, with its own settings.
func queuedSendParams(qm protocol.QueuedMessage, attachmentIDs []string, delivery string) protocol.MessageSendParams {
	p := protocol.MessageSendParams{ThreadID: qm.ThreadID, Text: qm.Text, AttachmentIDs: attachmentIDs, Delivery: delivery, FromQueue: qm.ID, StartedBy: qm.StartedBy}
	if own := qm.Settings; own != nil {
		p.ProviderID, p.ModelID, p.Effort, p.Speed = own.ProviderID, own.ModelID, own.Effort, own.Speed
		p.PermissionMode = own.PermissionMode
	}
	return p
}

// EditMessage creates a new edited version of a user message and dispatches a turn.
func (e *Engine) EditMessage(ctx context.Context, commandID string, p protocol.MessageEditParams) (protocol.MessageSendResult, error) {
	unlock := e.threadLocks.Lock(p.ThreadID)
	defer unlock() // only once the turn is started, or a repeat could get in between

	if rec, err := e.receiptOf(ctx, commandID, p.ThreadID, append([]string{"message.edit"}, sendReceiptTypes...)...); err != nil {
		return protocol.MessageSendResult{}, err
	} else if rec != nil && rec.CommandType == "message.edit" {
		msg, err := e.store.LastEdit(ctx, p.ThreadID, p.MessageID, rec.AcceptedAt)
		return protocol.MessageSendResult{Message: msg}, err
	} else if rec != nil {
		return e.answerSendAgain(ctx, rec, p.Text)
	}

	original, err := e.store.GetMessage(ctx, p.MessageID)
	if err != nil {
		return protocol.MessageSendResult{}, err
	}
	if original.Role == protocol.RoleUser && strings.TrimSpace(p.Text) == "" && len(original.Attachments) == 0 {
		return protocol.MessageSendResult{}, fmt.Errorf("%w: message text or attachment is required", store.ErrInvalidInput)
	}
	if p.Rollback != nil {
		back := *p.Rollback
		if back.ThreadID = p.ThreadID; original.ThreadID != p.ThreadID || back.State == "" {
			return protocol.MessageSendResult{}, fmt.Errorf("%w: a rollback needs the state of its preview", store.ErrInvalidInput)
		}
		ctx = context.WithoutCancel(ctx) // If the files go back, the agent also gets the text.
		if _, err := e.rollbackLocked(ctx, "", back); err != nil {
			return protocol.MessageSendResult{}, err
		}
	}
	// First, so that the agent can't confirm an answer once its card is open again.
	if thread, err := e.store.GetThread(ctx, p.ThreadID); err != nil {
		return protocol.MessageSendResult{}, err
	} else if original.ThreadID == p.ThreadID && original.Role == protocol.RoleUser && e.threadBusy(thread) && !e.retryingEnd(thread.ID) && !e.endingWait(thread.ID) {
		if err := e.interruptAndAwaitSettleLocked(ctx, thread); err != nil {
			return protocol.MessageSendResult{}, err
		}
	}
	version, err := e.store.EditMessageVersion(ctx, p)
	if err != nil {
		return protocol.MessageSendResult{}, err
	}
	edited := version.Message
	e.EmitHint(ctx, protocol.TableMessages, protocol.HintUpdate, edited.ID, protocol.HintScopes{ThreadID: p.ThreadID})
	e.cardsMoved(ctx, version)

	// Trigger a fresh turn using the edited text if the message was a user prompt.
	if edited.Role == protocol.RoleUser {
		res, err := e.sendMessageWithExistingUserLocked(ctx, commandID, protocol.MessageSendParams{
			ThreadID:      p.ThreadID,
			Text:          p.Text,
			AttachmentIDs: attachmentIDs(edited.Attachments),
			Delivery:      "interrupt",
			StartedBy:     protocol.RunByUser,
		}, &edited)
		if err != nil {
			return protocol.MessageSendResult{Message: &edited}, err
		}
		if res.Message == nil || res.Message.ID != edited.ID {
			res.Message = &edited
		}
		return res, nil
	}
	return protocol.MessageSendResult{Message: &edited}, e.RecordCommand(ctx, commandID, "message.edit", p.ThreadID)
}

// SwitchMessageVersion shows another version of a message and what followed it.
// Not while a turn runs: its answer would end up under the other version.
func (e *Engine) SwitchMessageVersion(ctx context.Context, p protocol.MessageSwitchVersionParams) (protocol.Message, error) {
	unlock := e.threadLocks.Lock(p.ThreadID)
	defer unlock()
	thread, err := e.store.GetThread(ctx, p.ThreadID)
	if err != nil {
		return protocol.Message{}, err
	}
	if e.threadBusy(thread) {
		return protocol.Message{}, protocol.NewRPCError(protocol.ErrCodeConflict, "wait until the agent is done, or stop it, to change the version", false)
	}
	e.preemptIdleCompaction(p.ThreadID)
	msg, err := e.store.SwitchMessageVersion(ctx, p)
	if err != nil {
		return protocol.Message{}, err
	}
	e.EmitHint(ctx, protocol.TableMessages, protocol.HintUpdate, msg.ID, protocol.HintScopes{ThreadID: p.ThreadID})
	e.cardsMoved(ctx, msg)
	return msg.Message, nil
}

// RetryMessage re-runs a previous prompt (or the user prompt preceding an assistant message).
func (e *Engine) RetryMessage(ctx context.Context, commandID string, p protocol.MessageRetryParams) (protocol.MessageSendResult, error) {
	msg, err := e.store.GetMessage(ctx, p.MessageID)
	if err != nil {
		return protocol.MessageSendResult{}, err
	}
	if msg.Role != protocol.RoleUser {
		// The question that this answer was to: the last one before it.
		list, err := e.store.ListMessages(ctx, protocol.MessageListParams{ThreadID: p.ThreadID, BeforeID: msg.ID, Limit: 200})
		if err != nil {
			return protocol.MessageSendResult{}, err
		}
		found := false
		for i := len(list.Messages) - 1; i >= 0 && !found; i-- {
			if list.Messages[i].Role == protocol.RoleUser {
				msg, found = list.Messages[i], true
			}
		}
		if !found {
			return protocol.MessageSendResult{}, fmt.Errorf("%w: no question comes before this answer", store.ErrInvalidInput)
		}
	}
	var again *protocol.Message // One that no agent got goes out as it is, not as another.
	if unsent, err := e.isUnsent(ctx, msg); err != nil {
		return protocol.MessageSendResult{}, err
	} else if unsent && msg.ThreadID == p.ThreadID {
		again = &msg
	}
	return e.sendMessageWithExistingUser(ctx, commandID, protocol.MessageSendParams{
		ThreadID:      p.ThreadID,
		Text:          msg.Text,
		AttachmentIDs: attachmentIDs(msg.Attachments),
		ModelID:       p.ModelID,
		Delivery:      "interrupt",
		StartedBy:     protocol.RunByUser,
	}, again)
}

func attachmentIDs(atts []protocol.Attachment) []string {
	var ids []string
	for _, a := range atts {
		ids = append(ids, a.ID)
	}
	return ids
}

// ForkThread forks a thread (optionally creating a new managed worktree) and
// emits CDC hints for the new thread (and worktree, if created).
func (e *Engine) ForkThread(ctx context.Context, commandID string, p protocol.ThreadForkParams) (protocol.Thread, error) {
	if strings.TrimSpace(p.ThreadID) == "" {
		return protocol.Thread{}, fmt.Errorf("%w: threadId is required", store.ErrInvalidInput)
	}
	unlock := e.threadLocks.Lock(p.ThreadID)
	defer unlock()

	if rec, err := e.receiptOf(ctx, commandID, "", "thread.fork"); err != nil {
		return protocol.Thread{}, err
	} else if rec != nil {
		return e.store.GetThread(ctx, rec.ThreadID)
	}

	// Preempt any in-flight silent idle compaction before handling a user message.
	e.preemptIdleCompaction(p.ThreadID)
	e.NotifyThreadChanged(p.ThreadID)

	// What the agent has said so far goes along.
	e.sessionsMu.Lock()
	as := e.sessions[p.ThreadID]
	e.sessionsMu.Unlock()
	if as != nil {
		e.flushStreamedText(ctx, as, 0)
	}
	if e.retryingEnd(p.ThreadID) || e.textUnstored(p.ThreadID) {
		return protocol.Thread{}, fmt.Errorf("%w: the last reply of this thread isn't saved yet", store.ErrConflict)
	}
	defer e.UseFolders()()
	forked, err := e.store.ForkThread(ctx, p)
	if err != nil {
		return protocol.Thread{}, err
	}
	if err := e.RecordCommand(ctx, commandID, "thread.fork", forked.ID); err != nil {
		return protocol.Thread{}, err
	}
	if p.NewWorktree && e.worktrees != nil && forked.ProjectID != "" {
		if proj, perr := e.store.GetProject(ctx, forked.ProjectID); perr == nil && proj.RootPath != "" {
			if wt, werr := e.worktrees.Ensure(ctx, git.EnsureWorktreeParams{
				RepoPath:   proj.RootPath,
				ProjectID:  proj.ID,
				ThreadID:   forked.ID,
				Name:       forked.Title,
				New:        true,
				BaseBranch: proj.DefaultBranch,
			}); werr == nil {
				savedWT, uerr := e.store.UpsertWorktree(ctx, wt)
				if uerr == nil {
					wt = savedWT
				}
				_ = e.store.UpdateThreadWorktree(ctx, forked.ID, wt.Path, "worktree", wt.Branch)
				forked.WorktreePath = wt.Path
				forked.WorktreeMode = "worktree"
				forked.Branch = wt.Branch
				e.EmitHint(ctx, protocol.TableWorktrees, protocol.HintInsert, wt.ID, protocol.HintScopes{
					ProjectID: forked.ProjectID,
					ThreadID:  forked.ID,
				})
			}
		}
	}
	e.EmitHint(ctx, protocol.TableThreads, protocol.HintInsert, forked.ID, protocol.HintScopes{
		ProjectID:    forked.ProjectID,
		ThreadID:     forked.ID,
		RootThreadID: p.ThreadID,
	})
	return forked, nil
}

// RegenerateTitle recomputes a concise local heuristic title from the thread's
// first user message and persists it.
func (e *Engine) RegenerateTitle(ctx context.Context, threadID string) (protocol.Thread, error) {
	thread, err := e.store.GetThread(ctx, threadID)
	if err != nil {
		return protocol.Thread{}, err
	}
	list, err := e.store.ListMessages(ctx, protocol.MessageListParams{ThreadID: threadID, Limit: 50})
	if err != nil {
		return protocol.Thread{}, err
	}
	var seed string
	for _, m := range list.Messages {
		if m.Role == protocol.RoleUser && strings.TrimSpace(m.Text) != "" && m.Text != protocol.ContinuePrompt {
			seed = m.Text
			break
		}
	}
	if seed == "" {
		seed = thread.Title
	}
	title := GenerateLocalTitle(seed)
	if title == "" {
		title = "New Thread"
	}
	custom := false
	updated, err := e.store.UpdateThread(ctx, protocol.ThreadUpdateParams{
		ID:          threadID,
		Title:       &title,
		TitleCustom: &custom,
	})
	if err != nil {
		return protocol.Thread{}, err
	}
	e.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, updated.ID, protocol.HintScopes{
		ProjectID: updated.ProjectID,
		ThreadID:  updated.ID,
	})
	return updated, nil
}

// SpawnCrewThread creates a crew/subagent child thread under a Captain (or
// parent thread), registers crew membership, and optionally dispatches an
// initial prompt turn.
func (e *Engine) SpawnCrewThread(ctx context.Context, captainID string, p protocol.ThreadCreateParams) (protocol.Thread, error) {
	defer e.UseFolders()()
	captain, err := e.store.GetThread(ctx, captainID)
	if err != nil {
		return protocol.Thread{}, err
	}
	if p.Kind == "" {
		p.Kind = protocol.ThreadKindSubagent
	}
	p.CaptainID = captain.ID
	if p.ParentThreadID == "" {
		p.ParentThreadID = captain.ID
	}
	if p.ProjectID == "" {
		p.ProjectID = captain.ProjectID
	}
	if p.ProviderID == "" {
		p.ProviderID = captain.ProviderID
	}
	if p.ModelID == "" {
		p.ModelID = inheritedModel(captain, p.ProviderID)
	}
	if err := e.CheckThreadModel(ctx, p.ProviderID, p.ModelID); err != nil {
		return protocol.Thread{}, err
	}
	if p.WorktreePath == "" {
		p.WorktreePath = captain.WorktreePath
		p.WorktreeMode = captain.WorktreeMode
	}

	child, err := e.store.CreateThread(ctx, p)
	if err != nil {
		return protocol.Thread{}, err
	}
	e.EmitHint(ctx, protocol.TableThreads, protocol.HintInsert, child.ID, protocol.HintScopes{
		ProjectID:    child.ProjectID,
		ThreadID:     child.ID,
		RootThreadID: captain.ID,
	})

	if strings.TrimSpace(p.InitialPrompt) != "" {
		_, _ = e.SendMessage(ctx, "", protocol.MessageSendParams{
			ThreadID:      child.ID,
			Text:          p.InitialPrompt,
			AttachmentIDs: p.AttachmentIDs,
			StartedBy:     protocol.RunByItself,
		})
	}
	return child, nil
}

// --- EffectWorker Lanes ---

func (e *Engine) wakeLane(threadID string) {
	laneKey := threadID
	if laneKey == "" {
		laneKey = "__global__"
	}

	e.lanesMu.Lock()
	ctx := e.workersCtx
	if ctx == nil || e.closed.Load() {
		e.lanesMu.Unlock()
		return
	}
	ch, ok := e.lanes[laneKey]
	if !ok {
		ch = make(chan struct{}, 1)
		e.lanes[laneKey] = ch
		e.workersWG.Add(1)
		go e.runThreadLane(ctx, threadID, ch)
	}
	e.lanesMu.Unlock()

	select {
	case ch <- struct{}{}:
	default:
	}
}

func (e *Engine) outboxPoller(ctx context.Context) {
	defer e.workersWG.Done()

	// Immediate scan on boot to resume replay_safe effects.
	e.dispatchPendingOutbox(ctx)

	ticker := time.NewTicker(e.pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			e.dispatchPendingOutbox(ctx)
		}
	}
}

func (e *Engine) dispatchPendingOutbox(ctx context.Context) {
	pending, err := e.store.EventSink().ListOutboxEffects(ctx, "", store.OutboxStatusPending)
	if err != nil || len(pending) == 0 {
		return
	}
	now := e.nowFn()
	seen := make(map[string]bool)
	for _, ef := range pending {
		if ef.AvailableAt.After(now) {
			continue
		}
		if seen[ef.ThreadID] {
			continue
		}
		seen[ef.ThreadID] = true
		e.wakeLane(ef.ThreadID)
	}
}

func (e *Engine) runThreadLane(ctx context.Context, threadID string, wake <-chan struct{}) {
	defer e.workersWG.Done()

	for {
		for {
			if ctx.Err() != nil {
				return
			}
			// One at a time: a stop may still take the start behind it.
			effects, err := e.store.EventSink().ClaimOutboxEffects(ctx, threadID, 1, e.nowFn())
			if err != nil || len(effects) == 0 {
				break
			}
			for _, ef := range effects {
				if err := e.executeEffect(ctx, ef); err == errNoCheckpoint {
					_ = e.store.EventSink().RetireOutboxEffect(ctx, ef.ID)
				} else if err != nil {
					backoff := time.Duration(ef.Attempts) * 250 * time.Millisecond
					if backoff < 250*time.Millisecond {
						backoff = 250 * time.Millisecond
					}
					_ = e.store.EventSink().FailOutboxEffect(ctx, ef.ID, err.Error(), backoff)
				} else {
					_ = e.store.EventSink().CompleteOutboxEffect(ctx, ef.ID)
				}
			}
		}

		select {
		case <-ctx.Done():
			return
		case <-wake:
		}
	}
}

func (e *Engine) executeEffect(ctx context.Context, ef store.OutboxEffect) error {
	switch ef.Kind {
	case EffectProviderTurnStart:
		var payload turnStartEffectPayload
		if err := json.Unmarshal(ef.Payload, &payload); err != nil {
			return err
		}
		payload.startID = ef.ID
		err := e.runProviderTurnStart(ctx, payload)
		if err != nil && ctx.Err() == nil { // It isn't tried again.
			e.failRunImmediately(ctx, protocol.Thread{ID: payload.ThreadID}, payload.RunID, "", err.Error())
		}
		return err

	case EffectProviderTurnSteer:
		var payload turnSteerEffectPayload
		if err := json.Unmarshal(ef.Payload, &payload); err != nil {
			return err
		}
		return e.runProviderTurnSteer(ctx, payload)

	case EffectProviderTurnInterrupt:
		var payload turnInterruptEffectPayload
		if err := json.Unmarshal(ef.Payload, &payload); err != nil {
			return err
		}
		e.stopLateSession(ctx, payload)
		return nil

	case EffectCheckpointCapture:
		var payload checkpointCaptureEffectPayload
		if err := json.Unmarshal(ef.Payload, &payload); err != nil {
			return err
		}
		return e.runCheckpointCapture(ctx, payload, ef.ID)

	case EffectThreadTitleGenerate:
		var payload titleGenerateEffectPayload
		if err := json.Unmarshal(ef.Payload, &payload); err != nil {
			return err
		}
		return e.runTitleGenerate(ctx, payload)

	default:
		// Unknown effect kind: complete to avoid infinite retry loops.
		return nil
	}
}

// --- Provider Session Execution & Streaming Pump ---

func (e *Engine) runProviderTurnStart(ctx context.Context, p turnStartEffectPayload) error {
	step := func(name string) {
		if e.atStart != nil {
			e.atStart(name, p.RunID)
		}
	}
	step("claimed")
	thread, cwd, err := e.threadFolder(ctx, p.ThreadID, p.CwdOverride)
	if err != nil {
		return err
	}
	if p.Notification && e.cancelStoppedPRStart(ctx, thread, p.RunID) {
		return nil
	}
	if !e.runMayBegin(ctx, thread.ID, p.RunID) {
		e.endRefusedRun(ctx, thread, p, "")
		return nil
	}
	adapter, err := e.registry.Get(p.ProviderID)
	if err != nil {
		e.failRunImmediately(ctx, thread, p.RunID, "", fmt.Sprintf("provider %q not registered: %v", p.ProviderID, err))
		return nil
	}

	// An open session gets no turn either while its program is replaced. From here
	// on the start counts, until the turn itself does.
	started, err := e.beginStart(ctx, adapter.DriverID(), thread.ID, p.RunID)
	if err != nil {
		e.startFailed(ctx, thread, p, "", err)
		return nil
	}
	defer started()
	step("checked")
	e.carryWait(e.session(p.ThreadID)) // Before its session may be replaced.
	as, err := e.ensureSessionAttempt(ctx, thread, adapter, p.ModelID, cwd, protocol.ReasoningEffort(p.Effort), protocol.ModelSpeed(p.Speed), protocol.PermissionMode(p.Permission), sessionAttempt{startsRun: p.RunID})
	if err != nil {
		e.startFailed(ctx, thread, p, "", err)
		return nil
	}

	step("session")
	// A stop can also arrive while a cold provider starts up.
	if p.Notification && e.cancelStoppedPRStart(ctx, thread, p.RunID) {
		return nil
	}
	if !e.runMayBegin(ctx, thread.ID, p.RunID) {
		e.endRefusedRun(ctx, thread, p, "")
		return nil
	}

	e.carryAnswers(ctx, &p)
	e.carryNews(ctx, thread, &p)
	e.carryUnsent(ctx, thread, &p)

	// Prepare assistant streaming message record in SQLite.
	now := e.nowFn()
	assistantMsg := protocol.Message{
		ID:        uuid.NewString(),
		ThreadID:  thread.ID,
		RunID:     p.RunID,
		Role:      protocol.RoleAssistant,
		Status:    "streaming",
		ModelID:   p.ModelID,
		CreatedAt: now,
		UpdatedAt: now,
	}
	step("message")
	unlock := e.threadLocks.Lock(thread.ID)
	may := e.runMayBegin(ctx, thread.ID, p.RunID)
	if may {
		_, err = e.store.CreateMessage(ctx, assistantMsg)
	}
	unlock()
	if !may {
		e.endRefusedRun(ctx, thread, p, "")
		return nil
	} else if err != nil {
		return err
	}
	turnID := uuid.NewString()
	step("dispatch")
	e.dispatchTurnToSession(ctx, thread, adapter, cwd, as, p, assistantMsg.ID, turnID, false)
	return nil
}

func (e *Engine) dispatchTurnToSession(
	ctx context.Context,
	thread protocol.Thread,
	adapter provider.ProviderAdapter,
	cwd string,
	as *activeSession,
	p turnStartEffectPayload,
	assistantMsgID, turnID string,
	alreadyRetried bool,
) {
	unlockThread := e.threadLocks.Lock(thread.ID)
	if !e.runMayBegin(ctx, thread.ID, p.RunID) {
		// The session may already be on the message that came after.
		unlockThread()
		e.endRefusedRun(ctx, thread, p, assistantMsgID)
		return
	}
	// A follow-up turn this dispatch raced with is superseded: settle it, or
	// publish the end of the run that was still waiting for one. Neither
	// drains the queue, which would race this turn.
	as.mu.Lock()
	superseded := as.activeRunID != "" && as.activeRunID != p.RunID
	fu := takeFollowUpLocked(as)
	as.mu.Unlock()
	unlockThread()
	if fu != nil && fu.finish != nil {
		fu.finish("settled", "", false)
	}
	if superseded {
		e.settleTurn(ctx, as, nil, "settled", "", nil, false, nil)
		e.finishFollowUp(as, false)
	}

	if !alreadyRetried && p.CwdOverride == "" {
		if _, err := e.MountForThread(ctx, thread); err != nil {
			log.Printf("orchestrator: mount Drive for thread %s: %v", thread.ID, err)
		}
	}

	turnAtts := e.resolveTurnAttachments(ctx, p.AttachmentIDs)
	if e.atStart != nil {
		e.atStart("send", p.RunID)
	}

	// Links come from this message only, never from agent notifications or a handoff's older ones.
	turnText := p.Text
	if !p.Notification {
		turnText = e.appendLinkedThreadContext(ctx, thread.ID, p.Text)
	}
	if p.carried != "" {
		turnText = p.carried + "\n\n---\n\n" + turnText
	}

	// Serialize final Stop check with activeRunID/BeginTurn registration under
	// threadLocks so StopThread either cancels before dispatch (including
	// Drive mount and fresh-session retries) or observes an interruptible turn.
	unlockThread = e.threadLocks.Lock(thread.ID)
	if p.Notification && e.prStartStopped(ctx, thread, p.RunID) {
		unlockThread()
		e.endBeforeDispatch(thread, p.RunID, protocol.RunStatusAborted, "", e.nowFn())
		e.abortAssistantMessage(ctx, assistantMsgID)
		return
	}
	if !e.runMayBegin(ctx, thread.ID, p.RunID) {
		unlockThread()
		e.endRefusedRun(ctx, thread, p, assistantMsgID)
		return
	}
	if err := e.mayStartAfterLimit(ctx, p.RunID, as.limits.login); err != nil {
		unlockThread()
		e.startFailed(ctx, thread, p, assistantMsgID, err)
		return
	}
	// The turn takes its access here. If the user lowers it later, that is as if
	// the turn were already running.
	// A change that waits for the agent's answer leaves the process what it had.
	has := as.access.State().Upper
	mode := e.cappedAccess(ctx, thread.ID, has)
	p.Permission = string(mode)
	if mode.AllowsLess(has) {
		e.turnModes.Store(p.RunID, provider.NewSessionAccess(mode, nil))
		unlockThread()
		lower, err := e.ensureSessionAttempt(ctx, thread, adapter, p.ModelID, cwd, protocol.ReasoningEffort(p.Effort), protocol.ModelSpeed(p.Speed), mode, sessionAttempt{runID: p.RunID})
		if err != nil {
			e.startFailed(ctx, thread, p, assistantMsgID, err)
			return
		}
		e.dispatchTurnToSession(ctx, thread, adapter, cwd, lower, p, assistantMsgID, turnID, alreadyRetried)
		return
	}

	// Stored before the session has the turn: otherwise a restart would take it for one
	// that never began, although the agent got it.
	as.mu.Lock()
	unused, storedSessionID := !as.turnEnded, as.providerSessionID
	if p.CwdOverride != "" || as.isolatedWorktree || as.replaces != "" {
		storedSessionID = ""
	}
	as.mu.Unlock()
	if p.CwdOverride == "" {
		_ = e.store.NoteTurnFolder(ctx, p.startID, as.folder)
	}
	if err := e.updateRunStatus(context.WithoutCancel(ctx), p.RunID, protocol.RunStatusRunning, storedSessionID, "", nil, nil); err != nil {
		unlockThread()
		if unused { // It may still owe the agent the conversation from before. The next one begins anew.
			e.evictAndCloseSession(as)
		}
		e.startFailed(ctx, thread, p, assistantMsgID, fmt.Errorf("Nova couldn't save the start of this turn, so the agent didn't start on it: %w", err))
		return
	}

	e.turnModes.Store(p.RunID, as.access)
	now := e.nowFn()
	as.mu.Lock()
	// A provider turn start handled since the take above belongs to this turn.
	lateFU := takeFollowUpLocked(as)
	provSessionID := as.providerSessionID
	as.activeRunID = p.RunID
	as.unconfirmedAnswers, as.unconfirmedOwn = "", nil
	if p.hasAnswers {
		as.unconfirmedAnswers = p.RunID
	}
	as.activeMessageID = assistantMsgID
	as.activeTurnID = turnID
	as.turnUnsent = true
	as.runStopEpoch = e.noteTurnBegins(thread.ID)
	as.turnBeginsLocked()
	if p.CwdOverride != "" {
		as.isolatedWorktree = true
	}
	if as.isolatedWorktree || as.replaces != "" {
		provSessionID = ""
	}
	as.turnOrdinal = p.RunOrdinal
	as.assistantText.Reset()
	as.thoughts, as.textBlockAt = nil, 0
	as.answerAt, as.toolSinceText = 0, false
	as.assistantReason.Reset()
	as.textRedactHeld = ""
	as.reasonRedactHeld = ""
	as.outputRedactHeld = nil
	as.lastFlush = now
	as.latestUsage = nil
	as.latestContext = nil
	as.latestCacheExpires = time.Time{}
	as.dropOpenItemsLocked()
	as.openRequests = make(map[string]protocol.RuntimeRequest)
	as.itemOrdinal = 0
	as.retry = nil
	as.streamingBlock = ""
	as.splitBeforeOutput = false
	as.interleavedAt = time.Time{}
	as.splitSteers = nil
	as.notificationSteers = nil
	clearPendingSteerLocked(as)
	as.lastProviderMsgID = ""
	as.activeMsgItems = 0
	as.reopenBaseUsage = nil
	as.inferredSteerRunID = ""
	as.inferredSteerIDs = nil
	if as.resumedFrom != "" && !as.resumeConfirmed {
		as.resumeRetry = &resumeRetryState{
			payload:        p,
			assistantMsgID: assistantMsgID,
			turnID:         turnID,
		}
		as.resumeRetried = false
	} else {
		as.resumeRetry = nil
		as.resumeRetried = alreadyRetried
	}
	as.ctrl.BeginTurn(turnID)
	sess := as.session
	resumedFrom := as.resumedFrom
	resumeConfirmed := as.resumeConfirmed
	shouldBuildHandoff := as.handoffNeeded && !as.handoffInjected && as.resumedFrom == ""
	if shouldBuildHandoff {
		as.handoffInjected = true
		as.handoffNeeded = false
	}
	as.mu.Unlock()
	unlockThread()
	if lateFU != nil && lateFU.finish != nil {
		lateFU.finish("settled", "", false)
	}
	e.carryWait(as)

	e.syncKeepAwake()
	e.ClearPromptSuggestion(thread.ID)
	if provSessionID != storedSessionID { // The agent has said it meanwhile.
		_ = e.updateRunStatus(ctx, p.RunID, protocol.RunStatusRunning, provSessionID, "", nil, nil)
	}

	if shouldBuildHandoff {
		if preamble := e.buildProviderHandoffPreamble(ctx, thread, p.ProviderID, p.RunID, p.UserMessageID, assistantMsgID); preamble != "" {
			if strings.TrimSpace(turnText) != "" {
				turnText = preamble + "\n\n---\n\nCurrent user message:\n" + turnText
			} else {
				turnText = preamble
			}
		}
	}

	if e.beforeTurnSent != nil {
		e.beforeTurnSent(as)
	}
	as.mu.Lock()
	as.turnUnsent = false
	as.mu.Unlock()
	if as.ctrl != nil && as.ctrl.StopRequested() {
		e.settleTurnTerminal(ctx, as, "interrupted", "", nil)
		return
	}

	if err := sess.SendTurn(ctx, provider.TurnInput{
		RunID:       p.RunID,
		TurnID:      turnID,
		MessageID:   assistantMsgID,
		Text:        turnText,
		Attachments: turnAtts,
		Model:       p.ModelID,
		Effort:      protocol.ReasoningEffort(p.Effort),
		Speed:       protocol.ModelSpeed(p.Speed),
	}); err != nil {
		// If SendTurn fails immediately on a resumed session (e.g. `claude --resume`
		// exited), try again as the failure asks for instead of failing the run.
		if resumedFrom != "" && !resumeConfirmed && ctx.Err() == nil && !e.closed.Load() {
			next := e.nextAttempt(as, err.Error())
			next.runID = p.RunID
			as.mu.Lock()
			if as.activeRunID != p.RunID {
				as.mu.Unlock()
				return // tryResumeFallback was told first, and has the run.
			}
			compaction := as.takeCompactionLocked()
			as.activeRunID = ""
			as.activeMessageID = ""
			as.activeTurnID = ""
			as.resumeRetry = nil
			as.resumeRetried = true
			as.mu.Unlock()
			e.dropCompactionNote(ctx, as.threadID, compaction)
			e.evictAndCloseSession(as)
			e.syncKeepAwake()

			freshAS, startErr := e.ensureSessionAttempt(ctx, thread, adapter, p.ModelID, cwd, protocol.ReasoningEffort(p.Effort), protocol.ModelSpeed(p.Speed), protocol.PermissionMode(p.Permission), next)
			if startErr == nil {
				e.dispatchTurnToSession(ctx, thread, adapter, cwd, freshAS, p, assistantMsgID, turnID, true)
				return
			}
			e.startFailed(ctx, thread, p, assistantMsgID, startErr)
			return
		}
		outcome, why := e.whyTurnEnded(as, "error", err.Error())
		e.settleTurnTerminal(ctx, as, outcome, why, nil)
		return
	}
	e.noteTaken(as, p, true)
}

// sessionAttempt is how the next session for a turn begins after one that
// couldn't resume the thread's conversation. An agent that says it doesn't
// know the conversation gets a new one at once. After any other failure the
// same one is resumed once more, then a new one begins, and the old one is
// given up only when that has had output: a used-up plan or a lost connection
// must not cost the conversation.
type sessionAttempt struct {
	resume   string // Resume this conversation for the second time.
	fresh    bool   // Begin a new conversation, whatever the thread had before.
	replaces string // The conversation the new one takes the place of, if it may still be there.
	runID    string // The run that tries again: once it may not begin, the thread's session isn't its to touch.

	startsRun string // The run that a first session is for: once it may not begin, no other start is tried.
}

var errRunRefused = errors.New("the run was stopped or replaced")

// nextAttempt says how to go on after as failed to resume, with the agent's
// own words for it.
func (e *Engine) nextAttempt(as *activeSession, said string) sessionAttempt {
	as.mu.Lock()
	threadID, providerID, id, second := as.threadID, as.providerID, as.resumedFrom, as.secondResume
	as.mu.Unlock()
	return e.attemptAfter(threadID, providerID, id, second, said)
}

func (e *Engine) attemptAfter(threadID, providerID, id string, second bool, said string) sessionAttempt {
	switch {
	case provider.SaysSessionGone(said):
		e.markProviderSessionStale(threadID, providerID, id)
		return sessionAttempt{fresh: true}
	case !second:
		return sessionAttempt{resume: id}
	default:
		return sessionAttempt{fresh: true, replaces: id}
	}
}

// keepReplacement gives up the conversation that as took the place of, now
// that as has had output, and gives the run its own. For ended, see settleTurn.
func (e *Engine) keepReplacement(ctx context.Context, as *activeSession, ended *turnRef) {
	as.mu.Lock()
	if ended != nil && *ended != as.turnLocked() {
		as.mu.Unlock()
		return
	}
	replaced, sid, runID := as.replaces, as.providerSessionID, as.activeRunID
	as.replaces = ""
	as.mu.Unlock()
	if replaced == "" {
		return
	}
	e.markProviderSessionStale(as.threadID, as.providerID, replaced)
	if runID != "" && sid != "" {
		_ = e.updateRunStatus(ctx, runID, protocol.RunStatusRunning, sid, "", nil, nil)
	}
}

func (e *Engine) retryTurnWithSession(staleSession *activeSession, retry resumeRetryState, next sessionAttempt) {
	ctx := context.Background()
	if staleSession != nil {
		e.noteTaken(staleSession, retry.payload, false)
		if staleSession.ctrl != nil {
			staleSession.ctrl.Cancel()
		}
		if staleSession.session != nil {
			_ = staleSession.session.Close()
		}
	}
	if e.closed.Load() {
		return
	}
	thread, err := e.store.GetThread(ctx, retry.payload.ThreadID)
	if err != nil {
		e.failRunImmediately(ctx, protocol.Thread{ID: retry.payload.ThreadID}, retry.payload.RunID, retry.assistantMsgID, err.Error())
		return
	}
	adapter, err := e.registry.Get(retry.payload.ProviderID)
	if err != nil {
		e.failRunImmediately(ctx, thread, retry.payload.RunID, retry.assistantMsgID, fmt.Sprintf("provider %q not registered: %v", retry.payload.ProviderID, err))
		return
	}
	cwd := retry.payload.CwdOverride
	if cwd == "" {
		cwd = e.resolveThreadCwd(ctx, thread)
	}
	if retry.payload.Notification && e.cancelStoppedPRStart(ctx, thread, retry.payload.RunID) {
		e.abortAssistantMessage(ctx, retry.assistantMsgID)
		return
	}
	next.runID = retry.payload.RunID
	freshAS, err := e.ensureSessionAttempt(ctx, thread, adapter, retry.payload.ModelID, cwd, protocol.ReasoningEffort(retry.payload.Effort), protocol.ModelSpeed(retry.payload.Speed), protocol.PermissionMode(retry.payload.Permission), next)
	if err != nil {
		e.startFailed(ctx, thread, retry.payload, retry.assistantMsgID, err)
		return
	}
	e.dispatchTurnToSession(ctx, thread, adapter, cwd, freshAS, retry.payload, retry.assistantMsgID, retry.turnID, true)
}

// tryResumeFallback runs the turn again when the session that was to resume
// the conversation failed before any output, with said for the reason. For
// ended, see settleTurn.
func (e *Engine) tryResumeFallback(as *activeSession, ended *turnRef, said string) bool {
	if as == nil || e.closed.Load() {
		return false
	}
	started := e.countStart(as.providerID) // Before the turn no longer counts.
	again := false
	defer func() {
		if !again {
			started()
		}
	}()
	as.mu.Lock()
	if as.activeRunID == "" ||
		ended != nil && *ended != as.turnLocked() ||
		as.resumedFrom == "" ||
		as.resumeConfirmed ||
		as.resumeRetry == nil ||
		as.assistantText.Len() > 0 ||
		as.assistantReason.Len() > 0 ||
		len(as.openItems) > 0 ||
		as.itemOrdinal > 0 {
		as.mu.Unlock()
		return false
	}
	if as.ctrl != nil && (as.ctrl.StopRequested() || as.ctrl.Context().Err() != nil) {
		as.mu.Unlock()
		return false
	}
	retry := *as.resumeRetry
	compaction := as.takeCompactionLocked()
	as.activeRunID = ""
	as.activeMessageID = ""
	as.activeTurnID = ""
	as.resumeRetry = nil
	as.resumeRetried = true
	if as.ctrl != nil {
		as.ctrl.EndTurn()
	}
	as.mu.Unlock()

	e.dropCompactionNote(context.Background(), as.threadID, compaction)
	next := e.nextAttempt(as, said)
	e.removeSession(context.Background(), as)
	e.syncKeepAwake()

	again = true
	e.workersWG.Go(func() {
		defer started()
		e.retryTurnWithSession(as, retry, next)
	})
	return true
}

// removeSession takes as off its thread, if the thread still has it. Its last
// text is stored first, while a fork still finds the session.
func (e *Engine) removeSession(ctx context.Context, as *activeSession) {
	e.flushStreamedText(ctx, as, e.lastTextLimit)
	e.sessionsMu.Lock()
	defer e.sessionsMu.Unlock()
	if e.sessions[as.threadID] == as {
		delete(e.sessions, as.threadID)
	}
}

func (e *Engine) evictAndCloseSession(as *activeSession) {
	if as == nil {
		return
	}
	e.removeSession(context.Background(), as)
	if as.ctrl != nil {
		as.ctrl.Cancel()
	}
	if as.session != nil {
		_ = as.session.Close()
	}
}

func (e *Engine) resolveThreadCwd(ctx context.Context, thread protocol.Thread) string {
	cwd := strings.TrimSpace(thread.WorktreePath)
	if cwd == "" && thread.ProjectID != "" {
		if proj, perr := e.store.GetProject(ctx, thread.ProjectID); perr == nil {
			cwd = strings.TrimSpace(proj.RootPath)
		}
	}
	if cwd == "" {
		cwd = e.store.DataDir()
	}
	return cwd
}

func staleSessionKey(threadID, providerID string) string {
	return threadID + "\x00" + providerID
}

func (e *Engine) markProviderSessionStale(threadID, providerID, sessionID string) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}
	key := staleSessionKey(threadID, providerID)
	e.staleSessionsMu.Lock()
	if e.staleSessions[key] == nil {
		e.staleSessions[key] = make(map[string]bool)
	}
	e.staleSessions[key][sessionID] = true
	e.staleSessionsMu.Unlock()
}

func (e *Engine) isProviderSessionStale(threadID, providerID, sessionID string) bool {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return false
	}
	key := staleSessionKey(threadID, providerID)
	e.staleSessionsMu.Lock()
	defer e.staleSessionsMu.Unlock()
	return e.staleSessions[key][sessionID]
}

// followCopy has the thread go on in the copy that sess has made of the conversation
// from, if it made one.
func (e *Engine) followCopy(ctx context.Context, threadID string, sess provider.Session, from string) (copied bool, err error) {
	c, ok := sess.(provider.Copier)
	if !ok || c.CopiedFrom() == "" || c.CopiedFrom() != from {
		return false, nil
	}
	return true, e.store.MoveConversation(ctx, threadID, from, sess.ProviderSessionID())
}

// latestProviderSessionID returns the most recent non-stale provider session ID
// recorded on prior runs of threadID for providerID.
func (e *Engine) latestProviderSessionID(ctx context.Context, threadID, providerID string) string {
	runs, err := e.store.ListRuns(ctx, threadID)
	if err != nil {
		return ""
	}
	for i := len(runs) - 1; i >= 0; i-- {
		r := runs[i]
		if r.ProviderID != providerID {
			continue
		}
		sid := strings.TrimSpace(r.ProviderSessionID)
		if sid == "" {
			continue
		}
		if e.isProviderSessionStale(threadID, providerID, sid) {
			continue
		}
		return sid
	}
	return ""
}

// instructionsTold is what the provider's conversation sessionID was last told, or
// nil if that isn't known.
func (e *Engine) instructionsTold(ctx context.Context, threadID, sessionID string) provider.InstructionsTold {
	if sessionID == "" {
		return nil
	}
	told, err := e.store.InstructionsTold(ctx, threadID, sessionID)
	if err != nil {
		log.Printf("orchestrator: read the instructions of thread %s: %v", threadID, err)
	}
	return told
}

// prepareMCPConfig builds the unified MCP server set (built-in `nova` stdio MCP
// server pinned to thread + all enabled global and project user MCP servers),
// writes Claude Code's `--mcp-config` JSON file to {dataDir}/mcp-configs/{threadID}.json,
// and returns (claudeConfigPath, codexCLIArgs, configHash).
func (e *Engine) prepareMCPConfig(ctx context.Context, thread protocol.Thread) (string, []string, string) {
	dataDir := strings.TrimSpace(e.store.DataDir())
	if dataDir == "" {
		return "", nil, ""
	}
	configDir := filepath.Join(dataDir, "mcp-configs")
	safeName := filepath.Base(strings.TrimSpace(thread.ID))
	if safeName == "" || safeName == "." || safeName == ".." {
		safeName = "thread"
	}
	configPath := filepath.Join(configDir, safeName+".json")

	servers, _ := e.store.ListMCPServers(ctx, protocol.MCPListParams{})

	// Partition into global and matching project servers so project-scoped
	// entries override global entries with the same name.
	var globalSrvs, projectSrvs []protocol.MCPServer
	for _, srv := range servers {
		if !srv.Enabled {
			continue
		}
		switch {
		case thread.ProjectID != "" && srv.ProjectID == thread.ProjectID:
			projectSrvs = append(projectSrvs, srv)
		case (srv.Scope == "" || srv.Scope == "global") && srv.ProjectID == "":
			globalSrvs = append(globalSrvs, srv)
		}
	}

	specs := make(map[string]mcp.MCPServerSpec, len(globalSrvs)+len(projectSrvs)+1)
	addServer := func(srv protocol.MCPServer) {
		name := strings.TrimSpace(srv.Name)
		if name == "" {
			name = srv.ID
		}
		if name == "" {
			return
		}
		if spec, ok := mcp.SpecFromProtocol(srv); ok {
			specs[name] = spec
		}
	}
	for _, srv := range globalSrvs {
		addServer(srv)
	}
	for _, srv := range projectSrvs {
		addServer(srv)
	}

	// Always inject Nova's built-in stdio MCP servers pinned to this thread/project.
	novaBin, err := os.Executable()
	if err != nil || strings.TrimSpace(novaBin) == "" {
		novaBin = "nova"
	}
	specs["nova"] = mcp.BuiltinNovaServerSpec(novaBin, dataDir, thread.ID, thread.ProjectID)
	specs[browsermcp.ServerName] = mcp.BuiltinBrowserServerSpec(novaBin, dataDir, thread.ID)

	raw, err := mcp.ClaudeMCPConfigJSON(specs)
	if err != nil {
		return "", nil, ""
	}
	codexArgs := mcp.CodexMCPConfigArgs(specs)

	if err := os.MkdirAll(configDir, 0o700); err != nil {
		return "", codexArgs, ""
	}
	tmpPath := configPath + ".tmp." + uuid.NewString()
	if err := os.WriteFile(tmpPath, raw, 0o600); err != nil {
		return "", codexArgs, ""
	}
	if err := os.Rename(tmpPath, configPath); err != nil {
		_ = os.Remove(tmpPath)
		return "", codexArgs, ""
	}

	h := sha256.New()
	_, _ = h.Write(raw)
	for _, arg := range codexArgs {
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(arg))
	}
	return configPath, codexArgs, hex.EncodeToString(h.Sum(nil))
}

// CleanupThreadMCPConfig removes any generated MCP config file for threadID.
func (e *Engine) CleanupThreadMCPConfig(threadID string) {
	dataDir := strings.TrimSpace(e.store.DataDir())
	if dataDir == "" {
		return
	}
	safeName := filepath.Base(strings.TrimSpace(threadID))
	if safeName == "" || safeName == "." || safeName == ".." {
		return
	}
	_ = os.Remove(filepath.Join(dataDir, "mcp-configs", safeName+".json"))
}

func (e *Engine) ensureSession(
	ctx context.Context,
	thread protocol.Thread,
	adapter provider.ProviderAdapter,
	modelID, cwd string,
	effort protocol.ReasoningEffort,
	speed protocol.ModelSpeed,
	perm protocol.PermissionMode,
) (*activeSession, error) {
	return e.ensureSessionAttempt(ctx, thread, adapter, modelID, cwd, effort, speed, perm, sessionAttempt{})
}

func (e *Engine) ensureSessionAttempt(
	ctx context.Context,
	thread protocol.Thread,
	adapter provider.ProviderAdapter,
	modelID, cwd string,
	effort protocol.ReasoningEffort,
	speed protocol.ModelSpeed,
	perm protocol.PermissionMode,
	attempt sessionAttempt,
) (*activeSession, error) {
	normalCwd := e.resolveThreadCwd(ctx, thread)
	isolated := cwd != "" && normalCwd != "" && filepath.Clean(cwd) != filepath.Clean(normalCwd)
	if !isolated {
		_, _ = e.ScanThreadArtifacts(ctx, thread)
	}
	mcpPath, codexMCPArgs, mcpHash := e.prepareMCPConfig(ctx, thread)
	runSkills := e.prepareRunSkills(ctx, thread, cwd)
	if err := e.waitForAccounts(ctx, adapter, thread.ID); err != nil {
		return nil, err
	}
	poolEnv, poolArgs, poolSignature, pool := e.poolRouting(ctx, adapter.DriverID(), thread.ID)
	login := e.loginOn(ctx, thread, adapter.DriverID(), poolEnv, pool)
	if err := e.mayStartAfterLimit(ctx, cmp.Or(attempt.runID, attempt.startsRun), login); err != nil {
		return nil, err
	}
	hub := e.askHubSettings(ctx, adapter, modelID)
	hubSignature := hub.Signature(adapter.DriverID())

	perm = e.cappedAccess(ctx, thread.ID, perm)
	const full = protocol.PermissionFullAccess
	fullAfterPlan := false
	if perm == protocol.PermissionPlan {
		stays, err := e.staysInPlan(ctx, thread.ID)
		after, _, aerr := e.store.AccessAfterPlan(ctx, thread.ID)
		fullAfterPlan = err == nil && aerr == nil && !stays && after == full
	}
	// Another message may start its turn while a run tries again.
	retryID, unlockRetry := attempt.runID, func() {}
	if retryID != "" {
		unlockRetry = e.threadLocks.Lock(thread.ID)
		if !e.runMayBegin(ctx, thread.ID, retryID) {
			unlockRetry()
			return nil, errRunRefused
		}
	}
	e.sessionsMu.Lock()
	existing := e.sessions[thread.ID]
	if existing != nil {
		existing.mu.Lock()
		speedMatches := adapter.DriverID() != provider.ClaudeDriverID || existing.speed == speed
		effortMatches := adapter.DriverID() != provider.ClaudeDriverID || existing.effort == effort
		state := existing.access.State()
		reusable := !existing.closed && !state.Stopping &&
			existing.replaces == "" && // Try the old conversation first.
			existing.providerID == adapter.DriverID() &&
			existing.cwd == cwd &&
			existing.isolatedWorktree == isolated &&
			existing.modelID == modelID &&
			state.Limit == perm && state.Upper == perm && // Not while a change waits for its answer.
			(perm != full || existing.mayHaveFull) && // The user may have given it while the agent planned.
			existing.mcpConfigHash == mcpHash &&
			existing.skillsRoot == runSkills.Root &&
			slices.Equal(existing.skillsOff, runSkills.Off) &&
			speedMatches &&
			effortMatches &&
			existing.hubSignature == hubSignature &&
			existing.poolSignature == poolSignature &&
			existing.limits.login == login // Its process may keep the one it has.
		if reusable {
			existing.speed = speed
			existing.effort = effort
		}
		existing.mu.Unlock()
		if reusable {
			e.sessionsMu.Unlock()
			unlockRetry()
			return existing, nil
		}
	}
	e.sessionsMu.Unlock()
	if existing != nil {
		e.removeSession(ctx, existing)
	}
	unlockRetry()

	var priorSessionID string
	if existing != nil {
		existing.mu.Lock()
		if existing.providerID == adapter.DriverID() && existing.replaces == "" && !existing.isolatedWorktree && !isolated && !e.isProviderSessionStale(thread.ID, adapter.DriverID(), existing.providerSessionID) {
			priorSessionID = strings.TrimSpace(existing.providerSessionID)
		}
		existing.mu.Unlock()
		if existing.ctrl != nil {
			existing.ctrl.Cancel()
		}
		if existing.session != nil {
			_ = existing.session.Close()
		}
	}

	envVars, _ := e.store.ResolveEnvVars(ctx, thread.ProjectID, thread.ID)
	if e.vault != nil {
		_ = e.vault.SeedThread(thread.ID, thread.ProjectID)
		if _, verr := e.vault.Prepare(thread.ID); verr == nil {
			for k := range e.vault.RedactValues(thread.ID) {
				delete(envVars, k)
			}
			if envVars == nil {
				envVars = make(map[string]string, 2)
			}
			if claudeEnv := e.vault.ClaudeEnvPath(thread.ID); claudeEnv != "" {
				envVars["CLAUDE_ENV_FILE"] = claudeEnv
			}
			if envScript := e.vault.EnvScriptPath(thread.ID); envScript != "" {
				envVars["NOVA_SECRETS_ENV"] = envScript
			}
		}
	}
	instructions := e.threadInstructions(ctx, thread, cwd, isolated)

	var resumeID string
	if attempt.resume != "" {
		resumeID = attempt.resume
	} else if !attempt.fresh && !isolated && adapter.Capabilities().ResumeSession {
		resumeID = e.latestProviderSessionID(ctx, thread.ID, adapter.DriverID())
		if resumeID == "" && priorSessionID != "" {
			resumeID = priorSessionID
		}
	}

	parentCtx := context.Background()
	e.lanesMu.Lock()
	if e.workersCtx != nil {
		parentCtx = e.workersCtx
	}
	e.lanesMu.Unlock()

	req := provider.SessionRequest{
		ThreadID:          thread.ID,
		ProviderSessionID: resumeID,
		Cwd:               cwd,
		Model:             modelID,
		Effort:            effort,
		Speed:             speed,
		PermissionMode:    perm,
		FullAfterPlan:     fullAfterPlan,
		SystemPrompt:      provider.JoinInstructions(instructions),
		Instructions:      instructions,
		InstructionsTold:  e.instructionsTold(ctx, thread.ID, resumeID),
		MCPConfigPath:     mcpPath,
		CodexMCPArgs:      codexMCPArgs,
		Skills:            runSkills,
		Hub:               hub,
		Env:               envVars,
		PromptSuggestions: e.promptSuggestionsEnabled.Load() && isPromptSuggestionEligible(thread),
		IsCaptain:         thread.Kind == protocol.ThreadKindCaptain,
	}
	req.Rights = e.takeRights(thread.ID, adapter.DriverID(), resumeID, perm)
	applyPoolRouting(&req, poolEnv, poolArgs)

	forRun := cmp.Or(attempt.runID, attempt.startsRun)
	login = loginWith(adapter, req.Env, pool) // Of exactly what the agent gets.
	if err := e.mayStartAfterLimit(ctx, forRun, login); err != nil {
		return nil, err
	}
	folder := git.RealPathOfGone(cwd)
	sess, ctrl, err := e.startSession(ctx, parentCtx, adapter, &req, forRun, attempt.runID == "")
	var early *provider.StartError
	for err != nil && req.ProviderSessionID != "" && !errors.As(err, &early) && e.mayStart(ctx, thread.ID, forRun) {
		attempt = e.attemptAfter(thread.ID, adapter.DriverID(), req.ProviderSessionID, attempt.resume != "", err.Error())
		req.ProviderSessionID = attempt.resume
		resumeID = attempt.resume
		req.InstructionsTold = e.instructionsTold(ctx, thread.ID, resumeID)
		if resumeID == "" {
			req.Rights = provider.SessionRights{}
		}
		sess, ctrl, err = e.startSession(ctx, parentCtx, adapter, &req, forRun, false)
	}
	if err != nil {
		return nil, err
	}
	if loginWith(adapter, req.Env, pool) != login { // The user signed in meanwhile. Which has it got?
		login = protocol.LimitLoginUnknown
		if err := e.mayStartAfterLimit(ctx, forRun, login); err != nil {
			ctrl.Cancel()
			_ = sess.Close()
			return nil, err
		}
	}
	if got := sess.ProviderSessionID(); resumeID != "" && got != "" && got != resumeID {
		if copied, err := e.followCopy(ctx, thread.ID, sess, resumeID); copied {
			if err != nil { // This run still keeps the copy's ID.
				log.Printf("orchestrator: move the conversation of thread %s: %v", thread.ID, err)
			}
			resumeID = got
		} else {
			// The agent couldn't load the conversation and began another one,
			// which needs to be told what was said.
			e.markProviderSessionStale(thread.ID, adapter.DriverID(), resumeID)
			resumeID = ""
		}
	}

	as := &activeSession{
		threadID:          thread.ID,
		providerID:        adapter.DriverID(),
		modelID:           modelID,
		effort:            effort,
		speed:             speed,
		access:            req.Access,
		mayHaveFull:       req.MayHaveFull(),
		cwd:               cwd,
		folder:            folder,
		isolatedWorktree:  isolated,
		managedSubagent:   thread.Subagent != nil,
		providerSessionID: sess.ProviderSessionID(),
		mcpConfigHash:     mcpHash,
		skillsRoot:        runSkills.Root,
		skillsOff:         runSkills.Off,
		poolSignature:     poolSignature,
		hubSignature:      hubSignature,
		limits:            sessionLimits{login: login},
		resumedFrom:       resumeID,
		instructions:      provider.FingerprintInstructions(instructions),
		secondResume:      attempt.resume != "",
		replaces:          attempt.replaces,
		handoffNeeded:     !isolated && resumeID == "",
		session:           sess,
		ctrl:              ctrl,
		openItems:         make(map[string]*protocol.TurnItem),
		openRequests:      make(map[string]protocol.RuntimeRequest),
		requestNames:      make(map[string]string),
		pumpDone:          make(chan struct{}),
	}

	if forRun != "" {
		unlock := e.threadLocks.Lock(thread.ID)
		defer unlock()
		if !e.runMayBegin(ctx, thread.ID, forRun) {
			ctrl.Cancel()
			_ = sess.Close()
			return nil, errRunRefused
		}
	}
	e.sessionsMu.Lock()
	if e.closed.Load() { // Shutdown has the sessions that it ends.
		e.sessionsMu.Unlock()
		ctrl.Cancel()
		_ = sess.Close()
		return nil, errRunRefused
	}
	// Read as the session becomes the thread's: outdatePromptSuggestions comes
	// before the old session is removed, so this one is either removed as well
	// or has the new epoch.
	as.promptSugEpoch = e.promptSuggestionEpoch(thread.ID)
	e.sessions[thread.ID] = as
	e.workersWG.Go(func() { e.pumpSessionEvents(as) })
	e.sessionsMu.Unlock()

	return as, nil
}

func (e *Engine) prepareRunSkills(ctx context.Context, thread protocol.Thread, cwd string) provider.SessionSkills {
	if e.store == nil {
		return provider.SessionSkills{}
	}
	dataDir := strings.TrimSpace(e.store.DataDir())
	if dataDir == "" {
		return provider.SessionSkills{}
	}
	var projectRoot string
	if thread.ProjectID != "" {
		if proj, err := e.store.GetProject(ctx, thread.ProjectID); err == nil {
			projectRoot = strings.TrimSpace(proj.RootPath)
		}
	}
	var disabled map[string]bool
	if dbSkills, err := e.store.ListSkills(ctx, protocol.SkillListParams{}); err == nil {
		for _, sk := range dbSkills {
			if sk.Enabled || (sk.ProjectID != "" && sk.ProjectID != thread.ProjectID) {
				continue
			}
			if disabled == nil {
				disabled = make(map[string]bool)
			}
			if name := strings.ToLower(strings.TrimSpace(sk.Name)); name != "" {
				disabled[name] = true
			}
			if sk.SourcePath != "" {
				if dirName := strings.ToLower(filepath.Base(filepath.Dir(sk.SourcePath))); dirName != "" && dirName != "." {
					disabled[dirName] = true
				}
			}
		}
	}
	off := e.skillsOff(ctx, thread, cwd)
	if len(off) > 0 && disabled == nil {
		disabled = make(map[string]bool)
	}
	for _, sk := range off {
		disabled[skills.OffFile(sk.Path)] = true
	}
	homeDir, _ := os.UserHomeDir()
	set := skills.FindOverlaySkills(dataDir, homeDir, cwd, projectRoot, disabled)
	if len(set.Skills) == 0 {
		return provider.SessionSkills{Off: off}
	}
	root, err := skills.BuildOverlay(dataDir, set)
	if err != nil || root == "" {
		return provider.SessionSkills{Off: off}
	}
	list := make([]provider.SessionSkill, 0, len(set.Skills))
	for _, sk := range set.Skills {
		list = append(list, provider.SessionSkill{
			Name:                   sk.Name,
			Description:            sk.Description,
			Path:                   skills.OverlaySkillFile(root, sk.Name),
			DisableModelInvocation: sk.DisableModelInvocation,
		})
	}
	return provider.SessionSkills{Root: root, List: list, Off: off}
}

// skillsOff returns the files of the skills on disk that are off, as a turn
// in cwd finds them: also the copy of a project's skill in its work tree.
func (e *Engine) skillsOff(ctx context.Context, thread protocol.Thread, cwd string) []provider.SkillOff {
	marks, err := e.store.SkillMarks(ctx)
	if err != nil || len(marks) == 0 {
		return nil
	}
	paths := make(map[string]bool)
	for _, m := range marks {
		if m.ProjectID == "" || m.ProjectID == thread.ProjectID {
			paths[m.Path] = true
		}
	}
	if e.skills != nil {
		if found, err := e.skills.Discover(cwd, thread.ProjectID); err == nil {
			for _, sk := range found {
				if store.SkillOff(marks, sk) {
					paths[sk.SourcePath] = true
				}
			}
		}
	}
	off := make([]provider.SkillOff, 0, len(paths))
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		off = append(off, provider.SkillOff{Folder: filepath.Base(filepath.Dir(path)), Path: path})
	}
	return off
}

// lockText is for everyone who stores the text of the session's reply: they
// have it from reading that text until it is stored. So nobody writes an older
// text after a newer one, and whoever has it finds all text stored that is no
// longer in the session. It is taken before mu. stored may be called again.
func (as *activeSession) lockText() (stored func()) {
	as.textMu.Lock()
	return sync.OnceFunc(as.textMu.Unlock)
}

// flushStreamedText stores streamed text that came since the last write. When
// it returns, all text from before the call is stored. Its message may end
// meanwhile: the store then keeps the final text. With a limit, the write has
// that long once no other one is under way, also if the caller gives up.
func (e *Engine) flushStreamedText(ctx context.Context, as *activeSession, limit time.Duration) {
	vals := e.redactValues(as.threadID)
	defer as.lockText()()
	if limit != 0 {
		detached, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
		defer cancel()
		ctx = detached
	}
	as.mu.Lock()
	unsaved := as.unsavedText && as.activeRunID != "" && as.activeMessageID != "" && !as.settling
	as.unsavedText = false
	runID, msgID := as.activeRunID, as.activeMessageID
	text, reason, thoughts := as.assistantText.String(), as.assistantReason.String(), slices.Clone(as.thoughts)
	if unsaved {
		as.lastFlush = e.nowFn()
	}
	as.mu.Unlock()
	if unsaved {
		if err := e.flushAssistantMessage(ctx, as, runID, msgID, "streaming", secrets.Redact(text, vals), secrets.Redact(reason, vals), thoughts, nil); err != nil {
			as.mu.Lock()
			as.unsavedText = true
			as.mu.Unlock()
		}
	}
}

func (e *Engine) pumpSessionEvents(as *activeSession) {
	defer close(as.pumpDone)
	ctx := context.Background()

	// Text is stored with the next piece that comes a while after the last
	// write. The next one may take minutes, and if the daemon dies first, what
	// the user has already seen would be gone. So a pause stores it too.
	pause := time.NewTimer(streamMessageFlushPeriod)
	defer pause.Stop()
	for events := as.session.Events(); events != nil; {
		select {
		case ev, ok := <-events:
			if !ok {
				events = nil
				break
			}
			e.handleProviderEvent(ctx, as, ev)
			if ev.Kind == provider.EventTextDelta || ev.Kind == provider.EventReasoningDelta {
				pause.Reset(streamMessageFlushPeriod)
			}
		case <-pause.C:
			e.flushStreamedText(ctx, as, 0)
		}
	}

	// Session channel closed: mark closed and settle any unfinished turn, open
	// tool calls, or pending runtime requests.
	as.mu.Lock()
	as.closed = true
	runID := as.activeRunID
	stillActive := runID != ""
	stopEpoch := as.runStopEpoch
	as.mu.Unlock()

	accessStop := as.access.State().Stopping
	if accessStop {
		as.markStop(true)
		e.insertNotice(ctx, as.threadID, runID, "", "Nova stopped the agent because it couldn't confirm the access change. Your next message will start a new agent with the thread’s current access.")
	}

	if stillActive && e.tryResumeFallback(as, nil, "") {
		return
	}

	// While a stop still finds the session.
	as.mu.Lock()
	w, held := takeWaitLocked(as), as.held
	as.mu.Unlock()
	if w != nil {
		e.endWait(as, w, protocol.RunStatusFailed, agentGone, true)
	} else {
		as.awaitRelease(held)
	}

	e.removeSession(ctx, as)

	if stillActive {
		outcome, errMsg := e.whyTurnEnded(as, "aborted", "provider session exited unexpectedly")
		e.settleTurnTerminal(ctx, as, outcome, errMsg, nil)
	} else {
		e.syncKeepAwake()
	}
	// A session that exits between turns emits no turn end, so a run still
	// waiting for a follow-up ends here. Unanswered steers are re-sent below.
	e.finishFollowUp(as, false)
	if accessStop {
		// Continue once the old process is gone, even if its follow-up
		// had no run to settle. A user Stop still wins via the stop epoch.
		e.drainAfterProviderTurn(as, stopEpoch)
	}

	// At-least-once steer ledger drain (Zeron pattern): if steers were queued
	// into the dying session and never confirmed via EventSteered, re-dispatch
	// them as a fresh turn so user messages never vanish silently.
	if as.ctrl != nil && !e.closed.Load() {
		unacked := as.ctrl.DrainSteers()
		if len(unacked) > 0 {
			// User steers and Captain notifications go out separately, so a
			// notification never shows up in the user's queue.
			groups := map[bool][]provider.RoutedSteer{}
			var news []string
			for _, st := range unacked {
				e.clearSteerMessage(ctx, st.ID)
				notification := as.takeLedgerNotification(st.ID)
				if e.isAnswerSteer(st.ID) {
					e.takeBackAnswer(ctx, st.ID, as.ctrl.StopRequested())
					continue
				}
				if _, ok := e.steeredNews.Load(st.ID); ok {
					news = append(news, st.ID)
					continue
				}
				groups[notification] = append(groups[notification], st)
			}
			threadID := as.threadID
			e.workersWG.Go(func() {
				e.deliverAnswers(context.Background(), threadID, answerSteers)
				for _, notification := range []bool{false, true} {
					text, attIDs := combineSteers(groups[notification])
					if text == "" && len(attIDs) == 0 {
						continue
					}
					var ids []string
					for _, st := range groups[notification] {
						ids = append(ids, st.ID)
					}
					_ = e.redispatchSteer(startedFor(context.Background(), as.steersBy(ids...)), threadID, text, attIDs, steerQueueMode(notification), stopEpoch)
				}
				for _, id := range news {
					e.newsNotSteered(threadID, id, stopEpoch)
				}
			})
		}
	}
}

// combineSteers merges steers re-dispatched together into one text and one
// attachment list.
func combineSteers(steers []provider.RoutedSteer) (string, []string) {
	var texts, attIDs []string
	for _, st := range steers {
		if strings.TrimSpace(st.Text) != "" {
			texts = append(texts, st.Text)
		}
		for _, a := range st.Attachments {
			attIDs = append(attIDs, a.ID)
		}
	}
	return strings.Join(texts, "\n\n"), attIDs
}

// takeLedgerNotification reports whether steerID is a Captain notification
// steer and forgets it: the steer is leaving the ledger.
func (as *activeSession) takeLedgerNotification(steerID string) bool {
	as.mu.Lock()
	defer as.mu.Unlock()
	notification := as.ledgerNotifications[steerID]
	delete(as.ledgerNotifications, steerID)
	return notification
}

// heldOutput is the end of a command's output that could be the beginning of
// a secret, kept back until more output or the command's end settles it.
type heldOutput struct {
	itemID, stream, text string
	offset               int64
}

// redactRequest hides credentials in a question or permission request. The
// driver keeps its own copy, so what the user allows is what runs.
func redactRequest(req protocol.RuntimeRequest, vals map[string]string) protocol.RuntimeRequest {
	raw, err := json.Marshal(req)
	if err != nil {
		return req
	}
	clean := secrets.RedactJSON(raw, vals)
	if bytes.Equal(clean, raw) {
		return req
	}
	var out protocol.RuntimeRequest
	if json.Unmarshal(clean, &out) != nil {
		out = req
		out.Title, out.Description, out.Reason, out.Command, out.TargetPath, out.Questions, out.Files = "", "", "", "", "", nil, nil
	}
	out.ID, out.ThreadID, out.RunID, out.ToolCallID = req.ID, req.ThreadID, req.RunID, req.ToolCallID
	out.OnceOnly, out.RawInput = req.OnceOnly, req.RawInput
	return out
}

// incomplete reports whether what tc says of a call may end anywhere.
func incomplete(tc *provider.ToolCallUpdateEvent) bool {
	return tc.Phase == protocol.TurnPhaseForming || tc.Formed
}

// prepareAgentEvent hides known values before filtering or shortening a call.
// A tool can have private arguments even when there are no known values.
func prepareAgentEvent(ev provider.AgentEvent, vals map[string]string) provider.AgentEvent {
	if len(vals) > 0 || ev.Error != nil || ev.TurnCompleted != nil || ev.RuntimeRequest != nil || ev.Compacted != nil {
		ev = redactAgentEvent(ev, vals)
	}
	return filterToolInput(ev, vals)
}

// redactAgentEvent hides credentials in ev. The pieces of streamed text and
// output are joined first, where they are handled.
func redactAgentEvent(ev provider.AgentEvent, vals map[string]string) provider.AgentEvent {
	if ev.Error != nil || ev.TurnCompleted != nil && ev.TurnCompleted.Error != "" {
		ev.Raw = nil // The error below says it, without the logins that agents tell.
	}
	if len(ev.Raw) > 0 {
		ev.Raw = secrets.RedactJSON(ev.Raw, vals)
	}
	if ev.ToolCallUpdate != nil {
		cp := *ev.ToolCallUpdate
		if incomplete(&cp) && len(vals) > 0 {
			// A secret in it may be half there, which only the original text tells.
			// The agent may yet send all of it.
			ev.Raw = nil
			if cp.Phase == protocol.TurnPhaseForming || secrets.JSONEndsIn(json.RawMessage(cp.InputJSON), vals) ||
				slices.ContainsFunc(append([]string{cp.InputSummary}, cp.TouchedPaths...), func(s string) bool { return secrets.EndsIn(s, vals) }) {
				cp.InputJSON, cp.InputSummary, cp.TouchedPaths = "", "", nil
			}
			cp.Title = secrets.RedactPart(cp.Title, vals)
		}
		cp.Title = secrets.RedactCut(cp.Title, vals)
		cp.InputSummary = secrets.RedactCut(cp.InputSummary, vals)
		if cp.InputJSON != "" {
			cp.InputJSON = string(secrets.RedactJSON(json.RawMessage(cp.InputJSON), vals))
		}
		cp.OutputPreview = secrets.Redact(cp.OutputPreview, vals)
		cp.Error = secrets.Redact(cp.Error, vals)
		cp.TouchedPaths = slices.Clone(cp.TouchedPaths)
		for i, path := range cp.TouchedPaths {
			cp.TouchedPaths[i] = secrets.Redact(path, vals)
		}
		ev.ToolCallUpdate = &cp
	}
	ev.BackgroundWork = slices.Clone(ev.BackgroundWork)
	for i := range ev.BackgroundWork {
		ev.BackgroundWork[i].Name = secrets.RedactCut(ev.BackgroundWork[i].Name, vals)
	}
	if ev.PlanUpdated != nil {
		cp := provider.PlanUpdatedEvent{Steps: slices.Clone(ev.PlanUpdated.Steps)}
		for i := range cp.Steps {
			cp.Steps[i].Title = secrets.Redact(cp.Steps[i].Title, vals)
		}
		ev.PlanUpdated = &cp
	}
	if ev.RuntimeRequest != nil {
		cp := *ev.RuntimeRequest
		cp.Request.Files, cp.Edits = requestedFiles(cp.Edits, vals), nil
		if len(cp.Input) > 0 && len(vals) > 0 {
			ev.Raw = nil // As for an incomplete call above.
			r := &cp.Request
			if hide, found := secrets.CutIn(cp.Input, vals); found {
				// A part of a secret can be anywhere in what the adapter made of it.
				r.Description, r.TargetPath, r.Files = "", "", nil
				r.Reason = "The agent's request seems to end in the middle of a secret, so its details are hidden."
				r.Title, r.ToolName, r.Command = hide(r.Title), hide(r.ToolName), hide(r.Command)
			}
			r.Description = secrets.RedactCut(r.Description, vals)
			cp.Input = nil
		}
		cp.Request = redactRequest(cp.Request, vals)
		ev.RuntimeRequest = &cp
	}
	if ev.Error != nil {
		cp := *ev.Error
		// Only the end of stderr is kept, and it is part of the message.
		cp.Message = provider.HideSecrets(secrets.RedactCut(secrets.RedactTail(cp.Message, vals), vals))
		cp.Stderr = provider.HideSecrets(secrets.RedactTail(cp.Stderr, vals))
		ev.Error = &cp
	}
	if ev.TurnCompleted != nil {
		cp := *ev.TurnCompleted
		cp.Error = provider.HideSecrets(secrets.RedactCut(secrets.RedactTail(cp.Error, vals), vals))
		ev.TurnCompleted = &cp
	}
	if ev.Compacted != nil {
		cp := *ev.Compacted
		cp.Error = provider.HideSecrets(secrets.RedactCut(cp.Error, vals))
		ev.Compacted = &cp
	}
	if ev.PromptSuggestion != nil {
		cp := *ev.PromptSuggestion
		cp.Text = secrets.Redact(cp.Text, vals)
		ev.PromptSuggestion = &cp
	}
	return ev
}

// maxAdapterText is how much is kept of an output that an agent gives in one
// piece. Its adapter doesn't cut it: secrets have to be hidden before.
const maxAdapterText = 500

// filterToolInput leaves out arguments of tool calls that nobody may read
// later, before anything of ev is stored or shown.
func filterToolInput(ev provider.AgentEvent, vals map[string]string) provider.AgentEvent {
	if tc := ev.ToolCallUpdate; tc != nil && toolinput.Typing(tc.ToolName) {
		ev.Raw = nil // Not every agent repeats the name of the tool in it.
	}
	if len(ev.Raw) > 0 {
		ev.Raw = toolinput.Raw(ev.Raw)
	}
	if ev.ToolCallUpdate == nil {
		return ev
	}
	cp := *ev.ToolCallUpdate
	failed := truncateHead(cp.Error, maxAdapterText)
	if cp.Error != cp.OutputPreview && failed == truncateHead(cp.OutputPreview, maxAdapterText) {
		// The app takes the same text for one that is both. These only begin alike.
		failed = "..." + strings.ToValidUTF8(truncateTail(cp.Error, maxAdapterText-len("...")), "")
	}
	switch cp.Kind {
	case protocol.TurnItemSubagentText, protocol.TurnItemSubagentThought:
		cp.OutputPreview = cutText(cp.OutputPreview, maxSubagentText)
	default:
		cp.OutputPreview = truncateHead(cp.OutputPreview, maxAdapterText)
	}
	cp.Error = failed
	cp.InputJSON, cp.InputSummary = toolinput.Filter(cp.ToolName, cp.Kind == protocol.TurnItemMCPTool, cp.InputJSON, cp.InputSummary)
	// The name decides the above, so it is last. Some agents put the title there.
	if incomplete(&cp) {
		cp.ToolName = secrets.RedactPart(cp.ToolName, vals)
	}
	cp.ToolName = secrets.RedactCut(cp.ToolName, vals)
	ev.ToolCallUpdate = &cp
	return ev
}

func storedToolInput(name, input string) string {
	if strings.EqualFold(name, protocol.ToolExitPlan) { // A plan has a card of its own, with all of it.
		return ""
	}
	return toolinput.Stored(input)
}

// releaseHeldOutput shows what was kept back of an ended command's output: no
// more of it can come to complete a secret.
func (e *Engine) releaseHeldOutput(as *activeSession, itemID string, now time.Time) {
	var rest []heldOutput
	as.mu.Lock()
	for key, held := range as.outputRedactHeld {
		if held.itemID == itemID {
			rest = append(rest, held)
			delete(as.outputRedactHeld, key)
		}
	}
	as.mu.Unlock()
	if len(rest) == 0 {
		return
	}
	vals := e.redactValues(as.threadID)
	for _, held := range rest {
		// It can be a whole secret, that more output might have made longer.
		text := secrets.Redact(held.text, vals)
		e.showCommandOutput(as, provider.CommandOutputChunkEvent{ItemID: itemID, Stream: held.stream, Chunk: text, Offset: held.offset}, now)
	}
}

// showCommandOutput journals and publishes a piece of output with its secrets
// already hidden.
func (e *Engine) showCommandOutput(as *activeSession, co provider.CommandOutputChunkEvent, now time.Time) {
	as.mu.Lock()
	runID := as.activeRunID
	// The agent counts what it printed. Apps compare with what they have, where
	// secrets are hidden.
	co.Offset = as.outputShown[co.ItemID]
	if as.outputShown == nil {
		as.outputShown = make(map[string]int64)
	}
	as.outputShown[co.ItemID] += int64(len(co.Chunk))
	as.mu.Unlock()

	// 1. Append raw bytes to per-thread RunJournal (bypassing SQLite!).
	var jOff, jLen int64
	if j := e.store.Journal(); j != nil && len(co.Chunk) > 0 {
		jOff, jLen, _ = j.AppendToolOutput(as.threadID, runID, co.ItemID, co.Stream, co.Chunk)
	}

	// Track journal byte range on open item summary (only persisted on TurnItem update).
	as.mu.Lock()
	if item, ok := as.openItems[co.ItemID]; ok {
		if item.JournalOffset == 0 && jOff > 0 {
			item.JournalOffset = jOff
		}
		item.JournalLength += jLen
		if len(co.Chunk) > 0 {
			preview := truncateTail(item.OutputPreview+co.Chunk, maxToolPreviewBytes)
			item.OutputPreview = preview
		}
	}
	as.mu.Unlock()

	// 2. Push into CommandOutputHub (100ms coalescer + 16 KiB tail-replace).
	e.cmdHub.Append(as.threadID, co.ItemID, co.Stream, co.Chunk, co.Offset, co.Finished, co.ExitCode)

	// 3. Emit ephemeral in-memory DeltaCommandOutput (never written to SQLite).
	e.hub.PublishDelta(protocol.DeltaEvent{
		Kind:      protocol.DeltaCommandOutput,
		ThreadID:  as.threadID,
		RunID:     runID,
		Timestamp: now,
		CommandOutput: &protocol.CommandOutputDelta{
			ItemID:   co.ItemID,
			Stream:   co.Stream,
			Chunk:    co.Chunk,
			Offset:   co.Offset,
			Finished: co.Finished,
			ExitCode: co.ExitCode,
		},
	})
}

// callName is the ID that a tool call is stored and shown under.
type callName struct {
	id    string
	runID string // The run it was made in.
	ended bool
}

// nameCall gives the tool call of ev an ID of its own if the agent's name for
// it is taken: names are unique only within one process of an agent, and must
// not lead to another thread's call or an earlier one.
func (e *Engine) nameCall(ctx context.Context, as *activeSession, ev *provider.AgentEvent) {
	name := ""
	switch {
	case ev.ToolCallUpdate != nil:
		name = ev.ToolCallUpdate.ItemID
	case ev.CommandOutputChunk != nil:
		name = ev.CommandOutputChunk.ItemID
	}
	if name == "" {
		return
	}
	as.mu.Lock()
	call, known := as.calls[name]
	runID := as.activeRunID
	as.mu.Unlock()
	if !known || (call.ended && call.runID != runID && ev.ToolCallUpdate != nil) {
		call = callName{id: name, runID: runID}
		if old, err := e.store.GetTurnItem(ctx, name); err == nil && (old.ThreadID != as.threadID || old.RunID != runID) {
			call.id = "ti_" + uuid.NewString()
		}
	}
	if tc := ev.ToolCallUpdate; tc != nil {
		call.ended = tc.Phase == protocol.TurnPhaseDone || tc.Phase == protocol.TurnPhaseFailed
		cp := *tc
		cp.ItemID = call.id
		if cp.ToolCallID == "" {
			cp.ToolCallID = name
		}
		if cp.ParentID != "" {
			as.mu.Lock()
			if parent, ok := as.calls[cp.ParentID]; ok {
				cp.ParentID = parent.id
			}
			as.mu.Unlock()
		}
		ev.ToolCallUpdate = &cp
	} else {
		cp := *ev.CommandOutputChunk
		cp.ItemID = call.id
		ev.CommandOutputChunk = &cp
	}
	as.mu.Lock()
	if as.calls == nil {
		as.calls = make(map[string]callName)
	}
	as.calls[name] = call
	as.mu.Unlock()
}

func (e *Engine) handleProviderEvent(ctx context.Context, as *activeSession, ev provider.AgentEvent) {
	now := ev.Timestamp
	if now.IsZero() {
		now = e.nowFn()
	}

	partOfInput := ev.PartOfInput() // Before the input is hidden.
	redactVals := e.redactValues(as.threadID)
	ev = prepareAgentEvent(ev, redactVals)

	// Append non-output lifecycle events to per-thread RunJournal.
	journal := func(ev provider.AgentEvent) {
		j := e.store.Journal()
		if j == nil {
			return
		}
		raw, _ := json.Marshal(ev)
		as.mu.Lock()
		runID := as.activeRunID
		as.mu.Unlock()
		_, _, _ = j.Append(as.threadID, store.JournalEntry{
			Kind:      store.JournalKindEvent,
			RunID:     runID,
			Payload:   raw,
			Timestamp: now,
		})
	}
	// Pieces of text that may hold parts of a secret are journaled as shown.
	joinsPieces := len(redactVals) > 0 && (ev.Kind == provider.EventTextDelta || ev.Kind == provider.EventReasoningDelta)
	// Each part of a tool call's input has all that came before it, so a long one
	// would fill the journal with copies.
	if !joinsPieces && !partOfInput && ev.Kind != provider.EventCommandOutputChunk && ev.Kind != provider.EventHeartbeat && ev.Kind != provider.EventUsageLimits && ev.Kind != provider.EventProviderRetry {
		journal(ev)
	}

	e.nameCall(ctx, as, &ev)

	switch ev.Kind {
	case provider.EventTextDelta, provider.EventReasoningDelta:
		e.noteRetry(ctx, as, nil)
		e.confirmRunAnswers(ctx, as)
	case provider.EventToolCallUpdate:
		// A provider that exits reports the calls still open as failed. A subagent
		// may still work for an earlier turn.
		if ev.ToolCallUpdate != nil && ev.ToolCallUpdate.Phase != protocol.TurnPhaseFailed && ev.ToolCallUpdate.ParentID == "" {
			e.noteRetry(ctx, as, nil)
			e.confirmRunAnswers(ctx, as)
		}
	}

	switch ev.Kind {
	case provider.EventSessionStarted:
		if ev.SessionStarted == nil {
			return
		}
		as.mu.Lock()
		as.providerSessionID = ev.SessionStarted.ProviderSessionID
		runID := as.activeRunID
		isolated := as.isolatedWorktree || as.replaces != ""
		// Only a session that has ended a turn can start one of its own:
		// a start before that is the provider's handshake (Codex, ACP) or
		// the turn about to be dispatched.
		if runID == "" && as.followUp == nil && as.turnEnded && !as.closed {
			e.armProviderTurnLocked(as, now)
		}
		as.wakeBy = time.Time{} // This turn tells it.
		as.mu.Unlock()
		if runID != "" && !isolated {
			_ = e.updateRunStatus(ctx, runID, protocol.RunStatusRunning, ev.SessionStarted.ProviderSessionID, "", nil, nil)
		}

	case provider.EventInstructionsTold:
		as.mu.Lock()
		runID, sessionID, told := as.activeRunID, as.providerSessionID, as.instructions
		as.mu.Unlock()
		if err := e.store.SetInstructionsTold(ctx, as.threadID, runID, store.InstructionsTold{Session: sessionID, Sections: told}); err != nil {
			log.Printf("orchestrator: note the instructions of thread %s: %v", as.threadID, err)
		}

	case provider.EventBackgroundWork:
		e.backgroundWorkChanged(as, ev.BackgroundWork)
		e.liveFactsChanged(ctx, as.threadID)

	case provider.EventProviderRetry:
		e.noteRetry(ctx, as, ev.ProviderRetry)

	case provider.EventCompacting:
		e.noteTurnCompacts(ctx, as)

	case provider.EventCompacted:
		e.noteTurnCompacted(ctx, as, ev.Compacted)

	case provider.EventPermissionMode:
		// The reader classified the report against the session limit at
		// receipt. A delay in the event queue cannot change that decision.
		if as.access.State().Stopping {
			as.markStop(true)
		}
		e.liveFactsChanged(ctx, as.threadID)

	case provider.EventNotice:
		e.notice(ctx, as, ev.Notice)

	case provider.EventPlanUpdated:
		e.showPlan(ctx, as.threadID, ev.PlanUpdated)

	case provider.EventTurnStarted:
		if ev.TurnStarted == nil {
			return
		}
		as.mu.Lock()
		turnID := ev.TurnStarted.TurnID
		if turnID == "" {
			turnID = as.activeTurnID
		}
		msgID := as.activeMessageID
		runID := as.activeRunID
		as.ctrl.MarkTurnStarted(turnID)
		as.mu.Unlock()

		e.hub.PublishDelta(protocol.DeltaEvent{
			Kind:      protocol.DeltaTurnStart,
			ThreadID:  as.threadID,
			RunID:     runID,
			Timestamp: now,
			TurnStart: &protocol.TurnStartDelta{
				TurnID:    turnID,
				MessageID: msgID,
			},
		})

	case provider.EventTextDelta:
		if ev.TextDelta == nil {
			return
		}
		e.openFollowUpTurn(ctx, as)
		out := output{text: true, block: ev.TextDelta.BlockID, mid: ev.MidBlock}
		e.splitAtProviderMessageBoundary(ctx, as, ev.TextDelta.MessageID, out, redactVals)
		if ev.TextDelta.Delta != "" {
			e.splitAfterInterleavedItem(ctx, as, out, redactVals)
		}
		e.keepReplacement(ctx, as, nil)
		as.mu.Lock()
		as.resumeConfirmed = true
		as.resumeRetry = nil
		as.noteBlockLocked(out, ev.TextDelta.Delta, ev.TextDelta.Done)
		heldText := heldLen(as.textRedactHeld, redactVals)
		if id := ev.TextDelta.BlockID; id != "" && id != as.textBlocks.block {
			as.textBlockAt = as.assistantText.Len() + heldText
		}
		deltaText := as.textBlocks.next(ev.TextDelta.BlockID, ev.TextDelta.Delta, as.assistantText.String(), as.textRedactHeld)
		if len(redactVals) > 0 {
			deltaText, as.textRedactHeld = secrets.RedactStream(as.textRedactHeld+deltaText, redactVals, ev.TextDelta.Done)
		} else if as.textRedactHeld != "" {
			deltaText = as.textRedactHeld + deltaText
			as.textRedactHeld = ""
		}
		textAt := as.assistantText.Len()
		if as.toolSinceText && strings.TrimSpace(ev.TextDelta.Delta) != "" {
			as.answerAt, as.toolSinceText = textAt+heldText, false
		}
		if deltaText != "" {
			as.assistantText.WriteString(deltaText)
		}
		msgID := as.activeMessageID
		runID := as.activeRunID
		shouldFlush := ev.TextDelta.Done || now.Sub(as.lastFlush) >= streamMessageFlushPeriod
		as.unsavedText = true
		as.mu.Unlock()

		if shouldFlush {
			e.flushStreamedText(ctx, as, 0)
		}
		if joinsPieces {
			shown := *ev.TextDelta
			shown.Delta = deltaText
			piece := ev
			piece.Raw, piece.TextDelta = nil, &shown
			journal(piece)
		}
		if deltaText != "" || ev.TextDelta.Done {
			e.hub.PublishDelta(protocol.DeltaEvent{
				Kind:      protocol.DeltaTextDelta,
				ThreadID:  as.threadID,
				RunID:     runID,
				Timestamp: now,
				Text: &protocol.TextDelta{
					MessageID: msgID,
					Index:     ev.TextDelta.Index,
					Delta:     deltaText,
					Done:      ev.TextDelta.Done,
					Offset:    &textAt,
				},
			})
		}

	case provider.EventReasoningDelta:
		if ev.ReasoningDelta == nil {
			return
		}
		e.openFollowUpTurn(ctx, as)
		out := output{block: ev.ReasoningDelta.BlockID, mid: ev.MidBlock}
		e.splitAtProviderMessageBoundary(ctx, as, ev.ReasoningDelta.MessageID, out, redactVals)
		if ev.ReasoningDelta.Delta != "" {
			e.splitAfterInterleavedItem(ctx, as, out, redactVals)
		}
		e.keepReplacement(ctx, as, nil)
		as.mu.Lock()
		as.resumeConfirmed = true
		as.resumeRetry = nil
		as.noteBlockLocked(out, ev.ReasoningDelta.Delta, ev.ReasoningDelta.Done)
		if ev.ReasoningDelta.Delta != "" {
			as.noteThoughtLocked(out, redactVals)
		}
		deltaReason := as.reasonBlocks.next(ev.ReasoningDelta.BlockID, ev.ReasoningDelta.Delta, as.assistantReason.String(), as.reasonRedactHeld)
		if len(redactVals) > 0 {
			deltaReason, as.reasonRedactHeld = secrets.RedactStream(as.reasonRedactHeld+deltaReason, redactVals, ev.ReasoningDelta.Done)
		} else if as.reasonRedactHeld != "" {
			deltaReason = as.reasonRedactHeld + deltaReason
			as.reasonRedactHeld = ""
		}
		var thought *protocol.Thought
		if n := len(as.thoughts); n > 0 {
			last := as.thoughts[n-1]
			thought = &last
		}
		reasonAt := as.assistantReason.Len()
		if deltaReason != "" {
			as.assistantReason.WriteString(deltaReason)
		}
		msgID := as.activeMessageID
		runID := as.activeRunID
		shouldFlush := ev.ReasoningDelta.Done || now.Sub(as.lastFlush) >= streamMessageFlushPeriod
		as.unsavedText = true
		as.mu.Unlock()

		if shouldFlush {
			e.flushStreamedText(ctx, as, 0)
		}
		if joinsPieces {
			shown := *ev.ReasoningDelta
			shown.Delta = deltaReason
			piece := ev
			piece.Raw, piece.ReasoningDelta = nil, &shown
			journal(piece)
		}
		if deltaReason != "" || ev.ReasoningDelta.Done {
			e.hub.PublishDelta(protocol.DeltaEvent{
				Kind:      protocol.DeltaReasoningDelta,
				ThreadID:  as.threadID,
				RunID:     runID,
				Timestamp: now,
				Reasoning: &protocol.ReasoningDelta{
					MessageID: msgID,
					Index:     ev.ReasoningDelta.Index,
					Delta:     deltaReason,
					Done:      ev.ReasoningDelta.Done,
					Offset:    &reasonAt,
					Thought:   thought,
				},
			})
		}

	case provider.EventToolCallUpdate:
		if ev.ToolCallUpdate == nil {
			return
		}
		out := output{mid: ev.MidBlock}
		tc := ev.ToolCallUpdate
		if tc.ParentID == "" { // A subagent's work isn't the agent's answer, nor in its text.
			e.openFollowUpTurn(ctx, as)
			e.splitAtProviderMessageBoundary(ctx, as, tc.MessageID, out, redactVals)
		}
		as.mu.Lock()
		if as.toolsSince.IsZero() {
			as.toolsSince = cmp.Or(ev.Timestamp, now)
		}
		if tc.Phase == protocol.TurnPhaseDone && tc.ParentID == "" {
			as.wakeBy = time.Time{} // It is told along with the tool's result.
		}
		as.mu.Unlock()
		if tc.Phase == protocol.TurnPhaseDone || tc.Phase == protocol.TurnPhaseFailed {
			e.releaseHeldOutput(as, tc.ItemID, now)
		}
		as.mu.Lock()
		_, known := as.openItems[tc.ItemID]
		as.mu.Unlock()
		if !known && tc.ParentID == "" {
			e.splitAfterInterleavedItem(ctx, as, out, redactVals)
		}
		var started protocol.TurnItem
		if !known && tc.ParentID != "" {
			started, _ = e.store.GetTurnItem(ctx, tc.ParentID)
		}
		if tc.ParentID == "" {
			e.keepReplacement(ctx, as, nil)
		}
		as.mu.Lock()
		if tc.ParentID == "" {
			as.resumeConfirmed = true
			as.resumeRetry = nil
		}
		runID := as.activeRunID
		msgID := as.activeMessageID
		if started.ID != "" { // The subagent can still work after that turn.
			runID, msgID = started.RunID, started.MessageID
		}
		item, exists := as.openItems[tc.ItemID]
		if !exists {
			var place *protocol.Place
			if tc.ParentID == "" {
				if !out.mid {
					as.streamingBlock = ""
				}
				as.toolSinceText = true
				place = as.placeLocked(out, redactVals)
			}
			if msgID == as.activeMessageID {
				as.activeMsgItems++
			}
			as.itemOrdinal++
			item = &protocol.TurnItem{
				ID:         tc.ItemID,
				ThreadID:   as.threadID,
				RunID:      runID,
				MessageID:  msgID,
				Ordinal:    as.itemOrdinal,
				Kind:       tc.Kind,
				ToolCallID: tc.ToolCallID,
				Place:      place,
				ParentID:   tc.ParentID,
				CreatedAt:  now,
			}
			as.openItems[tc.ItemID] = item
		}
		if tc.Kind != "" {
			item.Kind = tc.Kind
		}
		if tc.Phase != "" {
			item.Phase = tc.Phase
		}
		if tc.ToolCallID != "" {
			item.ToolCallID = tc.ToolCallID
		}
		if tc.ToolName != "" {
			item.ToolName = tc.ToolName
		}
		if tc.Title != "" {
			item.Title = tc.Title
		}
		if tc.InputSummary != "" {
			item.InputSummary = tc.InputSummary
		}
		if tc.OutputPreview != "" {
			item.OutputPreview = truncateTail(tc.OutputPreview, maxToolPreviewBytes)
			if tc.Kind == protocol.TurnItemSubagentText || tc.Kind == protocol.TurnItemSubagentThought {
				item.OutputPreview = tc.OutputPreview
			}
		}
		if len(tc.TouchedPaths) > 0 {
			item.TouchedPaths = append([]string(nil), tc.TouchedPaths...)
		}
		if tc.ExitCode != nil {
			c := *tc.ExitCode
			item.ExitCode = &c
		}
		if tc.DurationMs > 0 {
			item.DurationMs = tc.DurationMs
		}
		if tc.Error != "" {
			item.Error = tc.Error
		}
		if item.Phase == protocol.TurnPhaseFailed && (as.stop != stopNothing || as.ctrl != nil && as.ctrl.StopRequested()) {
			item.Error, item.ExitCode = protocol.ToolStopped, nil
		}
		item.UpdatedAt = now
		if len(tc.Meta) > 0 {
			item.Meta = tc.Meta
		}
		itemCopy := *item
		if item.Phase == protocol.TurnPhaseDone || item.Phase == protocol.TurnPhaseFailed {
			delete(as.openItems, tc.ItemID)
		}
		as.mu.Unlock()

		_, _ = e.store.UpsertToolCall(ctx, itemCopy, storedToolInput(itemCopy.ToolName, tc.InputJSON))
		if itemCopy.Phase == protocol.TurnPhaseDone || itemCopy.Phase == protocol.TurnPhaseFailed {
			e.cmdHub.Finish(as.threadID, itemCopy.ID, itemCopy.ExitCode)
		}

		e.publishToolActivity(ctx, itemCopy.RunID, itemCopy, now)

	case provider.EventCommandOutputChunk:
		if ev.CommandOutputChunk == nil {
			return
		}
		co := *ev.CommandOutputChunk
		key := co.ItemID + "\x00" + co.Stream
		as.mu.Lock()
		held := as.outputRedactHeld[key]
		if held.text != "" {
			co.Chunk, co.Offset = held.text+co.Chunk, held.offset
			delete(as.outputRedactHeld, key)
		}
		if len(redactVals) > 0 {
			var kept string
			end := co.Offset + int64(len(co.Chunk))
			co.Chunk, kept = secrets.RedactStream(co.Chunk, redactVals, co.Finished)
			if kept != "" {
				if as.outputRedactHeld == nil {
					as.outputRedactHeld = make(map[string]heldOutput)
				}
				as.outputRedactHeld[key] = heldOutput{itemID: co.ItemID, stream: co.Stream, text: kept, offset: end - int64(len(kept))}
			}
		}
		as.mu.Unlock()
		if co.Chunk != "" || co.Finished || ev.CommandOutputChunk.Chunk == "" {
			e.showCommandOutput(as, co, now)
		}

	case provider.EventRuntimeRequest:
		if ev.RuntimeRequest != nil {
			e.handleAgentRequest(ctx, as, ev.RuntimeRequest.Request, now)
		}

	case provider.EventSteered:
		if ev.Steered != nil && as.ctrl != nil {
			as.ctrl.AckSteer(ev.Steered.SteerID)
		}
		if ev.Steered != nil {
			as.takeLedgerNotification(ev.Steered.SteerID)
			e.noteSteerConfirmed(as, ev.Steered.SteerID)
			e.consumeFollowUpSteer(as, ev.Steered.SteerID)
			e.splitAssistantMessageAtSteer(ctx, as, ev.Steered.SteerID, false, redactVals)
			e.clearSteerMessage(ctx, ev.Steered.SteerID)
			e.confirmAnswerSteer(ctx, ev.Steered.SteerID)
			e.newsRead(ctx, as.threadID, &e.steeredNews, ev.Steered.SteerID)
		}

	case provider.EventSteerDropped:
		if ev.SteerDropped == nil || e.closed.Load() {
			return
		}
		st := ev.SteerDropped.Steer
		var attIDs []string
		for _, a := range st.Attachments {
			attIDs = append(attIDs, a.ID)
		}
		// The runtime drops a steer on Stop (cancel_queued), session end or
		// refusal; none of these should restart work, so it always waits in
		// the queue. A run held for its follow-up turn ends first, and the
		// steer is queued only once that run's drain has dequeued, so the
		// drain cannot send it right away.
		mode := steerQueueMode(as.takeLedgerNotification(st.ID))
		ctrl := as.ctrl
		answer := e.isAnswerSteer(st.ID)
		stopped := ctrl != nil && ctrl.StopRequested()
		if answer {
			// An answer goes first in that drain, unlike other steers.
			e.takeBackAnswer(ctx, st.ID, stopped)
		}
		dequeued := e.disarmSteer(as, st.ID)
		e.clearSteerMessage(ctx, st.ID)
		_, news := e.steeredNews.Load(st.ID)
		as.mu.Lock()
		stopEpoch := as.runStopEpoch
		as.mu.Unlock()
		requeue := func() {
			if news {
				e.workersWG.Go(func() { e.newsNotSteered(as.threadID, st.ID, stopEpoch) })
				return
			}
			if answer {
				if !stopped {
					e.workersWG.Go(func() { e.deliverAnswers(context.Background(), as.threadID, answerWaits) })
				}
				return
			}
			if err := e.enqueueSteerRedispatch(startedFor(context.Background(), as.steersBy(st.ID)), as.threadID, st.ID, st.Text, attIDs, mode); err != nil && ctrl != nil {
				// Keep it in the ledger: the session-end drain re-dispatches it.
				ctrl.RecordSteer(st.ID, st.Text, st.Attachments)
			}
		}
		select {
		case <-dequeued:
			requeue()
		default:
			// The drain waits on the thread lock; the pump must not.
			e.workersWG.Go(func() {
				<-dequeued
				requeue()
			})
		}

	case provider.EventUsageUpdate:
		if ev.UsageUpdate == nil {
			return
		}
		as.mu.Lock()
		u := ev.UsageUpdate.Usage
		as.latestUsage = &u
		prev := as.latestContext
		prevHasCompactAt, prevCompactAt := as.hasLastCompactAt, as.lastCompactAt
		idle := as.activeRunID == ""
		if ev.UsageUpdate.ContextUsage != nil {
			cu := *ev.UsageUpdate.ContextUsage
			cu.Segments = slices.Clone(cu.Segments)
			as.latestContext = &cu
			if cu.LimitTokens > 0 {
				as.hasLastCompactAt = true
				as.lastCompactAt = cu.CompactAtTokens
			}
		}
		if !ev.UsageUpdate.CacheExpires.IsZero() {
			as.latestCacheExpires = ev.UsageUpdate.CacheExpires.UTC()
		} else if as.providerID == provider.ClaudeDriverID && (ev.UsageUpdate.ContextUsage != nil || u.InputTokens > 0 || u.CacheReadTokens > 0 || u.CacheWriteTokens > 0) {
			as.latestCacheExpires = time.Time{}
		}
		as.mu.Unlock()
		if cu := ev.UsageUpdate.ContextUsage; cu != nil {
			_ = e.store.UpdateThreadContextUsage(ctx, as.threadID, cu)
			// A turn's end pushes the thread to the UI, but an update after it
			// (a get_context_usage answer, an idle compaction) or a mid-turn
			// threshold change would wait for the next turn without a hint.
			changed := prev == nil || prev.UsedTokens != cu.UsedTokens || prev.LimitTokens != cu.LimitTokens || prev.CompactAtTokens != cu.CompactAtTokens || !slices.Equal(prev.Segments, cu.Segments)
			compactAtMoved := prevHasCompactAt && cu.LimitTokens > 0 && prevCompactAt != cu.CompactAtTokens
			if changed && (idle || compactAtMoved) {
				var projectID string
				if thread, err := e.store.GetThread(ctx, as.threadID); err == nil {
					projectID = thread.ProjectID
				}
				e.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, as.threadID, protocol.HintScopes{ProjectID: projectID, ThreadID: as.threadID})
			}
		}

	case provider.EventError:
		if ev.Error == nil {
			return
		}
		if ev.Error.Fatal {
			said := ev.Error.Stderr
			if strings.TrimSpace(said) == "" {
				said = ev.Error.Message
			}
			if e.tryResumeFallback(as, nil, said) {
				return
			}
			outcome, errMsg := e.whyTurnEnded(as, "error", ev.Error.Message)
			e.settleTurnTerminal(ctx, as, outcome, errMsg, nil)
		}

	case provider.EventTurnCompleted:
		if ev.TurnCompleted == nil {
			return
		}
		as.mu.Lock()
		late, ended := as.turnUnsent, as.turnLocked()
		as.mu.Unlock()
		if late {
			return // Of an earlier turn, whose run has ended without it.
		}
		if e.afterTurnEndSeen != nil {
			e.afterTurnEndSeen()
		}
		// A turn that ends properly with an error, such as a used-up plan, is
		// no reason to give up its conversation.
		outcome, errMsg := e.whyTurnEnded(as, ev.TurnCompleted.Outcome, ev.TurnCompleted.Error)
		errored := outcome == "error"
		if errored &&
			(provider.SaysSessionGone(errMsg) || strings.Contains(strings.ToLower(errMsg), "failed to resume session")) &&
			e.tryResumeFallback(as, &ended, errMsg) {
			return
		}
		// The provider answers queued steers in a turn of its own after this
		// one. After a clean end, keep them pending so the settle holds the run
		// open for that follow-up turn, even if output from a later provider
		// message already cleared them; the held run replaces the guess made
		// at that boundary, so it leaves no late reopen. An errored run ends as
		// failed; the reply then lands in a new run.
		queued := ev.TurnCompleted.QueuedSteerIDs
		if len(queued) > 0 && !errored {
			as.mu.Lock()
			if as.turnLocked() != ended {
				as.mu.Unlock()
				return
			}
			for _, id := range queued {
				if !slices.Contains(as.pendingSteerIDs, id) {
					as.pendingSteerIDs = append(as.pendingSteerIDs, id)
				}
			}
			as.inferredSteerRunID, as.inferredSteerIDs = "", nil
			as.pendingSteerID = as.pendingSteerIDs[len(as.pendingSteerIDs)-1]
			as.mu.Unlock()
		}
		if !errored {
			queued = nil
		}
		e.settleTurn(ctx, as, &ended, outcome, errMsg, ev.TurnCompleted.Usage, true, queued)

	case provider.EventPromptSuggestion:
		e.handleProviderPromptSuggestion(ctx, as, ev)

	case provider.EventUsageLimits:
		e.noteUsage(ctx, as, ev.UsageLimits)

	case provider.EventHeartbeat:
		// Liveness signal only — never triggers a stall timeout.
	}
}

// userStop is what the user's stop ends.
type userStop int

const (
	stopNothing userStop = iota
	stopTurn
	stopSession // With its process, so also any turn that begins meanwhile.
)

// markStop marks what the user stops. The returned function takes that back, if
// the stop can't be carried out.
func (as *activeSession) markStop(teardown bool) (unmark func()) {
	if as == nil {
		return func() {}
	}
	as.mu.Lock()
	defer as.mu.Unlock()
	before := as.stop
	if as.lowerCancel != nil {
		as.lowerCancel()
	}
	if teardown {
		as.stop = stopSession
	} else {
		as.stop = max(as.stop, stopTurn)
	}
	return func() {
		as.mu.Lock()
		defer as.mu.Unlock()
		as.stop = before
	}
}

// turnBeginsLocked forgets the stop of the turn before.
func (as *activeSession) turnBeginsLocked() {
	if as.stop == stopTurn {
		as.stop = stopNothing
	}
}

// whyTurnEnded tells the user's stop from an end by the provider. Providers say
// "interrupted" also of a turn that they canceled themselves, which has failed
// like any other, and "aborted" if the user's stop ended their process too.
func (e *Engine) whyTurnEnded(as *activeSession, outcome, errMsg string) (string, string) {
	as.mu.Lock()
	stopped, ctrl := as.stop != stopNothing, as.ctrl
	as.mu.Unlock()
	switch {
	case stopped && (outcome == "aborted" || outcome == "interrupted"):
		return "interrupted", ""
	case e.closed.Load() && (outcome == "aborted" || outcome == "interrupted" || outcome == "error"):
		return "aborted", protocol.RunErrorRestarted // Shutdown ended the agent.
	case outcome == "interrupted" && ctrl != nil && !ctrl.StopRequested(): // Nor by a message that interrupts.
		return "error", cmp.Or(errMsg, "The provider canceled the turn.")
	}
	return outcome, errMsg
}

// settleTurnTerminal guarantees EVERY exit path (settled, interrupted, aborted,
// error, unexpected process exit) flushes the assistant message, settles ALL
// open tool calls & pending requests, updates run/thread projections, records
// UsageLedger, enqueues decoupled async checkpoint.capture, and drains the
// next queued message.
func (e *Engine) settleTurnTerminal(ctx context.Context, as *activeSession, outcome, errMsg string, finalUsage *protocol.TokenUsage) {
	e.settleTurn(ctx, as, nil, outcome, errMsg, finalUsage, true, nil)
}

// settleTurn is settleTurnTerminal; drain is false when the caller is about
// to start a turn itself, so the queue must not race it. ended, if set, is the
// turn whose result this is: if as has gone on to another one, that isn't over.
// queued are the steers that the provider answers after a turn that failed.
func (e *Engine) settleTurn(ctx context.Context, as *activeSession, ended *turnRef, outcome, errMsg string, finalUsage *protocol.TokenUsage, drain bool, queued []string) {
	now := e.nowFn()
	if outcome == "settled" || outcome == "completed" || outcome == "" {
		e.keepReplacement(ctx, as, ended)
	}

	redactVals := e.redactValues(as.threadID)
	errMsg = provider.HideSecrets(secrets.Redact(errMsg, redactVals))

	stored := as.lockText()
	defer stored()
	as.mu.Lock()
	if ended != nil && *ended != as.turnLocked() {
		as.mu.Unlock()
		return
	}
	runID := as.activeRunID
	if runID == "" {
		stored()
		// A follow-up turn that ended without output finishes the run still
		// waiting for one.
		fu := takeFollowUpLocked(as)
		if fu != nil {
			defer e.awaitFollowUpRunLocked(as, queued)()
		}
		if fu == nil || fu.finish == nil {
			as.mu.Unlock()
			// A follow-up turn with no run to finish (a provider-started turn,
			// or a steer's follow-up after its run had already finished) ended
			// without output. Like a run, it drains the queue only when it
			// ended cleanly: an interrupted or aborted one was stopped for
			// input that starts its own turn, and a failed one must not
			// dispatch more input on its own.
			if fu != nil && drain && (outcome == "settled" || outcome == "completed" || outcome == "") {
				e.drainAfterProviderTurn(as, fu.stopEpoch)
			}
			return
		}
		// Settling until the run's end is published, so an interrupt waiting
		// on this turn doesn't start the next one before it.
		as.settling = true
		defer e.endTurn(as.threadID)()
		as.mu.Unlock()
		// An interrupted follow-up turn was stopped for input that starts a
		// turn of its own: draining the queue would steer into that turn.
		fu.finish(outcome, errMsg, drain && outcome != "interrupted")
		as.mu.Lock()
		as.settling = false
		as.mu.Unlock()
		return
	}
	msgID := as.activeMessageID
	turnID := as.activeTurnID
	turnOrdinal := as.turnOrdinal
	isolatedWorktree := as.isolatedWorktree
	managedSubagent := as.managedSubagent
	runStopEpoch := as.runStopEpoch
	providerSessionID := as.providerSessionID
	if isolatedWorktree || as.replaces != "" {
		providerSessionID = ""
	}
	var trailingText, trailingReason string
	textAt, reasonAt := as.assistantText.Len(), as.assistantReason.Len()
	if as.textRedactHeld != "" {
		trailingText = secrets.Redact(as.textRedactHeld, redactVals)
		as.assistantText.WriteString(trailingText)
		as.textRedactHeld = ""
	}
	if as.reasonRedactHeld != "" {
		trailingReason = secrets.Redact(as.reasonRedactHeld, redactVals)
		as.assistantReason.WriteString(trailingReason)
		as.reasonRedactHeld = ""
	}
	textSnap := as.assistantText.String()
	reasonSnap := as.assistantReason.String()
	thoughts := slices.Clone(as.thoughts)
	answerAt := as.answerAt
	if len(redactVals) > 0 {
		textSnap = secrets.Redact(textSnap, redactVals)
		reasonSnap = secrets.Redact(reasonSnap, redactVals)
	}
	usage := finalUsage
	if usage == nil {
		usage = as.latestUsage
	}
	cacheExpires := as.latestCacheExpires
	completed := outcome == "settled" || outcome == "completed" || outcome == ""
	openItems := make([]protocol.TurnItem, 0, len(as.openItems))
	for id, it := range as.openItems {
		if completed && it.ParentID != "" {
			continue // Its subagent works on in the background, and the provider tells its end.
		}
		openItems = append(openItems, *it)
		delete(as.openItems, id)
	}
	openReqs := make([]protocol.RuntimeRequest, 0, len(as.openRequests))
	for _, rq := range as.openRequests {
		openReqs = append(openReqs, rq)
	}

	compaction := as.takeCompactionLocked()
	// Don't leave the chat on the wrong side if this turn ends during a hiccup.
	var writePoolNotice func()
	if as.poolNotices.pending != nil && as.poolNotices.runID == runID {
		as.poolNotices.pending.Stop()
		writePoolNotice = e.recordPoolSwitchLocked(as, !as.poolNotices.shared, now)
	}
	as.retry = nil
	heard := as.takeUnconfirmedLocked()
	as.activeRunID = ""
	as.activeMessageID = ""
	as.activeTurnID = ""
	as.turnEnded = true
	as.idleSince = now
	as.settling = true
	defer e.endTurn(as.threadID)()
	as.resumeRetry = nil
	as.lastSettledRunID = ""
	if completed {
		as.resumeConfirmed = true
		as.lastSettledRunID = runID
		as.lastSettledAt = now
	}
	// A steer still unanswered may be answered as a follow-up turn: hold the
	// run's end until it comes.
	var fu *followUpTurn
	if drain && as.pendingSteerID != "" && as.lastSettledRunID != "" && !as.closed {
		ids := as.pendingSteerIDs
		fu = &followUpTurn{runID: runID, steerID: ids[0], extraSteers: append([]string(nil), ids[1:]...)}
		as.followUp = fu
	}
	defer e.awaitFollowUpRunLocked(as, queued)()
	if as.stoppedRunID == runID { // Nor does work count that it reported since.
		as.stoppedAt, as.wakeBy = time.Now(), time.Time{}
	}
	// Work in the background holds it open too, see background.go.
	var held *waitingRun
	if drain && as.lastSettledRunID != "" && !as.closed && !isolatedWorktree && (!as.wakeBy.IsZero() || e.workLeftLocked(as) > 0) {
		held = &waitingRun{runID: runID, stopEpoch: runStopEpoch, managedSubagent: managedSubagent, since: time.Now()}
		as.held = held
	}
	as.wakeBy = time.Time{}
	if held != nil {
		as.wakeBy = held.since.Add(e.followUpWindow)
	}
	clearPendingSteerLocked(as)
	runUsage := addTokenUsage(as.reopenBaseUsage, usage)
	as.reopenBaseUsage = nil
	as.openRequests = make(map[string]protocol.RuntimeRequest)
	if as.ctrl != nil {
		as.ctrl.EndTurn()
	}
	as.mu.Unlock()
	clearSettling := sync.OnceFunc(func() {
		as.mu.Lock()
		as.settling = false
		as.mu.Unlock()
	})
	defer clearSettling()
	if writePoolNotice != nil {
		writePoolNotice()
	}
	if completed { // Otherwise the next turn gets them too.
		for _, via := range heard {
			e.settleAnswer(ctx, via, store.AnswerDelivered)
		}
	}

	e.syncKeepAwake()

	// Map outcome to RunStatus, Message status, and TurnEnd outcome.
	var runStatus protocol.RunStatus
	var msgStatus string
	var turnOutcome string
	var threadStatus protocol.ThreadStatus
	switch outcome {
	case "settled", "completed", "":
		runStatus = protocol.RunStatusCompleted
		msgStatus = "complete"
		turnOutcome = "settled"
		threadStatus = protocol.ThreadStatusIdle
	case "interrupted":
		runStatus = protocol.RunStatusInterrupted
		msgStatus = "aborted"
		turnOutcome = "aborted"
		threadStatus = protocol.ThreadStatusIdle
	case "aborted":
		runStatus = protocol.RunStatusAborted
		msgStatus = "aborted"
		turnOutcome = "aborted"
		threadStatus = protocol.ThreadStatusIdle
	default:
		runStatus = protocol.RunStatusFailed
		msgStatus = "error"
		turnOutcome = "error"
		threadStatus = protocol.ThreadStatusError
	}

	// 1. Flush any held stream tail deltas and final assistant message.
	// If a run failed before emitting any assistant text, surface the error
	// message visibly in the assistant message so live clients and reloads
	// never see an empty/silent failed turn.
	var errorMsgHintOp protocol.HintOp
	if runStatus == protocol.RunStatusFailed && strings.TrimSpace(textSnap) == "" && strings.TrimSpace(errMsg) != "" {
		if msgID != "" {
			errText := formatRunErrorText(errMsg)
			textSnap = errText
			trailingText = errText
			errorMsgHintOp = protocol.HintUpdate
		} else {
			createdID, errText, hintOp := e.ensureRunErrorMessage(ctx, as.threadID, as.modelID, runID, errMsg, now)
			if createdID != "" {
				msgID = createdID
				textSnap = errText
				trailingText = errText
				errorMsgHintOp = hintOp
			}
		}
	}
	if trailingText != "" {
		e.hub.PublishDelta(protocol.DeltaEvent{
			Kind:      protocol.DeltaTextDelta,
			ThreadID:  as.threadID,
			RunID:     runID,
			Timestamp: now,
			Text: &protocol.TextDelta{
				MessageID: msgID,
				Delta:     trailingText,
				Done:      true,
				Offset:    &textAt,
			},
		})
	}
	if trailingReason != "" {
		e.hub.PublishDelta(protocol.DeltaEvent{
			Kind:      protocol.DeltaReasoningDelta,
			ThreadID:  as.threadID,
			RunID:     runID,
			Timestamp: now,
			Reasoning: &protocol.ReasoningDelta{
				MessageID: msgID,
				Delta:     trailingReason,
				Done:      true,
				Offset:    &reasonAt,
			},
		})
	}
	// Nothing else of the turn's end comes before its text is stored.
	ctx = context.WithoutCancel(ctx)
	lastID := msgID
	if errorMsgHintOp == protocol.HintInsert {
		lastID = "" // It is stored.
	}
	err := e.flushAssistantMessage(ctx, as, runID, lastID, msgStatus, textSnap, reasonSnap, thoughts, usage)
	stored() // Others may go on, also if it isn't.
	if err != nil && !e.untilStored(as, runID, func() error { return e.storeText(ctx, runID, protocol.Message{}) }) {
		return
	}

	e.dropCompactionNote(ctx, as.threadID, compaction)

	// 2. Settle ALL open tool items so no spinner stays stuck forever.
	itemTerminalPhase := protocol.TurnPhaseDone
	if runStatus == protocol.RunStatusFailed || runStatus == protocol.RunStatusAborted || runStatus == protocol.RunStatusInterrupted {
		itemTerminalPhase = protocol.TurnPhaseFailed
	}
	for _, item := range openItems {
		item.Phase = itemTerminalPhase
		switch {
		case runStatus == protocol.RunStatusInterrupted:
			item.Error, item.ExitCode = protocol.ToolStopped, nil
		case itemTerminalPhase == protocol.TurnPhaseFailed && item.Error == "":
			item.Error = firstNonEmpty(errMsg, "turn ended before tool completed")
		}
		item.UpdatedAt = now
		_, _ = e.store.UpsertTurnItem(ctx, item)
		e.cmdHub.Finish(as.threadID, item.ID, item.ExitCode)
		e.hub.PublishDelta(protocol.DeltaEvent{
			Kind:      protocol.DeltaToolActivity,
			ThreadID:  as.threadID,
			RunID:     runID,
			Timestamp: now,
			ToolActivity: &protocol.ToolActivityDelta{
				ItemID:   item.ID,
				Kind:     item.Kind,
				Phase:    item.Phase,
				Title:    item.Title,
				ToolName: item.ToolName,
				Preview:  item.OutputPreview,
				Error:    item.Error,
			},
		})
	}

	// 3. Cancel any still-pending runtime requests for this run.
	for _, rq := range openReqs {
		current, err := e.store.GetRuntimeRequest(ctx, rq.ID)
		if err == nil && current.Status == protocol.RequestStatusPending && !e.outlives(current) {
			if err := e.closeUnanswered(ctx, current); errors.Is(err, store.ErrNotFound) {
				continue // answered just now
			}
			current.Status = protocol.RequestStatusDismissed
			current.ResolvedAt = &now
			e.hub.PublishDelta(protocol.DeltaEvent{
				Kind:           protocol.DeltaRuntimeRequest,
				ThreadID:       as.threadID,
				RunID:          runID,
				Timestamp:      now,
				RuntimeRequest: &protocol.RuntimeRequestDelta{Request: current},
			})
		}
	}

	e.withdrawAsksOf(ctx, as.threadID, runID)

	// 4. Update Run + Thread projections in SQLite.
	// Preserve waiting / needs_attention when persistent runtime requests
	// (such as non-blocking clarify_questions cards) remain pending.
	needsAttention := false
	if pendingReqs, perr := e.store.ListRuntimeRequests(ctx, protocol.RequestListParams{
		ThreadID: as.threadID,
		Status:   protocol.RequestStatusPending,
	}); perr == nil && len(pendingReqs) > 0 {
		needsAttention = true
		if threadStatus != protocol.ThreadStatusError {
			threadStatus = protocol.ThreadStatusWaiting
		}
	}
	// Reopen a snoozed thread before UpdateRunStatus publishes it idle, so
	// observers never see an idle thread that is still snoozed.
	thread, _ := e.store.GetThread(context.WithoutCancel(ctx), as.threadID)
	if !isolatedWorktree {
		e.flushTurnDrive(ctx, thread, runID)
	}
	superseded := thread.ActiveRunID != "" && thread.ActiveRunID != runID
	if superseded && runStatus == protocol.RunStatusCompleted {
		e.carryRun(as.threadID, runID)
	}
	if !superseded && (thread.Disposition == protocol.DispositionSnoozed || thread.SnoozedUntil != nil) {
		open := protocol.DispositionOpen
		if updated, uerr := e.store.UpdateThread(ctx, protocol.ThreadUpdateParams{
			ID:          as.threadID,
			Disposition: &open,
			ClearSnooze: true,
		}); uerr == nil {
			thread = updated
		}
	}
	// A follow-up, like background work, ends this turn but keeps the
	// run recoverable until we can commit its run_end.
	update := store.RunUpdate{ID: runID, Status: runStatus, ProviderSessionID: providerSessionID,
		Error: errMsg, Usage: runUsage, CompletedAt: &now, ThreadStatus: threadStatus, NeedsAttention: needsAttention}
	if fu != nil || held != nil {
		update.Status, update.CompletedAt = protocol.RunStatusWaiting, nil
		if held != nil && !needsAttention {
			update.ThreadStatus = protocol.ThreadStatusBackground
		}
	}
	update.Answer = answerFrom(textSnap, answerAt)
	if !superseded {
		update.TurnEndedAt = &now
		if runStatus == protocol.RunStatusCompleted && !cacheExpires.IsZero() {
			ce := cacheExpires.UTC()
			update.CacheExpires = &ce
		}
	}
	if runStatus == protocol.RunStatusFailed {
		e.noteRunLimit(ctx, as, runID, errMsg)
	}
	// Commit the run, the end events and the asynchronous checkpoint
	// request together. Git capture itself can take longer.
	turnEndDelta := protocol.DeltaEvent{
		Kind:      protocol.DeltaTurnEnd,
		ThreadID:  as.threadID,
		RunID:     runID,
		Timestamp: now,
		TurnEnd: &protocol.TurnEndDelta{
			TurnID:    turnID,
			MessageID: msgID,
			Outcome:   turnOutcome,
			Usage:     usage,
		},
	}
	threadHint := protocol.HintEvent{
		Table:     protocol.TableThreads,
		Op:        protocol.HintUpdate,
		EntityID:  as.threadID,
		Scopes:    protocol.HintScopes{ProjectID: thread.ProjectID, ThreadID: as.threadID, RunID: runID},
		Timestamp: now,
	}

	if !isolatedWorktree {
		update.Checkpoint = e.checkpointRequest(checkpointCaptureEffectPayload{ThreadID: as.threadID, RunID: runID, TurnIndex: turnOrdinal, WorktreePath: as.cwd, Folder: as.folder}, now)
	}

	if !e.commitEnd(ctx, as, update, threadHint, turnEndDelta) {
		return
	}

	// 5. Record UsageLedger if token usage was reported.
	if usage != nil && (usage.TotalTokens > 0 || usage.InputTokens > 0 || usage.OutputTokens > 0) {
		u := *usage
		if u.TotalTokens == 0 {
			u.TotalTokens = u.InputTokens + u.OutputTokens + u.ReasoningTokens
		}
		_, usageErr := e.store.RecordUsage(ctx, store.UsageRecord{
			ThreadID:   as.threadID,
			RunID:      runID,
			ProjectID:  thread.ProjectID,
			ProviderID: as.providerID,
			ModelID:    as.modelID,
			Usage:      u,
			RecordedAt: now,
		})
		if usageErr != nil && e.closed.Load() {
			e.shutdownFailed.Store(true)
		}
	}

	// 6. Append synthetic Done entry to RunJournal (flushes immediately).
	journalDone := func(outcome string) {
		if j := e.store.Journal(); j != nil {
			donePayload, _ := json.Marshal(map[string]any{"outcome": outcome, "status": runStatus, "error": errMsg})
			_, _, _ = j.Append(as.threadID, store.JournalEntry{
				Kind:      store.JournalKindDone,
				RunID:     runID,
				Payload:   donePayload,
				Timestamp: now,
			})
		}
	}
	journalDone(turnOutcome)

	if errorMsgHintOp != "" && msgID != "" {
		e.EmitHint(ctx, protocol.TableMessages, errorMsgHintOp, msgID, protocol.HintScopes{
			ProjectID: thread.ProjectID,
			ThreadID:  as.threadID,
			RunID:     runID,
		})
	}
	clearSettling()

	if held != nil {
		held.thread = thread
		as.mu.Lock()
		if fu != nil && as.followUp == fu && !as.stoppedAt.After(held.since) { // First for the answer to the steer.
			e.waitBehind(as, fu, held)
			e.armFollowUpLocked(as, fu)
			as.mu.Unlock()
			return
		}
		if fu != nil && fu.dequeued != nil { // Its steer was refused meanwhile.
			held.dequeued = func() { close(fu.dequeued) }
		}
		as.mu.Unlock()
		if e.beforeHold != nil {
			e.beforeHold()
		}
		e.holdRun(as, held)
		return
	}
	if fu != nil {
		finish := func(outcome, said string, drain bool) {
			ctx := context.Background()
			dequeued := func() {
				as.mu.Lock()
				done := fu.dequeued
				as.mu.Unlock()
				if done != nil {
					close(done)
				}
			}
			if outcome == "error" || outcome == "interrupted" {
				now, runStatus, errMsg = e.nowFn(), protocol.RunStatusFailed, said
				if outcome == "interrupted" {
					outcome, runStatus = "aborted", protocol.RunStatusInterrupted
				}
				if runStatus == protocol.RunStatusFailed {
					e.noteRunLimit(ctx, as, runID, errMsg)
				}
				threadHint.Timestamp = now
			}
			final := store.RunUpdate{ID: runID, Status: runStatus, Error: errMsg, CompletedAt: &now}
			if needsAttention {
				final.ThreadStatus, final.NeedsAttention = protocol.ThreadStatusWaiting, true
			}
			stored := e.commitEnd(ctx, as, final, threadHint)
			as.release(fu.wait)
			if !stored {
				dequeued()
				return
			}
			if outcome == "error" || outcome == "aborted" {
				journalDone(outcome)
			}
			e.finishSettledRun(ctx, as, thread, runID, runStatus, errMsg, needsAttention, drain, runStopEpoch, managedSubagent, dequeued)
		}
		if e.beforeFollowUpFinishSet != nil {
			e.beforeFollowUpFinishSet()
		}
		as.mu.Lock()
		armed := as.followUp == fu
		if armed {
			fu.finish = finish
			e.armFollowUpLocked(as, fu)
		}
		as.mu.Unlock()
		if !armed {
			// A taker (dispatch, stop, exit, or a rejected steer) took the
			// follow-up before it could finish. Only a rejected steer asks for
			// the queue drain.
			finish("settled", "", fu.drainOnFinish)
		}
		return
	}
	e.finishSettledRun(ctx, as, thread, runID, runStatus, errMsg, needsAttention, drain, runStopEpoch, managedSubagent, nil)
}

// commitEnd retries one transaction. A restart can see either a live run
// or its end with the same events and checkpoint request as a live app.
func (e *Engine) commitEnd(ctx context.Context, as *activeSession, update store.RunUpdate, hint protocol.HintEvent, events ...protocol.DeltaEvent) bool {
	update.ThreadHint = &hint
	req := store.CommitRequest{ThreadID: as.threadID, RunUpdate: &update}
	for _, ev := range events {
		raw, _ := json.Marshal(ev)
		req.Events = append(req.Events, store.EventInput{ThreadID: as.threadID, RunID: update.ID, EventType: string(protocol.RealtimeDelta), Payload: raw, OccurredAt: ev.Timestamp})
	}
	var res store.CommitResult
	ok := e.untilStored(as, update.ID, func() error {
		var err error
		res, err = e.commitRun(ctx, req)
		return err
	})
	if !ok || len(res.Events) == 0 { // Deleted, or already ended by Stop.
		return false
	}
	e.publishCommit(req.ThreadID, res, e.publishStored)
	return true
}

func (e *Engine) commitRun(ctx context.Context, req store.CommitRequest) (store.CommitResult, error) {
	var res store.CommitResult
	err := e.withUnstored(req.RunUpdate.ID, func(texts []protocol.Message) error {
		req.RunUpdate.Texts = texts
		var err error
		res, err = e.store.EventSink().Commit(ctx, req)
		return err
	})
	return res, err
}

func (e *Engine) publishStored(events []store.StoredEvent) {
	for _, event := range events {
		if ev, ok := StoredEventToRealtime(event); ok && event.Seq != 0 {
			e.hub.Publish(ev)
		}
	}
}

// finishSettledRun runs the work that follows a run's end: run-end hooks, the
// idle-compaction check, and, with drain, draining the next queued message.
// dequeued, if set, runs once that drain has taken the message, or right away
// when there is no drain. After a run that didn't complete, only what was to
// interrupt it goes out, see sendAskedLocked.
func (e *Engine) finishSettledRun(ctx context.Context, as *activeSession, thread protocol.Thread, runID string, runStatus protocol.RunStatus, errMsg string, needsAttention, drain bool, runStopEpoch uint64, managedSubagent bool, dequeued func()) {
	if runStatus == protocol.RunStatusCompleted {
		e.newsRead(ctx, as.threadID, &e.newsRuns, runID)
	}

	// Notify automation scheduler and registered run-end hooks.
	e.notifyThreadRunEnd(as.threadID, runID, runStatus, errMsg)

	// Re-evaluate automatic idle compaction window after turn completion.
	e.NotifyThreadChanged(as.threadID)

	// 8. Auto-drain next queued message when the turn settled cleanly, or launch
	// fallback prompt prediction for non-native providers (e.g. Antigravity ACP).
	if drain && runStatus == protocol.RunStatusCompleted && !as.access.State().Stopping && !e.closed.Load() {
		e.drainNextQueued(as.threadID, thread.ProjectID, runID, runStopEpoch, managedSubagent, func(drained bool) {
			if dequeued != nil {
				dequeued()
			}
			if !drained && !needsAttention && e.promptSuggestionsEnabled.Load() && isPromptSuggestionEligible(thread) {
				if adapter, aerr := e.registry.Get(as.providerID); aerr == nil && adapter != nil && !adapter.Capabilities().PromptSuggestions {
					e.predictPromptSuggestionFallback(as, thread, runID)
				}
			}
			e.runFinished()
		})
		return
	}
	if dequeued != nil {
		dequeued()
	}
	e.sendWhatWasAsked(as.threadID)
	if drain && (runStatus == protocol.RunStatusFailed || runStatus == protocol.RunStatusAborted) {
		e.workersWG.Go(func() { e.deliverAnswers(context.Background(), as.threadID, answerSteers) })
	}
	e.runFinished()
}

func (e *Engine) runFinished() {
	if e.afterRunFinish != nil {
		e.afterRunFinish()
	}
}

// HoldQueues has what the user queued before this start of the daemon wait until they
// send something in its thread. The turn that was cut off goes on without it.
func (e *Engine) HoldQueues(ctx context.Context) error { return e.store.HoldQueued(ctx) }

// releaseQueue ends that wait. The caller holds the thread's lock.
func (e *Engine) releaseQueue(ctx context.Context, threadID string) {
	released, err := e.store.ReleaseQueued(ctx, threadID)
	if err != nil {
		log.Printf("orchestrator: release the queue of thread %s: %v", threadID, err)
	}
	if released {
		e.EmitHint(ctx, protocol.TableQueuedMessages, protocol.HintUpdate, "", protocol.HintScopes{ThreadID: threadID})
	}
}

// drainNextQueued dispatches the thread's next queued message, then calls
// done, if set, reporting whether there was one. It dequeues under the thread
// lock, so a send that saw the thread busy has written its queued row first
// rather than landing after the drain with nothing left to drain it. It also
// verifies StopThread did not win since the run started, and commits the
// promoted turn under the same thread lock. It runs
// on its own goroutine: callers include the session's event pump and holders
// of the thread lock.
func (e *Engine) drainNextQueued(threadID, projectID, afterRunID string, runStopEpoch uint64, managedSubagent bool, done func(drained bool)) {
	drained := e.endTurn(threadID)
	e.workersWG.Go(func() {
		ctx := context.Background()
		defer e.threadLocks.Lock(threadID)()
		defer drained()
		var next *protocol.QueuedMessage
		told := false
		if !e.closed.Load() {
			allow := e.threadStopEpoch(threadID) == runStopEpoch
			if allow && managedSubagent {
				if th, err := e.store.GetThread(ctx, threadID); err != nil || th.Archived || th.ActiveRunID != "" || th.Status == protocol.ThreadStatusWorking {
					allow = false
				} else if afterRunID != "" {
					if r, err := e.store.GetRun(ctx, afterRunID); err != nil || r.Status != protocol.RunStatusCompleted {
						allow = false
					}
				}
			}
			if allow {
				// The user's answers to cards go before all that is queued.
				if owed, _ := e.store.OwedAnswers(ctx, threadID); slices.ContainsFunc(owed, func(r protocol.RuntimeRequest) bool { return !dismissed(r) }) {
					if done != nil {
						done(true)
					}
					_, _ = e.deliverAnswersLocked(ctx, threadID, answerSteers)
					return
				}
				if queue, err := e.store.ListQueuedMessages(ctx, threadID); err == nil {
					next = e.nextToSend(threadID, queue)
				}
				if next != nil && next.EditID != "" {
					e.holdForEdit(ctx, *next)
					next = nil
				}
				if next == nil {
					told = e.startNewsTurnLocked(ctx, threadID, false)
				}
			}
		}
		// Before the sending, which may steer: a rejected steer waits for this.
		if done != nil {
			done(next != nil || told)
		}
		if e.closed.Load() {
			return
		}
		if next == nil {
			e.sendAskedLocked(ctx, threadID) // It may have been sent after a stop.
			return
		}
		e.sendQueuedLocked(ctx, projectID, *next)
	})
}

// sendQueuedLocked sends the next message of a queue whose thread has no turn.
func (e *Engine) sendQueuedLocked(ctx context.Context, projectID string, next protocol.QueuedMessage) {
	gone := func() {
		e.EmitHint(ctx, protocol.TableQueuedMessages, protocol.HintDelete, next.ID, protocol.HintScopes{
			ProjectID: projectID,
			ThreadID:  next.ThreadID,
		})
	}
	attIDs := attachmentIDs(next.Attachments)
	// A turn may have started before this drain got the lock. Leave the
	// message queued for its own turn even if the settings now agree.
	p := queuedSendParams(next, attIDs, "queue")
	if next.Mode == queuedMessageModeNotification || next.Mode == queuedMessageModeSteerRedispatch {
		if _, err := e.sendWithoutUserMessageLocked(startedFor(ctx, next.StartedBy), next.ThreadID, next.Text, attIDs, "auto", next.Mode, dequeue(p)); err == nil {
			gone()
		}
		return
	}
	if res, err := e.sendMessageWithExistingUserLocked(ctx, "", p, nil); err == nil && res.Queued == nil {
		gone()
	}
}

// drainAfterProviderTurn drains the queue after a provider-started turn ended
// without opening a run: input queued while it held the thread would
// otherwise wait for an unrelated turn.
func (e *Engine) drainAfterProviderTurn(as *activeSession, runStopEpoch uint64) {
	as.mu.Lock()
	closed := as.closed
	managedSubagent := as.managedSubagent
	as.mu.Unlock()
	if closed && !as.access.State().Stopping || e.closed.Load() {
		return
	}
	thread, err := e.store.GetThread(context.Background(), as.threadID)
	if err != nil {
		return
	}
	e.drainNextQueued(as.threadID, thread.ProjectID, "", runStopEpoch, managedSubagent, nil)
}

func (e *Engine) runProviderTurnSteer(ctx context.Context, p turnSteerEffectPayload) error {
	// Past here a pending steer is in the session's ledger; otherwise it was
	// re-sent or queued.
	defer e.clearSteerMessageUnlessLedgered(ctx, p.ThreadID, p.SteerID)
	e.sessionsMu.Lock()
	as := e.sessions[p.ThreadID]
	e.sessionsMu.Unlock()

	resend := func() error {
		if e.isAnswerSteer(p.SteerID) {
			e.returnAnswer(ctx, p.ThreadID, p.SteerID)
			return nil
		}
		if p.News {
			e.newsNotSteered(p.ThreadID, p.SteerID, p.StopEpoch)
			return nil
		}
		return e.redispatchSteer(startedFor(ctx, p.StartedBy), p.ThreadID, p.Text, p.AttachmentIDs, steerQueueMode(p.Notification), p.StopEpoch)
	}
	e.finalReports.Delete(p.ThreadID) // What the run says from now on isn't in it.
	if as == nil {
		// Session already exited before steer ran; dispatch as a fresh turn.
		return resend()
	}

	if v, ok := e.answerSteers.Load(p.SteerID); ok && e.stoppedSince(v.(answerSteer)) {
		e.takeBackAnswer(ctx, p.SteerID, true) // Goes with the next turn.
		return nil
	}

	turnAtts := e.resolveTurnAttachments(ctx, p.AttachmentIDs)
	// The ledger and the fallbacks keep p.Text; redelivery adds the context again.
	steerText := p.Text
	if !p.Notification {
		steerText = e.appendLinkedThreadContext(ctx, p.ThreadID, p.Text)
	}
	if !e.isAnswerSteer(p.SteerID) {
		unlock := e.threadLocks.Lock(p.ThreadID) // Has a stop that is under way finish.
		stopped := e.threadStopEpoch(p.ThreadID) != p.StopEpoch
		unlock()
		if stopped { // The session would take it for a new turn.
			return resend()
		}
	}

	if e.hasMoreAccess(as) { // The access was lowered since the steer was stored.
		return resend()
	}
	as.mu.Lock()
	sess := as.session
	ctrl := as.ctrl
	runID := as.activeRunID
	if as.closed || sess == nil {
		as.mu.Unlock()
		return resend()
	}
	// In the lock, so that the session's end finds it in the ledger.
	if ctrl != nil {
		ctrl.RecordSteer(p.SteerID, p.Text, turnAtts)
	}
	if p.Notification {
		if as.ledgerNotifications == nil {
			as.ledgerNotifications = make(map[string]bool)
		}
		as.ledgerNotifications[p.SteerID] = true
	}
	if p.StartedBy == protocol.RunByItself {
		if as.automaticSteers == nil {
			as.automaticSteers = make(map[string]bool)
		}
		as.automaticSteers[p.SteerID] = true
	}
	as.mu.Unlock()
	e.armSteer(as, p.SteerID, p.Notification)
	e.joinRun(ctx, p.StartedBy, runID) // It may have begun since the steer was stored.
	if err := sess.Steer(ctx, p.SteerID, steerText, turnAtts); err != nil {
		if e.isAnswerSteer(p.SteerID) {
			// Refused, as when the turn just ended. It is owed again before a
			// held run's drain looks, and isn't steered a second time.
			if ctrl != nil {
				ctrl.AckSteer(p.SteerID)
			}
			as.takeLedgerNotification(p.SteerID)
			// A stop that is under way may be why, so let it finish.
			unlock := e.threadLocks.Lock(p.ThreadID)
			e.takeBackAnswer(ctx, p.SteerID, false)
			unlock()
			<-e.disarmSteer(as, p.SteerID)
			e.deliverAnswers(ctx, p.ThreadID, answerWaits)
			return nil
		}
		// Queue the steer only behind what a held run's drain takes, so the
		// drain cannot send it.
		<-e.disarmSteer(as, p.SteerID)
		// The provider did not take the steer, so it waits in the queue. It
		// leaves the ledger first: a session that ends meanwhile would
		// otherwise send it a second time.
		if p.News || errors.Is(err, provider.ErrTurnStopped) || errors.Is(err, provider.ErrUnsupported) {
			st, ok := ctrl.AckSteer(p.SteerID)
			if !ok {
				return nil // The session's end has seen to it.
			}
			if p.News {
				as.takeLedgerNotification(p.SteerID)
				return resend()
			}
			qerr := e.enqueueUnsupportedSteer(ctx, p, runID)
			as.mu.Lock()
			restore := qerr != nil && !as.closed
			if restore { // For the session's end.
				ctrl.RecordSteer(st.ID, st.Text, st.Attachments)
			}
			as.mu.Unlock()
			if restore {
				log.Printf("orchestrator: queue refused steer %s for thread %s: %v", p.SteerID, p.ThreadID, qerr)
				return qerr
			}
			as.takeLedgerNotification(p.SteerID)
			if qerr != nil { // That was meanwhile.
				return resend()
			}
			return nil
		}
		return err
	}
	return nil
}

// awaitFollowUpRunLocked waits for the follow-up turn that answers steers
// queued behind an errored turn, if there are any. That run ends as failed, so
// the reply streams into a new run (see openFollowUpTurn). The wait's time runs
// from the call of the returned function, unless something took it before.
func (e *Engine) awaitFollowUpRunLocked(as *activeSession, steerIDs []string) (arm func()) {
	if len(steerIDs) == 0 || as.closed {
		return func() {}
	}
	fu := &followUpTurn{steerID: steerIDs[0], extraSteers: append([]string(nil), steerIDs[1:]...), startedBy: as.steersByLocked(steerIDs...)}
	as.followUp = fu
	return func() {
		as.mu.Lock()
		defer as.mu.Unlock()
		if as.followUp == fu {
			e.armFollowUpLocked(as, fu)
		}
	}
}

// createFollowUpRun inserts the run a follow-up turn after an errored run
// streams into. openFollowUpTurn sets the thread's runtime state.
func (e *Engine) createFollowUpRun(ctx context.Context, as *activeSession, by protocol.RunStarter) (protocol.Run, error) {
	now := e.nowFn()
	existing, _ := e.store.ListRuns(ctx, as.threadID)
	run := protocol.Run{
		ID:         uuid.NewString(),
		ThreadID:   as.threadID,
		Ordinal:    len(existing) + 1,
		ProviderID: as.providerID,
		ModelID:    as.modelID,
		Status:     protocol.RunStatusRunning, // Its turn goes on already.
		StartedAt:  now,
		StartedBy:  by,
	}
	_, err := e.store.WriteTx(ctx, []sqlite.Statement{{
		SQL: `INSERT INTO runs (
			id, thread_id, ordinal, provider_id, provider_session_id, model_id,
			status, error, usage_json, started_at, completed_at, started_by
		) VALUES (?, ?, ?, ?, '', ?, ?, '', NULL, ?, NULL, ?)`,
		Args: []any{run.ID, run.ThreadID, run.Ordinal, run.ProviderID, run.ModelID, string(run.Status), now.UnixNano(), string(run.StartedBy)},
	}})
	return run, err
}

// deleteUnusedRun removes a follow-up run that was superseded before it began.
func (e *Engine) deleteUnusedRun(ctx context.Context, runID string) {
	_, _ = e.store.WriteTx(ctx, []sqlite.Statement{{SQL: `DELETE FROM runs WHERE id = ?`, Args: []any{runID}}})
}

// consumeFollowUpSteer handles a steer confirmed while a settled run awaits its
// follow-up turn: the runtime is starting that turn with it (Claude's
// "started" after the result), so the reopened turn must not carry it as
// still pending and wait for it again. The follow-up stops expiring: that
// turn's result finishes it, even if its first output takes longer than
// followUpWindow.
func (e *Engine) consumeFollowUpSteer(as *activeSession, steerID string) {
	as.mu.Lock()
	defer as.mu.Unlock()
	fu := as.followUp
	if fu == nil || as.activeRunID != "" {
		return
	}
	fu.extraSteers = slices.DeleteFunc(fu.extraSteers, func(id string) bool { return id == steerID })
	markSteersAnsweredLocked(as, steerID)
	fu.started = true
	if fu.timer != nil {
		fu.timer.Stop()
	}
}

// redispatchSteer re-delivers a steer the provider never confirmed. Its user
// message (if any) was already persisted by steerLocked, so it goes through the
// notification path, which starts, steers or queues a turn without inserting
// another user message.
//
// After a stop, which stopEpoch from before it tells, the steer waits in the
// queue instead: it must not start the thread again. Once a turn has begun
// since, that may be over and have left the queue behind.
func (e *Engine) redispatchSteer(ctx context.Context, threadID, text string, attachmentIDs []string, mode string, stopEpoch uint64) error {
	defer e.threadLocks.Lock(threadID)() // Has a stop that is under way finish.
	if e.stillStopped(threadID, stopEpoch) {
		thread, err := e.store.GetThread(ctx, threadID)
		if err != nil || thread.Archived || thread.ArchivedAt != nil {
			return err
		}
		_, err = e.enqueueNotificationLocked(ctx, thread, text, attachmentIDs, mode)
		return err
	}
	_, err := e.sendWithoutUserMessageLocked(ctx, threadID, strings.TrimSpace(text), attachmentIDs, "auto", mode)
	if errors.Is(err, errThreadArchived) {
		return nil
	}
	return err
}

// steerQueueMode is the queue mode for re-dispatching a steer: Captain
// notification steers stay internal notifications.
func steerQueueMode(notification bool) string {
	if notification {
		return queuedMessageModeNotification
	}
	return queuedMessageModeSteerRedispatch
}

// enqueueSteerRedispatch queues an undelivered steer for the next turn without
// taking the thread lock. The queued item reuses the steer's user message.
func (e *Engine) enqueueSteerRedispatch(ctx context.Context, threadID, steerID, text string, attachmentIDs []string, mode string) error {
	qm, err := e.store.EnqueueMessage(ctx, protocol.QueuedMessage{
		ID:          "qm_" + steerID,
		ThreadID:    threadID,
		Text:        text,
		Attachments: e.resolveAttachments(ctx, attachmentIDs),
		Mode:        mode,
		StartedBy:   starterOf(ctx, mode == queuedMessageModeNotification),
	})
	if err != nil {
		log.Printf("orchestrator: queue undelivered steer %s for thread %s: %v", steerID, threadID, err)
		return err
	}
	e.EmitHint(ctx, protocol.TableQueuedMessages, protocol.HintInsert, qm.ID, protocol.HintScopes{ThreadID: threadID})
	return nil
}

// enqueueUnsupportedSteer queues a steer the provider rejected with
// ErrUnsupported or ErrTurnStopped. Only the enqueue is retried, never the
// steer itself, so the provider can't receive it twice.
//
// A failed attempt may still have committed, and the turn may settle and
// dequeue that row before the retry. Retries therefore use a deterministic ID
// (a no-op while the row is still queued) and only insert while runID is the
// thread's active run. Settlement clears the active run before it dequeues, so
// a retry can't re-add a row that was already sent.
func (e *Engine) enqueueUnsupportedSteer(ctx context.Context, p turnSteerEffectPayload, runID string) error {
	qm := protocol.QueuedMessage{
		ID:          "qm_" + p.SteerID,
		ThreadID:    p.ThreadID,
		Text:        p.Text,
		Attachments: e.resolveAttachments(ctx, p.AttachmentIDs),
		Mode:        steerQueueMode(p.Notification),
		StartedBy:   p.StartedBy,
	}
	enqueueAndHint := func(fn func() (protocol.QueuedMessage, error)) error {
		saved, err := fn()
		if err == nil {
			e.EmitHint(ctx, protocol.TableQueuedMessages, protocol.HintInsert, saved.ID, protocol.HintScopes{ThreadID: p.ThreadID})
		}
		return err
	}
	err := enqueueAndHint(func() (protocol.QueuedMessage, error) { return e.enqueueMessage(ctx, qm) })
	if err == nil || !isTransientStoreError(err) || runID == "" {
		return err
	}
	const retries = 2
	for i := 1; i <= retries; i++ {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(i) * e.steerEnqueueBackoff):
		}
		err = enqueueAndHint(func() (protocol.QueuedMessage, error) { return e.enqueueMessageForRun(ctx, qm, runID) })
		if err == nil || !isTransientStoreError(err) {
			return err
		}
	}
	return err
}

// isTransientStoreError reports whether a store error may succeed on retry.
func isTransientStoreError(err error) bool {
	for _, permanent := range []error{
		store.ErrInvalidInput, store.ErrNotFound, store.ErrAlreadyExists,
		store.ErrConflict, store.ErrClosed, context.Canceled, context.DeadlineExceeded,
	} {
		if errors.Is(err, permanent) {
			return false
		}
	}
	return true
}

// stopLateSession is the second half of a stop: it ends a session that only
// started while the stop was under way. StopThread has done the rest, so what
// began after the stop, and a thread without a session, are left alone.
func (e *Engine) stopLateSession(ctx context.Context, p turnInterruptEffectPayload) {
	unlock := e.threadLocks.Lock(p.ThreadID)
	defer unlock()
	e.sessionsMu.Lock()
	as := e.sessions[p.ThreadID]
	e.sessionsMu.Unlock()
	if as == nil {
		return
	}
	as.mu.Lock()
	newer := as.runStopEpoch >= p.StopEpoch
	// Without a turn here, the thread's run may be one that came after the stop
	// and is about to begin.
	hasTurn := as.activeRunID != "" || as.settling || as.followUp != nil
	as.mu.Unlock()
	if !newer && (hasTurn || p.Teardown) {
		e.stopSession(ctx, as, p.Teardown)
	}
}

// stopActiveSessionLocked doesn't wait for the turn's end. To start another turn,
// use interruptAndAwaitSettleLocked.
func (e *Engine) stopActiveSessionLocked(ctx context.Context, threadID string, teardown bool) {
	e.sessionsMu.Lock()
	as := e.sessions[threadID]
	e.sessionsMu.Unlock()

	hasTurn := false
	if as != nil {
		as.mu.Lock()
		hasTurn = as.activeRunID != "" || as.settling || as.followUp != nil
		as.mu.Unlock()
	}
	if !hasTurn {
		_ = e.store.RestThread(ctx, threadID) // A run that is yet to end does that itself.
	}
	if as != nil {
		e.stopSession(ctx, as, teardown)
	}
}

// stopSession interrupts the turn of as, or with teardown ends as itself.
func (e *Engine) stopSession(ctx context.Context, as *activeSession, teardown bool) {
	if teardown {
		e.removeSession(ctx, as)
		if as.ctrl != nil {
			as.ctrl.Cancel()
		}
		if as.session != nil {
			_ = as.session.Close()
		}
		return
	}

	if as.ctrl != nil {
		_ = as.ctrl.StopTurn(ctx)
	}
	if as.session != nil {
		_ = as.session.StopTurn(ctx)
	}
}

// interruptAndAwaitSettleLocked stops the in-flight turn and waits until it has
// settled before returning. Starting the next turn earlier lets the provider's
// late terminal event for the old turn (e.g. Claude's error_during_execution
// result) settle the new run instead, leaving the old run stuck "running" and
// the new one failed. If the provider never ends the turn, the session is torn
// down so the next turn starts on a fresh one.
//
// Whoever stops a turn to start another uses this, for any thread: after
// stopActiveSessionLocked alone, no turn may be started.
func (e *Engine) interruptAndAwaitSettleLocked(ctx context.Context, thread protocol.Thread) error {
	if err := e.stopAndAwaitSettleLocked(ctx, thread.ID); err != nil {
		return err
	}
	if thread.Subagent != nil {
		e.bumpThreadStopEpoch(thread.ID)
	}
	if e.session(thread.ID) == nil || !e.hasActiveRun(thread.ID) {
		return e.refuseStartLocked(ctx, thread.ID)
	}
	return nil
}

// refuseStartLocked keeps the thread's run from beginning its turn, so that
// another run can take the thread. Whoever has claimed its start ends it. That
// needs the thread's lock, so nobody waits for it here.
func (e *Engine) refuseStartLocked(ctx context.Context, threadID string) error {
	thread, err := e.store.GetThread(ctx, threadID)
	if err != nil || thread.ActiveRunID == "" {
		return err
	}
	end := e.unsentEnd(ctx, thread)
	res, err := e.commitAndPublish(ctx, store.CommitRequest{ThreadID: threadID, TakeStart: end}, e.publishStored)
	if err != nil {
		return err
	}
	e.noteStoppedRun(threadID, thread.ActiveRunID)
	if res.TookStart {
		e.workersWG.Go(func() { e.unsentEnded(thread, end.Status) }) // Its hooks may need the lock.
	}
	return nil
}

// unsentEnd is the end of the thread's run, if its turn is never sent.
func (e *Engine) unsentEnd(ctx context.Context, thread protocol.Thread) *store.RunUpdate {
	now, status := e.nowFn(), protocol.RunStatusInterrupted
	if a, err := e.store.GetPRAutopilot(ctx, thread.ID); err == nil && a.AutomaticRunID == thread.ActiveRunID {
		status = protocol.RunStatusAborted // See cancelStoppedPRStart.
	}
	return &store.RunUpdate{ID: thread.ActiveRunID, Status: status, CompletedAt: &now, ThreadStatus: protocol.ThreadStatusIdle,
		ThreadHint: &protocol.HintEvent{Table: protocol.TableThreads, Op: protocol.HintUpdate, EntityID: thread.ID, Timestamp: now,
			Scopes: protocol.HintScopes{ThreadID: thread.ID, ProjectID: thread.ProjectID, RunID: thread.ActiveRunID}}}
}

func (e *Engine) unsentEnded(thread protocol.Thread, status protocol.RunStatus) {
	e.syncKeepAwake()
	e.notifyThreadRunEnd(thread.ID, thread.ActiveRunID, status, "")
}

// stopAndAwaitSettleLocked is only for interruptAndAwaitSettleLocked.
func (e *Engine) stopAndAwaitSettleLocked(ctx context.Context, threadID string) error {
	as := e.session(threadID)
	e.stopActiveSessionLocked(ctx, threadID, false)
	if as == nil {
		return nil
	}

	// A held follow-up whose turn the provider already started has no active
	// run until its first output, but that turn still ends with its own
	// (here interrupted) result. Starting the next turn before it would let
	// that late result settle the new run.
	turnSettled := func() bool {
		as.mu.Lock()
		defer as.mu.Unlock()
		followUpRunning := as.followUp != nil && as.followUp.started
		return (as.activeRunID == "" && !as.settling && !followUpRunning) || as.closed
	}
	deadline := time.NewTimer(e.settleLimit)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for !turnSettled() {
		select {
		case <-tick.C:
		case <-ctx.Done():
			return ctx.Err()
		case <-as.pumpDone:
			return nil
		case <-deadline.C:
			e.stopActiveSessionLocked(ctx, threadID, true)
			select {
			case <-as.pumpDone:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(e.lastTextLimit): // It still tries to store the end.
				return errEndNotStored()
			}
		}
	}
	return nil
}

func (e *Engine) deliverRequestResolution(ctx context.Context, threadID, requestID string, resolution protocol.RuntimeRequestResolution) bool {
	e.sessionsMu.Lock()
	as := e.sessions[threadID]
	e.sessionsMu.Unlock()
	if as == nil {
		return false
	}

	as.mu.Lock()
	req := as.openRequests[requestID]
	delete(as.openRequests, requestID)
	name, ok := as.requestNames[requestID]
	delete(as.requestNames, requestID)
	sess := as.session
	as.mu.Unlock()
	if sess == nil || !ok {
		return false // not a question of this process, or answered already
	}
	// The call may close once the agent has the answer.
	e.planAnswered(ctx, as, req, resolution)
	e.questionAnswered(ctx, as, req, resolution)

	raw, _ := json.Marshal(resolution)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	if req.EndsPlan() && protocol.Allows(resolution.Decision) {
		return e.allowPlan(ctx, as, req, resolution.Access, func(after protocol.PermissionMode) error {
			as.mu.Lock()
			valid := !as.closed && as.stop == stopNothing && as.activeRunID == req.RunID
			as.mu.Unlock()
			if !valid {
				return provider.ErrRequestNotFound
			}
			m["afterPlan"] = string(after)
			return sess.RespondRequest(ctx, name, m)
		})
	}
	if err := sess.RespondRequest(ctx, name, m); err != nil {
		if req.AsksSecret() {
			e.questionAnswered(ctx, as, req, protocol.RuntimeRequestResolution{Decision: "dismiss"})
		}
		return false
	}
	return true
}

// checkpointRequest has the thread's lane make a checkpoint of the folder after a turn.
func (e *Engine) checkpointRequest(p checkpointCaptureEffectPayload, now time.Time) *store.EffectInput {
	if e.snapshots == nil || p.WorktreePath == "" {
		return nil
	}
	payload, _ := json.Marshal(p)
	return &store.EffectInput{ThreadID: p.ThreadID, Kind: EffectCheckpointCapture, Payload: payload, ReplaySafe: true, MaxAttempts: 3, AvailableAt: now}
}

var errNoCheckpoint = errors.New("no checkpoint for this workspace")

func (e *Engine) runCheckpointCapture(ctx context.Context, p checkpointCaptureEffectPayload, job int64) error {
	if e.snapshots == nil || p.WorktreePath == "" {
		return errNoCheckpoint
	}
	dir := cmp.Or(p.Folder, p.WorktreePath)
	// Skip non-git workspaces cleanly.
	if e.git != nil {
		if _, err := e.git.CheckoutIdentity(ctx, dir); err != nil {
			if git.IsNotRepo(err) {
				return errNoCheckpoint
			}
		}
	}
	if turned := e.onTurnFiles.Load(); turned != nil {
		(*turned)(p.WorktreePath)
	}

	snapRes, err := e.snapshots.Capture(ctx, git.CaptureParams{
		ThreadID:     p.ThreadID,
		RunID:        p.RunID,
		TurnIndex:    p.TurnIndex,
		WorktreePath: dir,
		Priority:     git.PriorityBackground,
	})
	if err != nil {
		if git.IsNotRepo(err) {
			return errNoCheckpoint
		}
		return err
	}

	// The thread may have been deleted, and its snapshots with it, meanwhile.
	if _, terr := e.store.GetThread(ctx, p.ThreadID); errors.Is(terr, store.ErrNotFound) {
		return e.snapshots.GCThread(p.ThreadID)
	}

	// Determine previous checkpoint (or baseSHA) to compute TurnDiff.
	prevCPs, _ := e.store.ListCheckpoints(ctx, p.ThreadID)
	fromSHA := snapRes.Checkpoint.BaseSHA
	var objDirs []string
	if snapRes.Checkpoint.StorePath != "" {
		objDirs = append(objDirs, snapRes.Checkpoint.StorePath)
	}
	if len(prevCPs) > 0 {
		prev := prevCPs[len(prevCPs)-1]
		usable := e.git == nil || e.git.SnapshotUsable(ctx, dir, prev.StorePath, prev.TreeSHA)
		if prev.TreeSHA != "" && usable {
			fromSHA = prev.TreeSHA
		}
		if usable && prev.StorePath != "" && prev.StorePath != snapRes.Checkpoint.StorePath {
			objDirs = append(objDirs, prev.StorePath)
		}
	}

	var diffStat protocol.DiffStat
	var changedPaths []string
	if fromSHA != "" && snapRes.Checkpoint.TreeSHA != "" && fromSHA != snapRes.Checkpoint.TreeSHA {
		if bundle, derr := e.snapshots.DiffTrees(ctx, dir, objDirs, fromSHA, snapRes.Checkpoint.TreeSHA, ""); derr == nil {
			diffStat = bundle.Diff.DiffStat
			for _, f := range bundle.Diff.Files {
				changedPaths = append(changedPaths, f.Path)
			}
		}
	}

	cp := snapRes.Checkpoint
	cp.Stats = &diffStat
	createdCP, err := e.store.StoreTurnCheckpoint(ctx, cp, protocol.TurnDiff{
		TurnIndex:    p.TurnIndex,
		RunID:        p.RunID,
		FromSHA:      fromSHA,
		ToSHA:        cp.TreeSHA,
		Stats:        diffStat,
		ChangedPaths: changedPaths,
		CreatedAt:    e.nowFn(),
	}, job)
	if err != nil {
		return err
	}

	thread, _ := e.store.GetThread(ctx, p.ThreadID)
	scopes := protocol.HintScopes{ProjectID: thread.ProjectID, ThreadID: p.ThreadID, RunID: p.RunID}
	e.EmitHint(ctx, protocol.TableCheckpoints, protocol.HintInsert, createdCP.ID, scopes)
	e.EmitHint(ctx, protocol.TableTurnDiffs, protocol.HintInsert, createdCP.ID, scopes)
	e.hub.PublishDelta(protocol.DeltaEvent{
		Kind:      protocol.DeltaGitChange,
		ThreadID:  p.ThreadID,
		RunID:     p.RunID,
		Timestamp: e.nowFn(),
		GitChange: &protocol.GitChangeDelta{
			ProjectID:    thread.ProjectID,
			WorktreePath: p.WorktreePath,
			Branch:       thread.Branch,
			HeadSHA:      createdCP.BaseSHA,
			Cause:        "turn",
			DirtyPaths:   changedPaths,
		},
	})
	return nil
}

func formatRunErrorText(errMsg string) string {
	trimmed := strings.TrimSpace(errMsg)
	if trimmed == "" {
		trimmed = "run failed"
	}
	if strings.HasPrefix(trimmed, "⚠") {
		return trimmed
	}
	return "⚠ " + trimmed
}

// ensureRunErrorMessage guarantees a failed run leaves a visible, persisted
// assistant error message in SQLite. If an assistant message for runID already
// exists with content, it is preserved untouched; if an empty streaming/error
// placeholder exists for runID, it is updated in place; otherwise a new
// assistant error message is inserted.
func (e *Engine) ensureRunErrorMessage(ctx context.Context, threadID, modelID, runID, errMsg string, now time.Time) (string, string, protocol.HintOp) {
	errText := formatRunErrorText(errMsg)

	if runID != "" {
		if list, err := e.store.ListMessages(ctx, protocol.MessageListParams{
			ThreadID: threadID,
			Limit:    20,
		}); err == nil {
			for i := len(list.Messages) - 1; i >= 0; i-- {
				m := list.Messages[i]
				if m.RunID != runID || m.Role != protocol.RoleAssistant {
					continue
				}
				if strings.TrimSpace(m.Text) != "" {
					// An assistant message with content/error already exists for this run.
					return "", "", ""
				}
				m.Status = "error"
				m.Text = errText
				if m.ModelID == "" {
					m.ModelID = modelID
				}
				m.UpdatedAt = now
				if _, err := e.store.UpdateMessage(ctx, m); err != nil {
					e.keepUnstored(runID, m) // It goes with the run's end.
				}
				return m.ID, errText, protocol.HintUpdate
			}
		}
	}

	created, err := e.store.CreateMessage(ctx, protocol.Message{
		ID:        uuid.NewString(),
		ThreadID:  threadID,
		RunID:     runID,
		Role:      protocol.RoleAssistant,
		Status:    "error",
		Text:      errText,
		ModelID:   modelID,
		CreatedAt: now,
		UpdatedAt: now,
	})
	if err != nil {
		return "", "", ""
	}
	return created.ID, errText, protocol.HintInsert
}

func (e *Engine) failRunImmediately(ctx context.Context, thread protocol.Thread, runID, assistantMsgID, errMsg string) {
	if e.closed.Load() && !e.forGood.Load() {
		return // See endUnsentRun.
	}
	now := e.nowFn()
	errMsg = provider.HideSecrets(secrets.Redact(errMsg, e.redactValues(thread.ID)))

	unlock := e.threadLocks.Lock(thread.ID)
	if !e.runMayBegin(ctx, thread.ID, runID) { // Then why it failed is of no interest.
		unlock()
		e.endUnsentRun(ctx, thread, runID, assistantMsgID)
		return
	}
	if fresh, err := e.store.GetThread(ctx, thread.ID); err == nil {
		thread = fresh
	}
	errMsgID, errText, hintOp := e.ensureRunErrorMessage(ctx, thread.ID, thread.ModelID, runID, errMsg, now)
	unlock()
	var events []protocol.DeltaEvent
	if errMsgID != "" && errText != "" {
		events = []protocol.DeltaEvent{
			{Kind: protocol.DeltaTextDelta, ThreadID: thread.ID, RunID: runID, Timestamp: now,
				Text: &protocol.TextDelta{MessageID: errMsgID, Delta: errText, Done: true}},
			{Kind: protocol.DeltaTurnEnd, ThreadID: thread.ID, RunID: runID, Timestamp: now,
				TurnEnd: &protocol.TurnEndDelta{MessageID: errMsgID, Outcome: "error"}},
		}
	}
	if !e.endBeforeDispatch(thread, runID, protocol.RunStatusFailed, errMsg, now, events...) {
		return
	}
	scopes := protocol.HintScopes{ProjectID: thread.ProjectID, ThreadID: thread.ID, RunID: runID}
	if errMsgID != "" && hintOp != "" {
		e.EmitHint(ctx, protocol.TableMessages, hintOp, errMsgID, scopes)
	}
	e.workersWG.Go(func() { e.deliverAnswers(context.Background(), thread.ID, answerSteers) })
}

// startFailed ends a run whose session couldn't start, which is no error if the
// run was not to begin any more.
func (e *Engine) startFailed(ctx context.Context, thread protocol.Thread, p turnStartEffectPayload, assistantMsgID string, err error) {
	unlock := e.threadLocks.Lock(thread.ID)
	may := e.runMayBegin(ctx, thread.ID, p.RunID)
	unlock()
	if may {
		if errors.Is(err, errOtherLogin) {
			e.keepLimit(ctx, p.RunID)
		}
		e.failRunImmediately(ctx, thread, p.RunID, assistantMsgID, err.Error())
		return
	}
	e.endRefusedRun(ctx, thread, p, assistantMsgID)
}

// endRefusedRun ends a run that runMayBegin refused.
func (e *Engine) endRefusedRun(ctx context.Context, thread protocol.Thread, p turnStartEffectPayload, assistantMsgID string) {
	if p.Notification && e.cancelStoppedPRStart(ctx, thread, p.RunID) {
		e.abortAssistantMessage(ctx, assistantMsgID)
		return
	}
	e.endUnsentRun(ctx, thread, p.RunID, assistantMsgID)
}

// endUnsentRun ends a run whose turn was never sent, since the thread was
// stopped or given another message before its session had started.
func (e *Engine) endUnsentRun(ctx context.Context, thread protocol.Thread, runID, assistantMsgID string) {
	defer e.newsRuns.Delete(runID) // Also if the run has ended already.
	if e.closed.Load() && !e.forGood.Load() {
		return // Or Nova shuts down: it stays as it is, and the next start goes on with it.
	}
	if assistantMsgID != "" {
		e.abortAssistantMessage(ctx, assistantMsgID)
	}
	over := false
	if !e.untilStored(&activeSession{threadID: thread.ID, neverBegan: true}, runID, func() error {
		run, err := e.store.GetRun(context.Background(), runID)
		over = err != nil || run.CompletedAt != nil
		return err
	}) || over {
		return
	}
	e.endBeforeDispatch(thread, runID, protocol.RunStatusInterrupted, "", e.nowFn())
}

// No provider session will deliver an end for a run that never started.
func (e *Engine) endBeforeDispatch(thread protocol.Thread, runID string, status protocol.RunStatus, reason string, now time.Time, events ...protocol.DeltaEvent) bool {
	update := store.RunUpdate{ID: runID, Status: status, Error: reason, CompletedAt: &now, ThreadStatus: protocol.ThreadStatusIdle}
	if status == protocol.RunStatusFailed {
		update.ThreadStatus = protocol.ThreadStatusError
	}
	hint := protocol.HintEvent{Table: protocol.TableThreads, Op: protocol.HintUpdate, EntityID: thread.ID, Timestamp: now,
		Scopes: protocol.HintScopes{ThreadID: thread.ID, ProjectID: thread.ProjectID, RunID: runID}}
	if !e.commitEnd(context.Background(), &activeSession{threadID: thread.ID, neverBegan: true}, update, hint, events...) {
		return false
	}
	e.syncKeepAwake()
	e.notifyThreadRunEnd(thread.ID, runID, status, reason)
	e.sendWhatWasAsked(thread.ID)
	return true
}

func (e *Engine) flushAssistantMessage(ctx context.Context, as *activeSession, runID, msgID, status, text, reasoning string, thoughts []protocol.Thought, usage *protocol.TokenUsage) error {
	return e.storeText(ctx, runID, protocol.Message{
		ID:        msgID,
		ThreadID:  as.threadID,
		RunID:     runID,
		Role:      protocol.RoleAssistant,
		Status:    status,
		Text:      text,
		Reasoning: reasoning,
		Thoughts:  thoughts,
		ModelID:   as.modelID,
		Usage:     usage,
	})
}

// HasActiveRun reports whether threadID currently has an active in-flight run.
func (e *Engine) HasActiveRun(threadID string) bool {
	return e.hasActiveRun(threadID)
}

// threadBusy reports whether thread has a turn in flight that new input should
// steer into or queue behind. A thread that is only "waiting" on a pending
// non-blocking request (e.g. a Needs-you card left open after its turn ended)
// is not busy: steering there would run the provider outside any Nova run, so
// its reply would never be persisted.
func (e *Engine) threadBusy(thread protocol.Thread) bool {
	return thread.Status == protocol.ThreadStatusWorking || e.hasActiveRun(thread.ID) || e.followUpPending(thread.ID)
}

// LockThread keeps messages and turns of a thread from starting until unlock. It
// waits for its turn until ctx ends.
func (e *Engine) LockThread(ctx context.Context, threadID string) (unlock func(), err error) {
	for {
		if unlock, ok := e.threadLocks.TryLock(threadID); ok {
			return unlock, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// SetArchived archives a thread or brings it back. No turn starts in between, so one that
// goes on by itself sees it or was there first.
func (e *Engine) SetArchived(ctx context.Context, threadID string, archived bool) (protocol.Thread, error) {
	unlock, err := e.LockThread(ctx, threadID)
	if err != nil {
		return protocol.Thread{}, err
	}
	defer unlock()
	return e.store.SetThreadArchived(ctx, threadID, archived)
}

// ArchiveIfLast archives a thread, and its subagents if asked to. It returns a
// conflict if the thread has a newer message than lastMessageID, one that waits,
// or a turn that runs. No message gets in between.
func (e *Engine) ArchiveIfLast(ctx context.Context, threadID, lastMessageID string, subagents bool) error {
	unlock, err := e.LockThread(ctx, threadID)
	if err != nil {
		return err
	}
	defer unlock()
	thread, err := e.store.GetThread(ctx, threadID)
	if err != nil {
		return err
	}
	page, err := e.store.ListMessages(ctx, protocol.MessageListParams{ThreadID: threadID, Limit: 5})
	if err != nil {
		return err
	}
	last := protocol.LastMessageID(page.Messages)
	if last != lastMessageID || len(page.Queue) > 0 || thread.AtWork() || e.threadBusy(thread) {
		return protocol.NewRPCError(protocol.ErrCodeConflict, "The thread has new messages or work.", false)
	}
	if subagents {
		_, err = e.store.SetThreadArchived(ctx, threadID, true)
		return err
	}
	return e.store.ArchiveOnlyThread(ctx, threadID)
}

// LivePermissionModes are what turns of the thread may still use: begun is
// that of its run, also while the agent is still being started, and running
// that of the turn its session is on, which outlives its run if it doesn't end
// when interrupted. Each is "" if there is none. The thread's own mode may
// have been changed since.
func (e *Engine) LivePermissionModes(thread protocol.Thread) (begun, running protocol.PermissionMode) {
	var run *provider.SessionAccess
	if mode, ok := e.turnModes.Load(thread.ActiveRunID); ok {
		run = mode.(*provider.SessionAccess)
		begun = run.State().Upper
	}
	e.sessionsMu.Lock()
	as := e.sessions[thread.ID]
	e.sessionsMu.Unlock()
	if as == nil {
		return begun, ""
	}
	as.mu.Lock()
	defer as.mu.Unlock()
	if !as.closed && (as.activeRunID != "" || as.followUp != nil) {
		state := as.access.State()
		if state.Stopping {
			return state.Limit, state.Upper
		}
		if as.access == run || run == nil && state.Limit != state.Upper {
			begun = state.Upper
		}
		running = state.Limit
	}
	return begun, running
}

func (e *Engine) hasActiveRun(threadID string) bool {
	if e.retryingEnd(threadID) {
		return true
	}
	e.sessionsMu.Lock()
	as := e.sessions[threadID]
	e.sessionsMu.Unlock()
	if as == nil {
		return false
	}
	as.mu.Lock()
	defer as.mu.Unlock()
	return as.activeRunID != "" || as.endingWaitLocked()
}

func (e *Engine) hasLiveSession(threadID string) bool {
	e.sessionsMu.Lock()
	as := e.sessions[threadID]
	e.sessionsMu.Unlock()
	if as == nil {
		return false
	}
	as.mu.Lock()
	defer as.mu.Unlock()
	return !as.closed && as.session != nil
}

// resolveTurnAttachments resolves attachment IDs into provider turn inputs.
func (e *Engine) resolveTurnAttachments(ctx context.Context, ids []string) []provider.TurnAttachment {
	var out []provider.TurnAttachment
	for _, a := range e.resolveAttachments(ctx, ids) {
		out = append(out, provider.TurnAttachment{
			ID:       a.ID,
			Filename: a.Filename,
			MimeType: a.MimeType,
			Path:     a.LocalPath,
		})
	}
	return out
}

func (e *Engine) resolveAttachments(ctx context.Context, ids []string) []protocol.Attachment {
	if len(ids) == 0 {
		return nil
	}
	out := make([]protocol.Attachment, 0, len(ids))
	for _, rawID := range ids {
		id := strings.TrimSpace(rawID)
		if id == "" {
			continue
		}
		att, err := e.store.GetAttachment(ctx, id)
		if err != nil {
			continue
		}

		// Resolve a real local file path from existing LocalPath or DriveStore
		// content-addressed blob storage (`{dataDir}/blobs/<sha256>`).
		hasValidLocal := false
		if att.LocalPath != "" {
			if info, serr := os.Stat(att.LocalPath); serr == nil && info.Mode().IsRegular() {
				hasValidLocal = true
			}
		}
		if !hasValidLocal && strings.TrimSpace(att.SHA256) != "" {
			var blobPath string
			if e.drive != nil {
				blobPath = e.drive.BlobPath(att.SHA256)
			} else if dataDir := strings.TrimSpace(e.store.DataDir()); dataDir != "" {
				blobPath = filepath.Join(dataDir, "blobs", strings.ToLower(strings.TrimSpace(att.SHA256)))
			}
			if blobPath != "" {
				if info, serr := os.Stat(blobPath); serr == nil && info.Mode().IsRegular() {
					att.LocalPath = blobPath
				} else if att.LocalPath == "" {
					att.LocalPath = blobPath
				}
			}
		}

		// Normalize or detect MIME type when missing or generic.
		mt := strings.TrimSpace(att.MimeType)
		if mt == "" || strings.EqualFold(mt, "application/octet-stream") {
			if ext := filepath.Ext(att.Filename); ext != "" {
				if byExt := mime.TypeByExtension(strings.ToLower(ext)); byExt != "" {
					if semi := strings.IndexByte(byExt, ';'); semi >= 0 {
						byExt = strings.TrimSpace(byExt[:semi])
					}
					mt = byExt
				}
			}
			if (mt == "" || strings.EqualFold(mt, "application/octet-stream")) && att.LocalPath != "" {
				if f, ferr := os.Open(att.LocalPath); ferr == nil {
					buf := make([]byte, 512)
					n, _ := io.ReadFull(f, buf)
					_ = f.Close()
					if n > 0 {
						mt = http.DetectContentType(buf[:n])
					}
				}
			}
			if mt != "" {
				att.MimeType = mt
			}
		}

		out = append(out, att)
	}
	return out
}

func (e *Engine) defaultProviderID() string {
	drivers := e.registry.Drivers()
	for _, pref := range []string{provider.ClaudeDriverID, provider.CodexDriverID, provider.AntigravityDriverID, provider.MockDriverID} {
		for _, d := range drivers {
			if d == pref {
				return d
			}
		}
	}
	if len(drivers) > 0 {
		return drivers[0]
	}
	return provider.ClaudeDriverID
}

// inheritedModel is from's model for a thread on providerID, or "" when that is
// another provider, which may not have the model.
func inheritedModel(from protocol.Thread, providerID string) string {
	if from.ProviderID != providerID {
		return ""
	}
	return from.ModelID
}

// modelForThread is the model a turn of thread runs with on providerID when
// none is given: the thread's own, the user's default, or the provider's.
func (e *Engine) modelForThread(ctx context.Context, thread protocol.Thread, prefs protocol.AppPreferences, providerID string) string {
	preferred := firstNonEmpty(prefs.DefaultProviderID, e.defaultProviderID())
	// Threads from before new ones were checked can hold a wrong model too.
	if thread.ModelID != "" && firstNonEmpty(thread.ProviderID, preferred) == providerID && e.registry.CheckModel(ctx, providerID, thread.ModelID) == nil {
		return thread.ModelID
	}
	// The two preferences can be saved one by one, so they may not match.
	if prefs.DefaultModelID != "" && preferred == providerID && e.registry.CheckModel(ctx, providerID, prefs.DefaultModelID) == nil {
		return prefs.DefaultModelID
	}
	return e.defaultModelID(ctx, providerID)
}

// CheckThreadModel refuses a new thread whose model clearly belongs to another
// provider. An empty providerID is the one the thread would start with.
func (e *Engine) CheckThreadModel(ctx context.Context, providerID, modelID string) error {
	if modelID == "" {
		return nil
	}
	if strings.TrimSpace(providerID) == "" {
		prefs, _ := e.store.GetPreferences(ctx)
		providerID = firstNonEmpty(prefs.DefaultProviderID, e.defaultProviderID())
	}
	if err := e.registry.CheckModel(ctx, providerID, modelID); err != nil {
		return fmt.Errorf("%w: %w", store.ErrInvalidInput, err)
	}
	return nil
}

func (e *Engine) defaultModelID(ctx context.Context, providerID string) string {
	models, err := e.registry.Models(ctx, providerID)
	if err == nil && len(models) > 0 {
		return models[0].ID
	}
	return ""
}

const (
	maxInstructionFileBytes = 16 * 1024
	maxMemoryAppendixBytes  = 16 * 1024
	maxMemoryAppendixTopics = 24
)

func (e *Engine) loadActiveMemoryTopics(ctx context.Context, projectID string) []protocol.MemoryTopic {
	matches := func(t protocol.MemoryTopic) bool {
		if t.Forgotten {
			return false
		}
		switch t.Scope {
		case protocol.MemoryScopeUser:
			return true
		case protocol.MemoryScopeProject, protocol.MemoryScopeProjectUser:
			return projectID != "" && t.ProjectID == projectID
		case "":
			return t.ProjectID == "" || (projectID != "" && t.ProjectID == projectID)
		default:
			return false
		}
	}

	seen := make(map[string]bool)
	var out []protocol.MemoryTopic

	if e.memory != nil {
		if topics, err := e.memory.List(protocol.MemoryListParams{IncludeForgotten: false}); err == nil {
			for _, t := range topics {
				if !matches(t) {
					continue
				}
				key := t.ID
				if key == "" {
					key = string(t.Scope) + ":" + t.ProjectID + ":" + t.File + ":" + t.Title
				}
				if seen[key] {
					continue
				}
				seen[key] = true
				out = append(out, t)
			}
		}
	}
	if e.store != nil {
		if topics, err := e.store.ListMemoryTopics(ctx, protocol.MemoryListParams{IncludeForgotten: false}); err == nil {
			for _, t := range topics {
				if !matches(t) {
					continue
				}
				key := t.ID
				if key == "" {
					key = string(t.Scope) + ":" + t.ProjectID + ":" + t.File + ":" + t.Title
				}
				if seen[key] {
					continue
				}
				seen[key] = true
				out = append(out, t)
			}
		}
	}
	return out
}

func (e *Engine) readInstructionFile(ctx context.Context, dir, name string, useFS bool) (string, bool) {
	if dir == "" {
		return "", false
	}
	var raw string
	if useFS && e.fs != nil {
		fc, err := e.fs.ReadFile(ctx, dir, name, maxInstructionFileBytes+1)
		if err != nil {
			return "", false
		}
		raw = fc.Content
	} else {
		p := filepath.Join(dir, name)
		info, err := os.Stat(p)
		if err != nil || !info.Mode().IsRegular() {
			return "", false
		}
		f, err := os.Open(p)
		if err != nil {
			return "", false
		}
		b, rerr := io.ReadAll(io.LimitReader(f, maxInstructionFileBytes+1))
		_ = f.Close()
		if rerr != nil {
			return "", false
		}
		raw = string(b)
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", true
	}
	if len(raw) > maxInstructionFileBytes {
		raw = strings.TrimSpace(raw[:maxInstructionFileBytes]) + "\n...(truncated)"
	}
	return raw, true
}

func (e *Engine) loadRulesDirectory(ctx context.Context, rootDir, relDir string) (sections []string, previewFiles []string) {
	fullDir := filepath.Join(rootDir, relDir)
	entries, err := os.ReadDir(fullDir)
	if err != nil {
		return nil, nil
	}
	var names []string
	for _, ent := range entries {
		if ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		names = append(names, ent.Name())
	}
	sort.Strings(names)

	const maxRuleFilesPerDir = 32
	for i, name := range names {
		if i >= maxRuleFilesPerDir {
			break
		}
		relPath := filepath.ToSlash(filepath.Join(relDir, name))
		if body, ok := e.readInstructionFile(ctx, rootDir, relPath, true); ok {
			previewFiles = append(previewFiles, relPath)
			if body != "" {
				sections = append(sections, fmt.Sprintf("## Workspace Rule (%s)\n%s", relPath, body))
			}
		}
	}
	return sections, previewFiles
}

// Captains get every Captain Drive doc; crew threads get only docs marked forCrew.
var captainDriveDocs = []struct {
	path    string
	label   string
	forCrew bool
}{
	{path: "AGENTS.md", label: "Captain Instructions (Drive AGENTS.md)"},
	{path: "CREW.md", label: "Captain Crew Rules (Drive CREW.md)", forCrew: true},
	{path: "NOTES.md", label: "Captain Working Notes (Drive NOTES.md)"},
}

func (e *Engine) loadCaptainDriveInstructions(ctx context.Context, thread protocol.Thread) (sections []string, previewFiles []string) {
	if captain, err := e.store.CrewCaptain(ctx, thread.ID); err == nil {
		// The hub sends the rules along.
		if captain.Rules == "" {
			return nil, nil
		}
		return []string{captainDriveSection("Captain Crew Rules (Drive CREW.md)", captain.Rules)}, []string{"captain-drive/CREW.md"}
	}
	if e.drive == nil {
		return nil, nil
	}
	captainID := ""
	var volumeID string
	isCrew := false
	if thread.Kind == protocol.ThreadKindCaptain {
		captainID = thread.ID
		if thread.CaptainMeta != nil {
			volumeID = strings.TrimSpace(thread.CaptainMeta.VolumeID)
		}
	} else if thread.CaptainID != "" && thread.CaptainID != thread.ID {
		captainID = thread.CaptainID
		isCrew = true
		if capThread, err := e.store.GetThread(ctx, captainID); err == nil && capThread.CaptainMeta != nil {
			volumeID = strings.TrimSpace(capThread.CaptainMeta.VolumeID)
		}
	}
	if captainID == "" {
		return nil, nil
	}

	var volumeIDs []string
	seenVol := make(map[string]bool)
	if volumeID != "" {
		seenVol[volumeID] = true
		volumeIDs = append(volumeIDs, volumeID)
	}
	if vols, err := e.drive.ListVolumes(ctx, protocol.DriveScopeCaptain, captainID); err == nil {
		for _, v := range vols {
			if v.ID != "" && !seenVol[v.ID] {
				seenVol[v.ID] = true
				volumeIDs = append(volumeIDs, v.ID)
			}
		}
	}
	if len(volumeIDs) == 0 {
		return nil, nil
	}

	loaded := make(map[string]bool)
	for _, vid := range volumeIDs {
		for _, doc := range captainDriveDocs {
			if loaded[doc.path] || (isCrew && !doc.forCrew) {
				continue
			}
			fc, err := e.drive.Read(ctx, vid, doc.path, 0)
			if err != nil {
				continue
			}
			loaded[doc.path] = true
			previewFiles = append(previewFiles, "captain-drive/"+doc.path)
			body := strings.TrimSpace(fc.Content)
			if body == "" {
				continue
			}
			sections = append(sections, captainDriveSection(doc.label, body))
		}
	}
	return sections, previewFiles
}

func captainDriveSection(label, body string) string {
	if len(body) > maxInstructionFileBytes {
		body = strings.TrimSpace(body[:maxInstructionFileBytes]) + "\n...(truncated)"
	}
	return fmt.Sprintf("## %s\n%s", label, body)
}

func (e *Engine) loadInstructionFiles(ctx context.Context, thread protocol.Thread, cwd string) (sections []string, previewFiles []string) {
	dataDir := strings.TrimSpace(e.store.DataDir())
	cleanDataDir := ""
	if dataDir != "" {
		cleanDataDir = filepath.Clean(dataDir)
		for _, name := range []string{"AGENTS.md", "CLAUDE.md"} {
			if body, ok := e.readInstructionFile(ctx, cleanDataDir, name, false); ok {
				previewFiles = append(previewFiles, filepath.Join("global", name))
				if body != "" {
					sections = append(sections, fmt.Sprintf("## Global Instructions (%s)\n%s", name, body))
				}
			}
		}
	}

	cleanCwd := ""
	if strings.TrimSpace(cwd) != "" {
		cleanCwd = filepath.Clean(cwd)
	}
	if cleanCwd != "" && cleanCwd != cleanDataDir {
		for _, name := range []string{"AGENTS.md", "CLAUDE.md"} {
			if body, ok := e.readInstructionFile(ctx, cleanCwd, name, true); ok {
				previewFiles = append(previewFiles, filepath.Clean(name))
				if body != "" {
					sections = append(sections, fmt.Sprintf("## Workspace Instructions (%s)\n%s", name, body))
				}
			}
		}
		for _, rulesDir := range []string{filepath.Join(".nova", "rules"), filepath.Join(".cursor", "rules")} {
			ruleSecs, ruleFiles := e.loadRulesDirectory(ctx, cleanCwd, rulesDir)
			sections = append(sections, ruleSecs...)
			previewFiles = append(previewFiles, ruleFiles...)
		}
		if e.fs != nil {
			if _, ferr := e.fs.Stat(ctx, cleanCwd, "README.md"); ferr == nil {
				previewFiles = append(previewFiles, "README.md")
			}
		} else if info, serr := os.Stat(filepath.Join(cleanCwd, "README.md")); serr == nil && info.Mode().IsRegular() {
			previewFiles = append(previewFiles, "README.md")
		}
	}

	capSecs, capFiles := e.loadCaptainDriveInstructions(ctx, thread)
	sections = append(sections, capSecs...)
	previewFiles = append(previewFiles, capFiles...)
	return sections, previewFiles
}

func formatMemoryAppendix(topics []protocol.MemoryTopic) string {
	if len(topics) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("## Memory")
	written := 0
	for _, t := range topics {
		if written >= maxMemoryAppendixTopics {
			break
		}
		title := strings.TrimSpace(t.Title)
		if title == "" {
			title = strings.TrimSpace(t.File)
		}
		body := strings.TrimSpace(t.Body)
		desc := strings.TrimSpace(t.Description)
		if title == "" && body == "" && desc == "" {
			continue
		}
		var entry strings.Builder
		entry.WriteString("\n\n### ")
		entry.WriteString(title)
		if t.Scope != "" {
			entry.WriteString(" (")
			entry.WriteString(string(t.Scope))
			entry.WriteByte(')')
		}
		if desc != "" {
			entry.WriteByte('\n')
			entry.WriteString(desc)
		}
		if body != "" {
			entry.WriteByte('\n')
			entry.WriteString(body)
		}
		if sb.Len()+entry.Len() > maxMemoryAppendixBytes && written > 0 {
			break
		}
		sb.WriteString(entry.String())
		written++
	}
	if written == 0 {
		return ""
	}
	return sb.String()
}

func (e *Engine) abortAssistantMessage(ctx context.Context, msgID string) {
	if msgID == "" {
		return
	}
	if msg, err := e.store.GetMessage(ctx, msgID); err == nil {
		msg.Status = "aborted"
		msg.UpdatedAt = e.nowFn()
		if _, uerr := e.store.UpdateMessage(ctx, msg); uerr == nil && msg.ThreadID != "" {
			e.EmitHint(ctx, protocol.TableMessages, protocol.HintUpdate, msg.ID, protocol.HintScopes{ThreadID: msg.ThreadID, RunID: msg.RunID})
		}
	}
}

func (e *Engine) buildInstructions(ctx context.Context, thread protocol.Thread, prefs protocol.AppPreferences, cwd string) []provider.InstructionSection {
	instrSections, _ := e.loadInstructionFiles(ctx, thread, cwd)
	memories := e.loadActiveMemoryTopics(ctx, thread.ProjectID)
	normalCwd := e.resolveThreadCwd(ctx, thread)
	isolated := cwd != "" && normalCwd != "" && filepath.Clean(cwd) != filepath.Clean(normalCwd)
	return e.instructionSections(ctx, thread, prefs, instrSections, memories, isolated)
}

func formatNovaBasePrompt(thread protocol.Thread) string {
	return formatNovaBasePromptOptions(thread, false)
}

func formatNovaBasePromptOptions(thread protocol.Thread, isolated bool) string {
	isSubagent := thread.Kind == protocol.ThreadKindSubagent && thread.CaptainID == ""
	isCrew := thread.CaptainID != "" && thread.CaptainID != thread.ID
	isCaptain := thread.Kind == protocol.ThreadKindCaptain
	subDepth := 0
	if thread.Subagent != nil {
		subDepth = protocol.SubagentDepth(thread.Subagent.Path)
	}
	canSpawnSubagents := !isCrew && !isCaptain &&
		(thread.Kind == "" || thread.Kind == protocol.ThreadKindThread || (isSubagent && subDepth < protocol.MaxSubagentDepth))

	var b strings.Builder
	b.WriteString("## Glitched Nova Workspace & Built-in MCP Tools\n")
	b.WriteString("You are running inside Glitched Nova")
	if thread.ID != "" {
		fmt.Fprintf(&b, " (thread `%s`", thread.ID)
		if thread.Code != "" {
			fmt.Fprintf(&b, " / `%s`", thread.Code)
		}
		if thread.ProjectID != "" {
			fmt.Fprintf(&b, ", project `%s`", thread.ProjectID)
		}
		b.WriteString(")")
	}
	b.WriteString(" with the built-in `nova` MCP server connected.\n")
	b.WriteString("Use Nova's native MCP tools whenever appropriate:\n")
	if !isSubagent {
		b.WriteString("- **User Decisions (`Needs you` cards):** Whenever you need a user decision, approval, clarification, or next-step pick to continue, **ALWAYS call `clarify_questions`** with a concise `title` (what you need), brief `description` (context + your recommendation), and 2–4 concrete `options` (marking one `recommended: true`, with `allow_other: true`), then finish your turn and wait — NEVER bury questions inside prose at the end of a turn. When the card is all you need to say, write one short line pointing at it without repeating its title, options, or recommendation.\n")
	}
	b.WriteString("- **To-do list:** For work of three or more steps, keep a to-do list and update it as each step starts and finishes; make none for short questions. The user sees the list of `TodoWrite`, `update_plan` or the plan of an ACP agent by itself, so use that if you have it; with any other tool or none use Nova's `todos_set`. Never keep two lists.\n")
	if isSubagent || isCrew {
		b.WriteString("- **Secrets, Tool Discovery & History:** `tool_search` / `tool_call` (discover and invoke specialized deferred Nova tools on demand), `thread_read_item` (read full text/output of omitted or truncated items after a provider switch). Child/crew threads cannot call `request_credentials` directly — report needed secret names upward so your parent or Captain can request them; when secrets are already provisioned, Claude Code exports them via `CLAUDE_ENV_FILE` and other shells source `NOVA_SECRETS_ENV`.\n")
	} else {
		b.WriteString("- **Secrets, Tool Discovery & History:** `request_credentials` (ask the user for API keys/tokens/passwords via a private masked takeover card — never ask for secrets in chat or print/echo secret files; Claude Code exports them automatically via `CLAUDE_ENV_FILE`, other shells source `NOVA_SECRETS_ENV`), `tool_search` / `tool_call` (discover and invoke specialized deferred Nova tools on demand), `thread_read_item` (read full text/output of omitted or truncated items after a provider switch).\n")
	}
	b.WriteString("- **GitHub access:** in a managed sandbox, `git` and `gh` use the `gh` login of the hub, which is the machine where the main Nova daemon runs. It may be another machine than the one the user has the app on. If they report that access is missing, that is a setup problem: report the exact reason and fix they print and go on with work that doesn't need GitHub. Never ask the user for a GitHub token, in chat or with `request_credentials`.\n")
	if thread.ID != "" && !isolated {
		fmt.Fprintf(&b, "- Save verification screenshots and recordings in `%s/` for automatic capture. Use `artifact_save` for other files, `artifact_list` to inspect captures, and `artifact_attach_pr` to link them.\n", filepath.ToSlash(store.ArtifactDirectory(thread.ID)))
	}
	b.WriteString("- **Generative Visuals:** Use `show_visual` for crisp native KPI dashboards, charts, tables, and interactive controls; use `html_preview` then `html_render` for rich custom interactive HTML/SVG/Canvas pages embedded directly inline in the thread (supports `id` for in-place refinement and `window.nova` actions); use `show_image` to display local workspace images inline. Do not restate in prose what a visual already displays.\n")
	b.WriteString("- **In-App Browser (`nova-browser`):** `browser_tabs`, `browser_navigate`, `browser_snapshot`, `browser_screenshot`, `browser_click`, `browser_type`, `browser_select`, `browser_scroll`, `browser_wait_for` (drive tabs in Nova's desktop browser pane with per-thread tab leasing; take a snapshot first to get element refs like `s1e3`).\n")
	b.WriteString("- **Memory & Drive:** `memory_list`, `memory_get`, `memory_save`, `memory_forget`, `memory_supersede`, `drive_volumes`, `drive_tree`, `drive_read`, `drive_write`.\n")
	b.WriteString("- **Issues, PRs, & Automations:** `issue_list`, `issue_create`, `issue_update`, `issue_comment`, `pr_list`, `pr_overview`, `pr_checks`, `pr_comments`, `pr_comment`, `automation_list`, `automation_create` (defaults `enabled: false` for human approval), `automation_update`, `automation_trigger`.\n")
	if canSpawnSubagents {
		b.WriteString("- **Subagents:** Delegate parallel or context-heavy work to child subagents (up to 12 active per thread, max depth 3); do small lookups yourself. Every brief must be self-contained — a subagent does not see this conversation or earlier tool output. Use `subagent_draft` (pass `ref` to revise) then `subagent_start` to stage work, or `subagent_create` with `prompt` to launch in one call. Choose `placement`: `shared` runs read-only on your working tree (including uncommitted changes) for exploring/auditing; `fresh` creates an isolated git worktree and branch for code edits (keep parallel `fresh` writers on disjoint files, or pass `stack_on` with a sibling's pushed branch when changes build on each other). Route optionally with `host_id`, `provider_id`, `model_id`, and `effort`. Address children by path (`1`, `1.2`, `Subagent 1.2`) or ID with `subagent_list`, `subagent_read`, `subagent_message` (only when at rest — never while working), `subagent_stop` (stopped runs do not report), and `subagent_diff` (review `fresh` edits before shipping; `subagent_open_pr` requires full daemon authorization). Never poll or `wait` on subagents — completion reports arrive automatically once a subagent and its descendants settle.\n")
	}
	b.WriteString("- **Threads & Wait:** `thread_list`, `thread_get`, `thread_rename`, `thread_archive`, `wait`, `ports_list`, `skills_list`, `provider_capabilities`.\n")
	if !isSubagent {
		b.WriteString("- **Reply Actions:** Use `reply_actions` (`actions: [{ label, prompt, target: \"thread\" | \"subagent\", model?, cwd? }]`) to attach 1 to 4 concrete, self-contained next-step buttons to your reply when helpful. Pick `target: \"subagent\"` when the result should come back to this conversation so you can carry on with it. Pick `target: \"thread\"` when it is an independent piece of work the user may want to follow on its own. Write each `prompt` as a complete, self-contained brief; nothing runs until the user clicks a button. Call `reply_actions` before you write the reply text that places them, then put each returned `[Label](action:<id>)` link inline on the bullet or line it belongs to (for example `- Pebble sent a replacement link. [Fill in the form](action:<id>)`). Buttons you do not place inline still render below the reply.\n")
	}
	b.WriteString("- **Linked Threads:** A user message that starts with `[Title](thread:<id>)` links another Glitched Nova thread; read it with `thread_get` and `include_messages: true`.\n")
	switch {
	case isCaptain:
		b.WriteString("- **Multi-Host & Sandboxes:** `host_list`, `sandbox_providers`, `sandbox_list`, `sandbox_create`, `sandbox_start`, `sandbox_stop`. `crew_spawn` makes a new VM for each crew thread by default, so don't create one for it. Let threads share a VM with `share_with`, or name a machine connected to the hub with `host_id`; `host_list` shows those as `crewMachines`. Use one marked `notMadeForCrew` only when the task calls for that VM.")
	case canSpawnSubagents:
		b.WriteString("- **Multi-Host & Sandboxes:** `host_list`, `sandbox_providers`, `sandbox_list`, `sandbox_create`, `sandbox_start`, `sandbox_stop` (pass optional `host_id` on `subagent_draft` or `subagent_create` to delegate work across machines or cloud/Docker sandboxes).")
	case isCrew:
		b.WriteString("- **Multi-Host & Sandboxes:** `host_list`, `sandbox_providers`, `sandbox_list`, `sandbox_create`, `sandbox_start`, `sandbox_stop`. To start crew beside you, such as a reviewer of your uncommitted files, call `crew_spawn` with `share_with` set to your own thread ID and `worktree: \"checkout\"`.")
	default:
		b.WriteString("- **Multi-Host & Sandboxes:** `host_list`, `sandbox_providers`, `sandbox_list`, `sandbox_create`, `sandbox_start`, `sandbox_stop`.")
	}
	return b.String()
}

func formatCaptainRolePrompt(thread protocol.Thread, prefs protocol.AppPreferences) string {
	name := strings.TrimSpace(thread.Title)
	if name == "" {
		name = thread.ID
	}
	alias := ""
	if thread.CaptainMeta != nil && strings.TrimSpace(thread.CaptainMeta.Alias) != "" {
		alias = fmt.Sprintf(" (alias `%s`)", strings.TrimSpace(thread.CaptainMeta.Alias))
	}
	if custom := strings.TrimSpace(prefs.CaptainPrompt); custom != "" {
		return fmt.Sprintf("Captain identity: **%s**%s.\n\n%s", name, alias, custom)
	}
	return strings.Replace(
		protocol.DefaultCaptainRolePrompt,
		"You are a persistent Nova Captain",
		fmt.Sprintf("You are **%s**%s, a persistent Nova Captain", name, alias),
		1,
	)
}

func formatCrewRolePrompt(captain *protocol.Thread, prefs protocol.AppPreferences) string {
	label := captain.ID
	if strings.TrimSpace(captain.Title) != "" {
		label = fmt.Sprintf("%s (`%s`)", strings.TrimSpace(captain.Title), captain.ID)
	}
	if captain.CaptainMeta != nil && strings.TrimSpace(captain.CaptainMeta.Alias) != "" {
		label += fmt.Sprintf(" [alias: `%s`]", strings.TrimSpace(captain.CaptainMeta.Alias))
	}
	if custom := strings.TrimSpace(prefs.CrewPrompt); custom != "" {
		return fmt.Sprintf("Parent Captain: **%s**.\n\n%s", label, custom)
	}
	return strings.Replace(
		protocol.DefaultCrewRolePrompt,
		"operating under your Captain.",
		fmt.Sprintf("operating under Captain **%s**.", label),
		1,
	)
}

// instructionSections returns what Nova tells the agent of thread, by sections.
func (e *Engine) instructionSections(
	ctx context.Context,
	thread protocol.Thread,
	prefs protocol.AppPreferences,
	instrSections []string,
	memories []protocol.MemoryTopic,
	isolated bool,
) (sections []provider.InstructionSection) {
	add := func(name, text string) {
		if text = strings.TrimSpace(text); text == "" {
			return
		}
		// Files of one name can be in several places.
		unique := name
		for n := 2; slices.ContainsFunc(sections, func(s provider.InstructionSection) bool { return s.Name == unique }); n++ {
			unique = fmt.Sprintf("%s (%d)", name, n)
		}
		sections = append(sections, provider.InstructionSection{Name: unique, Text: text})
	}
	add("Glitched Nova", formatNovaBasePromptOptions(thread, isolated))
	if !isolated {
		add("Nova Drive", e.drivePrompt(ctx, thread))
	}

	if thread.Kind == protocol.ThreadKindSubagent && thread.CaptainID == "" {
		add("Your role", formatSubagentRolePrompt(thread))
	} else if thread.Kind == protocol.ThreadKindCaptain {
		add("Your role", formatCaptainRolePrompt(thread, prefs))
	} else if thread.CaptainID != "" && thread.CaptainID != thread.ID {
		if capThread, err := e.store.GetThread(ctx, thread.CaptainID); err == nil {
			add("Your role", formatCrewRolePrompt(&capThread, prefs))
		} else if c, err := e.store.CrewCaptain(ctx, thread.ID); err == nil {
			captain := protocol.Thread{ID: c.CaptainID, Title: c.Title, CaptainMeta: &protocol.CaptainMeta{Alias: c.Alias}}
			add("Your role", formatCrewRolePrompt(&captain, prefs))
			add("Your Captain's machine", captainElsewhereNote)
		}
	}

	add("The user's instructions", prefs.GlobalInstructions)
	for _, text := range instrSections {
		heading, _, _ := strings.Cut(text, "\n")
		add(strings.TrimPrefix(heading, "## "), text)
	}
	if thread.CaptainMeta != nil {
		add("Note of the Captain", thread.CaptainMeta.SystemNote)
	}
	add("Memory", formatMemoryAppendix(memories))
	return sections
}

// threadInstructions returns what a session of thread in cwd starts with.
func (e *Engine) threadInstructions(ctx context.Context, thread protocol.Thread, cwd string, isolated bool) []provider.InstructionSection {
	if !isolated {
		if _, sections, err := e.contextPreview(ctx, thread.ID); err == nil {
			return sections
		}
	}
	return e.buildInstructions(ctx, thread, e.agentPreferences(ctx), cwd)
}

// BuildContextPreview assembles the effective system prompt (including Nova base
// and Captain/Crew orchestration prompts, global instructions, global/workspace
// AGENTS.md, CLAUDE.md, .nova/rules/*, .cursor/rules/*, role-scoped Captain
// Drive docs, the Captain's own system note, and active memory topics),
// workspace files, active skills, and memory topic count for
// thread.contextPreview and session launch injection.
func (e *Engine) BuildContextPreview(ctx context.Context, threadID string) (protocol.ThreadContextPreviewResult, error) {
	res, _, err := e.contextPreview(ctx, threadID)
	return res, err
}

func (e *Engine) contextPreview(ctx context.Context, threadID string) (protocol.ThreadContextPreviewResult, []provider.InstructionSection, error) {
	thread, err := e.store.GetThread(ctx, threadID)
	if err != nil {
		return protocol.ThreadContextPreviewResult{}, nil, err
	}
	prefs := e.agentPreferences(ctx)

	cwd := strings.TrimSpace(thread.WorktreePath)
	if cwd == "" && thread.ProjectID != "" {
		if proj, perr := e.store.GetProject(ctx, thread.ProjectID); perr == nil {
			cwd = strings.TrimSpace(proj.RootPath)
		}
	}

	instrSections, previewFiles := e.loadInstructionFiles(ctx, thread, cwd)
	memories := e.loadActiveMemoryTopics(ctx, thread.ProjectID)

	sections := e.instructionSections(ctx, thread, prefs, instrSections, memories, false)
	res := protocol.ThreadContextPreviewResult{
		SystemPrompt: provider.JoinInstructions(sections),
		Files:        previewFiles,
		MemoryCount:  len(memories),
	}

	seenSkills := make(map[string]bool)
	disabledSkills := make(map[string]bool)
	if e.skills != nil && cwd != "" {
		if discovered, derr := e.skills.Discover(cwd, thread.ProjectID); derr == nil {
			marks, _ := e.store.SkillMarks(ctx)
			for _, sk := range discovered {
				if sk.Enabled && !store.SkillOff(marks, sk) {
					res.Skills = append(res.Skills, sk.Name)
					seenSkills[strings.ToLower(strings.TrimSpace(sk.Name))] = true
					if sk.SourcePath != "" {
						seenSkills[strings.ToLower(filepath.Base(filepath.Dir(sk.SourcePath)))] = true
					}
				}
			}
		}
	}
	if dbSkills, serr := e.store.ListSkills(ctx, protocol.SkillListParams{ProjectID: thread.ProjectID}); serr == nil {
		for _, sk := range dbSkills {
			key := strings.ToLower(strings.TrimSpace(sk.Name))
			if sk.Enabled {
				res.Skills = append(res.Skills, sk.Name)
				seenSkills[key] = true
			} else {
				disabledSkills[key] = true
			}
			if sk.SourcePath != "" {
				dirKey := strings.ToLower(filepath.Base(filepath.Dir(sk.SourcePath)))
				if sk.Enabled {
					seenSkills[dirKey] = true
				} else {
					disabledSkills[dirKey] = true
				}
			}
		}
	}
	return res, sections, nil
}

// --- Smart Local Heuristic Title Generation ---

var (
	codeFenceRe = regexp.MustCompile("(?s)```.*?```")
	urlRe       = regexp.MustCompile(`https?://\S+`)
	wsRe        = regexp.MustCompile(`\s+`)
)

func shouldAutoTitle(title string) bool {
	t := strings.TrimSpace(strings.ToLower(title))
	return t == "" || t == "new thread" || t == "untitled" || t == "new jam" || t == "untitled thread"
}

// GenerateLocalTitle derives a concise, human-readable title (<= 60 chars)
// locally from a user's initial prompt without requiring a cloud API call.
func GenerateLocalTitle(prompt string) string {
	s := codeFenceRe.ReplaceAllString(prompt, " ")
	s = urlRe.ReplaceAllString(s, " ")
	// Prefer the first non-empty line.
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(strings.TrimLeft(line, "#>-*• "))
		if line != "" {
			s = line
			break
		}
	}
	s = wsRe.ReplaceAllString(strings.TrimSpace(s), " ")
	if s == "" {
		return ""
	}

	// Strip common conversational prefixes.
	lower := strings.ToLower(s)
	for _, prefix := range []string{
		"please ", "can you ", "could you ", "would you ",
		"help me ", "i need you to ", "i want to ", "let's ",
	} {
		if strings.HasPrefix(lower, prefix) && len(s) > len(prefix)+4 {
			s = strings.TrimSpace(s[len(prefix):])
			lower = strings.ToLower(s)
		}
	}

	s = strings.TrimRight(s, ".!?:;")
	if s == "" {
		return ""
	}

	// Capitalize first rune cleanly.
	runes := []rune(s)
	runes[0] = unicode.ToUpper(runes[0])
	s = string(runes)

	if len(runes) <= maxAutoTitleLen {
		return s
	}
	cut := string(runes[:maxAutoTitleLen])
	if idx := strings.LastIndex(cut, " "); idx > maxAutoTitleLen/2 {
		cut = cut[:idx]
	}
	return strings.TrimRight(cut, " ,.;:-") + "…"
}

func truncateHead(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	return strings.ToValidUTF8(s[:maxBytes-len("...")], "") + "..."
}

func truncateTail(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	return s[len(s)-maxBytes:]
}

func nullableJSON(b []byte) any {
	if len(b) == 0 || string(b) == "null" || string(b) == "[]" {
		return nil
	}
	return string(b)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
