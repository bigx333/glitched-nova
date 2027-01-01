// Package mobile implements Glitched Nova's native phone UI (Android-first,
// iOS-ready) on top of MyGo v0.10.0's ui and ui/mobile primitives.
//
// It talks exclusively to state.AppState (state.Backend and state.HubController)
// over HTTP/WS to a remote VPS or Mac novad hub, with zero daemon, SQLite, PTY,
// or desktop-only imports.
package mobile

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/url"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown/parser"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
	"glitched-nova/internal/ui/threads"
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
	sheets *ui.Signal[openSheets] // those that are open now

	hubForms // what is dropped when the hub changes
	// hubDrafts has what perHub keeps for the hubs that aren't in use, by ID.
	hubDrafts map[string]map[reflect.Type]any
	// previewCookies is of all hubs, as the web view's cookies are.
	previewCookies previewCookies

	// Primary navigation state.
	ActiveTab      int
	ActiveThreadID string
	ComposingNew   bool
	LastThreadID   string

	// Client data directory used for per-hub provider/model disk caching.
	DataDir      string
	cachedHubKey string

	// Bottom sheet open flags.
	HubPairSheetOpen   bool
	CLIUpdateSheetOpen bool
	VisualSheetOpen    bool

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
	composerText            *ui.TextAreaElement
	keepDrafts              func(map[string]state.ComposerDraft)    // see LoadDrafts
	keptDrafts              map[string]state.ComposerDraft          // that it was given last
	newStarts               map[string]*protocol.ThreadCreateParams // where the new chat of each hub is to run, by its draft's key
	picksHub                string                                  // the hub that the picks below are of
	notedChat               string                                  // DraftChat as watchDrafts saw it last
	typeNew                 bool                                    // the composer of a new thread is to get the keyboard as it shows
	mentions                thread.MentionSearch
	chips                   thread.MentionChips
	sendWaits               map[string]*sendWait // by DraftChat
	keys                    lateKeys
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
	draftBeforePlan         protocol.PermissionMode // of a new chat in plan mode
	DraftHostID             string
	DraftProjectID          string
	DraftWork               WorkPick
	gitLookup                         // of the new chat's project
	captainGit              gitLookup // of the one in the New Captain sheet
	PromptSuggestionLoaded  map[string]bool
	PromptSuggestionLoading map[string]bool
	ChatScroll              *ui.ScrollState // the open chat's
	chatHold                func()          // see holdChat
	chatView                *chatView       // of the chat on screen, once it has messages
	find                    *chat.Find      // of the chat on screen
	MarkdownOpts            markdown.Options
	markdownBoundState      *state.AppState
	// markdownDark and markdownColors record the appearance and custom colors
	// MarkdownOpts.Theme was made with; markdownRev counts changes that remake views.
	markdownDark   bool
	markdownColors theme.Overrides
	markdownRev    *ui.Signal[int]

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
	takeoverAllFiles  map[string]*ui.Signal[bool] // by request, of allFiles
	ExpandedItems     map[string]bool
	NotifPreviews     state.PlainPreviewCache
	UserMarkdown      state.UserMarkdownCache
	EnvDrafts         map[string]*string
	EnvRevealed       map[string]bool
	takeoverHub       uint64 // the hub (HubEpoch) that all these are of

	// Inbox search, activity bucket, scroll, and pull-to-refresh.
	SearchQuery    string
	ActivityBucket string // "" / "inbox" | "working" | "snoozed" | "settled"
	InboxScroll    *ui.ScrollState
	beside         func() bool // The Inbox is beside the chat, as on a tablet.
	Refreshing     *ui.Signal[bool]

	issues     *issuesUI
	threadMenu *threadMenu
	message    *messageSheet
	tool       *toolSheet
	clipboard  func(text string)
	setBars    func(mygo.BarStyle) // the icons of the phone's own bars

	// Where the user is and came from, see nav.go.
	Page       PageRef // open on the More tab
	pageSig    *ui.Signal[PageRef]
	MoreScroll *ui.ScrollState
	at         place
	placed     bool            // at is known
	scroll     *ui.ScrollState // of at, see screenScroll
	trail      []visited       // the places before at, the last one last
	seen       string          // the chat that said last that it is archived
	replaced   *draftPicks     // by openThread, until followPlace notes them

	// Agents & Machines state.
	AgentsScroll   *ui.ScrollState
	crewList       state.CrewList
	MachinesScroll *ui.ScrollState
	HubsFetched    bool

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
	hubOffers           int    // links that filled in the form
	hubOfferMsg         string // what HubStatusMsg says for the last of them, until the form is used otherwise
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

	// Reactive signals backing Shell fields for MyGo 1.0 retained UI.
	revSig             *ui.Signal[uint64]
	activeTabSig       *ui.Signal[int]
	draftTextSig       *ui.Signal[string]
	searchQuerySig     *ui.Signal[string]
	hubURLSig          *ui.Signal[string]
	hubCodeSig         *ui.Signal[string]
	hubTokenSig        *ui.Signal[string]
	hubNameSig         *ui.Signal[string]
	hubTSKeySig        *ui.Signal[string]
	remotePathSig      *ui.Signal[string]
	remoteProjNameSig  *ui.Signal[string]
	cloneURLSig        *ui.Signal[string]
	cloneBaseDirSig    *ui.Signal[string]
	ghCloneBaseDirSig  *ui.Signal[string]
	projectGHQuerySig  *ui.Signal[string]
	newCaptainTitleSig *ui.Signal[string]
	clarifyOtherSigs   map[string]*ui.Signal[string]
	envDraftSigs       map[string]*ui.Signal[string]
	secretCards        map[string]protocol.RuntimeRequest // with a secret question, that the open chat has shown
	secretChat         int                                // counts the chats that were drawn
	swipeOffsetSigs    map[string]*ui.Signal[ui.Point]

	modelSheetSig      *ui.Signal[bool]
	modelFamily        *ui.Signal[string] // the provider that the sheet shows
	accessSheetSig     *ui.Signal[bool]
	contextSheet       *ui.Signal[bool]
	workSheet          *ui.Signal[bool]
	workSearch         *ui.Signal[string]
	contextOf          *ui.Signal[contextTarget]
	planAccess         *planAccessSheet
	contents           *chatContents
	todoSheetSig       *ui.Signal[bool]
	projectSheetSig    *ui.Signal[bool]
	hubPairSheetSig    *ui.Signal[bool]
	newCaptainSheetSig *ui.Signal[bool]
	snoozeSheetSig     *ui.Signal[bool]
	needsYouSheetSig   *ui.Signal[bool]
	cliUpdateSheetSig  *ui.Signal[bool]
	visualSheetSig     *ui.Signal[bool]
	projectInitGitSig  *ui.Signal[bool]
	sysNotifsSig       *ui.Signal[bool] // NotificationsOn
}

// NewShell returns an initialized mobile Shell with Glitched Nova defaults.
func NewShell() *Shell {
	s := &Shell{
		ActiveTab:               TabInbox,
		pickFiles:               pickFiles,
		keys:                    lateKeys{possible: runtime.GOOS == "android"},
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
	if s.secretCards == nil {
		s.secretCards = make(map[string]protocol.RuntimeRequest)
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
	if s.setBars == nil {
		s.setBars = mygo.SystemBars.SetStyle
	}
	s.ensureMaps()
	if s.threadMenu == nil {
		s.threadMenu = &threadMenu{open: ui.NewSignal(false), page: ui.NewSignal[*threadMenuPage](nil)}
	}
	if s.message == nil {
		s.message = &messageSheet{open: ui.NewSignal(false), page: ui.NewSignal[*messagePage](nil)}
	}
	if s.tool == nil {
		s.tool = &toolSheet{open: ui.NewSignal(false), page: ui.NewSignal[*toolPage](nil)}
	}
	if s.issues == nil {
		s.issues = newIssuesUI()
	}
	if s.sheets == nil {
		s.sheets = ui.NewSignalFunc(openSheets{}, nil)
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
	if s.newCaptainTitleSig == nil {
		s.newCaptainTitleSig = ui.NewSignal(s.NewCaptainTitle)
	}
	if s.modelSheetSig == nil {
		s.modelSheetSig, s.modelFamily = ui.NewSignal(s.ModelSheetOpen), ui.NewSignal("")
	}
	if s.workSheet == nil {
		s.workSheet, s.workSearch = ui.NewSignal(false), ui.NewSignal("")
	}
	if s.contextSheet == nil {
		s.contextSheet = ui.NewSignal(false)
		s.contextOf = ui.NewSignal(contextTarget{})
	}
	if s.planAccess == nil {
		s.planAccess = newPlanAccessSheet()
	}
	if s.contents == nil {
		s.contents = newChatContents()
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
	if s.sysNotifsSig == nil {
		s.sysNotifsSig = ui.NewSignal(s.NotificationsOn)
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
	syncSig(s.remotePathSig, s.RemotePathInput)
	syncSig(s.remoteProjNameSig, s.RemoteProjectName)
	syncSig(s.cloneURLSig, s.CloneURLInput)
	syncSig(s.cloneBaseDirSig, s.CloneBaseDirInput)
	syncSig(s.ghCloneBaseDirSig, s.ProjectGHCloneBaseDir)
	syncSig(s.projectGHQuerySig, s.ProjectGHQuery)
	syncSig(s.newCaptainTitleSig, s.NewCaptainTitle)
	syncSig(s.modelSheetSig, s.ModelSheetOpen)
	syncSig(s.accessSheetSig, s.AccessSheetOpen)
	syncSig(s.todoSheetSig, s.TodoSheetOpen)
	syncSig(s.projectSheetSig, s.ProjectSheetOpen)
	syncSig(s.hubPairSheetSig, s.HubPairSheetOpen)
	syncSig(s.newCaptainSheetSig, s.NewCaptainSheetOpen)
	syncSig(s.snoozeSheetSig, s.SnoozeSheetOpen)
	syncSig(s.needsYouSheetSig, s.NeedsYouSheetOpen)
	syncSig(s.visualSheetSig, s.VisualSheetOpen)
	syncSig(s.projectInitGitSig, s.ProjectInitGit)
	syncSig(s.sysNotifsSig, s.NotificationsOn)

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
		s.leaveTakeovers(st)
		for tid := range s.TakeoverMinimized {
			if len(st.CardsAboveComposer(tid)) == 0 {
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
	watchStr(s.remotePathSig, &s.RemotePathInput)
	watchStr(s.remoteProjNameSig, &s.RemoteProjectName)
	watchStr(s.cloneURLSig, &s.CloneURLInput)
	watchStr(s.cloneBaseDirSig, &s.CloneBaseDirInput)
	watchStr(s.ghCloneBaseDirSig, &s.ProjectGHCloneBaseDir)
	watchStr(s.projectGHQuerySig, &s.ProjectGHQuery)
	watchStr(s.newCaptainTitleSig, &s.NewCaptainTitle)

	watchBool(s.modelSheetSig, &s.ModelSheetOpen)
	watchBool(s.accessSheetSig, &s.AccessSheetOpen)
	watchBool(s.todoSheetSig, &s.TodoSheetOpen)
	watchBool(s.projectSheetSig, &s.ProjectSheetOpen)
	watchBool(s.hubPairSheetSig, &s.HubPairSheetOpen)
	watchBool(s.newCaptainSheetSig, &s.NewCaptainSheetOpen)
	watchBool(s.snoozeSheetSig, &s.SnoozeSheetOpen)
	watchBool(s.needsYouSheetSig, &s.NeedsYouSheetOpen)
	watchBool(s.projectInitGitSig, &s.ProjectInitGit)

	ui.Watch(s.sysNotifsSig.Get, func(v, _ bool) {
		if s.NotificationsOn != v {
			s.NotificationsOn = v
			if s.OnNotifications != nil {
				s.OnNotifications(v)
			}
		}
	})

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

// barStyle is how the phone's own bars stand out from the app's background,
// which need not be as light or dark as the phone's own look.
func barStyle(p theme.Palette) mygo.BarStyle {
	if p.Dark {
		return mygo.BarStyleLight
	}
	return mygo.BarStyleDark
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
	st.WatchUncommitted(phoneRunCall(st), func() string {
		_, _ = s.track(), st.Track(state.DomainNav)
		return s.currentChatThreadID(st)
	})
	hub := s.watchHub(st)
	ui.Watch(func() place {
		_ = st.Track(state.DomainThreads)
		_ = s.track()
		return s.currentPlace(st)
	}, func(_, _ place) { s.followPlace(st) })
	st.OnThreadGone = func(id string) { s.forgetThread(st, id) }
	st.EditDrafts = s.editDrafts(st)
	st.ResumeQueuedEdits(append(slices.Collect(maps.Keys(s.Drafts)), s.DraftChat))
	s.watchDrafts(st)
	st.AddToNewThread = func(d state.ComposerDraft) func() {
		s.addToDraft(st, "", d)
		return func() { s.startNewThread(st) }
	}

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
	ui.Effect(func() { s.setBars(barStyle(theme.Current())) })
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

	threads.WatchOpen(st, func() string {
		_ = s.track()
		return s.OnScreenThreadID(st)
	})

	st.WakeSnoozed()

	c.Root().Style(style.Background(func() style.Color { return theme.Current().Canvas }))

	root := ui.Column().Key("mobile-root").
		Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(func() style.Color { return theme.Current().Canvas }))
	theme.NoteGPU(root)
	// A finger that went down on the Inbox can come up anywhere.
	root.ObserveInput(func(ev ui.InputEvent) {
		if ev.Kind == ui.InputPointerUp {
			c.Post(func() { releaseRows(st) }) // After the tap.
		}
	})

	isConnected := ui.NewMemo(func() bool {
		_ = st.Track(state.DomainConnection)
		return st.IsRemoteHub() || st.Connection == state.ConnConnected
	})
	pushedChat := ui.NewMemo(func() bool {
		_ = s.track()
		return s.ActiveThreadID != "" || s.ComposingNew
	})

	s.beside = ui.NewMemo(func() bool {
		return c.Size().Get().Width >= besideMin && isConnected.Get() &&
			(pushedChat.Get() || s.activeTabSig.Get() == TabChat && s.issues.open.Get() == "")
	}).Get

	screen := func() {
		ui.Show(isConnected, func() {
			ui.Show(pushedChat, func() {
				renderPushedThreadScreen(st, s)
			}, func() {
				ui.DynamicOn(func() string {
					id := s.issues.open.Get()
					_ = st.Track(state.DomainData)
					if iss := st.IssueByRef(id); iss != nil {
						return iss.ID // A link may have named its code.
					}
					return id
				}, func(id string) {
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
	}
	root.Children(func() {
		hub(func() {
			ui.Row().Key("mobile-panes").Style(style.Width(style.Fill), style.Grow(1), style.Basis(0), style.MinHeight(0)).Children(func() {
				ui.Show(s.beside, func() { renderInboxBeside(st, s) })
				// The chat stays as it is when the list comes or goes.
				ui.Column().Key("mobile-main").Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Height(style.Fill)).Children(screen)
			})
		})
		renderMobileToast(st, s)
	})

	// Global bottom sheets always mount cleanly at root level.
	renderHubPairSheet(st, s) // stays open while it pairs another hub
	if st.VisualRuntime != nil {
		st.VisualRuntime.RenderLightbox() // a switch closes it, and it lets go of what it holds
	}
	hub(func() {
		renderNewCaptainSheet(st, s) // under the sheets that its rows open
		renderModelSheet(st, s)
		renderAccessSheet(st, s)
		renderContextSheet(st, s)
		renderPlanAccessSheet(st, s)
		renderContentsSheet(st, s)
		renderWorkSheet(st, s) // over the New Captain sheet
		renderThreadWorkSheet(st, s)
		renderTodoSheet(st, s)
		renderProjectHostSheet(st, s)
		renderSnoozeSheet(st, s)
		renderNeedsYouSheet(st, s)
		renderGroupingSheet(st, s)
		renderOrderSheet(st, s)
		renderCLIUpdateSheet(st, s)
		renderMobileVisualSheet(st, s)
		renderIssueSheets(st, s)
		renderIssueFormSheet(st, s)
		renderAutomationSheet(st, s)
		renderMCPSheet(st, s)
		renderThreadMenu(st, s)
		renderMessageSheet(st, s)
		renderToolSheet(st, s)
		renderConfirmSheet(st, s)
	})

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

	navBar("mobile-pushed-header", s.mainWidth(), titleFn, func() {
		backButton(st, s, "mobile-back-btn")
	}, func(func() float32) {
		// The machine is in the row under the composer.
		renderThreadMenuButton(st, s)
	})

	renderConnectionProblem(st, s, true)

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
	barWidth, trailing := s.mainWidth(), ui.NewSignal(float32(0))
	usageRoom := func() float32 {
		return barWidth() - 2*(navPad+navGap) - navTextWidth(NavTitle, titleFn()) - trailing.Get()
	}
	// The Inbox has the app's logo until an account reports its limits.
	usageShown := func() bool {
		switch s.activeTabSig.Get() {
		case TabAgents:
			return true
		case TabInbox:
			return usageReported(st)
		}
		return false
	}
	navBar("mobile-top-header", barWidth, titleFn, func() {
		ui.Show(func() bool { return s.chatOnTab(st) }, func() {
			ui.DynamicOn(func() bool { return barWidth() < 360 }, func(narrow bool) {
				label := "New"
				if narrow {
					label = ""
				}
				Button("mobile-chat-new-btn", ButtonSpec{
					Variant:     ButtonGhost,
					Compact:     true,
					Icon:        "square.and.pencil",
					Label:       label,
					AccessLabel: "New thread",
				}).OnClick(func() {
					mygo.Haptics.Selection()
					s.LastThreadID = ""
					s.touch()
				})
			})
		}, func() {
			ui.Show(onPage, func() { backButton(st, s, "mobile-page-back") }, func() {
				ui.Show(usageShown, func() { renderUsageButton(st, s, usageRoom) }, func() {
					ui.Row().Key("mobile-header-logo").Style(style.Width(HitMin), style.Height(HitMin), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
						theme.AppLogo(24)
					})
				})
			})
		})
	}, func(func() float32) {
		row := ui.Row().Key("mobile-top-trailing").Style(style.Align(style.Center)).Children(func() {
			renderMobileCLIUpdateIcon(st, s)
			// A page's title needs the room.
			ui.Show(func() bool { return !onPage() }, func() {
				renderHubStatusPill(st, s)
				searchButton(s)
			})
			renderThreadMenuButton(st, s)
		})
		ui.Watch(func() float32 { return row.Size().Get().Width }, func(w, _ float32) { trailing.Set(w) })
	})

	renderConnectionProblem(st, s, false)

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
	return ui.ShapeText(text, s.StyleAttr(), 0).Width
}

// navBar builds the bar at the top of a screen: the screen surface, a
// single-line title between the leading and trailing slots, and one hairline
// toward the content. A title that fits is centered on the screen; a longer
// one takes the room between the slots, on two smaller lines. trailing gets how
// much room the title leaves over, which is negative if it doesn't fit on one
// line. width is that of the bar.
func navBar(key string, width func() float32, title func() string, leading func(), trailing func(spare func() float32)) {
	theme.SurfaceColumn(theme.Roles.Panel).Key(key).Style(style.Width(style.Fill), style.NoShrink(true)).Role(ui.RoleGroup).Children(func() {
		var left, right, lead, trail ui.Element
		spare := func() float32 {
			return width() - 2*(navPad+navGap) - navTextWidth(NavTitle, title()) - lead.Size().Get().Width - trail.Size().Get().Width
		}
		sideMin := func() float32 {
			titleW := navTextWidth(NavTitle, title())
			barW := width()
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
			ui.Row().Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
				ui.DynamicOn(func() bool { return spare() < 0 || strings.Contains(title(), "\n") }, func(long bool) {
					l := LabelBind(NavTitle, title, style.Color{}).Style(style.Width(style.Fill), style.TextAlign(style.Center)).Role(ui.RoleHeading).Level(1)
					if long {
						l.Style(style.FontSize(typeScale[MetaStrong].Size), style.LineHeight(1.2), style.MaxLines(2))
					} else {
						l.Style(style.SingleLine(true))
					}
				})
			})
			right = ui.Row().Style(style.NoShrink(true), style.Justify(style.End), style.MinWidth(sideMin)).Children(func() {
				trail = ui.Row().Style(style.Align(style.Center))
				trail.Children(func() { trailing(spare) })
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
			hostName := cliUpdateHostName(st, u)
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

// chatOnTab says that the Chat tab shows a chat, not a new thread.
func (s *Shell) chatOnTab(st *state.AppState) bool {
	_ = s.track()
	_ = st.Track(state.DomainThreads)
	return s.activeTabSig.Get() == TabChat && s.chatTabThreadID(st) != ""
}

// reconnectGrace is how long a connection may take to come back before the
// screen says so: each return to the app starts with a reconnect.
const reconnectGrace = 2 * time.Second

// renderConnectionProblem says under the nav bar what is wrong with the
// connection to the hub, on the screens that don't say it themselves.
func renderConnectionProblem(st *state.AppState, s *Shell, pushedChat bool) {
	c := ui.Current()
	waited, stop := ui.NewSignal(false), func() {}
	ui.OnCleanup(func() { stop() })
	connection := func() state.ConnectionStatus {
		_ = st.Track(state.DomainConnection)
		return st.Connection
	}
	ui.Watch(connection, func(now, _ state.ConnectionStatus) {
		stop()
		stop = func() {}
		waited.Set(false)
		if now == state.ConnReconnecting {
			stop = c.After(reconnectGrace, func() { waited.Set(true) })
		}
	})
	ui.DynamicOn(func() string {
		_ = st.Track(state.DomainData)
		tab, page := s.activeTabSig.Get(), s.shownPage()
		if connection() == state.ConnReconnecting && !waited.Get() ||
			!pushedChat && (tab == TabIssues || page != (PageRef{}) && page != (PageRef{Key: machinesPage})) {
			return ""
		}
		return st.ConnectionProblem()
	}, func(text string) {
		if text == "" {
			return
		}
		tone := theme.ToneDanger
		if st.Connection == state.ConnReconnecting {
			tone = theme.ToneWarning
		}
		ui.Row().Key("mobile-connection-problem").
			Style(style.Width(style.Fill), style.MinHeight(HitMin), style.Padding(8, ScreenMargin), style.Gap(10), style.Align(style.Center), style.NoShrink(true),
				style.Background(func() style.Color { return theme.Current().Tone(tone).Soft })).
			Role(ui.RoleButton).
			Label(text).
			OnClick(func() {
				mygo.Haptics.Selection()
				s.OpenMachines()
			}).
			Children(func() {
				theme.Icon("exclamationmark.triangle", 16, theme.Current().Tone(tone).Ink).Style(style.NoShrink(true))
				Label(Meta, text, style.Color{}).Style(
					style.TextColor(func() style.Color { return theme.Current().Tone(tone).Ink }),
					style.Grow(1), style.Basis(0), style.MinWidth(0),
				)
			})
	})
}

// renderHubStatusPill builds the hub status in the nav bar: a state dot and
// the hub name, with no outline and no fill.
func renderHubStatusPill(st *state.AppState, s *Shell) {
	bar := ui.Current().Size()
	// What the title of a tab and the buttons beside the name leave of it.
	nameMax := func() float32 { return min(navSideMax, bar.Get().Width-252) }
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
		// A chat's bar has more buttons, and a title that needs the room.
		ui.Show(func() bool { return !s.chatOnTab(st) }, func() {
			LabelBind(Meta, labelFn, style.Color{}).Style(
				style.TextColor(func() style.Color { return theme.Current().TextSecondary }),
				style.SingleLine(true),
				style.MaxWidth(nameMax),
			)
		})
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
		if n := st.AgentsAtWork(); n > 0 {
			return fmt.Sprintf("%d", n)
		}
	case TabIssues:
		if n := st.OpenIssuesCount(); n > 99 {
			return "99+"
		} else if n > 0 {
			return fmt.Sprintf("%d", n)
		}
	}
	return ""
}

func tabItems(st *state.AppState) []tabItem {
	return []tabItem{
		{
			label: "Inbox",
			badge: tabBadgeCount(st, TabInbox),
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
			badge: tabBadgeCount(st, TabAgents),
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
								Label(Body, "Pair with your hub to run agents from your phone.", style.Color{}).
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
			Placeholder("My hub").
			Label("Hub name")

		ui.Dynamic(func() {
			_ = s.track()
			if s.HubStatusMsg == "" {
				return
			}
			tone, msg := theme.ToneSuccess, s.HubStatusMsg
			if s.HubStatusIsErr {
				tone = theme.ToneDanger
			} else if msg == s.hubOfferMsg {
				tone, msg = theme.ToneWarning, hubOfferText(s.hubURLSig.Get())
			}
			Notice(tone, msg)
		})

		// A tap meant for what a link covered, as another app or a website could
		// time it, isn't one on Connect.
		c, ready := ui.Current(), ui.NewSignal(true)
		wait := func() {}
		ui.OnCleanup(func() { wait() })
		ui.Watch(func() int { _ = s.track(); return s.hubOffers }, func(n, _ int) {
			if n > 0 {
				wait()
				ready.Set(false)
				wait = c.After(stopGuard, func() { ready.Set(true) })
			}
		})
		ui.DynamicOn(func() [2]bool {
			_ = s.track()
			return [2]bool{s.HubConnectBusy, ready.Get()}
		}, func(is [2]bool) {
			busy := is[0]
			btnLabel := "Connect"
			if busy {
				btnLabel = "Connecting…"
			}
			Button(prefix+"-connect-btn", ButtonSpec{
				Variant:  ButtonPrimary,
				Label:    btnLabel,
				Loading:  busy,
				Disabled: busy || !is[1],
			}).
				Style(style.Width(style.Fill), style.Margin(4, 0, 0, 0)).
				OnClick(func() {
					submitHubConnect(st, s, inSheet)
				})
		})
	})
}

// OfferHub opens the form to pair with a hub, filled in by a link that names it.
// The user decides, and taps Connect. Any app and any website can open a link,
// so no other way in may do more than this.
func (s *Shell) OfferHub(st *state.AppState, name, address, code string) {
	if s.HubConnectBusy {
		if st != nil {
			st.PushToast(state.ToastInfo, "Still connecting to a hub", "Open the pairing link again when that is done.")
		}
		return
	}
	s.hubOffers++
	s.HubPairSheetOpen = true
	defer s.Sync()
	if err := checkOfferedHub(address); err != nil {
		s.HubStatusMsg, s.HubStatusIsErr = err.Error(), true
		return
	}
	// What was typed for another hub isn't for this one.
	s.HubURL, s.HubName, s.HubPairingCode, s.HubToken, s.HubTokenHeader = address, name, code, "", ""
	s.HubConnectMode = 0
	s.hubOfferMsg = hubOfferText(address)
	s.HubStatusMsg, s.HubStatusIsErr = s.hubOfferMsg, false
}

// checkOfferedHub refuses what a link names instead of a hub, or in a way that
// may look like another one.
func checkOfferedHub(address string) error {
	if address == "" {
		return errors.New("The link names no hub to pair with.")
	}
	u, err := url.Parse(address)
	if err != nil || !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return errors.New("Unsupported hub URL scheme (expected http or https).")
	}
	host := u.Hostname()
	plain := !strings.ContainsFunc(host, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune(".-_:", r))
	})
	if _, _, err := client.NormalizeHubAddress(address); err != nil || !plain || len(host) > 253 {
		return errors.New("The hub address in the link isn't valid.")
	}
	return nil
}

// hubOfferText warns about a form that a link filled in. It names the hub that
// Connect leads to, which the user may have changed.
func hubOfferText(address string) string {
	at := strings.TrimSpace(address)
	if u, err := url.Parse(at); err == nil && u.Host != "" {
		at = u.Host
	}
	return "A link filled this in. Tap Connect only if you know the hub at " + at + "."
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
	ended := st.AskForHubSwitch()
	s.HubStatusMsg = ""
	s.HubStatusIsErr = false
	s.touch()
	st.Touch(state.DomainConnection)

	runHub(st, func(ctx context.Context) error {
		_, err := st.Hubs.AddAndConnectHub(ctx, params)
		return err
	}, func(err error) {
		s.HubConnectBusy = false
		ended()
		if err != nil {
			s.HubStatusMsg = err.Error()
			s.HubStatusIsErr = true
			mygo.Haptics.Error()
			s.touch()
			st.Touch(state.DomainConnection)
			return
		}
		mygo.Haptics.Success()
		s.HubURL = ""
		s.HubPairingCode = ""
		s.HubToken = ""
		s.HubTokenHeader = ""
		s.HubName = ""
		s.HubStatusMsg, s.hubOfferMsg = "", ""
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

// switchHub starts a switch to a saved hub, and says whether it did.
func switchHub(st *state.AppState, s *Shell, hubID string) bool {
	if st == nil || st.Hubs == nil || st.HubSwitching || s.HubConnectBusy || hubID == "" {
		return false // HubConnectBusy: a new hub is being paired, and will be the one in use.
	}
	ended := st.AskForHubSwitch()
	s.HubStatusMsg = ""
	s.HubStatusIsErr = false
	s.touch()
	runHub(st, func(ctx context.Context) error {
		return st.Hubs.SwitchHub(ctx, hubID)
	}, func(err error) {
		if !ended() {
			return
		}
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
		s.ActiveThreadID = ""
		s.ComposingNew = false
		s.LastThreadID = ""
		s.PromptSuggestionLoaded = make(map[string]bool)
		s.PromptSuggestionLoading = make(map[string]bool)
		s.HydrateCachedProviders(st)
		st.RefreshHubs()
		refreshAll(st, s)
		s.touch()
		st.Touch(state.DomainConnection, state.DomainData, state.DomainNav)
	})
	return true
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
// floating button if the screen has one. On a chat screen the composer is there,
// and on the Threads page the actions for the selected threads, so the toast
// floats under the nav bar instead.
func (s *Shell) toastPlace() (top bool, offset float32) {
	onPulls := s.ActiveTab == TabMore && s.Page.Key == pullsPage
	onFiles := s.ActiveTab == TabMore && s.Page.Key == drivePage && parseDriveAt(s.Page.ID).file == "" ||
		s.ActiveTab == TabMore && s.Page.Key == filesPage && !parseFileAt(s.Page.ID).file
	switch {
	case s.ActiveThreadID != "" || s.ComposingNew || s.ActiveTab == TabChat || onPulls && s.Page.ID != "" || s.ActiveTab == TabMore && (s.Page.Key == diffsPage || s.Page.Key == threadsPage) || s.issues != nil && s.issues.open.Peek() != "":
		return true, NavBarHeight + 8
	case s.ActiveTab == TabInbox || s.ActiveTab == TabIssues || onPulls || onFiles || s.ActiveTab == TabMore && s.Page.ID == "" && slices.Contains([]string{automationsPage, memoryPage}, s.Page.Key):
		return false, TabBarHeight + ScreenMargin + FloatingButtonSize + 12
	}
	return false, TabBarHeight + 12
}

// toastOverSheet says how far from the bottom of the visible part of the window,
// which is height high, a toast floats while a sheet is open: above the sheet if
// it fits there. A sheet as tall as the screen has its buttons in the row at its
// top or in one at its bottom, and the toast floats above that.
func (s *Shell) toastOverSheet(c *ui.Context, height float32) (offset float32, open bool) {
	const buttons = 12 + HitMin + 8 + 12
	tall := float32(0)
	for _, sheet := range s.sheets.Get().list {
		tall, open = max(tall, sheet.tall()), true
	}
	if offset = max(c.Size().Get().Height*tall+8-c.SafeArea().Get().Bottom, 0); height-offset < toastRoom {
		offset = buttons
	}
	return offset, open
}

// toastRoom is about the height of a toast with a title and two lines.
const toastRoom = 72

// toastCut reports whether text needs more than lines at width.
func toastCut(as TextStyle, text string, lines int, width float32) bool {
	spec := typeScale[as]
	return len(ui.ShapeText(text, style.Of(style.FontSize(spec.Size), style.FontWeight(style.Weight(spec.Weight))), width).Lines) > lines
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

	// visible is the height that the bars and the keyboard leave.
	safe := c.SafeArea()
	visible := func() float32 { return max(c.Size().Get().Height-safe.Get().Top-safe.Get().Bottom, 0) }
	// place says how far from the top or the bottom of that a toast floats.
	place := func() (top bool, offset float32) {
		_ = s.track()
		_ = st.Track(state.DomainConnection, state.DomainNav)
		if over, open := s.toastOverSheet(c, visible()); open {
			return false, over
		}
		if !st.IsRemoteHub() && st.Connection != state.ConnConnected {
			return false, 12
		}
		if top, offset = s.toastPlace(); !top && len(attentionThreads(st)) > 0 {
			offset += needsYouBarHeight
		}
		return top, offset
	}
	// gap keeps that distance. It gives way where the toast wouldn't fit.
	gap := func(atTop bool) {
		ui.Box().Style(style.Shrink(1), style.MinHeight(0), style.Height(func() float32 {
			if top, offset := place(); top == atTop {
				return offset
			}
			return 0
		}))
	}

	// The toasts are in a layer, made anew as a sheet opens to be above that. The
	// slot is there also while it is empty, so that the first toast and the last
	// one move in and out.
	ui.DynamicOn(func() int { return s.sheets.Get().opened }, func(int) {
		ui.Overlay(func() {
			slot := ui.Column().Key("mobile-toast-slot").
				Style(style.Dynamic(func() style.Attr {
					justify := style.End
					if top, _ := place(); top {
						justify = style.Start
					}
					return style.Of(
						style.Position(style.Absolute),
						style.Left(ScreenMargin),
						style.Right(ScreenMargin),
						style.Top(safe.Get().Top),
						style.Bottom(safe.Get().Bottom),
						style.Align(style.Center),
						style.Justify(justify),
					)
				})).
				PassThrough(true)
			type toastRenderKey struct {
				id  string
				pal theme.Palette
			}
			slot.Children(func() {
				gap(true)
				defer gap(false)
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
					from := ui.Untrack(func() float32 {
						if top, _ := place(); top {
							return -16
						}
						return 16
					})
					// A tap shows the whole text of a toast that is cut, and it then stays
					// until the next tap.
					whole := func() bool {
						_ = st.Track(state.DomainToasts)
						return st.ToastOpen(latest.ID)
					}
					var room ui.Reader[ui.Size] // of the texts
					// lines is how many the body has at most.
					lines := func() int {
						if visible() < toastRoom+8 {
							return 1 // above the keyboard of a phone that lies
						}
						return 2
					}
					cut := func() bool {
						w := room.Peek().Width
						return toastCut(Body, latest.Title, 1, w) || toastCut(Meta, latest.Body, lines(), w)
					}
					toast := theme.SurfaceRow(theme.Roles.Popover).Key("mobile-toast-"+latest.ID).KeepFocus().
						Style(style.MinHeight(HitMin), style.NoShrink(true), style.Padding(10, 20, 10, 16), style.Gap(10), style.Align(style.Center)).
						OnClick(func() {
							if st.ToastOpen(latest.ID) || !cut() {
								st.DismissToast(latest.ID)
								return
							}
							mygo.Haptics.Selection()
							st.OpenToast(latest.ID)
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
						texts := ui.Column().Style(style.Shrink(1), style.MinWidth(0))
						room = texts.Size()
						texts.Children(func() {
							ui.DynamicOn(whole, func(whole bool) {
								if !whole {
									ui.Column().Style(style.Gap(1)).Children(func() {
										if latest.Title != "" {
											Label(Body, latest.Title, theme.Roles.Text).Style(style.MaxLines(1))
										}
										if latest.Body != "" {
											Label(Meta, latest.Body, theme.OnPopover(theme.Roles.TextSecondary)).Style(style.MaxLines(lines))
										}
									})
									return
								}
								ui.ScrollView().Key("mobile-toast-whole").Style(style.Width(style.Fill), style.NoShrink(true), style.Dynamic(func() style.Attr {
									most := 0.4 * c.Size().Get().Height
									height := visible()
									if offset, open := s.toastOverSheet(c, height); open {
										most = min(most, max(height-offset, toastRoom)-20) // less its padding
									}
									return style.MaxHeight(max(min(most, height-20), 0))
								})).Children(func() {
									ui.Column().Style(style.Gap(1)).Children(func() {
										Label(Body, latest.Title, theme.Roles.Text)
										Label(Meta, latest.Body, theme.OnPopover(theme.Roles.TextSecondary))
									})
								})
							})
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
		})
	})
}

func (s *Shell) anySheetOpen() bool {
	return s.ModelSheetOpen || s.AccessSheetOpen || s.TodoSheetOpen || s.ProjectSheetOpen ||
		s.HubPairSheetOpen || s.NewCaptainSheetOpen ||
		s.SnoozeSheetOpen || s.NeedsYouSheetOpen || s.CLIUpdateSheetOpen || s.VisualSheetOpen ||
		s.contextSheet != nil && s.contextSheet.Peek() ||
		s.planAccess != nil && s.planAccess.open.Peek() ||
		s.contents != nil && s.contents.open.Peek() ||
		s.workSheet != nil && s.workSheet.Peek() ||
		s.threadMenu != nil && s.threadMenu.open.Peek() ||
		perHub(s, newThreadWorkUI).sheet.Peek() ||
		s.message != nil && s.message.open.Peek() ||
		s.tool != nil && s.tool.open.Peek() ||
		perHub(s, newAutomationsUI).form.Peek() ||
		perHub(s, newExploreUI).form.Peek() ||
		perHub(s, newGroupsUI).choosing.Peek() ||
		perHub(s, newOrderUI).open.Peek() ||
		s.issues != nil && s.issues.sheetOpen() ||
		perHub(s, newPullsUI).sheetOpen() || perHub(s, newDiffsUI).sheetOpen() ||
		perHub(s, newSettingsUI).models.Peek() ||
		perHub(s, newDriveUI).newSheet.Peek() || perHub(s, newDriveUI).fileSheet.Peek() ||
		perHub(s, newFilesUI).sheet.Peek() || perHub(s, newShellsUI).menu.Peek()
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
		s.openFile(threadID, path, line)
		return ""
	}
	s.MarkdownOpts.WrapCode = true
	s.MarkdownOpts.InlineLink = s.inlineReplyActions(st)
	s.MarkdownOpts.CodeLink = func(code string) (string, bool) {
		if dest, ok := st.ThreadCodeLink(code); ok {
			return dest, true
		}
		if state.LooksLikeFilePath(code) && s.filesThread(st) != "" {
			return "file:" + code, true
		}
		return "", false
	}
	s.MarkdownOpts.Resolve = func(in parser.Inline) (string, bool) {
		if ui.Untrack(func() string { return s.currentChatThreadID(st) }) == "" {
			return "", false // #123 is of a chat's repository.
		}
		return state.PullLink(in)
	}
	s.MarkdownOpts.OnLink = func(dest string) {
		if ref, message, ok := state.ParseThreadLinkTarget(dest); ok {
			targetID := ref
			if resolved, found := st.ResolveThreadRef(ref); found {
				targetID = resolved
			}
			mygo.Haptics.Selection()
			s.OpenThreadAt(st, targetID, message)
			return
		}
		chat := s.currentChatThreadID(st)
		if st.FollowPullLink(c.Now(), chat, dest, func() bool { return s.currentChatThreadID(st) == chat }, func(id string) {
			mygo.Haptics.Selection()
			s.openPage(pullsPage, id)
		}, func(url string) { c.OpenURL(url) }) {
			return
		}
		if s.OpenLink(st, dest) || s.openFileLink(st, dest) {
			return
		}
		if id := s.currentChatThreadID(st); id != "" && serverLink(dest) > 0 {
			s.openServerLink(st, id, dest)
			return
		}
		if state.IsWebLink(dest) && !phoneOpens(dest) {
			st.PushToast(state.ToastInfo, "The phone can't open this link", "It leads to a server on the machine that it is from.")
			return
		}
		if state.IsWebLink(dest) {
			c.OpenURL(dest)
		}
	}
}

// OnScreenThreadID returns the thread whose chat is on the screen, or "".
func (s *Shell) OnScreenThreadID(st *state.AppState) string { return s.currentChatThreadID(st) }

func (s *Shell) openThread(st *state.AppState, threadID string) { s.OpenThreadAt(st, threadID, "") }

// OpenThreadAt opens a thread's chat at a message, or at its end without one.
func (s *Shell) OpenThreadAt(st *state.AppState, threadID, messageID string) {
	st.ClearPendingMessageJump(threadID)
	if messageID != "" {
		st.JumpToMessage(threadID, messageID)
	} else if threadID == s.ActiveThreadID && s.ChatScroll != nil {
		// Shown already, as when its notification is tapped: a chat opens at
		// its newest message.
		s.ChatScroll.ScrollTo(0, math.MaxFloat32)
	}
	if s.currentChatThreadID(st) == "" {
		picks := s.picks()
		s.replaced = &picks
		s.noteNewStart(st)
	}
	s.ActiveThreadID = threadID
	s.LastThreadID = threadID
	s.ComposingNew = false
	s.takeSettings(st, threadID)
	st.ReadRollbackUndo(threadID)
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
		s.DraftProjectID = th.ProjectID // none, for a chat without a project
	}
}

// chooseNewThread is startNewThread for a button that says so: the user is about to
// type, so the keyboard comes up.
func (s *Shell) chooseNewThread(st *state.AppState) {
	s.typeNew = true
	s.startNewThread(st)
}

func (s *Shell) startNewThread(st *state.AppState) {
	s.ActiveThreadID = ""
	s.ComposingNew = true
	inThread := s.DraftSettingsOf != ""
	s.forgetPicks()
	if (inThread || s.DraftProjectID == "") && s.resumeNewStart(st) {
		// What waits in it goes on where it was.
	} else if s.LastThreadID == "" && s.DraftProjectID == "" { // else that of the chat the user is in
		if p := st.NewThreadStart(); p != nil {
			s.DraftHostID, s.DraftProjectID = p.HostID, p.ProjectID
		}
	}
	s.touch()
}

// chatTabThreadID is the thread of the Chat tab, or "" for a new chat. While its
// chat is on the screen it stays, also if the hub's lists leave it out, as they do
// once it is archived.
func (s *Shell) chatTabThreadID(st *state.AppState) string {
	if id := s.LastThreadID; id != "" {
		shown := s.at.tab == TabChat && s.at.root() && s.at.last == id && !state.IsPendingLaunchID(id)
		if _, ok := chatThread(st, id); ok || shown {
			return id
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
		threadsRes   protocol.ThreadListResult
		projectsRes  protocol.ProjectListResult
		projectsRead uint64
		captainsRes  protocol.CaptainListResult
		provRes      protocol.ProviderListResult
		sbProvRes    protocol.SandboxProvidersResult

		gotThreads, gotProjects, gotCaptains, gotProv, gotSBProv bool
	)
	cachePath := ""
	if s != nil {
		cachePath = s.ProviderCachePath()
	}
	hubKey := mobileHubCacheKey(st)
	runOnHub(st, func(ctx context.Context, hub state.Backend) error {
		if r, err := hub.ListThreads(ctx, protocol.ThreadListParams{Limit: 500}); err == nil {
			threadsRes, gotThreads = r, true
		}
		projectsRead = st.StartProjectRead()
		if r, err := hub.ListProjects(ctx, protocol.ProjectListParams{}); err == nil {
			projectsRes, gotProjects = r, true
		}
		if r, err := hub.ListCaptains(ctx); err == nil {
			captainsRes, gotCaptains = r, true
		}
		if r, err := hub.ListProviders(ctx); err == nil {
			provRes, gotProv = r, true
			if cachePath != "" && len(r.Providers) > 0 {
				_ = client.SaveProviderCache(cachePath, hubKey, r.Providers)
			}
		}
		if err := hub.Call(ctx, protocol.MethodSandboxProviders, nil, &sbProvRes); err == nil {
			gotSBProv = true
		}
		return nil
	}, func(_ error) {
		if gotThreads {
			st.ShowThreads(threadsRes.Threads)
			st.SyncPendingThreadFlags()
		}
		if gotProjects {
			st.ShowProjects(projectsRead, projectsRes)
		}
		if gotCaptains {
			st.ShowCaptains(captainsRes.Captains)
		}
		if gotProv {
			st.SetProviders(provRes.Providers)
		}
		if gotSBProv {
			st.SandboxProviders = sbProvRes.Providers
		}
		st.Touch(state.DomainThreads, state.DomainData)
		epoch := st.HubEpoch()
		st.LoadMachines(true, func() {
			if s == nil || st.HubEpoch() != epoch {
				return
			}
			if s.Refreshing != nil {
				s.Refreshing.Set(false)
			}
			s.MachinesFetched = true
			s.MachinesLoading = false
			s.touch()
		})
	})
	if st.Hubs != nil {
		st.RefreshHubs()
	}
}

func runBackend(st *state.AppState, call func(ctx context.Context) error, onDone func(err error)) {
	runBackendWithTimeout(st, 15*time.Second, call, onDone)
}

// runBackendWithTimeout makes a call off the UI thread, then runs onDone on it.
// Without a backend the call isn't made, and onDone hears that it failed.
func runBackendWithTimeout(st *state.AppState, timeout time.Duration, call func(ctx context.Context) error, onDone func(err error)) {
	if st == nil || call == nil {
		return
	}
	if st.Backend == nil {
		call = func(context.Context) error { return state.ErrBackendUnavailable }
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
	runOnHub(st, func(ctx context.Context, hub state.Backend) error {
		var err error
		res, err = hub.UpdateProviderCLI(ctx, protocol.ProviderUpdateCLIParams{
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
		var after protocol.CLIUpdateStatus
		if res != nil {
			after = res.Status
		}
		st.PushCLIUpdated(theme.LabName(u.Provider), u, after)
		if len(st.OutdatedCLIUpdates()) == 0 {
			st.ShowCLIUpdatePopup = false
		}
	})
}

func renderCLIUpdateSheet(st *state.AppState, s *Shell) {
	c := ui.Current()
	Sheet(s, s.cliUpdateSheetSig, SheetSpec{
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
					if all := st.AutoUpdatableCLIs(); len(all) >= 2 {
						Button("cli-upd-all", ButtonSpec{Variant: ButtonPrimary, Label: "Update all"}).
							Style(style.Width(style.Fill), style.Margin(16, 0, 0, 0)).
							OnClick(func() {
								mygo.Haptics.Light()
								for _, u := range all {
									runMobileCLIUpdate(st, u, st.CLIUpdateNeedsIdle[st.CLIUpdateKey(u.HostID, u.Provider)])
								}
							})
					}
				})
			})
		})
	})
}

// cliUpdateHostName names the machine of a CLI as the rest of the app does. The
// update's own name for it is what the machine calls itself.
func cliUpdateHostName(st *state.AppState, u protocol.CLIUpdateStatus) string {
	if _, ok := st.HostByID(u.HostID); ok || u.HostName == "" || !st.IsRemoteHost(u.HostID) {
		return st.HostDisplayName(u.HostID)
	}
	return u.HostName
}

// renderCLIUpdateRow builds one outdated CLI in the update sheet: what and
// where it is, the version step, and its one action.
func renderCLIUpdateRow(st *state.AppState, p theme.Palette, c *ui.Context, u protocol.CLIUpdateStatus) {
	key := st.CLIUpdateKey(u.HostID, u.Provider)
	busy := st.CLIUpdateBusy[key]
	needsIdle := st.CLIUpdateNeedsIdle[key]
	errMsg := st.CLIUpdateError[key]

	where := cliUpdateHostName(st, u)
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
					Label(Meta, u.Manual, theme.Roles.TextMuted).Style(style.Padding(0, 0, 0, 4))
				}
				if cmd := state.ManualCLICommand(u); u.Manual != "" && cmd != "" {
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
							Label(Mono, cmd, theme.Roles.TextSecondary).Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Padding(8, 0))
							Button("cli-copy-"+key, ButtonSpec{
								Variant:     ButtonGhost,
								Compact:     true,
								Icon:        "doc.on.doc",
								AccessLabel: "Copy command",
							}).OnClick(func() {
								mygo.Haptics.Selection()
								c.WriteClipboard(cmd)
								st.PushToast(state.ToastSuccess, "Command copied", cmd)
							})
						})
				}
				if needsIdle {
					Notice(theme.ToneWarning, "Runs are active on this server. The update can wait for them to end.")
				}
				if errMsg != "" {
					Notice(theme.ToneDanger, errMsg)
				}
				if u.Manual == "" && needsIdle {
					lbl := "Update when idle"
					if busy {
						lbl = "Updating…"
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
