package state

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/visuals"
)

// SidebarMode switches between Nova's hybrid threads+captains list, split tabs,
// and activity triage feed.
type SidebarMode string

const (
	SidebarHybrid       SidebarMode = "hybrid"
	SidebarSplit        SidebarMode = "split"
	SidebarModeActivity SidebarMode = "activity"
)

// SplitSidebarTab chooses the active tab when SidebarMode == SidebarSplit.
type SplitSidebarTab string

const (
	SplitTabThreads  SplitSidebarTab = "threads"
	SplitTabCaptains SplitSidebarTab = "captains"
)

// NavPosition controls whether primary nav pages render at top or bottom of the sidebar.
type NavPosition string

const (
	NavBottom NavPosition = "bottom"
	NavTop    NavPosition = "top"
)

// ThreadGrouping controls how SidebarThreads groups items.
type ThreadGrouping string

const (
	GroupFlat     ThreadGrouping = "flat"
	GroupProjects ThreadGrouping = "projects"
	GroupFolders  ThreadGrouping = "folders"
)

// NavPage configures one sidebar navigation destination.
type NavPage struct {
	ID      string    `json:"id"`
	Route   RouteKind `json:"route"`
	Label   string    `json:"label"`
	Icon    string    `json:"icon"`
	Visible bool      `json:"visible"`
}

// DefaultNavPages returns Nova's 6 configurable sidebar navigation pages.
func DefaultNavPages() []NavPage {
	return []NavPage{
		{ID: "new", Route: RouteNew, Label: "New thread", Icon: "square.and.pencil", Visible: true},
		{ID: "threads", Route: RouteThreads, Label: "Threads", Icon: "tray.full", Visible: true},
		{ID: "issues", Route: RouteIssues, Label: "Issues", Icon: "circle.inset.filled", Visible: true},
		{ID: "pulls", Route: RoutePulls, Label: "Pull requests", Icon: "arrow.triangle.pull", Visible: true},
		{ID: "automations", Route: RouteAutomations, Label: "Automations", Icon: "bolt", Visible: true},
		{ID: "drive", Route: RouteDrive, Label: "Drive", Icon: "externaldrive", Visible: true},
	}
}

// SidebarState holds all persistent left-sidebar layout and filter state.
type SidebarState struct {
	Open                  bool
	Width                 float32
	Mode                  SidebarMode
	ActiveSplitTab        SplitSidebarTab
	NavPosition           NavPosition
	NavPages              []NavPage
	ThreadGrouping        ThreadGrouping
	ThreadFilter          string
	SettingsSearch        string
	ActiveSettingsSection string
	// SettingsProjectID asks Settings → Projects to select this project on its
	// next render (e.g. from the sidebar's "Project settings…"); Settings clears it.
	SettingsProjectID string
	CollapsedGroups   map[string]bool

	// Persistent MyGo widget states (non-transient).
	ScrollState        *ui.ScrollState
	FilterInputHandle  ui.Element
	SettingsSearchHand ui.Element
}

// EnsureScrollState returns ScrollState, lazily initializing it on zero-value SidebarState.
func (s *SidebarState) EnsureScrollState() *ui.ScrollState {
	if s.ScrollState == nil {
		s.ScrollState = ui.NewScrollState()
	}
	return s.ScrollState
}

// CommandPaletteMode selects the active mode of the Cmd+K modal.
type CommandPaletteMode string

const (
	CmdModeSearch  CommandPaletteMode = "search"
	CmdModeActions CommandPaletteMode = "actions"
	CmdModeCompose CommandPaletteMode = "compose"
)

// CommandPaletteState tracks the Cmd+K command palette overlay.
type CommandPaletteState struct {
	Open          bool
	Query         string
	Mode          CommandPaletteMode
	SelectedIndex int
	ComposeDraft  string
	InputHandle   ui.Element
}

// ToastKind classifies bottom-right toast notifications.
type ToastKind string

const (
	ToastInfo    ToastKind = "info"
	ToastSuccess ToastKind = "success"
	ToastWarning ToastKind = "warning"
	ToastError   ToastKind = "error"
)

// Toast is one transient notification displayed in the bottom-right toast stack.
type Toast struct {
	ID          string
	Kind        ToastKind
	Title       string
	Body        string
	ActionLabel string
	OnAction    func()
	CreatedAt   time.Time
	ExpiresAt   time.Time
	Open        bool // its whole text shows, so it stays until it is dismissed
}

// expires reports whether the toast goes by itself.
func (t Toast) expires() bool { return !t.Open && !t.ExpiresAt.IsZero() }

// ConnectionStatus reports the daemon WebSocket/IPC link state.
type ConnectionStatus string

const (
	ConnConnected    ConnectionStatus = "connected"
	ConnReconnecting ConnectionStatus = "reconnecting"
	ConnDisconnected ConnectionStatus = "disconnected"
)

// ModalState represents an active global confirmation or prompt dialog.
type ModalState struct {
	Kind         string
	Title        string
	Body         string
	ConfirmLabel string
	CancelLabel  string
	Danger       bool
	TargetID     string
	OnConfirm    func()
	AltLabel     string // A second way to go on, if not empty.
	OnAlt        func()
}

// AddProjectModalState tracks the unified global Add Project modal overlay.
type AddProjectModalState struct {
	Open       bool
	HostID     string
	InitialTab string // "", "github", "folder", "url"
	OnCreated  func(proj protocol.Project)
	OpenSeq    uint64
	FolderOf   string // the project that gets another folder, instead of a new project
}

// LaunchStepStatus tracks the lifecycle state of a single setup step during an
// asynchronous thread or Captain launch.
// PendingLaunch tracks an in-flight thread or Captain setup (sandbox provisioning,
// repository clone, worktree creation, and daemon thread/Captain startup) while
// the user is already viewing the live chat screen.
type PendingLaunch struct {
	ID            string // "pending-..." (also used as daemon LaunchID)
	Kind          protocol.ThreadKind
	Title         string
	HostID        string
	HostLabel     string
	ProjectID     string
	ProjectName   string
	WorktreeMode  string
	Branch        string
	ProviderID    string
	ModelID       string
	InitialPrompt string
	Attachments   []protocol.Attachment // of the first message; only where the launch started
	StartedAt     time.Time
	Steps         []LaunchStep
	Error         string
	Failed        bool
	Waiting       bool // still on this device until the hub is back
	RetryFn       func()

	request        *protocol.LaunchStartParams // when this client started it
	startedHere    bool
	localOnly      bool      // never sent or refused, so there is no setup on the hub to stop
	confirmedAt    time.Time // when the hub's record last arrived
	cancelDelivery context.CancelFunc
}

// AppState is the central UI state store shared across shell, tile, and Stage 3 views.
// Every field is persistent data or non-transient MyGo widget state (strictly mygo vet safe).
type AppState struct {
	Backend       Backend
	Sound         *theme.SoundPlayer
	VisualRuntime *visuals.Runtime
	unsaved map[string]func() []string // See TrackUnsaved.
	messageEdits map[string]*MessageEdits // by thread
	drafts composerDrafts // unsent, of the desktop's composers
	draftUploads  map[string]*DraftUploads   // by DraftKey
	// LocalDataDir is Nova's data folder on this machine, or "" if unknown.
	LocalDataDir string

	winMu sync.RWMutex
	win   *mygo.Window
	cards *func() string // Of the chat on the screen, see ShowCards.
	chats []*shownChat   // See ShowChat.
	// Away is set while the phone has another app in front, see SetAway.
	Away bool

	sigMu         sync.Mutex
	revSig        *ui.Signal[uint64]
	domainSigs    [domainCount]*ui.Signal[uint64]
	threadMsgSigs map[string]*threadSignals
	focusSig      *ui.Signal[uint64] // of WindowFocused
	windWakeSig   *ui.Signal[uint64]

	idSeq atomic.Int64

	// rosterGen numbers crew roster fetches (NextRosterGen).
	rosterGen atomic.Uint64
	// PhonePushProblem is why the hub can't send notifications to this phone, or
	// "".
	PhonePushProblem string

	// hubEpoch counts hub switches (HubEpoch).
	hubEpoch atomic.Uint64
	// messageSources has the one of each thread that was read (MessageRead).
	messageSourcesMu sync.Mutex
	messageSources   map[string]*messageSource
	// See MachineAsk. The last two are the newest answers that show.
	machineAsks, machineChanges atomic.Uint64
	hostsShown, sandboxesShown  uint64
	machinesSaved               chan struct{} // closed once the last ones are
	// The place last gone to, not by Back or a tab, and how many before it.
	visited string
	visits  uint64
	// requestsSeq numbers runtime-request changes (RequestsSeq);
	// requestsChangedAt holds, per thread, the sequence of its last change.
	requestsSeq       atomic.Uint64
	requestsChangedAt map[string]uint64
	// requestSnapshotGen numbers pending-request snapshot fetches
	// (NextRequestSnapshotGen); lastSnapshotGen is the newest one applied,
	// so an older fetch that lands later is dropped.
	requestSnapshotGen atomic.Uint64
	lastSnapshotGen    uint64
	// rosterApplied holds the generation of each Captain's applied roster;
	// rosterMaxGen the newest applied fetch and rosterListed the Captains it
	// listed; rosterFloor the generation at the last hub switch (older
	// fetches belong to the previous hub).
	rosterApplied map[string]uint64
	rosterMaxGen  uint64
	rosterListed  map[string]bool
	rosterFloor   uint64

	// Appearance
	DarkMode        bool
	ThemeMode       string // "system" | "light" | "dark"
	Accent          string // "Violet" | "Blue" | "Teal" | "Orange" | "Pink" (empty when custom)
	AccentColor     style.Color
	BackgroundColor style.Color
	SurfaceColor    style.Color
	BackgroundHex   string
	SurfaceHex      string
	WindSeed        uint32
	WindWakeSeq     uint64

	// Window Tabs & History
	Tabs         []Tab
	ActiveTabID  string
	LastThreadID string // thread context for pages such as Drive
	reopened     []string // Threads of the last start's tabs that no list had yet.
	reopenedLate bool     // Their pages no longer wait for the hub.
	ClosedTabs   []Tab

	// Left Sidebar
	Sidebar SidebarState

	// Inline thread rename in progress (sidebar row or thread header)
	Rename ThreadRenameState
	// renames tracks in-flight renames per thread (see RenameThread).
	renames   map[string]*renameFlight
	renameGen int
	// settingPicks has the unanswered changes per thread (see
	// ChangeThreadSettings).
	settingPicks map[string]*settingPicks
	issueEdits   map[issueOnHub]*issueEdits
	issueSending InFlight // of relations, by hub and issue


	// asyncDispatch, set by tests, runs RenameThread's backend call on a
	// goroutine and hands the result back through it.
	asyncDispatch func(func())

	keyboard   keyboardAsk
	cardAnswered struct { // see CardAnswered
		thread string
		at     time.Time
	}
	byKeyboard bool // see ByKeyboard
	// Typing reports whether the user is in a field that takes text.
	Typing func() bool

	addedProject   string // see ComposeInProject
	projectAdded   bool   // and the composer that shows has yet to take it

	// Per-Thread Tiling Tree Layouts
	Layouts map[string]*ThreadLayout

	// Global Overlays & Connection State
	CommandPalette      CommandPaletteState
	ShowNewCaptainModal bool
	AddProjectModal     AddProjectModalState
	Toasts              []Toast
	// ToastInset is the height at the window's bottom that toasts leave free.
	ToastInset          float32
	Connection          ConnectionStatus
	gitReads            []gitRead
	ConnectionError     string
	Modal               *ModalState
	BannerMessage       string
	BannerKind          ToastKind

	// Active Hub & Multi-Hub Control Server State
	Hubs         HubController
	ActiveHub    HubProfileView
	SavedHubs    []HubProfileView
	HubSwitching bool

	// Synced Domain Caches
	Projects  []protocol.Project
	Worktrees []protocol.Worktree
	Threads   []protocol.Thread
	Archived  ArchivedThreads
	// Subagents holds the synced kind=subagent threads, kept apart from
	// Threads so the top-level thread list never shows them.
	Subagents []protocol.Thread
	// ThreadsSeq increments every time Threads is refreshed from the hub, so
	// panes holding side-fetched thread data (e.g. Captain crew, which may be
	// kind=subagent and absent from Threads) know when to refetch.
	ThreadsSeq uint64

	// EventStreamSeq increments every time the hub's event stream starts.
	// Events of threads on other hosts are not replayed, so messages loaded
	// under an earlier value may be missing some.
	EventStreamSeq uint64
	hostStreamSeq  map[string]uint64 // the same for hosts that are back, see ThreadStreamSeq
	heldText       map[string]*heldText // pieces of replies that wait, by message
	textGaps       map[string]uint64
	textPieces     map[string]uint64
	// ArtifactsSeq increments only when TableThreadArtifacts hints arrive, so
	// artifact views do not refetch on unrelated state.Notify() dispatches.
	ArtifactsSeq uint64
	// CaptainRosters holds each Captain's captain.crewList result, refetched
	// alongside Captains on every thread hint. Read it via CaptainCrew.
	CaptainRosters  map[string][]protocol.Thread
	archivedCrew    map[string]*ArchivedCrew // by Captain, see LoadArchivedCrew
	read            readThreads
	PendingLaunches map[string]*PendingLaunch
	launchRevs      map[string]int64  // newest Launch.Rev seen, by launch
	branchSwitches  map[branchSwitchOf]*branchSwitch // while the hub has one
	launchedThreads map[string]string // launch ID -> the thread it made
	launchesListed  bool              // the hub's launches have been read
	ThreadErrors    map[string]string
	rollbacks       rollbackUndos
	// Retries are the threads whose retry is on its way to the hub.
	Retries InFlight
	UnsentMessages  map[string][]UnsentMessage // by thread, on any hub; change them through changeUnsent
	outbox          outbox
	machineWaking   map[string][]func()        // In-flight wakes by host and actions waiting for success
	ActiveMessages  map[string][]protocol.Message
	chatPlaces      map[string]ChatPlace       // where chats were left scrolled up
	promptsBefore   map[string]map[string]bool // by thread, see noteSend
	newestAsked     map[string]int             // by thread, see ShowNewest
	// turnEndedMessages holds, per thread, the IDs of messages a TurnEnd delta
	// settled. The daemon persists their final status before that delta, so a
	// streaming message.list snapshot of one is always stale.
	turnEndedMessages          map[string]map[string]bool
	sendingMessages            map[string]*protocol.Message // see TrackSendingMessage
	earlierThan                map[string]string            // by thread, the oldest message here that the hub has earlier ones than
	afterCopy                  map[string]string            // by thread, the message that a page from a copy was put before
	ActiveTurnItems            map[string][]protocol.TurnItem
	EarlierSteps               map[string][]protocol.EarlierItems
	stepLoads                  map[[2]string]stepLoad // by thread and FirstID, see LoadEarlierItems
	refreshingSteps            map[protocol.TurnItemCursor]bool
	ActiveRequests             map[string][]protocol.RuntimeRequest
	QueuedMessages             map[string][]protocol.QueuedMessage
	PromptSuggestions          map[string]protocol.PromptSuggestionDelta
	DismissedPromptSuggestions map[string]string // threadID -> dismissed runID (or "__any__" when runID empty)
	CommandOutputs             map[ItemKey]CommandOutput
	ToolInputs                 map[ItemKey]ToolInput
	commandOrder               []ItemKey   // of CommandOutputs, the latest last
	// ActiveReplyActions holds each thread's reply actions, merged
	// monotonically so a stale snapshot never regresses a started one.
	ActiveReplyActions map[string][]protocol.ReplyAction
	// PressingReplyActions marks reply actions whose press RPC is in flight.
	PressingReplyActions map[string]bool
	// PendingMessageJump holds a pending message ID to scroll to when opening a thread.
	PendingMessageJump map[string]string
	// pendingChatQuotes holds "Add to chat" text per thread ("" = Home), see AddToChat.
	pendingChatQuotes       map[string][]ChatQuote
	pendingShellCommands    map[shellCommandKey]string
	PreviewURLs                map[string]string
	VisualArtifacts            map[string]protocol.VisualArtifact
	VisualSidePaneIDs          map[string]string
	VisualSidePaneExternalURLs map[string]string
	PendingFileLines           map[string]int
	pendingDiffs               map[string]*DiffRequest // by thread and tab
	Folders                 []protocol.Folder
	Tags                    []protocol.Tag
	Captains                []protocol.Thread
	UnrecordedCaptains      []string // IDs of Captains that the hub has no record of, nil if it is too old to tell
	Issues                  []protocol.Issue
	IssueStates             []protocol.IssueState
	IssueLabels             []protocol.IssueLabel
	Pulls                   []protocol.PullRequest
	Automations             []protocol.Automation
	AutomationRuns          map[string][]protocol.AutomationRun
	DriveVolumes            []protocol.DriveVolume
	MemoryTopics            []protocol.MemoryTopic
	Skills                  []protocol.Skill
	SkillRegistryResults    []protocol.SkillRegistryItem
	SkillRegistryQuery      string
	skillSearchAgain        bool // What is installed changed during the search.
	SkillSearchLoading      bool
	SkillInstallBusy        map[string]bool
	SkillUpdates            []protocol.SkillUpdateInfo
	SkillUpdateCheckLoading bool
	SkillUpdateBusy         map[string]bool
	MCPServers              []protocol.MCPServer
	Providers               []protocol.ProviderInfo
	Models                  []protocol.ModelInfo
	HostProviders           map[string][]protocol.ProviderInfo
	ProvidersLoaded         bool
	ProjectsListed          bool // the hub has said which projects there are
	ThreadsListed           bool // the hub has said which threads there are, now or before
	still                   stillRows
	projectsOff             []protocol.Project // those of disabled machines, see leaveDisabled
	projectsAnswered        []string // see protocol.ProjectListResult
	projectReads            atomic.Uint64 // see StartProjectRead
	projectsRead            uint64 // the one that shows
	readingProjects         uint64 // the one for the user, or 0
	ProvidersLoading        bool
	CLIUpdates              []protocol.CLIUpdateStatus
	CLIUpdatesLoading       bool
	ShowCLIUpdatePopup      bool
	CLIUpdateDismissed      map[string]bool // keyed by hostId|provider|latest
	CLIUpdateBusy           map[string]bool // keyed by hostId|provider
	CLIUpdateNeedsIdle      map[string]bool // keyed by hostId|provider
	CLIUpdateOutput         map[string]string
	CLIUpdateError          map[string]string
	Hosts                   []protocol.Host
	DeletedMachines         []protocol.DeletedMachine
	SandboxProviders        []protocol.SandboxProviderInfo
	Sandboxes               []protocol.SandboxInstance
	sandboxGitHub           sandboxGitHub
	CustomThemes            []protocol.CustomTheme
	Preferences             protocol.AppPreferences
	prefsSaveMu             sync.Mutex
	pendingPrefs            []*prefsSave
	prefsSeq                atomic.Uint64            // saves begun and ended
	hubPrefs                *protocol.AppPreferences // what the hub has, as far as known
	prefsSaving             bool
	orderSaves              InFlight // the save of the sidebar's order
	prefsAwaited            bool // See AwaitHubPreferences.
	// OnOpenWorkspaceFile, when set, opens a workspace file at an optional
	// 1-based line number inside threadID's tiling layout. Wiring, kept across hub switches.
	OnOpenWorkspaceFile func(threadID, path string, line int) string
	// OnHubWanted, when set, hears that messages wait for the active hub and
	// nothing tries to reach it: again after each try that failed.
	OnHubWanted func()

	// EditDrafts is where the text of queued messages that are being edited is kept,
	// if not among the drafts here. queuedEdits has the chat of each edit by the
	// DraftKey of its thread, and queuedEditCalls the threads whose edit the hub is
	unansweredEdits map[string]protocol.MessageQueueEditParams // by hub and thread, see endUnansweredEdit
	// being asked about.
	EditDrafts      EditDrafts
	queuedEdits     map[string]string
	queuedEditCalls map[string]bool
	sentEditCalls   map[string]bool // threads whose edited message is on its way to the hub on screen

	// AddToNewThread puts d into the draft of a new thread, and returns what opens
	// it. If nil, it is that of the desktop.
	AddToNewThread func(d ComposerDraft) (open func())

	// OnThreadGone, when set, hears that a thread's client-side resources
	// (its browser pages) can go: its id as RemoveThread drops it, or ""
	// for every thread on a hub switch. Wiring, kept across hub switches.
	OnThreadGone func(threadID string)

	// EndSignIn ends the last sign-in at a sandbox provider, if it still runs.
	// It was begun for the hub on screen, and ends with a switch.
	EndSignIn func()
	// BeforeCloseShell, when set, ends the shell of a tab that the user closes
	// and then calls closeTab, or doesn't if they want to keep it.
	BeforeCloseShell func(threadID, tabID string, closeTab func())
	// ChatOverlay, when set, runs once as a thread's chat view is made,
	// inside its timeline, the room between its header and its dock
	// (banners, queue, composer): timeline and chat are the timeline's and
	// the whole chat column's elements, whose boxes it may follow. Wiring,
	// kept across hub switches.
	ChatOverlay func(threadID string, timeline, chat ui.Element)
	// BrowserToggle, when set, is what threadID's header browser toggle
	// does, and the toggle; read in a binding, it follows what changes it.
	// Wiring, kept across hub switches.
	BrowserToggle func(threadID string) (mode BrowserToggleMode, toggle func())
	DaemonInfo    *protocol.DaemonInfo
	Usage         *protocol.UsageSummary
	// PoolStatus is the daemon's account pool snapshot; nil until pool.status answers.
	PoolStatus *protocol.PoolStatus
	// RateLimits holds the latest subscription usage per provider account,
	// keyed by RateLimitKey(hostID, providerID).
	RateLimits          map[string]protocol.ProviderRateLimits
	rateLimitsFetchedAt time.Time
	rateLimitsFailedAt  time.Time
	rateLimitsRefused   bool // for good: only a reload or a manual refresh asks again
	// rateLimitClock times provider.rateLimits calls; nil is time.Now.
	rateLimitClock     func() time.Time
	rateLimitsLoading  bool
	rateLimitsAgain    bool // something changed while it was loading
	threadUsage        map[string]protocol.UsageThreadResult
	threadUsageLoading map[string]bool
	threadUsageAt      map[string]time.Time
	rateLimitGen       int

	hubSwitchSeq uint64 // see AskForHubSwitch

	// pullsGen counts hub switches, so pr.list answers from the old hub are dropped.
	pullsGen        uint64
	projectPulls    map[string]*ProjectPullsSync
	afterPulls      map[*ProjectPullsSync][]func() // run once the fetch under way has ended
	issuesListed    bool   // see IssuesListed
	issuesProblem   string // see IssuesProblem
	issuesApplied   IssuesApplied
	prAutopilots    map[string]*AutopilotState
	pullsCreated    uint64
	Notifications   []protocol.NotificationItem
	toastedNotifIDs map[string]bool

	// WindowShortcut runs the window's global action bound to mods+key,
	// reporting whether one ran. The shell sets it from its bindings, for
	// an editor to pass on the keys it keeps from its own handling.
	WindowShortcut func(mods ui.Modifiers, key ui.Key) bool

	// CDC invalidation tracking & hooks
	DirtyTables    map[string]int64
	LastEventSeq   int64
	OnHint         func(protocol.HintEvent)
	OnNotification func(protocol.NotificationItem)

	// TransferLaunch saves the draft side of a launch around an outbox change.
	// edit is nil for Send, or the first message going back to the composer.
	TransferLaunch func(id, project string, edit *ComposerDraft, commit func() error) error

	// OnMessageAccepted, when set, hears that a hub took a message or the start
	// of a thread that the user sent from here.
	OnMessageAccepted func()
	OnTerminalData func(protocol.TerminalDataDelta)
	OnTerminalExit func(protocol.TerminalExitDelta)
	OnGitChange    func(protocol.GitChangeDelta)
	OnFSChange     func(protocol.FSChangeDelta)
	OnBrowseFolder func(cb func(path string))
}

// NewAppState creates a ready-to-render AppState with sensible Nova defaults.
func NewAppState(backend Backend) *AppState {
	if backend == nil {
		backend = BaseBackend{}
	}
	st := &AppState{
		Backend:     backend,
		Sound:       theme.NewSoundPlayer(),
		ThemeMode:   "system",
		Accent:      theme.DefaultAccentName,
		AccentColor: theme.AccentByName(theme.DefaultAccentName),
		WindSeed:    1,
		Connection:  ConnConnected,
		ActiveHub:   DefaultLocalHubProfile(),
		Sidebar: SidebarState{
			Open:                  true,
			Width:                 theme.SidebarDefaultWidth,
			Mode:                  SidebarHybrid,
			ActiveSplitTab:        SplitTabThreads,
			NavPosition:           NavTop,
			NavPages:              DefaultNavPages(),
			ThreadGrouping:        GroupFlat,
			ActiveSettingsSection: "general",
			CollapsedGroups:       make(map[string]bool),
			ScrollState:           ui.NewScrollState(),
		},
		Layouts:                    make(map[string]*ThreadLayout),
		PendingLaunches:            make(map[string]*PendingLaunch),
		ThreadErrors:               make(map[string]string),
		ActiveMessages:             make(map[string][]protocol.Message),
		ActiveTurnItems:            make(map[string][]protocol.TurnItem),
		EarlierSteps:               make(map[string][]protocol.EarlierItems),
		ActiveRequests:             make(map[string][]protocol.RuntimeRequest),
		QueuedMessages:             make(map[string][]protocol.QueuedMessage),
		PromptSuggestions:          make(map[string]protocol.PromptSuggestionDelta),
		DismissedPromptSuggestions: make(map[string]string),
		CommandOutputs:             make(map[ItemKey]CommandOutput),
		ActiveReplyActions:         make(map[string][]protocol.ReplyAction),
		PressingReplyActions:       make(map[string]bool),
		PreviewURLs:                make(map[string]string),
		VisualArtifacts:            make(map[string]protocol.VisualArtifact),
		VisualSidePaneIDs:          make(map[string]string),
		VisualSidePaneExternalURLs: make(map[string]string),
		PendingFileLines:           make(map[string]int),
		AutomationRuns:             make(map[string][]protocol.AutomationRun),
		HostProviders:              make(map[string][]protocol.ProviderInfo),
		SkillInstallBusy:           make(map[string]bool),
		SkillUpdateBusy:            make(map[string]bool),
		CLIUpdateDismissed:         make(map[string]bool),
		CLIUpdateBusy:              make(map[string]bool),
		CLIUpdateNeedsIdle:         make(map[string]bool),
		CLIUpdateOutput:            make(map[string]string),
		CLIUpdateError:             make(map[string]string),
		toastedNotifIDs:            make(map[string]bool),
		DirtyTables:                make(map[string]int64),
		Preferences: protocol.AppPreferences{
			SidebarOpen:         true,
			SidebarWidth:        theme.SidebarDefaultWidth,
			SidebarLayout:       string(SidebarHybrid),
			SidebarGroup:        string(GroupFlat),
			PagesAtTop:          true,
			ThemeMode:           "system",
			CodeFontSize:        13,
			DiffLayout:          "split",
			SubmitBehavior:      "enter",
			SwitchExistingTab:   true,
			SystemNotifications: true,
			CompletionSound:     "chime",
		},
	}
	st.NewTab(Route{Kind: RouteNew})
	return st
}

// AttachWindow binds a live MyGo window so Dispatch marshals background updates
// onto the UI thread via win.Update. Pass nil to detach.
func (s *AppState) AttachWindow(win *mygo.Window) {
	s.winMu.Lock()
	s.win = win
	s.winMu.Unlock()
}

// SetAway notes whether the phone has another app in front. A window tells that
// by itself (ui.Context.WindowActive), but on a phone it stays active.
func (s *AppState) SetAway(away bool) {
	if s.Away != away {
		s.Away = away
		s.Touch(DomainNav)
	}
}

// Window returns the attached *mygo.Window, or nil in headless mode.
func (s *AppState) Window() *mygo.Window {
	s.winMu.RLock()
	defer s.winMu.RUnlock()
	return s.win
}

// Dispatch executes fn on the UI thread via win.Update when attached to a live
// MyGo window, or executes fn directly when running headless (e.g. ui.NewTester),
// and notifies reactive subscribers afterwards.
func (s *AppState) Dispatch(fn func()) {
	if fn == nil {
		return
	}
	s.winMu.RLock()
	win := s.win
	s.winMu.RUnlock()
	if win != nil {
		win.Update(func() {
			fn()
			s.Notify()
		})
		return
	}
	fn()
	s.Notify()
}

// DispatchQuiet executes fn on the UI thread via win.Update when attached to a
// live MyGo window, or executes fn directly when headless, WITHOUT calling
// Notify(). Callers must wake only the specific domains or thread signals they
// mutated via Touch / TouchThreadMessages.
func (s *AppState) DispatchQuiet(fn func()) {
	if fn == nil {
		return
	}
	s.winMu.RLock()
	win := s.win
	s.winMu.RUnlock()
	if win != nil {
		win.Update(fn)
		return
	}
	fn()
}

func (s *AppState) nextID(prefix string) string {
	n := s.idSeq.Add(1)
	return fmt.Sprintf("%s-%d", prefix, n)
}

// SetProviders replaces Providers and rebuilds Models from the live CLI model
// catalogs attached to each provider.
func (s *AppState) SetProviders(providers []protocol.ProviderInfo) {
	s.Providers = providers
	// What was asked of one machine before is older.
	for hostID := range s.HostProviders {
		if fresh := providersOf(providers, hostID); len(fresh) > 0 {
			s.HostProviders[hostID] = fresh
		}
	}
	s.ProvidersLoaded = true
	s.ProvidersLoading = false
	models := make([]protocol.ModelInfo, 0, len(providers)*4)
	seen := make(map[string]struct{})
	for _, pr := range providers {
		for _, m := range pr.Models {
			if m.ID == "" {
				continue
			}
			if m.ProviderID == "" {
				m.ProviderID = pr.ID
			}
			key := m.ProviderID + "\x00" + m.ID
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			models = append(models, m)
		}
	}
	s.Models = models
	s.Touch(DomainData)
}

// SetPoolStatus stores a copy of the account pool snapshot.
func (s *AppState) SetPoolStatus(st *protocol.PoolStatus) {
	if st == nil {
		s.PoolStatus = nil
	} else {
		cp := *st
		s.PoolStatus = &cp
	}
	s.Touch(DomainData)
}

// IsProviderPooled reports whether the pool routes providerID's traffic: its
// routing is on and either a proxying parent serves it or an enabled account
// for it exists.
func (s *AppState) IsProviderPooled(providerID string) bool {
	st := s.PoolStatus
	if st == nil {
		return false
	}
	var routed, parentServes bool
	switch protocol.PoolProvider(providerID) {
	case protocol.PoolProviderClaude:
		routed = st.Routing.Claude
		parentServes = st.Parent != nil && st.Parent.Availability.Claude
	case protocol.PoolProviderCodex:
		routed = st.Routing.Codex
		parentServes = st.Parent != nil && st.Parent.Availability.Codex
	default:
		return false
	}
	if !routed {
		return false
	}
	if parentServes && st.Parent.Mode == protocol.PoolParentProxy {
		return true
	}
	for _, a := range st.Accounts {
		if a.Enabled && string(a.Provider) == providerID {
			return true
		}
	}
	return false
}

// HostByID looks up a cached host by ID (or returns the local host when id is "local").
func (s *AppState) HostByID(id string) (*protocol.Host, bool) {
	if s == nil {
		return nil, false
	}
	trimmed := strings.TrimSpace(id)
	if trimmed == "" || trimmed == "local" {
		for i := range s.Hosts {
			if s.Hosts[i].IsLocal || s.Hosts[i].Kind == protocol.HostKindLocal || s.Hosts[i].ID == "local" {
				return &s.Hosts[i], true
			}
		}
		return nil, false
	}
	for i := range s.Hosts {
		if s.Hosts[i].ID == trimmed {
			return &s.Hosts[i], true
		}
	}
	return nil, false
}

// SameHost reports whether two host IDs mean the same machine. The hub's own
// has several.
func (s *AppState) SameHost(a, b string) bool {
	if !s.IsRemoteHost(a) || !s.IsRemoteHost(b) {
		return s.IsRemoteHost(a) == s.IsRemoteHost(b)
	}
	return strings.TrimSpace(a) == strings.TrimSpace(b)
}

// IsRemoteHost reports whether hostID refers to a non-local machine or sandbox.
func (s *AppState) IsRemoteHost(hostID string) bool {
	trimmed := strings.TrimSpace(hostID)
	if trimmed == "" || trimmed == "local" {
		return false
	}
	if s != nil {
		if h, ok := s.HostByID(trimmed); ok {
			return !h.IsLocal && h.Kind != protocol.HostKindLocal
		}
	}
	return true
}

// CloudProviderHostID returns the virtual host ID for launching a fresh cloud
// sandbox on provider id, or "" when id is empty.
func CloudProviderHostID(id protocol.SandboxProviderID) string {
	trimmed := strings.TrimSpace(string(id))
	if trimmed == "" {
		return ""
	}
	return protocol.CloudProviderHostPrefix + trimmed
}

// ParseCloudProviderHostID extracts the sandbox provider ID from a virtual
// cloud host ID ("cloud:<provider>").
func ParseCloudProviderHostID(hostID string) (protocol.SandboxProviderID, bool) {
	return protocol.ParseCloudProviderHostID(hostID)
}

// IsCloudProviderHost reports whether hostID targets an on-demand cloud
// sandbox provider rather than a local machine or existing host.
func (s *AppState) IsCloudProviderHost(hostID string) bool {
	_, ok := ParseCloudProviderHostID(hostID)
	return ok
}

// SandboxProvisionTimeout is the RPC timeout used for sandbox provisioning
// actions (create, start, fork, snapshot, and cloud thread/captain launches),
// which may pull container images or build base snapshots on first run.
const SandboxProvisionTimeout = 4 * time.Minute

// ConfiguredSandboxProviders returns all sandbox providers with configured
// credentials, preserving deterministic order.
func (s *AppState) ConfiguredSandboxProviders() []protocol.SandboxProviderInfo {
	if s == nil || len(s.SandboxProviders) == 0 {
		return nil
	}
	out := make([]protocol.SandboxProviderInfo, 0, len(s.SandboxProviders))
	for _, sp := range s.SandboxProviders {
		if sp.Credentials.Configured {
			out = append(out, sp)
		}
	}
	return out
}

// IsSandboxProviderConfigured reports whether providerID has configured credentials.
func (s *AppState) IsSandboxProviderConfigured(providerID protocol.SandboxProviderID) bool {
	for _, sp := range s.ConfiguredSandboxProviders() {
		if sp.ID == providerID {
			return true
		}
	}
	return false
}

// NormalizeLaunchHostID resolves a host selection for thread and captain
// creation pickers. Individual sandbox instances are never selectable as
// standalone launch targets (they map to their configured cloud provider or
// fall back to local), and deleted/disabled/unknown host IDs fall back to
// local ("").
func (s *AppState) NormalizeLaunchHostID(hostID string) string {
	trimmed := strings.TrimSpace(hostID)
	if trimmed == "" || trimmed == "local" {
		return ""
	}
	if pid, ok := ParseCloudProviderHostID(trimmed); ok {
		if s == nil || len(s.SandboxProviders) == 0 || s.IsSandboxProviderConfigured(pid) {
			return CloudProviderHostID(pid)
		}
		return ""
	}
	if s == nil {
		return ""
	}
	h, ok := s.HostByID(trimmed)
	if !ok || h == nil || h.IsLocal || h.Kind == protocol.HostKindLocal {
		return ""
	}
	if h.Kind == protocol.HostKindSandbox { // It gets a new one, so the state of this one doesn't count.
		if h.Sandbox != nil && s.IsSandboxProviderConfigured(h.Sandbox.ProviderID) {
			return CloudProviderHostID(h.Sandbox.ProviderID)
		}
		return ""
	}
	if s.HostDisabled(h.ID) {
		return ""
	}
	return h.ID
}

// LaunchMachines are the user's other machines that new work can run on. The
// hub's own machine and the sandboxes aren't among them.
func (s *AppState) LaunchMachines() []protocol.Host {
	return slices.DeleteFunc(slices.Clone(s.Hosts), func(h protocol.Host) bool {
		return h.IsLocal || h.Kind == protocol.HostKindLocal || h.Kind == protocol.HostKindSandbox || s.NormalizeLaunchHostID(h.ID) == ""
	})
}

// ProjectCloneURL returns a cloneable Git URL of proj, or "".
func ProjectCloneURL(proj protocol.Project) string { return protocol.ProjectCloneURL(proj) }

// HostDisplayName returns a concise human-readable label for hostID.
func (s *AppState) HostDisplayName(hostID string) string {
	trimmed := strings.TrimSpace(hostID)
	if pid, ok := ParseCloudProviderHostID(trimmed); ok {
		if SandboxProviderIsLocal(pid) {
			return SandboxProviderShortName(pid)
		}
		remoteCount := 0
		if s != nil {
			for _, sp := range s.ConfiguredSandboxProviders() {
				if !SandboxProviderIsLocal(sp.ID) {
					remoteCount++
				}
			}
		}
		if remoteCount <= 1 {
			return "Cloud"
		}
		return "Cloud · " + SandboxProviderShortName(pid)
	}
	if !s.IsRemoteHost(trimmed) {
		if s != nil {
			if !s.hubIsHere() {
				return s.ActiveHubLabel() // as in HostPlace: the hub may call itself "This Machine"
			}
			if h, ok := s.HostByID("local"); ok && strings.TrimSpace(h.Name) != "" {
				return strings.TrimSpace(h.Name)
			}
			if s.IsRemoteHub() {
				return s.ActiveHubLabel()
			}
		}
		return "Local Mac"
	}
	if m, gone := s.DeletedMachine(trimmed); gone && m.Name != "" {
		return m.Name
	}
	if s != nil {
		if h, ok := s.HostByID(trimmed); ok {
			if strings.TrimSpace(h.Name) != "" {
				return strings.TrimSpace(h.Name)
			}
			if h.Sandbox != nil && h.Sandbox.ProviderID != "" {
				return SandboxProviderShortName(h.Sandbox.ProviderID)
			}
			if strings.TrimSpace(h.Hostname) != "" {
				return strings.TrimSpace(h.Hostname)
			}
		}
		for _, sb := range s.Sandboxes {
			if sb.HostID == trimmed || sb.ID == trimmed {
				if strings.TrimSpace(sb.Name) != "" {
					return strings.TrimSpace(sb.Name)
				}
				return SandboxProviderShortName(sb.ProviderID)
			}
		}
	}
	return trimmed
}

// SandboxProviderIsLocal reports whether a sandbox provider runs locally on the
// host machine (such as Docker Desktop/OrbStack) rather than in a remote cloud.
func SandboxProviderIsLocal(id protocol.SandboxProviderID) bool {
	return id == protocol.SandboxProviderDocker
}

// SandboxProviderSubtitle returns the menu subtitle describing a fresh sandbox
// launch for provider id.
func SandboxProviderSubtitle(id protocol.SandboxProviderID) string {
	if SandboxProviderIsLocal(id) {
		return "New local Docker sandbox"
	}
	return "New cloud sandbox"
}

// SandboxProviderIcon returns the SF Symbol name for a sandbox provider.
func SandboxProviderIcon(id protocol.SandboxProviderID) string {
	if SandboxProviderIsLocal(id) {
		return "shippingbox"
	}
	return "cloud"
}

// IsSandboxHost reports whether hostID targets an on-demand sandbox provider
// ("cloud:<provider>") or a concrete running sandbox host.
func (s *AppState) IsSandboxHost(hostID string) bool {
	if s == nil {
		return false
	}
	if s.IsCloudProviderHost(hostID) {
		return true
	}
	if h, ok := s.HostByID(hostID); ok && h != nil && h.Kind == protocol.HostKindSandbox {
		return true
	}
	return false
}

// AntigravitySignIn says what is missing before Antigravity can run on hostID,
// and what to do. Its sign-in belongs to one machine: the hub's isn't shared.
func (s *AppState) AntigravitySignIn(hostID string) (title, body string, missing bool) {
	if s == nil {
		return "", "", false
	}
	if id, ok := ParseCloudProviderHostID(hostID); ok {
		if SandboxProviderIsLocal(id) {
			return "", "", false // Docker's sandboxes share a sign-in, which only they know.
		}
		return "A new sandbox isn't signed in to Antigravity",
			"The hub's sign-in isn't shared with sandboxes. Once the sandbox runs, run agy acp --login in its terminal.", true
	}
	for _, pr := range s.ProvidersForHost(hostID) {
		if !strings.EqualFold(strings.TrimSpace(pr.ID), "antigravity") || !pr.Available || pr.Authenticated {
			continue
		}
		if s.IsSandboxHost(hostID) {
			return "Antigravity isn't signed in on this sandbox",
				"The hub's sign-in isn't shared with sandboxes. Run agy acp --login in this sandbox's terminal.", true
		}
		where := "the hub"
		if h, ok := s.HostByID(hostID); ok && s.IsRemoteHost(hostID) && h.Name != "" {
			where = h.Name
		}
		return "Antigravity isn't signed in on " + where, "Run agy acp --login in a terminal there.", true
	}
	return "", "", false
}

// HasLocalAntigravityProvider reports whether the Antigravity (Gemini)
// provider is present locally with models or availability.
func (s *AppState) HasLocalAntigravityProvider() bool {
	if s == nil {
		return false
	}
	for _, pr := range s.Providers {
		if s.IsRemoteHost(pr.HostID) {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(pr.ID), "antigravity") && (pr.Available || len(pr.Models) > 0) {
			return true
		}
	}
	return false
}

// CaptainBootstrapPrefix is the leading text of the daemon's auto-sent initial
// Captain bootstrap instructions message.
const CaptainBootstrapPrefix = "You have been launched as a Nova Captain"

// IsCaptainBootstrapMessage reports whether msg is a Captain's auto-sent
// bootstrap instructions prompt rather than a normal user chat message.
func IsCaptainBootstrapMessage(msg protocol.Message) bool {
	if msg.Role != protocol.RoleUser {
		return false
	}
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		for _, pt := range msg.Parts {
			if t := strings.TrimSpace(pt.Text); t != "" {
				text = t
				break
			}
		}
	}
	return strings.HasPrefix(text, CaptainBootstrapPrefix)
}

// SandboxProviderShortName returns a compact label for a sandbox provider ID.
func SandboxProviderShortName(id protocol.SandboxProviderID) string {
	return protocol.SandboxProviderShortName(id)
}

// UpsertHost inserts or updates a host in s.Hosts by ID.
func (s *AppState) UpsertHost(h protocol.Host) {
	if s == nil || h.ID == "" {
		return
	}
	s.machineChanges.Add(1)
	if idx := slices.IndexFunc(s.Hosts, func(c protocol.Host) bool { return c.ID == h.ID }); idx >= 0 {
		s.Hosts[idx] = h
		s.leaveDisabled()
		s.Touch(DomainData)
		return
	}
	if h.IsLocal || h.Kind == protocol.HostKindLocal {
		s.Hosts = append([]protocol.Host{h}, s.Hosts...)
		s.Touch(DomainData)
		return
	}
	s.Hosts = append(s.Hosts, h)
	s.Touch(DomainData)
}

// RemoveHost deletes the host with id from s.Hosts.
func (s *AppState) RemoveHost(id string) {
	if s == nil || id == "" {
		return
	}
	s.machineChanges.Add(1)
	s.Hosts = slices.DeleteFunc(s.Hosts, func(h protocol.Host) bool { return h.ID == id })
	s.Touch(DomainData)
}

// UpsertSandbox inserts or updates a sandbox instance in s.Sandboxes by ID.
func (s *AppState) UpsertSandbox(sb protocol.SandboxInstance) {
	if s == nil || sb.ID == "" {
		return
	}
	s.machineChanges.Add(1)
	if idx := slices.IndexFunc(s.Sandboxes, func(c protocol.SandboxInstance) bool { return c.ID == sb.ID }); idx >= 0 {
		s.Sandboxes[idx] = sb
		s.Touch(DomainData)
		return
	}
	s.Sandboxes = append([]protocol.SandboxInstance{sb}, s.Sandboxes...)
	s.Touch(DomainData)
}

// RemoveSandbox deletes the sandbox instance with id from s.Sandboxes.
func (s *AppState) RemoveSandbox(id string) {
	if s == nil || id == "" {
		return
	}
	s.machineChanges.Add(1)
	s.Sandboxes = slices.DeleteFunc(s.Sandboxes, func(sb protocol.SandboxInstance) bool { return sb.ID == id })
	s.Touch(DomainData)
}

// SetHostProviders caches provider/model catalogs scoped to a specific remote host.
func (s *AppState) SetHostProviders(hostID string, providers []protocol.ProviderInfo) {
	if s == nil {
		return
	}
	if !s.IsRemoteHost(hostID) {
		s.SetProviders(providers)
		return
	}
	if s.HostProviders == nil {
		s.HostProviders = make(map[string][]protocol.ProviderInfo)
	}
	cloned := make([]protocol.ProviderInfo, len(providers))
	for i, pr := range providers {
		if pr.HostID == "" {
			pr.HostID = hostID
		}
		cloned[i] = pr
	}
	s.HostProviders[hostID] = cloned
	s.Touch(DomainData)
}

// IsSandboxCompatibleProvider reports whether providerID is supported inside
// Linux cloud/Docker sandboxes (which pre-install claude, codex, and
// antigravity/agy natively).
func IsSandboxCompatibleProvider(providerID string) bool {
	switch strings.ToLower(strings.TrimSpace(providerID)) {
	case "claude", "codex", "antigravity":
		return true
	default:
		return false
	}
}

// ProvidersForHost returns providers scoped to hostID, falling back cleanly to
// local providers when hostID is local, empty, or an on-demand cloud provider.
// For on-demand cloud providers, Linux-sandbox-compatible providers (claude,
// codex, antigravity) are preferred when available.
func (s *AppState) ProvidersForHost(hostID string) []protocol.ProviderInfo {
	if s == nil {
		return nil
	}
	isCloud := s.IsCloudProviderHost(hostID)
	if !s.IsRemoteHost(hostID) || isCloud {
		out := make([]protocol.ProviderInfo, 0, len(s.Providers))
		for _, pr := range s.Providers {
			if !s.IsRemoteHost(pr.HostID) {
				out = append(out, pr)
			}
		}
		if len(out) == 0 {
			out = slices.Clone(s.Providers)
		}
		if isCloud {
			compat := make([]protocol.ProviderInfo, 0, len(out))
			for _, pr := range out {
				if IsSandboxCompatibleProvider(pr.ID) {
					compat = append(compat, pr)
				}
			}
			if len(compat) > 0 {
				return compat
			}
		}
		return out
	}
	if s.HostProviders != nil {
		if cached := s.HostProviders[hostID]; len(cached) > 0 {
			return slices.Clone(cached)
		}
	}
	return providersOf(s.Providers, hostID)
}

func providersOf(providers []protocol.ProviderInfo, hostID string) []protocol.ProviderInfo {
	out := make([]protocol.ProviderInfo, 0, len(providers))
	for _, pr := range providers {
		if pr.HostID == hostID {
			out = append(out, pr)
		}
	}
	return out
}

// CatalogHost is the machine whose models to offer on hostID: the hub, until
// that machine has reported its own.
func (s *AppState) CatalogHost(hostID string) string {
	if s != nil && s.IsRemoteHost(hostID) && len(s.ProvidersForHost(hostID)) == 0 && len(s.ModelsForHost(hostID)) == 0 {
		return ""
	}
	return hostID
}

// ModelsForHost returns deduplicated models available on hostID, falling back
// cleanly to local models when hostID is local, empty, or an on-demand cloud provider.
// For on-demand cloud providers, Linux-sandbox-compatible providers (claude,
// codex, antigravity) are preferred when available.
func (s *AppState) ModelsForHost(hostID string) []protocol.ModelInfo {
	if s == nil {
		return nil
	}
	isCloud := s.IsCloudProviderHost(hostID)
	provs := s.ProvidersForHost(hostID)
	out := make([]protocol.ModelInfo, 0, len(provs)*4)
	seen := make(map[string]struct{})
	addModel := func(m protocol.ModelInfo, fallbackProvID string) {
		if m.ID == "" {
			return
		}
		if m.ProviderID == "" {
			m.ProviderID = fallbackProvID
		}
		key := m.ProviderID + "\x00" + m.ID
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		out = append(out, m)
	}
	for _, pr := range provs {
		for _, m := range pr.Models {
			addModel(m, pr.ID)
		}
	}
	isRemote := s.IsRemoteHost(hostID) && !isCloud
	for _, m := range s.Models {
		if isRemote {
			if m.HostID == hostID {
				addModel(m, m.ProviderID)
			}
		} else if !s.IsRemoteHost(m.HostID) {
			addModel(m, m.ProviderID)
		}
	}
	if isCloud {
		compat := make([]protocol.ModelInfo, 0, len(out))
		for _, m := range out {
			if IsSandboxCompatibleProvider(m.ProviderID) {
				compat = append(compat, m)
			}
		}
		if len(compat) > 0 {
			return compat
		}
	}
	return out
}

// UpsertProject inserts or updates a project in s.Projects by ID.
func (s *AppState) UpsertProject(p protocol.Project) {
	if s == nil || p.ID == "" {
		return
	}
	if idx := slices.IndexFunc(s.Projects, func(c protocol.Project) bool { return c.ID == p.ID }); idx >= 0 {
		s.Projects[idx] = p
		s.leaveDisabled()
		s.Touch(DomainData)
		return
	}
	s.Projects = append(s.Projects, p)
	s.leaveDisabled()
	s.Touch(DomainData)
}

// RemoveProject drops a project from s.Projects by ID, returning the removed
// project and its former index so callers can roll back an optimistic removal.
func (s *AppState) RemoveProject(id string) (protocol.Project, int, bool) {
	if s == nil || id == "" {
		return protocol.Project{}, -1, false
	}
	idx := slices.IndexFunc(s.Projects, func(c protocol.Project) bool { return c.ID == id })
	if idx < 0 {
		return protocol.Project{}, -1, false
	}
	removed := s.Projects[idx]
	s.Projects = slices.Delete(s.Projects, idx, idx+1)
	s.Touch(DomainData)
	return removed, idx, true
}

// RestoreProjectAt reinserts a project at idx (clamped), replacing any existing
// entry with the same ID.
func (s *AppState) RestoreProjectAt(p protocol.Project, idx int) {
	if s == nil || p.ID == "" {
		return
	}
	s.Projects = slices.DeleteFunc(s.Projects, func(c protocol.Project) bool { return c.ID == p.ID })
	idx = max(0, min(idx, len(s.Projects)))
	s.Projects = slices.Insert(s.Projects, idx, p)
	s.leaveDisabled()
	s.Touch(DomainData)
}

// NormalizeRepoRef normalizes a GitHub repository reference, Git URL, or
// RepoIdentity into a canonical lowercased "owner/repo" (or host-stripped repo
// path) for duplicate detection. Returns "" for local-only identities such as
// "root:..." or "gitdir:..." and filesystem paths.
func NormalizeRepoRef(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "root:") || strings.HasPrefix(lower, "gitdir:") {
		return ""
	}
	if strings.HasPrefix(lower, "remote:") {
		s = strings.TrimSpace(s[len("remote:"):])
	}
	if s == "" || strings.HasPrefix(s, "/") || strings.HasPrefix(s, ".") || strings.HasPrefix(s, "~") {
		return ""
	}
	if idx := strings.Index(s, "://"); idx >= 0 {
		rest := s[idx+3:]
		if slash := strings.IndexByte(rest, '/'); slash >= 0 {
			s = rest[slash+1:]
		} else {
			return ""
		}
	} else if strings.Contains(s, "@") && strings.Contains(s, ":") {
		if colon := strings.IndexByte(s, ':'); colon >= 0 {
			s = s[colon+1:]
		}
	}
	if q := strings.IndexAny(s, "?#"); q >= 0 {
		s = s[:q]
	}
	s = strings.Trim(s, "/")
	s = strings.TrimSuffix(s, ".git")
	s = strings.Trim(s, "/")
	if s == "" || strings.ContainsAny(s, " \t\n\r\\") {
		return ""
	}
	parts := strings.Split(s, "/")
	if len(parts) >= 3 && strings.Contains(parts[0], ".") {
		parts = parts[1:]
	}
	if len(parts) < 2 {
		return ""
	}
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return ""
		}
	}
	return strings.ToLower(strings.Join(parts, "/"))
}

// FindExistingProject checks s.Projects on the matching host scope (normalizing
// local/empty host, cleaned path, and normalized owner/repo from RepoIdentity
// or linked repo URLs) for instant duplicate detection.
func (s *AppState) FindExistingProject(hostID, rootPath, repoRef string) (protocol.Project, bool) {
	if s == nil {
		return protocol.Project{}, false
	}
	cleanPath := ""
	if trimmedPath := strings.TrimSpace(rootPath); trimmedPath != "" {
		cleanPath = filepath.Clean(trimmedPath)
	}
	normRef := NormalizeRepoRef(repoRef)
	if cleanPath == "" && normRef == "" {
		return protocol.Project{}, false
	}

	isCloud := s.IsCloudProviderHost(hostID)
	isRemote := s.IsRemoteHost(hostID) && !isCloud
	trimmedHost := strings.TrimSpace(hostID)

	matchesHost := func(pr protocol.Project) bool {
		switch {
		case isCloud:
			return !s.IsRemoteHost(pr.HostID)
		case isRemote:
			return strings.TrimSpace(pr.HostID) == trimmedHost
		default:
			return !s.IsRemoteHost(pr.HostID)
		}
	}

	matchesProject := func(pr protocol.Project) bool {
		if cleanPath != "" {
			if prPath := strings.TrimSpace(pr.RootPath); prPath != "" && filepath.Clean(prPath) == cleanPath {
				return true
			}
			for _, r := range pr.Repos {
				if rp := strings.TrimSpace(r.LocalPath); rp != "" && filepath.Clean(rp) == cleanPath {
					return true
				}
			}
		}
		if normRef != "" {
			if NormalizeRepoRef(pr.RepoIdentity) == normRef {
				return true
			}
			for _, r := range pr.Repos {
				if NormalizeRepoRef(r.RepoFullName) == normRef || NormalizeRepoRef(r.RemoteURL) == normRef {
					return true
				}
			}
		}
		return false
	}

	var fallback *protocol.Project
	for i := range s.Projects {
		pr := s.Projects[i]
		if there, ok := pr.At(trimmedHost); ok {
			pr = there
		}
		if !matchesHost(pr) || !matchesProject(pr) {
			continue
		}
		if isCloud || strings.TrimSpace(pr.RootPath) != "" {
			return pr, true
		}
		if fallback == nil {
			pCopy := pr
			fallback = &pCopy
		}
	}
	if fallback != nil {
		return *fallback, true
	}
	return protocol.Project{}, false
}

// ProjectsForHost returns cached projects belonging to hostID.
// For on-demand Cloud provider hosts, returns all hub/local projects (both
// local checkouts and Cloud Git-URL projects). For local hosts, returns only
// hub/local projects with a non-empty RootPath. For concrete remote hosts,
// returns projects belonging to that host.
func (s *AppState) ProjectsForHost(hostID string) []protocol.Project {
	if s == nil {
		return nil
	}
	isCloud := s.IsCloudProviderHost(hostID)
	isRemote := s.IsRemoteHost(hostID)
	out := make([]protocol.Project, 0, len(s.Projects))
	for _, pr := range s.Projects {
		switch {
		case isCloud:
			if !s.IsRemoteHost(pr.HostID) {
				out = append(out, pr)
			}
		case isRemote:
			if pr.HostID == hostID {
				out = append(out, pr)
			} else if there, ok := pr.At(hostID); ok && !s.HostDisabled(hostID) {
				out = append(out, there)
			}
		default:
			if !s.IsRemoteHost(pr.HostID) && strings.TrimSpace(pr.RootPath) != "" {
				out = append(out, pr)
			}
		}
	}
	if h, ok := s.HostByID(hostID); ok && isRemote && !slices.ContainsFunc(s.Projects, func(p protocol.Project) bool { return p.HostID == hostID }) && h.Sandbox != nil {
		return append(out, h.Sandbox.CachedProjects...) // It sleeps, so the list has none of its own.
	}
	return out
}

// HasConfiguredSandboxProvider reports whether any BYOA/K sandbox provider has
// credentials configured (or a local Docker socket available).
func (s *AppState) HasConfiguredSandboxProvider() bool {
	if s == nil {
		return false
	}
	for _, sp := range s.SandboxProviders {
		if sp.Credentials.Configured {
			return true
		}
	}
	return false
}

// ToggleSidebar opens or closes the left sidebar and keeps width valid.
func (s *AppState) ToggleSidebar() {
	s.Sidebar.Open = !s.Sidebar.Open
	if s.Sidebar.Open && s.Sidebar.Width < theme.SidebarMinWidth {
		s.Sidebar.Width = theme.SidebarDefaultWidth
	}
	s.Touch(DomainSidebar)
}

// SetSidebarWidth clamps width to Nova's [224..330] bounds, snapping closed below 112px.
func (s *AppState) SetSidebarWidth(w float32) {
	if w < theme.SidebarSnapCloseWidth {
		s.Sidebar.Open = false
		s.Sidebar.Width = theme.SidebarDefaultWidth
		s.Touch(DomainSidebar)
		return
	}
	s.Sidebar.Open = true
	s.Sidebar.Width = clampFloat32(w, theme.SidebarMinWidth, theme.SidebarMaxWidth)
	s.Touch(DomainSidebar)
}

// ToggleCommandPalette toggles the Cmd+K modal and resets its selection state.
func (s *AppState) ToggleCommandPalette(mode CommandPaletteMode) {
	if mode == "" {
		mode = CmdModeSearch
	}
	if s.CommandPalette.Open && s.CommandPalette.Mode == mode {
		s.CommandPalette.Open = false
		s.Touch(DomainPalette)
		return
	}
	s.CommandPalette.Open = true
	s.CommandPalette.Mode = mode
	if mode == CmdModeActions && !strings.HasPrefix(s.CommandPalette.Query, ">") {
		s.CommandPalette.Query = ">"
	} else if mode == CmdModeSearch {
		s.CommandPalette.Query = ""
	}
	s.CommandPalette.SelectedIndex = 0
	s.Touch(DomainPalette)
}

// CloseCommandPalette closes the Cmd+K modal.
func (s *AppState) CloseCommandPalette() {
	s.CommandPalette.Open = false
	s.CommandPalette.SelectedIndex = 0
	s.Touch(DomainPalette)
}

// OpenNewCaptainModal opens the global compact New Captain popup over any active view.
func (s *AppState) OpenNewCaptainModal() {
	if s == nil {
		return
	}
	s.ShowNewCaptainModal = true
	s.Touch(DomainModal)
}

// CloseNewCaptainModal closes the global compact New Captain popup.
func (s *AppState) CloseNewCaptainModal() {
	if s == nil {
		return
	}
	s.ShowNewCaptainModal = false
	s.Touch(DomainModal)
}

// OpenAddProjectModal opens the global unified Add Project dialog targeting
// hostID and optional initialTab ("", "github", "folder", "url").
func (s *AppState) OpenAddProjectModal(hostID, initialTab string, onCreated func(protocol.Project)) {
	s.openProjectModal(hostID, initialTab, "", onCreated)
}

func (s *AppState) openProjectModal(hostID, initialTab, folderOf string, onCreated func(protocol.Project)) {
	if s == nil {
		return
	}
	if s.HostDisabled(hostID) {
		s.PushToast(ToastWarning, s.HostDisplayName(hostID)+" is disabled", "Projects can't be added there.")
		return
	}
	s.AddProjectModal.OpenSeq++
	s.AddProjectModal.Open = true
	s.AddProjectModal.HostID = strings.TrimSpace(hostID)
	s.AddProjectModal.InitialTab = strings.ToLower(strings.TrimSpace(initialTab))
	s.AddProjectModal.OnCreated = onCreated
	s.AddProjectModal.FolderOf = folderOf
	s.Touch(DomainModal)
}

// OpenChangeFolderModal has the user choose the folder that a project's own was
// moved to.
func (s *AppState) OpenChangeFolderModal(p protocol.Project) {
	s.openProjectModal(p.HostID, "folder", p.ID, nil)
}

// CloseAddProjectModal closes the global unified Add Project dialog and clears
// transient invocation fields while preserving the monotonic OpenSeq counter.
func (s *AppState) CloseAddProjectModal() {
	if s == nil {
		return
	}
	seq := s.AddProjectModal.OpenSeq
	s.AddProjectModal = AddProjectModalState{OpenSeq: seq}
	s.Touch(DomainModal)
}

// maxToasts caps how many toasts the bottom-right stack keeps.
const maxToasts = 5

// PushToast adds a toast to the bottom-right stack (keeping up to 5 visible).
func (s *AppState) PushToast(kind ToastKind, title, body string) string {
	return s.pushToast(kind, title, body, "", nil, 4500*time.Millisecond)
}

// PushToastAction pushes a toast with an inline action button (e.g. "Undo")
// that stays visible longer than a plain toast.
func (s *AppState) PushToastAction(kind ToastKind, title, body, actionLabel string, onAction func()) string {
	return s.pushToast(kind, title, body, actionLabel, onAction, 8*time.Second)
}

// PushStickyToastAction pushes an action toast that stays until the user acts
// on it or dismisses it, for recovery paths that must not expire. Sticky
// toasts are never evicted by the stack cap.
func (s *AppState) PushStickyToastAction(kind ToastKind, title, body, actionLabel string, onAction func()) string {
	return s.pushToast(kind, title, body, actionLabel, onAction, 0)
}

// pushToast appends a toast; ttl 0 makes it sticky (no expiry). When the stack
// exceeds maxToasts, the oldest non-sticky toasts are evicted first.
func (s *AppState) pushToast(kind ToastKind, title, body, actionLabel string, onAction func(), ttl time.Duration) string {
	if kind == "" {
		kind = ToastInfo
	}
	now := time.Now()
	t := Toast{
		ID:          s.nextID("toast"),
		Kind:        kind,
		Title:       title,
		Body:        LocalTimes(body),
		ActionLabel: actionLabel,
		OnAction:    onAction,
		CreatedAt:   now,
	}
	if ttl > 0 {
		t.ExpiresAt = now.Add(ttl)
	}
	s.Toasts = append(s.Toasts, t)
	for len(s.Toasts) > maxToasts {
		i := slices.IndexFunc(s.Toasts[:len(s.Toasts)-1], Toast.expires) // The new one stays.
		if i < 0 {
			break
		}
		s.Toasts = slices.Delete(s.Toasts, i, i+1)
	}
	s.Touch(DomainToasts)
	return t.ID
}

// SetToastInset has the toasts leave h free at the window's bottom, for what
// has its buttons where they would be. Zero puts them back in the corner.
func (s *AppState) SetToastInset(h float32) {
	if s.ToastInset != h {
		s.ToastInset = h
		s.Touch(DomainToasts)
	}
}

// DismissToast removes a toast by ID.
func (s *AppState) DismissToast(id string) {
	before := len(s.Toasts)
	s.Toasts = slices.DeleteFunc(s.Toasts, func(t Toast) bool { return t.ID == id })
	if len(s.Toasts) != before {
		s.Touch(DomainToasts)
	}
}

// OpenToast shows the whole text of the toast. See Toast.Open.
func (s *AppState) OpenToast(id string) {
	if i := slices.IndexFunc(s.Toasts, func(t Toast) bool { return t.ID == id }); i >= 0 {
		s.Toasts[i].Open = true
		s.Touch(DomainToasts)
	}
}

// ToastOpen reports whether the whole text of the toast shows.
func (s *AppState) ToastOpen(id string) bool {
	return slices.ContainsFunc(s.Toasts, func(t Toast) bool { return t.ID == id && t.Open })
}

// ConnectionProblem says what is wrong with the connection to the hub, or ""
// if nothing is.
func (s *AppState) ConnectionProblem() string {
	switch s.Connection {
	case ConnDisconnected:
		text := "Daemon disconnected"
		if s.IsRemoteHub() {
			text = "Hub disconnected (" + s.ActiveHubLabel() + ")"
		}
		if s.ConnectionError != "" {
			text += " — " + s.ConnectionError
		}
		return text
	case ConnReconnecting:
		if s.IsRemoteHub() {
			return "Reconnecting to hub (" + s.ActiveHubLabel() + ")..."
		}
		return "Reconnecting to local Nova daemon..."
	}
	return ""
}

// PruneExpiredToasts removes toasts whose ExpiresAt is before now.
func (s *AppState) PruneExpiredToasts(now time.Time) {
	before := len(s.Toasts)
	s.Toasts = slices.DeleteFunc(s.Toasts, func(t Toast) bool {
		return t.expires() && now.After(t.ExpiresAt)
	})
	if len(s.Toasts) != before {
		s.Touch(DomainToasts)
	}
}

// ProjectOfThread is the project of a thread, as it is on the thread's machine.
func (s *AppState) ProjectOfThread(th *protocol.Thread) (protocol.Project, bool) {
	i := slices.IndexFunc(s.Projects, func(p protocol.Project) bool { return p.ID == th.ProjectID })
	if i < 0 || th.ProjectID == "" {
		return protocol.Project{}, false
	}
	there, _ := s.Projects[i].At(strings.TrimSpace(th.HostID))
	return there, true
}

// WorktreesOn returns those of a project that a new thread on hostID can use.
func (s *AppState) WorktreesOn(projectID, hostID string) []protocol.Worktree {
	if s.IsCloudProviderHost(hostID) {
		hostID = "" // It isn't there yet.
	}
	return slices.DeleteFunc(s.WorktreesForProject(projectID), func(wt protocol.Worktree) bool { return !s.SameHost(wt.HostID, hostID) })
}

// WorktreesForProject returns all cached non-archived worktrees belonging to projectID.
func (s *AppState) WorktreesForProject(projectID string) []protocol.Worktree {
	if projectID == "" {
		return nil
	}
	out := make([]protocol.Worktree, 0, len(s.Worktrees))
	for _, wt := range s.Worktrees {
		if wt.ArchivedAt != nil {
			continue
		}
		if wt.ProjectID == projectID {
			out = append(out, wt)
		}
	}
	return out
}

// UpsertWorktree inserts or updates a worktree in the local cache by ID or Path.
func (s *AppState) UpsertWorktree(wt protocol.Worktree) {
	if idx := slices.IndexFunc(s.Worktrees, func(c protocol.Worktree) bool {
		return (wt.ID != "" && c.ID == wt.ID) || (wt.Path != "" && c.Path == wt.Path)
	}); idx >= 0 {
		s.Worktrees[idx] = wt
		s.Touch(DomainData)
		return
	}
	s.Worktrees = append([]protocol.Worktree{wt}, s.Worktrees...)
	s.Touch(DomainData)
}

// FindThread returns a pointer to the cached thread by ID (searching Threads,
// Captains, Subagents and the archived threads).
func (s *AppState) FindThread(id string) (*protocol.Thread, bool) {
	for i := range s.Threads {
		if s.Threads[i].ID == id {
			return &s.Threads[i], true
		}
	}
	for i := range s.Captains {
		if s.Captains[i].ID == id {
			return &s.Captains[i], true
		}
	}
	for i := range s.Subagents {
		if s.Subagents[i].ID == id {
			return &s.Subagents[i], true
		}
	}
	for i := range s.Archived.List {
		if s.Archived.List[i].ID == id {
			return &s.Archived.List[i], true
		}
	}
	return nil, false
}

// UpsertThread inserts or updates a thread in the local cache and refreshes
// open tab titles. A subagent goes to Subagents, never Threads. A deleted thread
// stays away: only a whole list of the hub can show it again.
func (s *AppState) UpsertThread(th protocol.Thread) {
	if s.ThreadDeleted(th.ID) {
		return
	}
	th = s.latest(th)
	if th.Kind == protocol.ThreadKindSubagent {
		if idx := slices.IndexFunc(s.Subagents, func(c protocol.Thread) bool { return c.ID == th.ID }); idx >= 0 {
			s.Subagents[idx] = th
		} else {
			s.Subagents = append(s.Subagents, th)
		}
		s.syncTabTitle(th)
		return
	}
	if th.Kind == protocol.ThreadKindCaptain {
		if idx := slices.IndexFunc(s.Captains, func(c protocol.Thread) bool { return c.ID == th.ID }); idx >= 0 {
			s.Captains[idx] = th
		} else {
			s.Captains = append([]protocol.Thread{th}, s.Captains...)
		}
	}
	if idx := slices.IndexFunc(s.Threads, func(c protocol.Thread) bool { return c.ID == th.ID }); idx >= 0 {
		s.Threads[idx] = th
	} else {
		s.Threads = append([]protocol.Thread{th}, s.Threads...)
	}
	s.syncTabTitle(th)
}

func (s *AppState) syncTabTitle(th protocol.Thread) {
	for i := range s.Tabs {
		if s.Tabs[i].Route.Kind == RouteThread && s.Tabs[i].Route.ID == th.ID && th.Title != "" {
			s.Tabs[i].Title = th.Title
		}
	}
	s.Touch(DomainThreads, DomainNav)
}

// RemoveThread removes thread id from Threads and Captains, clears its cached
// errors/messages/runtime state, and navigates away if the active tab is
// currently showing the deleted thread or Captain.
func (s *AppState) RemoveThread(id string) {
	if s == nil || id == "" {
		return
	}
	delete(s.PendingLaunches, id)
	s.ForgetThread(id)
	delete(s.ThreadErrors, id)
	s.returnUnsentOf(id)
	if s.EditsSent(id) {
		s.endSentEdit(id)
	}
	s.SetDraft("", id, ComposerDraft{})
	delete(s.ActiveReplyActions, id)
	for _, m := range s.ActiveMessages[id] {
		delete(s.heldText, m.ID)
	}
	delete(s.textGaps, id)
	if e := s.messageEdits[id]; e != nil {
		e.drop()
		delete(s.messageEdits, id)
	}
	s.endMessageReads(id)
	delete(s.ActiveMessages, id)
	s.forgetChatPlace(id)
	delete(s.turnEndedMessages, id)
	delete(s.ActiveTurnItems, id)
	delete(s.EarlierSteps, id)
	delete(s.ActiveRequests, id)
	delete(s.QueuedMessages, id)
	delete(s.PromptSuggestions, id)
	delete(s.DismissedPromptSuggestions, id)
	delete(s.Layouts, id)
	delete(s.pendingChatQuotes, id)
	s.clearPendingShellCommandsForThread(id)
	s.forgetThreadUsage(id)
	s.sigMu.Lock()
	delete(s.threadMsgSigs, id)
	s.sigMu.Unlock()
	if s.OnThreadGone != nil {
		s.OnThreadGone(id)
	}

	s.ClosedTabs = slices.DeleteFunc(s.ClosedTabs, func(tab Tab) bool {
		return tab.Route.Kind == RouteThread && tab.Route.ID == id
	})

	shows := func(r Route) bool { return r.Kind == RouteThread && r.ID == id }
	if active := s.ActiveTab(); active != nil && shows(active.Route) {
		// This may go to a New thread tab that is open already.
		s.Navigate(Route{Kind: RouteNew})
	}
	s.Tabs = slices.DeleteFunc(s.Tabs, func(tab Tab) bool { return shows(tab.Route) })
	for i := range s.Tabs {
		s.Tabs[i].forget(shows)
	}
	if len(s.Tabs) == 0 {
		s.NewTab(Route{Kind: RouteNew})
	}
	s.Touch(DomainThreads, DomainMessages, DomainNav)
}

// IsPendingLaunchID reports whether id is a client-side placeholder ID for an
// in-flight thread or Captain setup.
func IsPendingLaunchID(id string) bool {
	return strings.HasPrefix(id, "pending-")
}

// NextPendingLaunchID generates a unique client-side pending launch ID
// ("pending-...") suitable for use as both the temporary thread ID and the
// daemon LaunchID.
func (s *AppState) NextPendingLaunchID() string {
	seq := int64(0)
	if s != nil {
		seq = s.idSeq.Add(1)
	}
	return fmt.Sprintf("pending-%d-%d", time.Now().UnixNano(), seq)
}

// PendingLaunch returns the tracked PendingLaunch for id, or nil if none exists.
func (s *AppState) PendingLaunch(id string) *PendingLaunch {
	if s == nil || s.PendingLaunches == nil || id == "" {
		return nil
	}
	return s.PendingLaunches[id]
}

// ActivePendingStepLabel returns the label of the currently running setup step
// (or the failed step label when setup failed) for sidebar and list subtitles.
func (s *AppState) ActivePendingStepLabel(id string) string {
	pl := s.PendingLaunch(id)
	if pl == nil {
		return ""
	}
	if pl.Waiting {
		return WaitingForHub
	}
	if pl.Failed {
		for i := len(pl.Steps) - 1; i >= 0; i-- {
			if pl.Steps[i].Status == LaunchStepError && strings.TrimSpace(pl.Steps[i].Label) != "" {
				return pl.Steps[i].Label
			}
		}
		return "Setup failed"
	}
	// Prefer the most specific (last) currently running step so granular daemon
	// sub-steps show up live in the sidebar while outer stages are active.
	for i := len(pl.Steps) - 1; i >= 0; i-- {
		if pl.Steps[i].Status == LaunchStepRunning && strings.TrimSpace(pl.Steps[i].Label) != "" {
			return pl.Steps[i].Label
		}
	}
	for _, st := range pl.Steps {
		if st.Status == LaunchStepPending && strings.TrimSpace(st.Label) != "" {
			return st.Label
		}
	}
	return "Setting up…"
}

// StartPendingLaunch registers an immediate placeholder thread/Captain in
// AppState, seeds its initial user prompt if present, and opens the chat tab
// right away so the user watches live setup progress inside the conversation.
func (s *AppState) StartPendingLaunch(pl *PendingLaunch) {
	if s == nil || pl == nil {
		return
	}
	if strings.TrimSpace(pl.ID) == "" {
		pl.ID = s.NextPendingLaunchID()
	}
	if pl.StartedAt.IsZero() {
		pl.StartedAt = time.Now()
	}
	if pl.Kind == "" {
		pl.Kind = protocol.ThreadKindThread
	}
	if strings.TrimSpace(pl.Title) == "" {
		if pl.Kind == protocol.ThreadKindCaptain {
			pl.Title = "Captain"
		} else {
			pl.Title = "New thread"
		}
	}
	pl.Failed = false
	pl.Error = ""
	s.showPendingLaunch(pl)
	s.OpenOrFocusThread(pl.ID)
	s.Touch(DomainNav)
}

// CompletePendingLaunch swaps the temporary pending placeholder ID to the real
// daemon Thread/Captain seamlessly across Threads, Captains, ActiveMessages,
// open Tabs, Tab History, ClosedTabs, and tiling Layouts without closing tabs.
func (s *AppState) CompletePendingLaunch(pendingID string, real protocol.Thread) {
	if s == nil || pendingID == "" || strings.TrimSpace(real.ID) == "" {
		return
	}
	delete(s.PendingLaunches, pendingID)
	delete(s.ThreadErrors, pendingID)

	// Remove placeholder without closing tabs.
	s.Threads = slices.DeleteFunc(s.Threads, func(th protocol.Thread) bool { return th.ID == pendingID })
	s.Captains = slices.DeleteFunc(s.Captains, func(th protocol.Thread) bool { return th.ID == pendingID })

	s.UpsertThread(real)

	// Migrate seeded initial prompt / messages if the real thread has none yet.
	if pendingMsgs, ok := s.ActiveMessages[pendingID]; ok {
		if len(s.ActiveMessages[real.ID]) == 0 && len(pendingMsgs) > 0 {
			migrated := make([]protocol.Message, len(pendingMsgs))
			for i, m := range pendingMsgs {
				m.ThreadID = real.ID
				migrated[i] = m
			}
			s.ActiveMessages[real.ID] = migrated
		}
		delete(s.ActiveMessages, pendingID)
	}
	delete(s.ActiveTurnItems, pendingID)
	delete(s.EarlierSteps, pendingID)
	delete(s.ActiveRequests, pendingID)
	delete(s.QueuedMessages, pendingID)

	// Migrate tiling layout workspace so open panes/splits persist seamlessly.
	if s.Layouts != nil {
		if lay, ok := s.Layouts[pendingID]; ok {
			if _, exists := s.Layouts[real.ID]; !exists && lay != nil {
				lay.ThreadID = real.ID
				s.Layouts[real.ID] = lay
			}
			delete(s.Layouts, pendingID)
		}
	}

	// Rewrite every tab route and history entry pointing at pendingID -> real.ID.
	rewriteTab := func(tab *Tab) {
		if tab.Route.Kind == RouteThread && tab.Route.ID == pendingID {
			tab.Route.ID = real.ID
			if real.Title != "" {
				tab.Title = real.Title
			} else {
				tab.Title = s.resolveRouteTitle(tab.Route)
			}
		}
		for j := range tab.History {
			if tab.History[j].Kind == RouteThread && tab.History[j].ID == pendingID {
				tab.History[j].ID = real.ID
			}
		}
	}
	for i := range s.Tabs {
		rewriteTab(&s.Tabs[i])
	}
	for i := range s.ClosedTabs {
		rewriteTab(&s.ClosedTabs[i])
	}
	if s.LastThreadID == pendingID {
		s.LastThreadID = real.ID
	}
	if r := s.ActiveRoute(); r.Kind == RouteThread && r.ID == real.ID {
		s.askKeyboardFor(r) // Its view is made anew.
	}
	s.Touch(DomainThreads, DomainMessages, DomainNav, DomainTiles)
}

// FailPendingLaunch marks pendingID as failed, records errMsg on the active
// step and thread caches, and keeps the placeholder chat open so the user can
// inspect the error and click Retry or Dismiss.
func (s *AppState) FailPendingLaunch(pendingID string, errMsg string) {
	if s == nil || pendingID == "" {
		return
	}
	msg := strings.TrimSpace(errMsg)
	if msg == "" {
		msg = "Setup failed"
	}
	now := time.Now()
	if pl := s.PendingLaunch(pendingID); pl != nil {
		pl.Waiting = false
		pl.Failed = true
		pl.Error = msg
		marked := false
		for i := len(pl.Steps) - 1; i >= 0; i-- {
			if pl.Steps[i].Status == LaunchStepRunning {
				pl.Steps[i].Status = LaunchStepError
				pl.Steps[i].Error = msg
				pl.Steps[i].EndedAt = now
				marked = true
				break
			}
		}
		if !marked {
			hasErr := slices.ContainsFunc(pl.Steps, func(st LaunchStep) bool { return st.Status == LaunchStepError })
			if !hasErr && len(pl.Steps) > 0 {
				target := len(pl.Steps) - 1
				for i := range pl.Steps {
					if pl.Steps[i].Status == LaunchStepPending {
						target = i
						break
					}
				}
				pl.Steps[target].Status = LaunchStepError
				pl.Steps[target].Error = msg
				if pl.Steps[target].StartedAt.IsZero() {
					pl.Steps[target].StartedAt = now
				}
				pl.Steps[target].EndedAt = now
			}
		}
	}
	if s.ThreadErrors == nil {
		s.ThreadErrors = make(map[string]string)
	}
	s.ThreadErrors[pendingID] = msg
	for i := range s.Threads {
		if s.Threads[i].ID == pendingID {
			s.Threads[i].Status = protocol.ThreadStatusError
			s.Threads[i].LastError = msg
			s.Threads[i].UpdatedAt = now
		}
	}
	for i := range s.Captains {
		if s.Captains[i].ID == pendingID {
			s.Captains[i].Status = protocol.ThreadStatusError
			s.Captains[i].LastError = msg
			s.Captains[i].UpdatedAt = now
		}
	}
	s.Touch(DomainThreads)
}

// SetThreadStatus updates Status (and clears LastError when leaving the error
// state) in every copy of the thread.
func (s *AppState) SetThreadStatus(threadID string, status protocol.ThreadStatus) {
	if s == nil || threadID == "" {
		return
	}
	s.updateThreadCopies(threadID, func(th *protocol.Thread) {
		th.Status = status
		if status != protocol.ThreadStatusError {
			th.LastError = ""
		}
	})
	s.Touch(DomainThreads)
}

// LastUserMessageID returns the ID of the most recent user message cached for
// threadID, or "" if none exists.
func (s *AppState) LastUserMessageID(threadID string) string {
	if s == nil || threadID == "" {
		return ""
	}
	msgs := s.ActiveMessages[threadID]
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == protocol.RoleUser && strings.TrimSpace(msgs[i].ID) != "" {
			return msgs[i].ID
		}
	}
	return ""
}

func cleanThreadErrorText(raw string) string {
	s := strings.TrimSpace(raw)
	for strings.HasPrefix(s, "⚠") {
		s = strings.TrimSpace(strings.TrimPrefix(s, "⚠"))
	}
	return LocalTimes(s)
}

// ThreadErrorMessage returns the best available human-readable error message
// for th, preferring live tracked run errors, then persisted th.LastError, and
// falling back to the latest error message cached in ActiveMessages.
func (s *AppState) ThreadErrorMessage(th protocol.Thread) string {
	if s != nil && th.ID != "" && s.ThreadErrors != nil {
		if msg := cleanThreadErrorText(s.ThreadErrors[th.ID]); msg != "" {
			return msg
		}
	}
	if msg := cleanThreadErrorText(th.LastError); msg != "" {
		return msg
	}
	if s == nil || th.ID == "" {
		return ""
	}
	msgs := s.ActiveMessages[th.ID]
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		isErr := m.Status == "error"
		if !isErr {
			for _, pt := range m.Parts {
				if pt.Type == "error" {
					isErr = true
					break
				}
			}
		}
		if !isErr {
			continue
		}
		if txt := cleanThreadErrorText(m.Text); txt != "" {
			return txt
		}
		for _, pt := range m.Parts {
			if pt.Type == "error" {
				if txt := cleanThreadErrorText(pt.Text); txt != "" {
					return txt
				}
			}
		}
		for _, pt := range m.Parts {
			if txt := cleanThreadErrorText(pt.Text); txt != "" {
				return txt
			}
		}
	}
	return ""
}

// ThreadErrorTooltip says why th failed and what to do, or "" if it didn't.
func (s *AppState) ThreadErrorTooltip(th protocol.Thread) string {
	if th.Status != protocol.ThreadStatusError {
		return ""
	}
	msg := s.ThreadErrorMessage(th)
	return cmp.Or(msg, "The last run failed.") + "\n" + ErrorRecoveryHint(msg)
}

// CompactErrorSummary collapses whitespace and truncates errMsg to at most
// maxRunes runes for single-line sidebar and mobile row subtitles.
func CompactErrorSummary(errMsg string, maxRunes int) string {
	errMsg = cleanThreadErrorText(errMsg)
	// An agent that quit gave its reason after the exit status.
	if _, quit, ok := strings.Cut(errMsg, "the agent quit with "); ok {
		if _, why, _ := strings.Cut(quit, ": "); why != "" {
			errMsg = why
		}
	}
	fields := strings.Fields(errMsg)
	if len(fields) == 0 {
		return ""
	}
	joined := strings.Join(fields, " ")
	if maxRunes <= 0 {
		return joined
	}
	r := []rune(joined)
	if len(r) <= maxRunes {
		return joined
	}
	if maxRunes <= 1 {
		return "…"
	}
	return strings.TrimSpace(string(r[:maxRunes-1])) + "…"
}

func errorMatchesAny(lower string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(lower, n) {
			return true
		}
	}
	return false
}

// ErrorRecoveryHint returns a concise, actionable 1-line next-step hint for an
// agent/captain error message.
func ErrorRecoveryHint(errMsg string) string {
	lower := strings.ToLower(strings.TrimSpace(errMsg))
	switch {
	// What the sandbox provider refused. The machine and the connection are fine.
	case strings.Contains(lower, "has deleted the saved disk"):
		return "Go on in a new thread on another machine."
	case errorMatchesAny(lower, "plan doesn't include the", "allows no more starts until", "lets this machine rest until", "refused because of billing", "refused because a limit is reached"):
		return "Retry once that has changed, or delete this if no longer needed."
	case strings.Contains(lower, "git could not clone") && errorMatchesAny(lower, "no space left on device", "disk quota exceeded"):
		return "The disk is full. Free some space or use a machine with a larger disk, then retry."
	case strings.Contains(lower, "disk is full"):
		return "The disk is full. Free some space on the machine that this thread runs on, then retry."
	case isGitCloneError(lower):
		return "Could not clone the repository. Check your Git access (run gh auth login for GitHub) and repository URL, then retry."
	case errorMatchesAny(lower, "not found in path", "provider binary not available", "unregistered"):
		return "Provider CLI is unavailable on this host. Switch model/provider or install it in Settings → Models."
	case errorMatchesAny(lower, "not authenticated", "unauthorized", "api key", "401"):
		return "Authentication required. Sign in or update credentials in Settings → Models."
	case errorMatchesAny(lower, "sandbox", "docker", "boat", "healthz", "unreachable", "can't be reached", "connection refused"):
		return "Sandbox or host could not be reached. Retry to reconnect, or delete this Captain to clean up its sandbox."
	case errorMatchesAny(lower, "invalid_argument", "code 400"):
		return "The model rejected the request. Retry or switch to another model."
	default:
		return "Retry the last turn, switch model, or delete if no longer needed."
	}
}

// isGitCloneError reports whether lower (a lowercased error) comes from
// cloning a repository rather than from a provider or an unreachable host.
func isGitCloneError(lower string) bool {
	if errorMatchesAny(lower, "git clone", "git could not clone", "could not read username",
		"permission denied (publickey)", "host key verification failed", "repository not found") {
		return true
	}
	if errorMatchesAny(lower, "healthz", "unreachable", "can't be reached", "connection refused") {
		return false
	}
	return errorMatchesAny(lower, "clone repository", "clone project repository")
}

// ErrorNeedsModelsSettings reports whether errMsg indicates a provider CLI or
// authentication problem resolvable in Settings → Models.
func ErrorNeedsModelsSettings(errMsg string) bool {
	lower := strings.ToLower(strings.TrimSpace(errMsg))
	return !isGitCloneError(lower) && errorMatchesAny(lower,
		"not found in path",
		"provider binary not available",
		"unregistered",
		"not authenticated",
		"unauthorized",
		"api key",
		"401",
	)
}

// UpsertNotification inserts or updates a notification item and surfaces unread
// error notifications as a deduplicated ToastError.
func (s *AppState) UpsertNotification(n protocol.NotificationItem) {
	if s == nil {
		return
	}
	if n.ID != "" {
		if idx := slices.IndexFunc(s.Notifications, func(cur protocol.NotificationItem) bool { return cur.ID == n.ID }); idx >= 0 {
			s.Notifications[idx] = n
		} else {
			s.Notifications = append([]protocol.NotificationItem{n}, s.Notifications...)
		}
	} else {
		s.Notifications = append([]protocol.NotificationItem{n}, s.Notifications...)
	}
	if !n.Read && n.Kind == "error" {
		s.pushNotificationToast(n)
	}
	s.Touch(DomainData)
}

// SyncNotifications replaces s.Notifications with a fresh server snapshot.
// When toastNewErrors is false (initial hydration), existing notification IDs
// are marked seen so historical unread errors do not spam toasts on startup.
// When toastNewErrors is true (CDC TableNotifications refresh), any newly
// arrived unread error notification is routed through UpsertNotification so it
// surfaces as a deduplicated ToastError even if DeltaNotification was missed.
func (s *AppState) SyncNotifications(items []protocol.NotificationItem, toastNewErrors bool) {
	if s == nil {
		return
	}
	if s.toastedNotifIDs == nil {
		s.toastedNotifIDs = make(map[string]bool)
	}
	prev := make(map[string]bool, len(s.Notifications))
	for _, existing := range s.Notifications {
		if existing.ID != "" {
			prev[existing.ID] = true
		}
	}
	cloned := make([]protocol.NotificationItem, len(items))
	copy(cloned, items)
	s.Notifications = cloned
	if !toastNewErrors {
		for _, n := range cloned {
			if n.ID != "" {
				s.toastedNotifIDs[n.ID] = true
			}
		}
		s.Touch(DomainData)
		return
	}
	for _, n := range cloned {
		if !n.Read && n.Kind == "error" && (n.ID == "" || !prev[n.ID]) {
			s.UpsertNotification(n)
		}
	}
	s.Touch(DomainData)
}

func (s *AppState) pushNotificationToast(n protocol.NotificationItem) {
	if s == nil {
		return
	}
	if n.ID != "" {
		if s.toastedNotifIDs == nil {
			s.toastedNotifIDs = make(map[string]bool)
		}
		if s.toastedNotifIDs[n.ID] {
			return
		}
		s.toastedNotifIDs[n.ID] = true
	}
	kind := ToastInfo
	switch n.Kind {
	case "error":
		kind = ToastError
	case "approval", "clarify":
		kind = ToastWarning
	case "turn_done":
		kind = ToastSuccess
	}
	s.PushToast(kind, n.Title, n.Body)
}

// MessagesFor returns cached timeline messages for threadID.
func (s *AppState) MessagesFor(threadID string) []protocol.Message {
	return s.ActiveMessages[threadID]
}

// TurnItemsFor returns cached tool/activity items for threadID, without the
// cards the user is not shown (protocol.IsQuietNotification).
func (s *AppState) TurnItemsFor(threadID string) []protocol.TurnItem {
	items := s.ActiveTurnItems[threadID]
	th, _ := s.FindThread(threadID)
	quiet := func(it protocol.TurnItem) bool { return protocol.IsQuietNotification(it, th) }
	if !slices.ContainsFunc(items, quiet) {
		return items
	}
	return slices.DeleteFunc(slices.Clone(items), quiet)
}

// PendingRequestsFor returns pending runtime takeover requests for threadID.
func (s *AppState) PendingRequestsFor(threadID string) []protocol.RuntimeRequest {
	all := s.ActiveRequests[threadID]
	out := make([]protocol.RuntimeRequest, 0, len(all))
	for _, req := range all {
		if req.Status == protocol.RequestStatusPending {
			out = append(out, req)
		}
	}
	return out
}

// PendingRequestTitle returns a concise title for the first pending runtime
// takeover request on threadID, or "" when none is pending.
func (s *AppState) PendingRequestTitle(threadID string) string {
	if s == nil || threadID == "" {
		return ""
	}
	pending := s.PendingRequestsFor(threadID)
	if len(pending) == 0 {
		return ""
	}
	req := pending[0]
	if t := strings.TrimSpace(req.Title); t != "" {
		return t
	}
	if len(req.Questions) > 0 {
		if p := strings.TrimSpace(req.Questions[0].Prompt); p != "" {
			return p
		}
	}
	if d := strings.TrimSpace(req.Description); d != "" {
		return d
	}
	if cmd := strings.TrimSpace(req.Command); cmd != "" {
		return cmd
	}
	if tn := strings.TrimSpace(req.ToolName); tn != "" {
		return "Allow " + tn
	}
	return ""
}

// AttentionLabel returns the concise subtitle displayed in sidebar and mobile
// rows when a Captain or Thread needs user attention.
func (s *AppState) AttentionLabel(th protocol.Thread) string {
	if s != nil {
		if title := s.PendingRequestTitle(th.ID); title != "" {
			return title
		}
		if label := s.crewRequestLabel(th); label != "" {
			return label
		}
	}
	if reason := strings.TrimSpace(th.AttentionReason); reason != "" {
		return reason
	}
	return "Needs you"
}

// AttentionTooltip returns the full hover tooltip text for a Captain or Thread
// that needs user attention.
func (s *AppState) AttentionTooltip(th protocol.Thread) string {
	if s != nil {
		pending := s.PendingRequestsFor(th.ID)
		if len(pending) > 0 {
			req := pending[0]
			title := s.PendingRequestTitle(th.ID)
			desc := strings.TrimSpace(req.Description)
			if req.Plan() != "" {
				desc = "" // It is as long as a page.
			}
			if title != "" && desc != "" && !strings.EqualFold(title, desc) {
				return title + "\n" + desc
			}
			if title != "" {
				return title
			}
		}
		if label := s.crewRequestLabel(th); label != "" {
			return label
		}
	}
	if reason := strings.TrimSpace(th.AttentionReason); reason != "" {
		return reason
	}
	return "Needs you"
}

// OpenVisualArtifact records rawURL as the active preview URL for threadID and
// opens (or focuses) a PanePreview tab in threadID's tiling workspace.
func (s *AppState) OpenVisualArtifact(threadID, rawURL, title string) string {
	if s == nil || strings.TrimSpace(threadID) == "" {
		return ""
	}
	targetURL := NormalizeVisualURL(rawURL)
	if targetURL == "" {
		return ""
	}
	targetURL, err := s.placeVisualFile(threadID, targetURL)
	if err != nil {
		s.PushToast(ToastError, "Visual not opened", err.Error())
		return ""
	}
	cleanTitle := strings.TrimSpace(title)
	if cleanTitle == "" {
		cleanTitle = "Interactive Visual"
	}
	if s.PreviewURLs == nil {
		s.PreviewURLs = make(map[string]string)
	}
	s.PreviewURLs[threadID] = targetURL
	s.Touch(DomainData)
	return s.OpenPaneTab(threadID, "", PaneTab{
		Kind:       PanePreview,
		Title:      cleanTitle,
		Icon:       "sparkles",
		ResourceID: "visual",
		Path:       targetURL,
		Closable:   true,
	})
}

// longerCutOff is stored with the text of shown, if a restart of the daemon has cut
// stored off before all of its text was there. That text is nowhere else.
func longerCutOff(shown, stored protocol.Message) protocol.Message {
	more := len(shown.Text)+len(shown.Reasoning) > len(stored.Text)+len(stored.Reasoning)
	if more && stored.Status == "aborted" && strings.HasPrefix(shown.Text, stored.Text) && strings.HasPrefix(shown.Reasoning, stored.Reasoning) {
		stored.Text, stored.Reasoning, stored.Thoughts = shown.Text, shown.Reasoning, shown.Thoughts
	}
	return stored
}

// ApplyMessageList reconciles a daemon message.list response (messages, turn
// items, pending runtime requests, and queued messages) into AppState while
// preserving any longer in-flight streaming assistant text/reasoning.
func (s *AppState) ApplyMessageList(threadID string, res protocol.MessageListResult) {
	if threadID == "" {
		return
	}
	existing := s.ActiveMessages[threadID]
	turnEnded := true
	if th, ok := s.FindThread(threadID); ok && th.Status == protocol.ThreadStatusWorking {
		turnEnded = false
	}
	merged := make([]protocol.Message, len(res.Messages))
	copy(merged, res.Messages)
	have := make(map[string]bool, len(merged))
	var oldestIncoming time.Time
	for i, m := range merged {
		have[m.ID] = true
		if i == 0 || m.CreatedAt.Before(oldestIncoming) {
			oldestIncoming = m.CreatedAt
		}
	}
	// The page may begin after messages that never got here. What is from before
	// those then goes, as loading earlier messages begins at the oldest one and
	// would never fill the gap.
	if s.earlierThan == nil {
		s.earlierThan = make(map[string]string)
	}
	from, joins := 0, 0 // the existing messages to keep before the page
	if before := s.afterCopy[threadID]; before != "" && !res.Cached {
		delete(s.afterCopy, threadID)
		from = max(0, slices.IndexFunc(existing, func(m protocol.Message) bool { return m.ID == before }))
	}
	if res.HasMore && len(res.Messages) > 0 {
		first := slices.MinFunc(res.Messages, func(a, b protocol.Message) int { return a.CreatedAt.Compare(b.CreatedAt) })
		joins = max(0, slices.IndexFunc(existing, func(m protocol.Message) bool { return m.ID == first.ID }))
		if joins <= from {
			joins = 0
			s.earlierThan[threadID] = first.ID
		} else if from > 0 {
			s.earlierThan[threadID] = existing[from].ID
		}
	}
	var older []protocol.Message
	for i, cur := range existing {
		if res.HasMore && (joins == 0 || i < from) && cur.CreatedAt.Before(oldestIncoming) {
			continue
		}
		if cur.Status == "streaming" {
			idx := slices.IndexFunc(merged, func(m protocol.Message) bool { return m.ID == cur.ID })
			if idx >= 0 {
				if merged[idx].Status == "streaming" && len(cur.Text) > len(merged[idx].Text) {
					merged[idx].Text = cur.Text
				}
				if merged[idx].Status == "streaming" && len(cur.Reasoning) > len(merged[idx].Reasoning) {
					merged[idx].Reasoning, merged[idx].Thoughts = cur.Reasoning, cur.Thoughts
				}
				merged[idx] = longerCutOff(cur, merged[idx])
			} else if !have[cur.ID] {
				merged = append(merged, cur)
				have[cur.ID] = true
			}
			continue
		}
		// A list snapshot taken mid-stream but applied after the turn ended
		// must not send a settled message back to streaming. Mid-turn, a text
		// block marked done locally is still streaming on the daemon while
		// tools run, so equal text defers to the daemon.
		if cur.Role == protocol.RoleAssistant && cur.Status != "" {
			idx := slices.IndexFunc(merged, func(m protocol.Message) bool { return m.ID == cur.ID })
			if idx >= 0 && merged[idx].Status == "streaming" && strings.HasPrefix(cur.Text, merged[idx].Text) &&
				(turnEnded || s.turnEndedMessages[threadID][cur.ID] || len(cur.Text) > len(merged[idx].Text)) {
				if cur.ModelID == "" {
					cur.ModelID = merged[idx].ModelID
				}
				merged[idx] = cur
				continue
			}
			if idx >= 0 {
				merged[idx] = longerCutOff(cur, merged[idx])
			}
		}
		// Keep previously paged-in older messages when the latest page is partial.
		if i < joins && !have[cur.ID] {
			older = append(older, cur)
			have[cur.ID] = true
		}
	}
	if !res.HasMore && !res.Cached {
		s.NoEarlierMessages(threadID)
	}
	merged = append(older, merged...)
	sortMessagesByCreatedAt(merged)
	sending, sendingQueue := s.stillSending(existing, s.QueuedMessages[threadID], res)
	merged = append(merged, sending...)
	incomingActions := slices.Clone(res.ReplyActions)
	for _, m := range res.Messages {
		incomingActions = append(incomingActions, m.Actions...)
	}
	prevByID := make(map[string]protocol.ReplyAction, len(s.ActiveReplyActions[threadID]))
	for _, a := range s.ActiveReplyActions[threadID] {
		prevByID[a.ID] = a
	}
	for _, m := range existing {
		for _, a := range m.Actions {
			if cur, ok := prevByID[a.ID]; !ok || protocol.ReplyActionSupersedes(a, cur) {
				prevByID[a.ID] = a
			}
		}
	}
	var mergedActions []protocol.ReplyAction
	if len(incomingActions) == 0 {
		delete(s.ActiveReplyActions, threadID)
	} else {
		keptPrev := make([]protocol.ReplyAction, 0, len(incomingActions))
		for _, a := range incomingActions {
			if prev, ok := prevByID[a.ID]; ok {
				keptPrev = append(keptPrev, prev)
			}
		}
		mergedActions = protocol.MergeReplyActions(keptPrev, incomingActions)
		s.ActiveReplyActions[threadID] = mergedActions
	}
	for i := range merged {
		merged[i].Actions = nil
	}
	for _, a := range mergedActions {
		if idx := replyActionHost(merged, a); idx >= 0 {
			merged[idx].Actions = append(merged[idx].Actions, a)
		}
	}
	s.ActiveMessages[threadID] = merged
	for i := range merged {
		s.joinHeldText(threadID, &merged[i])
	}

	partial := make(map[string]bool, len(res.Earlier))
	for _, gap := range res.Earlier {
		partial[gap.RunID] = true
	}
	incoming := make(map[string]bool, len(res.TurnItems))
	for _, it := range res.TurnItems {
		incoming[it.ID] = true
	}
	var olderMsgIDs, olderRunIDs map[string]bool
	var oldestKept time.Time
	hasAllOlder := s.earlierThan[threadID] == ""
	if len(older) > 0 {
		olderMsgIDs = make(map[string]bool, len(older))
		olderRunIDs = make(map[string]bool, len(older))
		for i, m := range older {
			olderMsgIDs[m.ID] = true
			if m.RunID != "" {
				olderRunIDs[m.RunID] = true
			}
			if i == 0 || m.CreatedAt.Before(oldestKept) {
				oldestKept = m.CreatedAt
			}
		}
	}
	// The steps of messages that went above go too, and where some are missing
	// among them. Else they would show as steps of this run that are here.
	gone := make(map[string]bool)
	for _, m := range existing {
		gone[m.ID] = true
	}
	here := make(map[string]bool)
	for _, m := range merged {
		here[m.ID] = true
		delete(gone, m.ID)
	}
	went := func(it protocol.TurnItem) bool {
		// A live step can be of a message that never got here.
		return gone[it.MessageID] || len(gone) > 0 && joins == 0 && it.MessageID != "" && !here[it.MessageID] && it.CreatedAt.Before(oldestIncoming)
	}
	var earlier []protocol.EarlierItems
	for _, gap := range s.EarlierSteps[threadID] {
		if gone[gap.ThroughID] || gone[gap.BeforeID] || len(gone) > 0 && (joins == 0 || gap.BeforeID == merged[0].ID) {
			continue
		}
		if partial[gap.RunID] || olderMsgIDs[gap.MessageID] || gap.MessageID == "" && olderRunIDs[gap.RunID] {
			earlier = append(earlier, gap)
		}
	}
	// Only a complete refresh can remove absent rows. Include overlapping
	// IDs too, so a late page cannot overwrite a newer live update.
	var saved []protocol.TurnItem
	for _, cur := range s.ActiveTurnItems[threadID] {
		if partial[cur.RunID] && !went(cur) || cur.ID != "" && incoming[cur.ID] ||
			cur.Phase == protocol.TurnPhaseRunning || cur.Phase == protocol.TurnPhaseForming ||
			len(older) > 0 && ((cur.MessageID != "" && olderMsgIDs[cur.MessageID]) ||
				(cur.MessageID == "" && cur.RunID != "" && olderRunIDs[cur.RunID]) ||
				(cur.MessageID == "" && (hasAllOlder || !cur.CreatedAt.Before(oldestKept)) && (oldestIncoming.IsZero() || cur.CreatedAt.Before(oldestIncoming)))) {
			saved = append(saved, cur)
		}
	}
	res.MergeSteps(saved, earlier, merged...)
	s.ActiveTurnItems[threadID], s.EarlierSteps[threadID] = res.TurnItems, res.Earlier

	s.ReconcileRuntimeRequests(threadID, res.Requests, true)

	queue := slices.Concat(res.Queue, sendingQueue)
	s.ShowQueue(threadID, queue)
}

// TrackSendingMessage notes that the user message or queued message id is
// shown before the hub has it, so a message list read in the meantime doesn't
// take it away.
func (s *AppState) TrackSendingMessage(id string) {
	if s.sendingMessages == nil {
		s.sendingMessages = make(map[string]*protocol.Message)
	}
	s.sendingMessages[id] = nil
}

// SendingMessageAnswered notes that the hub answered the send of id with res,
// empty if it failed. id stays until a list has what the hub saved, as one
// read before the answer may still come. The hub may have queued what was
// shown as sent, or sent what was shown as queued.
func (s *AppState) SendingMessageAnswered(threadID, id string, res protocol.MessageSendResult) {
	if _, sending := s.sendingMessages[id]; !sending {
		return // another hub's
	}
	delete(s.sendingMessages, id)
	saved := res.Message
	if q := res.Queued; q != nil {
		saved = &protocol.Message{ID: q.ID, CreatedAt: q.CreatedAt}
	}
	if saved == nil {
		return
	}
	if queue := s.QueuedMessages[threadID]; !listHas(s.ActiveMessages[threadID], queue, saved) {
		if i := slices.IndexFunc(queue, func(q protocol.QueuedMessage) bool { return q.ID == id }); i >= 0 && res.Queued != nil {
			queue[i], id = *res.Queued, saved.ID // Cancel and Send now need the hub's ID
			s.Touch(DomainData)
		} else if i := slices.IndexFunc(s.ActiveMessages[threadID], func(m protocol.Message) bool { return m.ID == id }); i >= 0 && res.Queued != nil {
			// Shown as sent, but it waits.
			s.ActiveMessages[threadID] = slices.Delete(slices.Clone(s.ActiveMessages[threadID]), i, i+1)
			s.QueuedMessages[threadID], id = append(queue, *res.Queued), saved.ID
			s.Touch(DomainMessages, DomainData)
		}
		s.sendingMessages[id] = saved
		return
	}
	s.ActiveMessages[threadID] = slices.DeleteFunc(s.ActiveMessages[threadID], func(m protocol.Message) bool { return m.ID == id })
	s.QueuedMessages[threadID] = slices.DeleteFunc(s.QueuedMessages[threadID], func(q protocol.QueuedMessage) bool { return q.ID == id })
	s.Touch(DomainMessages, DomainData)
}

func listHas(messages []protocol.Message, queue []protocol.QueuedMessage, saved *protocol.Message) bool {
	return slices.ContainsFunc(messages, func(m protocol.Message) bool { return m.ID == saved.ID }) ||
		slices.ContainsFunc(queue, func(q protocol.QueuedMessage) bool { return q.ID == saved.ID })
}

// listIsAfter reports whether a message list was read after saved was.
func listIsAfter(res protocol.MessageListResult, saved *protocol.Message) bool {
	return listHas(res.Messages, res.Queue, saved) ||
		slices.ContainsFunc(res.Messages, func(m protocol.Message) bool { return m.CreatedAt.After(saved.CreatedAt) })
}

// sentContent tells messages being sent apart before the hub's ID is known.
func sentContent(text string, atts []protocol.Attachment) string {
	for _, a := range atts {
		text += "\x00" + a.SHA256
	}
	return text
}

// stillSending returns the messages and queued messages shown that the
// message list res doesn't have yet under the hub's ID.
func (s *AppState) stillSending(shown []protocol.Message, shownQueue []protocol.QueuedMessage, res protocol.MessageListResult) (messages []protocol.Message, queue []protocol.QueuedMessage) {
	if len(s.sendingMessages) == 0 {
		return nil, nil
	}
	known := make(map[string]bool, len(shown)+len(shownQueue))
	know := func(id string) {
		known[id] = true
		if saved := s.sendingMessages[id]; saved != nil {
			known[saved.ID] = true
		}
	}
	for _, m := range shown {
		know(m.ID)
	}
	for _, q := range shownQueue {
		know(q.ID)
	}
	arrived := make(map[string]int)
	for _, m := range res.Messages {
		if m.Role == protocol.RoleUser && !known[m.ID] {
			arrived[sentContent(m.Text, m.Attachments)]++
		}
	}
	for _, q := range res.Queue {
		if !known[q.ID] {
			arrived[sentContent(q.Text, q.Attachments)]++
		}
	}
	missing := func(id, content string) bool {
		saved, sending := s.sendingMessages[id]
		if saved != nil && listIsAfter(res, saved) {
			delete(s.sendingMessages, id)
			return false
		}
		if sending && saved == nil && arrived[content] > 0 {
			arrived[content]--
			return false
		}
		return sending
	}
	for _, m := range shown {
		if missing(m.ID, sentContent(m.Text, m.Attachments)) {
			messages = append(messages, m)
		}
	}
	for _, q := range shownQueue {
		if missing(q.ID, sentContent(q.Text, q.Attachments)) {
			queue = append(queue, q)
		}
	}
	return messages, queue
}

// HasEarlierMessages reports whether the hub has messages from before the
// oldest one here, as far as the pages read told.
func (s *AppState) HasEarlierMessages(threadID string) bool {
	msgs := s.ActiveMessages[threadID]
	return len(msgs) > 0 && msgs[0].ID == s.earlierThan[threadID]
}

// MergeOlderPage adds a page of messages from before the loaded ones. A copy of
// a chat, unlike the thread's machine, may miss some in between, so what it has
// goes again once the machine gives the latest page.
func (s *AppState) MergeOlderPage(threadID string, page protocol.MessageListResult) {
	if loaded := s.ActiveMessages[threadID]; page.Cached && len(loaded) > 0 && len(page.Messages) > 0 && s.afterCopy[threadID] == "" {
		if s.afterCopy == nil {
			s.afterCopy = make(map[string]string)
		}
		s.afterCopy[threadID] = loaded[0].ID
	}
	from := s.earlierThan[threadID]
	delete(s.earlierThan, threadID)
	s.MergeOlderMessages(threadID, page.Messages)
	s.mergeOlderSteps(threadID, page)
	if msgs := s.ActiveMessages[threadID]; page.HasMore && len(msgs) > 0 && msgs[0].ID != from {
		s.NoteEarlierMessages(threadID)
	}
}

func (s *AppState) mergeOlderSteps(threadID string, page protocol.MessageListResult) {
	if threadID == "" || len(page.TurnItems)+len(page.Earlier) == 0 {
		return
	}
	page.MergeSteps(s.ActiveTurnItems[threadID], s.EarlierSteps[threadID], s.ActiveMessages[threadID]...)
	s.ActiveTurnItems[threadID], s.EarlierSteps[threadID] = page.TurnItems, page.Earlier
	s.Touch(DomainMessages)
}

// NoteEarlierMessages says that the hub has messages from before the oldest one
// here.
func (s *AppState) NoteEarlierMessages(threadID string) {
	if msgs := s.ActiveMessages[threadID]; len(msgs) > 0 {
		if s.earlierThan == nil {
			s.earlierThan = make(map[string]string)
		}
		s.earlierThan[threadID] = msgs[0].ID
	}
}

// NoEarlierMessages says that the hub has none from before the oldest one here.
func (s *AppState) NoEarlierMessages(threadID string) { delete(s.earlierThan, threadID) }

// UpToDate reports whether res, the latest page, changes nothing here.
func (s *AppState) UpToDate(threadID string, res protocol.MessageListResult) bool {
	return res.Unchanged && len(s.ActiveMessages[threadID]) > 0 && (s.afterCopy[threadID] == "" || len(res.Messages) == 0)
}

// MergeOlderMessages adds an older message.list page (fetched with BeforeID)
// to a thread's loaded messages, skipping ones it already has.
func (s *AppState) MergeOlderMessages(threadID string, older []protocol.Message) {
	if threadID == "" || len(older) == 0 {
		return
	}
	existing := s.ActiveMessages[threadID]
	have := make(map[string]bool, len(existing))
	for _, m := range existing {
		have[m.ID] = true
	}
	merged := make([]protocol.Message, 0, len(older)+len(existing))
	for _, m := range older {
		if !have[m.ID] {
			merged = append(merged, m)
		}
	}
	merged = append(merged, existing...)
	sortMessagesByCreatedAt(merged)
	s.ActiveMessages[threadID] = merged
	s.Touch(DomainMessages)
}

// ReconcileRuntimeRequests merges daemon runtime requests into ActiveRequests[threadID]
// without dropping newly arrived DeltaRuntimeRequest items or resurrecting recently
// resolved optimistic entries during racing CDC refreshes.
func (s *AppState) ReconcileRuntimeRequests(threadID string, incoming []protocol.RuntimeRequest, preserveMissingPending bool) {
	s.reconcileRuntimeRequests(threadID, incoming, preserveMissingPending, true)
}

// reconcileRuntimeRequests is ReconcileRuntimeRequests; markChange records
// the change so older snapshots leave the thread be (a snapshot passes false,
// so it never blocks a newer snapshot).
func (s *AppState) reconcileRuntimeRequests(threadID string, incoming []protocol.RuntimeRequest, preserveMissingPending, markChange bool) {
	if threadID == "" {
		return
	}
	existing := s.ActiveRequests[threadID]
	existingByID := make(map[string]protocol.RuntimeRequest, len(existing))
	for _, r := range existing {
		existingByID[r.ID] = r
	}

	now := time.Now()
	merged := make([]protocol.RuntimeRequest, 0, len(incoming)+len(existing))
	seen := make(map[string]bool, len(incoming))
	for _, inc := range incoming {
		seen[inc.ID] = true
		if cur, ok := existingByID[inc.ID]; ok {
			// Guard against stale in-flight snapshots resurrecting a request the user
			// just resolved/dismissed locally moments ago.
			if inc.Status == protocol.RequestStatusPending &&
				cur.Status != protocol.RequestStatusPending &&
				cur.ResolvedAt != nil &&
				now.Sub(*cur.ResolvedAt) < 5*time.Second {
				merged = append(merged, cur)
				continue
			}
		}
		merged = append(merged, inc)
	}
	if preserveMissingPending {
		for _, cur := range existing {
			if cur.Status == protocol.RequestStatusPending && !seen[cur.ID] {
				merged = append(merged, cur)
			}
		}
	}

	prevPending := len(s.PendingRequestsFor(threadID))
	s.ActiveRequests[threadID] = merged
	if markChange {
		s.noteRequestsChanged(threadID)
	}
	attentionChanged := s.syncThreadAttention(threadID)
	s.TouchThreadMessages(threadID)
	if attentionChanged || len(s.PendingRequestsFor(threadID)) != prevPending {
		s.Touch(DomainThreads)
	}
}

// SyncPendingThreadFlags ensures every cached thread with pending ActiveRequests
// retains NeedsAttention=true and Status=waiting across racing ThreadList
// refreshes, and that launch placeholders stay listed.
func (s *AppState) SyncPendingThreadFlags() {
	s.RestorePendingThreads()
	for tid := range s.ActiveRequests {
		if len(s.PendingRequestsFor(tid)) > 0 {
			s.syncThreadAttention(tid)
		}
	}
	s.Touch(DomainThreads)
}

func (s *AppState) syncThreadAttention(threadID string) bool {
	hasPending := len(s.PendingRequestsFor(threadID)) > 0
	title := s.PendingRequestTitle(threadID)
	changed := false
	s.updateThreadCopies(threadID, func(th *protocol.Thread) {
		prevNeeds, prevStatus, prevReason := th.NeedsAttention, th.Status, th.AttentionReason
		// PR Autopilot flags a thread without a request, which then keeps it.
		if !hasPending && th.NeedsAttention && th.Status != protocol.ThreadStatusWaiting && th.AttentionReason == "" {
			return
		}
		th.NeedsAttention = hasPending
		if hasPending {
			th.Status = protocol.ThreadStatusWaiting
			if title != "" {
				th.AttentionReason = title
			}
		} else {
			th.AttentionReason = ""
			if th.Status == protocol.ThreadStatusWaiting {
				if th.ActiveRunID != "" {
					th.Status = protocol.ThreadStatusWorking
				} else {
					th.Status = protocol.ThreadStatusIdle
				}
			}
		}
		if th.NeedsAttention != prevNeeds || th.Status != prevStatus || th.AttentionReason != prevReason {
			changed = true
		}
	})
	return changed
}

// UpdateThreadCopies applies fn to every cached copy of threadID: the thread
// list, the Captain list (a Captain is in both) and the crew rosters, so
// attention changes reach whichever copy a surface renders. It reports
// whether any copy was found.
func (s *AppState) UpdateThreadCopies(threadID string, fn func(*protocol.Thread)) bool {
	found := s.updateThreadCopies(threadID, fn)
	if found {
		s.chatChanged(threadID)
		s.Touch(DomainThreads)
	}
	return found
}

// updateThreadCopies edits every copy of a thread. fn leaves UpdatedAt alone:
// only the hub dates a thread, or its next answers might count as older.
func (s *AppState) updateThreadCopies(threadID string, fn func(*protocol.Thread)) bool {
	if threadID == "" {
		return false
	}
	found := false
	s.eachListedThread(func(th *protocol.Thread) {
		if th.ID == threadID {
			fn(th)
			found = true
		}
	})
	if th := s.read.byID[threadID]; th != nil {
		fn(th)
		found = true
	}
	return found
}

// eachListedThread calls fn for every copy of a thread but those that were read
// on their own.
func (s *AppState) eachListedThread(fn func(*protocol.Thread)) {
	for _, list := range [][]protocol.Thread{s.Threads, s.Captains, s.Subagents, s.Archived.List} {
		for i := range list {
			fn(&list[i])
		}
	}
	for _, roster := range s.CaptainRosters {
		for i := range roster {
			fn(&roster[i])
		}
	}
}

// ApplyPendingRequestSnapshot replaces the pending runtime requests with the
// hub's full pending list (hydrate). token is RequestsSeq taken before the
// list was fetched; gen is NextRequestSnapshotGen taken with it. Threads
// whose requests the hub no longer has pending, e.g. ones a hub restart
// dismissed without an event, drop them so they stop showing "Needs you";
// threads whose requests changed after the fetch keep
// their newer local state. Threads on a host the hub could not ask
// (failedHostIDs) or on a remote host not online keep their cached requests,
// since the list holds nothing for them. A snapshot fetched before one
// already applied is dropped, even when both took the same token.
func (s *AppState) ApplyPendingRequestSnapshot(pending []protocol.RuntimeRequest, failedHostIDs []string, token, gen uint64) {
	if gen <= s.lastSnapshotGen {
		return
	}
	s.lastSnapshotGen = gen
	grouped := make(map[string][]protocol.RuntimeRequest)
	for _, req := range pending {
		grouped[req.ThreadID] = append(grouped[req.ThreadID], req)
	}
	for tid := range s.ActiveRequests {
		if _, ok := grouped[tid]; !ok && len(s.PendingRequestsFor(tid)) > 0 && !s.hostUnreachable(s.threadHostID(tid), failedHostIDs) {
			grouped[tid] = nil
		}
	}
	for tid, reqs := range grouped {
		if s.requestsChangedAt[tid] > token {
			continue
		}
		s.reconcileRuntimeRequests(tid, reqs, false, false)
	}
	s.SyncPendingThreadFlags()
}

// threadHostID returns the host of any cached copy of threadID ("" if none).
func (s *AppState) threadHostID(threadID string) string {
	if th, ok := s.KnownThread(threadID); ok {
		return th.HostID
	}
	return ""
}

// ThreadHostOnline reports whether the known host of threadID is online.
func (s *AppState) ThreadHostOnline(threadID string) bool {
	h, ok := s.HostByID(s.threadHostID(threadID))
	return ok && h.Status == protocol.HostStatusOnline
}

// RequestsListed reports whether a hub-wide list of requests, which couldn't ask
// the failed hosts, has those of threadID. It isn't sure for an unknown thread.
func (s *AppState) RequestsListed(threadID string, failed []string) bool {
	th, ok := s.KnownThread(threadID)
	if !ok {
		return len(failed) == 0
	}
	return !s.hostUnreachable(th.HostID, failed)
}

// hostUnreachable reports whether hostID is in failed or is a known remote
// host that is not online.
func (s *AppState) hostUnreachable(hostID string, failed []string) bool {
	if hostID == "" {
		return false
	}
	if slices.Contains(failed, hostID) {
		return true
	}
	h, ok := s.HostByID(hostID)
	return ok && s.IsRemoteHost(hostID) && h.Status != protocol.HostStatusOnline
}

func (s *AppState) noteRequestsChanged(threadID string) {
	if s.requestsChangedAt == nil {
		s.requestsChangedAt = make(map[string]uint64)
	}
	s.requestsChangedAt[threadID] = s.requestsSeq.Add(1)
}

// NoteRequestsChanged records a local change to threadID's runtime requests
// (e.g. an in-app answer), so an older pending-request snapshot leaves it be.
func (s *AppState) NoteRequestsChanged(threadID string) { s.noteRequestsChanged(threadID) }

// RequestsChangedSince says whether a thread's requests changed after
// RequestsSeq was token: a list asked for then may lack the newest.
func (s *AppState) RequestsChangedSince(threadID string, token uint64) bool {
	return s.requestsChangedAt[threadID] > token
}

// RequestsSeq returns the runtime-request change sequence. Safe from any
// goroutine; take it before fetching a pending-request snapshot.
func (s *AppState) RequestsSeq() uint64 { return s.requestsSeq.Load() }

// NextRequestSnapshotGen numbers a pending-request snapshot fetch. Safe from
// any goroutine; take it with RequestsSeq before fetching.
func (s *AppState) NextRequestSnapshotGen() uint64 { return s.requestSnapshotGen.Add(1) }

// NeedsYou reports whether th is waiting on the user, itself or, as a Captain,
// with an open request of its crew, which its chat shows too.
func (s *AppState) NeedsYou(th protocol.Thread) bool {
	return s.NeedsYouItself(th) || s != nil && len(s.crewRequests(th.ID)) > 0
}

// NeedsYouItself reports whether th is waiting on the user: flagged by the hub,
// waiting, or holding a pending card or permission request.
func (s *AppState) NeedsYouItself(th protocol.Thread) bool {
	if th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting {
		return true
	}
	return s != nil && len(s.PendingRequestsFor(th.ID)) > 0
}

// OpenIssuesCount returns the count of non-completed, non-canceled issues for the sidebar badge.
func (s *AppState) OpenIssuesCount() int {
	closedStates := make(map[string]bool)
	for _, st := range s.IssueStates {
		if st.Category == protocol.IssueCategoryCompleted || st.Category == protocol.IssueCategoryCanceled {
			closedStates[st.ID] = true
		}
	}
	count := 0
	for _, is := range s.Issues {
		if is.ArchivedAt == nil && !closedStates[is.StateID] {
			count++
		}
	}
	return count
}

// ApplyPreferences syncs persisted AppPreferences onto shell state.
func (s *AppState) ApplyPreferences(prefs protocol.AppPreferences) {
	s.Preferences = prefs
	if prefs.SidebarWidth >= theme.SidebarMinWidth && prefs.SidebarWidth <= theme.SidebarMaxWidth {
		s.Sidebar.Width = prefs.SidebarWidth
	}
	switch prefs.SidebarLayout {
	case string(SidebarSplit):
		s.Sidebar.Mode = SidebarSplit
	case string(SidebarModeActivity):
		s.Sidebar.Mode = SidebarModeActivity
	case string(SidebarHybrid):
		s.Sidebar.Mode = SidebarHybrid
	}
	switch prefs.SidebarGroup {
	case string(GroupProjects):
		s.Sidebar.ThreadGrouping = GroupProjects
	case string(GroupFolders):
		s.Sidebar.ThreadGrouping = GroupFolders
	case string(GroupFlat):
		s.Sidebar.ThreadGrouping = GroupFlat
	}
	if prefs.PagesAtTop {
		s.Sidebar.NavPosition = NavTop
	} else {
		s.Sidebar.NavPosition = NavBottom
	}
	if prefs.ThemeMode != "" {
		s.ThemeMode = prefs.ThemeMode
		if prefs.ThemeMode == "dark" {
			s.DarkMode = true
		} else if prefs.ThemeMode == "light" {
			s.DarkMode = false
		}
	}
	if name := theme.NormalizeAccentName(prefs.ActiveThemeID); name != "" {
		s.Accent = name
		s.AccentColor = theme.AccentByName(name)
		s.ClearCustomThemeColors()
	} else if prefs.ActiveThemeID != "" {
		if s.ApplyThemePresetByID(prefs.ActiveThemeID) {
			if prefs.ThemeMode == "light" || prefs.ThemeMode == "dark" {
				s.ThemeMode = prefs.ThemeMode
				s.DarkMode = prefs.ThemeMode == "dark"
				s.clearConflictingThemeColors(s.DarkMode)
			}
		} else if prefs.ThemeMode == "light" || prefs.ThemeMode == "dark" {
			s.clearConflictingThemeColors(prefs.ThemeMode == "dark")
		}
	} else if prefs.ThemeMode == "light" || prefs.ThemeMode == "dark" {
		s.clearConflictingThemeColors(prefs.ThemeMode == "dark")
	} else if prefs.ThemeMode == "system" {
		s.ClearCustomThemeColors()
	}
	s.Touch(DomainData, DomainSidebar, DomainTheme)
}

// ActiveBackgroundMode returns the normalized workspace canvas background mode,
// defaulting to theme.BgEffectWind ("wind") whenever unset.
func (s *AppState) ActiveBackgroundMode() string {
	if s == nil {
		return theme.DefaultBgEffect
	}
	return theme.NormalizeBackgroundEffect(s.Preferences.BackgroundMode)
}

// HasCanvasBackground reports whether a visual background overlay (wind, image,
// aurora, dots, or stars) is active behind Home and Chat views.
func (s *AppState) HasCanvasBackground() bool {
	return s.ActiveBackgroundMode() != theme.BgEffectColor
}

// ActiveThemePresetID returns the canonical active theme preset ID, implicitly
// resolving to the Glitched Dark or Glitched Light default for DarkMode whenever
// ActiveThemeID is empty (or a legacy accent name) and no custom color
// overrides are active.
func (s *AppState) ActiveThemePresetID() string {
	if s == nil {
		return theme.DefaultThemePresetID
	}
	id := strings.TrimSpace(s.Preferences.ActiveThemeID)
	if id == "" || theme.NormalizeAccentName(id) != "" {
		if !s.HasCustomThemeColors() {
			return theme.DefaultPresetID(s.DarkMode)
		}
		return ""
	}
	return theme.CanonicalPresetID(id)
}

// ReseedWind bumps WindSeed to a new non-zero seed so the wind texture
// starts a fresh look.
func (s *AppState) ReseedWind() {
	if s == nil {
		return
	}
	s.WindSeed++
	if s.WindSeed == 0 {
		s.WindSeed = 1
	}
	s.Touch(DomainTheme)
}

// WakeWind increments WindWakeSeq so composer keystrokes gently wake the
// animated wind background texture. It wakes only TrackWindWake readers, and
// does nothing while the wind background is off.
func (s *AppState) WakeWind() {
	if s == nil || s.ActiveBackgroundMode() != theme.BgEffectWind {
		return
	}
	s.WindWakeSeq++
	s.ensureWindWakeSig().Set(s.WindWakeSeq)
}

// CLIUpdateKey returns the canonical map key ("hostId|provider") used by
// CLIUpdateBusy, CLIUpdateNeedsIdle, CLIUpdateOutput, and CLIUpdateError.
func (s *AppState) CLIUpdateKey(hostID, provider string) string {
	h := strings.TrimSpace(hostID)
	if h == "" {
		h = "local"
	}
	p := strings.ToLower(strings.TrimSpace(provider))
	return h + "|" + p
}

func (s *AppState) cliUpdateDismissKey(u protocol.CLIUpdateStatus) string {
	return s.CLIUpdateKey(u.HostID, u.Provider) + "|" + strings.TrimSpace(u.Latest)
}

// ApplyCLIUpdates stores updates on CLIUpdates and clears CLIUpdatesLoading.
// Background arrivals never auto-open ShowCLIUpdatePopup; instead, undismissed
// updates surface quietly via the desktop top-bar and mobile header indicators.
func (s *AppState) ApplyCLIUpdates(updates []protocol.CLIUpdateStatus, _ bool) {
	if s == nil {
		return
	}
	cloned := make([]protocol.CLIUpdateStatus, len(updates))
	copy(cloned, updates)
	s.CLIUpdates = cloned
	s.CLIUpdatesLoading = false
	if len(s.OutdatedCLIUpdates()) == 0 {
		s.ShowCLIUpdatePopup = false
	}
	s.Touch(DomainData)
}

// OutdatedCLIUpdates returns all cached CLIUpdateStatus entries with Available == true.
func (s *AppState) OutdatedCLIUpdates() []protocol.CLIUpdateStatus {
	if s == nil || len(s.CLIUpdates) == 0 {
		return nil
	}
	out := make([]protocol.CLIUpdateStatus, 0, len(s.CLIUpdates))
	for _, u := range s.CLIUpdates {
		if u.Available {
			out = append(out, u)
		}
	}
	return out
}

// AutoUpdatableCLIs are the outdated CLIs that the hub can update now.
func (s *AppState) AutoUpdatableCLIs() []protocol.CLIUpdateStatus {
	return slices.DeleteFunc(s.OutdatedCLIUpdates(), func(u protocol.CLIUpdateStatus) bool {
		return u.Manual != "" || s.CLIUpdateBusy[s.CLIUpdateKey(u.HostID, u.Provider)]
	})
}

// ManualCLICommand is the shell command that the user runs to update a CLI that
// Nova doesn't update itself, or "" if there is none to give. u.Manual only
// says why.
func ManualCLICommand(u protocol.CLIUpdateStatus) string {
	words := make([]string, len(u.Command))
	for i, w := range u.Command {
		if w == "" || strings.ContainsFunc(w, func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("_@%+=:,./-", r)
		}) {
			w = "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
		}
		words[i] = w
	}
	return strings.Join(words, " ")
}

// PushCLIUpdated tells what an update of the CLI called name has come to, by
// what the hub found before and after it.
func (s *AppState) PushCLIUpdated(name string, before, after protocol.CLIUpdateStatus) {
	version := func(v string) string { return strings.TrimPrefix(strings.TrimSpace(v), "v") }
	was, is, latest := version(before.Installed), version(after.Installed), version(after.Latest)
	newer := ""
	if after.Available && latest != "" {
		newer = " v" + latest + " is available."
	}
	switch {
	case is == "":
		s.PushToast(ToastInfo, "CLI update finished", "The hub can't tell which version of "+name+" is installed now.")
	case was == "", was == is && latest == "":
		s.PushToast(ToastInfo, "CLI update finished", name+" is at v"+is+"."+newer)
	case was != is:
		s.PushToast(ToastSuccess, "CLI updated", name+" is at v"+is+"."+newer)
	case after.Available:
		s.PushToast(ToastWarning, "CLI not updated", name+" is still at v"+is+"."+newer)
	default:
		s.PushToast(ToastSuccess, "CLI up to date", name+" is at v"+is+".")
	}
}

// UndismissedCLIUpdates returns cached CLIUpdateStatus entries with Available == true
// whose hostId|provider|latest key is not in CLIUpdateDismissed.
func (s *AppState) UndismissedCLIUpdates() []protocol.CLIUpdateStatus {
	if s == nil || len(s.CLIUpdates) == 0 {
		return nil
	}
	out := make([]protocol.CLIUpdateStatus, 0, len(s.CLIUpdates))
	for _, u := range s.CLIUpdates {
		if !u.Available {
			continue
		}
		if s.CLIUpdateDismissed != nil && s.CLIUpdateDismissed[s.cliUpdateDismissKey(u)] {
			continue
		}
		out = append(out, u)
	}
	return out
}

// HasUndismissedCLIUpdates reports whether at least one outdated CLI update
// has not yet been dismissed for its latest version.
func (s *AppState) HasUndismissedCLIUpdates() bool {
	return len(s.UndismissedCLIUpdates()) > 0
}

// HasBusyCLIUpdate reports whether any provider CLI update is currently running.
func (s *AppState) HasBusyCLIUpdate() bool {
	if s == nil || len(s.CLIUpdateBusy) == 0 {
		return false
	}
	for _, busy := range s.CLIUpdateBusy {
		if busy {
			return true
		}
	}
	return false
}

// DismissCLIUpdatePopup marks all currently outdated CLI updates as dismissed
// (keyed by hostId|provider|latest) and hides ShowCLIUpdatePopup.
func (s *AppState) DismissCLIUpdatePopup() {
	if s == nil {
		return
	}
	if s.CLIUpdateDismissed == nil {
		s.CLIUpdateDismissed = make(map[string]bool)
	}
	for _, u := range s.CLIUpdates {
		if u.Available {
			s.CLIUpdateDismissed[s.cliUpdateDismissKey(u)] = true
		}
	}
	s.ShowCLIUpdatePopup = false
	s.Touch(DomainData)
}

// ResolvedAccentColor returns the effective UI accent color for this AppState:
// the curated Glitched swatch named by s.Accent when set, else s.AccentColor,
// else Glitched's default Violet (#8b7cf6).
func (s *AppState) ResolvedAccentColor() style.Color {
	if s == nil {
		return theme.AccentByName(theme.DefaultAccentName)
	}
	if s.Accent != "" {
		return theme.AccentByName(s.Accent)
	}
	if s.AccentColor != (style.Color{}) {
		return s.AccentColor
	}
	return theme.AccentByName(theme.DefaultAccentName)
}

// ResolvedThemeOverrides returns the effective theme color overrides for this
// AppState, guarding against dark/light contrast mismatches between custom
// background/surface colors and the active DarkMode.
func (s *AppState) ResolvedThemeOverrides() theme.Overrides {
	if s == nil {
		return theme.Overrides{Accent: theme.AccentByName(theme.DefaultAccentName)}
	}
	ov := theme.Overrides{
		Accent: s.ResolvedAccentColor(),
	}
	if s.BackgroundColor != (style.Color{}) && theme.IsColorDark(s.BackgroundColor) == s.DarkMode {
		ov.Background = s.BackgroundColor
	}
	if s.SurfaceColor != (style.Color{}) && theme.IsColorDark(s.SurfaceColor) == s.DarkMode {
		ov.Surface = s.SurfaceColor
	}
	return ov
}

// ThemeColors returns the accent and the custom background and surface as
// set, for either appearance: theme.PaletteFor keeps those that suit it.
func (s *AppState) ThemeColors() theme.Overrides {
	if s == nil {
		return theme.Overrides{Accent: theme.AccentByName(theme.DefaultAccentName)}
	}
	return theme.Overrides{Accent: s.ResolvedAccentColor(), Background: s.BackgroundColor, Surface: s.SurfaceColor}
}

// ThemePalette is the window's appearance in the app's colors, as chat
// draws with. Read in a reactive scope, it follows both.
func (s *AppState) ThemePalette() theme.Palette {
	s.Track(DomainTheme)
	return theme.PaletteFor(theme.Current().Dark, s.ThemeColors())
}

// HasCustomThemeColors reports whether a custom or preset background or
// surface color override is currently active.
func (s *AppState) HasCustomThemeColors() bool {
	if s == nil {
		return false
	}
	return s.BackgroundColor != (style.Color{}) || s.SurfaceColor != (style.Color{})
}

// ClearCustomThemeColors removes active background and surface overrides,
// returning to Glitched's default Light/Dark canvas and surface palette.
func (s *AppState) ClearCustomThemeColors() {
	if s == nil {
		return
	}
	s.BackgroundColor = style.Color{}
	s.SurfaceColor = style.Color{}
	s.BackgroundHex = ""
	s.SurfaceHex = ""
	s.Touch(DomainTheme)
}

// SetThemeMode updates ThemeMode ("system" | "light" | "dark") and clears any
// custom/preset background and surface overrides whose luminance conflicts
// with the requested mode so text contrast never breaks.
func (s *AppState) SetThemeMode(mode string) {
	if s == nil {
		return
	}
	switch mode {
	case "light":
		s.ThemeMode = "light"
		s.DarkMode = false
		s.Preferences.ThemeMode = "light"
		s.clearConflictingThemeColors(false)
	case "dark":
		s.ThemeMode = "dark"
		s.DarkMode = true
		s.Preferences.ThemeMode = "dark"
		s.clearConflictingThemeColors(true)
	default:
		s.ThemeMode = "system"
		s.Preferences.ThemeMode = "system"
		if _, builtIn := theme.FindBuiltInPreset(s.Preferences.ActiveThemeID); builtIn || s.HasCustomThemeColors() {
			s.ClearCustomThemeColors()
			if theme.NormalizeAccentName(s.Preferences.ActiveThemeID) == "" {
				s.Preferences.ActiveThemeID = ""
			}
		}
	}
	s.Touch(DomainTheme)
}

func (s *AppState) clearConflictingThemeColors(targetDark bool) {
	conflict := false
	if s.BackgroundColor != (style.Color{}) && theme.IsColorDark(s.BackgroundColor) != targetDark {
		conflict = true
	}
	if s.SurfaceColor != (style.Color{}) && theme.IsColorDark(s.SurfaceColor) != targetDark {
		conflict = true
	}
	if preset, ok := theme.FindBuiltInPreset(s.Preferences.ActiveThemeID); ok && (preset.Appearance == "dark") != targetDark {
		conflict = true
	}
	if !conflict {
		return
	}
	s.ClearCustomThemeColors()
	if theme.NormalizeAccentName(s.Preferences.ActiveThemeID) == "" {
		s.Preferences.ActiveThemeID = ""
	}
}

// ApplyThemePreset applies a theme.Preset's appearance, accent, background,
// and surface colors onto s.
func (s *AppState) ApplyThemePreset(preset theme.Preset) {
	if s == nil {
		return
	}
	id := theme.CanonicalPresetID(preset.ID)
	if !s.applyDefaultThemePreset(id) {
		s.applyThemeTokens(preset.Appearance, preset.AccentHex, preset.BgHex, preset.SurfaceHex)
	}
	s.Preferences.ThemeMode = s.ThemeMode
	if id != "" {
		s.Preferences.ActiveThemeID = id
	}
	s.Touch(DomainTheme)
}

// applyDefaultThemePreset applies the Glitched Dark or Glitched Light default
// as Glitched's base palette without custom color overrides. It reports
// whether id names one of those defaults.
func (s *AppState) applyDefaultThemePreset(id string) bool {
	var dark bool
	switch {
	case strings.EqualFold(id, theme.DefaultThemePresetID):
		dark = true
	case strings.EqualFold(id, theme.DefaultLightThemePresetID):
		dark = false
	default:
		return false
	}
	s.DarkMode = dark
	s.ThemeMode = "light"
	if dark {
		s.ThemeMode = "dark"
	}
	s.ClearCustomThemeColors()
	s.Accent = theme.DefaultAccentName
	s.AccentColor = theme.AccentByName(theme.DefaultAccentName)
	return true
}

// ApplyThemePresetByID resolves id against theme.BuiltInPresets and
// s.CustomThemes, applying its appearance, accent, background, and surface
// colors onto s. Returns true if id matched a known preset or custom theme.
func (s *AppState) ApplyThemePresetByID(id string) bool {
	if s == nil {
		return false
	}
	trimmed := theme.CanonicalPresetID(id)
	if trimmed == "" {
		return false
	}
	if s.applyDefaultThemePreset(trimmed) {
		s.Touch(DomainTheme)
		return true
	}
	if preset, ok := theme.FindBuiltInPreset(trimmed); ok {
		s.applyThemeTokens(preset.Appearance, preset.AccentHex, preset.BgHex, preset.SurfaceHex)
		s.Touch(DomainTheme)
		return true
	}
	for _, ct := range s.CustomThemes {
		if strings.EqualFold(strings.TrimSpace(ct.ID), trimmed) {
			s.applyThemeTokens(ct.Appearance, ct.Tokens["accent"], ct.Tokens["background"], ct.Tokens["surface"])
			s.Touch(DomainTheme)
			return true
		}
	}
	return false
}

// UpsertCustomTheme inserts or updates ct in s.CustomThemes by ID.
func (s *AppState) UpsertCustomTheme(ct protocol.CustomTheme) {
	if s == nil || ct.ID == "" {
		return
	}
	for i := range s.CustomThemes {
		if s.CustomThemes[i].ID == ct.ID {
			s.CustomThemes[i] = ct
			s.Touch(DomainTheme)
			return
		}
	}
	s.CustomThemes = append(s.CustomThemes, ct)
	s.Touch(DomainTheme)
}

func (s *AppState) applyThemeTokens(appearance, accentHex, bgHex, surfaceHex string) {
	switch strings.ToLower(strings.TrimSpace(appearance)) {
	case "dark":
		s.ThemeMode = "dark"
		s.DarkMode = true
	case "light":
		s.ThemeMode = "light"
		s.DarkMode = false
	}
	if col, ok := theme.ParseHex(accentHex); ok {
		s.AccentColor = col
		s.Accent = theme.AccentNameForColor(col)
	}
	if col, ok := theme.ParseHex(bgHex); ok {
		s.BackgroundColor = col
		s.BackgroundHex = strings.TrimSpace(bgHex)
	} else {
		s.BackgroundColor = style.Color{}
		s.BackgroundHex = ""
	}
	if col, ok := theme.ParseHex(surfaceHex); ok {
		s.SurfaceColor = col
		s.SurfaceHex = strings.TrimSpace(surfaceHex)
	} else {
		s.SurfaceColor = style.Color{}
		s.SurfaceHex = ""
	}
}

// ApplyHint projects a CDC invalidation hint into AppState (updating DirtyTables,
// pruning deleted threads/captains immediately, and invoking OnHint).
func (s *AppState) ApplyHint(h protocol.HintEvent) {
	if s == nil {
		return
	}
	if h.Seq > s.LastEventSeq {
		s.LastEventSeq = h.Seq
	}
	if s.DirtyTables == nil {
		s.DirtyTables = make(map[string]int64)
	}
	if h.Seq >= s.DirtyTables[h.Table] {
		s.DirtyTables[h.Table] = h.Seq
	}
	if h.Table == protocol.TablePRAutopilot {
		if ap := s.prAutopilots[h.EntityID]; ap != nil {
			s.refreshPRAutopilot(h.EntityID, ap)
		}
	}
	if h.Table == protocol.TableThreads && h.Op == protocol.HintDelete {
		delID := strings.TrimSpace(h.EntityID)
		if delID == "" {
			delID = strings.TrimSpace(h.Scopes.ThreadID)
		}
		if delID != "" {
			s.RemoveThread(delID)
		}
	}
	if h.HostIsBack {
		if s.hostStreamSeq == nil {
			s.hostStreamSeq = make(map[string]uint64)
		}
		s.hostStreamSeq[h.Scopes.HostID]++
		s.hostStreamSeq[""]++ // for threads whose host isn't known yet
		s.retryGitReads(h.Scopes.HostID)
		s.Touch(DomainConnection)
	}
	if h.Table == protocol.TableProjects && h.Op == protocol.HintDelete {
		if delID := strings.TrimSpace(h.EntityID); delID != "" {
			s.RemoveProject(delID)
		}
	}
	if h.Table == protocol.TableSandboxes && h.EntityID == "github" {
		s.sandboxGitHubHint()
	}
	if h.Table == protocol.TableSandboxes && h.Op == protocol.HintDelete {
		if delID := strings.TrimSpace(h.EntityID); delID != "" {
			s.RemoveSandbox(delID)
		}
	}
	if h.Table == protocol.TableHosts && h.Op == protocol.HintDelete {
		delID := strings.TrimSpace(h.EntityID)
		if delID == "" {
			delID = strings.TrimSpace(h.Scopes.HostID)
		}
		if delID != "" {
			s.RemoveHost(delID)
		}
	}
	if h.Table == protocol.TablePullRequests {
		s.pullsChanged(h.Scopes.ThreadID)
	}
	if h.Table == protocol.TableThreadArtifacts {
		s.ArtifactsSeq++
		s.Touch(DomainArtifacts)
	}
	if h.Table == protocol.TableVisualArtifacts {
		if h.Op == protocol.HintDelete {
			if delID := strings.TrimSpace(h.EntityID); delID != "" {
				delete(s.VisualArtifacts, delID)
			}
		} else if s.Window() == nil && s.Backend != nil {
			_ = s.RefreshVisualHint(context.Background(), h)
		}
	}
	if s.OnHint != nil {
		s.OnHint(h)
	}
	switch h.Table {
	case protocol.TableThreads, protocol.TableRuns, protocol.TableRuntimeRequests, protocol.TablePullRequests:
		s.Touch(DomainData, DomainThreads)
	default:
		s.Touch(DomainData)
	}
}

// TableRev changes when the hub tells of a change in one of the tables, and
// when its event stream starts again: some may have been missed then.
type TableRev struct {
	stream uint64
	seq    int64
}

// TableRev is what the lists of tables that were read may lag behind. It
// goes with DomainData.
func (s *AppState) TableRev(tables ...string) TableRev {
	rev := TableRev{stream: uint64(s.EventStreamSeq)}
	for _, t := range tables {
		rev.seq = max(rev.seq, s.DirtyTables[t])
	}
	return rev
}

// ThreadStreamSeq changes when messages of threadID that were loaded before may
// be missing some: the event stream of the hub or of the thread's host started
// again. It goes with DomainConnection and DomainThreads.
func (s *AppState) ThreadStreamSeq(threadID string) uint64 {
	return s.EventStreamSeq + s.hostStreamSeq[s.threadHostID(threadID)]
}

// NoteEventStreamStarted records that the hub's event stream (re)started.
func (s *AppState) NoteEventStreamStarted() {
	s.EventStreamSeq++
	s.retryGitReads("") // A machine may have come back while the stream was down.
	s.pullsChanged("")
	s.Touch(DomainConnection, DomainData)
}

// ApplyRealtimeEvent projects an incoming daemon HintEvent or DeltaEvent into
// AppState's in-memory caches for zero-latency streaming UI updates.
func (s *AppState) ApplyRealtimeEvent(ev protocol.RealtimeEvent) {
	switch ev.Type {
	case protocol.RealtimeHint:
		if ev.Hint == nil {
			return
		}
		s.ApplyHint(*ev.Hint)

	case protocol.RealtimeDelta:
		if ev.Delta == nil {
			return
		}
		d := ev.Delta
		if d.Seq > s.LastEventSeq {
			s.LastEventSeq = d.Seq
		}
		s.applyDelta(d)
		switch d.Kind {
		case protocol.DeltaTextDelta, protocol.DeltaReasoningDelta, protocol.DeltaPromptSuggestion:
			// applyDelta already notified the thread, including rows when needed.
		case protocol.DeltaToolActivity, protocol.DeltaCommandOutput, protocol.DeltaReplyAction:
			s.TouchThreadMessages(d.ThreadID)
		case protocol.DeltaRunStart, protocol.DeltaRunEnd, protocol.DeltaTurnStart, protocol.DeltaTurnEnd:
			s.chatChanged(d.ThreadID)
			s.TouchThreadMessages(d.ThreadID)
			s.Touch(DomainThreads)
		case protocol.DeltaRuntimeRequest:
			reqTID := d.ThreadID
			if d.RuntimeRequest != nil && d.RuntimeRequest.Request.ThreadID != "" {
				reqTID = d.RuntimeRequest.Request.ThreadID
			}
			s.chatChanged(reqTID)
			s.TouchThreadMessages(reqTID)
			s.Touch(DomainThreads)
		case protocol.DeltaGitChange:
			s.Touch(DomainThreads, DomainData)
		case protocol.DeltaTerminalData, protocol.DeltaTerminalExit, protocol.DeltaFSChange:
			// Handled directly by registered pane callbacks.
		case protocol.DeltaLaunch:
			// ApplyLaunch already touches DomainThreads/DomainMessages/DomainData.
		default:
			s.Touch(DomainData)
		}
	}
}

// deltaTime is when d happened.
func deltaTime(d *protocol.DeltaEvent) time.Time {
	if d.Timestamp.IsZero() {
		return time.Now()
	}
	return d.Timestamp
}

// writtenUntil notes that the agent worked on msg at the time of d. An event can
// come late, after newer ones.
func writtenUntil(msg *protocol.Message, d *protocol.DeltaEvent) {
	if at := deltaTime(d); at.After(msg.UpdatedAt) {
		msg.UpdatedAt = at
	}
}

func (s *AppState) applyDelta(d *protocol.DeltaEvent) {
	tid := d.ThreadID
	switch d.Kind {
	case protocol.DeltaRunStart:
		delete(s.ThreadErrors, tid)
		delete(s.PromptSuggestions, tid)
		s.completeStreamingAssistantMessages(tid, d.RunID)
		applyRunStart := func(th *protocol.Thread) {
			if th.Subagent != nil {
				summary := *th.Subagent
				summary.Status = protocol.SubagentStatusWorking
				summary.Prompt = ""
				th.Subagent = &summary
			}
			th.Status = protocol.ThreadStatusWorking
			th.LastError = ""
			started := deltaTime(d)
			th.LastRunStatus, th.LastRunCutOff, th.ContinuesSoon, th.LastRunUnsent, th.LastRunLimit, th.LastRunStartedAt = protocol.RunStatusRunning, "", false, false, nil, &started
			th.WaitingMessage, th.AsksCaptain = "", false // The hub tells if more wait.
			th.Retry, th.WaitsForUpdate = nil, false
			if d.RunStart != nil {
				if th.ActiveRunID != d.RunStart.RunID || th.LivePermissionMode == "" {
					th.LivePermissionMode = d.RunStart.LivePermissionMode
				}
				th.ActiveRunID = d.RunStart.RunID
				s.noteRunAccess(th)
				if d.RunStart.ModelID != "" {
					th.ModelID = d.RunStart.ModelID
				}
				if d.RunStart.ProviderID != "" {
					th.ProviderID = d.RunStart.ProviderID
				}
			}
		}
		s.updateThreadCopies(tid, applyRunStart)

	case protocol.DeltaRunEnd:
		delete(s.threadUsageAt, tid)
		endedRunID := d.RunID
		if d.RunEnd != nil && d.RunEnd.RunID != "" {
			endedRunID = d.RunEnd.RunID
		}
		// A late end for an earlier run must not end the run now active.
		if th, ok := s.KnownThread(tid); ok && endedRunID != "" && th.ActiveRunID != "" && th.ActiveRunID != endedRunID {
			return
		}
		delete(s.read.access, tid)
		nextStatus := protocol.ThreadStatusIdle
		var runErr string
		if d.RunEnd != nil && d.RunEnd.Status == protocol.RunStatusFailed {
			nextStatus = protocol.ThreadStatusError
			if errMsg := strings.TrimSpace(d.RunEnd.Error); errMsg != "" {
				runErr = errMsg
				if s.ThreadErrors == nil {
					s.ThreadErrors = make(map[string]string)
				}
				s.ThreadErrors[tid] = errMsg
			}
		} else if d.RunEnd != nil && d.RunEnd.Status == protocol.RunStatusCompleted {
			delete(s.ThreadErrors, tid)
		}
		applyRunEnd := func(th *protocol.Thread) {
			if th.Subagent != nil && d.RunEnd != nil {
				summary := *th.Subagent
				switch d.RunEnd.Status {
				case protocol.RunStatusCompleted:
					summary.Status = protocol.SubagentStatusDone
				case protocol.RunStatusFailed:
					summary.Status = protocol.SubagentStatusFailed
				default:
					summary.Status = protocol.SubagentStatusIdle
				}
				for _, child := range s.Subagents {
					if child.ParentThreadID == th.ID && !child.Archived && child.Subagent != nil && (child.Subagent.Status == protocol.SubagentStatusWorking || child.Subagent.Status == protocol.SubagentStatusWaiting) {
						summary.Status = protocol.SubagentStatusWaiting
						break
					}
				}
				th.Subagent = &summary
			}
			th.ActiveRunID, th.Retry, th.WaitsForUpdate, th.LivePermissionMode = "", nil, false, ""
			th.Status = nextStatus
			if d.RunEnd != nil {
				ended := deltaTime(d)
				th.LastRunStatus, th.LastTurnEndedAt = d.RunEnd.Status, &ended
			}
			if nextStatus == protocol.ThreadStatusError {
				if runErr != "" {
					th.LastError = runErr
				}
			} else {
				th.LastError = ""
			}
		}
		s.updateThreadCopies(tid, applyRunEnd)
		if d.RunEnd != nil && d.RunEnd.Status == protocol.RunStatusCompleted && s.Sound != nil && s.Preferences.CompletionSound != "" && !s.QuietRunEnd(tid, *d.RunEnd) {
			s.Sound.Play(s.Preferences.CompletionSound)
		}

	case protocol.DeltaTurnStart:
		s.updateThreadCopies(tid, func(th *protocol.Thread) { th.Status = protocol.ThreadStatusWorking })
		if d.TurnStart != nil && d.TurnStart.MessageID != "" {
			s.completeStreamingAssistantMessages(tid, d.RunID)
			s.ensureAssistantMessage(tid, d.RunID, d.TurnStart.MessageID, d.Timestamp)
		}

	case protocol.DeltaTurnEnd:
		if d.TurnEnd != nil && d.TurnEnd.MessageID != "" {
			msg := s.ensureAssistantMessage(tid, d.RunID, d.TurnEnd.MessageID, d.Timestamp)
			switch d.TurnEnd.Outcome {
			case "aborted":
				msg.Status = "aborted"
			case "error":
				msg.Status = "error"
			default:
				msg.Status = "complete"
			}
			if d.TurnEnd.Usage != nil {
				msg.Usage = d.TurnEnd.Usage
			}
			writtenUntil(msg, d)
			if s.turnEndedMessages == nil {
				s.turnEndedMessages = make(map[string]map[string]bool)
			}
			if s.turnEndedMessages[tid] == nil {
				s.turnEndedMessages[tid] = make(map[string]bool)
			}
			s.turnEndedMessages[tid][msg.ID] = true
		}
		s.updateThreadCopies(tid, func(th *protocol.Thread) {
			if th.Status == protocol.ThreadStatusWorking {
				th.Status = protocol.ThreadStatusIdle
			}
		})

	case protocol.DeltaTextDelta:
		if d.Text == nil {
			return
		}
		msg := s.ensureAssistantMessage(tid, d.RunID, d.Text.MessageID, d.Timestamp)
		// A late copy of text it has doesn't change how a turn ended.
		late := s.turnEndedMessages[tid][msg.ID] && msg.Status != "streaming" &&
			d.Text.Offset != nil && *d.Text.Offset+len(d.Text.Delta) <= len(msg.Text)
		before := msg.Text
		continued := !d.Text.Done && s.continuesPart(tid, msg, replyText)
		s.addTextPiece(tid, msg, replyText, d.Text.Delta, d.Text.Offset)
		if len(msg.Text) > len(before) {
			if s.textPieces == nil {
				s.textPieces = make(map[string]uint64)
			}
			s.textPieces[tid]++
		}
		if d.Text.Done && !late {
			msg.Status = "complete"
		} else if !late {
			msg.Status = "streaming"
		}
		writtenUntil(msg, d)
		// A link can move a reply action from its own row into the text.
		if continued && len(s.ActiveReplyActions[tid]) > 0 {
			continued = slices.Equal(protocol.ExtractReplyActionLinkIDs(before), protocol.ExtractReplyActionLinkIDs(msg.Text))
		}
		s.touchThreadMessages(tid, !continued)

	case protocol.DeltaReasoningDelta:
		if d.Reasoning == nil {
			return
		}
		msg := s.ensureAssistantMessage(tid, d.RunID, d.Reasoning.MessageID, d.Timestamp)
		continued := s.continuesPart(tid, msg, replyReasoning)
		if t := d.Reasoning.Thought; t != nil && (len(msg.Thoughts) == 0 || msg.Thoughts[len(msg.Thoughts)-1].At < t.At) {
			msg.Thoughts = append(slices.Clip(msg.Thoughts), *t)
			continued = false
		}
		s.addTextPiece(tid, msg, replyReasoning, d.Reasoning.Delta, d.Reasoning.Offset)
		writtenUntil(msg, d)
		s.touchThreadMessages(tid, !continued)

	case protocol.DeltaToolActivity:
		if d.ToolActivity == nil {
			return
		}
		ta := d.ToolActivity
		items := s.ActiveTurnItems[tid]
		idx := slices.IndexFunc(items, func(it protocol.TurnItem) bool { return it.ID == ta.ItemID })
		received := time.Now()
		if idx >= 0 {
			it := &items[idx]
			// An undated delta can still add details to the current phase.
			update := protocol.TurnItem{UpdatedAt: d.Timestamp, Phase: ta.Phase}
			if (!d.Timestamp.IsZero() || ta.Phase != it.Phase) && protocol.CompareStepVersions(update, *it) < 0 {
				return
			}
			if !d.Timestamp.IsZero() {
				it.UpdatedAt = d.Timestamp
			}
			it.ReceivedAt = received
			it.Phase = ta.Phase
			if ta.Title != "" {
				it.Title = ta.Title
			}
			if ta.ToolName != "" {
				it.ToolName = ta.ToolName
			}
			if ta.Input != "" {
				it.InputSummary = ta.Input
			}
			if ta.Preview != "" {
				it.OutputPreview = ta.Preview
			}
			if ta.Error != "" {
				it.Error = ta.Error
			}
			if ta.DurationMs > 0 {
				it.DurationMs = ta.DurationMs
			}
			if len(ta.TouchedPath) > 0 {
				it.TouchedPaths = ta.TouchedPath
			}
			if len(ta.Meta) > 0 {
				it.Meta = ta.Meta
			}
			s.ActiveTurnItems[tid] = items
		} else {
			// The delta has no creation position. An unseen ID in a partial
			// run may already be counted, even if its phase just changed.
			for _, gap := range slices.Backward(s.EarlierSteps[tid]) {
				if gap.RunID == d.RunID && (gap.Mixed || gap.MessageID == "" || ta.MessageID == "" || gap.MessageID == ta.MessageID) {
					s.refreshSteps(tid, s.pageOfStep(tid, gap, ta.MessageID))
					return
				}
			}
			from := ""
			if ta.Kind == protocol.TurnItemKindNotification {
				from = ParseNotificationTurnItem(protocol.TurnItem{InputSummary: ta.Input}).FromThreadID
			}
			s.ActiveTurnItems[tid] = append(items, protocol.TurnItem{
				ID:            ta.ItemID,
				SubThreadID:   from,
				ThreadID:      tid,
				RunID:         d.RunID,
				Ordinal:       len(items),
				Kind:          ta.Kind,
				Phase:         ta.Phase,
				ToolCallID:    ta.ToolCallID,
				ToolName:      ta.ToolName,
				Title:         ta.Title,
				InputSummary:  ta.Input,
				OutputPreview: ta.Preview,
				TouchedPaths:  ta.TouchedPath,
				DurationMs:    ta.DurationMs,
				Error:         ta.Error,
				MessageID:     ta.MessageID,
				Place:         ta.Place,
				ParentID:      ta.ParentID,
				Meta:          ta.Meta,
				CreatedAt:     d.Timestamp,
				UpdatedAt:     d.Timestamp,
				ReceivedAt:    received,
			})
		}

	case protocol.DeltaCommandOutput:
		if d.CommandOutput == nil {
			return
		}
		co := d.CommandOutput
		s.addCommandOutput(ItemKey{tid, co.ItemID}, co.Chunk, co.Offset, co.Replace)

	case protocol.DeltaRuntimeRequest:
		if d.RuntimeRequest == nil {
			return
		}
		req := d.RuntimeRequest.Request
		reqThreadID := req.ThreadID
		if reqThreadID == "" {
			reqThreadID = tid
		}
		reqs := s.ActiveRequests[reqThreadID]
		if idx := slices.IndexFunc(reqs, func(r protocol.RuntimeRequest) bool { return r.ID == req.ID }); idx >= 0 {
			reqs[idx] = req
		} else {
			reqs = append(reqs, req)
		}
		s.ActiveRequests[reqThreadID] = reqs
		s.noteRequestsChanged(reqThreadID)
		if req.Status == protocol.RequestStatusPending {
			delete(s.PromptSuggestions, reqThreadID)
		}
		s.syncThreadAttention(reqThreadID)

	case protocol.DeltaReplyAction:
		if d.ReplyAction == nil {
			return
		}
		action := d.ReplyAction.Action
		if action.ThreadID == "" {
			action.ThreadID = tid
		}
		s.ApplyReplyActionDelta(action)

	case protocol.DeltaTerminalData:
		if d.TerminalData != nil && s.OnTerminalData != nil {
			s.OnTerminalData(*d.TerminalData)
		}

	case protocol.DeltaTerminalExit:
		if d.TerminalExit != nil && s.OnTerminalExit != nil {
			s.OnTerminalExit(*d.TerminalExit)
		}

	case protocol.DeltaGitChange:
		if d.GitChange == nil {
			return
		}
		gc := d.GitChange
		show := func(th *protocol.Thread) {
			if gc.WorktreePath != "" && s.ThreadFolder(th) == gc.WorktreePath && s.SameHost(th.HostID, d.HostID) {
				s.chatChanged(th.ID)
				if gc.Branch != "" {
					th.Branch = gc.Branch
				}
				if gc.DiffStat != nil {
					ds := *gc.DiffStat
					th.DiffStat = &ds
				}
			}
		}
		s.eachListedThread(show)
		for _, th := range s.read.byID {
			if th != nil {
				show(th)
			}
		}
		s.gitChanged(d.ThreadID, *gc)
		if s.OnGitChange != nil {
			s.OnGitChange(*gc)
		}

	case protocol.DeltaFSChange:
		if d.FSChange != nil {
			s.ReadRollbackUndos(d.FSChange.RootPath)
			if s.OnFSChange != nil {
				s.OnFSChange(*d.FSChange)
			}
		}

	case protocol.DeltaAutomationRun:
		if d.AutomationRun == nil {
			return
		}
		run := d.AutomationRun.Run
		runs := s.AutomationRuns[run.AutomationID]
		if idx := slices.IndexFunc(runs, func(r protocol.AutomationRun) bool { return r.ID == run.ID }); idx >= 0 {
			runs[idx] = run
		} else {
			runs = append([]protocol.AutomationRun{run}, runs...)
		}
		s.AutomationRuns[run.AutomationID] = runs
		for i := range s.Automations {
			if s.Automations[i].ID == run.AutomationID {
				s.Automations[i].LastRunStatus = string(run.Status)
				t := run.StartedAt
				s.Automations[i].LastRunAt = &t
			}
		}

	case protocol.DeltaNotification:
		if d.Notification == nil {
			return
		}
		n := d.Notification.Notification
		s.UpsertNotification(n)
		// UpsertNotification already surfaces unread error notifications via
		// pushNotificationToast (deduped by ID); surface non-error live
		// notifications here without double-toasting empty-ID error items.
		if !n.Read && n.Kind != "error" {
			s.pushNotificationToast(n)
		}
		if s.OnNotification != nil {
			s.OnNotification(n)
		}

	case protocol.EventCLIUpdatesAvailable:
		if d.CLIUpdates != nil {
			s.ApplyCLIUpdates(d.CLIUpdates.Updates, false)
		} else if len(d.Payload) > 0 {
			var res protocol.ProviderCheckUpdatesResult
			if err := json.Unmarshal(d.Payload, &res); err == nil {
				s.ApplyCLIUpdates(res.Updates, false)
			}
		}

	case protocol.DeltaLaunch:
		if d.Launch != nil {
			s.ApplyLaunch(*d.Launch)
		}

	case protocol.DeltaProviderRateLimits:
		var rl *protocol.ProviderRateLimits
		if d.RateLimits != nil {
			cp := *d.RateLimits
			rl = &cp
		} else if len(d.Payload) > 0 {
			var decoded protocol.ProviderRateLimits
			if err := json.Unmarshal(d.Payload, &decoded); err == nil {
				rl = &decoded
			}
		}
		if rl != nil {
			// Remote hubs' events arrive stamped with their host ID.
			if h := strings.TrimSpace(d.HostID); h != "" {
				rl.HostID = h
			}
			s.UpsertRateLimits(*rl)
			if s.rateLimitsLoading {
				s.rateLimitsAgain = true // The answer may be from before or after this.
			}
		} else {
			s.ReloadRateLimits(time.Now()) // Accounts of an account pool changed.
		}

	case protocol.DeltaPromptSuggestion:
		var sug *protocol.PromptSuggestionDelta
		if d.PromptSuggestion != nil {
			cp := *d.PromptSuggestion
			sug = &cp
		} else if len(d.Payload) > 0 {
			var decoded protocol.PromptSuggestionDelta
			if err := json.Unmarshal(d.Payload, &decoded); err == nil {
				sug = &decoded
			}
		}
		if sug != nil {
			targetTID := strings.TrimSpace(sug.ThreadID)
			if targetTID == "" {
				targetTID = strings.TrimSpace(tid)
			}
			if targetTID != "" {
				sug.ThreadID = targetTID
				s.SetPromptSuggestion(targetTID, sug)
			}
		}
	}
}

// SetPromptSuggestion updates or clears the cached ephemeral prompt suggestion
// for tid. A nil suggestion or empty text deletes any cached entry.
func (s *AppState) SetPromptSuggestion(tid string, sug *protocol.PromptSuggestionDelta) {
	if s == nil || strings.TrimSpace(tid) == "" {
		return
	}
	if sug == nil || strings.TrimSpace(sug.Text) == "" {
		delete(s.PromptSuggestions, tid)
		s.TouchThreadMessages(tid)
		return
	}
	if s.PromptSuggestions == nil {
		s.PromptSuggestions = make(map[string]protocol.PromptSuggestionDelta)
	}
	cp := *sug
	cp.ThreadID = tid
	s.PromptSuggestions[tid] = cp
	s.TouchThreadMessages(tid)
}

// DismissPromptSuggestion marks the current prompt suggestion for tid as
// dismissed so it is no longer returned by ActivePromptSuggestion.
func (s *AppState) DismissPromptSuggestion(tid string) {
	if s == nil || strings.TrimSpace(tid) == "" {
		return
	}
	sug, ok := s.PromptSuggestions[tid]
	if !ok {
		return
	}
	if s.DismissedPromptSuggestions == nil {
		s.DismissedPromptSuggestions = make(map[string]string)
	}
	if sug.RunID != "" {
		s.DismissedPromptSuggestions[tid] = sug.RunID
	} else {
		s.DismissedPromptSuggestions[tid] = "__any__"
	}
	s.TouchThreadMessages(tid)
}

// ActivePromptSuggestion returns the active predicted prompt for tid when
// prompt suggestions are enabled, the thread is idle and unarchived, no runtime
// requests are pending, and the suggestion has not been dismissed.
func (s *AppState) ActivePromptSuggestion(tid string) (text string, runID string, ok bool) {
	if s == nil || strings.TrimSpace(tid) == "" {
		return "", "", false
	}
	if !s.Preferences.PromptSuggestionsEnabled() {
		return "", "", false
	}
	sug, exists := s.PromptSuggestions[tid]
	if !exists || strings.TrimSpace(sug.Text) == "" {
		return "", "", false
	}
	th, found := s.KnownThread(tid)
	if !found || th.Archived || th.ActiveRunID != "" || th.Status == protocol.ThreadStatusWorking {
		return "", "", false
	}
	if len(s.PendingRequestsFor(tid)) > 0 {
		return "", "", false
	}
	if sug.RunID != "" {
		if s.DismissedPromptSuggestions[tid] == sug.RunID {
			return "", "", false
		}
	} else if s.DismissedPromptSuggestions[tid] == "__any__" {
		return "", "", false
	}
	return sug.Text, sug.RunID, true
}

// at is the daemon event timestamp, so live messages sort on the same clock
// as messages from message.list; it falls back to the local clock when unset.
func (s *AppState) ensureAssistantMessage(threadID, runID, messageID string, at time.Time) *protocol.Message {
	msgs := s.ActiveMessages[threadID]
	if messageID == "" {
		// A delta without a message ID continues the run's streaming reply;
		// minting a message per chunk would split the reply into fragments.
		for i := len(msgs) - 1; i >= 0; i-- {
			m := &msgs[i]
			if m.Role == protocol.RoleAssistant && m.Status == "streaming" && m.RunID == runID {
				return m
			}
		}
		messageID = unsavedMessageID("reply", s.nextID("msg"))
	}
	// The live reply is usually last, or just before a steered message.
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].ID == messageID {
			return &msgs[i]
		}
	}
	now := at
	if now.IsZero() {
		now = time.Now()
	}
	msgs = append(msgs, protocol.Message{
		ID:        messageID,
		ThreadID:  threadID,
		RunID:     runID,
		Role:      protocol.RoleAssistant,
		Status:    "streaming",
		CreatedAt: now,
		UpdatedAt: now,
	})
	sortMessagesByCreatedAt(msgs)
	s.ActiveMessages[threadID] = msgs
	return &msgs[slices.IndexFunc(msgs, func(m protocol.Message) bool { return m.ID == messageID })]
}

// completeStreamingAssistantMessages marks a thread's streaming assistant
// messages from other runs complete when runID starts a run or turn, so a
// reply minted from ID-less (and run-less) deltas never streams forever.
func (s *AppState) completeStreamingAssistantMessages(threadID, runID string) {
	msgs := s.ActiveMessages[threadID]
	for i := range msgs {
		if msgs[i].Role == protocol.RoleAssistant && msgs[i].Status == "streaming" && msgs[i].RunID != runID {
			msgs[i].Status = "complete"
		}
	}
}

// sortMessagesByCreatedAt keeps a thread's live messages in the same order
// message.list returns them, so mid-turn messages land where a reload puts them.
// The sort is stable, so messages with equal timestamps keep their incoming order.
func sortMessagesByCreatedAt(msgs []protocol.Message) {
	slices.SortStableFunc(msgs, func(a, b protocol.Message) int {
		return a.CreatedAt.Compare(b.CreatedAt)
	})
}
