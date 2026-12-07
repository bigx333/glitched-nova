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
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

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

// TODO(mygo 1.0): ui.Handle is gone: an ui.Element lasts as long as the element; keep it with .Ref(&el)
// TODO(mygo 1.0): a ui.ScrollState is made with ui.NewScrollState() and bound with .TrackScroll(state); read its X(), Y(), MaxX() and MaxY(), and scroll with state.ScrollTo(x, y) (math.MaxFloat32 is the end)
// TODO(mygo 1.0): ui.RefreshState is gone: .PullToRefresh(refreshing *ui.Signal[bool], fn)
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
	DraftText               string
	ComposerHandle          ui.Handle
	DraftProviderID         string
	DraftModelID            string
	DraftEffort             protocol.ReasoningEffort
	DraftSpeed              protocol.ModelSpeed
	SpeedChangedAt          time.Time
	DraftPermission         protocol.PermissionMode
	DraftHostID             string
	DraftProjectID          string
	ModelProviderFilter     string
	Sending                 bool
	MessagesLoaded          map[string]bool
	MessagesLoading         map[string]bool
	MessagesRetryAfter      map[string]time.Time
	MessagesFailures        map[string]int
	PromptSuggestionLoaded  map[string]bool
	PromptSuggestionLoading map[string]bool
	ChatScroll              ui.ScrollState
	MarkdownOpts            markdown.Options
	markdownBoundState      *state.AppState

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
	ExpandedItems     map[string]bool
	NotifPreviews     state.PlainPreviewCache
	UserMarkdown      state.UserMarkdownCache
	EnvDrafts         map[string]*string
	EnvRevealed       map[string]bool
	EnvScopes         map[string]protocol.EnvVarScope

	// Inbox search, activity bucket, snooze target, scroll, and pull-to-refresh.
	SearchQuery          string
	ActivityBucket       string // "" / "inbox" | "working" | "snoozed" | "settled"
	SnoozeTargetThreadID string
	InboxScroll          ui.ScrollState
	Refresh              ui.RefreshState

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
		ActiveTab:               TabInbox,
		DraftPermission:         protocol.PermissionSupervised,
		MessagesLoaded:          make(map[string]bool),
		MessagesLoading:         make(map[string]bool),
		MessagesRetryAfter:      make(map[string]time.Time),
		MessagesFailures:        make(map[string]int),
		PromptSuggestionLoaded:  make(map[string]bool),
		PromptSuggestionLoading: make(map[string]bool),
		ClarifySelected:         make(map[string]map[string]bool),
		ClarifyOther:            make(map[string]*string),
		ClarifyUseOther:         make(map[string]bool),
		ClarifyStep:             make(map[string]int),
		ClarifyActiveIdx:        make(map[string]int),
		TakeoverMinimized:       make(map[string]bool),
		ExpandedItems:           make(map[string]bool),
		EnvDrafts:               make(map[string]*string),
		EnvRevealed:             make(map[string]bool),
		EnvScopes:               make(map[string]protocol.EnvVarScope),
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
}

func (s *Shell) ensureMaps() {
	if s.MessagesLoaded == nil {
		s.MessagesLoaded = make(map[string]bool)
	}
	if s.MessagesLoading == nil {
		s.MessagesLoading = make(map[string]bool)
	}
	if s.MessagesRetryAfter == nil {
		s.MessagesRetryAfter = make(map[string]time.Time)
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
func RootView(st *state.AppState, s *Shell) ui.Element {
	c := ui.Current()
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
	s.ensureMarkdownLinks(st)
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

	p := theme.ApplyThemeWithOverrides(dark, st.ResolvedThemeOverrides())

	// TODO(mygo 1.0): .Background(p.Canvas) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	c.Root().Style(style.Background(p.Canvas))
	st.PruneExpiredToasts(c.Now())

	// TODO(mygo 1.0): .Background(p.Canvas) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	root := ui.Column().Key("mobile-root").
		Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(p.Canvas))
	theme.NoteGPU(root)

	root.Children(func() {
		if !st.IsRemoteHub() && st.Connection != state.ConnConnected {
			renderOnboarding(st, s, p)
			renderMobileToast(st, p, false, 12)
			return
		}

		pushedChat := s.ActiveThreadID != "" || s.ComposingNew
		if pushedChat {
			renderPushedThreadScreen(st, s, p)
		} else {
			renderTopLevelShell(st, s, p)
		}

		top, offset := s.toastPlace()
		renderMobileToast(st, p, top, offset)
	})

	// Global bottom sheets always mount cleanly at root level.
	renderModelSheet(st, s, p)
	renderAccessSheet(st, s, p)
	renderProjectHostSheet(st, s, p)
	renderHubPairSheet(st, s, p)
	renderNewSandboxSheet(st, s, p)
	renderNewCaptainSheet(st, s, p)
	renderSnoozeSheet(st, s, p)
	renderCLIUpdateSheet(st, s, p)

	return root
}

func renderPushedThreadScreen(st *state.AppState, s *Shell, p theme.Palette) {
	c := ui.Current()
	goBack := func() {
		mygo.Haptics.Selection()
		s.ActiveThreadID = ""
		s.ComposingNew = false
		s.ActiveTab = TabInbox
	}

	// Bind Escape / Android system back when no bottom sheet is intercepting it.
	if !s.anySheetOpen() {
		// TODO(mygo 1.0): c.OnShortcut is gone: ui.Shortcut(mods, key, fn), for as long as the component is shown; for the keys while the focus is inside an element, el.OnShortcut(mods, key, fn)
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

	navBar(p, "mobile-pushed-header", title, func() {
		navIconButton("mobile-back-btn", "Back", func() {
			theme.Icon("chevron.left", IconNav, p.Text)
		}).OnClick(goBack)
	}, func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Padding(0, 10, 0, 0)).Children(func() {
			if working {
				theme.Dot(p.Accent)
			}
			if hostName != "" {
				Label(Meta, hostName, p.TextSecondary).Style(style.SingleLine(true), style.MaxWidth(navSideMax))
			}
		})
	})

	ui.Box().Key("mobile-pushed-body").
		Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).
		Children(func() {
			renderChatView(st, s, p, s.ActiveThreadID, false)
		})
}

func renderTopLevelShell(st *state.AppState, s *Shell, p theme.Palette) {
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

	navBar(p, "mobile-top-header", headerTitle, func() {
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if s.ActiveTab == TabChat && s.chatTabThreadID(st) != "" {
			Button("mobile-chat-new-btn", ButtonSpec{
				Variant:     ButtonGhost,
				Compact:     true,
				Icon:        "square.and.pencil",
				Label:       "New",
				AccessLabel: "New thread",
			}).OnClick(func() {
				mygo.Haptics.Selection()
				s.LastThreadID = ""
				s.DraftText = ""
			})
		} else {
			ui.Row().Key("mobile-header-logo").Size(HitMin, HitMin).Style(style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				theme.AppLogo(24)
			})
		}
	}, func() {
		ui.Row().Key("mobile-top-trailing").Style(style.Align(style.Center)).Children(func() {
			renderMobileCLIUpdateIcon(st, s, p)
			renderHubStatusPill(st, s, p)
		})
	})

	ui.Box().Key(fmt.Sprintf("mobile-tab-content-%d", s.ActiveTab)).
		Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).
		Children(func() {
			switch s.ActiveTab {
			case TabInbox:
				renderInboxTab(st, s, p)
			case TabChat:
				renderChatView(st, s, p, s.chatTabThreadID(st), true)
			case TabAgents:
				renderAgentsTab(st, s, p)
			case TabMachines:
				renderMachinesTab(st, s, p)
			}
		})

	if tabBar(p, &s.ActiveTab, tabItems(st)) {
		mygo.Haptics.Selection()
	}
}

// navSideMax caps the text in a nav bar slot, so a long hub or host name
// leaves room for the title.
const navSideMax float32 = 116

// navBar builds the bar at the top of a screen: the screen surface, a
// single-line title between the leading and trailing slots, and one hairline
// toward the content. A title that fits is centered on the screen; a longer
// one takes the room between the slots.
func navBar(p theme.Palette, key, title string, leading, trailing func()) {
	c := ui.Current()
	const pad, gap = 6, 8
	// TODO(mygo 1.0): .Background(p.Panel) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Column().Key(key).Style(style.Width(style.Fill), style.Background(p.Panel), style.NoShrink(true)).Role(ui.RoleGroup).Children(func() {
		var left, right, lead, trail ui.Element
		ui.Row().Style(style.Width(style.Fill), style.Height(NavBarHeight), style.Align(style.Center), style.Padding(0, pad, 0, pad), style.Gap(gap)).Children(func() {
			left = ui.Row().Style(style.NoShrink(true)).Children(func() {
				lead = ui.Row().Style(style.Align(style.Center)).Children(leading)
			})
			Label(NavTitle, title, p.Text).
				Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.TextAlign(style.Center), style.SingleLine(true)).
				Role(ui.RoleHeading).
				Level(1)
			right = ui.Row().Style(style.NoShrink(true), style.Justify(style.End)).Children(func() {
				trail = ui.Row().Style(style.Align(style.Center)).Children(trailing)
			})
		})
		// Centering needs both slots as wide as the wider one, measured on
		// the frame before.
		spec := typeScale[NavTitle]
		// TODO(mygo 1.0): c.MeasureText is gone: lay the text out with ui.ShapeText, or its spans with ui.ShapeRichText, and read its Width and Height
		titleW, _ := c.MeasureText(0, ui.Span{Text: title, Style: style.Of(style.FontSize(spec.Size), style.FontWeight(style.Weight(spec.Weight)))})
		// TODO(mygo 1.0): c.Size() returns a ui.Reader[ui.Size] (.Get().Width, .Get().Height) in 1.0: read it with Get in a binding to follow it
		barW, _ := c.Size()
		if side := max(lead.Bounds().W, trail.Bounds().W); 2*(side+pad+gap)+titleW <= barW {
			left.MinWidth(side)
			right.MinWidth(side)
		}
		theme.Divider()
	})
}

// navIconButton builds a ghost icon button for a nav bar: a 36-point face in
// a 44-point hit area. content draws the icon at IconNav.
func navIconButton(key, label string, content func()) ui.Element {
	return button(key, ButtonSpec{Variant: ButtonGhost, Compact: true, AccessLabel: label}, true, func(style.Color) { content() })
}

func renderMobileCLIUpdateIcon(st *state.AppState, s *Shell, p theme.Palette) {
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

	navIconButton("mobile-cli-update-icon", "CLI updates icon", func() {
		if anyBusy {
			theme.Spinner(16, p.Accent)
			return
		}
		ui.Box().Size(IconNav, IconNav).Draw(func(pt *ui.Painter, r ui.Rect) {
			var path ui.Path
			cx, cy := r.X+r.W/2, r.Y+r.H/2
			path.MoveTo(cx, cy-6).LineTo(cx, cy+5)
			path.MoveTo(cx-4.5, cy+0.5).LineTo(cx, cy+5).LineTo(cx+4.5, cy+0.5)
			path.Join(ui.RoundJoin).Cap(ui.RoundCap)
			pt.StrokePath(&path, 1.7, p.TextSecondary)
		})
		// TODO(mygo 1.0): .Background(p.Accent) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		// TODO(mygo 1.0): .Border(p.Panel) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Border(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Box().Key("mobile-cli-update-dot").
			Style(style.Position(style.Absolute), style.Top(6), style.Right(6), style.Radius(3.5), style.Background(p.Accent), style.BorderWidth(1.5), style.BorderColor(p.Panel)).Size(7, 7).
			PassThrough(true)
	}).
		Description(desc).
		Tooltip(desc).
		OnClick(func() {
			mygo.Haptics.Selection()
			st.ShowCLIUpdatePopup = true
			s.CLIUpdateSheetOpen = true
		})
}

// renderHubStatusPill builds the hub status in the nav bar: a state dot and
// the hub name, with no outline and no fill.
func renderHubStatusPill(st *state.AppState, s *Shell, p theme.Palette) {
	dot := p.Success
	switch st.Connection {
	case state.ConnReconnecting:
		dot = p.Warning
	case state.ConnDisconnected:
		dot = p.Danger
	}
	label := st.ActiveHubLabel()
	pill := ui.Row().Key("mobile-hub-pill").
		Style(style.MinHeight(HitMin), style.MinWidth(HitMin), style.Padding(0, 10), style.Gap(6), style.Align(style.Center), style.Justify(style.End), style.Radius(RadiusChip)).
		Role(ui.RoleButton).
		Label("Hub " + label).
		OnClick(func() {
			mygo.Haptics.Selection()
			s.ActiveTab = TabMachines
		})
	PressFill(pill, p).Children(func() {
		theme.Dot(dot)
		Label(Meta, label, p.TextSecondary).Style(style.SingleLine(true), style.MaxWidth(navSideMax))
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
// caption each. The active tab has an accent icon and a Text label. It
// reports a new choice.
func tabBar(p theme.Palette, selected *int, items []tabItem) bool {
	c := ui.Current()
	theme.Divider()
	// TODO(mygo 1.0): c.SafeArea() returns a ui.Reader[ui.Insets] in 1.0: read it with Get in a binding to follow it
	_, _, bottom, _ := c.SafeArea()
	// Down to the screen's edge, under the system's bar: the window's root
	// keeps its content above it.
	// TODO(mygo 1.0): .Background(p.Panel) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .Padding(bottom) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Padding(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .Margin(-bottom) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Margin(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	bar := ui.Row().
		Style(style.Width(style.Fill), style.Background(p.Panel), style.Padding(0, 0, bottom, 0), style.Margin(0, 0, -bottom, 0), style.NoShrink(true)).
		Role(ui.RoleTabList)
	if bottom > keyboardInset {
		bar.Hidden(true)
		return false
	}
	changed := false
	bar.Children(func() {
		for i, it := range items {
			on := i == *selected
			iconCol, labelCol := p.TextMuted, p.TextMuted
			if on {
				iconCol, labelCol = p.Accent, p.Text
			}
			item := ui.Column().Key(i).
				Style(style.Grow(1), style.Basis(0), style.Height(TabBarHeight), style.Align(style.Center), style.Justify(style.Center), style.Gap(3)).
				Role(ui.RoleTab).
				Label(it.label).
				Checked(on)
			item.Children(func() {
				ui.Box().Size(IconTab, IconTab).
					Draw(func(pt *ui.Painter, r ui.Rect) { it.icon(pt, r, iconCol) }).
					Children(func() {
						if it.badge != "" {
							tabBadge(p, it)
						}
					})
				Label(Caption, it.label, labelCol).Style(style.NoWrap(true))
			})
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if item.Clicked() && !on {
				*selected = i
				changed = true
			}
		}
	})
	return changed
}

// tabBadge builds the count on a tab icon: an opaque tonal fill, ringed in
// the bar's surface so it reads over the icon's strokes.
func tabBadge(p theme.Palette, it tabItem) {
	ink, fill := p.TextSecondary, theme.Over(p.SurfacePressed, p.Panel)
	if it.tone != theme.ToneNeutral {
		t := p.Tone(it.tone)
		ink, fill = t.Ink, theme.Over(t.Solid.Alpha(0.2), p.Panel)
	}
	// TODO(mygo 1.0): .Background(fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .Border(p.Panel) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Border(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Row().
		Style(style.Position(style.Absolute), style.Top(-6), style.Left(IconTab-10), style.Height(18), style.MinWidth(18), style.Padding(0, 4), style.Align(style.Center), style.Justify(style.Center), style.Radius(9), style.Background(fill), style.BorderWidth(1.5), style.BorderColor(p.Panel)).
		PassThrough(true).
		Children(func() {
			theme.Tabular(Caption.Apply(ui.Text(it.badge))).FontSize(badgeTextSize).LetterSpacing(0).TextColor(ink).NoWrap()
		})
}

func tabItems(st *state.AppState) []tabItem {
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
			label: "Machines",
			icon: strokeIcon(func(path *ui.Path, r ui.Rect) {
				// Stacked server rack
				path.MoveTo(r.X+4, r.Y+5).LineTo(r.X+20, r.Y+5).
					LineTo(r.X+20, r.Y+11).LineTo(r.X+4, r.Y+11).Close()
				path.MoveTo(r.X+4, r.Y+13).LineTo(r.X+20, r.Y+13).
					LineTo(r.X+20, r.Y+19).LineTo(r.X+4, r.Y+19).Close()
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

func renderOnboarding(st *state.AppState, s *Shell, p theme.Palette) {
	if !s.HubsFetched && st.Hubs != nil {
		s.HubsFetched = true
		st.RefreshHubs()
	}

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
								glow := float32(0.3)
								if !p.Dark {
									glow = 0.2
								}
								accent := p.Accent
								ui.Box().
									Size(logo, logo).
									Style(style.Margin(0, 0, 20, 0)).
									Draw(func(pt *ui.Painter, r ui.Rect) {
										theme.DrawGlowDot(pt, r.X+r.W/2, r.Y+r.H/2, logo*1.5, accent, glow)
									}).
									Children(func() {
										theme.AppLogo(logo)
									})
								Label(LargeTitle, "Connect to Glitched Nova", p.Text).
									Role(ui.RoleHeading).
									Level(1)
								Label(Body, "Pair with your remote VPS or Mac hub to run agents from your phone.", p.TextSecondary).
									Style(style.LineHeight(1.4), style.Margin(8, 0, 0, 0))
							})

							renderHubConnectForm(st, s, p, "onboard", false)

							// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
							if len(st.SavedHubs) > 0 {
								ui.Column().Style(style.Width(style.Fill), style.Margin(8, 0, 0, 0)).Children(func() {
									SectionLabel(theme.SectionLabelSpec{Title: "Saved hubs"})
									Group(func() {
										for _, hub := range st.SavedHubs {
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
							}
						})
				})
		})
	})
}

func renderHubConnectForm(st *state.AppState, s *Shell, p theme.Palette, prefix string, inSheet bool) {
	ui.Column().Key(prefix+"-hub-form").Style(style.Width(style.Fill), style.Gap(16)).Children(func() {
		renderSegmentedControl(prefix+"-mode", p, s.HubConnectMode, []string{"Pair with code", "URL + Token"}, func(idx int) {
			s.HubConnectMode = idx
		})

		Field(prefix+"-url", &s.HubURL, FieldSpec{Label: "Hub URL"}).
			Placeholder("https://vps.tailnet:3773").
			Keyboard(ui.KeyboardURL).
			Capitalize(ui.CapitalizeNone).
			Autocorrect(false)

		if s.HubConnectMode == 0 {
			Field(prefix+"-code", &s.HubPairingCode, FieldSpec{Label: "Pairing code"}).
				Placeholder("NOVA-XXXX-XXXX").
				Capitalize(ui.CapitalizeCharacters).
				Autocorrect(false)
		} else {
			toggleLbl := "Show"
			if s.HubTokenRevealed {
				toggleLbl = "Hide"
			}
			tokIn := Field(prefix+"-token", &s.HubToken, FieldSpec{Label: "Access token", Trailing: func() {
				Button(prefix+"-token-toggle", ButtonSpec{
					Variant:     ButtonGhost,
					Compact:     true,
					Label:       toggleLbl,
					AccessLabel: toggleLbl + " token",
				}).OnClick(func() {
					s.HubTokenRevealed = !s.HubTokenRevealed
				})
			}}).
				Placeholder("Bearer token").
				Capitalize(ui.CapitalizeNone).
				Autocorrect(false)
			if !s.HubTokenRevealed {
				tokIn.Password()
			}
		}

		Field(prefix+"-name", &s.HubName, FieldSpec{Label: "Hub name (optional)"}).
			Placeholder("Production VPS").
			Label("Hub name")

		if s.HubStatusMsg != "" {
			tone := theme.ToneSuccess
			if s.HubStatusIsErr {
				tone = theme.ToneDanger
			}
			Notice(tone, s.HubStatusMsg)
		}

		btnLabel := "Connect"
		if s.HubConnectBusy {
			btnLabel = "Connecting…"
		}
		Button(prefix+"-connect-btn", ButtonSpec{
			Variant:  ButtonPrimary,
			Label:    btnLabel,
			Loading:  s.HubConnectBusy,
			Disabled: s.HubConnectBusy,
		}).
			Style(style.Width(style.Fill), style.Margin(4, 0, 0, 0)).
			OnClick(func() {
				submitHubConnect(st, s, inSheet)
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
		s.MessagesRetryAfter = make(map[string]time.Time)
		s.MessagesFailures = make(map[string]int)
		s.PromptSuggestionLoaded = make(map[string]bool)
		s.PromptSuggestionLoading = make(map[string]bool)
		s.resetProjectSheetCache()
		s.HydrateCachedProviders(st)
		st.RefreshHubs()
		refreshAll(st, s)
	})
}

// renderSegmentedControl builds the neutral Segmented from plain labels.
func renderSegmentedControl(key string, _ theme.Palette, selected int, labels []string, onSelect func(int)) {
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

func (s *Shell) envDraftPtr(key, defaultVal string) *string {
	if p, ok := s.EnvDrafts[key]; ok && p != nil {
		return p
	}
	v := defaultVal
	s.EnvDrafts[key] = &v
	return &v
}

// toastPlace says where a toast floats: above the tab bar, clear of the
// floating button on the inbox. On a chat screen the composer is there, so
// the toast floats under the nav bar instead.
func (s *Shell) toastPlace() (top bool, offset float32) {
	switch {
	case s.ActiveThreadID != "" || s.ComposingNew || s.ActiveTab == TabChat:
		return true, NavBarHeight + 8
	case s.ActiveTab == TabInbox:
		return false, TabBarHeight + ScreenMargin + FloatingButtonSize + 12
	}
	return false, TabBarHeight + 12
}

// renderMobileToast builds the latest toast as a Popover pill, offset points
// from the top or the bottom of the screen.
func renderMobileToast(st *state.AppState, p theme.Palette, top bool, offset float32) {
	c := ui.Current()
	now := c.Now()

	if len(st.Toasts) > 0 {
		latest := st.Toasts[len(st.Toasts)-1]
		if !latest.ExpiresAt.IsZero() {
			if rem := latest.ExpiresAt.Sub(now); rem > 0 {
				// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
				c.After(rem)
			}
		}
	}

	// Keep the pass-through toast slot mounted even when empty so enter and
	// exit animations play cleanly for the first and last toast.
	slot := ui.Column().Key("mobile-toast-slot").
		Style(style.Position(style.Absolute), style.Left(ScreenMargin), style.Right(ScreenMargin), style.Align(style.Center)).
		PassThrough(true)
	from := float32(16)
	if top {
		// TODO(mygo 1.0): .Top is an attribute now: put s.Top(…) in the element's Style, given a signal or a function of the state
		slot.Top(offset)
		from = -from
	} else {
		// TODO(mygo 1.0): .Bottom is an attribute now: put s.Bottom(…) in the element's Style, given a signal or a function of the state
		slot.Bottom(offset)
	}
	slot.Children(func() {
		if len(st.Toasts) == 0 {
			return
		}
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
		toast := ui.Row().Key("mobile-toast-"+latest.ID).
			Style(style.MinHeight(HitMin), style.Padding(10, 20, 10, 16), style.Gap(10), style.Align(style.Center)).
			OnClick(func() {
				st.DismissToast(latest.ID)
			})
		theme.PopoverSurface(toast, p).Radius(HitMin / 2)
		if !theme.ReduceMotion() {
			// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
			// TODO(mygo 1.0): an element's transition is the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…) in 1.0: as the old one, name Position, Size, Colors and Shadow where it named nothing, and give it Animation: ui.Animation{Duration: 200 * time.Millisecond, Ease: ui.EaseOut} where it had no Duration (see docs/ui/migration.md#animation)
			// TODO(mygo 1.0): ui.Motion is gone: an element enters and exits with the attributes s.Enter(…) and s.Exit(…), animated by ui.Animate(…) (see docs/ui/migration.md#animation)
			toast.Transition(ui.ElementTransition{
				Duration:     theme.MotionSlow,
				Ease:         theme.EaseOut,
				ExitDuration: theme.MotionBase,
				ExitEase:     theme.Ease,
				Enter:        &ui.Motion{Y: from, Scale: 0.95, Opacity: 0},
				Exit:         &ui.Motion{Y: from, Scale: 0.96, Opacity: 0},
			})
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
		})
	})
}

func (s *Shell) anySheetOpen() bool {
	return s.ModelSheetOpen || s.AccessSheetOpen || s.ProjectSheetOpen ||
		s.HubPairSheetOpen || s.NewSandboxSheetOpen || s.NewCaptainSheetOpen ||
		s.SnoozeSheetOpen || s.CLIUpdateSheetOpen
}

func (s *Shell) ensureMarkdownLinks(st *state.AppState) {
	c := ui.Current()
	if s == nil || st == nil {
		return
	}
	if s.markdownBoundState == st && s.MarkdownOpts.CodeLink != nil && s.MarkdownOpts.OnLink != nil {
		return
	}
	s.markdownBoundState = st
	// TODO(mygo 1.0): c.Services is gone: take c := ui.Current() before a goroutine starts and change signals in c.Post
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

func renderCLIUpdateSheet(st *state.AppState, s *Shell, p theme.Palette) {
	c := ui.Current()
	// TODO(mygo 1.0): c.Services is gone: take c := ui.Current() before a goroutine starts and change signals in c.Post
	services := c.Services()
	outdated := st.OutdatedCLIUpdates()
	wantOpen := st.ShowCLIUpdatePopup && len(outdated) > 0
	s.CLIUpdateSheetOpen = wantOpen

	Sheet(&s.CLIUpdateSheetOpen, SheetSpec{
		Detents:  []float32{0.78},
		Title:    "CLI updates available",
		Subtitle: "Newer provider CLIs are available across your connected servers.",
	}, func() {
		ui.ScrollView().Key("mobile-cli-updates-scroll").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(0, ScreenMargin, 24, ScreenMargin)).Children(func() {
				Group(func() {
					for _, u := range outdated {
						renderCLIUpdateRow(st, p, services, u)
					}
				})
			})
		})
	})

	// Closing the sheet by swiping down or tapping the scrim hides the sheet
	// while keeping the quiet header update icon visible.
	if wantOpen && !s.CLIUpdateSheetOpen {
		st.ShowCLIUpdatePopup = false
	}
}

// TODO(mygo 1.0): ui.Services is gone: take c := ui.Current() before a goroutine starts and change signals in c.Post
// renderCLIUpdateRow builds one outdated CLI in the update sheet: what and
// where it is, the version step, and its one action.
func renderCLIUpdateRow(st *state.AppState, p theme.Palette, services ui.Services, u protocol.CLIUpdateStatus) {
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
					// TODO(mygo 1.0): .Background(p.CodeBg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Row().
						Style(style.Width(style.Fill), style.MinHeight(HitMin), style.Padding(0, 0, 0, 12), style.Margin(0, 0, 0, 4), style.Align(style.Center), style.Radius(RadiusChip), style.Background(p.CodeBg)).
						Children(func() {
							Label(Mono, u.Manual, p.TextSecondary).Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.MaxLines(2))
							Button("cli-copy-"+key, ButtonSpec{
								Variant:     ButtonGhost,
								Compact:     true,
								Icon:        "doc.on.doc",
								AccessLabel: "Copy command",
							}).OnClick(func() {
								mygo.Haptics.Selection()
								services.WriteClipboard(u.Manual)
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
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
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
