// Package mobile implements Glitched Nova's native phone UI (Android-first,
// iOS-ready) on top of MyGo v0.10.0's ui and ui/mobile primitives.
//
// It talks exclusively to state.AppState (state.Backend and state.HubController)
// over HTTP/WS to a remote VPS or Mac novad hub, with zero daemon, SQLite, PTY,
// or desktop-only imports.
package mobile

import (
	"context"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/boatauth"
	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
	"glitched-nova/internal/ui/visuals"
)

// Top-level bottom navigation tab indices.
const (
	TabInbox  = 0
	TabChat   = 1
	TabAgents = 2
	TabIssues = 3
	TabMore   = 4
)

// Shell holds persistent, mygo-vet-safe UI state for the mobile navigation
// shell, composer, bottom sheets, onboarding/pairing form, and takeover drafts.
type Shell struct {
	// Primary navigation state.
	ActiveTab      int
	ActiveThreadID string
	ComposingNew   bool
	LastThreadID   string

	// Client data directory used for per-hub provider/model disk caching.
	DataDir      string
	cachedHubKey string

	// Bottom sheet open flags.
	ModelSheetOpen      bool
	AccessSheetOpen     bool
	TodoSheetOpen       bool
	ProjectSheetOpen    bool
	HubPairSheetOpen    bool
	NewSandboxSheetOpen bool
	NewCaptainSheetOpen bool
	SnoozeSheetOpen     bool
	NeedsYouSheetOpen   bool
	CLIUpdateSheetOpen  bool
	VisualSheetOpen     bool

	// NotificationsOn is whether this phone shows notifications.
	// OnNotifications hears of the user's change of its switch.
	NotificationsOn bool
	OnNotifications func(on bool)

	// Fullscreen HTML visual modal sheet state.
	VisualSheetTitle    string
	VisualSheetURL      string
	VisualSheetVisualID string
	VisualSheetVersion  int
	VisualSheetThreadID string
	visualSheetWV       *mygo.WebView
	visualSheetWVToken  string
	visualSheetWVURL    string
	visualSheetRT       *visuals.Runtime
	visualWidgetStates  map[string]*visuals.WidgetState
	visualSpecs         map[string]*mobileCachedWidgetSpec
	visualSpecRev       *ui.Signal[uint64]
	visualImages        *visuals.ImageCache

	// Composer & thread chat state.
	DraftText               string
	DraftChat               string            // whose draft it is, see syncDraft
	Drafts                  map[string]string // the text of the other chats' drafts
	ComposerEl              ui.Element
	draftFiles              *ui.Signal[[]DraftFile] // read through files
	draftFileKey            int
	cancelUpload            context.CancelFunc                  // of the upload that runs
	pickFiles               func(photos bool) ([]string, error) // returns copies for the caller to delete
	DraftSettingsOf         string                              // whose settings follow; without a thread they are a new chat's picks
	DraftProviderID         string
	DraftModelID            string
	DraftEffort             protocol.ReasoningEffort
	DraftSpeed              protocol.ModelSpeed
	SpeedChangedAt          time.Time
	DraftPermission         protocol.PermissionMode
	DraftHostID             string
	DraftProjectID          string
	gitAsked                projectFolder // that Git is being asked about
	gitFolder               projectFolder // that projectGit is of
	projectGit              thread.ProjectGit
	ModelProviderFilter     string
	MessagesLoaded          map[string]bool
	CacheMessagesLoaded     map[string]bool
	HubCacheChecked         map[string]bool
	HubCacheLoading         map[string]bool
	eventStreamSeq          uint64            // st.EventStreamSeq that MessagesLoaded belongs to
	messagesStream          map[string]uint64 // st.ThreadStreamSeq that each chat was last read under
	MessagesLoading         map[string]uint64 // the number of the load whose result counts
	messageLoads            uint64
	MessagesRetryAfter      map[string]time.Time
	MessagesFailures        map[string]int
	messagesError           map[string]string // why the last load of a chat failed
	messagesCopy            map[string]bool   // the last load gave a copy, as its machine can't be reached
	PromptSuggestionLoaded  map[string]bool
	PromptSuggestionLoading map[string]bool
	ChatScroll              *ui.ScrollState // the open chat's
	chatHold                func()          // see holdChat
	MarkdownOpts            markdown.Options
	markdownBoundState      *state.AppState
	// markdownDark and markdownColors record the appearance and custom colors
	// MarkdownOpts.Theme was made with; markdownRev counts changes that remake views.
	markdownDark   bool
	markdownColors theme.Overrides
	markdownRev    *ui.Signal[int]

	// Project & host bottom sheet inputs and cached discovery state.
	ProjectSheetMode    int // 0=Projects, 1=GitHub, 2=Browse / Path, 3=Clone URL
	RemotePathInput     string
	RemoteProjectName   string
	ProjectInitGit      bool
	CloneURLInput       string
	CloneBaseDirInput   string
	ProjectActionBusy   bool
	ProjectActionStatus string
	ProjectActionIsErr  bool

	// Project Sheet: GitHub search state.
	ProjectGHQuery         string
	ProjectGHHostID        string
	ProjectGHLoaded        bool
	ProjectGHLoading       bool
	ProjectGHAvailable     bool
	ProjectGHAuthenticated bool
	ProjectGHAccount       string
	ProjectGHError         string
	ProjectGHRepos         []protocol.GitHubRepo
	ProjectGHCloneBaseDir  string
	ProjectGHRequestSeq    int
	ProjectGHScroll        *ui.ScrollState

	// Project Sheet: Browse / Path, dir inspect, and discovered checkouts state.
	ProjectBrowseHostID        string
	ProjectBrowseLoaded        bool
	ProjectBrowseLoading       bool
	ProjectBrowsePath          string
	ProjectBrowseParentPath    string
	ProjectBrowseHomePath      string
	ProjectBrowseQuickRoots    []string
	ProjectBrowseEntries       []protocol.ProjectDirEntry
	ProjectBrowseError         string
	ProjectBrowseRequestSeq    int
	ProjectBrowseScroll        *ui.ScrollState
	ProjectBrowseShowAll       bool
	ProjectCheckoutsHostID     string
	ProjectCheckoutsLoaded     bool
	ProjectCheckoutsLoading    bool
	ProjectCheckouts           []protocol.CheckoutInfo
	ProjectCheckoutsError      string
	ProjectCheckoutsRequestSeq int
	ProjectCheckoutsShowAll    bool
	ProjectInspectHostID       string
	ProjectInspectPath         string
	ProjectInspectLoading      bool
	ProjectInspectResult       *protocol.ProjectInspectDirResult
	ProjectInspectRequestSeq   int

	// Interactive takeover card drafts & collapsible timeline items (never persisted).
	ClarifySelected map[string]map[string]bool
	ClarifyOther    map[string]*string
	ClarifyUseOther map[string]bool
	ClarifyStep     map[string]int
	// TakeoverShown is the request whose card a chat shows (threadID -> request
	// key), so that the card stays put when others come and go.
	TakeoverShown map[string]string
	// TakeoverMinimized collapses a thread's takeover card to a one-line
	// bar (threadID -> minimized). Cleared once the thread has no pending request.
	TakeoverMinimized map[string]bool
	ExpandedItems     map[string]bool
	NotifPreviews     state.PlainPreviewCache
	UserMarkdown      state.UserMarkdownCache
	EnvDrafts         map[string]*string
	EnvRevealed       map[string]bool

	// Inbox search, activity bucket, snooze target, scroll, and pull-to-refresh.
	SearchQuery          string
	ActivityBucket       string // "" / "inbox" | "working" | "snoozed" | "settled"
	SnoozeTargetThreadID string
	InboxScroll          *ui.ScrollState
	Refreshing           *ui.Signal[bool]

	issues      *issuesUI
	openedFiles map[string]*openFile // the Files page's, by PageRef.ID
	threadMenu  *threadMenu
	clipboard   func(text string)

	// Where the user is and came from, see nav.go.
	Page       PageRef // open on the More tab
	pageSig    *ui.Signal[PageRef]
	MoreScroll *ui.ScrollState
	at         place
	placed     bool            // at is known
	scroll     *ui.ScrollState // of at, see screenScroll
	returned   bool            // back led to at, and scroll is where it was left
	trail      []visited       // the places before at, the last one last
	replaced   *draftPicks     // by openThread, until followPlace notes them

	// Agents & Machines state.
	AgentsScroll    *ui.ScrollState
	crewList        state.CrewList
	MachinesScroll  *ui.ScrollState
	MachinesFetched bool
	MachinesLoading bool
	HubsFetched     bool
	SandboxBusy     map[string]bool

	// Hub onboarding & pairing sheet form state.
	HubConnectMode      int // 0=Pair with code, 1=URL + Token
	HubURL              string
	HubPairingCode      string
	HubToken            string
	HubTokenHeader      string
	HubName             string
	HubTokenRevealed    bool
	HubConnectBusy      bool
	HubStatusMsg        string
	HubStatusIsErr      bool
	HubDiscoverFetched  bool
	HubDiscoverBusy     bool
	HubDiscoverTSActive bool
	HubDiscoverTailnet  string
	HubDiscoverHasTSKey bool
	HubDiscoverWarning  string
	DiscoveredHubs      []state.DiscoveredHubView
	HubTailscaleKeyOpen bool
	HubTailscaleAPIKey  string

	// Boat sign-in sheet on the Machines tab.
	boatAuthOpen         *ui.Signal[bool]
	boatChallenge        *ui.Signal[*boatauth.Challenge]
	BoatAuthEmail        string
	BoatAuthBusy         bool
	BoatAuthError        string
	boatAuthFlowID       uint64
	boatAuthServerFlowID uint64
	boatAuthEpoch        uint64
	boatAuthPinnedCall   func(context.Context, string, any, any) error

	// New sandbox sheet form state.
	NewSandboxProvider protocol.SandboxProviderID
	NewSandboxName     string
	NewSandboxSize     string
	NewSandboxRepoURL  string
	NewSandboxBusy     bool
	NewSandboxError    string

	// New Captain sheet form state.
	NewCaptainInitialized bool
	NewCaptainTitle       string
	NewCaptainHostID      string
	NewCaptainProjectID   string
	NewCaptainProviderID  string
	NewCaptainModelID     string
	NewCaptainEffort      protocol.ReasoningEffort
	NewCaptainSpeed       protocol.ModelSpeed
	NewCaptainPermission  protocol.PermissionMode
	NewCaptainBusy        bool
	NewCaptainError       string
	NewCaptainHostProvs   map[string]bool

	// Reactive signals backing Shell fields for MyGo 1.0 retained UI.
	revSig               *ui.Signal[uint64]
	activeTabSig         *ui.Signal[int]
	draftTextSig         *ui.Signal[string]
	searchQuerySig       *ui.Signal[string]
	hubURLSig            *ui.Signal[string]
	hubCodeSig           *ui.Signal[string]
	hubTokenSig          *ui.Signal[string]
	hubNameSig           *ui.Signal[string]
	hubTSKeySig          *ui.Signal[string]
	boatAuthEmailSig     *ui.Signal[string]
	remotePathSig        *ui.Signal[string]
	remoteProjNameSig    *ui.Signal[string]
	cloneURLSig          *ui.Signal[string]
	cloneBaseDirSig      *ui.Signal[string]
	ghCloneBaseDirSig    *ui.Signal[string]
	projectGHQuerySig    *ui.Signal[string]
	newSandboxNameSig    *ui.Signal[string]
	newSandboxRepoURLSig *ui.Signal[string]
	newCaptainTitleSig   *ui.Signal[string]
	clarifyOtherSigs     map[string]*ui.Signal[string]
	envDraftSigs         map[string]*ui.Signal[string]
	swipeOffsetSigs      map[string]*ui.Signal[ui.Point]

	modelSheetSig      *ui.Signal[bool]
	accessSheetSig     *ui.Signal[bool]
	todoSheetSig       *ui.Signal[bool]
	projectSheetSig    *ui.Signal[bool]
	hubPairSheetSig    *ui.Signal[bool]
	newSandboxSheetSig *ui.Signal[bool]
	newCaptainSheetSig *ui.Signal[bool]
	snoozeSheetSig     *ui.Signal[bool]
	needsYouSheetSig   *ui.Signal[bool]
	cliUpdateSheetSig  *ui.Signal[bool]
	visualSheetSig     *ui.Signal[bool]
	projectInitGitSig  *ui.Signal[bool]

	sysNotifsSig     *ui.Signal[bool]
	keepAwakeSig     *ui.Signal[bool]
	compactExpireSig *ui.Signal[bool]
	cliUpdatesSig    *ui.Signal[bool]
}

// NewShell returns an initialized mobile Shell with Glitched Nova defaults.
func NewShell() *Shell {
	s := &Shell{
		ActiveTab:               TabInbox,
		pickFiles:               pickFiles,
		MessagesLoaded:          make(map[string]bool),
		CacheMessagesLoaded:     make(map[string]bool),
		HubCacheChecked:         make(map[string]bool),
		HubCacheLoading:         make(map[string]bool),
		MessagesLoading:         make(map[string]uint64),
		MessagesRetryAfter:      make(map[string]time.Time),
		MessagesFailures:        make(map[string]int),
		PromptSuggestionLoaded:  make(map[string]bool),
		PromptSuggestionLoading: make(map[string]bool),
		ChatScroll:              ui.NewScrollState(),
		ProjectGHScroll:         ui.NewScrollState(),
		ProjectBrowseScroll:     ui.NewScrollState(),
		InboxScroll:             ui.NewScrollState(),
		AgentsScroll:            ui.NewScrollState(),
		crewList:                state.NewCrewList(),
		MachinesScroll:          ui.NewScrollState(),
		Refreshing:              ui.NewSignal(false),
		ClarifySelected:         make(map[string]map[string]bool),
		ClarifyOther:            make(map[string]*string),
		ClarifyUseOther:         make(map[string]bool),
		ClarifyStep:             make(map[string]int),
		TakeoverShown:           make(map[string]string),
		TakeoverMinimized:       make(map[string]bool),
		ExpandedItems:           make(map[string]bool),
		EnvDrafts:               make(map[string]*string),
		EnvRevealed:             make(map[string]bool),
		SandboxBusy:             make(map[string]bool),
		NewSandboxProvider:      protocol.SandboxProviderBoat,
		NewSandboxSize:          "default",
		NewCaptainPermission:    protocol.PermissionSupervised,
		NewCaptainEffort:        protocol.EffortMedium,
		NewCaptainSpeed:         protocol.ModelSpeedStandard,
		NewCaptainHostProvs:     make(map[string]bool),
		MarkdownOpts: markdown.Options{
			WrapCode: true,
		},
	}
	s.ensureSignals(nil)
	return s
}

func (s *Shell) ensureMaps() {
	if s.MessagesLoaded == nil {
		s.MessagesLoaded = make(map[string]bool)
	}
	if s.messagesStream == nil {
		s.messagesStream = make(map[string]uint64)
	}
	if s.CacheMessagesLoaded == nil {
		s.CacheMessagesLoaded = make(map[string]bool)
	}
	if s.HubCacheChecked == nil {
		s.HubCacheChecked = make(map[string]bool)
	}
	if s.HubCacheLoading == nil {
		s.HubCacheLoading = make(map[string]bool)
	}
	if s.MessagesLoading == nil {
		s.MessagesLoading = make(map[string]uint64)
	}
	if s.MessagesRetryAfter == nil {
		s.MessagesRetryAfter = make(map[string]time.Time)
	}
	if s.messagesError == nil {
		s.messagesError = make(map[string]string)
	}
	if s.messagesCopy == nil {
		s.messagesCopy = make(map[string]bool)
	}
	if s.MessagesFailures == nil {
		s.MessagesFailures = make(map[string]int)
	}
	if s.PromptSuggestionLoaded == nil {
		s.PromptSuggestionLoaded = make(map[string]bool)
	}
	if s.PromptSuggestionLoading == nil {
		s.PromptSuggestionLoading = make(map[string]bool)
	}
	if s.ClarifySelected == nil {
		s.ClarifySelected = make(map[string]map[string]bool)
	}
	if s.ClarifyOther == nil {
		s.ClarifyOther = make(map[string]*string)
	}
	if s.ClarifyUseOther == nil {
		s.ClarifyUseOther = make(map[string]bool)
	}
	if s.ClarifyStep == nil {
		s.ClarifyStep = make(map[string]int)
	}
	if s.TakeoverShown == nil {
		s.TakeoverShown = make(map[string]string)
	}
	if s.TakeoverMinimized == nil {
		s.TakeoverMinimized = make(map[string]bool)
	}
	if s.ExpandedItems == nil {
		s.ExpandedItems = make(map[string]bool)
	}
	if s.EnvDrafts == nil {
		s.EnvDrafts = make(map[string]*string)
	}
	if s.EnvRevealed == nil {
		s.EnvRevealed = make(map[string]bool)
	}
	if s.SandboxBusy == nil {
		s.SandboxBusy = make(map[string]bool)
	}
	if s.NewSandboxProvider == "" {
		s.NewSandboxProvider = protocol.SandboxProviderBoat
	}
	if s.NewSandboxSize == "" {
		s.NewSandboxSize = "default"
	}
	if s.NewCaptainHostProvs == nil {
		s.NewCaptainHostProvs = make(map[string]bool)
	}
	if s.NewCaptainPermission == "" || s.NewCaptainPermission == protocol.PermissionPlan {
		s.NewCaptainPermission = protocol.PermissionSupervised
	}
	if s.ChatScroll == nil {
		s.ChatScroll = ui.NewScrollState()
	}
	if s.ProjectGHScroll == nil {
		s.ProjectGHScroll = ui.NewScrollState()
	}
	if s.ProjectBrowseScroll == nil {
		s.ProjectBrowseScroll = ui.NewScrollState()
	}
	if s.InboxScroll == nil {
		s.InboxScroll = ui.NewScrollState()
	}
	if s.AgentsScroll == nil {
		s.AgentsScroll = ui.NewScrollState()
	}
	if s.crewList.Filter == nil {
		s.crewList = state.NewCrewList()
	}
	if s.MachinesScroll == nil {
		s.MachinesScroll = ui.NewScrollState()
	}
	if s.Refreshing == nil {
		s.Refreshing = ui.NewSignal(false)
	}
	if s.clarifyOtherSigs == nil {
		s.clarifyOtherSigs = make(map[string]*ui.Signal[string])
	}
	if s.envDraftSigs == nil {
		s.envDraftSigs = make(map[string]*ui.Signal[string])
	}
	if s.swipeOffsetSigs == nil {
		s.swipeOffsetSigs = make(map[string]*ui.Signal[ui.Point])
	}
}

func (s *Shell) ensureSignals(st *state.AppState) {
	if s == nil {
		return
	}
	s.ensureMaps()
	if s.threadMenu == nil {
		s.threadMenu = &threadMenu{open: ui.NewSignal(false), page: ui.NewSignal[*threadMenuPage](nil)}
	}
	if s.issues == nil {
		s.issues = newIssuesUI()
	}
	if s.revSig == nil {
		s.revSig = ui.NewSignal(uint64(0))
	}
	if s.markdownRev == nil {
		s.markdownRev = ui.NewSignal(0)
	}
	if s.activeTabSig == nil {
		s.activeTabSig = ui.NewSignal(s.ActiveTab)
	}
	if s.pageSig == nil {
		s.pageSig = ui.NewSignal(s.Page)
		s.MoreScroll = ui.NewScrollState()
	}
	if s.draftTextSig == nil {
		s.draftTextSig = ui.NewSignal(s.DraftText)
	}
	if s.searchQuerySig == nil {
		s.searchQuerySig = ui.NewSignal(s.SearchQuery)
	}
	if s.hubURLSig == nil {
		s.hubURLSig = ui.NewSignal(s.HubURL)
	}
	if s.hubCodeSig == nil {
		s.hubCodeSig = ui.NewSignal(s.HubPairingCode)
	}
	if s.hubTokenSig == nil {
		s.hubTokenSig = ui.NewSignal(s.HubToken)
	}
	if s.hubNameSig == nil {
		s.hubNameSig = ui.NewSignal(s.HubName)
	}
	if s.hubTSKeySig == nil {
		s.hubTSKeySig = ui.NewSignal(s.HubTailscaleAPIKey)
	}
	if s.boatAuthOpen == nil {
		s.boatAuthOpen = ui.NewSignal(false)
		s.boatChallenge = ui.NewSignal[*boatauth.Challenge](nil)
	}
	if s.boatAuthEmailSig == nil {
		s.boatAuthEmailSig = ui.NewSignal(s.BoatAuthEmail)
	}
	if s.remotePathSig == nil {
		s.remotePathSig = ui.NewSignal(s.RemotePathInput)
	}
	if s.remoteProjNameSig == nil {
		s.remoteProjNameSig = ui.NewSignal(s.RemoteProjectName)
	}
	if s.cloneURLSig == nil {
		s.cloneURLSig = ui.NewSignal(s.CloneURLInput)
	}
	if s.cloneBaseDirSig == nil {
		s.cloneBaseDirSig = ui.NewSignal(s.CloneBaseDirInput)
	}
	if s.ghCloneBaseDirSig == nil {
		s.ghCloneBaseDirSig = ui.NewSignal(s.ProjectGHCloneBaseDir)
	}
	if s.projectGHQuerySig == nil {
		s.projectGHQuerySig = ui.NewSignal(s.ProjectGHQuery)
	}
	if s.newSandboxNameSig == nil {
		s.newSandboxNameSig = ui.NewSignal(s.NewSandboxName)
	}
	if s.newSandboxRepoURLSig == nil {
		s.newSandboxRepoURLSig = ui.NewSignal(s.NewSandboxRepoURL)
	}
	if s.newCaptainTitleSig == nil {
		s.newCaptainTitleSig = ui.NewSignal(s.NewCaptainTitle)
	}
	if s.modelSheetSig == nil {
		s.modelSheetSig = ui.NewSignal(s.ModelSheetOpen)
	}
	if s.accessSheetSig == nil {
		s.accessSheetSig = ui.NewSignal(s.AccessSheetOpen)
	}
	if s.todoSheetSig == nil {
		s.todoSheetSig = ui.NewSignal(s.TodoSheetOpen)
	}
	if s.projectSheetSig == nil {
		s.projectSheetSig = ui.NewSignal(s.ProjectSheetOpen)
	}
	if s.hubPairSheetSig == nil {
		s.hubPairSheetSig = ui.NewSignal(s.HubPairSheetOpen)
	}
	if s.newSandboxSheetSig == nil {
		s.newSandboxSheetSig = ui.NewSignal(s.NewSandboxSheetOpen)
	}
	if s.newCaptainSheetSig == nil {
		s.newCaptainSheetSig = ui.NewSignal(s.NewCaptainSheetOpen)
	}
	if s.snoozeSheetSig == nil {
		s.snoozeSheetSig = ui.NewSignal(s.SnoozeSheetOpen)
	}
	if s.needsYouSheetSig == nil {
		s.needsYouSheetSig = ui.NewSignal(s.NeedsYouSheetOpen)
	}
	if s.cliUpdateSheetSig == nil {
		s.cliUpdateSheetSig = ui.NewSignal(s.CLIUpdateSheetOpen)
	}
	if s.visualSheetSig == nil {
		s.visualSheetSig = ui.NewSignal(s.VisualSheetOpen)
	}
	if s.visualSpecRev == nil {
		s.visualSpecRev = ui.NewSignal(uint64(0))
	}
	if s.projectInitGitSig == nil {
		s.projectInitGitSig = ui.NewSignal(s.ProjectInitGit)
	}
	keepAwake, compactExpire, cliUpdates := false, true, true
	if st != nil {
		keepAwake = st.Preferences.KeepAwake
		if st.Preferences.CompactBeforeExpire != nil {
			compactExpire = *st.Preferences.CompactBeforeExpire
		}
		if st.Preferences.CheckCLIUpdates != nil {
			cliUpdates = *st.Preferences.CheckCLIUpdates
		}
	}
	if s.sysNotifsSig == nil {
		s.sysNotifsSig = ui.NewSignal(s.NotificationsOn)
	}
	if s.keepAwakeSig == nil {
		s.keepAwakeSig = ui.NewSignal(keepAwake)
	}
	if s.compactExpireSig == nil {
		s.compactExpireSig = ui.NewSignal(compactExpire)
	}
	if s.cliUpdatesSig == nil {
		s.cliUpdatesSig = ui.NewSignal(cliUpdates)
	}
}

func (s *Shell) track() uint64 {
	if s == nil {
		return 0
	}
	if s.revSig == nil {
		s.revSig = ui.NewSignal(uint64(0))
	}
	if s.markdownRev == nil {
		s.markdownRev = ui.NewSignal(0)
	}
	return s.revSig.Get()
}

func (s *Shell) touch() {
	if s == nil || s.revSig == nil {
		return
	}
	s.revSig.Set(s.revSig.Peek() + 1)
}

// Sync propagates direct mutations on Shell's plain fields into its reactive signals.
func (s *Shell) Sync() {
	s.touch()
}

func syncSig[T comparable](sig *ui.Signal[T], val T) {
	if sig != nil && sig.Peek() != val {
		sig.Set(val)
	}
}

func (s *Shell) syncSignalsFromFields(st *state.AppState) {
	if s == nil {
		return
	}
	s.ensureSignals(st)
	syncSig(s.activeTabSig, s.ActiveTab)
	syncSig(s.pageSig, s.Page)
	s.syncDraft(st)
	syncSig(s.draftTextSig, s.DraftText)
	syncSig(s.searchQuerySig, s.SearchQuery)
	syncSig(s.hubURLSig, s.HubURL)
	syncSig(s.hubCodeSig, s.HubPairingCode)
	syncSig(s.hubTokenSig, s.HubToken)
	syncSig(s.hubNameSig, s.HubName)
	syncSig(s.hubTSKeySig, s.HubTailscaleAPIKey)
	syncSig(s.boatAuthEmailSig, s.BoatAuthEmail)
	syncSig(s.remotePathSig, s.RemotePathInput)
	syncSig(s.remoteProjNameSig, s.RemoteProjectName)
	syncSig(s.cloneURLSig, s.CloneURLInput)
	syncSig(s.cloneBaseDirSig, s.CloneBaseDirInput)
	syncSig(s.ghCloneBaseDirSig, s.ProjectGHCloneBaseDir)
	syncSig(s.projectGHQuerySig, s.ProjectGHQuery)
	syncSig(s.newSandboxNameSig, s.NewSandboxName)
	syncSig(s.newSandboxRepoURLSig, s.NewSandboxRepoURL)
	syncSig(s.newCaptainTitleSig, s.NewCaptainTitle)
	syncSig(s.modelSheetSig, s.ModelSheetOpen)
	syncSig(s.accessSheetSig, s.AccessSheetOpen)
	syncSig(s.todoSheetSig, s.TodoSheetOpen)
	syncSig(s.projectSheetSig, s.ProjectSheetOpen)
	syncSig(s.hubPairSheetSig, s.HubPairSheetOpen)
	syncSig(s.newSandboxSheetSig, s.NewSandboxSheetOpen)
	syncSig(s.newCaptainSheetSig, s.NewCaptainSheetOpen)
	syncSig(s.snoozeSheetSig, s.SnoozeSheetOpen)
	syncSig(s.needsYouSheetSig, s.NeedsYouSheetOpen)
	syncSig(s.visualSheetSig, s.VisualSheetOpen)
	syncSig(s.projectInitGitSig, s.ProjectInitGit)

	for k, sig := range s.clarifyOtherSigs {
		val := ""
		if p := s.ClarifyOther[k]; p != nil {
			val = *p
		}
		syncSig(sig, val)
	}
	for k, sig := range s.envDraftSigs {
		val := ""
		if p := s.EnvDrafts[k]; p != nil {
			val = *p
		}
		syncSig(sig, val)
	}

	if st != nil {
		wantCLI := st.ShowCLIUpdatePopup && len(st.OutdatedCLIUpdates()) > 0
		if s.CLIUpdateSheetOpen != wantCLI {
			s.CLIUpdateSheetOpen = wantCLI
		}
		syncSig(s.cliUpdateSheetSig, s.CLIUpdateSheetOpen)
		syncSig(s.sysNotifsSig, s.NotificationsOn)
		syncSig(s.keepAwakeSig, st.Preferences.KeepAwake)
		compactExpire := true
		if st.Preferences.CompactBeforeExpire != nil {
			compactExpire = *st.Preferences.CompactBeforeExpire
		}
		syncSig(s.compactExpireSig, compactExpire)
		cliUpdates := true
		if st.Preferences.CheckCLIUpdates != nil {
			cliUpdates = *st.Preferences.CheckCLIUpdates
		}
		syncSig(s.cliUpdatesSig, cliUpdates)
	} else {
		syncSig(s.cliUpdateSheetSig, s.CLIUpdateSheetOpen)
	}
}

func (s *Shell) bindSignalSync(st *state.AppState) {
	watchStr := func(sig *ui.Signal[string], field *string) {
		ui.Watch(sig.Get, func(v, _ string) {
			if *field != v {
				*field = v
				s.touch()
			}
		})
	}
	watchBool := func(sig *ui.Signal[bool], field *bool) {
		ui.Watch(sig.Get, func(v, _ bool) {
			if *field != v {
				*field = v
				s.touch()
			}
		})
	}

	ui.Watch(func() uint64 {
		return st.TrackAll() + s.track()
	}, func(_, _ uint64) {
		for tid := range s.TakeoverMinimized {
			if len(st.RequestsShownIn(tid)) == 0 {
				delete(s.TakeoverMinimized, tid)
			}
		}
		if s.DataDir != "" && !st.ProvidersLoaded {
			if hk := mobileHubCacheKey(st); hk != s.cachedHubKey {
				s.cachedHubKey = hk
				s.HydrateCachedProviders(st)
			}
		}
		s.syncSignalsFromFields(st)
		s.uploadNext(st) // What waited for this hub to be back.
	})

	ui.Watch(s.activeTabSig.Get, func(v, _ int) {
		if s.ActiveTab != v {
			s.ActiveTab = v
			s.touch()
		}
	})

	watchStr(s.draftTextSig, &s.DraftText)
	watchStr(s.searchQuerySig, &s.SearchQuery)
	watchStr(s.hubURLSig, &s.HubURL)
	watchStr(s.hubCodeSig, &s.HubPairingCode)
	watchStr(s.hubTokenSig, &s.HubToken)
	watchStr(s.hubNameSig, &s.HubName)
	watchStr(s.hubTSKeySig, &s.HubTailscaleAPIKey)
	watchStr(s.boatAuthEmailSig, &s.BoatAuthEmail)
	watchStr(s.remotePathSig, &s.RemotePathInput)
	watchStr(s.remoteProjNameSig, &s.RemoteProjectName)
	watchStr(s.cloneURLSig, &s.CloneURLInput)
	watchStr(s.cloneBaseDirSig, &s.CloneBaseDirInput)
	watchStr(s.ghCloneBaseDirSig, &s.ProjectGHCloneBaseDir)
	watchStr(s.projectGHQuerySig, &s.ProjectGHQuery)
	watchStr(s.newSandboxNameSig, &s.NewSandboxName)
	watchStr(s.newSandboxRepoURLSig, &s.NewSandboxRepoURL)
	watchStr(s.newCaptainTitleSig, &s.NewCaptainTitle)

	watchBool(s.modelSheetSig, &s.ModelSheetOpen)
	watchBool(s.accessSheetSig, &s.AccessSheetOpen)
	watchBool(s.todoSheetSig, &s.TodoSheetOpen)
	watchBool(s.projectSheetSig, &s.ProjectSheetOpen)
	watchBool(s.hubPairSheetSig, &s.HubPairSheetOpen)
	watchBool(s.newSandboxSheetSig, &s.NewSandboxSheetOpen)
	watchBool(s.newCaptainSheetSig, &s.NewCaptainSheetOpen)
	watchBool(s.snoozeSheetSig, &s.SnoozeSheetOpen)
	watchBool(s.needsYouSheetSig, &s.NeedsYouSheetOpen)
	watchBool(s.projectInitGitSig, &s.ProjectInitGit)

	ui.Watch(s.visualSheetSig.Get, func(v, _ bool) {
		if s.VisualSheetOpen != v {
			s.VisualSheetOpen = v
			if !v {
				s.closeVisualSheetWebView()
			}
			s.touch()
		}
	})

	ui.Watch(s.cliUpdateSheetSig.Get, func(v, _ bool) {
		if s.CLIUpdateSheetOpen != v {
			s.CLIUpdateSheetOpen = v
			if !v && st.ShowCLIUpdatePopup {
				st.ShowCLIUpdatePopup = false
				st.Touch(state.DomainModal)
			}
			s.touch()
		}
	})

	ui.Watch(s.sysNotifsSig.Get, func(v, _ bool) {
		if s.NotificationsOn != v {
			s.NotificationsOn = v
			if s.OnNotifications != nil {
				s.OnNotifications(v)
			}
		}
	})
	ui.Watch(s.keepAwakeSig.Get, func(v, _ bool) {
		if st.Preferences.KeepAwake != v {
			st.Preferences.KeepAwake = v
			persistPreferences(st)
			st.Touch(state.DomainData)
		}
	})
	ui.Watch(s.compactExpireSig.Get, func(v, _ bool) {
		ptr := ensureMobileBoolPref(&st.Preferences.CompactBeforeExpire, true)
		if *ptr != v {
			*ptr = v
			persistPreferences(st)
			st.Touch(state.DomainData)
		}
	})
	ui.Watch(s.cliUpdatesSig.Get, func(v, _ bool) {
		ptr := ensureMobileBoolPref(&st.Preferences.CheckCLIUpdates, true)
		if *ptr != v {
			*ptr = v
			persistPreferences(st)
			st.Touch(state.DomainData)
		}
	})
}

func (s *Shell) swipeOffsetSig(threadID string) *ui.Signal[ui.Point] {
	s.ensureMaps()
	if sig, ok := s.swipeOffsetSigs[threadID]; ok && sig != nil {
		return sig
	}
	sig := ui.NewSignal(ui.Point{})
	s.swipeOffsetSigs[threadID] = sig
	return sig
}

// ProviderCachePath returns the per-hub provider/model cache file path when
// DataDir is configured, or "" otherwise.
func (s *Shell) ProviderCachePath() string {
	if s == nil || strings.TrimSpace(s.DataDir) == "" {
		return ""
	}
	return filepath.Join(strings.TrimSpace(s.DataDir), client.ClientModelsCacheFileName)
}

func mobileHubCacheKey(st *state.AppState) string {
	if st == nil {
		return client.LocalHubID
	}
	if id := strings.TrimSpace(st.ActiveHub.ID); id != "" {
		return id
	}
	if addr := strings.TrimSpace(st.ActiveHub.Address); addr != "" {
		return addr
	}
	return client.LocalHubID
}

// HydrateCachedProviders loads cached providers for the active hub from disk
// and applies them to st via st.SetProviders so models are immediately ready
// on Frame 1 / hub switch before network provider.list returns.
func (s *Shell) HydrateCachedProviders(st *state.AppState) bool {
	if s == nil || st == nil {
		return false
	}
	cachePath := s.ProviderCachePath()
	if cachePath == "" {
		return false
	}
	hubKey := mobileHubCacheKey(st)
	cached, ok := client.LoadProviderCache(cachePath, hubKey)
	if !ok || len(cached) == 0 {
		return false
	}
	st.SetProviders(cached)
	s.cachedHubKey = hubKey
	return true
}

type themeWatchKey struct {
	mode string
	ov   theme.Overrides
}

// RootView renders the complete Glitched Nova mobile experience: either the
// first-launch Hub pairing onboarding flow or the 5-tab navigation shell with
// pushed thread detail screens and bottom sheets.
func RootView(st *state.AppState, s *Shell) ui.Element {
	c := ui.Current()
	if st == nil {
		st = state.NewAppState(nil)
	}
	if s == nil {
		s = NewShell()
	}
	s.ensureSignals(st)
	s.ensureMarkdownLinks(st)
	s.bindSignalSync(st)
	s.watchIssuesHub(st)
	ui.Watch(func() place {
		_ = st.Track(state.DomainThreads)
		_ = s.track()
		return s.currentPlace(st)
	}, func(_, _ place) { s.followPlace(st) })
	st.OnThreadGone = func(id string) { s.forgetThread(st, id) }

	ui.Watch(func() themeWatchKey {
		_ = st.Track(state.DomainTheme)
		return themeWatchKey{mode: st.ThemeMode, ov: st.ResolvedThemeOverrides()}
	}, func(cur, _ themeWatchKey) {
		var p theme.Palette
		switch cur.mode {
		case "dark":
			p = theme.ApplyThemeWithOverrides(true, cur.ov)
			st.DarkMode = true
		case "light":
			p = theme.ApplyThemeWithOverrides(false, cur.ov)
			st.DarkMode = false
		default:
			p = theme.ApplySystemTheme(cur.ov)
			st.DarkMode = p.Dark
		}
		if st.VisualRuntime != nil {
			st.VisualRuntime.SyncTheme(p)
		}
	})
	ui.Effect(func() {
		if c != nil && c.Theme() != nil {
			st.DarkMode = c.Theme().Dark
		}
	})

	// A chat opened while its thread was launching moves on to the thread,
	// also when the app was closed in between.
	ui.Watch(func() [2]string {
		_ = st.Track(state.DomainThreads, state.DomainNav)
		_ = s.track()
		return [2]string{st.LaunchedThread(s.ActiveThreadID), st.LaunchedThread(s.LastThreadID)}
	}, func(ids, _ [2]string) {
		if s.LastThreadID != ids[1] {
			s.LastThreadID = ids[1]
			s.touch()
		}
		if s.ActiveThreadID != ids[0] {
			s.ActiveThreadID = ids[0]
			s.touch()
		}
	})

	st.WakeSnoozed()

	// Chats loaded before the event stream (re)started may miss messages, tool
	// calls and approvals. Reload the open one now and the others when opened.
	ui.Watch(func() uint64 {
		_ = st.Track(state.DomainConnection)
		return st.EventStreamSeq
	}, func(cur, _ uint64) {
		if cur == s.eventStreamSeq {
			return
		}
		s.eventStreamSeq = cur
		s.MessagesLoaded = make(map[string]bool)
		s.MessagesLoading = make(map[string]uint64)
		s.HubCacheChecked = make(map[string]bool)
		s.MessagesFailures = make(map[string]int)
		s.MessagesRetryAfter = make(map[string]time.Time)
		ensureThreadMessages(st, s, s.currentChatThreadID(st), true)
	})
	// The same for the chats of a host that is back.
	ui.Watch(func() uint64 {
		_ = st.Track(state.DomainConnection, state.DomainThreads)
		return st.ThreadStreamSeq(s.currentChatThreadID(st))
	}, func(_, _ uint64) {
		ensureThreadMessages(st, s, s.currentChatThreadID(st), false)
	})

	c.Root().Style(style.Background(func() style.Color { return theme.Current().Canvas }))

	root := ui.Column().Key("mobile-root").
		Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(func() style.Color { return theme.Current().Canvas }))
	theme.NoteGPU(root)

	isConnected := ui.NewMemo(func() bool {
		_ = st.Track(state.DomainConnection)
		return st.IsRemoteHub() || st.Connection == state.ConnConnected
	})
	pushedChat := ui.NewMemo(func() bool {
		_ = s.track()
		return s.ActiveThreadID != "" || s.ComposingNew
	})

	root.Children(func() {
		ui.Show(isConnected, func() {
			ui.Show(pushedChat, func() {
				renderPushedThreadScreen(st, s)
			}, func() {
				ui.DynamicOn(s.issues.open.Get, func(id string) {
					if id != "" {
						renderIssueScreen(st, s, id)
					} else {
						renderTopLevelShell(st, s)
					}
				})
			})
		}, func() {
			renderOnboarding(st, s)
		})
		renderMobileToast(st, s)
	})

	// Global bottom sheets always mount cleanly at root level.
	renderModelSheet(st, s)
	renderAccessSheet(st, s)
	renderTodoSheet(st, s)
	renderProjectHostSheet(st, s)
	renderHubPairSheet(st, s)
	renderNewSandboxSheet(st, s)
	renderNewCaptainSheet(st, s)
	renderSnoozeSheet(st, s)
	renderNeedsYouSheet(st, s)
	renderCLIUpdateSheet(st, s)
	renderMobileVisualSheet(st, s)
	if st.VisualRuntime != nil {
		st.VisualRuntime.RenderLightbox()
	}
	renderIssueStateSheet(st, s)
	renderIssueFormSheet(st, s)
	renderThreadMenu(st, s)
	renderConfirmSheet(st)

	return root
}

func renderPushedThreadScreen(st *state.AppState, s *Shell) {
	titleFn := func() string {
		_ = s.track()
		_ = st.Track(state.DomainThreads)
		if s.ActiveThreadID != "" {
			if th, ok := chatThread(st, s.ActiveThreadID); ok {
				return threadDisplayTitle(*th)
			}
		}
		return "New thread"
	}

	navBar("mobile-pushed-header", titleFn, func() {
		backButton(st, s, "mobile-back-btn")
	}, func() {
		renderCaptainAccessButton(st, s)
		ui.Dynamic(func() {
			_ = s.track()
			_ = st.Track(state.DomainThreads, state.DomainData)
			p := theme.Current()
			hostName := st.HostDisplayName(s.DraftHostID)
			working := false
			if s.ActiveThreadID != "" {
				if th, ok := chatThread(st, s.ActiveThreadID); ok {
					hostName = st.HostDisplayName(th.HostID)
					working = th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != ""
				}
			}
			ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
				if working {
					theme.Dot(p.Accent)
				}
				if hostName != "" {
					Label(Meta, hostName, p.TextSecondary).Style(style.SingleLine(true), style.MaxWidth(navSideMax))
				}
			})
		})
		renderThreadMenuButton(st, s)
	})

	ui.Box().Key("mobile-pushed-body").
		Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).
		Children(func() {
			ui.DynamicOn(func() string {
				_ = s.track()
				return s.ActiveThreadID
			}, func(tid string) {
				renderChatView(st, s, tid, false)
			})
		})
}

func renderTopLevelShell(st *state.AppState, s *Shell) {
	tabTitles := []string{"Inbox", "Chat", "Agents", "Issues", "More"}
	titleFn := func() string {
		tab := s.activeTabSig.Get()
		if tab < 0 || tab >= len(tabTitles) {
			return tabTitles[TabInbox]
		}
		if tab == TabChat {
			_ = s.track()
			_ = st.Track(state.DomainThreads)
			if tid := s.chatTabThreadID(st); tid != "" {
				if th, ok := chatThread(st, tid); ok {
					return threadDisplayTitle(*th)
				}
			}
			return "New thread"
		}
		if ref := s.shownPage(); ref != (PageRef{}) {
			return s.pageTitle(st, ref)
		}
		return tabTitles[tab]
	}
	onPage := func() bool { return s.shownPage() != PageRef{} }

	// What the title and the trailing controls leave of the bar.
	bar, trailing := ui.Current().Size(), ui.NewSignal(float32(0))
	usageRoom := func() float32 {
		return bar.Get().Width - 2*(navPad+navGap) - navTextWidth(NavTitle, tabTitles[TabAgents]) - trailing.Get()
	}
	navBar("mobile-top-header", titleFn, func() {
		showNewBtn := func() bool {
			_ = s.track()
			_ = st.Track(state.DomainThreads)
			return s.activeTabSig.Get() == TabChat && s.chatTabThreadID(st) != ""
		}
		ui.Show(showNewBtn, func() {
			Button("mobile-chat-new-btn", ButtonSpec{
				Variant:     ButtonGhost,
				Compact:     true,
				Icon:        "square.and.pencil",
				Label:       "New",
				AccessLabel: "New thread",
			}).OnClick(func() {
				mygo.Haptics.Selection()
				s.LastThreadID = ""
				s.touch()
			})
		}, func() {
			ui.Show(onPage, func() { backButton(st, s, "mobile-page-back") }, func() {
				ui.Show(func() bool { return s.activeTabSig.Get() == TabAgents }, func() { renderUsageButton(st, usageRoom) }, func() {
					ui.Row().Key("mobile-header-logo").Style(style.Width(HitMin), style.Height(HitMin), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
						theme.AppLogo(24)
					})
				})
			})
		})
	}, func() {
		row := ui.Row().Key("mobile-top-trailing").Style(style.Align(style.Center)).Children(func() {
			renderCaptainAccessButton(st, s)
			renderMobileCLIUpdateIcon(st, s)
			// A page's title needs the room.
			ui.Show(func() bool { return !onPage() }, func() { renderHubStatusPill(st, s) })
			renderThreadMenuButton(st, s)
		})
		ui.Watch(func() float32 { return row.Size().Get().Width }, func(w, _ float32) { trailing.Set(w) })
	})

	ui.Box().Key("mobile-tab-content").
		Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).
		Children(func() {
			ui.DynamicOn(s.activeTabSig.Get, func(tab int) {
				switch tab {
				case TabChat:
					ui.DynamicOn(func() string {
						_ = s.track()
						_ = st.Track(state.DomainThreads)
						return s.chatTabThreadID(st)
					}, func(tid string) {
						renderChatView(st, s, tid, true)
					})
				case TabAgents:
					renderAgentsTab(st, s)
				case TabIssues:
					renderIssuesTab(st, s)
				case TabMore:
					renderMoreTab(st, s)
				default:
					renderInboxTab(st, s)
				}
			})
		})

	// A chat has the bar above its card.
	ui.Show(func() bool {
		_ = s.track()
		_ = st.Track(state.DomainThreads)
		return s.activeTabSig.Get() != TabChat || s.chatTabThreadID(st) == ""
	}, func() { needsYouBar(st, s) })
	tabBar(st, s)
}

// navSideMax caps the text in a nav bar slot, so a long hub or host name
// leaves room for the title.
const navSideMax float32 = 116

// navPad is at the ends of a nav bar and navGap between its slots.
const navPad, navGap float32 = 6, 8

func navTextWidth(s TextStyle, text string) float32 {
	spec := typeScale[s]
	return ui.ShapeText(text, style.Of(style.FontSize(spec.Size), style.FontWeight(style.Weight(spec.Weight))), 0).Width
}

// navBar builds the bar at the top of a screen: the screen surface, a
// single-line title between the leading and trailing slots, and one hairline
// toward the content. A title that fits is centered on the screen; a longer
// one takes the room between the slots.
func navBar(key string, title func() string, leading, trailing func()) {
	c := ui.Current()
	ui.Column().Key(key).Style(style.Width(style.Fill), style.Background(func() style.Color { return theme.Current().Panel }), style.NoShrink(true)).Role(ui.RoleGroup).Children(func() {
		var left, right, lead, trail ui.Element
		sideMin := func() float32 {
			titleW := navTextWidth(NavTitle, title())
			barW := c.Size().Get().Width
			side := max(lead.Size().Get().Width, trail.Size().Get().Width)
			if side > 0 && 2*(side+navPad+navGap)+titleW <= barW {
				return side
			}
			return 0
		}
		ui.Row().Style(style.Width(style.Fill), style.Height(NavBarHeight), style.Align(style.Center), style.Padding(0, navPad), style.Gap(navGap)).Children(func() {
			left = ui.Row().Style(style.NoShrink(true), style.MinWidth(sideMin)).Children(func() {
				lead = ui.Row().Style(style.Align(style.Center)).Children(leading)
			})
			LabelBind(NavTitle, title, style.Color{}).
				Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.TextAlign(style.Center), style.SingleLine(true)).
				Role(ui.RoleHeading).
				Level(1)
			right = ui.Row().Style(style.NoShrink(true), style.Justify(style.End), style.MinWidth(sideMin)).Children(func() {
				trail = ui.Row().Style(style.Align(style.Center)).Children(trailing)
			})
		})
		_ = left
		_ = right
		theme.Divider()
	})
}

// navIconButton builds a ghost icon button for a nav bar: a 36-point face in
// a 44-point hit area. content draws the icon at IconNav.
func navIconButton(key, label string, content func()) ui.Element {
	return button(key, ButtonSpec{Variant: ButtonGhost, Compact: true, AccessLabel: label}, true, func(style.Color) { content() })
}

func renderMobileCLIUpdateIcon(st *state.AppState, s *Shell) {
	if st == nil {
		return
	}
	ui.Dynamic(func() {
		_ = st.Track(state.DomainData, state.DomainModal)
		p := theme.Current()
		undismissed := st.UndismissedCLIUpdates()
		anyBusy := st.HasBusyCLIUpdate()
		if len(undismissed) == 0 && !anyBusy {
			return
		}
		items := undismissed
		if len(items) == 0 {
			items = st.OutdatedCLIUpdates()
		}
		lines := make([]string, 0, len(items))
		for _, u := range items {
			hostName := nonEmpty(u.HostName, st.HostDisplayName(u.HostID))
			lines = append(lines, fmt.Sprintf("%s · %s · %s", theme.LabName(u.Provider), formatCLIVersionDiff(u.Installed, u.Latest), hostName))
		}
		desc := "CLI updates available"
		if len(lines) > 0 {
			desc += "\n" + strings.Join(lines, "\n")
		}

		navIconButton("mobile-cli-update-icon", "CLI updates icon", func() {
			if anyBusy {
				theme.Spinner(16, p.Accent)
				return
			}
			ui.Box().Style(style.Width(IconNav), style.Height(IconNav)).Draw(func(pt *ui.Painter, r ui.Rect) {
				cur := theme.Current()
				var path ui.Path
				cx, cy := r.X+r.W/2, r.Y+r.H/2
				path.MoveTo(cx, cy-6).LineTo(cx, cy+5)
				path.MoveTo(cx-4.5, cy+0.5).LineTo(cx, cy+5).LineTo(cx+4.5, cy+0.5)
				path.Join(ui.RoundJoin).Cap(ui.RoundCap)
				pt.StrokePath(&path, 1.7, cur.TextSecondary)
			})
			ui.Box().Key("mobile-cli-update-dot").
				Style(
					style.Position(style.Absolute),
					style.Top(6),
					style.Right(6),
					style.Width(7),
					style.Height(7),
					style.Radius(3.5),
					style.Background(func() style.Color { return theme.Current().Accent }),
					style.BorderWidth(1.5),
					style.BorderColor(func() style.Color { return theme.Current().Panel }),
				).
				PassThrough(true)
		}).
			Description(desc).
			Tooltip(desc).
			OnClick(func() {
				mygo.Haptics.Selection()
				st.ShowCLIUpdatePopup = true
				s.CLIUpdateSheetOpen = true
				s.cliUpdateSheetSig.Set(true)
				s.touch()
				st.Touch(state.DomainModal)
			})
	})
}

// renderHubStatusPill builds the hub status in the nav bar: a state dot and
// the hub name, with no outline and no fill.
func renderHubStatusPill(st *state.AppState, s *Shell) {
	labelFn := func() string {
		_ = st.Track(state.DomainConnection, state.DomainData)
		return st.ActiveHubLabel()
	}
	pill := ui.Row().Key("mobile-hub-pill").
		Style(style.MinHeight(HitMin), style.MinWidth(HitMin), style.Padding(0, 10), style.Gap(6), style.Align(style.Center), style.Justify(style.End), style.Radius(RadiusChip)).
		Role(ui.RoleButton).
		Label(func() string { return "Hub " + labelFn() }).
		OnClick(func() {
			mygo.Haptics.Selection()
			s.OpenMachines()
		})
	PressFill(pill, theme.Palette{}).Children(func() {
		ui.Box().Style(
			style.Width(8),
			style.Height(8),
			style.Radius(4),
			style.Background(func() style.Color {
				_ = st.Track(state.DomainConnection)
				switch st.Connection {
				case state.ConnReconnecting:
					return style.Palette.Warning
				case state.ConnDisconnected:
					return style.Palette.Danger
				default:
					return style.Palette.Success
				}
			}),
			style.NoShrink(true),
		)
		LabelBind(Meta, labelFn, style.Color{}).Style(
			style.TextColor(func() style.Color { return theme.Current().TextSecondary }),
			style.SingleLine(true),
			style.MaxWidth(navSideMax),
		)
	})
}

// tabItem is one destination of the tab bar.
type tabItem struct {
	label string
	badge string
	tone  theme.Tone // of the badge: amber for "needs you", neutral for other counts
	icon  func(pt *ui.Painter, r ui.Rect, color style.Color)
}

const (
	// keyboardInset tells a keyboard from the system's bars in the bottom
	// inset: the bars are far less tall.
	keyboardInset float32 = 120
	// badgeTextSize is the one text under Caption: a tab bar count.
	badgeTextSize float32 = 11
)

// tabBar builds the bar of destinations at the bottom of the top-level
// screens: the screen surface under one hairline, a 24-point icon over a
// caption each. The active tab has an accent icon and a Text label.
func tabBar(st *state.AppState, s *Shell) {
	c := ui.Current()
	theme.Divider()
	safe := c.SafeArea()
	// Down to the screen's edge, under the system's bar: the window's root
	// keeps its content above it.
	bar := ui.Row().
		Style(style.Dynamic(func() style.Attr {
			bottom := safe.Get().Bottom
			return style.Of(
				style.Width(style.Fill),
				style.Background(theme.Current().Panel),
				style.Padding(0, 0, bottom, 0),
				style.Margin(0, 0, -bottom, 0),
				style.NoShrink(true),
			)
		})).
		Role(ui.RoleTabList).
		Hidden(func() bool { return safe.Get().Bottom > keyboardInset })

	defs := tabItems(st)
	bar.Children(func() {
		for i, it := range defs {
			idx := i
			on := func() bool { return s.activeTabSig.Get() == idx }
			badgeFn := func() string {
				_ = st.Track(state.DomainThreads, state.DomainData)
				return tabBadgeCount(st, idx)
			}
			item := ui.Column().Key(idx).
				Style(style.Grow(1), style.Basis(0), style.Height(TabBarHeight), style.Align(style.Center), style.Justify(style.Center), style.Gap(3)).
				Role(ui.RoleTab).
				Label(it.label).
				Checked(on).
				OnClick(func() {
					if s.activeTabSig.Peek() != idx || s.pageSig.Peek() != (PageRef{}) {
						mygo.Haptics.Selection()
						s.openTab(idx)
					}
				})
			item.Children(func() {
				iconBox := ui.Box().Style(style.Width(IconTab), style.Height(IconTab)).
					Draw(func(pt *ui.Painter, r ui.Rect) {
						p := theme.Current()
						col := p.TextMuted
						if s.activeTabSig.Peek() == idx {
							col = p.Accent
						}
						it.icon(pt, r, col)
					})
				ui.Effect(func() {
					on()
					_ = st.Track(state.DomainTheme)
					iconBox.Repaint()
				})
				iconBox.Children(func() {
					ui.DynamicOn(badgeFn, func(badge string) {
						if badge != "" {
							tabBadge(it.tone, badge)
						}
					})
				})
				Label(Caption, it.label, style.Color{}).Style(
					style.TextColor(func() style.Color {
						if on() {
							return style.Palette.Text
						}
						return style.Palette.TextMuted
					}),
					style.NoWrap(true),
				)
			})
		}
	})
}

// tabBadge builds the count on a tab icon: an opaque tonal fill, ringed in
// the bar's surface so it reads over the icon's strokes.
func tabBadge(tone theme.Tone, badge string) {
	ui.Row().
		Style(
			style.Position(style.Absolute),
			style.Top(-6),
			style.Left(IconTab-10),
			style.Height(18),
			style.MinWidth(18),
			style.Padding(0, 4),
			style.Align(style.Center),
			style.Justify(style.Center),
			style.Radius(9),
			style.Background(func() style.Color {
				cur := theme.Current()
				if tone != theme.ToneNeutral {
					return theme.Over(cur.Tone(tone).Solid.Alpha(0.2), cur.Panel)
				}
				return theme.Over(cur.SurfacePressed, cur.Panel)
			}),
			style.BorderWidth(1.5),
			style.BorderColor(func() style.Color { return theme.Current().Panel }),
		).
		PassThrough(true).
		Children(func() {
			theme.Tabular(Caption.Apply(ui.Text(badge))).Style(
				style.FontSize(badgeTextSize),
				style.LetterSpacing(0),
				style.TextColor(func() style.Color {
					cur := theme.Current()
					if tone != theme.ToneNeutral {
						return cur.Tone(tone).Ink
					}
					return cur.TextSecondary
				}),
				style.NoWrap(true),
			)
		})
}

func tabBadgeCount(st *state.AppState, idx int) string {
	if st == nil {
		return ""
	}
	switch idx {
	case TabInbox:
		attnCount := len(st.AttentionThreads())
		if attnCount > 0 {
			return fmt.Sprintf("%d", attnCount)
		}
	case TabAgents:
		activeAgents := 0
		for _, th := range st.Threads {
			if !th.Archived && th.AtWork() {
				activeAgents++
			}
		}
		if activeAgents > 0 {
			return fmt.Sprintf("%d", activeAgents)
		}
	}
	return ""
}

func tabItems(st *state.AppState) []tabItem {
	attnCount := len(st.AttentionThreads())
	inboxBadge := ""
	if attnCount > 0 {
		inboxBadge = fmt.Sprintf("%d", attnCount)
	}

	activeAgents := 0
	for _, th := range st.Threads {
		if !th.Archived && th.AtWork() {
			activeAgents++
		}
	}
	agentsBadge := ""
	if activeAgents > 0 {
		agentsBadge = fmt.Sprintf("%d", activeAgents)
	}

	return []tabItem{
		{
			label: "Inbox",
			badge: inboxBadge,
			tone:  theme.ToneWarning,
			icon: strokeIcon(func(path *ui.Path, r ui.Rect) {
				// Inbox tray outline
				path.MoveTo(r.X+3, r.Y+6).LineTo(r.X+21, r.Y+6).
					LineTo(r.X+21, r.Y+18).LineTo(r.X+3, r.Y+18).Close()
				path.MoveTo(r.X+3, r.Y+13).LineTo(r.X+8, r.Y+13).
					LineTo(r.X+10, r.Y+15.5).LineTo(r.X+14, r.Y+15.5).
					LineTo(r.X+16, r.Y+13).LineTo(r.X+21, r.Y+13)
			}),
		},
		{
			label: "Chat",
			icon: strokeIcon(func(path *ui.Path, r ui.Rect) {
				// Speech bubble
				path.MoveTo(r.X+4, r.Y+5).LineTo(r.X+20, r.Y+5).
					LineTo(r.X+20, r.Y+16).LineTo(r.X+10, r.Y+16).
					LineTo(r.X+5, r.Y+20).LineTo(r.X+5, r.Y+16).
					LineTo(r.X+4, r.Y+16).Close()
			}),
		},
		{
			label: "Agents",
			badge: agentsBadge,
			icon: strokeIcon(func(path *ui.Path, r ui.Rect) {
				// Four-point spark / agent emblem
				path.MoveTo(r.X+12, r.Y+3).
					LineTo(r.X+14.5, r.Y+9.5).
					LineTo(r.X+21, r.Y+12).
					LineTo(r.X+14.5, r.Y+14.5).
					LineTo(r.X+12, r.Y+21).
					LineTo(r.X+9.5, r.Y+14.5).
					LineTo(r.X+3, r.Y+12).
					LineTo(r.X+9.5, r.Y+9.5).Close()
			}),
		},
		{
			label: "Issues",
			icon: strokeIcon(func(path *ui.Path, r ui.Rect) {
				// A list with its marks
				for _, y := range []float32{6, 12, 18} {
					path.MoveTo(r.X+4, r.Y+y).LineTo(r.X+5, r.Y+y)
					path.MoveTo(r.X+10, r.Y+y).LineTo(r.X+20, r.Y+y)
				}
			}),
		},
		{
			label: "More",
			icon: strokeIcon(func(path *ui.Path, r ui.Rect) {
				for _, x := range []float32{5, 12, 19} {
					path.Circle(r.X+x, r.Y+12, 1.4)
				}
			}),
		},
	}
}

func strokeIcon(build func(path *ui.Path, r ui.Rect)) func(pt *ui.Painter, r ui.Rect, color style.Color) {
	return func(pt *ui.Painter, r ui.Rect, color style.Color) {
		var path ui.Path
		build(&path, r)
		path.Join(ui.RoundJoin).Cap(ui.RoundCap)
		pt.StrokePath(&path, 1.7, color)
	}
}

func renderOnboarding(st *state.AppState, s *Shell) {
	ui.Watch(func() uint64 {
		return st.Track(state.DomainConnection)
	}, func(_, _ uint64) {
		if st == nil || st.Hubs == nil {
			return
		}
		if !s.HubsFetched {
			s.HubsFetched = true
			st.RefreshHubs()
		}
		if !s.HubDiscoverFetched && !s.HubDiscoverBusy {
			startMobileHubDiscovery(st, s)
		}
	})

	const logo = 56
	ui.Box().Key("mobile-onboarding-wrap").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.ScrollView().Key("mobile-onboarding-scroll").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Column().
				Style(style.Width(style.Fill), style.Align(style.Center), style.Padding(32, ScreenMargin, 32, ScreenMargin)).
				Children(func() {
					ui.Column().
						Style(style.Width(style.Fill), style.MaxWidth(440), style.Gap(GroupGap)).
						Children(func() {
							ui.Column().Style(style.Width(style.Fill), style.Padding(0, 4)).Children(func() {
								ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Margin(0, 0, 12, 0), style.Gap(8)).Children(func() {
									theme.AppLogo(logo).Style(style.NoShrink(true))
									theme.Wave("mobile-connect-wave", nil, nil).Style(style.Height(72), style.Grow(1), style.MinWidth(0))
								})
								Label(LargeTitle, "Connect to Glitched Nova", style.Color{}).
									Role(ui.RoleHeading).
									Level(1)
								Label(Body, "Pair with your remote VPS or Mac hub to run agents from your phone.", style.Color{}).
									Style(style.LineHeight(1.4), style.Margin(8, 0, 0, 0))
							})

							renderDiscoveredHubsSection(st, s, "onboard", false)
							renderHubConnectForm(st, s, "onboard", false)

							ui.Dynamic(func() {
								_ = st.Track(state.DomainConnection, state.DomainData)
								if len(st.SavedHubs) == 0 {
									return
								}
								ui.Column().Style(style.Width(style.Fill), style.Margin(8, 0, 0, 0)).Children(func() {
									SectionLabel(theme.SectionLabelSpec{Title: "Saved hubs"})
									Group(func() {
										for _, h := range st.SavedHubs {
											hub := h
											GroupRow("onboard-saved-"+hub.ID, GroupRowSpec{
												Title:    nonEmpty(hub.Name, hub.ID),
												Subtitle: nonEmpty(hub.Address, hub.Hostname),
												Chevron:  true,
											}).OnClick(func() {
												switchHub(st, s, hub.ID)
											})
										}
									})
								})
							})
						})
				})
		})
	})
}

func renderHubConnectForm(st *state.AppState, s *Shell, prefix string, inSheet bool) {
	ui.Column().Key(prefix+"-hub-form").Style(style.Width(style.Fill), style.Gap(16)).Children(func() {
		ui.DynamicOn(func() int {
			_ = s.track()
			return s.HubConnectMode
		}, func(mode int) {
			renderSegmentedControl(prefix+"-mode", mode, []string{"Pair with code", "URL + Token"}, func(idx int) {
				s.HubConnectMode = idx
				s.touch()
			})
		})

		Field(prefix+"-url", s.hubURLSig, FieldSpec{Label: "Hub URL"}).
			Placeholder("praetor or https://host.ts.net:3773").
			Keyboard(ui.KeyboardURL).
			Capitalize(ui.CapitalizeNone).
			Autocorrect(false)

		ui.Show(func() bool {
			_ = s.track()
			return s.HubConnectMode == 0
		}, func() {
			Field(prefix+"-code", s.hubCodeSig, FieldSpec{Label: "Pairing code"}).
				Placeholder("NOVA-XXXX-XXXX").
				Capitalize(ui.CapitalizeCharacters).
				Autocorrect(false)
		}, func() {
			Field(prefix+"-token", s.hubTokenSig, FieldSpec{Label: "Access token", Trailing: func() {
				ui.DynamicOn(func() bool {
					_ = s.track()
					return s.HubTokenRevealed
				}, func(revealed bool) {
					toggleLbl := "Show"
					if revealed {
						toggleLbl = "Hide"
					}
					Button(prefix+"-token-toggle", ButtonSpec{
						Variant:     ButtonGhost,
						Compact:     true,
						Label:       toggleLbl,
						AccessLabel: toggleLbl + " token",
					}).OnClick(func() {
						s.HubTokenRevealed = !s.HubTokenRevealed
						s.touch()
					})
				})
			}}).
				Placeholder("Bearer token").
				Capitalize(ui.CapitalizeNone).
				Autocorrect(false).
				Password(func() bool {
					_ = s.track()
					return !s.HubTokenRevealed
				})
		})

		Field(prefix+"-name", s.hubNameSig, FieldSpec{Label: "Hub name (optional)"}).
			Placeholder("Production VPS").
			Label("Hub name")

		ui.Dynamic(func() {
			_ = s.track()
			if s.HubStatusMsg == "" {
				return
			}
			tone := theme.ToneSuccess
			if s.HubStatusIsErr {
				tone = theme.ToneDanger
			}
			Notice(tone, s.HubStatusMsg)
		})

		ui.DynamicOn(func() bool {
			_ = s.track()
			return s.HubConnectBusy
		}, func(busy bool) {
			btnLabel := "Connect"
			if busy {
				btnLabel = "Connecting…"
			}
			Button(prefix+"-connect-btn", ButtonSpec{
				Variant:  ButtonPrimary,
				Label:    btnLabel,
				Loading:  busy,
				Disabled: busy,
			}).
				Style(style.Width(style.Fill), style.Margin(4, 0, 0, 0)).
				OnClick(func() {
					submitHubConnect(st, s, inSheet)
				})
		})
	})
}

func submitHubConnect(st *state.AppState, s *Shell, closeSheet bool) {
	if s.HubConnectBusy || st == nil {
		return
	}
	if st.Hubs == nil {
		s.HubStatusMsg = "Hub controller unavailable."
		s.HubStatusIsErr = true
		s.touch()
		return
	}
	addr := strings.TrimSpace(s.HubURL)
	if addr == "" {
		s.HubStatusMsg = "Enter a hub URL to connect."
		s.HubStatusIsErr = true
		s.touch()
		return
	}
	params := state.HubConnectParams{
		Name:     strings.TrimSpace(s.HubName),
		Address:  addr,
		Activate: true,
	}
	if s.HubConnectMode == 0 {
		code := strings.TrimSpace(s.HubPairingCode)
		if code == "" {
			s.HubStatusMsg = "Enter your NOVA-XXXX-XXXX pairing code."
			s.HubStatusIsErr = true
			s.touch()
			return
		}
		params.PairingCode = code
	} else {
		params.Token = strings.TrimSpace(s.HubToken)
		params.TokenHeader = strings.TrimSpace(s.HubTokenHeader)
	}

	s.HubConnectBusy = true
	st.HubSwitching = true
	s.HubStatusMsg = ""
	s.HubStatusIsErr = false
	s.touch()
	st.Touch(state.DomainConnection)

	var added state.HubProfileView
	runHub(st, func(ctx context.Context) error {
		var err error
		added, err = st.Hubs.AddAndConnectHub(ctx, params)
		return err
	}, func(err error) {
		s.HubConnectBusy = false
		st.HubSwitching = false
		if err != nil {
			s.HubStatusMsg = err.Error()
			s.HubStatusIsErr = true
			mygo.Haptics.Error()
			s.touch()
			st.Touch(state.DomainConnection)
			return
		}
		mygo.Haptics.Success()
		if added.Kind == "" {
			added.Kind = "remote"
		}
		if added.Address == "" {
			added.Address = params.Address
		}
		added.Active = true
		st.ActiveHub = added
		st.Connection = state.ConnConnected
		st.ConnectionError = ""
		s.HubURL = ""
		s.HubPairingCode = ""
		s.HubToken = ""
		s.HubTokenHeader = ""
		s.HubName = ""
		s.HubStatusMsg = ""
		s.HubStatusIsErr = false
		if closeSheet {
			s.HubPairSheetOpen = false
			s.hubPairSheetSig.Set(false)
		}
		s.MachinesFetched = false
		s.HydrateCachedProviders(st)
		st.RefreshHubs()
		refreshAll(st, s)
		s.touch()
		st.Touch(state.DomainConnection, state.DomainData)
	})
}

func switchHub(st *state.AppState, s *Shell, hubID string) {
	if st == nil || st.Hubs == nil || st.HubSwitching || hubID == "" {
		return
	}
	st.HubSwitching = true
	s.HubStatusMsg = ""
	s.HubStatusIsErr = false
	s.touch()
	st.Touch(state.DomainConnection)
	runHub(st, func(ctx context.Context) error {
		return st.Hubs.SwitchHub(ctx, hubID)
	}, func(err error) {
		st.HubSwitching = false
		if err != nil {
			s.HubStatusMsg = err.Error()
			s.HubStatusIsErr = true
			st.PushToast(state.ToastError, "Switch failed", err.Error())
			mygo.Haptics.Error()
			s.touch()
			st.Touch(state.DomainConnection, state.DomainToasts)
			return
		}
		mygo.Haptics.Success()
		st.Connection = state.ConnConnected
		for i := range st.SavedHubs {
			st.SavedHubs[i].Active = st.SavedHubs[i].ID == hubID
			if st.SavedHubs[i].Active {
				st.ActiveHub = st.SavedHubs[i]
			}
		}
		s.ActiveThreadID = ""
		s.ComposingNew = false
		s.LastThreadID = ""
		s.MachinesFetched = false
		s.MessagesLoaded = make(map[string]bool)
		s.CacheMessagesLoaded = make(map[string]bool)
		s.HubCacheChecked = make(map[string]bool)
		s.HubCacheLoading = make(map[string]bool)
		s.messagesError = make(map[string]string)
		s.messagesCopy = make(map[string]bool)
		s.MessagesRetryAfter = make(map[string]time.Time)
		s.MessagesFailures = make(map[string]int)
		s.PromptSuggestionLoaded = make(map[string]bool)
		s.PromptSuggestionLoading = make(map[string]bool)
		s.resetProjectSheetCache()
		s.HydrateCachedProviders(st)
		st.RefreshHubs()
		refreshAll(st, s)
		s.touch()
		st.Touch(state.DomainConnection, state.DomainData, state.DomainNav)
	})
}

// renderSegmentedControl builds the neutral Segmented from plain labels.
func renderSegmentedControl(key string, selected int, labels []string, onSelect func(int)) {
	segments := make([]Segment, len(labels))
	for i, lbl := range labels {
		segments[i].Label = lbl
	}
	Segmented(key, selected, segments, onSelect)
}

func (s *Shell) clarifyOtherPtr(key string) *string {
	if p, ok := s.ClarifyOther[key]; ok && p != nil {
		return p
	}
	v := ""
	s.ClarifyOther[key] = &v
	return &v
}

func (s *Shell) clarifyOtherSig(key string) *ui.Signal[string] {
	s.ensureMaps()
	if sig, ok := s.clarifyOtherSigs[key]; ok && sig != nil {
		return sig
	}
	ptr := s.clarifyOtherPtr(key)
	sig := ui.NewSignal(*ptr)
	s.clarifyOtherSigs[key] = sig
	return sig
}

func (s *Shell) envDraftPtr(key, defaultVal string) *string {
	if p, ok := s.EnvDrafts[key]; ok && p != nil {
		return p
	}
	v := defaultVal
	s.EnvDrafts[key] = &v
	return &v
}

func (s *Shell) envDraftSig(key, defaultVal string) *ui.Signal[string] {
	s.ensureMaps()
	if sig, ok := s.envDraftSigs[key]; ok && sig != nil {
		return sig
	}
	ptr := s.envDraftPtr(key, defaultVal)
	sig := ui.NewSignal(*ptr)
	s.envDraftSigs[key] = sig
	return sig
}

// toastPlace says where a toast floats: above the tab bar, clear of the
// floating button on the inbox. On a chat screen the composer is there, so
// the toast floats under the nav bar instead.
func (s *Shell) toastPlace() (top bool, offset float32) {
	switch {
	case s.ActiveThreadID != "" || s.ComposingNew || s.ActiveTab == TabChat || s.issues != nil && s.issues.open.Peek() != "":
		return true, NavBarHeight + 8
	case s.ActiveTab == TabInbox || s.ActiveTab == TabIssues:
		return false, TabBarHeight + ScreenMargin + FloatingButtonSize + 12
	}
	return false, TabBarHeight + 12
}

// renderMobileToast builds the latest toast as a Popover pill, offset points
// from the top or the bottom of the screen.
func renderMobileToast(st *state.AppState, s *Shell) {
	c := ui.Current()
	stopTimer := func() {}
	ui.OnCleanup(func() { stopTimer() })

	ui.Watch(func() string {
		_ = st.Track(state.DomainToasts)
		if len(st.Toasts) == 0 {
			return ""
		}
		latest := st.Toasts[len(st.Toasts)-1]
		return latest.ID
	}, func(_, _ string) {
		stopTimer()
		stopTimer = func() {}
		if len(st.Toasts) == 0 {
			return
		}
		latest := st.Toasts[len(st.Toasts)-1]
		if !latest.ExpiresAt.IsZero() {
			if rem := latest.ExpiresAt.Sub(c.Now()); rem > 0 {
				stopTimer = c.After(rem, func() {
					st.PruneExpiredToasts(c.Now())
					st.Touch(state.DomainToasts)
				})
			} else {
				st.PruneExpiredToasts(c.Now())
				st.Touch(state.DomainToasts)
			}
		}
	})

	// Keep the pass-through toast slot mounted even when empty so enter and
	// exit animations play cleanly for the first and last toast.
	slot := ui.Column().Key("mobile-toast-slot").
		Style(style.Dynamic(func() style.Attr {
			_ = s.track()
			_ = st.Track(state.DomainConnection, state.DomainNav)
			top, offset := false, float32(12)
			if st.IsRemoteHub() || st.Connection == state.ConnConnected {
				top, offset = s.toastPlace()
				if !top && len(attentionThreads(st)) > 0 {
					offset += needsYouBarHeight
				}
			}
			attrs := []style.Attr{
				style.Position(style.Absolute),
				style.Left(ScreenMargin),
				style.Right(ScreenMargin),
				style.Align(style.Center),
			}
			if top {
				attrs = append(attrs, style.Top(offset))
			} else {
				attrs = append(attrs, style.Bottom(offset))
			}
			return style.Of(attrs...)
		})).
		PassThrough(true)
	type toastRenderKey struct {
		id  string
		pal theme.Palette
	}
	slot.Children(func() {
		ui.DynamicOn(func() toastRenderKey {
			_ = st.Track(state.DomainToasts)
			if len(st.Toasts) == 0 {
				return toastRenderKey{}
			}
			return toastRenderKey{
				id:  st.Toasts[len(st.Toasts)-1].ID,
				pal: theme.Current(),
			}
		}, func(k toastRenderKey) {
			if k.id == "" || len(st.Toasts) == 0 {
				return
			}
			p := k.pal
			latest := st.Toasts[len(st.Toasts)-1]
			tone := theme.ToneAccent
			switch latest.Kind {
			case state.ToastSuccess:
				tone = theme.ToneSuccess
			case state.ToastWarning:
				tone = theme.ToneWarning
			case state.ToastError:
				tone = theme.ToneDanger
			}
			top := false
			if st.IsRemoteHub() || st.Connection == state.ConnConnected {
				top, _ = s.toastPlace()
			}
			from := float32(16)
			if top {
				from = -from
			}
			toast := ui.Row().Key("mobile-toast-"+latest.ID).
				Style(style.MinHeight(HitMin), style.Padding(10, 20, 10, 16), style.Gap(10), style.Align(style.Center)).
				OnClick(func() {
					st.DismissToast(latest.ID)
				})
			theme.PopoverSurface(toast, p).Style(style.Radius(HitMin / 2))
			if !theme.ReduceMotion() {
				toast.Style(
					ui.Animate(&ui.Transition{
						Colors:       true,
						Opacity:      true,
						Pose:         true,
						Shadow:       true,
						Animation:    ui.Animation{Duration: theme.MotionSlow, Ease: theme.EaseOut},
						ExitDuration: theme.MotionBase,
						ExitEase:     theme.Ease,
					}),
					style.Enter(style.Y(from), style.Scale(0.95), style.Opacity(0)),
					style.Exit(style.Y(from), style.Scale(0.96), style.Opacity(0)),
				)
			}
			toast.Children(func() {
				theme.Dot(p.Tone(tone).Solid)
				ui.Column().Style(style.Shrink(1), style.MinWidth(0), style.Gap(1)).Children(func() {
					if latest.Title != "" {
						Label(Body, latest.Title, p.Text).Style(style.MaxLines(1))
					}
					if latest.Body != "" {
						Label(Meta, latest.Body, p.TextSecondary).Style(style.MaxLines(2))
					}
				})
				if latest.ActionLabel != "" && latest.OnAction != nil {
					Button("mobile-toast-action", ButtonSpec{Variant: ButtonTonal, Compact: true, Label: latest.ActionLabel}).OnClick(func() {
						st.DismissToast(latest.ID)
						latest.OnAction()
					})
				}
			})
		})
	})
}

func (s *Shell) anySheetOpen() bool {
	return s.ModelSheetOpen || s.AccessSheetOpen || s.TodoSheetOpen || s.ProjectSheetOpen ||
		s.HubPairSheetOpen || s.NewSandboxSheetOpen || s.NewCaptainSheetOpen ||
		s.SnoozeSheetOpen || s.NeedsYouSheetOpen || s.CLIUpdateSheetOpen || s.VisualSheetOpen ||
		s.threadMenu != nil && s.threadMenu.open.Peek() ||
		s.issues != nil && (s.issues.stateSheet.Peek() || s.issues.formSheet.Peek())
}

func (s *Shell) ensureMarkdownLinks(st *state.AppState) {
	c := ui.Current()
	if s == nil || st == nil {
		return
	}
	if s.markdownBoundState == st && s.MarkdownOpts.CodeLink != nil && s.MarkdownOpts.OnLink != nil && s.MarkdownOpts.InlineLink != nil {
		return
	}
	s.markdownBoundState = st
	st.OnOpenWorkspaceFile = func(threadID, path string, line int) string {
		s.openFile(st, threadID, path, line)
		return ""
	}
	s.MarkdownOpts.WrapCode = true
	s.MarkdownOpts.InlineLink = s.inlineReplyActions(st)
	s.MarkdownOpts.CodeLink = func(code string) (string, bool) {
		if ref, ok := state.ParseThreadLink(code); ok {
			return "thread:" + ref, true
		}
		if id, ok := st.ResolveKnownThreadRef(code); ok {
			return "thread:" + id, true
		}
		if state.LooksLikeFilePath(code) && s.filesThread(st) != "" {
			return "file:" + code, true
		}
		return "", false
	}
	s.MarkdownOpts.OnLink = func(dest string) {
		if ref, ok := state.ParseThreadLink(dest); ok {
			targetID := ref
			if resolved, found := st.ResolveThreadRef(ref); found {
				targetID = resolved
			}
			mygo.Haptics.Selection()
			s.openThread(st, targetID)
			return
		}
		if s.openFileLink(st, dest) {
			return
		}
		if state.IsWebLink(dest) {
			c.OpenURL(dest)
		}
	}
}

// OnScreenThreadID returns the thread whose chat is on the screen, or "".
func (s *Shell) OnScreenThreadID(st *state.AppState) string { return s.currentChatThreadID(st) }

func (s *Shell) openThread(st *state.AppState, threadID string) {
	if threadID == s.ActiveThreadID && s.ChatScroll != nil {
		// Shown already, as when its notification is tapped: a chat opens at
		// its newest message.
		s.ChatScroll.ScrollTo(0, math.MaxFloat32)
	}
	if s.currentChatThreadID(st) == "" {
		picks := s.picks()
		s.replaced = &picks
	}
	s.ActiveThreadID = threadID
	s.LastThreadID = threadID
	s.ComposingNew = false
	s.takeSettings(st, threadID)
	ensureThreadMessages(st, s, threadID, false)
	s.touch()
}

// takeSettings gives the composer the settings of a chat.
func (s *Shell) takeSettings(st *state.AppState, threadID string) {
	s.DraftSettingsOf = threadID
	if th, ok := chatThread(st, threadID); ok {
		if th.ProviderID != "" {
			s.DraftProviderID, s.DraftModelID = th.ProviderID, ""
		}
		if th.ModelID != "" {
			s.DraftModelID = th.ModelID
		}
		if th.Effort != "" {
			s.DraftEffort = th.Effort
		}
		s.DraftSpeed = th.Speed
		if th.Kind == protocol.ThreadKindCaptain {
			// The next new chat doesn't start with a Captain's access.
		} else if th.PermissionMode != "" && th.PermissionMode != protocol.PermissionPlan {
			s.DraftPermission = th.PermissionMode
		} else if th.PermissionMode == protocol.PermissionPlan {
			s.DraftPermission = protocol.PermissionSupervised
		}
		if th.HostID != "" {
			s.DraftHostID = th.HostID
		}
		if th.ProjectID != "" {
			s.DraftProjectID = th.ProjectID
		}
	}
}

func (s *Shell) startNewThread(st *state.AppState) {
	s.ActiveThreadID = ""
	s.ComposingNew = true
	s.forgetPicks()
	s.touch()
}

func (s *Shell) chatTabThreadID(st *state.AppState) string {
	if s.LastThreadID != "" {
		if _, ok := chatThread(st, s.LastThreadID); ok {
			return s.LastThreadID
		}
	}
	return ""
}

// refreshAll refreshes threads, projects, captains, providers, hosts, sandboxes,
// and saved hubs from the active backend, clearing s.Refreshing on completion.
func refreshAll(st *state.AppState, s *Shell) {
	if st == nil || st.Backend == nil {
		if s != nil && s.Refreshing != nil {
			s.Refreshing.Set(false)
		}
		return
	}
	var (
		threadsRes  protocol.ThreadListResult
		projectsRes protocol.ProjectListResult
		captainsRes protocol.CaptainListResult
		provRes     protocol.ProviderListResult
		hostsRes    protocol.HostListResult
		sbProvRes   protocol.SandboxProvidersResult
		sbListRes   protocol.SandboxListResult

		gotThreads, gotProjects, gotCaptains, gotProv, gotHosts, gotSBProv, gotSBList bool
	)
	cachePath := ""
	if s != nil {
		cachePath = s.ProviderCachePath()
	}
	hubKey := mobileHubCacheKey(st)
	runBackend(st, func(ctx context.Context) error {
		if r, err := st.Backend.ListThreads(ctx, protocol.ThreadListParams{IncludeSubagent: true}); err == nil {
			threadsRes, gotThreads = r, true
		}
		if r, err := st.Backend.ListProjects(ctx, protocol.ProjectListParams{}); err == nil {
			projectsRes, gotProjects = r, true
		}
		if r, err := st.Backend.ListCaptains(ctx); err == nil {
			captainsRes, gotCaptains = r, true
		}
		if r, err := st.Backend.ListProviders(ctx); err == nil {
			provRes, gotProv = r, true
			if cachePath != "" && len(r.Providers) > 0 {
				_ = client.SaveProviderCache(cachePath, hubKey, r.Providers)
			}
		}
		if err := st.Backend.Call(ctx, protocol.MethodHostList, protocol.HostListParams{IncludeDisabled: true}, &hostsRes); err == nil {
			gotHosts = true
		}
		if err := st.Backend.Call(ctx, protocol.MethodSandboxProviders, nil, &sbProvRes); err == nil {
			gotSBProv = true
		}
		if err := st.Backend.Call(ctx, protocol.MethodSandboxList, protocol.SandboxListParams{Refresh: true}, &sbListRes); err == nil {
			gotSBList = true
		}
		return nil
	}, func(_ error) {
		if gotThreads {
			st.Threads = threadsRes.Threads
			st.SyncPendingThreadFlags()
		}
		if gotProjects {
			st.Projects = projectsRes.Projects
		}
		if gotCaptains {
			st.Captains = captainsRes.Captains
		}
		if gotProv {
			st.SetProviders(provRes.Providers)
		}
		if gotHosts {
			st.SetHosts(hostsRes)
		}
		if gotSBProv {
			st.SandboxProviders = sbProvRes.Providers
		}
		if gotSBList {
			st.Sandboxes = sbListRes.Sandboxes
		}
		if s != nil {
			if s.Refreshing != nil {
				s.Refreshing.Set(false)
			}
			s.MachinesFetched = true
			s.MachinesLoading = false
			s.touch()
		}
		st.Touch(state.DomainThreads, state.DomainData)
	})
	if st.Hubs != nil {
		st.RefreshHubs()
	}
}

func runBackend(st *state.AppState, call func(ctx context.Context) error, onDone func(err error)) {
	runBackendWithTimeout(st, 15*time.Second, call, onDone)
}

func runBackendWithTimeout(st *state.AppState, timeout time.Duration, call func(ctx context.Context) error, onDone func(err error)) {
	if st == nil || st.Backend == nil || call == nil {
		return
	}
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	if st.Window() == nil {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		err := call(ctx)
		if onDone != nil {
			onDone(err)
			st.Notify()
		}
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		err := call(ctx)
		if onDone != nil {
			st.Dispatch(func() {
				onDone(err)
			})
		}
	}()
}

func runHub(st *state.AppState, call func(ctx context.Context) error, onDone func(err error)) {
	if st == nil || st.Hubs == nil || call == nil {
		return
	}
	if st.Window() == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		err := call(ctx)
		if onDone != nil {
			onDone(err)
			st.Notify()
		}
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		err := call(ctx)
		if onDone != nil {
			st.Dispatch(func() {
				onDone(err)
			})
		}
	}()
}

func persistPreferences(st *state.AppState) {
	if st == nil || st.Backend == nil {
		return
	}
	prefs := st.Preferences
	runBackend(st, func(ctx context.Context) error {
		_, err := st.Backend.UpdateSettings(ctx, prefs)
		return err
	}, nil)
}

func nonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return strings.TrimSpace(b)
}

func threadDisplayTitle(th protocol.Thread) string {
	if t := strings.TrimSpace(th.Title); t != "" {
		return t
	}
	if th.CaptainMeta != nil && strings.TrimSpace(th.CaptainMeta.Alias) != "" {
		return strings.TrimSpace(th.CaptainMeta.Alias)
	}
	if th.Code != "" {
		return th.Code
	}
	return "Untitled thread"
}

func relativeTime(now, ts time.Time) string {
	if ts.IsZero() {
		return ""
	}
	d := now.Sub(ts)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		days := int(d.Hours() / 24)
		return fmt.Sprintf("%dd ago", days)
	}
}

func formatMobileVersion(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(v), "v") {
		return v
	}
	return "v" + v
}

func formatCLIVersionDiff(installed, latest string) string {
	inst := formatMobileVersion(installed)
	lat := formatMobileVersion(latest)
	switch {
	case inst != "" && lat != "":
		return inst + " → " + lat
	case lat != "":
		return lat
	default:
		return inst
	}
}

func checkMobileCLIUpdatesNow(st *state.AppState) {
	if st == nil || st.Backend == nil || st.CLIUpdatesLoading {
		return
	}
	st.CLIUpdatesLoading = true
	var res *protocol.ProviderCheckUpdatesResult
	runBackend(st, func(ctx context.Context) error {
		var err error
		res, err = st.Backend.CheckCLIUpdates(ctx, protocol.ProviderCheckUpdatesParams{Force: true})
		return err
	}, func(err error) {
		st.CLIUpdatesLoading = false
		if err != nil {
			mygo.Haptics.Error()
			st.PushToast(state.ToastError, "CLI check failed", err.Error())
			return
		}
		var updates []protocol.CLIUpdateStatus
		if res != nil {
			updates = res.Updates
		}
		st.ApplyCLIUpdates(updates, false)
		outdated := st.OutdatedCLIUpdates()
		if len(outdated) > 0 {
			if st.CLIUpdateDismissed != nil {
				clear(st.CLIUpdateDismissed)
			}
			msg := "1 CLI update available — tap the update icon in the header"
			if len(outdated) > 1 {
				msg = fmt.Sprintf("%d CLI updates available — tap the update icon in the header", len(outdated))
			}
			st.PushToast(state.ToastInfo, "CLI updates available", msg)
		} else {
			mygo.Haptics.Success()
			st.PushToast(state.ToastSuccess, "All CLIs up to date", "Every connected CLI is on the latest version.")
		}
	})
}

func runMobileCLIUpdate(st *state.AppState, u protocol.CLIUpdateStatus, whenIdle bool) {
	if st == nil || st.Backend == nil {
		return
	}
	key := st.CLIUpdateKey(u.HostID, u.Provider)
	if st.CLIUpdateBusy == nil {
		st.CLIUpdateBusy = make(map[string]bool)
	}
	if st.CLIUpdateNeedsIdle == nil {
		st.CLIUpdateNeedsIdle = make(map[string]bool)
	}
	if st.CLIUpdateOutput == nil {
		st.CLIUpdateOutput = make(map[string]string)
	}
	if st.CLIUpdateError == nil {
		st.CLIUpdateError = make(map[string]string)
	}
	if st.CLIUpdateBusy[key] {
		return
	}
	st.CLIUpdateBusy[key] = true
	st.CLIUpdateError[key] = ""

	var res *protocol.ProviderUpdateCLIResult
	runBackend(st, func(ctx context.Context) error {
		var err error
		res, err = st.Backend.UpdateProviderCLI(ctx, protocol.ProviderUpdateCLIParams{
			HostID:   u.HostID,
			Provider: u.Provider,
			WhenIdle: whenIdle,
		})
		return err
	}, func(err error) {
		delete(st.CLIUpdateBusy, key)
		if err != nil {
			mygo.Haptics.Error()
			st.CLIUpdateError[key] = err.Error()
			st.PushToast(state.ToastError, "CLI update failed", err.Error())
			return
		}
		if res != nil && res.Output != "" {
			st.CLIUpdateOutput[key] = res.Output
		}
		if res != nil && res.Busy {
			st.CLIUpdateNeedsIdle[key] = true
			mygo.Haptics.Warning()
			st.PushToast(state.ToastWarning, "CLI busy", "Active run on server. Tap Update when idle.")
			return
		}
		if res != nil && res.Error != "" {
			st.CLIUpdateError[key] = res.Error
			mygo.Haptics.Error()
			st.PushToast(state.ToastError, "CLI update failed", res.Error)
			return
		}
		delete(st.CLIUpdateNeedsIdle, key)
		delete(st.CLIUpdateError, key)
		for i := range st.CLIUpdates {
			if st.CLIUpdateKey(st.CLIUpdates[i].HostID, st.CLIUpdates[i].Provider) == key {
				if res != nil && res.Status.Provider != "" {
					st.CLIUpdates[i] = res.Status
				} else {
					st.CLIUpdates[i].Available = false
					if st.CLIUpdates[i].Latest != "" {
						st.CLIUpdates[i].Installed = st.CLIUpdates[i].Latest
					}
				}
				break
			}
		}
		mygo.Haptics.Success()
		if whenIdle {
			st.PushToast(state.ToastSuccess, "Update scheduled", theme.LabName(u.Provider)+" will update when idle.")
		} else {
			st.PushToast(state.ToastSuccess, "CLI updated", theme.LabName(u.Provider)+" updated.")
		}
		if len(st.OutdatedCLIUpdates()) == 0 {
			st.ShowCLIUpdatePopup = false
		}
	})
}

func renderCLIUpdateSheet(st *state.AppState, s *Shell) {
	c := ui.Current()
	Sheet(s.cliUpdateSheetSig, SheetSpec{
		Detents:  []float32{0.78},
		Title:    "CLI updates available",
		Subtitle: "Newer provider CLIs are available across your connected servers.",
	}, func() {
		ui.ScrollView().Key("mobile-cli-updates-scroll").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(0, ScreenMargin, 24, ScreenMargin)).Children(func() {
				ui.Dynamic(func() {
					_ = st.Track(state.DomainData, state.DomainModal)
					p := theme.Current()
					outdated := st.OutdatedCLIUpdates()
					Group(func() {
						for _, u := range outdated {
							renderCLIUpdateRow(st, p, c, u)
						}
					})
				})
			})
		})
	})
}

// renderCLIUpdateRow builds one outdated CLI in the update sheet: what and
// where it is, the version step, and its one action.
func renderCLIUpdateRow(st *state.AppState, p theme.Palette, c *ui.Context, u protocol.CLIUpdateStatus) {
	key := st.CLIUpdateKey(u.HostID, u.Provider)
	busy := st.CLIUpdateBusy[key]
	needsIdle := st.CLIUpdateNeedsIdle[key]
	errMsg := st.CLIUpdateError[key]

	where := nonEmpty(u.HostName, st.HostDisplayName(u.HostID))
	if verDiff := formatCLIVersionDiff(u.Installed, u.Latest); verDiff != "" {
		where += " · " + verDiff
	}

	ui.Column().Key("cli-upd-card-" + key).Style(style.Width(style.Fill)).Children(func() {
		GroupRow(nil, GroupRowSpec{
			Static:   true,
			Leading:  func() { theme.ProviderTile(u.Provider, leadingSlot) },
			Title:    theme.LabName(u.Provider),
			Subtitle: where,
			Trailing: func() {
				if u.Manual != "" || needsIdle {
					return
				}
				lbl := "Update"
				if busy {
					lbl = "Updating…"
				}
				Button("cli-upd-btn-"+key, ButtonSpec{
					Variant:     ButtonTonal,
					Compact:     true,
					Label:       lbl,
					AccessLabel: "Update",
					Disabled:    busy,
				}).OnClick(func() {
					mygo.Haptics.Light()
					runMobileCLIUpdate(st, u, false)
				})
			},
		})

		if u.Manual == "" && !needsIdle && errMsg == "" {
			return
		}
		ui.Column().
			Style(style.Width(style.Fill), style.Padding(0, ScreenMargin, 14, ScreenMargin+leadingSlot+rowGap-4), style.Gap(8)).
			Children(func() {
				if u.Manual != "" {
					ui.Row().
						Style(
							style.Width(style.Fill),
							style.MinHeight(HitMin),
							style.Padding(0, 0, 0, 12),
							style.Margin(0, 0, 0, 4),
							style.Align(style.Center),
							style.Radius(RadiusChip),
							style.Background(func() style.Color { return theme.Current().CodeBg }),
						).
						Children(func() {
							Label(Mono, u.Manual, p.TextSecondary).Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.MaxLines(2))
							Button("cli-copy-"+key, ButtonSpec{
								Variant:     ButtonGhost,
								Compact:     true,
								Icon:        "doc.on.doc",
								AccessLabel: "Copy command",
							}).OnClick(func() {
								mygo.Haptics.Selection()
								c.WriteClipboard(u.Manual)
								st.PushToast(state.ToastSuccess, "Command copied", u.Manual)
							})
						})
				}
				if needsIdle {
					Notice(theme.ToneWarning, "Runs are active on this server. Schedule update when idle.")
				}
				if errMsg != "" {
					Notice(theme.ToneDanger, errMsg)
				}
				if u.Manual == "" && needsIdle {
					lbl := "Update when idle"
					if busy {
						lbl = "Scheduling…"
					}
					ui.Row().Children(func() {
						Button("cli-idle-"+key, ButtonSpec{
							Variant:     ButtonTonal,
							Tone:        theme.ToneWarning,
							Compact:     true,
							Label:       lbl,
							AccessLabel: "Update when idle",
							Disabled:    busy,
						}).OnClick(func() {
							mygo.Haptics.Selection()
							runMobileCLIUpdate(st, u, true)
						})
					})
				}
			})
	})
}
