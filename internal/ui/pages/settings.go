package pages

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/permissionflow"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/chart"

	"glitched-nova/internal/exteditor"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/boatauth"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

type settingsPageState struct {
	Scroll *ui.ScrollState

	// Text awaiting its own Save survives a change of section on this hub.
	instructions, userName, userEmail, issuePrefix, backgroundImage prefDraft

	// Appearance / Custom theme editor & Background
	CustomThemeOpen        *ui.Signal[bool]
	CustomThemeName        *ui.Signal[string]
	CustomThemeAccent      *ui.Signal[string]
	CustomThemeBackground  *ui.Signal[string]
	CustomThemeSurface     *ui.Signal[string]
	CustomThemeAccentCol   *ui.Signal[style.Color]
	CustomThemeBgCol       *ui.Signal[style.Color]
	CustomThemeSurfaceCol  *ui.Signal[style.Color]
	CustomThemeMode        *ui.Signal[int] // 0=Light, 1=Dark
	BackgroundOpacityDraft *ui.Signal[float64]

	// Instructions / Captain & Crew prompt overrides
	CaptainPromptDraft  *ui.Signal[string]
	CrewPromptDraft     *ui.Signal[string]
	CaptainPromptLoaded bool
	CrewPromptLoaded    bool
	CaptainPromptMode   *ui.Signal[int] // 0=Preview (default), 1=Edit
	CrewPromptMode      *ui.Signal[int] // 0=Preview (default), 1=Edit

	// Permissions cache (populated lazily or via Refresh to avoid OS calls per frame)
	PermChecked  bool
	PermStatuses map[permissionflow.Permission]permissionflow.Status
	permRev      *ui.Signal[int]

	// External editor detection cache, refreshed every editorRecheck.
	editorSnap editorSnapshot

	// Shortcuts
	ShortcutSearch  *ui.Signal[string]
	RebindingAction *ui.Signal[string]
	RebindDraftKeys *ui.Signal[string]
	shortcutsRev    *ui.Signal[int]

	// Providers & Models
	ProbingProviders *ui.Signal[bool]

	// Projects & setup (settings_projects.go)
	projectSettingsState

	// Session Import
	ImportCandidates []protocol.ImportCandidate
	ImportSelected   *ui.Set[string]
	ImportScanned    bool
	importProblem    string // why the scan failed
	ImportScanning   *ui.Signal[bool]
	ImportRunning    *ui.Signal[bool]
	ImportProgress   float64
	ImportSummary    *protocol.ImportResult
	importRev        *ui.Signal[int]

	// Agent / Threads policy

	// Issue States editor
	NewStateName     *ui.Signal[string]
	NewStateCat      *ui.Signal[int] // 0..4
	NewStateHex      *ui.Signal[string]
	EditingStateID   *ui.Signal[string]
	EditingStateName *ui.Signal[string]

	// Usage charts selection state
	SelectedDayIdx *ui.Signal[int]
	UsageFetched   bool
	usageProblem   string // why it couldn't be loaded
	UsageLoading   bool
	UsageFetchedAt time.Time
	usageRev       *ui.Signal[int]

	// Machines & Sandboxes ("devices")
	HubsFetched             bool
	HubActionBusy           *ui.Signal[bool]
	HubStatusMessage        *ui.Signal[string]
	HubStatusIsError        *ui.Signal[bool]
	PeerJoinBusy            *ui.Signal[bool]
	DevicesFetched          bool
	DevicesLoading          bool
	TailscalePeers          []protocol.TailscalePeer
	TailscaleSelfDNS        string
	TailscaleWarning        string
	TailscaleScanning       *ui.Signal[bool]
	TailscaleScanned        *ui.Signal[bool]
	TailscaleShowAll        *ui.Signal[bool]
	TailscaleTotalOnline    int
	TailscaleNovaCount      int
	TailscalePairingCount   int
	TailscalePairTargetID   *ui.Signal[string]
	TailscalePairCodeDraft  *ui.Signal[string]
	TailscalePairingBusyID  *ui.Signal[string]
	ShowAddMachine          *ui.Signal[bool]
	MachineAuthMode         *ui.Signal[int] // 0=Pair with code, 1=Bearer token
	MachineDraftName        *ui.Signal[string]
	MachineDraftAddress     *ui.Signal[string]
	MachineDraftToken       *ui.Signal[string]
	MachineDraftTokenHeader *ui.Signal[string]
	MachineDraftPairCode    *ui.Signal[string]
	HostBusyID              string
	HostTestResults         map[string]protocol.HostTestResult
	ExpandedSandboxProvider *ui.Signal[protocol.SandboxProviderID]
	SandboxDrafts           map[protocol.SandboxProviderID]*sandboxCredDraft
	SandboxCredBusy         protocol.SandboxProviderID
	BoatOAuthBusy           *ui.Signal[bool]
	BoatOAuthEmail          *ui.Signal[string]
	BoatChallenge           *ui.Signal[*boatauth.Challenge]
	ShowBoat                *ui.Signal[bool]                                                   // its account
	boatClient              *ui.Signal[bool]                                                   // the hub can sign in without a code
	sandboxAccounts         *ui.Signal[map[protocol.SandboxProviderID]protocol.SandboxAccount] // see followSandboxAccount
	boatClientSaves         int                                                                // an older answer about boatClient doesn't count
	boatShown               bool
	BoatOAuthStatusErr      *ui.Signal[string]
	boatOAuthLocalListener  *boatLocalOAuthListener
	boatOAuthFlowID         uint64
	boatOAuthServerFlowID   uint64
	boatOAuthEpoch          uint64
	boatOAuthPinnedCall     func(context.Context, string, any, any) error
	SandboxStreamBusy       *ui.Signal[string]
	branchTyped             *string // a branch prefix that isn't saved
	ShowNewSandbox          *ui.Signal[bool]
	ShowStoppedSandboxes    *ui.Signal[bool]
	NewSandboxProviderIdx   *ui.Signal[int]
	NewSandboxName          *ui.Signal[string]
	NewSandboxImage         *ui.Signal[string]
	NewSandboxSnapshot      *ui.Signal[string]
	NewSandboxRepoURL       *ui.Signal[string]
	SandboxCreating         *ui.Signal[bool]
	sandboxStops            state.InFlight
	SnapshotTargetSandboxID string
	SnapshotDraftName       string
	devicesRev              *ui.Signal[int]

	Pool accountPoolState

	savedThemeShown bool // the custom theme's form shows the saved one

	// General / Rift CLI install
	RiftInstall riftInstallState
	riftReqSeq  uint64
	riftRev     *ui.Signal[int]
}

// showSavedTheme begins the form of the custom theme with the one in use, or
// the one saved last, so it can be changed and chosen again.
func (ss *settingsPageState) showSavedTheme(st *state.AppState) {
	if ss.savedThemeShown {
		return
	}
	var saved *protocol.CustomTheme
	for i := range st.CustomThemes {
		ct := &st.CustomThemes[i]
		if ct.BuiltIn || !strings.HasPrefix(ct.ID, "custom-") {
			continue
		}
		if ct.ID == st.Preferences.ActiveThemeID {
			saved = ct
			break
		}
		if saved == nil || !ct.UpdatedAt.Before(saved.UpdatedAt) {
			saved = ct
		}
	}
	if saved == nil {
		return
	}
	ss.savedThemeShown = true
	ss.CustomThemeName.Set(saved.Name)
	mode := 0
	if saved.Appearance == "dark" {
		mode = 1
	}
	ss.CustomThemeMode.Set(mode)
	show := func(token string, hex *ui.Signal[string], col *ui.Signal[style.Color]) {
		hex.Set(saved.Tokens[token])
		if c, ok := theme.ParseHex(saved.Tokens[token]); ok {
			col.Set(c)
		}
	}
	show("accent", ss.CustomThemeAccent, ss.CustomThemeAccentCol)
	show("background", ss.CustomThemeBackground, ss.CustomThemeBgCol)
	show("surface", ss.CustomThemeSurface, ss.CustomThemeSurfaceCol)
}

func newSettingsPageState() *settingsPageState {
	return &settingsPageState{
		Scroll:                  ui.NewScrollState(),
		CustomThemeOpen:         ui.NewSignal(false),
		CustomThemeName:         ui.NewSignal("My Local Theme"),
		CustomThemeAccent:       ui.NewSignal("#8b7cf6"),
		CustomThemeBackground:   ui.NewSignal("#111917"),
		CustomThemeSurface:      ui.NewSignal("#18221F"),
		CustomThemeAccentCol:    ui.NewSignal(style.Hex("#8b7cf6")),
		CustomThemeBgCol:        ui.NewSignal(style.Hex("#111917")),
		CustomThemeSurfaceCol:   ui.NewSignal(style.Hex("#18221F")),
		CustomThemeMode:         ui.NewSignal(1),
		BackgroundOpacityDraft:  ui.NewSignal(0.35),
		CaptainPromptDraft:      ui.NewSignal(""),
		CrewPromptDraft:         ui.NewSignal(""),
		CaptainPromptMode:       ui.NewSignal(0),
		CrewPromptMode:          ui.NewSignal(0),
		PermStatuses:            make(map[permissionflow.Permission]permissionflow.Status),
		permRev:                 ui.NewSignal(0),
		ShortcutSearch:          ui.NewSignal(""),
		RebindingAction:         ui.NewSignal(""),
		RebindDraftKeys:         ui.NewSignal(""),
		shortcutsRev:            ui.NewSignal(0),
		ProbingProviders:        ui.NewSignal(false),
		projectSettingsState:    newProjectSettingsState(),
		ImportSelected:          ui.NewSet[string](),
		ImportScanning:          ui.NewSignal(false),
		ImportRunning:           ui.NewSignal(false),
		importRev:               ui.NewSignal(0),
		NewStateName:            ui.NewSignal(""),
		NewStateCat:             ui.NewSignal(0),
		NewStateHex:             ui.NewSignal("#6366F1"),
		EditingStateID:          ui.NewSignal(""),
		EditingStateName:        ui.NewSignal(""),
		SelectedDayIdx:          ui.NewSignal(-1),
		usageRev:                ui.NewSignal(0),
		HubActionBusy:           ui.NewSignal(false),
		HubStatusMessage:        ui.NewSignal(""),
		HubStatusIsError:        ui.NewSignal(false),
		PeerJoinBusy:            ui.NewSignal(false),
		TailscaleScanning:       ui.NewSignal(false),
		TailscaleScanned:        ui.NewSignal(false),
		TailscaleShowAll:        ui.NewSignal(false),
		TailscalePairTargetID:   ui.NewSignal(""),
		TailscalePairCodeDraft:  ui.NewSignal(""),
		TailscalePairingBusyID:  ui.NewSignal(""),
		ShowAddMachine:          ui.NewSignal(false),
		MachineAuthMode:         ui.NewSignal(0),
		MachineDraftName:        ui.NewSignal(""),
		MachineDraftAddress:     ui.NewSignal(""),
		MachineDraftToken:       ui.NewSignal(""),
		MachineDraftTokenHeader: ui.NewSignal(""),
		MachineDraftPairCode:    ui.NewSignal(""),
		HostTestResults:         make(map[string]protocol.HostTestResult),
		ExpandedSandboxProvider: ui.NewSignal(protocol.SandboxProviderID("")),
		SandboxDrafts:           make(map[protocol.SandboxProviderID]*sandboxCredDraft),
		BoatOAuthBusy:           ui.NewSignal(false),
		BoatOAuthEmail:          ui.NewSignal(""),
		BoatChallenge:           ui.NewSignal[*boatauth.Challenge](nil),
		BoatOAuthStatusErr:      ui.NewSignal(""),
		ShowBoat:                ui.NewSignal(false),
		sandboxAccounts:         ui.NewSignalFunc[map[protocol.SandboxProviderID]protocol.SandboxAccount](nil, nil),
		boatClient:              ui.NewSignal(false),
		SandboxStreamBusy:       ui.NewSignal(""),
		ShowNewSandbox:          ui.NewSignal(false),
		ShowStoppedSandboxes:    ui.NewSignal(false),
		NewSandboxProviderIdx:   ui.NewSignal(0),
		NewSandboxName:          ui.NewSignal(""),
		NewSandboxImage:         ui.NewSignal(""),
		NewSandboxSnapshot:      ui.NewSignal(""),
		NewSandboxRepoURL:       ui.NewSignal(""),
		SandboxCreating:         ui.NewSignal(false),
		devicesRev:              ui.NewSignal(0),
		Pool:                    newAccountPoolState(),
		riftRev:                 ui.NewSignal(0),
	}
}

func prefSwitch(st *state.AppState, key, label string, get func() bool, set func(bool)) ui.Element {
	sig := ui.NewSignal(get())
	ui.Watch(func() bool {
		st.Track(state.DomainData)
		return get()
	}, func(v, _ bool) {
		if sig.Peek() != v {
			sig.Set(v)
		}
	})
	return setSwitch(sig).
		Key(key).
		Label(label).
		OnChange(func() {
			set(sig.Peek())
			persistPrefs(st)
		})
}

func prefStringSignal(st *state.AppState, get func() string) *ui.Signal[string] {
	sig := ui.NewSignal(get())
	ui.Watch(func() string {
		st.Track(state.DomainData)
		return get()
	}, func(v, _ string) {
		if sig.Peek() != v {
			sig.Set(v)
		}
	})
	return sig
}

// prefDraft is the text of a preference that a Save button saves. It follows
// the preference, but keeps what is typed and not saved yet.
type prefDraft struct {
	*ui.Signal[string]
	pref      func() string
	synced    string // last taken from the preference, or sent
	onWay     int    // saves without an answer yet
	keepDraft bool   // typed after sending, or awaiting the hub's refresh
}

func (d *prefDraft) typed() {
	if d.onWay > 0 {
		d.keepDraft = true
	}
}

func (d *prefDraft) inSync() bool { return !d.keepDraft && d.Peek() == d.synced }

func newPrefDraft(st *state.AppState, get func() string) *prefDraft {
	d := &prefDraft{}
	d.bind(st, get)
	return d
}

// bind watches the preference for as long as the section is on screen. On
// return the watch runs again with the latest value, keeping any local edit.
func (d *prefDraft) bind(st *state.AppState, get func() string) *ui.Signal[string] {
	if d.Signal == nil {
		d.Signal = ui.NewSignal(get())
		d.synced = get()
	}
	d.pref = get
	ui.Watch(func() string {
		st.Track(state.DomainData)
		return get()
	}, func(v, _ string) {
		if d.onWay > 0 {
			return // the last answer brings the preference again, or a refusal
		}
		if d.inSync() {
			d.Set(v)
		}
		if v != d.synced {
			d.keepDraft = false // the new preference is now the baseline
		}
		d.synced = v
	})
	return d.Signal
}

func unsavedText(st *state.AppState, drafts ...*prefDraft) {
	ui.Show(func() bool {
		st.Track(state.DomainData)
		for _, d := range drafts {
			if d.Get() != d.pref() || d.keepDraft {
				return true
			}
		}
		return false
	}, func() {
		theme.Small.Apply(ui.Text("Unsaved changes")).
			Style(style.TextColor(func() style.Color { return theme.Current().Tone(theme.ToneWarning).Ink }))
	})
}

type textEdit struct {
	key   string
	draft *prefDraft
	value string // what to send, e.g. an uppercased prefix
}

// saveText keeps even a refused edit in the field. A later keystroke wins
// over the answer to a save, including when the user typed the old value.
func saveText(st *state.AppState, title, body string, edits ...textEdit) {
	patch := make(map[string]any)
	for _, edit := range edits {
		d := edit.draft
		if d.inSync() {
			continue
		}
		d.synced = d.Peek()
		d.keepDraft = false
		d.onWay++
		patch[edit.key] = edit.value
	}
	if len(patch) == 0 {
		return
	}
	st.SavePreferencesPatch(patch, func(err error) {
		for _, edit := range edits {
			if _, sent := patch[edit.key]; !sent {
				continue
			}
			d := edit.draft
			d.onWay--
			if d.onWay == 0 {
				if err == nil && d.inSync() {
					d.Set(edit.value)
				}
				d.synced = d.pref()
				// A queued save can succeed before the cache catches up.
				// Typing the cached text is still an edit until the refresh.
				d.keepDraft = err == nil && d.synced != edit.value
				if d.keepDraft {
					title = ""
				}
			}
		}
		if err == nil && title != "" {
			st.PushToast(state.ToastSuccess, title, body)
		}
	})
}

// edited reports whether the text is neither the preference nor sent already.
func (d *prefDraft) edited() bool { return strings.TrimSpace(d.Peek()) != strings.TrimSpace(d.synced) }

// send hands the text to save, and tells done how that went.
func (d *prefDraft) send(save func(string, func(error)), done func(error)) {
	d.synced = strings.TrimSpace(d.Peek())
	d.Set(d.synced)
	d.onWay++
	save(d.synced, func(err error) {
		d.onWay--
		if err != nil && d.onWay == 0 {
			d.synced = d.pref() // so the text can be sent again
		}
		done(err)
	})
}

func prefIntSignal(st *state.AppState, get func() int) *ui.Signal[int] {
	sig := ui.NewSignal(get())
	ui.Watch(func() int {
		st.Track(state.DomainData)
		return get()
	}, func(v, _ int) {
		if sig.Peek() != v {
			sig.Set(v)
		}
	})
	return sig
}

func boolPrefValue(ptr *bool, defaultVal bool) bool {
	if ptr == nil {
		return defaultVal
	}
	return *ptr
}

// RenderSettings renders the active local Settings section selected in
// SettingsSidebar, honoring st.Sidebar.SettingsSearch highlight/filter.
func (p *Pages) RenderSettings(st *state.AppState, section string) ui.Element {
	p.ensureMarkdownLinks(st)
	pal := pagePalette(st)

	activeSection := func() string {
		if section != "" {
			return section
		}
		st.Track(state.DomainNav, state.DomainSidebar)
		if st.Sidebar.ActiveSettingsSection != "" {
			return st.Sidebar.ActiveSettingsSection
		}
		return "general"
	}
	searchQuery := func() string {
		st.Track(state.DomainSidebar)
		return strings.TrimSpace(st.Sidebar.SettingsSearch)
	}

	initSec := activeSection()
	root := pageShell("page-settings-"+initSec, pal)
	root.Children(func() {
		// A hub can be changed from here, which builds the page anew.
		ui.DynamicOn(func() uint64 {
			st.Track(state.DomainConnection)
			return st.HubEpoch()
		}, func(uint64) {
			p.forHub(st)
			ui.ScrollView().Key("settings-scroll-"+initSec).
				TrackScroll(p.Settings.Scroll).
				Style(style.Grow(1), style.Width(style.Fill), style.Padding(theme.Space32, theme.Space24, 48, theme.Space24)).
				Children(func() {
					ui.Column().Key("settings-center-wrap").
						Style(style.Width(style.Fill), style.Align(style.Center)).
						Children(func() {
							ui.Column().Key("settings-container").
								Style(style.Width(style.Fill), style.MaxWidth(768), style.Gap(theme.Space12)).
								Children(func() {
									ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space12), style.Padding(0, theme.Space4, theme.Space8, theme.Space4)).Children(func() {
										ui.Column().Style(style.Gap(theme.Space4), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
											theme.Heading.Apply(ui.Text(func() string {
												return state.SettingsSectionTitle(activeSection())
											})).Style(style.TextColor(style.Palette.Text))
											theme.Body.Apply(ui.Text(func() string {
												return settingsSectionSubtitle(activeSection())
											})).Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
										})
										ui.DynamicOn(searchQuery, func(sq string) {
											if sq != "" {
												theme.Chip(theme.ChipSpec{Kind: theme.ChipTonal, Tone: theme.ToneAccent, Icon: "magnifyingglass", Label: "Filtering: " + sq})
											}
										})
									})

									ui.DynamicOn(activeSection, func(sec string) {
										p.renderSettingsSection(st, sec, searchQuery, pal)
									})
								})
						})
				})
		})
	})

	return root
}

// renderSettingsSection builds what is under a section's heading, for the
// desktop's page and the phone's screen.
func (p *Pages) renderSettingsSection(st *state.AppState, sec string, q func() string, pal *ui.Memo[theme.Palette]) {
	switch sec {
	case "appearance":
		p.renderSettingsAppearance(st, q, pal)
	case "profile":
		p.renderSettingsProfile(st, q, pal)
	case "notifications":
		p.renderSettingsNotifications(st, q, pal)
	case "shortcuts":
		p.renderSettingsShortcuts(st, q, pal)
	case "models":
		p.renderSettingsProvidersModels(st, q, pal)
	case "accounts":
		p.renderSettingsAccountPool(st, q, pal)
	case "projects":
		p.renderSettingsProjectsWorktrees(st, q, pal)
	case "mcp", "skills":
		renderSettingsMovedToDriveCard(st, sec, pal)
	case "devices":
		p.renderSettingsMachinesAndSandboxes(st, q, pal)
	case "import":
		p.renderSettingsImport(st, q, pal)
	case "instructions":
		p.renderSettingsInstructions(st, q, pal)
	case "threads":
		p.renderSettingsThreads(st, q, pal)
	case "git":
		p.renderSettingsGit(st, q, pal)
	case "issue-states":
		p.renderSettingsIssueStates(st, q, pal)
	case "usage":
		p.renderSettingsUsage(st, q, pal)
	default:
		p.renderSettingsGeneral(st, q, pal)
	}
}

func settingsSectionSubtitle(section string) string {
	switch section {
	case "general":
		return "Sidebar layout, navigation placement, external editor, submit behavior, and worktree defaults."
	case "appearance":
		return "Theme presets, appearance mode, custom theme tokens, code font sizing, and diff layout."
	case "profile":
		return "Local author identity used for comments, commits, and local profile metadata."
	case "notifications":
		return "macOS notification permissions, alerts, and synthesized completion chimes."
	case "shortcuts":
		return "Search, inspect, and rebind Nova desktop keyboard shortcuts."
	case "models":
		return "Local Anthropic, OpenAI, and Antigravity CLI provider status, defaults, and favorites."
	case "accounts":
		return "Pool several Claude and Codex accounts, order their failover, and route sequentially, by weekly reset, or by load."
	case "projects":
		return "Linked local repositories, setup hooks, environment variables, and git worktrees."
	case "mcp", "skills":
		return "Skills and MCP Servers moved to Drive alongside your synced volumes and Memory."
	case "devices":
		return "Manage your hub, remote machines, and local or cloud sandboxes."
	case "import":
		return "Scan and import local session history from Claude Code (~/.claude) and Codex (~/.codex)."
	case "instructions":
		return "Global AGENTS.md / CLAUDE.md instructions prepended before the first turn."
	case "threads":
		return "How threads open and get their titles."
	case "git":
		return "GPG signing, branch prefixes, and PR defaults."
	case "issue-states":
		return "Customize local issue code prefix and Kanban workflow columns."
	case "usage":
		return "Local token consumption, run activity trends, and estimated model cost."
	default:
		return "Configure local Nova desktop settings."
	}
}

// settingRowItem renders one row of a settings card: a BodyStrong label and
// a Small description on the left, the control right-aligned and centered.
// A row that matches the sidebar search gets a faint accent wash.
func settingRowItem(key, title, desc, keywords string, searchQuery func() string, pal *ui.Memo[theme.Palette], control func()) {
	if phoneOmits(key) {
		return
	}
	if k := phoneKit(); k != nil {
		k.Row("set-row-"+key, title, phoneDesc(key, desc), control)
		return
	}
	matched := func() bool {
		q := ""
		if searchQuery != nil {
			q = searchQuery()
		}
		return q != "" && matchesQuery(q, title, desc, keywords)
	}

	ui.Row().Key("set-row-"+key).
		Style(
			style.Width(style.Fill),
			style.MinHeight(56),
			style.Padding(theme.Space12, theme.Space16),
			style.Align(style.Center),
			style.Justify(style.SpaceBetween),
			style.Gap(theme.Space24),
			style.Background(func() style.Color {
				if matched() {
					return pal.Get().Accent.Alpha(0.07)
				}
				return style.Color{}
			}),
		).
		Children(func() {
			ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(theme.Space2)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
					theme.Label(theme.BodyStrong, title, style.Color{})
					ui.Show(matched, func() {
						theme.TonalChip(theme.ToneAccent, "Match")
					})
				})
				if desc != "" {
					theme.Small.Apply(ui.Text(desc)).
						Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }), style.MaxWidth(settingsDescWidth))
				}
			})
			if control != nil {
				ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8), style.NoShrink(true)).Children(control)
			}
		})
}

func settingRowCard(key, title, desc, keywords string, searchQuery func() string, pal *ui.Memo[theme.Palette], control func()) {
	setCard("set-card-"+key, func() {
		settingRowItem(key, title, desc, keywords, searchQuery, pal, control)
	})
}

// persistPrefs saves what the user has changed in the settings. Unlike a change
// of the window's layout, it says so if there is no hub to save it.
func persistPrefs(st *state.AppState) {
	st.ApplyPreferences(st.Preferences)
	st.Touch(state.DomainData)
	st.SavePreferencesThen(st.Preferences, func(error) {})
}

// savePrefsSaying saves the preferences, and says so once they are.
func savePrefsSaying(st *state.AppState, kind state.ToastKind, title, body string) {
	st.ApplyPreferences(st.Preferences)
	st.Touch(state.DomainData)
	st.SavePreferencesThen(st.Preferences, func(err error) {
		if err == nil {
			st.PushToast(kind, title, body)
		}
	})
}

func ensureBoolPref(ptr **bool, defaultVal bool) *bool {
	if *ptr == nil {
		v := defaultVal
		*ptr = &v
	}
	return *ptr
}

func checkCLIUpdatesNow(st *state.AppState) {
	if st == nil || st.Backend == nil || st.CLIUpdatesLoading {
		return
	}
	st.CLIUpdatesLoading = true
	st.Touch(state.DomainData)
	var res *protocol.ProviderCheckUpdatesResult
	hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
		var err error
		res, err = hub.CheckCLIUpdates(ctx, protocol.ProviderCheckUpdatesParams{Force: true})
		return err
	}, func(err error) {
		st.CLIUpdatesLoading = false
		if err != nil {
			st.Touch(state.DomainData)
			st.PushToast(state.ToastError, "CLI update check failed", err.Error())
			return
		}
		var updates []protocol.CLIUpdateStatus
		if res != nil {
			updates = res.Updates
		}
		st.ApplyCLIUpdates(updates, false)
		st.Touch(state.DomainData)
		outdated := st.OutdatedCLIUpdates()
		if len(outdated) > 0 {
			if st.CLIUpdateDismissed != nil {
				clear(st.CLIUpdateDismissed)
			}
			msg := "1 CLI update available — use the update icon in the top bar"
			if len(outdated) > 1 {
				msg = fmt.Sprintf("%d CLI updates available — use the update icon in the top bar", len(outdated))
			}
			st.PushToast(state.ToastInfo, "CLI updates available", msg)
		} else {
			st.PushToast(state.ToastSuccess, "All CLIs up to date", "All connected provider CLIs are up to date.")
		}
	})
}

func findProviderCLIUpdate(updates []protocol.CLIUpdateStatus, providerID string) (protocol.CLIUpdateStatus, bool) {
	want := strings.ToLower(strings.TrimSpace(providerID))
	var fallback protocol.CLIUpdateStatus
	hasFallback := false
	for _, u := range updates {
		if !strings.EqualFold(strings.TrimSpace(u.Provider), want) {
			continue
		}
		if u.Available {
			return u, true
		}
		if !hasFallback {
			fallback = u
			hasFallback = true
		}
	}
	return fallback, hasFallback
}

func formatVersionTag(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(v), "v") {
		return v
	}
	return "v" + v
}

// --- 1. General ---

// editorRecheck is how long Settings reuses an editor detection result, so
// a newly installed editor shows up without stat calls on every frame.
const editorRecheck = 5 * time.Second

type editorSnapshot struct {
	pref      string
	at        time.Time
	installed []exteditor.Resolved
	effective exteditor.Resolved
	err       error
}

func (p *Pages) editorSnapshot(pref string) editorSnapshot {
	snap := &p.Settings.editorSnap
	if !snap.at.IsZero() && snap.pref == pref && time.Since(snap.at) < editorRecheck {
		return *snap
	}
	env := exteditor.SystemEnv()
	if p.EditorEnv != nil {
		env = p.EditorEnv()
	}
	*snap = editorSnapshot{pref: pref, at: time.Now(), installed: env.Installed()}
	snap.effective, snap.err = env.Resolve(pref)
	return *snap
}

// renderExternalEditorSetting shows the editor "Open in External Editor"
// will actually use and lists only installed editors. The first option,
// "<Editor> (auto)", clears the preference so Nova picks the first
// installed editor.
func (p *Pages) renderExternalEditorSetting(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	if phoneOmits("gen-ext-editor") {
		return
	}
	pref := strings.TrimSpace(st.Preferences.ExternalEditor)
	snap := p.editorSnapshot(pref)

	autoLabel := "None found"
	if len(snap.installed) > 0 {
		autoLabel = snap.installed[0].Editor.Name + " (auto)"
	}
	options := []string{autoLabel}
	for _, r := range snap.installed {
		options = append(options, r.Editor.Name)
	}
	cur := autoLabel
	if snap.err == nil && !snap.effective.Auto {
		cur = snap.effective.Editor.Name
		if !slices.Contains(options, cur) {
			options = append(options, cur)
		}
	}
	curSig := ui.NewSignal(cur)

	desc := "Editor used when opening local files or folders from Nova."
	switch {
	case snap.err != nil:
		desc = "No supported editor found. Install VS Code, Zed, Cursor or Windsurf."
	case pref != "" && snap.effective.Auto:
		desc = fmt.Sprintf("%s is not installed; using %s.", pref, snap.effective.Editor.Name)
	}

	settingRowItem("gen-ext-editor", "External editor", desc, "vscode code cursor zed windsurf editor", q, pal, func() {
		ui.Select(curSig, options).
			Key("set-ext-editor").
			Style(style.Width(150), style.Height(28)).
			OnChange(func() {
				chosen := curSig.Peek()
				if chosen == autoLabel {
					st.Preferences.ExternalEditor = ""
				} else {
					st.Preferences.ExternalEditor = chosen
				}
				persistPrefs(st)
			})
	})
}

func (p *Pages) renderSettingsGeneral(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	c := ui.Current()
	setGroupTitle("Workspace & navigation", nil)
	setCard("set-gen-nav-card", func() {
		layoutSig := prefIntSignal(st, func() int {
			if st.Sidebar.Mode == state.SidebarSplit {
				return 1
			}
			return 0
		})
		settingRowItem("gen-sidebar-layout", "Sidebar layout", "Switch between unified Hybrid threads list or Split Threads / Captains tabs.", "sidebar hybrid split captains", q, pal, func() {
			setSegmented(layoutSig, "Hybrid", "Split").
				Key("set-sb-layout").
				OnChange(func() {
					if layoutSig.Peek() == 1 {
						st.Preferences.SidebarLayout = string(state.SidebarSplit)
					} else {
						st.Preferences.SidebarLayout = string(state.SidebarHybrid)
					}
					persistPrefs(st)
				})
		})

		navSig := prefIntSignal(st, func() int {
			if st.Sidebar.NavPosition == state.NavTop {
				return 1
			}
			return 0
		})
		settingRowItem("gen-pages-pos", "Sidebar pages navigation", "Place primary pages in the compact bottom icon bar or at the top of the sidebar.", "pages top bottom icon bar nav", q, pal, func() {
			setSegmented(navSig, "Bottom Bar", "Top List").
				Key("set-pages-pos").
				OnChange(func() {
					st.Preferences.PagesAtTop = navSig.Peek() == 1
					persistPrefs(st)
				})
		})

		p.renderExternalEditorSetting(st, q, pal)
	})

	setGroupTitle("Composer & runtime", nil)
	setCard("set-gen-run-card", func() {
		settingRowItem(
			"gen-compact-before-expire",
			"Compact before cache expires",
			"Compact idle threads over 200k tokens automatically before their 1-hour prompt cache expires (Claude Code, and Gemini models on Antigravity). A sandbox that goes to sleep before that doesn't compact.",
			"compact cache expire idle 200k claude gemini antigravity",
			q,
			pal,
			func() {
				prefSwitch(st, "set-compact-before-expire", "Toggle Compact before cache expires", func() bool {
					return boolPrefValue(st.Preferences.CompactBeforeExpire, true)
				}, func(v bool) {
					st.Preferences.CompactBeforeExpire = &v
				})
			},
		)

		settingRowItem(
			"gen-keep-running",
			"Keep running in background",
			"Quit without asking while agents are at work, and leave them running. When this is off, Nova asks. Kept on this computer only.",
			"quit background agents daemon ask keep running",
			q,
			pal,
			func() {
				keep := ui.NewSignal(shell.KeepRunningAfterQuit())
				setSwitch(keep).
					Key("set-keep-running").
					Label("Toggle Keep running in background").
					OnChange(func() {
						shell.SetKeepRunningAfterQuit(keep.Peek())
						if err := shell.SaveShellPrefs(st); err != nil {
							st.PushToast(state.ToastError, "Couldn't save the setting", err.Error())
						}
					})
			},
		)

		settingRowItem(
			"gen-prompt-suggestions",
			"Suggest next prompt",
			"Predict a follow-up message in the empty composer after a thread or Captain finishes a turn."+desktopKeys(" Press Tab to fill, Esc to dismiss."),
			"prompt suggestion predict tab ghost autocomplete captain",
			q,
			pal,
			func() {
				prefSwitch(st, "set-prompt-suggestions", "Toggle Suggest next prompt", func() bool {
					return boolPrefValue(st.Preferences.PromptSuggestions, true)
				}, func(v bool) {
					st.Preferences.PromptSuggestions = &v
				})
			},
		)

		settingRowItem(
			"gen-floating-browser",
			"Auto-show floating browser",
			"While an agent uses the browser and its pane is closed or hidden, show the page in a floating browser over the thread, with buttons to dock it back to a pane or close it.",
			"browser floating popover picture agent preview pane dock",
			q,
			pal,
			func() {
				prefSwitch(st, "set-floating-browser", "Toggle Auto-show floating browser", func() bool {
					return boolPrefValue(st.Preferences.AutoShowFloatingBrowser, true)
				}, func(v bool) {
					st.Preferences.AutoShowFloatingBrowser = &v
				})
			},
		)

		settingRowItem(
			"gen-auto-resume-limit",
			"Resume after usage limit resets",
			"When a run stops because a Claude or Codex subscription limit was reached, continue that chat once the limit resets, with the same account and model. You can choose otherwise in each chat.",
			"usage limit rate limit resume continue retry reset subscription",
			q,
			pal,
			func() {
				prefSwitch(st, "set-auto-resume-limit", "Toggle Resume after usage limit resets", func() bool {
					return st.Preferences.AutoResumeAfterLimitEnabled()
				}, func(v bool) {
					st.Preferences.AutoResumeAfterLimit = &v
				})
			},
		)

		settingRowItem(
			"gen-cli-updates",
			"Check for CLI updates",
			"Check connected servers periodically for newer Anthropic, OpenAI, and Antigravity CLI releases.",
			"cli updates version check claude codex antigravity google",
			q,
			pal,
			func() {
				prefSwitch(st, "set-check-cli-updates", "Toggle Check for CLI updates", func() bool {
					return boolPrefValue(st.Preferences.CheckCLIUpdates, true)
				}, func(v bool) {
					st.Preferences.CheckCLIUpdates = &v
				})
				ui.DynamicOn(func() bool {
					st.Track(state.DomainData)
					return st.CLIUpdatesLoading
				}, func(loading bool) {
					checkLbl := "Check now"
					if loading {
						checkLbl = "Checking…"
					}
					btn := setButton("set-cli-check-now", "arrow.clockwise", checkLbl, false, func() {
						checkCLIUpdatesNow(st)
					}).Label("Check now")
					if loading {
						btn.Disabled(true)
					}
				})
			},
		)

		// One wrapper so the card's hairline sits above the row and its install well, not between them.
		ui.Column().Key("set-row-gen-use-rift-worktrees-wrap").Style(style.Width(style.Fill)).Children(func() {
			settingRowItem(
				"gen-use-rift-worktrees",
				"Use Rift for worktrees",
				"Create copy-on-write workspaces with anomalyco/rift (APFS, btrfs, reflinks) instead of git worktree add. Requires the rift CLI.",
				"rift worktree copy-on-write snapshot workspace clonefile install cli",
				q,
				pal,
				func() {
					ui.Show(func() bool {
						st.Track(state.DomainData)
						return st.DaemonInfo != nil
					}, func() {
						ui.DynamicOn(func() bool {
							st.Track(state.DomainData)
							return st.DaemonInfo != nil && st.DaemonInfo.RiftAvailable
						}, func(avail bool) {
							if avail {
								theme.TonalChip(theme.ToneSuccess, "rift installed")
							} else {
								theme.NeutralChip("rift not found")
							}
						})
					})
					prefSwitch(st, "set-use-rift-worktrees", "Toggle Use Rift for worktrees", func() bool {
						return st.Preferences.UseRiftWorktrees
					}, func(v bool) {
						st.Preferences.UseRiftWorktrees = v
					})
				},
			)
			ui.Show(func() bool {
				st.Track(state.DomainData)
				return st.DaemonInfo != nil && !st.DaemonInfo.RiftAvailable
			}, func() {
				renderRiftInstallWell(st, p.Settings, c, pal)
			})
		})
	})
}

// --- 2. Appearance ---

func syncColorDraft(hexStr string, col *ui.Signal[style.Color]) {
	if parsed, ok := theme.ParseHex(hexStr); ok && col.Peek() != parsed {
		col.Set(parsed)
	}
}

func (p *Pages) renderSettingsAppearance(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	ss := p.Settings

	// Keep hex strings and ColorWells synchronized without writing in view body.
	ui.Watch(ss.CustomThemeAccent.Get, func(hex, _ string) {
		syncColorDraft(hex, ss.CustomThemeAccentCol)
	})
	ui.Watch(ss.CustomThemeBackground.Get, func(hex, _ string) {
		syncColorDraft(hex, ss.CustomThemeBgCol)
	})
	ui.Watch(ss.CustomThemeSurface.Get, func(hex, _ string) {
		syncColorDraft(hex, ss.CustomThemeSurfaceCol)
	})
	ui.Watch(func() float32 {
		st.Track(state.DomainData)
		return st.Preferences.EffectiveBackgroundImageOpacity()
	}, func(v, _ float32) {
		f := float64(v)
		if math.Abs(ss.BackgroundOpacityDraft.Peek()-f) > 1e-6 {
			ss.BackgroundOpacityDraft.Set(f)
		}
	})

	activePresetID := func() string {
		st.Track(state.DomainTheme)
		return st.ActiveThemePresetID()
	}

	// Coordinated Themes preset gallery with implicit Glitched default and folded Custom card
	setGroupTitle("Themes", func() {
		ui.Show(func() bool {
			st.Track(state.DomainTheme)
			return st.HasCustomThemeColors()
		}, func() {
			setButton("app-reset-theme-bg", "arrow.counterclockwise", "Reset to default", false, func() {
				st.ClearCustomThemeColors()
				st.Preferences.ActiveThemeID = theme.DefaultPresetID(st.DarkMode)
				st.Accent = theme.DefaultAccentName
				st.AccentColor = theme.AccentByName(theme.DefaultAccentName)
				ss.CustomThemeOpen.Set(false)
				savePrefsSaying(st, state.ToastInfo, "Theme reset", "Restored default background and surface colors")
			})
		})
	})

	ui.Column().Key("set-themes-card").Style(style.Width(style.Fill), style.Gap(theme.Space12)).Children(func() {
		theme.Small.Apply(ui.Text("Choose a coordinated canvas, surface, and accent palette, or create a custom theme.")).
			Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }), style.Padding(0, theme.Space4))

		ui.Row().Key("set-themes-grid").Style(style.Width(style.Fill), style.Wrap(true), style.Gap(theme.Space12), style.Align(style.Stretch)).Children(func() {
			for _, tp := range theme.BuiltInPresets {
				preset := tp
				isActive := func() bool { return strings.EqualFold(activePresetID(), preset.ID) }
				bgCol := func() style.Color { return parseColorOr(preset.BgHex, pal.Get().Panel) }
				surfCol := func() style.Color { return parseColorOr(preset.SurfaceHex, pal.Get().Surface) }
				accCol := func() style.Color { return parseColorOr(preset.AccentHex, pal.Get().Accent) }
				hexPreview := preset.BgHex + " · " + preset.AccentHex
				renderSettingsThemeCard(
					preset.ID, preset.Name, preset.Tagline, hexPreview, preset.Appearance,
					bgCol, surfCol, accCol,
					isActive, pal,
					func() {
						ss.CustomThemeOpen.Set(false)
						applyThemePreset(st, preset)
					},
				)
			}

			// Folded Custom theme option card directly inside the Themes grid
			ui.Watch(func() uint64 {
				return st.Track(state.DomainTheme, state.DomainData)
			}, func(_, _ uint64) { ss.showSavedTheme(st) })
			isCustomActive := func() bool {
				return strings.HasPrefix(strings.ToLower(activePresetID()), "custom-")
			}
			customMode := func() string {
				if ss.CustomThemeMode.Get() == 0 {
					return "light"
				}
				return "dark"
			}
			customHexPreview := func() string {
				return nonEmpty(strings.TrimSpace(ss.CustomThemeBackground.Get()), "#111917") + " · " + nonEmpty(strings.TrimSpace(ss.CustomThemeAccent.Get()), "#8b7cf6")
			}
			renderSettingsThemeCardDynamic(
				"custom",
				"Custom",
				"Pick your own accent, background, and surface colors.",
				customHexPreview,
				customMode,
				func() style.Color { return parseColorOr(ss.CustomThemeBackground.Get(), pal.Get().Canvas) },
				func() style.Color { return parseColorOr(ss.CustomThemeSurface.Get(), pal.Get().Surface) },
				func() style.Color { return parseColorOr(ss.CustomThemeAccent.Get(), pal.Get().Accent) },
				isCustomActive, pal,
				func() {
					ss.CustomThemeOpen.Set(!ss.CustomThemeOpen.Peek())
				},
			)
		})

		// Inline custom theme editor with native color wells.
		ui.Show(ss.CustomThemeOpen.Get, func() {
			setBox("app-custom-theme-inline").
				Children(func() {
					setLine(theme.Space8).Style(style.Justify(style.SpaceBetween)).Children(func() {
						theme.Label(theme.BodyStrong, "Custom Theme", style.Color{})
						setLineEnd(theme.Space8).Children(func() {
							setSegmented(ss.CustomThemeMode, "Light", "Dark").
								Key("ct-mode").
								Label("Custom theme appearance")
							setPrimaryButton("ct-apply", "checkmark", "Apply & Save", func() {
								appMode := "light"
								if ss.CustomThemeMode.Peek() == 1 {
									appMode = "dark"
								}
								accentHex := nonEmpty(strings.TrimSpace(ss.CustomThemeAccent.Peek()), "#8b7cf6")
								bgHex := strings.TrimSpace(ss.CustomThemeBackground.Peek())
								surfaceHex := strings.TrimSpace(ss.CustomThemeSurface.Peek())
								name := nonEmpty(strings.TrimSpace(ss.CustomThemeName.Peek()), "Custom Theme")
								preset := theme.Preset{
									ID:         "custom-" + strings.ToLower(strings.ReplaceAll(nonEmpty(strings.TrimSpace(ss.CustomThemeName.Peek()), "theme"), " ", "-")),
									Name:       name,
									Appearance: appMode,
									AccentHex:  accentHex,
									BgHex:      bgHex,
									SurfaceHex: surfaceHex,
								}
								tokens := map[string]string{"accent": accentHex}
								if bgHex != "" {
									tokens["background"] = bgHex
								}
								if surfaceHex != "" {
									tokens["surface"] = surfaceHex
								}
								ct := protocol.CustomTheme{
									ID:         preset.ID,
									Name:       preset.Name,
									Appearance: preset.Appearance,
									Tokens:     tokens,
								}
								ss.savedThemeShown = true
								st.UpsertCustomTheme(ct)
								applyThemePreset(st, preset)
								hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
									return hub.Call(ctx, protocol.MethodSettingsThemeUpsert, ct, nil)
								}, func(err error) {
									if err != nil {
										st.PushToast(state.ToastError, "Theme not saved", err.Error())
									}
								})
							})
						})
					})

					setField(ss.CustomThemeName).
						Placeholder("Theme name").
						Key("ct-name").
						Label("Custom theme name").
						Style(style.Width(style.Fill))

					setLine(theme.Space12).Children(func() {
						ui.Column().Style(style.Grow(1), style.Gap(theme.Space4)).Children(func() {
							setFieldLabel("Accent")
							ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
								setColorWell(ss.CustomThemeAccentCol).
									Key("ct-accent-well").
									Label("Accent color").
									OnChange(func() {
										ss.CustomThemeAccent.Set(theme.FormatHex(ss.CustomThemeAccentCol.Peek()))
									})
								setMonoField(ss.CustomThemeAccent).
									Placeholder("#8b7cf6").
									OnChange(func() {
										if parsed, ok := theme.ParseHex(ss.CustomThemeAccent.Peek()); ok {
											ss.CustomThemeAccentCol.Set(parsed)
										}
									}).
									Key("ct-accent-hex").
									Label("Accent hex").
									Style(style.Grow(1))
							})
						})

						ui.Column().Style(style.Grow(1), style.Gap(theme.Space4)).Children(func() {
							setFieldLabel("Background")
							ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
								setColorWell(ss.CustomThemeBgCol).
									Key("ct-bg-well").
									Label("Background color").
									OnChange(func() {
										ss.CustomThemeBackground.Set(theme.FormatHex(ss.CustomThemeBgCol.Peek()))
									})
								setMonoField(ss.CustomThemeBackground).
									Placeholder("#111917").
									OnChange(func() {
										if parsed, ok := theme.ParseHex(ss.CustomThemeBackground.Peek()); ok {
											ss.CustomThemeBgCol.Set(parsed)
										}
									}).
									Key("ct-bg-hex").
									Label("Background hex").
									Style(style.Grow(1))
							})
						})

						ui.Column().Style(style.Grow(1), style.Gap(theme.Space4)).Children(func() {
							setFieldLabel("Surface")
							ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
								setColorWell(ss.CustomThemeSurfaceCol).
									Key("ct-surface-well").
									Label("Surface color").
									OnChange(func() {
										ss.CustomThemeSurface.Set(theme.FormatHex(ss.CustomThemeSurfaceCol.Peek()))
									})
								setMonoField(ss.CustomThemeSurface).
									Placeholder("#18221F").
									OnChange(func() {
										if parsed, ok := theme.ParseHex(ss.CustomThemeSurface.Peek()); ok {
											ss.CustomThemeSurfaceCol.Set(parsed)
										}
									}).
									Key("ct-surface-hex").
									Label("Surface hex").
									Style(style.Grow(1))
							})
						})
					})
				})
		})
	})

	setGroupTitle("Appearance & typography", nil)
	setCard("set-app-card", func() {
		modeSig := ui.NewSignal(0)
		ui.Watch(func() string {
			st.Track(state.DomainTheme)
			return st.ThemeMode
		}, func(mode, _ string) {
			idx := 0
			switch mode {
			case "light":
				idx = 1
			case "dark":
				idx = 2
			}
			if modeSig.Peek() != idx {
				modeSig.Set(idx)
			}
		})
		settingRowItem("app-mode", "Appearance mode", "Follow the system appearance or lock Light or Dark mode.", "light dark system theme mode", q, pal, func() {
			setSegmented(modeSig, "System", "Light", "Dark").
				Key("set-theme-mode").
				OnChange(func() {
					modes := []string{"system", "light", "dark"}
					st.SetThemeMode(modes[modeSig.Peek()])
					persistPrefs(st)
				})
		})

		fontSizes := []string{"11", "12", "13", "14", "15", "16", "18"}
		curSizeSig := prefStringSignal(st, func() string {
			return fmt.Sprintf("%.0f", cmp.Or(st.Preferences.CodeFontSize, 13))
		})
		settingRowItem("app-code-font", "Code font size", "Monospace size in DIPs for code editors, diffs, and terminal views.", "font monospace code size", q, pal, func() {
			setSelect(curSizeSig, fontSizes, 90).
				Key("set-code-font").
				OnChange(func() {
					if v, err := strconv.ParseFloat(curSizeSig.Peek(), 32); err == nil {
						st.Preferences.CodeFontSize = float32(v)
						persistPrefs(st)
					}
				})
		})

		diffSig := prefIntSignal(st, func() int {
			if st.Preferences.DiffLayout == "unified" {
				return 1
			}
			return 0
		})
		settingRowItem("app-diff-layout", "Default diff view", "Display PR and turn diffs side-by-side (Split) or inline (Unified).", "diff split unified layout", q, pal, func() {
			setSegmented(diffSig, "Split", "Unified").
				Key("set-diff-layout").
				OnChange(func() {
					if diffSig.Peek() == 1 {
						st.Preferences.DiffLayout = "unified"
					} else {
						st.Preferences.DiffLayout = "split"
					}
					persistPrefs(st)
				})
		})

		// Unified Background mode selector (Wind default, Color, Aurora, Dot Grid, Starfield, Image)
		bgModes := []string{
			theme.BgEffectWind,
			theme.BgEffectColor,
			theme.BgEffectAurora,
			theme.BgEffectDots,
			theme.BgEffectStars,
			theme.BgEffectImage,
		}
		bgSig := ui.NewSignal(0)
		ui.Watch(func() string {
			st.Track(state.DomainTheme, state.DomainData)
			return st.ActiveBackgroundMode()
		}, func(activeBg, _ string) {
			idx := 0
			for i, m := range bgModes {
				if m == activeBg {
					idx = i
					break
				}
			}
			if bgSig.Peek() != idx {
				bgSig.Set(idx)
			}
		})

		bgMatched := func() bool {
			query := q()
			return query != "" && matchesQuery(query, "Background", "wind color aurora dot grid starfield image wallpaper opacity canvas", "background effect")
		}
		bgImgSig := ss.backgroundImage.bind(st, func() string { return st.Preferences.BackgroundImage })
		saveImage := func(title string) {
			saveText(st, title, bgImgSig.Peek(), textEdit{"backgroundImage", &ss.backgroundImage, bgImgSig.Peek()})
		}

		ui.Column().Key("set-row-app-bg").
			Style(
				style.Width(style.Fill),
				style.Padding(theme.Space12, theme.Space16),
				style.Gap(theme.Space12),
				style.Background(func() style.Color {
					if bgMatched() {
						return pal.Get().Accent.Alpha(0.07)
					}
					return style.Color{}
				}),
			).
			Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space12), style.Wrap(true)).Children(func() {
					ui.Column().Style(style.Grow(1), style.Shrink(1), style.Basis(240), style.Gap(theme.Space2)).Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
							theme.Label(theme.BodyStrong, "Background", style.Color{})
							ui.Show(bgMatched, func() {
								theme.TonalChip(theme.ToneAccent, "Match")
							})
						})
						theme.Small.Apply(ui.Text(phoneDesc("app-bg", "Choose a live canvas effect, solid theme color, or custom wallpaper behind Home and Chat."))).
							Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }), style.MaxWidth(settingsDescWidth))
					})
					setSegmented(bgSig, "Wind", "Color", "Aurora", "Dot Grid", "Starfield", "Image").
						Key("set-bg-mode").
						Label("Background mode").
						OnChange(func() {
							chosen := bgModes[bgSig.Peek()]
							st.Preferences.BackgroundMode = chosen
							st.Preferences.WindBackground = (chosen == theme.BgEffectWind)
							persistPrefs(st)
						})
				})

				ui.Show(func() bool {
					st.Track(state.DomainTheme, state.DomainData)
					return st.ActiveBackgroundMode() == theme.BgEffectImage
				}, func() {
					setInset("set-bg-image-controls").
						Children(func() {
							setLine(theme.Space8).Children(func() {
								setMonoField(bgImgSig).
									Placeholder("/path/to/wallpaper.png").
									OnSubmit(func() { saveImage("") }).
									OnChange(ss.backgroundImage.typed).
									Key("set-bg-image-path").
									Label("Background image path").
									Style(style.Grow(1))
								if !phoneOmits("set-bg-image-browse") {
									setButton("set-bg-image-browse", "photo", "Browse…", false, func() {
										pickFn := OnPickBackgroundImage
										if pickFn == nil {
											pickFn = p.OnBrowseFile
										}
										if pickFn != nil {
											epoch := st.HubEpoch()
											pickFn(func(picked string) {
												picked = strings.TrimSpace(picked)
												if picked == "" || st.HubEpoch() != epoch {
													return
												}
												bgImgSig.Set(picked)
												saveImage("Background updated")
											})
										} else {
											st.PushToast(state.ToastInfo, "Choose image", "Enter an image file path in the field.")
										}
									})
								}
								setButton("set-bg-image-clear", "xmark", "Clear", false, func() {
									bgImgSig.Set("")
									saveImage("")
								})
							})

							unsavedText(st, &ss.backgroundImage)
							ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space12)).Children(func() {
								theme.SmallStrong.Apply(ui.Text("Opacity")).
									Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
								ui.Slider(ss.BackgroundOpacityDraft, 0.05, 0.85).
									Key("set-bg-image-opacity").
									Label("Background image opacity").
									OnChange(func() {
										st.Preferences.BackgroundImageOpacity = float32(ss.BackgroundOpacityDraft.Peek())
										persistPrefs(st)
									}).
									Style(style.Grow(1))
								theme.Tabular(theme.Small.Apply(ui.Text(func() string {
									pct := int(math.Round(ss.BackgroundOpacityDraft.Get() * 100))
									return fmt.Sprintf("%d%%", pct)
								}))).Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }), style.Width(38))
							})
						})
				})
			})
	})
}

func renderSettingsThemeCard(
	id, name, tagline, hexPreview, appearance string,
	bgCol, surfCol, accCol func() style.Color,
	isActive func() bool,
	pal *ui.Memo[theme.Palette],
	onClick func(),
) {
	renderSettingsThemeCardDynamic(
		id, name, tagline,
		func() string { return hexPreview },
		func() string { return appearance },
		bgCol, surfCol, accCol,
		isActive, pal, onClick,
	)
}

func renderSettingsThemeCardDynamic(
	id, name, tagline string,
	hexPreview, appearance func() string,
	bgCol, surfCol, accCol func() style.Color,
	isActive func() bool,
	pal *ui.Memo[theme.Palette],
	onClick func(),
) {
	basis := style.Of(style.Basis(220), style.MaxWidth(248))
	small := phoneKit() != nil // two beside each other, down to 320 points
	if small {
		basis = style.Of(style.Basis(120), style.MinWidth(0))
	}
	card := theme.CardButton("set-theme-"+id).
		Style(
			style.Direction(style.Vertical),
			style.Grow(1),
			basis,
			style.Padding(theme.Space6, theme.Space6, theme.Space8, theme.Space6),
			style.Gap(theme.Space8),
			style.Dynamic(func() style.Attr {
				if isActive() {
					acc := pal.Get().Accent
					return style.Of(
						style.BorderColor(acc),
						style.Shadow([]style.BoxShadow{{X: 0, Y: 0, Blur: 0, Spread: 3, Color: acc.Alpha(0.18)}}),
					)
				}
				return style.Attr{}
			}),
		).
		Label(name)
	card.OnClick(onClick)
	card.Children(func() {
		themeMiniature(appearance, bgCol, surfCol, accCol)
		ui.Column().Style(style.Width(style.Fill), style.Gap(theme.Space2), style.Padding(0, theme.Space4)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8)).Children(func() {
				theme.Label(theme.BodyStrong, name, style.Color{}).Style(style.SingleLine(true))
				theme.Small.Apply(ui.Text(func() string {
					if appearance() == "light" {
						return "light"
					}
					return "dark"
				})).Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
			})
			if tagline != "" && !small {
				theme.Small.Apply(ui.Text(tagline)).
					Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }), style.MaxLines(2))
			}
		})
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space6), style.Padding(0, theme.Space4)).Children(func() {
			if !small {
				theme.Small.Apply(ui.Text(hexPreview)).
					Style(style.TextColor(func() style.Color { return pal.Get().TextFaint }), style.Font("monospace"), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
			}
			ui.Show(isActive, func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space4), style.NoShrink(true)).Children(func() {
					theme.Icon("checkmark.circle.fill", theme.IconControl, style.Palette.Accent)
					theme.SmallStrong.Apply(ui.Text("Active")).
						Style(style.TextColor(func() style.Color { return pal.Get().AccentInk }), style.SingleLine(true))
				})
			})
		})
	})
}

// themeMiniature draws a small window in a preset's own palette: chrome with
// a sidebar, the panel above it, a card with a line of text and the accent.
func themeMiniature(appearance func() string, bgCol, surfCol, accCol func() style.Color) {
	mp := ui.NewMemo(func() theme.Palette {
		acc := accCol()
		base := theme.DarkPalette(acc)
		if appearance() == "light" {
			base = theme.LightPalette(acc)
		}
		return theme.ApplyPaletteOverrides(base, theme.Overrides{Accent: acc, Background: bgCol(), Surface: surfCol()})
	})
	ui.Row().
		Style(
			style.Width(style.Fill),
			style.Height(64),
			style.Padding(theme.Space6),
			style.Gap(theme.Space6),
			style.Radius(theme.RowRadius),
			style.Background(func() style.Color { return mp.Get().Chrome }),
			style.BorderWidth(theme.HairlineWidth),
			style.BorderColor(func() style.Color { return mp.Get().Border }),
			style.Overflow(style.Clip),
		).
		Children(func() {
			ui.Column().Style(style.Width(26), style.Gap(theme.Space4), style.Padding(theme.Space4, theme.Space2)).Children(func() {
				ui.Box().Style(style.Width(style.Fill), style.Height(4), style.Radius(2), style.Background(func() style.Color { return mp.Get().Accent }))
				for _, w := range []float32{18, 14, 20} {
					ui.Box().Style(style.Width(w), style.Height(4), style.Radius(2), style.Background(func() style.Color { return mp.Get().TextFaint.Alpha(0.6) }))
				}
			})
			ui.Column().
				Style(
					style.Grow(1),
					style.Padding(theme.Space6, theme.Space8),
					style.Gap(theme.Space4),
					style.Radius(theme.ControlRadius),
					style.Background(func() style.Color { return mp.Get().Panel }),
					style.BorderWidth(theme.HairlineWidth),
					style.BorderColor(func() style.Color { return mp.Get().PanelBorder }),
				).
				Children(func() {
					theme.SmallStrong.Apply(ui.Text("Aa")).Style(style.TextColor(func() style.Color { return mp.Get().Text }), style.SingleLine(true))
					ui.Row().
						Style(
							style.Width(style.Fill),
							style.Height(18),
							style.Padding(0, theme.Space6),
							style.Gap(theme.Space6),
							style.Align(style.Center),
							style.Radius(theme.KbdRadius),
							style.Background(func() style.Color { return mp.Get().Card }),
							style.BorderWidth(theme.HairlineWidth),
							style.BorderColor(func() style.Color { return mp.Get().Border }),
						).
						Children(func() {
							ui.Box().Style(style.Width(40), style.Height(4), style.Radius(2), style.Background(func() style.Color { return mp.Get().TextMuted.Alpha(0.7) }))
							ui.Box().Style(style.Grow(1))
							ui.Box().Style(style.Width(18), style.Height(10), style.Radius(theme.PillRadius), style.Background(func() style.Color { return mp.Get().Accent }))
						})
				})
		})
}

// --- 3. Profile ---

func (p *Pages) renderSettingsProfile(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	ss := p.Settings
	nameSig := ss.userName.bind(st, func() string { return st.Preferences.UserName })
	emailSig := ss.userEmail.bind(st, func() string { return st.Preferences.UserEmail })

	setGroupTitle("Local author identity", nil)
	setCard("set-prof-card", func() {
		settingRowItem("prof-name", "Display / Git Name", "For comments on issues, and for commits Nova makes where git knows no author of its own.", "profile name author", q, pal, func() {
			setField(nameSig).
				Placeholder("Local Developer").
				OnChange(ss.userName.typed).
				Key("set-prof-name").
				Style(style.Width(240))
		})
		settingRowItem("prof-email", "Git Email", "For commits Nova makes where git knows no author of its own.", "profile email author", q, pal, func() {
			setField(emailSig).
				Placeholder("dev@localhost").
				OnChange(ss.userEmail.typed).
				Key("set-prof-email").
				Style(style.Width(240))
			setPrimaryButton("set-prof-save", "checkmark", "Save", func() {
				saveText(st, "Profile saved", nameSig.Peek(),
					textEdit{"userName", &ss.userName, nameSig.Peek()},
					textEdit{"userEmail", &ss.userEmail, emailSig.Peek()})
			})
		})
	})
	unsavedText(st, &ss.userName, &ss.userEmail)
}

// --- 4. Notifications & macOS Permissions (plugins/permissionflow) ---

func (p *Pages) renderSettingsNotifications(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	ss := p.Settings
	if ss.PermStatuses == nil {
		ss.PermStatuses = make(map[permissionflow.Permission]permissionflow.Status)
	}

	setGroupTitle("Alerts & sound", nil)
	setCard("set-notif-card", func() {
		settingRowItem("notif-sys", "System notifications", "Say so when work that you started is finished, and when an agent fails or needs an answer.", "notifications alerts macos", q, pal, func() {
			if k := phoneKit(); k != nil {
				k.Notifications()
				return
			}
			prefSwitch(st, "set-sys-notif", "System notifications", func() bool {
				return st.Preferences.SystemNotifications
			}, func(v bool) {
				st.Preferences.SystemNotifications = v
			})
		})

		soundOptions := []string{"none"}
		if st.Sound != nil {
			soundOptions = append(soundOptions, st.Sound.Names()...)
		} else {
			soundOptions = append(soundOptions, "bloom", "chime", "droplet", "knock", "trio")
		}
		curSoundSig := prefStringSignal(st, func() string {
			if st.Preferences.CompletionSound == "" {
				return "none"
			}
			return st.Preferences.CompletionSound
		})
		settingRowItem("notif-sound", "Completion sound", "Play a procedural audio chime when a run settles.", "sound audio chime bloom test", q, pal, func() {
			setSelect(curSoundSig, soundOptions, 130).
				Key("set-comp-sound").
				OnChange(func() {
					chosen := curSoundSig.Peek()
					if chosen == "none" {
						st.Preferences.CompletionSound = ""
					} else {
						st.Preferences.CompletionSound = chosen
					}
					persistPrefs(st)
				})
			setButton("set-test-sound", "bolt", "Test Sound", false, func() {
				name := st.Preferences.CompletionSound
				if name == "" {
					name = "chime"
				}
				if st.Sound != nil {
					st.Sound.Play(name)
				}
				st.PushToast(state.ToastInfo, "Playing sound", "Cue: "+name)
			})
		})
	})

	renderPushCard(st, q, pal)

	if phoneOmits("notif-permflow-card") {
		return
	}

	// macOS PermissionFlow status card
	perms := []permissionflow.Permission{
		permissionflow.Notifications,
		permissionflow.Accessibility,
		permissionflow.ScreenRecording,
		permissionflow.Microphone,
		permissionflow.FullDiskAccess,
	}
	checkAll := func() {
		fn := p.CheckPermission
		if fn == nil {
			fn = permissionflow.Check
		}
		for _, perm := range perms {
			status, _ := fn(perm)
			ss.PermStatuses[perm] = status
		}
		ss.PermChecked = true
		ss.permRev.Set(ss.permRev.Peek() + 1)
	}

	setGroupTitle("macOS System Permissions", func() {
		setButton("perm-refresh", "arrow.clockwise", "Check Permissions", false, func() {
			checkAll()
			st.PushToast(state.ToastInfo, "Permissions checked", "Updated macOS TCC permission status")
		})
	})
	setCard("notif-permflow-card", func() {
		for _, perm := range perms {
			pr := perm
			ui.Row().Key("perm-row-"+string(pr)).
				Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16), style.Align(style.Center), style.Justify(style.SpaceBetween)).
				Children(func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
						ui.DynamicOn(func() style.Color {
							_ = ss.permRev.Get()
							return pal.Get().Tone(permissionTone(ss.PermStatuses[pr])).Solid
						}, func(c style.Color) {
							theme.Icon("shield", theme.IconControl, c)
						})
						theme.BodyStrong.Apply(ui.Text(pr.Title())).Style(style.TextColor(style.Palette.Text))
					})
					ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
						ui.DynamicOn(ss.permRev.Get, func(_ int) {
							status := ss.PermStatuses[pr]
							tone := permissionTone(status)
							label := status.String()
							if !ss.PermChecked {
								label = "not checked"
							}
							theme.TonalChip(tone, label)
						})
						setButton("perm-open-"+string(pr), "gearshape", "System Settings", false, func() {
							if p.OpenPermSetting != nil {
								_ = p.OpenPermSetting(pr)
								return
							}
							_ = openSystemPermissionSettings(pr)
						})
					})
				})
		}
	})
}

const macOSNotificationsSettingsURL = "x-apple.systempreferences:com.apple.Notifications-Settings.extension"

var openMacOSURL = func(target string) error {
	return exec.Command("open", target).Start()
}

func openSystemPermissionSettings(pr permissionflow.Permission) error {
	if runtime.GOOS == "darwin" && pr == permissionflow.Notifications {
		return openMacOSURL(macOSNotificationsSettingsURL)
	}
	return permissionflow.OpenSettings(pr)
}

func permissionTone(s permissionflow.Status) theme.Tone {
	switch s {
	case permissionflow.Granted:
		return theme.ToneSuccess
	case permissionflow.Denied:
		return theme.ToneDanger
	case permissionflow.NotDetermined:
		return theme.ToneWarning
	default:
		return theme.ToneNeutral
	}
}

// --- 5. Shortcuts ---

func defaultShortcutsCatalog() []protocol.ShortcutBinding {
	return []protocol.ShortcutBinding{
		{Action: "commandMenu.toggle", Keys: "Cmd+K", Category: "Navigation", Label: "Toggle Command Palette"},
		{Action: "sidebar.toggle", Keys: "Cmd+B", Category: "Navigation", Label: "Toggle Left Sidebar"},
		{Action: "settings.open", Keys: "Cmd+,", Category: "Navigation", Label: "Open Settings"},
		{Action: "tab.new", Keys: "Cmd+T", Category: "Tabs", Label: "New Window Tab"},
		{Action: "tab.close", Keys: "Cmd+W", Category: "Tabs", Label: "Close Active Tab"},
		{Action: "tab.reopen", Keys: "Cmd+Shift+T", Category: "Tabs", Label: "Reopen Closed Tab"},
		{Action: "history.back", Keys: "Cmd+[", Category: "Navigation", Label: "Navigate Back"},
		{Action: "history.forward", Keys: "Cmd+]", Category: "Navigation", Label: "Navigate Forward"},
		{Action: "thread.new", Keys: "Cmd+N", Category: "Threads", Label: "New Thread"},
		{Action: "pane.toggle", Keys: "Cmd+\\", Category: "Panes", Label: "Toggle Right Inspector Pane"},
		{Action: "shell.focus", Keys: "Cmd+J", Category: "Panes", Label: "Open / Focus Shell Terminal"},
		{Action: "diffs.open", Keys: "Cmd+D", Category: "Panes", Label: "Open Diffs Pane"},
		{Action: "files.search", Keys: "Cmd+Shift+F", Category: "Panes", Label: "Search Workspace Files"},
		{Action: state.ActionChatFind, Keys: "Cmd+F", Category: "Threads", Label: chat.FindInChat},
		{Action: state.ActionRequestAllow, Keys: "Cmd+Enter", Category: "Approvals", Label: "Allow or Confirm Request"},
		{Action: state.ActionComposerSubmitAndNext, Keys: "Cmd+Enter", Category: "Composer", Label: "Send & Next Thread"},
		{Action: state.ActionComposerSubmitOther, Keys: "Cmd+Shift+Enter", Category: "Composer", Label: "Steer Instead of Queue, or Queue Instead of Steer"},
	}
}

// effectiveShortcutsCatalog is the catalog with saved keys in place of the
// defaults, so actions added after the shortcuts were saved still show.
func effectiveShortcutsCatalog(saved []protocol.ShortcutBinding) []protocol.ShortcutBinding {
	out := defaultShortcutsCatalog()
	known := make(map[string]int, len(out))
	for i, sc := range out {
		known[sc.Action] = i
	}
	for _, sc := range saved {
		if i, ok := known[sc.Action]; ok {
			out[i].Keys = sc.Keys
		} else {
			out = append(out, sc)
		}
	}
	return out
}

func (p *Pages) renderSettingsShortcuts(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	ss := p.Settings

	setBoxGap()
	settingRowCard("sc-opt-meta", "Terminal Option-as-Meta", "Treat macOS Option key as Meta/Esc inside embedded PTY shell panes.", "option meta alt terminal", q, pal, func() {
		prefSwitch(st, "set-opt-meta", "Terminal Option-as-Meta", func() bool {
			return st.Preferences.OptionAsMeta
		}, func(v bool) {
			st.Preferences.OptionAsMeta = v
		})
	})

	if phoneKit() != nil {
		setGroupTitle("Keys of the desktop app", nil)
	}
	setLine(theme.Space8).Style(style.Justify(style.SpaceBetween)).Children(func() {
		setField(ss.ShortcutSearch).
			Placeholder("Search shortcuts...").
			Key("sc-search").
			Style(style.Width(260))
		setButton("sc-reset", "arrow.clockwise", "Reset Defaults", false, func() {
			st.Preferences.Shortcuts = defaultShortcutsCatalog()
			ss.RebindingAction.Set("")
			ss.shortcutsRev.Set(ss.shortcutsRev.Peek() + 1)
			savePrefsSaying(st, state.ToastInfo, "Shortcuts reset", "Restored default Nova keybindings")
		})
	})

	filteredShortcuts := ui.NewMemoFunc(func() []protocol.ShortcutBinding {
		st.Track(state.DomainData)
		_ = ss.shortcutsRev.Get()
		list := effectiveShortcutsCatalog(st.Preferences.Shortcuts)
		filterQ := strings.TrimSpace(ss.ShortcutSearch.Get())
		if filterQ == "" && q != nil {
			filterQ = q()
		}
		out := make([]protocol.ShortcutBinding, 0, len(list))
		for _, sc := range list {
			if filterQ == "" || matchesQuery(filterQ, sc.Label, sc.Action, sc.Category, sc.Keys) {
				out = append(out, sc)
			}
		}
		return out
	}, func(a, b []protocol.ShortcutBinding) bool {
		if len(a) != len(b) {
			return false
		}
		for i := range a {
			if a[i] != b[i] {
				return false
			}
		}
		return true
	})

	setBoxGap()
	setCard("sc-list-card", func() {
		ui.For(filteredShortcuts.Get, func(sc protocol.ShortcutBinding) string { return sc.Action }, func(sc protocol.ShortcutBinding) {
			act := sc.Action
			setListItem("sc-row-" + act).
				Style(style.Padding(theme.Space6, theme.Space16)).
				Children(func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space12), style.Grow(1), style.Shrink(1), setBeside(180), style.Wrap(phoneKit() != nil)).Children(func() {
						theme.Label(theme.BodyStrong, sc.Label, style.Color{}).Style(style.SingleLine(phoneKit() == nil))
						theme.Small.Apply(ui.Text(sc.Category)).Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
					})
					ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.Wrap(phoneKit() != nil)).Children(func() {
						ui.Show(func() bool { return ss.RebindingAction.Get() == act }, func() {
							setField(ss.RebindDraftKeys).
								Key("sc-rebind-input-" + act).
								Label("Keys for " + sc.Label).
								Placeholder(phoneText("", "Such as Cmd+Shift+K")).
								Style(style.Width(120))
							setPrimaryButton("sc-rebind-save-"+act, "checkmark", "Set", func() {
								if len(st.Preferences.Shortcuts) == 0 {
									st.Preferences.Shortcuts = defaultShortcutsCatalog()
								}
								trimmed := strings.TrimSpace(ss.RebindDraftKeys.Peek())
								// A key that types is no shortcut the app takes
								// (shell.ResolveShortcut): refused, the row
								// keeping its binding, the field open to fix it.
								if trimmed != "" {
									if reason := shortcutRefusal(act, trimmed); reason != "" {
										st.PushToast(state.ToastError, "Shortcut not set", reason)
										return
									}
								}
								if trimmed != "" {
									found := false
									for idx := range st.Preferences.Shortcuts {
										if st.Preferences.Shortcuts[idx].Action == act {
											st.Preferences.Shortcuts[idx].Keys = trimmed
											found = true
											break
										}
									}
									if !found {
										entry := sc
										entry.Keys = trimmed
										st.Preferences.Shortcuts = append(st.Preferences.Shortcuts, entry)
									}
									ss.shortcutsRev.Set(ss.shortcutsRev.Peek() + 1)
									persistPrefs(st)
									if other := shortcutAlsoOf(st, act); other != "" {
										st.PushToast(state.ToastWarning, trimmed+" is taken", other+" has these keys too, so only one of them works.")
									}
								}
								ss.RebindingAction.Set("")
							})
						}, func() {
							// The binding in force: a saved one the app ignores
							// (from before Settings refused it) shows the
							// action's default, the saved keys noted.
							keys, ignored := sc.Keys, ""
							if shortcutRefusal(act, sc.Keys) != "" {
								keys, ignored = defaultShortcutKeys(act), sc.Keys
							}
							label := sc.Label + ": " + keys
							if ignored != "" {
								label += ", " + ignored + " ignored"
							}
							ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6)).Label(label).Children(func() {
								shortcutKeycaps(keys)
								if ignored != "" {
									theme.Small.Apply(ui.Text(ignored+" ignored")).Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
								}
							})
							setAction("sc-rebind-"+act, theme.ButtonGhost, "", "Rebind", func() {
								ss.RebindingAction.Set(act)
								ss.RebindDraftKeys.Set(sc.Keys)
							})
						})
					})
				})
		})
	})
}

// shortcutRefusal says why keys can't bind a shortcut, "" when they can:
// not a key combination, or a key that types text, which the app ignores
// (shell.ResolveShortcut).
func shortcutRefusal(action, keys string) string {
	mods, key, ok := shell.ParseShortcut(keys)
	switch {
	case !ok:
		return keys + " is not a key combination, as Cmd+K or Ctrl+Shift+P."
	case shell.ShortcutTypesText(mods, key):
		return keys + " types text, so it can't be a shortcut: add Cmd or Ctrl."
	case state.ShortcutReservedForAction(action, mods, key):
		return keys + " is reserved by the composer: add Cmd, Ctrl, or Alt."
	}
	return ""
}

// shortcutAlsoOf names another shortcut with the keys that action has now, or
// "" when there is none.
func shortcutAlsoOf(st *state.AppState, action string) string {
	mods, key, ok := shell.ResolveShortcut(st, action)
	if !ok {
		return ""
	}
	for _, sc := range defaultShortcutsCatalog() {
		if m, k, ok := shell.ResolveShortcut(st, sc.Action); ok && sc.Action != action && m == mods && k == key {
			return sc.Label
		}
	}
	return ""
}

// defaultShortcutKeys is the keys action has by default, those
// shell.ResolveShortcut falls back to.
func defaultShortcutKeys(action string) string {
	if keys, ok := shell.DefaultShortcutBindings()[action]; ok {
		return keys
	}
	for _, sc := range defaultShortcutsCatalog() {
		if sc.Action == action {
			return sc.Keys
		}
	}
	return ""
}

// shortcutKeycaps draws "Cmd+Shift+T" as one keycap per key: ⌘ ⇧ T.
func shortcutKeycaps(keys string) {
	glyphs := map[string]string{"cmd": "⌘", "shift": "⇧", "alt": "⌥", "option": "⌥", "opt": "⌥", "ctrl": "⌃", "control": "⌃", "enter": "↵", "return": "↵"}
	ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space4), style.NoShrink(true)).Children(func() {
		for _, k := range strings.Split(keys, "+") {
			k = strings.TrimSpace(k)
			if k == "" {
				k = "+"
			}
			if g, ok := glyphs[strings.ToLower(k)]; ok {
				k = g
			}
			theme.Keycap(k)
		}
	})
}

// --- 6. Providers & Models ---

func resolveEffectiveDefaultSelection(st *state.AppState) (provID, modelID string) {
	st.Track(state.DomainData)
	return st.ModelSelection(st.Preferences.DefaultProviderID, st.Preferences.DefaultModelID)
}

func buildGroupedModelMenu(m *ui.Menu, st *state.AppState, selectedProvID, selectedModelID, filterProvID string, onSelect func(provID, modelID string)) {
	groups := st.ModelGroups()
	rendered := 0
	for _, grp := range groups {
		g := grp
		if filterProvID != "" && g.ProviderID != filterProvID {
			continue
		}
		if rendered > 0 {
			m.Separator()
		}
		rendered++
		statusHint := "Ready"
		if !g.Available {
			statusHint = "Unavailable"
		} else if !g.Authenticated {
			statusHint = "Sign in required"
		}
		m.Item(g.ProviderName).Trailing(statusHint).Disabled(true)
		if len(g.Models) == 0 {
			if g.Available && g.Authenticated {
				sel := selectedProvID == g.ProviderID && selectedModelID == ""
				m.Item(g.ProviderName + " Default").
					Subtitle("Use " + g.ProviderName + "'s default model").
					Radio(sel).
					OnClick(func() {
						onSelect(g.ProviderID, "")
					})
			} else {
				m.Item("No models available").Disabled(true)
			}
			continue
		}
		for _, mod := range g.Models {
			id := mod.ID
			provID := g.ProviderID
			name := nonEmpty(mod.Name, mod.ID)
			sel := selectedModelID == id && (selectedProvID == "" || selectedProvID == provID)
			it := m.Item(name).Radio(sel)
			if state.IsDefaultModel(g, mod) {
				it.Subtitle("Default")
			}
			it.OnClick(func() {
				onSelect(provID, id)
			})
		}
	}
	if rendered == 0 {
		if st != nil && st.ProvidersLoading {
			m.Item("Loading CLI models…").Disabled(true)
		} else {
			m.Item("No CLI models found").Disabled(true)
		}
	}
	m.Separator()
	m.Item("Refresh models").Subtitle("Re-probe installed Claude & Codex CLIs").OnClick(func() {
		refreshProvidersAndModels(st, func(err error) {
			if err != nil {
				st.PushToast(state.ToastError, "Model refresh failed", err.Error())
				return
			}
			st.PushToast(state.ToastSuccess, "Models refreshed", fmt.Sprintf("Loaded %d live CLI models", len(st.Models)))
		})
	})
}

func refreshProvidersAndModels(st *state.AppState, onDone func(error)) {
	st.ProvidersLoading = true
	st.Touch(state.DomainData)
	var res protocol.ProviderListResult
	hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
		if err := hub.Call(ctx, protocol.MethodProviderProbe, protocol.ProviderProbeParams{}, &res); err == nil {
			return nil
		}
		listed, err := hub.ListProviders(ctx)
		if err != nil {
			return err
		}
		res = listed
		return nil
	}, func(err error) {
		st.ProvidersLoading = false
		if err == nil {
			st.SetProviders(res.Providers)
		}
		st.Touch(state.DomainData)
		if onDone != nil {
			onDone(err)
		}
	})
}

func (p *Pages) renderSettingsProvidersModels(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	ss := p.Settings

	// Local CLI providers, probed live.
	setGroupTitle("Providers", nil)
	setBox("prov-cli-card").Children(func() {
		setBoxHeader("Local CLI Providers", "Live probe of Anthropic, OpenAI, and Antigravity CLIs, login state, versions, and supported models.", func() {
			setButton("prov-reprobe", "arrow.clockwise", "Re-probe CLIs", false, func() {
				ss.ProbingProviders.Set(true)
				refreshProvidersAndModels(st, func(err error) {
					ss.ProbingProviders.Set(false)
					if err != nil {
						st.PushToast(state.ToastError, "Provider probe failed", err.Error())
						return
					}
					st.PushToast(state.ToastSuccess, "Providers probed", fmt.Sprintf("Checked CLIs and discovered %d live models", len(st.Models)))
				})
			})
		})

		ui.Show(func() bool {
			st.Track(state.DomainData)
			return len(st.Providers) == 0
		}, func() {
			theme.Small.Apply(ui.Text("No CLI providers probed yet. Click Re-probe CLIs to discover installed CLIs and live models.")).
				Style(style.TextColor(style.Palette.TextMuted))
		})

		setRows("prov-rows", func() {
			ui.For(func() []protocol.ProviderInfo {
				st.Track(state.DomainData)
				return slices.Clone(st.Providers)
			}, func(pr protocol.ProviderInfo) string { return pr.ID }, func(pr protocol.ProviderInfo) {
				provID := pr.ID
				curProv := func() protocol.ProviderInfo {
					st.Track(state.DomainData)
					for _, item := range st.Providers {
						if item.ID == provID {
							return item
						}
					}
					return pr
				}
				setListItem("prov-row-" + provID).
					Style(style.Padding(theme.Space12, 0)).
					Children(func() {
						ui.Dynamic(func() {
							prov := curProv()
							updInfo, hasUpdInfo := findProviderCLIUpdate(st.CLIUpdates, prov.ID)
							labName := theme.LabName(prov.ID)
							labSub := theme.LabSubtitle(prov.ID)
							versionStr := nonEmpty(prov.Version, updInfo.Installed)

							ui.Row().Style(style.Grow(1), style.Shrink(1), setBeside(260), style.Align(style.Center), style.Gap(theme.Space12)).Children(func() {
								theme.ProviderTile(prov.ID, 28)
								ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(theme.Space4)).Children(func() {
									ui.Row().Style(style.Align(style.Center), style.Wrap(true), style.Gap(theme.Space6)).Children(func() {
										theme.BodyStrong.Apply(ui.Text(labName)).Style(style.TextColor(style.Palette.Text), style.SingleLine(true))
										if labSub != "" && !strings.EqualFold(labSub, labName) {
											theme.Small.Apply(ui.Text(labSub)).Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
										}
										if versionStr != "" {
											theme.NeutralChip(formatVersionTag(versionStr))
										}
										if hasUpdInfo && updInfo.Available {
											updText := "Update available"
											if updInfo.Latest != "" {
												updText = "Update " + formatVersionTag(updInfo.Latest)
											}
											openUpdates := func() {
												st.ShowCLIUpdatePopup = true
												st.Touch(state.DomainModal, state.DomainData)
											}
											if phoneKit() != nil {
												setButton("prov-upd-"+prov.ID, "arrow.down.circle", updText, false, openUpdates)
											} else {
												ui.ButtonBase().Key("prov-upd-" + prov.ID).
													Label(updText).
													Style(style.Cursor(style.CursorPointer)).
													OnClick(openUpdates).
													Children(func() {
														theme.Chip(theme.ChipSpec{Kind: theme.ChipTonal, Tone: theme.ToneWarning, Icon: "arrow.down.circle", Label: updText})
													})
											}
										} else if hasUpdInfo && (!updInfo.Checked.IsZero() || updInfo.Latest != "") {
											theme.TonalChip(theme.ToneSuccess, "Up to date")
										}
										if prov.Available {
											theme.TonalChip(theme.ToneSuccess, "Installed")
										} else {
											theme.TonalChip(theme.ToneDanger, "Not Found")
										}
										if prov.Authenticated {
											theme.TonalChip(theme.ToneSuccess, "Logged In")
										} else {
											theme.TonalChip(theme.ToneWarning, "Sign In Needed")
										}
										if st.IsProviderPooled(prov.ID) {
											theme.TonalChip(theme.ToneAccent, "Proxied")
										}
									})
									meta := nonEmpty(prov.BinaryPath, prov.ID)
									if prov.AccountLabel != "" {
										meta += " · " + prov.AccountLabel
									}
									if plan := providerPlan(st, prov); plan != "" {
										meta += " · " + plan
									}
									theme.Small.Apply(ui.Text(meta)).Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
								})
							})
							if prov.DefaultModel != "" {
								theme.NeutralChip(prov.DefaultModel)
							}
						})
					})
			})
		})
	})

	setGroupTitle("Defaults", nil)
	setCard("set-mod-defaults-card", func() {
		settingRowItem("mod-def-model", "Default model", "Provider and model selected for new local threads.", "model default provider anthropic openai google claude codex antigravity", q, pal, func() {
			choose := func(provID, modelID string) {
				st.Preferences.DefaultProviderID = provID
				st.Preferences.DefaultModelID = modelID
				persistPrefs(st)
			}
			if k := phoneKit(); k != nil {
				k.Model(func() (string, string) { return resolveEffectiveDefaultSelection(st) }, choose)
				return
			}
			ui.DynamicOn(func() string {
				ep, em := resolveEffectiveDefaultSelection(st)
				return st.ModelControlLabel(ep, em)
			}, func(disp string) {
				ui.PopoverMenuButton(disp, func(m *ui.Menu) {
					ep, em := resolveEffectiveDefaultSelection(st)
					buildGroupedModelMenu(m, st, ep, em, "", choose)
				}, ui.PopoverMenuButtonOptions{}).Key("set-def-model").
					Style(style.Justify(style.SpaceBetween))
			})
		})

		efforts := []protocol.ReasoningEffort{protocol.EffortLow, protocol.EffortMedium, protocol.EffortHigh, protocol.EffortXHigh, protocol.EffortMax}
		var effortOpts []string // as the model picker names them
		for _, e := range efforts {
			effortOpts = append(effortOpts, thread.EffortLabel(e))
		}
		curEffSig := prefStringSignal(st, func() string {
			return thread.EffortLabel(cmp.Or(st.Preferences.DefaultEffort, protocol.EffortMedium))
		})
		settingRowItem("mod-def-effort", "Default reasoning effort", "Controls default reasoning depth for new conversations.", "effort reasoning model", q, pal, func() {
			setSelect(curEffSig, effortOpts, 130).
				Key("set-def-effort").
				Style(style.Height(style.Auto)).
				OnChange(func() {
					i := slices.Index(effortOpts, curEffSig.Peek())
					if i < 0 {
						return
					}
					st.Preferences.DefaultEffort = efforts[i]
					persistPrefs(st)
				})
		})

		busySig := prefIntSignal(st, func() int {
			if st.Preferences.BusyDelivery == "queue" {
				return 1
			}
			return 0
		})
		settingRowItem("mod-busy-delivery", "Messages sent while the agent is working", "Steer adds your message to the running turn (providers that can't steer queue it instead). Queue holds it until the turn finishes.", "steer queue busy running follow-up message interrupt", q, pal, func() {
			setSegmented(busySig, "Steer", "Queue").
				Key("set-busy-delivery").
				Label("Messages sent while the agent is working").
				OnChange(func() {
					if busySig.Peek() == 1 {
						st.Preferences.BusyDelivery = "queue"
					} else {
						st.Preferences.BusyDelivery = ""
					}
					persistPrefs(st)
				})
		})

		enterSig := prefIntSignal(st, func() int {
			if st.Preferences.EnterNewLine {
				return 1
			}
			return 0
		})
		settingRowItem("mod-enter-key", "Enter in the message field", "Shift+Enter does the other one.", "enter return shift send new line newline message keyboard", q, pal, func() {
			setSegmented(enterSig, "Sends", "New line").
				Key("set-enter-key").
				Label("Enter in the message field").
				OnChange(func() {
					st.Preferences.EnterNewLine = enterSig.Peek() == 1
					persistPrefs(st)
				})
		})
	})

	// Live discovered models & favorite toggles
	setGroupTitle("Models", nil)
	setBox("mod-favorites-card").Children(func() {
		setBoxHeader("Discovered CLI Models", "Favorite models appear first in the composer model picker.", func() {
			setButton("mod-favorites-refresh", "arrow.clockwise", "Refresh models", false, func() {
				refreshProvidersAndModels(st, func(err error) {
					if err != nil {
						st.PushToast(state.ToastError, "Model refresh failed", err.Error())
						return
					}
					st.PushToast(state.ToastSuccess, "Models refreshed", fmt.Sprintf("Loaded %d live CLI models", len(st.Models)))
				})
			})
		})
		ui.Show(func() bool {
			st.Track(state.DomainData)
			return len(st.Models) == 0
		}, func() {
			theme.Small.Apply(ui.Text("No live models discovered yet. Sign in to Claude Code or Codex CLI and click Refresh models.")).
				Style(style.TextColor(style.Palette.TextMuted))
		}, func() {
			setRows("mod-fav-rows", func() {
				ui.For(func() []protocol.ModelInfo {
					st.Track(state.DomainData)
					return slices.Clone(st.Models)
				}, func(m protocol.ModelInfo) string {
					return m.ProviderID + ":" + m.ID
				}, func(mod protocol.ModelInfo) {
					mid := mod.ID
					provID := mod.ProviderID
					isFav := func() bool {
						st.Track(state.DomainData)
						for _, m := range st.Models {
							if m.ID == mid && m.ProviderID == provID {
								return m.Favorite
							}
						}
						return mod.Favorite
					}
					setListItem("mod-fav-"+provID+"-"+mid).Style(style.MinHeight(theme.RowHeight), style.Padding(theme.Space4, 0)).Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
							theme.ProviderTile(provID, 18)
							theme.Label(theme.BodyStrong, nonEmpty(mod.Name, mid), style.Color{})
							theme.Small.Apply(ui.Text(theme.LabName(provID))).Style(style.TextColor(style.Palette.TextMuted))
						})
						setCheck("mod-fav-chk-"+provID+"-"+mid, "Favorite "+nonEmpty(mod.Name, mid), isFav, func() {
							var fav bool
							for i := range st.Models {
								if st.Models[i].ID == mid && st.Models[i].ProviderID == provID {
									st.Models[i].Favorite = !st.Models[i].Favorite
									fav = st.Models[i].Favorite
									break
								}
							}
							st.Touch(state.DomainData)
							hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
								return hub.Call(ctx, protocol.MethodProviderSetModelFlags, protocol.ProviderSetModelFlagsParams{
									ProviderID: provID,
									ModelID:    mid,
									Favorite:   &fav,
								}, nil)
							}, func(err error) {
								if err == nil {
									return
								}
								if i := slices.IndexFunc(st.Models, func(m protocol.ModelInfo) bool { return m.ID == mid && m.ProviderID == provID }); i >= 0 {
									back(&st.Models[i].Favorite, fav, !fav)
									st.Touch(state.DomainData)
								}
								st.PushToast(state.ToastError, "Favorite not changed", err.Error())
							})
						}, pal)
					})
				})
			})
		})
	})
}

// --- 8. Moved sections redirect (Skills & MCP Servers now live in Drive) ---

func renderSettingsMovedToDriveCard(st *state.AppState, section string, pal *ui.Memo[theme.Palette]) {
	targetSection := "skills"
	ctaLabel := "Open Skills in Drive"
	if section == "mcp" {
		targetSection = "mcp"
		ctaLabel = "Open MCP Servers in Drive"
	}
	setBox("set-moved-drive-" + targetSection).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
			ui.DynamicOn(func() style.Color { return pal.Get().TextSecondary }, func(c style.Color) {
				theme.Icon("externaldrive", theme.IconRow, c)
			})
			theme.Label(theme.Title, "Skills & MCP Servers moved to Drive", style.Color{})
		})
		theme.Body.Apply(ui.Text("Memory, Skills, and MCP Servers now live alongside your Drive volumes so everything that syncs stays in one place.")).
			Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }), style.MaxWidth(settingsDescWidth))
		ui.Row().Style(style.Width(style.Fill), style.Justify(style.Start)).Children(func() {
			setPrimaryButton("set-moved-drive-btn-"+targetSection, "externaldrive", ctaLabel, func() {
				st.Navigate(state.Route{Kind: state.RouteDrive, Section: targetSection})
			})
		})
	})
}

// --- 9. Machines & Sandboxes (implemented in settings_machines.go) ---

// --- 10. Import Sessions (Claude Code & Codex) ---

// importTimeout is how long an import may take: many long transcripts are
// read. Giving up earlier would break it off halfway.
const importTimeout = 30 * time.Minute

// errText is err's message, or "" for none.
func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func scanImportCandidates(st *state.AppState, ss *settingsPageState, notify bool) {
	if ss.ImportScanning.Peek() {
		return
	}
	ss.ImportScanning.Set(true)
	var res protocol.ImportScanResult
	hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, protocol.MethodImportScan, protocol.ImportScanParams{}, &res)
	}, func(err error) {
		ss.ImportScanning.Set(false)
		ss.ImportScanned = true
		ss.importProblem = errText(err)
		if err != nil {
			ss.importRev.Set(ss.importRev.Peek() + 1)
			if notify {
				st.PushToast(state.ToastError, "Scan failed", err.Error())
			}
			return
		}
		ss.ImportCandidates = res.Candidates
		ss.importRev.Set(ss.importRev.Peek() + 1)
		if notify {
			st.PushToast(state.ToastInfo, "Scan complete", fmt.Sprintf("Found %d local session(s)", len(ss.ImportCandidates)))
		}
	})
}

func (p *Pages) renderSettingsImport(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	ss := p.Settings
	if ss.ImportSelected == nil {
		ss.ImportSelected = ui.NewSet[string]()
	}

	ui.Watch(func() uint64 {
		return st.Track(state.DomainNav, state.DomainData)
	}, func(_, _ uint64) {
		if !ss.ImportScanned && !ss.ImportScanning.Peek() {
			scanImportCandidates(st, ss, false)
		}
	})

	setBoxGap()
	setBox("imp-header-card").Children(func() {
		setBoxHeader(phoneText("Import Local CLI Sessions", "Claude Code and Codex sessions"), phoneText("Scan ~/.claude and ~/.codex transcripts and import them into local Nova threads.", "Looks through ~/.claude and ~/.codex on the hub and makes threads of what it finds there."), func() {
			setButton("imp-scan", "magnifyingglass", "Scan Disk", false, func() {
				scanImportCandidates(st, ss, true)
			})

			selectedCount := func() int {
				_ = ss.importRev.Get()
				n := 0
				for _, cand := range ss.ImportCandidates {
					if ss.ImportSelected.Has(cand.ID) {
						n++
					}
				}
				return n
			}
			type importKey struct {
				count   int
				running bool
			}
			ui.DynamicOn(func() importKey { return importKey{selectedCount(), ss.ImportRunning.Get()} }, func(k importKey) {
				setSpecButton("imp-run", theme.ButtonSpec{Variant: theme.ButtonPrimary, Icon: "square.and.arrow.down", Label: fmt.Sprintf("Import Selected (%d)", k.count), Loading: k.running, Disabled: k.running}).OnClick(func() {
					if ss.ImportRunning.Peek() {
						return
					}
					selIDs := make([]string, 0)
					for _, cand := range ss.ImportCandidates {
						if ss.ImportSelected.PeekHas(cand.ID) {
							selIDs = append(selIDs, cand.ID)
						}
					}
					if len(selIDs) == 0 {
						st.PushToast(state.ToastWarning, "Nothing selected", "Check one or more sessions to import.")
						return
					}
					ss.ImportRunning.Set(true)
					ss.ImportProgress = 0.25
					idsCopy := slices.Clone(selIDs)
					var res protocol.ImportResult
					var refreshedThreads protocol.ThreadListResult
					var threadsOK bool
					hubRPC(st, importTimeout, func(ctx context.Context, hub state.Backend) error {
						if err := hub.Call(ctx, protocol.MethodImportRun, protocol.ImportRunParams{CandidateIDs: idsCopy}, &res); err != nil {
							return err
						}
						if res.ImportedCount > 0 {
							if tl, err := hub.ListThreads(ctx, protocol.ThreadListParams{Limit: 500}); err == nil {
								refreshedThreads = tl
								threadsOK = true
							}
						}
						return nil
					}, func(err error) {
						ss.ImportRunning.Set(false)
						if err != nil {
							ss.ImportProgress = 0
							st.PushToast(state.ToastError, "Import failed", err.Error())
							return
						}
						ss.ImportProgress = 1.0
						resCopy := res
						ss.ImportSummary = &resCopy
						importedSet := make(map[string]bool, len(idsCopy))
						for _, id := range idsCopy {
							importedSet[id] = true
						}
						if len(res.Errors) == 0 {
							for i := range ss.ImportCandidates {
								if importedSet[ss.ImportCandidates[i].ID] {
									ss.ImportCandidates[i].AlreadyImport = true
								}
							}
						}
						ss.ImportSelected.Clear()
						if threadsOK && len(refreshedThreads.Threads) > 0 {
							st.ShowThreads(refreshedThreads.Threads)
							st.Touch(state.DomainThreads)
						}
						ss.importRev.Set(ss.importRev.Peek() + 1)
						if len(res.Errors) > 0 {
							st.PushToast(state.ToastWarning, "Import finished with errors", fmt.Sprintf("Imported %d, skipped %d, %d error(s)", res.ImportedCount, res.SkippedCount, len(res.Errors)))
						} else {
							st.PushToast(state.ToastSuccess, "Import complete", fmt.Sprintf("Imported %d session(s)", res.ImportedCount))
						}
					})
				})
			})
		})

		ui.Show(func() bool {
			_ = ss.importRev.Get()
			return ss.ImportSummary != nil
		}, func() {
			ui.Dynamic(func() {
				_ = ss.importRev.Get()
				if ss.ImportSummary == nil {
					return
				}
				ui.Row().
					Style(
						style.Width(style.Fill),
						style.Padding(theme.Space8, theme.Space12),
						style.Radius(theme.ControlRadius),
						style.Background(func() style.Color { return pal.Get().Tone(theme.ToneSuccess).Soft }),
						style.Align(style.Center),
						style.Gap(theme.Space8),
					).
					Children(func() {
						ui.DynamicOn(func() style.Color { return pal.Get().Tone(theme.ToneSuccess).Solid }, func(c style.Color) {
							theme.Icon("checkmark", theme.IconControl, c)
						})
						theme.Small.Apply(ui.Text(fmt.Sprintf(phoneText("Imported %d session(s) into local Nova threads (%d skipped).", "Imported %d session(s) (%d skipped)."), ss.ImportSummary.ImportedCount, ss.ImportSummary.SkippedCount))).
							Style(style.TextColor(func() style.Color { return pal.Get().Tone(theme.ToneSuccess).Ink }))
					})
			})
		})

		ui.Show(func() bool {
			_ = ss.importRev.Get()
			return len(ss.ImportCandidates) == 0
		}, func() {
			ui.Text(func() string {
				if ss.ImportScanning.Get() {
					return phoneText("Scanning local Claude Code and Codex session transcripts...", "Looking for Claude Code and Codex sessions on the hub…")
				}
				_ = ss.importRev.Get()
				if ss.importProblem != "" {
					return "Couldn't look for sessions: " + ss.importProblem
				}
				return phoneText("No local Claude Code or Codex sessions discovered yet. Click Scan Disk to rescan.", "The hub has no Claude Code or Codex sessions of its own. Tap Scan Disk to look again.")
			}).Style(style.TextColor(func() style.Color {
				if ss.ImportScanning.Get() {
					return pal.Get().TextMuted
				}
				return pal.Get().TextFaint
			}))
		}, func() {
			setRows("imp-rows", func() {
				ui.For(func() []protocol.ImportCandidate {
					_ = ss.importRev.Get()
					return slices.Clone(ss.ImportCandidates)
				}, func(c protocol.ImportCandidate) string { return c.ID }, func(item protocol.ImportCandidate) {
					cid := item.ID
					setListItem("imp-row-" + cid).
						Children(func() {
							ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8), style.Grow(1), style.Shrink(1), setBeside(260)).Children(func() {
								setCheck("imp-chk-"+cid, "Import "+item.Title, func() bool { return ss.ImportSelected.Has(cid) }, func() {
									ss.ImportSelected.Toggle(cid)
								}, pal)
								ui.Column().Style(style.Grow(1), style.Gap(theme.Space2)).Children(func() {
									ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.Wrap(phoneKit() != nil)).Children(func() {
										theme.BodyStrong.Apply(ui.Text(item.Title)).Style(style.TextColor(style.Palette.Text))
										theme.NeutralChip(item.Source)
										if item.AlreadyImport {
											theme.TonalChip(theme.ToneSuccess, "Imported")
										}
									})
									theme.Small.Apply(ui.Text(item.SourcePath)).
										Style(style.TextColor(style.Palette.TextMuted), style.Font("monospace"), style.SingleLine(phoneKit() == nil))
								})
							})
							theme.Tabular(theme.Small.Apply(ui.Text(fmt.Sprintf("%d msgs · %s", item.MessageCount, formatRelTime(item.UpdatedAt))))).
								Style(style.TextColor(func() style.Color { return pal.Get().TextFaint }), style.SingleLine(true), style.NoShrink(true))
						})
				})
			})
		})
	})
}

// --- 11. Agent: Instructions, Skills, Threads, Git ---

func (p *Pages) renderSettingsInstructions(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	ss := p.Settings

	ui.Watch(func() uint64 {
		return st.Track(state.DomainData)
	}, func(_, _ uint64) {
		if st.HubPreferencesAwaited() {
			return
		}
		if !ss.CaptainPromptLoaded {
			if strings.TrimSpace(st.Preferences.CaptainPrompt) != "" {
				ss.CaptainPromptDraft.Set(st.Preferences.CaptainPrompt)
			} else {
				ss.CaptainPromptDraft.Set(protocol.DefaultCaptainRolePrompt)
			}
			ss.CaptainPromptLoaded = true
		}
		if !ss.CrewPromptLoaded {
			if strings.TrimSpace(st.Preferences.CrewPrompt) != "" {
				ss.CrewPromptDraft.Set(st.Preferences.CrewPrompt)
			} else {
				ss.CrewPromptDraft.Set(protocol.DefaultCrewRolePrompt)
			}
			ss.CrewPromptLoaded = true
		}
	})

	globalInstSig := ss.instructions.bind(st, func() string { return st.Preferences.GlobalInstructions })

	setBoxGap()
	setBox("inst-editor-card").Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
			theme.BodyStrong.Apply(ui.Text("Global Instructions (AGENTS.md / CLAUDE.md)")).Style(style.TextColor(style.Palette.Text))
			setPrimaryButton("inst-save", "checkmark", "Save", func() {
				saveText(st, "Instructions saved", "Loaded before first message in every thread",
					textEdit{"globalInstructions", &ss.instructions, globalInstSig.Peek()})
			})
		})
		setTextArea(globalInstSig, 150).
			Placeholder("Write global workspace instructions...").
			OnChange(ss.instructions.typed).
			Key("inst-body").
			Label("Global instructions")
		unsavedText(st, &ss.instructions)
		theme.Divider()
		setFieldLabel("Live Context Preview")
		markdown.View(func() string {
			preview := globalInstSig.Get()
			if strings.TrimSpace(preview) == "" {
				return "_No custom global instructions set. Workspace `AGENTS.md` and `CLAUDE.md` files are still discovered automatically._"
			}
			return preview
		}, &p.MarkdownOpts).Key("inst-preview-md").Style(style.Width(style.Fill))
	})

	setGroupTitle("Sandboxes", nil)
	setCard("inst-sandboxes-card", func() {
		settingRowItem("inst-sandboxes", "Also use on sandboxes", "Agents on your sandboxes get the global instructions and the Captain and Crew prompts too, and can read them. Don't put logins in these texts.", "instructions prompts sandbox secret password", q, pal, func() {
			prefSwitch(st, "set-inst-sandboxes", "Also use instructions and prompts on sandboxes", func() bool {
				return st.Preferences.InstructionsOnSandboxesEnabled()
			}, func(v bool) {
				st.Preferences.InstructionsOnSandboxes = &v
			})
		})
		ui.Dynamic(func() {
			st.Track(state.DomainData)
			if !st.Preferences.InstructionsOnSandboxesEnabled() {
				return
			}
			for _, held := range st.Preferences.HeldFromSandboxes {
				ui.Row().Key("inst-held-"+held.Name).
					Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16), style.Gap(theme.Space8)).
					Children(func() {
						ink := func() style.Color { return pal.Get().Tone(theme.ToneWarning).Ink }
						theme.Icon("exclamationmark.triangle", theme.IconControl, ink())
						theme.Small.Apply(ui.Text(held.Name+" not sent to sandboxes. "+held.Why)).
							Style(style.TextColor(ink), style.Grow(1), style.Shrink(1), style.MinWidth(0))
					})
			}
		})
	})

	setGroupTitle("Captain & Crew prompts", nil)

	renderPromptPreviewBox := func(boxKey, mdKey string, text func() string, emptyNote string) {
		ui.Column().Key(boxKey).
			Style(
				style.Width(style.Fill),
				style.Background(func() style.Color { return pal.Get().Hover }),
				style.BorderWidth(theme.HairlineWidth),
				style.BorderColor(func() style.Color { return pal.Get().Hairline }),
				style.Radius(theme.ControlRadius),
				style.Padding(theme.Space12),
			).
			Children(func() {
				markdown.View(func() string {
					preview := text()
					if strings.TrimSpace(preview) == "" {
						return emptyNote
					}
					return preview
				}, &p.MarkdownOpts).Key(mdKey).Style(style.Width(style.Fill))
			})
	}

	// Captain prompt editor
	setBox("inst-captain-prompt-card").Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8), style.Wrap(true)).Children(func() {
			ui.Column().Style(style.Grow(1), style.Gap(theme.Space2)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
					theme.BodyStrong.Apply(ui.Text("Captain prompt")).Style(style.TextColor(style.Palette.Text))
					ui.DynamicOn(func() bool {
						st.Track(state.DomainData)
						return strings.TrimSpace(st.Preferences.CaptainPrompt) != ""
					}, func(custom bool) {
						if custom {
							theme.TonalChip(theme.ToneAccent, "Custom")
						} else {
							theme.NeutralChip("Default")
						}
					})
				})
				theme.Small.Apply(ui.Text("System prompt injected for persistent Captain orchestration threads.")).
					Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
			})
			setLineEnd(theme.Space6).Style(style.NoShrink(true)).Children(func() {
				setSegmented(ss.CaptainPromptMode, "Preview", "Edit").
					Key("inst-captain-mode").
					Label("Captain prompt view mode")
				ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
					setButton("inst-captain-reset", "arrow.counterclockwise", "Reset to default", false, func() {
						st.Preferences.CaptainPrompt = ""
						ss.CaptainPromptDraft.Set(protocol.DefaultCaptainRolePrompt)
						savePrefsSaying(st, state.ToastInfo, "Captain prompt reset", "Restored built-in Captain orchestration prompt")
					}).Label("Reset Captain prompt to default")
					setAction("inst-captain-save", theme.ButtonSecondary, "checkmark", "Save", func() {
						trimmed := strings.TrimSpace(ss.CaptainPromptDraft.Peek())
						if trimmed == "" || trimmed == strings.TrimSpace(protocol.DefaultCaptainRolePrompt) {
							st.Preferences.CaptainPrompt = ""
							ss.CaptainPromptDraft.Set(protocol.DefaultCaptainRolePrompt)
						} else {
							st.Preferences.CaptainPrompt = trimmed
						}
						savePrefsSaying(st, state.ToastSuccess, "Captain prompt saved", "Applied to Captain threads")
					}).Label("Save Captain prompt")
				})
			})
		})
		const captainEmptyNote = "_No custom Captain prompt set. Leave blank to restore the built-in Captain orchestration prompt._"
		ui.Show(func() bool { return ss.CaptainPromptMode.Get() == 0 }, func() {
			renderPromptPreviewBox("inst-captain-preview-box", "inst-captain-preview-md", ss.CaptainPromptDraft.Get, captainEmptyNote)
		}, func() {
			setTextArea(ss.CaptainPromptDraft, 180).
				Placeholder("Captain orchestration prompt...").
				Key("inst-captain-body").
				Label("Captain prompt")
			theme.Divider()
			setFieldLabel("Live Preview")
			renderPromptPreviewBox("inst-captain-live-preview-box", "inst-captain-live-preview-md", ss.CaptainPromptDraft.Get, captainEmptyNote)
		})
	})

	setBoxGap()
	// Crew prompt editor
	setBox("inst-crew-prompt-card").Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8), style.Wrap(true)).Children(func() {
			ui.Column().Style(style.Grow(1), style.Gap(theme.Space2)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
					theme.BodyStrong.Apply(ui.Text("Crew prompt")).Style(style.TextColor(style.Palette.Text))
					ui.DynamicOn(func() bool {
						st.Track(state.DomainData)
						return strings.TrimSpace(st.Preferences.CrewPrompt) != ""
					}, func(custom bool) {
						if custom {
							theme.TonalChip(theme.ToneAccent, "Custom")
						} else {
							theme.NeutralChip("Default")
						}
					})
				})
				theme.Small.Apply(ui.Text("System prompt injected for Crew worker threads spawned by a Captain.")).
					Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
			})
			setLineEnd(theme.Space6).Style(style.NoShrink(true)).Children(func() {
				setSegmented(ss.CrewPromptMode, "Preview", "Edit").
					Key("inst-crew-mode").
					Label("Crew prompt view mode")
				ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
					setButton("inst-crew-reset", "arrow.counterclockwise", "Reset to default", false, func() {
						st.Preferences.CrewPrompt = ""
						ss.CrewPromptDraft.Set(protocol.DefaultCrewRolePrompt)
						savePrefsSaying(st, state.ToastInfo, "Crew prompt reset", "Restored built-in Crew worker prompt")
					}).Label("Reset Crew prompt to default")
					setAction("inst-crew-save", theme.ButtonSecondary, "checkmark", "Save", func() {
						trimmed := strings.TrimSpace(ss.CrewPromptDraft.Peek())
						if trimmed == "" || trimmed == strings.TrimSpace(protocol.DefaultCrewRolePrompt) {
							st.Preferences.CrewPrompt = ""
							ss.CrewPromptDraft.Set(protocol.DefaultCrewRolePrompt)
						} else {
							st.Preferences.CrewPrompt = trimmed
						}
						savePrefsSaying(st, state.ToastSuccess, "Crew prompt saved", "Applied to Crew threads")
					}).Label("Save Crew prompt")
				})
			})
		})
		const crewEmptyNote = "_No custom Crew prompt set. Leave blank to restore the built-in Crew worker prompt._"
		ui.Show(func() bool { return ss.CrewPromptMode.Get() == 0 }, func() {
			renderPromptPreviewBox("inst-crew-preview-box", "inst-crew-preview-md", ss.CrewPromptDraft.Get, crewEmptyNote)
		}, func() {
			setTextArea(ss.CrewPromptDraft, 140).
				Placeholder("Crew worker prompt...").
				Key("inst-crew-body").
				Label("Crew prompt")
			theme.Divider()
			setFieldLabel("Live Preview")
			renderPromptPreviewBox("inst-crew-live-preview-box", "inst-crew-live-preview-md", ss.CrewPromptDraft.Get, crewEmptyNote)
		})
	})
}

func (p *Pages) renderSettingsThreads(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	setGroupTitle("Thread behavior", nil)
	setCard("set-threads-card", func() {
		settingRowItem("th-subagents", "Switch to existing thread tab", "Focus an already-open tab instead of duplicating when clicking a thread.", "subagent tab switch thread", q, pal, func() {
			prefSwitch(st, "set-switch-tab", "Switch to existing thread tab", func() bool {
				return st.Preferences.SwitchExistingTab
			}, func(v bool) {
				st.Preferences.SwitchExistingTab = v
			})
		})
		settingRowItem("th-titles", "Write thread titles", "A small model of the thread's own provider writes a short title from the first message of a new thread. Titles that you give are kept. When off, the title is the start of the message.", "title name rename thread automatic model haiku", q, pal, func() {
			prefSwitch(st, "set-written-titles", "Write thread titles", func() bool {
				return st.Preferences.WrittenTitlesEnabled()
			}, func(v bool) {
				st.Preferences.WrittenTitles = &v
			})
		})
	})
}

func (p *Pages) renderSettingsGit(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	ss := p.Settings
	branchSig := prefStringSignal(st, func() string {
		if ss.branchTyped != nil {
			return *ss.branchTyped
		}
		return st.Preferences.BranchPref
	})

	setGroupTitle("Commit & branch defaults", nil)
	setCard("set-git-card", func() {
		settingRowItem("git-branch-pref", "Branch prefix", "Begins the branches of new worktrees that nobody has named, in place of glitched-nova/.", "git branch prefix", q, pal, func() {
			setField(branchSig).
				Placeholder("glitched-nova/").
				OnChange(func() {
					typed := branchSig.Peek()
					ss.branchTyped = &typed
				}).
				Key("set-git-branch-pref").
				Style(style.Width(160))
		})
		settingRowItem("git-sign", "Sign commits (GPG / SSH)", "Signs what you commit from the Diffs pane with your own git key. Agents' commits aren't covered.", "git sign gpg ssh", q, pal, func() {
			prefSwitch(st, "set-git-sign", "Sign commits (GPG / SSH)", func() bool {
				return st.Preferences.GitSign
			}, func(v bool) {
				st.Preferences.GitSign = v
			})
		})
	})
	setBoxGap()
	ui.Row().Style(style.Width(style.Fill), style.Justify(style.End)).Children(func() {
		setPrimaryButton("set-git-save", "checkmark", "Save Git Settings", func() {
			prefix := strings.TrimSpace(branchSig.Peek())
			if err := protocol.CheckBranchPrefix(prefix); err != nil {
				st.PushToast(state.ToastWarning, "Branch prefix not saved", err.Error())
				return
			}
			st.Preferences.BranchPref, ss.branchTyped = prefix, nil
			savePrefsSaying(st, state.ToastSuccess, "Saved", "Git & PR settings updated")
		})
	})
}

// --- 12. Issue States ---

func (p *Pages) renderSettingsIssueStates(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	ss := p.Settings
	prefixSig := ss.issuePrefix.bind(st, func() string { return st.Preferences.IssuePrefix })

	setBoxGap()
	settingRowCard("iss-prefix", "Issue code prefix", "Short uppercase code prefix for local issues (e.g. CAP -> CAP-12).", "issue prefix code kanban", q, pal, func() {
		setField(prefixSig).
			Placeholder("CAP").
			OnChange(ss.issuePrefix.typed).
			Key("set-iss-prefix").
			Style(style.Width(110))
		setButton("set-iss-pref-save", "checkmark", "Save", false, func() {
			next := strings.ToUpper(strings.TrimSpace(prefixSig.Peek()))
			saveText(st, "Prefix updated", next, textEdit{"issuePrefix", &ss.issuePrefix, next})
		})
	})

	unsavedText(st, &ss.issuePrefix)
	setBoxGap()
	setBox("iss-states-crud").Children(func() {
		setBoxHeader("Kanban Workflow States", "", nil)
		ui.Show(func() bool {
			st.Track(state.DomainData)
			return len(st.IssueStates) == 0
		}, func() {
			renderIssueStatesLoading()
		}, func() {
			setRows("ist-rows", func() {
				ui.Dynamic(func() {
					st.Track(state.DomainData)
					n := len(st.IssueStates)
					for i := range st.IssueStates {
						idx := i
						stDef := st.IssueStates[idx]
						sid := stDef.ID
						col := state.IssueStateColor(pal.Get(), stDef)
						setListItem("set-ist-" + sid).
							Children(func() {
								ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8), style.Wrap(phoneKit() != nil)).Children(func() {
									theme.Dot(col)
									ui.Show(func() bool { return ss.EditingStateID.Get() == sid }, func() {
										setField(ss.EditingStateName).
											Key("ist-edit-in-" + sid).
											Style(style.Width(160))
										setAction("ist-edit-save-"+sid, theme.ButtonSecondary, "checkmark", "Save", func() {
											newName := strings.TrimSpace(ss.EditingStateName.Peek())
											if newName == "" {
												ss.EditingStateID.Set("")
												return
											}
											updated := stDef
											updated.Name = newName
											var saved protocol.IssueState
											hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
												return hub.Call(ctx, protocol.MethodIssueStateUpsert, updated, &saved)
											}, func(err error) {
												if err != nil {
													st.PushToast(state.ToastError, "Update state failed", err.Error())
													return
												}
												for j := range st.IssueStates {
													if st.IssueStates[j].ID == sid {
														if saved.ID != "" {
															st.IssueStates[j] = saved
														} else {
															st.IssueStates[j].Name = newName
														}
														break
													}
												}
												ss.EditingStateID.Set("")
												st.Touch(state.DomainData)
												st.PushToast(state.ToastSuccess, "Issue state updated", newName)
											})
										})
									}, func() {
										theme.BodyStrong.Apply(ui.Text(stDef.Name)).Style(style.TextColor(style.Palette.Text))
									})
									theme.Small.Apply(ui.Text(string(stDef.Category))).Style(style.TextColor(style.Palette.TextMuted))
								})
								ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space4)).Children(func() {
									ui.Show(func() bool { return ss.EditingStateID.Get() != sid }, func() {
										setAction("ist-edit-"+sid, theme.ButtonGhost, "square.and.pencil", "Edit", func() {
											ss.EditingStateID.Set(sid)
											ss.EditingStateName.Set(stDef.Name)
										})
									})
									if idx > 0 {
										setAction("ist-up-"+sid, theme.ButtonGhost, "", "↑", func() {
											swapIssueStates(st, idx, idx-1)
										}).Label("Move " + stDef.Name + " up")
									}
									if idx < n-1 {
										setAction("ist-dn-"+sid, theme.ButtonGhost, "", "↓", func() {
											swapIssueStates(st, idx, idx+1)
										}).Label("Move " + stDef.Name + " down")
									}
									if n > 1 {
										delID := sid
										setIconButton("ist-del-"+delID, "xmark", "Delete state").
											OnClick(func() {
												hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
													return hub.Call(ctx, protocol.MethodIssueStateDelete, protocol.IDParams{ID: delID}, nil)
												}, func(err error) {
													if err != nil {
														st.PushToast(state.ToastError, "Delete state failed", err.Error())
														return
													}
													st.IssueStates = slices.DeleteFunc(st.IssueStates, func(s protocol.IssueState) bool { return s.ID == delID })
													normalizeIssueStatePositions(st.IssueStates)
													st.Touch(state.DomainData)
												})
											})
									}
								})
							})
					}
				})
			})

			// Add new state row
			setLine(theme.Space8).Children(func() {
				setField(ss.NewStateName).
					Placeholder("New state name (e.g. In Review)").
					Key("ist-new-name").
					Style(style.Grow(1))
				setSegmented(ss.NewStateCat, "Backlog", "Unstarted", "Started", "Done", "Canceled").
					Key("ist-new-cat").
					Label("Category")
				setPrimaryButton("ist-new-add", "plus", "Add State", func() {
					name := strings.TrimSpace(ss.NewStateName.Peek())
					if name == "" {
						return
					}
					cats := []protocol.IssueStateCategory{
						protocol.IssueCategoryBacklog,
						protocol.IssueCategoryUnstarted,
						protocol.IssueCategoryStarted,
						protocol.IssueCategoryCompleted,
						protocol.IssueCategoryCanceled,
					}
					req := protocol.IssueState{
						Name:     name,
						Category: cats[ss.NewStateCat.Peek()],
						Color:    nonEmpty(ss.NewStateHex.Peek(), "#6366F1"),
						Position: len(st.IssueStates),
					}
					var saved protocol.IssueState
					hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
						return hub.Call(ctx, protocol.MethodIssueStateUpsert, req, &saved)
					}, func(err error) {
						if err != nil {
							st.PushToast(state.ToastError, "Create state failed", err.Error())
							return
						}
						if saved.ID == "" {
							st.PushToast(state.ToastError, "Create state failed", "daemon returned empty state ID")
							return
						}
						st.IssueStates = append(st.IssueStates, saved)
						normalizeIssueStatePositions(st.IssueStates)
						ss.NewStateName.Set("")
						st.Touch(state.DomainData)
						st.PushToast(state.ToastSuccess, "Issue state created", saved.Name)
					})
				})
			})
		})
	})
}

// swapIssueStates swaps two states of the workflow, and back if the hub
// refuses.
func swapIssueStates(st *state.AppState, a, b int) {
	if min(a, b) < 0 || max(a, b) >= len(st.IssueStates) {
		return
	}
	was := slices.Clone(st.IssueStates)
	next := slices.Clone(was)
	next[a], next[b] = next[b], next[a]
	normalizeIssueStatePositions(next)
	st.IssueStates = next
	st.Touch(state.DomainData)
	idsOf := func(states []protocol.IssueState) []string {
		ids := make([]string, 0, len(states))
		for _, s := range states {
			ids = append(ids, s.ID)
		}
		return ids
	}
	ids := idsOf(next)
	hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, protocol.MethodIssueStateReorder, protocol.IssueStateReorderParams{StateIDs: ids}, nil)
	}, func(err error) {
		if err == nil {
			return
		}
		if slices.Equal(idsOf(st.IssueStates), ids) {
			st.IssueStates = was
			st.Touch(state.DomainData)
		}
		st.PushToast(state.ToastError, "Order not changed", err.Error())
	})
}

func normalizeIssueStatePositions(states []protocol.IssueState) {
	for i := range states {
		states[i].Position = i
	}
}

// --- 13. Usage & Cost Dashboard (MyGo ui/chart) ---

func fetchUsageSummary(st *state.AppState, ss *settingsPageState, refresh bool) {
	if !refresh && (ss.UsageFetched || ss.UsageLoading) {
		return
	}
	if ss.UsageLoading {
		return
	}
	ss.UsageLoading = true
	var summary protocol.UsageSummary
	hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
		var err error
		summary, err = hub.GetUsageSummary(ctx, protocol.UsageSummaryParams{})
		return err
	}, func(err error) {
		ss.UsageLoading = false
		ss.UsageFetched = true
		ss.UsageFetchedAt = time.Now()
		ss.usageProblem = errText(err)
		if err != nil {
			ss.usageRev.Set(ss.usageRev.Peek() + 1)
			return
		}
		copySum := summary
		st.Usage = &copySum
		ss.usageRev.Set(ss.usageRev.Peek() + 1)
		st.Touch(state.DomainData)
	})
}

func (p *Pages) renderSettingsUsage(st *state.AppState, _ func() string, pal *ui.Memo[theme.Palette]) {
	c := ui.Current()
	ss := p.Settings
	usageTick := ui.NewSignal(0)

	// Fetch summary & poll rate limits outside view body.
	ui.Watch(func() string {
		winActive := c.WindowActive().Get()
		tick := usageTick.Get()
		nav := st.Track(state.DomainNav)
		return fmt.Sprintf("%t:%d:%d", winActive, tick, nav)
	}, func(_ string, _ string) {
		now := time.Now()
		winActive := c.WindowActive().Peek()
		if st.Usage == nil && !ss.UsageFetched && !ss.UsageLoading {
			fetchUsageSummary(st, ss, false)
		} else if winActive && ss.UsageFetched && !ss.UsageLoading && now.Sub(ss.UsageFetchedAt) >= state.RateLimitPollInterval {
			fetchUsageSummary(st, ss, true)
		}
		st.PollRateLimits(now, winActive, false)
	})

	ui.Effect(func() {
		_ = ss.usageRev.Get()
		_ = usageTick.Get()
		if !ss.UsageFetched {
			return
		}
		now := time.Now()
		wait := ss.UsageFetchedAt.Add(state.RateLimitPollInterval).Sub(now)
		if wait <= 0 {
			wait = state.RateLimitPollInterval
		}
		cancel := c.After(wait, func() {
			usageTick.Set(usageTick.Peek() + 1)
		})
		ui.OnCleanup(cancel)
	})

	renderSubscriptionLimits(st, time.Now())

	ui.DynamicOn(func() string {
		st.Track(state.DomainData)
		_ = ss.usageRev.Get()
		if st.Usage == nil || (st.Usage.TotalRuns == 0 && st.Usage.TotalTokens == 0 && len(st.Usage.ByDay) == 0) {
			return "empty" + ss.usageProblem
		}
		return fmt.Sprintf("%d:%d:%d:%d:%.2f", st.Usage.TotalRuns, st.Usage.TotalTokens, len(st.Usage.ByDay), len(st.Usage.ByModel), st.Usage.EstimatedCostUSD)
	}, func(sig string) {
		if strings.HasPrefix(sig, "empty") || st.Usage == nil {
			title, body := "No usage recorded yet", "Run a local agent thread or automation to see token consumption, activity trends, and estimated model cost."
			if ss.usageProblem != "" {
				title, body = "Couldn't load usage", ss.usageProblem
			}
			theme.EmptyState("chart.bar", title, body, func() {
				setButton("usage-empty-refresh", "arrow.clockwise", "Refresh Usage", false, func() {
					fetchUsageSummary(st, ss, true)
				})
			})
			return
		}
		usage := st.Usage

		// Summary KPI cards
		setGroupTitle("Activity", nil)
		ui.Row().Key("usage-kpis").Style(style.Width(style.Fill), style.Gap(theme.Space12), style.Wrap(phoneKit() != nil)).Children(func() {
			renderUsageKPI("kpi-runs", "Total Runs", fmt.Sprintf("%d", usage.TotalRuns), "Local CLI turns", pal)
			renderUsageKPI("kpi-tokens", "Total Tokens", FormatCompactNumber(usage.TotalTokens), fmt.Sprintf("In %s · Out %s", FormatCompactNumber(usage.InputTokens), FormatCompactNumber(usage.OutputTokens)), pal)
			costSub := "Local BYOK / CLI estimate"
			if usage.UnpricedRuns > 0 {
				costSub = fmt.Sprintf("Excludes %d unpriced runs (e.g. Codex)", usage.UnpricedRuns)
			}
			renderUsageKPI("kpi-cost", "Estimated Cost", formatUsageCost(usage.EstimatedCostUSD, usage.TotalRuns, usage.UnpricedRuns), costSub, pal)
		})

		days := usage.ByDay
		if len(days) > 0 {
			labels := make([]string, len(days))
			tokenVals := make([]float64, len(days))
			runVals := make([]float64, len(days))
			var maxTokens, maxRuns float64 = 1000, 5
			for i, d := range days {
				labels[i] = nonEmpty(d.Label, d.Key)
				tokenVals[i] = float64(d.TotalTokens)
				runVals[i] = float64(d.Runs)
				if tokenVals[i] > maxTokens {
					maxTokens = tokenVals[i]
				}
				if runVals[i] > maxRuns {
					maxRuns = runVals[i]
				}
			}
			tickLabel := func(_ chart.Side, tk chart.Tick) {
				theme.Tabular(theme.Small.Apply(ui.Text(tk.Label))).
					Style(style.TextColor(func() style.Color { return pal.Get().TextFaint }), style.NoWrap(true))
			}

			// Chart 1: daily tokens as bars.
			setBoxGap()
			setBox("usage-tokens-chart-card").Children(func() {
				setBoxHeader("Daily Token Consumption", "", func() {
					ui.DynamicOn(ss.SelectedDayIdx.Get, func(idx int) {
						if idx >= 0 && idx < len(days) {
							sel := days[idx]
							theme.NeutralChip(fmt.Sprintf("%s: %s tokens (%s)", nonEmpty(sel.Label, sel.Key), FormatCompactNumber(sel.TotalTokens), formatUsageCost(sel.EstimatedCostUSD, sel.Runs, sel.UnpricedRuns)))
						}
					})
				})

				xBand := chart.NewBand(labels...).Padding(0.30, 0.15)
				yLinear := chart.NewLinear(0, maxTokens).Nice(4)
				yLinear.Format = func(v float64) string { return FormatCompactNumber(int64(v)) }

				xs := make([]float32, len(days))
				for i := range days {
					xs[i] = xBand.At(i)
				}

				chart.Plot(chart.Axes{
					Left:   yLinear.Ticks(4),
					Bottom: setTicks(xBand),
					Label:  tickLabel,
					Gap:    theme.Space8,
				}, func(area ui.Element) {
					ui.Effect(func() {
						_ = pal.Get()
						area.Repaint()
					})
					area.Draw(func(painter *ui.Painter, r ui.Rect) {
						hl := pal.Peek().Hairline
						for _, tk := range yLinear.Ticks(4) {
							yy := chart.Y(r, tk.At)
							painter.Line(r.X, yy, r.X+r.W, yy, theme.HairlineWidth, hl)
						}
					})
					chart.Select(area, chart.Selection{
						Index: setChartChoice(ss.SelectedDayIdx),
						Xs:    func() []float32 { return xs },
						Describe: func(i int) string {
							return fmt.Sprintf("%s: %s tokens", labels[i], FormatCompactNumber(int64(tokenVals[i])))
						},
					})
					for i, v := range tokenVals {
						idx := i
						chart.Rect(xBand.Band(i), yLinear.Span(0, v)).Style(
							style.Background(func() style.Color {
								p := pal.Get()
								if ss.SelectedDayIdx.Get() == idx {
									return p.Accent
								}
								return p.Accent.Alpha(0.85)
							}),
							style.Radius(theme.KbdRadius),
						)
					}
					ui.DynamicOn(ss.SelectedDayIdx.Get, func(idx int) {
						if idx >= 0 && idx < len(xs) {
							chart.RuleX(xs[idx], theme.HairlineWidth).
								Style(style.Background(func() style.Color { return pal.Get().BorderStrong }))
						}
					})
				}).Key("usage-bar-plot").Style(style.Width(style.Fill), style.Height(190))
			})

			// Chart 2: daily runs as a line over a soft area.
			setBoxGap()
			setBox("usage-runs-chart-card").Children(func() {
				setBoxHeader("Agent Run Activity Trend", "", nil)

				xBand := chart.NewBand(labels...).Padding(0.25, 0.15)
				yRuns := chart.NewLinear(0, maxRuns).Nice(4)
				xs := make([]float32, len(days))
				ys := make([]float32, len(days))
				for i, v := range runVals {
					xs[i] = xBand.At(i)
					ys[i] = yRuns.At(v)
				}

				chart.Plot(chart.Axes{
					Left:   yRuns.Ticks(4),
					Bottom: setTicks(xBand),
					Label:  tickLabel,
					Gap:    theme.Space8,
				}, func(area ui.Element) {
					ui.Effect(func() {
						_ = pal.Get()
						area.Repaint()
					})
					area.Draw(func(painter *ui.Painter, r ui.Rect) {
						p := pal.Peek()
						line := p.Tone(theme.ToneInfo).Solid
						for _, tk := range yRuns.Ticks(4) {
							yy := chart.Y(r, tk.At)
							painter.Line(r.X, yy, r.X+r.W, yy, theme.HairlineWidth, p.Hairline)
						}
						if len(xs) >= 2 {
							painter.FillPath(chart.Area(r, xs, nil, ys, chart.CurveMonotone), line.Alpha(0.12))
							painter.StrokePath(chart.Line(r, xs, ys, chart.CurveMonotone), 2, line)
						}
					})
					for i := range xs {
						chart.Point(xs[i], ys[i], 7, 7).Style(
							style.Radius(theme.PillRadius),
							style.Background(func() style.Color { return pal.Get().Tone(theme.ToneInfo).Solid }),
							style.BorderWidth(2),
							style.BorderColor(func() style.Color { return pal.Get().Card }),
						)
					}
				}).Key("usage-line-plot").Style(style.Width(style.Fill), style.Height(165))
			})
		}

		// Breakdown by model, in fixed right-aligned columns.
		if len(usage.ByModel) > 0 {
			setBoxGap()
			setBox("usage-by-model").Children(func() {
				setBoxHeader("Breakdown by Model", "", nil)
				setRows("usage-by-model-rows", func() {
					for _, bm := range usage.ByModel {
						setListItem("umod-"+bm.Key).Style(style.MinHeight(theme.RowHeight), style.Padding(theme.Space4, 0)).Children(func() {
							theme.Label(theme.BodyStrong, nonEmpty(bm.Label, bm.Key), style.Color{}).
								Style(style.SingleLine(phoneKit() == nil), style.Grow(1), style.Shrink(1), setBeside(180))
							ui.Row().Style(style.Gap(theme.Space16), style.Align(style.Center), style.NoShrink(true)).Children(func() {
								usageCell(fmt.Sprintf("%d runs", bm.Runs), func() style.Color { return pal.Get().TextMuted }, 72)
								usageCell(FormatCompactNumber(bm.TotalTokens)+" tok", func() style.Color { return pal.Get().TextSecondary }, 88)
								usageCell(formatUsageCost(bm.EstimatedCostUSD, bm.Runs, bm.UnpricedRuns), func() style.Color { return pal.Get().Text }, 72)
							})
						})
					}
				})
			})
		}
	})
}

// usageCell is one right-aligned tabular column of the model breakdown.
func usageCell(text string, col func() style.Color, width float32) {
	theme.Tabular(theme.Small.Apply(ui.Text(text))).
		Style(style.TextColor(col), style.SingleLine(true), style.Width(width), style.TextAlign(style.End))
}

// formatUsageCost shows "n/a" when no run reported a cost, and marks a
// partial sum with "+" when some runs are unpriced.
func formatUsageCost(cost float64, runs, unpricedRuns int) string {
	switch {
	case unpricedRuns > 0 && unpricedRuns >= runs:
		return "n/a"
	case unpricedRuns > 0:
		return fmt.Sprintf("$%.2f+", cost)
	default:
		return fmt.Sprintf("$%.2f", cost)
	}
}

func renderUsageKPI(key, title, value, sub string, pal *ui.Memo[theme.Palette]) {
	var basis float32
	if phoneKit() != nil {
		basis = 130 // two to a line
	}
	setSurface(ui.Column().Key(key)).
		Style(
			style.Grow(1),
			style.Basis(basis),
			style.Padding(theme.Space16),
			style.Gap(theme.Space4),
		).
		Children(func() {
			theme.Caption.Apply(ui.Text(title)).Style(style.TextColor(style.Palette.TextMuted))
			theme.Tabular(theme.Label(theme.Heading, value, style.Color{})).Style(style.SingleLine(true))
			theme.Small.Apply(ui.Text(sub)).Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(phoneKit() == nil))
		})
}
