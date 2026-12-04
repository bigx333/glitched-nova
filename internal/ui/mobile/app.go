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
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	umobile "github.com/egoist/mygo/ui/mobile"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// Top-level bottom navigation tab indices.
const (
	TabInbox    = 0
	TabChat     = 1
	TabAgents   = 2
	TabMachines = 3
)

// Shell holds persistent, mygo-vet-safe UI state for the mobile navigation
// shell, composer, bottom sheets, onboarding/pairing form, and takeover drafts.
// Strictly zero transient ui.Element or *ui.Context values are stored.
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
	ProjectSheetOpen    bool
	HubPairSheetOpen    bool
	NewSandboxSheetOpen bool
	NewCaptainSheetOpen bool
	SnoozeSheetOpen     bool
	CLIUpdateSheetOpen  bool

	// Composer & thread chat state.
	DraftText           string
	ComposerHandle      ui.Handle
	DraftProviderID     string
	DraftModelID        string
	DraftEffort         protocol.ReasoningEffort
	DraftSpeed          protocol.ModelSpeed
	SpeedChangedAt      time.Time
	DraftPermission     protocol.PermissionMode
	DraftHostID         string
	DraftProjectID      string
	ModelProviderFilter string
	Sending             bool
	MessagesLoaded      map[string]bool
	MessagesLoading     map[string]bool
	PromptSuggestionLoaded  map[string]bool
	PromptSuggestionLoading map[string]bool
	ChatScroll         ui.ScrollState
	MarkdownOpts       markdown.Options
	markdownBoundState *state.AppState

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
	ProjectGHScroll        ui.ScrollState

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
	ProjectBrowseScroll        ui.ScrollState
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
	ClarifySelected  map[string]map[string]bool
	ClarifyOther     map[string]*string
	ClarifyUseOther  map[string]bool
	ClarifyStep      map[string]int
	ClarifyActiveIdx map[string]int
	// TakeoverMinimized collapses a thread's takeover card to a one-line
	// bar (threadID -> minimized). Cleared once the thread has no pending request.
	TakeoverMinimized map[string]bool
	ExpandedItems    map[string]bool
	NotifPreviews    state.PlainPreviewCache
	UserMarkdown     state.UserMarkdownCache
	EnvDrafts        map[string]*string
	EnvRevealed      map[string]bool
	EnvScopes        map[string]protocol.EnvVarScope

	// Inbox search, activity bucket, snooze target, scroll, pull-to-refresh, and swipe states.
	SearchQuery          string
	ActivityBucket       string // "" / "inbox" | "working" | "snoozed" | "settled"
	SnoozeTargetThreadID string
	InboxScroll          ui.ScrollState
	Refresh              ui.RefreshState
	SwipeStates          map[string]*umobile.SwipeState

	// Agents & Machines state.
	AgentsScroll    ui.ScrollState
	MachinesScroll  ui.ScrollState
	MachinesFetched bool
	MachinesLoading bool
	HubsFetched     bool
	SandboxBusy     map[string]bool

	// Hub onboarding & pairing sheet form state.
	HubConnectMode   int // 0=Pair with code, 1=URL + Token
	HubURL           string
	HubPairingCode   string
	HubToken         string
	HubTokenHeader   string
	HubName          string
	HubTokenRevealed bool
	HubConnectBusy   bool
	HubStatusMsg     string
	HubStatusIsErr   bool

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
}

// NewShell returns an initialized mobile Shell with Glitched Nova defaults.
func NewShell() *Shell {
	return &Shell{
		ActiveTab:          TabInbox,
		DraftPermission:    protocol.PermissionSupervised,
		MessagesLoaded:     make(map[string]bool),
		MessagesLoading:    make(map[string]bool),
		PromptSuggestionLoaded:  make(map[string]bool),
		PromptSuggestionLoading: make(map[string]bool),
		ClarifySelected:  make(map[string]map[string]bool),
		ClarifyOther:     make(map[string]*string),
		ClarifyUseOther:  make(map[string]bool),
		ClarifyStep:      make(map[string]int),
		ClarifyActiveIdx: make(map[string]int),
		TakeoverMinimized: make(map[string]bool),
		ExpandedItems:    make(map[string]bool),
		EnvDrafts:        make(map[string]*string),
		EnvRevealed:        make(map[string]bool),
		EnvScopes:          make(map[string]protocol.EnvVarScope),
		SwipeStates:          make(map[string]*umobile.SwipeState),
		SandboxBusy:          make(map[string]bool),
		NewSandboxProvider:   protocol.SandboxProviderBoat,
		NewSandboxSize:       "default",
		NewCaptainPermission: protocol.PermissionSupervised,
		NewCaptainEffort:     protocol.EffortMedium,
		NewCaptainSpeed:      protocol.ModelSpeedStandard,
		NewCaptainHostProvs:  make(map[string]bool),
		MarkdownOpts: markdown.Options{
			WrapCode: true,
		},
	}
}

func (s *Shell) ensureMaps() {
	if s.MessagesLoaded == nil {
		s.MessagesLoaded = make(map[string]bool)
	}
	if s.MessagesLoading == nil {
		s.MessagesLoading = make(map[string]bool)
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
	if s.ClarifyActiveIdx == nil {
		s.ClarifyActiveIdx = make(map[string]int)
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
	if s.EnvScopes == nil {
		s.EnvScopes = make(map[string]protocol.EnvVarScope)
	}
	if s.SwipeStates == nil {
		s.SwipeStates = make(map[string]*umobile.SwipeState)
	}
	if s.SandboxBusy == nil {
		s.SandboxBusy = make(map[string]bool)
	}
	if s.DraftPermission == "" {
		s.DraftPermission = protocol.PermissionSupervised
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

// RootView renders the complete Glitched Nova mobile experience: either the
// first-launch Hub pairing onboarding flow or the 4-tab navigation shell with
// pushed thread detail screens and bottom sheets.
func RootView(c *ui.Context, st *state.AppState, s *Shell) ui.Element {
	if st == nil {
		st = state.NewAppState(nil)
	}
	if s == nil {
		s = NewShell()
	}
	s.ensureMaps()
	for tid := range s.TakeoverMinimized {
		if len(st.PendingRequestsFor(tid)) == 0 {
			delete(s.TakeoverMinimized, tid)
		}
	}
	s.ensureMarkdownLinks(c, st)
	if s.DataDir != "" && !st.ProvidersLoaded {
		if hk := mobileHubCacheKey(st); hk != s.cachedHubKey {
			s.cachedHubKey = hk
			s.HydrateCachedProviders(st)
		}
	}

	dark := c.Theme().Dark
	switch st.ThemeMode {
	case "dark":
		dark = true
	case "light":
		dark = false
	}
	st.DarkMode = dark

	p := theme.ApplyThemeWithOverrides(c, dark, st.ResolvedThemeOverrides())

	c.Root().Background(p.Canvas)
	st.PruneExpiredToasts(c.Now())

	root := ui.Column(c.Key("mobile-root")).
		Fill().
		Background(p.Canvas)
	theme.NoteGPU(root)

	root.Children(func() {
		if !st.IsRemoteHub() && st.Connection != state.ConnConnected {
			renderOnboarding(c, st, s, p)
			renderMobileToast(c, st, p)
			return
		}

		pushedChat := s.ActiveThreadID != "" || s.ComposingNew
		if pushedChat {
			renderPushedThreadScreen(c, st, s, p)
		} else {
			renderTopLevelShell(c, st, s, p)
		}

		renderMobileToast(c, st, p)
	})

	// Global bottom sheets always mount cleanly at root level.
	renderModelSheet(c, st, s, p)
	renderAccessSheet(c, st, s, p)
	renderProjectHostSheet(c, st, s, p)
	renderHubPairSheet(c, st, s, p)
	renderNewSandboxSheet(c, st, s, p)
	renderNewCaptainSheet(c, st, s, p)
	renderSnoozeSheet(c, st, s, p)
	renderCLIUpdateSheet(c, st, s, p)

	return root
}

func renderPushedThreadScreen(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette) {
	goBack := func() {
		mygo.Haptics.Selection()
		s.ActiveThreadID = ""
		s.ComposingNew = false
		s.ActiveTab = TabInbox
	}

	// Bind Escape / Android system back when no bottom sheet is intercepting it.
	if !s.anySheetOpen() {
		c.OnShortcut(0, ui.KeyEscape, goBack)
	}

	title := "New thread"
	hostName := st.HostDisplayName(s.DraftHostID)
	working := false
	if s.ActiveThreadID != "" {
		if th, ok := st.FindThread(s.ActiveThreadID); ok {
			title = threadDisplayTitle(*th)
			hostName = st.HostDisplayName(th.HostID)
			working = th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != ""
		}
	}

	bg := p.Canvas
	ui.Column(c.Key("mobile-pushed-header")).
		FillWidth().
		Background(bg).
		Shrink(0).
		Children(func() {
			umobile.TopBar(c, umobile.TopBarOptions{
				Title:      title,
				Background: &bg,
				Leading: func() {
					backBtn := ui.Row(c.Key("mobile-back-btn")).
						Size(48, 48).
						Center().
						Radius(24).
						Role(ui.RoleButton).
						Label("Back").
						OnClick(goBack)
					backBtn.Draw(func(pt *ui.Painter, r ui.Rect) {
						var path ui.Path
						cx, cy := r.X+r.W/2, r.Y+r.H/2
						path.MoveTo(cx+4, cy-7).LineTo(cx-4, cy).LineTo(cx+4, cy+7)
						pt.StrokePath(&path, 2, p.Text)
					})
				},
				Trailing: func() {
					ui.Row(c).AlignItems(ui.Center).Gap(6).Padding(0, 12, 0, 0).Children(func() {
						if working {
							ui.Box(c).Size(8, 8).Radius(4).Background(p.Accent)
						}
						if hostName != "" {
							ui.Text(c, hostName).
								FontSize(12).
								TextColor(p.TextMuted).
								MaxLines(1).
								SingleLine()
						}
					})
				},
			})
			ui.Box(c).FillWidth().Height(0.5).Background(p.Border)
		})

	ui.Box(c.Key("mobile-pushed-body")).
		Grow(1).
		Basis(0).
		FillWidth().
		Children(func() {
			renderChatView(c, st, s, p, s.ActiveThreadID, false)
		})
}

func renderTopLevelShell(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette) {
	tabTitles := []string{"Inbox", "Chat", "Agents", "Machines"}
	if s.ActiveTab < 0 || s.ActiveTab >= len(tabTitles) {
		s.ActiveTab = TabInbox
	}
	headerTitle := tabTitles[s.ActiveTab]
	if s.ActiveTab == TabChat {
		if tid := s.chatTabThreadID(st); tid != "" {
			if th, ok := st.FindThread(tid); ok {
				headerTitle = threadDisplayTitle(*th)
			}
		} else {
			headerTitle = "New thread"
		}
	}

	bg := p.Canvas
	ui.Column(c.Key("mobile-top-header")).
		FillWidth().
		Background(bg).
		Shrink(0).
		Children(func() {
			umobile.TopBar(c, umobile.TopBarOptions{
				Title:      headerTitle,
				Background: &bg,
				Leading: func() {
					if s.ActiveTab == TabChat && s.chatTabThreadID(st) != "" {
						ui.Row(c.Key("mobile-chat-new-btn")).
							MinHeight(44).
							PaddingX(10).
							AlignItems(ui.Center).
							Radius(10).
							Role(ui.RoleButton).
							Label("New thread").
							OnClick(func() {
								mygo.Haptics.Selection()
								s.LastThreadID = ""
								s.DraftText = ""
							}).
							Children(func() {
								ui.Text(c, "New").FontSize(14).FontWeight(500).TextColor(p.Accent)
							})
					} else {
						ui.Row(c.Key("mobile-header-logo")).
							Padding(0, 0, 0, 12).
							AlignItems(ui.Center).
							Children(func() {
								theme.AppLogo(c, 24)
							})
					}
				},
				Trailing: func() {
					ui.Row(c.Key("mobile-top-trailing")).
						AlignItems(ui.Center).
						Gap(6).
						Children(func() {
							renderMobileCLIUpdateIcon(c, st, s, p)
							renderHubStatusPill(c, st, s, p)
						})
				},
			})
			ui.Box(c).FillWidth().Height(0.5).Background(p.Border)
		})

	ui.Box(c.Key(fmt.Sprintf("mobile-tab-content-%d", s.ActiveTab))).
		Grow(1).
		Basis(0).
		FillWidth().
		Children(func() {
			switch s.ActiveTab {
			case TabInbox:
				renderInboxTab(c, st, s, p)
			case TabChat:
				renderChatView(c, st, s, p, s.chatTabThreadID(st), true)
			case TabAgents:
				renderAgentsTab(c, st, s, p)
			case TabMachines:
				renderMachinesTab(c, st, s, p)
			}
		})

	ui.Box(c).FillWidth().Height(0.5).Background(p.Border).Shrink(0)
	bar := umobile.BottomBar(c, &s.ActiveTab, navBarButtons(st)...)
	if bar.Changed() {
		mygo.Haptics.Selection()
	}
}

func renderMobileCLIUpdateIcon(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette) {
	if st == nil {
		return
	}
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

	btn := ui.Row(c.Key("mobile-cli-update-icon")).
		Size(36, 36).
		Center().
		Radius(18).
		Background(p.AccentSoft).
		Border(1, p.Accent.Alpha(0.35)).
		Role(ui.RoleButton).
		Label("CLI updates icon").
		Description(desc).
		Tooltip(desc).
		Shrink(0).
		OnClick(func() {
			mygo.Haptics.Selection()
			st.ShowCLIUpdatePopup = true
			s.CLIUpdateSheetOpen = true
		})
	btn.Children(func() {
		if anyBusy {
			theme.Spinner(c, 15, p.Accent)
		} else {
			ui.Box(c).Size(18, 18).Draw(func(pt *ui.Painter, r ui.Rect) {
				var path ui.Path
				cx, cy := r.X+r.W/2, r.Y+r.H/2
				// Downward arrow
				path.MoveTo(cx, cy-5).LineTo(cx, cy+4)
				path.MoveTo(cx-3.5, cy+1).LineTo(cx, cy+4.5).LineTo(cx+3.5, cy+1)
				pt.StrokePath(&path, 1.8, p.Accent)
			})
			ui.Box(c.Key("mobile-cli-update-dot")).
				Absolute().
				Top(4).
				Right(4).
				Size(6, 6).
				Radius(3).
				Background(p.Accent).
				PassThrough()
		}
	})
}

func renderHubStatusPill(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette) {
	dotColor := p.Green
	switch st.Connection {
	case state.ConnReconnecting:
		dotColor = p.Amber
	case state.ConnDisconnected:
		dotColor = p.Red
	}
	label := st.ActiveHubLabel()
	pill := ui.Row(c.Key("mobile-hub-pill")).
		MinHeight(36).
		Padding(6, 10).
		Margin(0, 10, 0, 0).
		Gap(6).
		AlignItems(ui.Center).
		Radius(18).
		Background(p.Surface).
		Border(1, p.Border).
		Role(ui.RoleButton).
		Label("Hub " + label).
		OnClick(func() {
			mygo.Haptics.Selection()
			s.ActiveTab = TabMachines
		})
	pill.Children(func() {
		ui.Box(c).Size(7, 7).Radius(3.5).Background(dotColor).Shrink(0)
		ui.Text(c, label).
			FontSize(12).
			FontWeight(500).
			TextColor(p.Text).
			MaxLines(1).
			SingleLine()
	})
}

func navBarButtons(st *state.AppState) []umobile.BarButton {
	attnCount := 0
	for _, th := range st.Threads {
		if th.Archived || th.ArchivedAt != nil {
			continue
		}
		if th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting || len(st.PendingRequestsFor(th.ID)) > 0 {
			attnCount++
		}
	}
	inboxBadge := ""
	if attnCount > 0 {
		inboxBadge = fmt.Sprintf("%d", attnCount)
	}

	activeAgents := 0
	for _, th := range st.Threads {
		if !th.Archived && (th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != "") {
			activeAgents++
		}
	}
	agentsBadge := ""
	if activeAgents > 0 {
		agentsBadge = fmt.Sprintf("%d", activeAgents)
	}

	return []umobile.BarButton{
		{
			Label: "Inbox",
			Badge: inboxBadge,
			Icon: strokeIcon(func(path *ui.Path, r ui.Rect) {
				// Inbox tray outline
				path.MoveTo(r.X+3, r.Y+6).LineTo(r.X+21, r.Y+6).
					LineTo(r.X+21, r.Y+18).LineTo(r.X+3, r.Y+18).Close()
				path.MoveTo(r.X+3, r.Y+13).LineTo(r.X+8, r.Y+13).
					LineTo(r.X+10, r.Y+15.5).LineTo(r.X+14, r.Y+15.5).
					LineTo(r.X+16, r.Y+13).LineTo(r.X+21, r.Y+13)
			}),
		},
		{
			Label: "Chat",
			Icon: strokeIcon(func(path *ui.Path, r ui.Rect) {
				// Speech bubble
				path.MoveTo(r.X+4, r.Y+5).LineTo(r.X+20, r.Y+5).
					LineTo(r.X+20, r.Y+16).LineTo(r.X+10, r.Y+16).
					LineTo(r.X+5, r.Y+20).LineTo(r.X+5, r.Y+16).
					LineTo(r.X+4, r.Y+16).Close()
			}),
		},
		{
			Label: "Agents",
			Badge: agentsBadge,
			Icon: strokeIcon(func(path *ui.Path, r ui.Rect) {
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
			Label: "Machines",
			Icon: strokeIcon(func(path *ui.Path, r ui.Rect) {
				// Stacked server rack
				path.MoveTo(r.X+4, r.Y+5).LineTo(r.X+20, r.Y+5).
					LineTo(r.X+20, r.Y+11).LineTo(r.X+4, r.Y+11).Close()
				path.MoveTo(r.X+4, r.Y+13).LineTo(r.X+20, r.Y+13).
					LineTo(r.X+20, r.Y+19).LineTo(r.X+4, r.Y+19).Close()
			}),
		},
	}
}

func strokeIcon(build func(path *ui.Path, r ui.Rect)) func(pt *ui.Painter, r ui.Rect, color ui.Color) {
	return func(pt *ui.Painter, r ui.Rect, color ui.Color) {
		var path ui.Path
		build(&path, r)
		pt.StrokePath(&path, 1.8, color)
	}
}

func renderOnboarding(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette) {
	if !s.HubsFetched && st.Hubs != nil {
		s.HubsFetched = true
		st.RefreshHubs()
	}

	ui.Box(c.Key("mobile-onboarding-wrap")).Fill().Children(func() {
		theme.AmbientGlow(c, p.Accent)

		ui.Scroll(c.Key("mobile-onboarding-scroll")).Fill().Children(func() {
			ui.Column(c).
				FillWidth().
				AlignItems(ui.Center).
				Padding(24, 20, 28, 20).
				Children(func() {
					ui.Column(c).
						FillWidth().
						MaxWidth(440).
						Gap(20).
						Children(func() {
							ui.Column(c).FillWidth().Gap(10).Children(func() {
								theme.AppLogo(c, 52)
								ui.Text(c, "Connect to Glitched Nova").
									FontSize(26).
									FontWeight(700).
									TextColor(p.Text).
									Role(ui.RoleHeading).
									Level(1)
								ui.Text(c, "Pair with your remote VPS or Mac hub to run agents from your phone.").
									FontSize(14).
									TextColor(p.TextMuted)
							})

							renderHubConnectForm(c, st, s, p, "onboard", false)

							if len(st.SavedHubs) > 0 {
								ui.Column(c).FillWidth().Gap(8).Padding(8, 0, 0, 0).Children(func() {
									ui.Text(c, "Saved hubs").
										FontSize(13).
										FontWeight(500).
										TextColor(p.TextMuted)
									ui.Column(c).
										FillWidth().
										Background(p.Surface).
										Radius(14).
										Border(1, p.Border).
										Dividers(0.5, p.Border).
										Clip().
										Children(func() {
											for _, h := range st.SavedHubs {
												hub := h
												sub := hub.Address
												if sub == "" {
													sub = hub.Hostname
												}
												if umobile.ListRow(c.Key("onboard-saved-"+hub.ID), umobile.RowOptions{
													Title:      nonEmpty(hub.Name, hub.ID),
													Subtitle:   sub,
													Disclosure: true,
												}).Clicked() {
													switchHub(st, s, hub.ID)
												}
											}
										})
								})
							}
						})
				})
		})
	})
}

func renderHubConnectForm(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette, prefix string, inSheet bool) {
	ui.Column(c.Key(prefix+"-hub-form")).FillWidth().Gap(14).Children(func() {
		// Connected segmented mode switcher (Pair with code vs URL + Token).
		renderSegmentedControl(c, prefix+"-mode", p, s.HubConnectMode, []string{"Pair with code", "URL + Token"}, func(idx int) {
			s.HubConnectMode = idx
		})

		// Hub URL input
		ui.Column(c).FillWidth().Gap(6).Children(func() {
			ui.Text(c, "Hub URL").FontSize(13).FontWeight(500).TextColor(p.TextMuted)
			ui.TextInput(c.Key(prefix+"-url"), &s.HubURL).
				FillWidth().
				MinHeight(48).
				Padding(12, 14).
				Radius(12).
				Background(p.Surface).
				Border(1, p.Border).
				FontSize(15).
				Placeholder("https://vps.tailnet:3773").
				Keyboard(ui.KeyboardURL).
				Capitalize(ui.CapitalizeNone).
				Autocorrect(false).
				Label("Hub URL")
		})

		if s.HubConnectMode == 0 {
			ui.Column(c).FillWidth().Gap(6).Children(func() {
				ui.Text(c, "Pairing code").FontSize(13).FontWeight(500).TextColor(p.TextMuted)
				ui.TextInput(c.Key(prefix+"-code"), &s.HubPairingCode).
					FillWidth().
					MinHeight(48).
					Padding(12, 14).
					Radius(12).
					Background(p.Surface).
					Border(1, p.Border).
					FontSize(15).
					Placeholder("NOVA-XXXX-XXXX").
					Capitalize(ui.CapitalizeCharacters).
					Autocorrect(false).
					Label("Pairing code")
			})
		} else {
			ui.Column(c).FillWidth().Gap(6).Children(func() {
				ui.Text(c, "Access token").FontSize(13).FontWeight(500).TextColor(p.TextMuted)
				ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					tokIn := ui.TextInput(c.Key(prefix+"-token"), &s.HubToken).
						Grow(1).
						Basis(0).
						MinHeight(48).
						Padding(12, 14).
						Radius(12).
						Background(p.Surface).
						Border(1, p.Border).
						FontSize(15).
						Placeholder("Bearer token").
						Capitalize(ui.CapitalizeNone).
						Autocorrect(false).
						Label("Access token")
					if !s.HubTokenRevealed {
						tokIn.Password()
					}
					toggleLbl := "Show"
					if s.HubTokenRevealed {
						toggleLbl = "Hide"
					}
					ui.Row(c.Key(prefix+"-token-toggle")).
						MinHeight(48).
						MinWidth(56).
						PaddingX(12).
						Center().
						Radius(12).
						Background(p.Surface).
						Border(1, p.Border).
						Role(ui.RoleButton).
						Label(toggleLbl + " token").
						OnClick(func() {
							s.HubTokenRevealed = !s.HubTokenRevealed
						}).
						Children(func() {
							ui.Text(c, toggleLbl).FontSize(13).FontWeight(500).TextColor(p.TextMuted)
						})
				})
			})
		}

		ui.Column(c).FillWidth().Gap(6).Children(func() {
			ui.Text(c, "Hub name (optional)").FontSize(13).FontWeight(500).TextColor(p.TextMuted)
			ui.TextInput(c.Key(prefix+"-name"), &s.HubName).
				FillWidth().
				MinHeight(48).
				Padding(12, 14).
				Radius(12).
				Background(p.Surface).
				Border(1, p.Border).
				FontSize(15).
				Placeholder("Production VPS").
				Label("Hub name")
		})

		if s.HubStatusMsg != "" {
			msgColor := p.Green
			if s.HubStatusIsErr {
				msgColor = p.Red
			}
			ui.Text(c, s.HubStatusMsg).FontSize(13).TextColor(msgColor)
		}

		btnLabel := "Connect"
		if s.HubConnectBusy {
			btnLabel = "Connecting…"
		}
		connectBtn := ui.Row(c.Key(prefix+"-connect-btn")).
			FillWidth().
			MinHeight(48).
			Center().
			Radius(12).
			Background(p.Accent).
			Role(ui.RoleButton).
			Label(btnLabel).
			OnClick(func() {
				submitHubConnect(st, s, inSheet)
			})
		if s.HubConnectBusy {
			connectBtn.Disabled(true).Opacity(0.55)
		}
		connectBtn.Children(func() {
			ui.Text(c, btnLabel).FontSize(15).FontWeight(600).TextColor(p.AccentText)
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
		return
	}
	addr := strings.TrimSpace(s.HubURL)
	if addr == "" {
		s.HubStatusMsg = "Enter a hub URL to connect."
		s.HubStatusIsErr = true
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
		}
		s.MachinesFetched = false
		s.HydrateCachedProviders(st)
		st.RefreshHubs()
		refreshAll(st, s)
	})
}

func switchHub(st *state.AppState, s *Shell, hubID string) {
	if st == nil || st.Hubs == nil || st.HubSwitching || hubID == "" {
		return
	}
	st.HubSwitching = true
	s.HubStatusMsg = ""
	s.HubStatusIsErr = false
	runHub(st, func(ctx context.Context) error {
		return st.Hubs.SwitchHub(ctx, hubID)
	}, func(err error) {
		st.HubSwitching = false
		if err != nil {
			s.HubStatusMsg = err.Error()
			s.HubStatusIsErr = true
			st.PushToast(state.ToastError, "Switch failed", err.Error())
			mygo.Haptics.Error()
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
		s.PromptSuggestionLoaded = make(map[string]bool)
		s.PromptSuggestionLoading = make(map[string]bool)
		s.resetProjectSheetCache()
		s.HydrateCachedProviders(st)
		st.RefreshHubs()
		refreshAll(st, s)
	})
}

func renderSegmentedControl(c *ui.Context, key string, p theme.Palette, selected int, labels []string, onSelect func(int)) {
	ui.Row(c.Key(key)).
		FillWidth().
		Padding(3).
		Gap(2).
		Radius(12).
		Background(p.Surface).
		Border(1, p.Border).
		Children(func() {
			for i, lbl := range labels {
				idx := i
				active := selected == idx
				seg := ui.Row(c.Key(fmt.Sprintf("%s-%d", key, idx))).
					Grow(1).
					Basis(0).
					MinHeight(40).
					Center().
					Radius(9).
					Role(ui.RoleTab).
					Label(lbl).
					Checked(active).
					OnClick(func() {
						if selected != idx {
							mygo.Haptics.Selection()
							if onSelect != nil {
								onSelect(idx)
							}
						}
					})
				if active {
					seg.Background(p.Accent)
				}
				seg.Children(func() {
					col := p.TextMuted
					if active {
						col = p.AccentText
					}
					ui.Text(c, lbl).FontSize(13).FontWeight(500).TextColor(col).SingleLine()
				})
			}
		})
}

func (s *Shell) clarifyOtherPtr(key string) *string {
	if p, ok := s.ClarifyOther[key]; ok && p != nil {
		return p
	}
	v := ""
	s.ClarifyOther[key] = &v
	return &v
}

func (s *Shell) envDraftPtr(key, defaultVal string) *string {
	if p, ok := s.EnvDrafts[key]; ok && p != nil {
		return p
	}
	v := defaultVal
	s.EnvDrafts[key] = &v
	return &v
}

func renderMobileToast(c *ui.Context, st *state.AppState, p theme.Palette) {
	reduceMotion := c.Preferences().ReduceMotion
	now := c.Now()

	if len(st.Toasts) > 0 {
		latest := st.Toasts[len(st.Toasts)-1]
		if !latest.ExpiresAt.IsZero() {
			if rem := latest.ExpiresAt.Sub(now); rem > 0 {
				c.After(rem)
			}
		}
	}

	// Keep the pass-through toast slot mounted even when empty so enter and
	// exit animations play cleanly for the first and last toast.
	ui.Box(c.Key("mobile-toast-slot")).
		Absolute().
		Top(12).
		Left(16).
		Right(16).
		PassThrough().
		Children(func() {
			if len(st.Toasts) == 0 {
				return
			}
			latest := st.Toasts[len(st.Toasts)-1]
			dotColor := p.Accent
			switch latest.Kind {
			case state.ToastSuccess:
				dotColor = p.Green
			case state.ToastWarning:
				dotColor = p.Amber
			case state.ToastError:
				dotColor = p.Red
			}
			toast := ui.Row(c.Key("mobile-toast-"+latest.ID)).
				FillWidth().
				Padding(10, 14).
				Gap(10).
				AlignItems(ui.Center).
				Radius(14).
				Shadow(0, 4, 14, 0, ui.RGBA(0, 0, 0, 0.22)).
				OnClick(func() {
					st.DismissToast(latest.ID)
				})
			theme.Frosted(c, toast, p)
			if !reduceMotion {
				toast.Transition(ui.ElementTransition{
					Duration:     220 * time.Millisecond,
					Ease:         theme.EaseOut,
					ExitDuration: 160 * time.Millisecond,
					ExitEase:     theme.Ease,
					Enter: &ui.Motion{
						Y:       -16,
						Scale:   0.95,
						Opacity: 0,
					},
					Exit: &ui.Motion{
						Y:       -12,
						Scale:   0.96,
						Opacity: 0,
					},
				})
			}
			toast.Children(func() {
				ui.Box(c).Size(8, 8).Radius(4).Background(dotColor).Shrink(0)
				ui.Column(c).Grow(1).Basis(0).Gap(1).Children(func() {
					if latest.Title != "" {
						ui.Text(c, latest.Title).FontSize(13).FontWeight(600).TextColor(p.Text).MaxLines(1)
					}
					if latest.Body != "" {
						ui.Text(c, latest.Body).FontSize(12).TextColor(p.TextMuted).MaxLines(2)
					}
				})
			})
		})
}

func (s *Shell) anySheetOpen() bool {
	return s.ModelSheetOpen || s.AccessSheetOpen || s.ProjectSheetOpen ||
		s.HubPairSheetOpen || s.NewSandboxSheetOpen || s.NewCaptainSheetOpen ||
		s.SnoozeSheetOpen || s.CLIUpdateSheetOpen
}

func (s *Shell) ensureMarkdownLinks(c *ui.Context, st *state.AppState) {
	if s == nil || st == nil {
		return
	}
	if s.markdownBoundState == st && s.MarkdownOpts.CodeLink != nil && s.MarkdownOpts.OnLink != nil {
		return
	}
	s.markdownBoundState = st
	services := c.Services()
	s.MarkdownOpts.WrapCode = true
	s.MarkdownOpts.CodeLink = func(code string) (string, bool) {
		if ref, ok := state.ParseThreadLink(code); ok {
			return "thread:" + ref, true
		}
		if id, ok := st.ResolveKnownThreadRef(code); ok {
			return "thread:" + id, true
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
		if strings.HasPrefix(dest, "http://") || strings.HasPrefix(dest, "https://") || strings.HasPrefix(dest, "mailto:") {
			services.OpenURL(dest)
		}
	}
}

func (s *Shell) openThread(st *state.AppState, threadID string) {
	s.ActiveThreadID = threadID
	s.LastThreadID = threadID
	s.ComposingNew = false
	if th, ok := st.FindThread(threadID); ok {
		if th.ProviderID != "" {
			s.DraftProviderID = th.ProviderID
		}
		if th.ModelID != "" {
			s.DraftModelID = th.ModelID
		}
		if th.Effort != "" {
			s.DraftEffort = th.Effort
		}
		s.DraftSpeed = th.Speed
		if th.PermissionMode != "" && th.PermissionMode != protocol.PermissionPlan {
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
	ensureThreadMessages(st, s, threadID, false)
}

func (s *Shell) startNewThread(st *state.AppState) {
	s.ActiveThreadID = ""
	s.ComposingNew = true
	s.DraftText = ""
	s.DraftSpeed = protocol.ModelSpeedStandard
	if s.DraftProviderID == "" && st != nil && st.Preferences.DefaultProviderID != "" {
		s.DraftProviderID = st.Preferences.DefaultProviderID
	}
	if s.DraftModelID == "" && st != nil && st.Preferences.DefaultModelID != "" {
		s.DraftModelID = st.Preferences.DefaultModelID
	}
}

func (s *Shell) chatTabThreadID(st *state.AppState) string {
	if s.LastThreadID != "" {
		if _, ok := st.FindThread(s.LastThreadID); ok {
			return s.LastThreadID
		}
	}
	return ""
}

// refreshAll refreshes threads, projects, captains, providers, hosts, sandboxes,
// and saved hubs from the active backend, clearing s.Refresh.Refreshing on completion.
func refreshAll(st *state.AppState, s *Shell) {
	if st == nil || st.Backend == nil {
		if s != nil {
			s.Refresh.Refreshing = false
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
			st.Hosts = hostsRes.Hosts
		}
		if gotSBProv {
			st.SandboxProviders = sbProvRes.Providers
		}
		if gotSBList {
			st.Sandboxes = sbListRes.Sandboxes
		}
		if s != nil {
			s.Refresh.Refreshing = false
			s.MachinesFetched = true
			s.MachinesLoading = false
		}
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

func renderCLIUpdateSheet(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette) {
	services := c.Services()
	outdated := st.OutdatedCLIUpdates()
	wantOpen := st.ShowCLIUpdatePopup && len(outdated) > 0
	s.CLIUpdateSheetOpen = wantOpen

	bg := p.Surface
	umobile.Sheet(c, &s.CLIUpdateSheetOpen, umobile.SheetOptions{
		Detents:    []float32{0.78},
		Background: &bg,
		Label:      "CLI updates available",
	}, func() {
		ui.Column(c).Fill().Padding(6, 16, 16, 16).Gap(12).Children(func() {
			ui.Column(c).FillWidth().Gap(3).Children(func() {
				ui.Text(c, "CLI updates available").FontSize(18).FontWeight(600).TextColor(p.Text)
				ui.Text(c, "Newer provider CLIs are available across your connected servers.").FontSize(13).TextColor(p.TextMuted)
			})

			ui.Scroll(c.Key("mobile-cli-updates-scroll")).Grow(1).Basis(0).FillWidth().Children(func() {
				ui.Column(c).FillWidth().Gap(10).Children(func() {
					for _, item := range outdated {
						u := item
						key := st.CLIUpdateKey(u.HostID, u.Provider)
						hostName := nonEmpty(u.HostName, st.HostDisplayName(u.HostID))
						labName := theme.LabName(u.Provider)
						verDiff := formatCLIVersionDiff(u.Installed, u.Latest)
						busy := st.CLIUpdateBusy[key]
						needsIdle := st.CLIUpdateNeedsIdle[key]
						errMsg := st.CLIUpdateError[key]

						ui.Column(c.Key("cli-upd-card-"+key)).
							FillWidth().
							Padding(12).
							Gap(10).
							Radius(14).
							Background(p.Canvas).
							Border(1, p.Border).
							Children(func() {
								ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(10).Children(func() {
									ui.Row(c).Grow(1).Basis(0).AlignItems(ui.Center).Gap(10).Children(func() {
										theme.ProviderTile(c, u.Provider, 28)
										ui.Column(c).Grow(1).Basis(0).Gap(2).Children(func() {
											ui.Text(c, labName).FontSize(14).FontWeight(600).TextColor(p.Text).SingleLine()
											ui.Text(c, hostName).FontSize(12).TextColor(p.TextMuted).SingleLine()
										})
									})
									if verDiff != "" {
										ui.Row(c).
											Padding(4, 8).
											Radius(999).
											Background(p.AccentSoft).
											Shrink(0).
											Children(func() {
												ui.Text(c, verDiff).FontSize(11.5).FontWeight(600).TextColor(p.AccentInk).SingleLine()
											})
									}
								})

								if u.Manual != "" {
									ui.Box(c).
										FillWidth().
										Padding(8, 10).
										Radius(8).
										Background(p.CodeBg).
										Border(1, p.Border).
										Children(func() {
											ui.Text(c, u.Manual).FontSize(12).Font("monospace").TextColor(p.Text).MaxLines(2)
										})
								}

								if needsIdle {
									ui.Text(c, "Runs are active on this server. Schedule update when idle.").FontSize(12).TextColor(p.Amber)
								}
								if errMsg != "" {
									ui.Text(c, errMsg).FontSize(12).TextColor(p.Red)
								}

								ui.Row(c).FillWidth().Gap(8).Children(func() {
									if u.Manual != "" {
										manualCmd := u.Manual
										ui.Row(c.Key("cli-copy-"+key)).
											Grow(1).
											Basis(0).
											MinHeight(44).
											Center().
											Radius(10).
											Background(p.SurfaceHover).
											Border(1, p.Border).
											Role(ui.RoleButton).
											Label("Copy command").
											OnClick(func() {
												mygo.Haptics.Selection()
												services.WriteClipboard(manualCmd)
												st.PushToast(state.ToastSuccess, "Command copied", manualCmd)
											}).
											Children(func() {
												ui.Text(c, "Copy command").FontSize(13).FontWeight(600).TextColor(p.Text).SingleLine()
											})
									} else if needsIdle {
										lbl := "Update when idle"
										if busy {
											lbl = "Scheduling…"
										}
										ui.Row(c.Key("cli-idle-"+key)).
											Grow(1).
											Basis(0).
											MinHeight(44).
											Center().
											Radius(10).
											Background(p.Amber.Alpha(0.18)).
											Border(1, p.Amber.Alpha(0.5)).
											Role(ui.RoleButton).
											Label("Update when idle").
											Disabled(busy).
											OnClick(func() {
												mygo.Haptics.Selection()
												runMobileCLIUpdate(st, u, true)
											}).
											Children(func() {
												ui.Text(c, lbl).FontSize(13).FontWeight(600).TextColor(p.Amber).SingleLine()
											})
									} else {
										lbl := "Update"
										if busy {
											lbl = "Updating…"
										}
										btn := ui.Row(c.Key("cli-upd-btn-"+key)).
											Grow(1).
											Basis(0).
											MinHeight(44).
											Center().
											Radius(10).
											Background(p.Accent).
											Role(ui.RoleButton).
											Label("Update").
											Disabled(busy).
											OnClick(func() {
												mygo.Haptics.Light()
												runMobileCLIUpdate(st, u, false)
											})
										if busy {
											btn.Opacity(0.55)
										}
										btn.Children(func() {
											ui.Text(c, lbl).FontSize(13).FontWeight(600).TextColor(p.AccentText).SingleLine()
										})
									}
								})
							})
					}
				})
			})

			ui.Row(c.Key("cli-upd-dismiss")).
				FillWidth().
				MinHeight(46).
				Center().
				Radius(12).
				Background(p.SurfaceHover).
				Border(1, p.Border).
				Role(ui.RoleButton).
				Label("Dismiss").
				OnClick(func() {
					mygo.Haptics.Selection()
					s.CLIUpdateSheetOpen = false
					st.DismissCLIUpdatePopup()
				}).
				Children(func() {
					ui.Text(c, "Dismiss").FontSize(14).FontWeight(600).TextColor(p.TextMuted).SingleLine()
				})
		})
	})

	// Closing the sheet by swiping down or tapping the scrim keeps the quiet
	// header update icon visible; only tapping "Dismiss" suppresses the icon.
	if wantOpen && !s.CLIUpdateSheetOpen {
		st.ShowCLIUpdatePopup = false
	}
}
