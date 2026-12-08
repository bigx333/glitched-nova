package pages

import (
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
	"github.com/egoist/mygo/ui/markdown"

	"glitched-nova/internal/exteditor"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type settingsPageState struct {
	Scroll *ui.ScrollState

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
	CompactThresholdStr *ui.Signal[string]
	ProbingProviders    *ui.Signal[bool]

	// Projects & Worktrees
	SelectedProjectID *ui.Signal[string]
	// RemovedProjectID remembers a selection dropped because its project left
	// the list, and FallbackProjectID the project auto-selected in its place.
	// If the removed project comes back (failed removal or Undo) while the
	// fallback is still selected, Settings selects it again.
	RemovedProjectID  string
	FallbackProjectID string
	NewProjectMode    *ui.Signal[int] // 0=Enter path, 1=Clone Git URL
	NewProjectPath    *ui.Signal[string]
	NewProjectName    *ui.Signal[string]
	CloneRepoURL      *ui.Signal[string]
	CloneTargetDir    *ui.Signal[string]
	CloneBusy         *ui.Signal[bool]
	SetupInstallDraft *ui.Signal[string]
	SetupRunDraft     *ui.Signal[string]
	SetupLoadedProjID string
	EnvVars           map[string][]protocol.EnvVar
	EnvVarsFetched    map[string]bool
	EnvVarsLoading    map[string]bool
	NewEnvKey         *ui.Signal[string]
	NewEnvVal         *ui.Signal[string]
	NewEnvSecret      *ui.Signal[bool]
	Worktrees         []protocol.Worktree
	WorktreesFetched  bool
	WorktreesLoading  bool
	WorktreesProject  string
	projRev           *ui.Signal[int]

	// Session Import
	ImportCandidates []protocol.ImportCandidate
	ImportSelected   *ui.Set[string]
	ImportScanned    bool
	ImportScanning   *ui.Signal[bool]
	ImportRunning    *ui.Signal[bool]
	ImportProgress   float64
	ImportSummary    *protocol.ImportResult
	importRev        *ui.Signal[int]

	// Agent / Threads policy
	ArchiveIdleDays   *ui.Signal[string]
	ArchiveIdleLoaded bool

	// Issue States editor
	NewStateName     *ui.Signal[string]
	NewStateCat      *ui.Signal[int] // 0..4
	NewStateHex      *ui.Signal[string]
	EditingStateID   *ui.Signal[string]
	EditingStateName *ui.Signal[string]

	// Usage charts selection state
	SelectedDayIdx *ui.Signal[int]
	UsageFetched   bool
	UsageLoading   bool
	UsageFetchedAt time.Time
	usageRev       *ui.Signal[int]

	// Machines & Sandboxes ("devices")
	HubsFetched             bool
	ShowConnectHub          *ui.Signal[bool]
	ConnectHubMode          *ui.Signal[int] // 0=Pair with code (default), 1=URL + Token
	HubDraftAddress         *ui.Signal[string]
	HubDraftPairingCode     *ui.Signal[string]
	HubDraftToken           *ui.Signal[string]
	HubDraftTokenHeader     *ui.Signal[string]
	HubDraftName            *ui.Signal[string]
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
	AddMachineMode          *ui.Signal[int] // 0=SSH, 1=Direct / Tailscale
	MachineDraftName        *ui.Signal[string]
	MachineDraftSSHTarget   *ui.Signal[string]
	MachineDraftSSHPort     *ui.Signal[string]
	MachineDraftRemotePort  *ui.Signal[string]
	MachineDraftAddress     *ui.Signal[string]
	MachineDraftToken       *ui.Signal[string]
	MachineDraftPairCode    *ui.Signal[string]
	HostBusyID              string
	HostTestResults         map[string]protocol.HostTestResult
	ExpandedSandboxProvider *ui.Signal[protocol.SandboxProviderID]
	SandboxDrafts           map[protocol.SandboxProviderID]*sandboxCredDraft
	SandboxCredBusy         protocol.SandboxProviderID
	ShowNewSandbox          *ui.Signal[bool]
	ShowStoppedSandboxes    *ui.Signal[bool]
	NewSandboxProviderIdx   *ui.Signal[int]
	NewSandboxName          *ui.Signal[string]
	NewSandboxSizeIdx       *ui.Signal[int] // 0=small, 1=default, 2=large, 3=xlarge
	NewSandboxImage         *ui.Signal[string]
	NewSandboxSnapshot      *ui.Signal[string]
	NewSandboxRepoURL       *ui.Signal[string]
	SandboxCreating         *ui.Signal[bool]
	SandboxBusyID           string
	SnapshotTargetSandboxID string
	SnapshotDraftName       string
	devicesRev              *ui.Signal[int]
}

func newSettingsPageState() settingsPageState {
	return settingsPageState{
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
		CompactThresholdStr:     ui.NewSignal("120000"),
		ProbingProviders:        ui.NewSignal(false),
		SelectedProjectID:       ui.NewSignal(""),
		NewProjectMode:          ui.NewSignal(0),
		NewProjectPath:          ui.NewSignal(""),
		NewProjectName:          ui.NewSignal(""),
		CloneRepoURL:            ui.NewSignal(""),
		CloneTargetDir:          ui.NewSignal(""),
		CloneBusy:               ui.NewSignal(false),
		SetupInstallDraft:       ui.NewSignal(""),
		SetupRunDraft:           ui.NewSignal(""),
		EnvVars:                 make(map[string][]protocol.EnvVar),
		EnvVarsFetched:          make(map[string]bool),
		EnvVarsLoading:          make(map[string]bool),
		NewEnvKey:               ui.NewSignal(""),
		NewEnvVal:               ui.NewSignal(""),
		NewEnvSecret:            ui.NewSignal(false),
		projRev:                 ui.NewSignal(0),
		ImportSelected:          ui.NewSet[string](),
		ImportScanning:          ui.NewSignal(false),
		ImportRunning:           ui.NewSignal(false),
		importRev:               ui.NewSignal(0),
		ArchiveIdleDays:         ui.NewSignal("30"),
		NewStateName:            ui.NewSignal(""),
		NewStateCat:             ui.NewSignal(0),
		NewStateHex:             ui.NewSignal("#6366F1"),
		EditingStateID:          ui.NewSignal(""),
		EditingStateName:        ui.NewSignal(""),
		SelectedDayIdx:          ui.NewSignal(-1),
		usageRev:                ui.NewSignal(0),
		ShowConnectHub:          ui.NewSignal(false),
		ConnectHubMode:          ui.NewSignal(0),
		HubDraftAddress:         ui.NewSignal(""),
		HubDraftPairingCode:     ui.NewSignal(""),
		HubDraftToken:           ui.NewSignal(""),
		HubDraftTokenHeader:     ui.NewSignal(""),
		HubDraftName:            ui.NewSignal(""),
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
		AddMachineMode:          ui.NewSignal(0),
		MachineDraftName:        ui.NewSignal(""),
		MachineDraftSSHTarget:   ui.NewSignal(""),
		MachineDraftSSHPort:     ui.NewSignal(""),
		MachineDraftRemotePort:  ui.NewSignal(""),
		MachineDraftAddress:     ui.NewSignal(""),
		MachineDraftToken:       ui.NewSignal(""),
		MachineDraftPairCode:    ui.NewSignal(""),
		HostTestResults:         make(map[string]protocol.HostTestResult),
		ExpandedSandboxProvider: ui.NewSignal(protocol.SandboxProviderID("")),
		SandboxDrafts:           make(map[protocol.SandboxProviderID]*sandboxCredDraft),
		ShowNewSandbox:          ui.NewSignal(false),
		ShowStoppedSandboxes:    ui.NewSignal(false),
		NewSandboxProviderIdx:   ui.NewSignal(0),
		NewSandboxName:          ui.NewSignal(""),
		NewSandboxSizeIdx:       ui.NewSignal(1),
		NewSandboxImage:         ui.NewSignal(""),
		NewSandboxSnapshot:      ui.NewSignal(""),
		NewSandboxRepoURL:       ui.NewSignal(""),
		SandboxCreating:         ui.NewSignal(false),
		devicesRev:              ui.NewSignal(0),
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
	return ui.Switch(sig, "").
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
	ss := &p.Settings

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
		ui.ScrollView().Key("settings-scroll-"+initSec).
			TrackScroll(ss.Scroll).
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
									switch sec {
									case "appearance":
										p.renderSettingsAppearance(st, searchQuery, pal)
									case "profile":
										p.renderSettingsProfile(st, searchQuery, pal)
									case "notifications":
										p.renderSettingsNotifications(st, searchQuery, pal)
									case "shortcuts":
										p.renderSettingsShortcuts(st, searchQuery, pal)
									case "models":
										p.renderSettingsProvidersModels(st, searchQuery, pal)
									case "projects":
										p.renderSettingsProjectsWorktrees(st, searchQuery, pal)
									case "mcp", "skills":
										renderSettingsMovedToDriveCard(st, sec, pal)
									case "devices":
										p.renderSettingsMachinesAndSandboxes(st, searchQuery, pal)
									case "import":
										p.renderSettingsImport(st, searchQuery, pal)
									case "instructions":
										p.renderSettingsInstructions(st, searchQuery, pal)
									case "threads":
										p.renderSettingsThreads(st, searchQuery, pal)
									case "git":
										p.renderSettingsGit(st, searchQuery, pal)
									case "issue-states":
										p.renderSettingsIssueStates(st, searchQuery, pal)
									case "usage":
										p.renderSettingsUsage(st, searchQuery, pal)
									default:
										p.renderSettingsGeneral(st, searchQuery, pal)
									}
								})
							})
					})
			})
	})

	return root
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
		return "Local Anthropic, OpenAI, and Google CLI provider status, defaults, favorites, and auto-compaction."
	case "projects":
		return "Linked local repositories, setup hooks, environment variables, and git worktrees."
	case "mcp", "skills":
		return "Skills and MCP Servers moved to Drive alongside your synced volumes and Memory."
	case "devices":
		return "Local host preferences, remote machines over SSH or Tailscale, and BYOA/K cloud sandboxes."
	case "import":
		return "Scan and import local session history from Claude Code (~/.claude) and Codex (~/.codex)."
	case "instructions":
		return "Global AGENTS.md / CLAUDE.md instructions prepended before the first turn."
	case "threads":
		return "Automatic title generation, idle archival policy, and subagent concurrency."
	case "git":
		return "Local commit identity, GPG signing, branch prefixes, and PR defaults."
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

func persistPrefs(st *state.AppState) {
	st.ApplyPreferences(st.Preferences)
	st.Touch(state.DomainData)
	prefs := st.Preferences
	runRPC(st, func(ctx context.Context) error {
		_, err := st.Backend.UpdateSettings(ctx, prefs)
		return err
	}, nil)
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
	runRPC(st, func(ctx context.Context) error {
		var err error
		res, err = st.Backend.CheckCLIUpdates(ctx, protocol.ProviderCheckUpdatesParams{Force: true})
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
			msg := "1 CLI update available — click the update icon in the top bar"
			if len(outdated) > 1 {
				msg = fmt.Sprintf("%d CLI updates available — click the update icon in the top bar", len(outdated))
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
	setGroupTitle("Workspace & navigation", nil)
	setCard("set-gen-nav-card", func() {
		layoutSig := prefIntSignal(st, func() int {
			if st.Sidebar.Mode == state.SidebarSplit {
				return 1
			}
			return 0
		})
		settingRowItem("gen-sidebar-layout", "Sidebar layout", "Switch between unified Hybrid threads list or Split Threads / Captains tabs.", "sidebar hybrid split captains", q, pal, func() {
			theme.Segmented(layoutSig, "Hybrid", "Split").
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
			theme.Segmented(navSig, "Bottom Bar", "Top List").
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
		submitSig := prefIntSignal(st, func() int {
			if st.Preferences.SubmitBehavior == "cmd_enter" {
				return 1
			}
			return 0
		})
		settingRowItem("gen-submit", "Composer submit shortcut", "Choose whether Enter or ⌘+Enter sends a prompt.", "enter cmd+enter submit composer", q, pal, func() {
			theme.Segmented(submitSig, "Enter", "⌘+Enter").
				Key("set-submit-mode").
				OnChange(func() {
					if submitSig.Peek() == 1 {
						st.Preferences.SubmitBehavior = "cmd_enter"
					} else {
						st.Preferences.SubmitBehavior = "enter"
					}
					persistPrefs(st)
				})
		})

		settingRowItem("gen-keep-awake", "Keep awake while running", "Prevent macOS sleep while an agent run or automation is actively executing.", "sleep awake caffeinate running", q, pal, func() {
			prefSwitch(st, "set-keep-awake", "Keep awake while running", func() bool { return st.Preferences.KeepAwake }, func(v bool) {
				st.Preferences.KeepAwake = v
			})
		})

		settingRowItem(
			"gen-compact-before-expire",
			"Compact before cache expires",
			"Compact idle threads over 200k tokens automatically before their 1-hour prompt cache expires (Claude Code, and Gemini models on Antigravity).",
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
			"gen-prompt-suggestions",
			"Suggest next prompt",
			"Predict a follow-up message in the empty composer after a thread or Captain finishes a turn. Press Tab to fill, Esc to dismiss.",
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
			"gen-auto-resume-limit",
			"Resume after usage limit resets",
			"When a run stops because a Claude or Codex subscription limit was reached, send \"continue\" to that thread once the limit resets. Skipped if you have sent anything since. Only while the hub keeps running: a restart drops pending resumes. Off by default.",
			"usage limit rate limit resume continue retry reset subscription",
			q,
			pal,
			func() {
				prefSwitch(st, "set-auto-resume-limit", "Toggle Resume after usage limit resets", func() bool {
					return boolPrefValue(st.Preferences.AutoResumeAfterLimit, false)
				}, func(v bool) {
					st.Preferences.AutoResumeAfterLimit = &v
				})
			},
		)

		settingRowItem(
			"gen-cli-updates",
			"Check for CLI updates",
			"Check connected servers periodically for newer Anthropic, OpenAI, and Google CLI releases.",
			"cli updates version check claude codex antigravity",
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

		wtSig := prefStringSignal(st, func() string { return st.Preferences.WorktreeFolder })
		settingRowItem("gen-worktree-dir", "Worktree folder", "Local base directory for Nova-managed git worktrees.", "worktree folder path git", q, pal, func() {
			setField(wtSig).
				Placeholder("~/.glitched-nova/worktrees").
				OnChange(func() { st.Preferences.WorktreeFolder = wtSig.Peek() }).
				Key("set-gen-wt").
				Style(style.Width(220))
			setButton("set-wt-save", "checkmark", "Save", false, func() {
				st.Preferences.WorktreeFolder = wtSig.Peek()
				persistPrefs(st)
				st.PushToast(state.ToastSuccess, "Saved", "Worktree folder updated")
			})
		})

		settingRowItem(
			"gen-use-rift-worktrees",
			"Use Rift for worktrees",
			"Create isolated copy-on-write workspaces with anomalyco/rift (APFS/btrfs/reflinks) instead of git worktree add. Requires the rift CLI (npm install -g rift-snapshot).",
			"rift worktree copy-on-write snapshot workspace clonefile",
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
	})
}

// --- 2. Appearance ---

func syncColorDraft(hexStr string, col *ui.Signal[style.Color]) {
	if parsed, ok := theme.ParseHex(hexStr); ok && col.Peek() != parsed {
		col.Set(parsed)
	}
}

func (p *Pages) renderSettingsAppearance(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	ss := &p.Settings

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
				st.Preferences.ActiveThemeID = theme.DefaultThemePresetID
				st.Accent = theme.DefaultAccentName
				st.AccentColor = theme.AccentByName(theme.DefaultAccentName)
				ss.CustomThemeOpen.Set(false)
				persistPrefs(st)
				st.PushToast(state.ToastInfo, "Theme reset", "Restored default background and surface colors")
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
			isCustomActive := func() bool {
				return strings.HasPrefix(strings.ToLower(activePresetID()), "custom-") || ss.CustomThemeOpen.Get()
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
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8)).Children(func() {
						theme.Label(theme.BodyStrong, "Custom Theme", style.Color{})
						ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
							theme.Segmented(ss.CustomThemeMode, "Light", "Dark").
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
								st.UpsertCustomTheme(ct)
								applyThemePreset(st, preset)
								runRPC(st, func(ctx context.Context) error {
									return st.Backend.Call(ctx, protocol.MethodSettingsThemeUpsert, ct, nil)
								}, nil)
							})
						})
					})

					setField(ss.CustomThemeName).
						Placeholder("Theme name").
						Key("ct-name").
						Label("Custom theme name").
						Style(style.Width(style.Fill))

					ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space12), style.Align(style.Center)).Children(func() {
						ui.Column().Style(style.Grow(1), style.Gap(theme.Space4)).Children(func() {
							setFieldLabel("Accent")
							ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
								ui.ColorWell(ss.CustomThemeAccentCol).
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
								ui.ColorWell(ss.CustomThemeBgCol).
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
								ui.ColorWell(ss.CustomThemeSurfaceCol).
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
		settingRowItem("app-mode", "Appearance mode", "Follow macOS System appearance or lock Light or Dark mode.", "light dark system theme mode", q, pal, func() {
			theme.Segmented(modeSig, "System", "Light", "Dark").
				Key("set-theme-mode").
				OnChange(func() {
					modes := []string{"system", "light", "dark"}
					st.SetThemeMode(modes[modeSig.Peek()])
					persistPrefs(st)
				})
		})

		fontSizes := []string{"11", "12", "13", "14", "15", "16", "18"}
		curSizeSig := prefStringSignal(st, func() string {
			return fmt.Sprintf("%.0f", max(st.Preferences.CodeFontSize, 13))
		})
		settingRowItem("app-code-font", "Code font size", "Monospace size in DIPs for code editors, diffs, and terminal views.", "font monospace code size", q, pal, func() {
			ui.Select(curSizeSig, fontSizes).
				Key("set-code-font").
				Style(style.Width(90), style.Height(28)).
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
			theme.Segmented(diffSig, "Split", "Unified").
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
		bgImgSig := prefStringSignal(st, func() string { return st.Preferences.BackgroundImage })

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
						theme.Small.Apply(ui.Text("Choose a live canvas effect, solid theme color, or custom wallpaper behind Home and Chat.")).
							Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }), style.MaxWidth(settingsDescWidth))
					})
					theme.Segmented(bgSig, "Wind", "Color", "Aurora", "Dot Grid", "Starfield", "Image").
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
							ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
								setMonoField(bgImgSig).
									Placeholder("/path/to/wallpaper.png").
									OnChange(func() { st.Preferences.BackgroundImage = bgImgSig.Peek() }).
									OnSubmit(func() {
										st.Preferences.BackgroundImage = bgImgSig.Peek()
										persistPrefs(st)
									}).
									Key("set-bg-image-path").
									Label("Background image path").
									Style(style.Grow(1))
								setButton("set-bg-image-browse", "photo", "Browse…", false, func() {
									pickFn := OnPickBackgroundImage
									if pickFn == nil {
										pickFn = p.OnBrowseFile
									}
									if pickFn != nil {
										pickFn(func(picked string) {
											picked = strings.TrimSpace(picked)
											if picked == "" {
												return
											}
											bgImgSig.Set(picked)
											st.Preferences.BackgroundImage = picked
											persistPrefs(st)
											st.PushToast(state.ToastSuccess, "Background updated", picked)
										})
									} else {
										st.PushToast(state.ToastInfo, "Choose image", "Enter an image file path in the field.")
									}
								})
								setButton("set-bg-image-clear", "xmark", "Clear", false, func() {
									bgImgSig.Set("")
									st.Preferences.BackgroundImage = ""
									persistPrefs(st)
								})
							})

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
	card := theme.CardButton("set-theme-"+id).
		Style(
			style.Direction(style.Vertical),
			style.Grow(1),
			style.Basis(220),
			style.MaxWidth(248),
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
			if tagline != "" {
				theme.Small.Apply(ui.Text(tagline)).
					Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }), style.MaxLines(2))
			}
		})
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space6), style.Padding(0, theme.Space4)).Children(func() {
			theme.Small.Apply(ui.Text(hexPreview)).
				Style(style.TextColor(func() style.Color { return pal.Get().TextFaint }), style.Font("monospace"), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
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
	nameSig := prefStringSignal(st, func() string { return st.Preferences.UserName })
	emailSig := prefStringSignal(st, func() string { return st.Preferences.UserEmail })

	setGroupTitle("Local author identity", nil)
	setCard("set-prof-card", func() {
		settingRowItem("prof-name", "Display / Git Name", "Local author name used for issue comments and git commits.", "profile name author", q, pal, func() {
			setField(nameSig).
				Placeholder("Local Developer").
				OnChange(func() { st.Preferences.UserName = nameSig.Peek() }).
				Key("set-prof-name").
				Style(style.Width(240))
		})
		settingRowItem("prof-email", "Git Email", "Local email address used in git commits.", "profile email author", q, pal, func() {
			setField(emailSig).
				Placeholder("dev@localhost").
				OnChange(func() { st.Preferences.UserEmail = emailSig.Peek() }).
				Key("set-prof-email").
				Style(style.Width(240))
			setPrimaryButton("set-prof-save", "checkmark", "Save", func() {
				st.Preferences.UserName = nameSig.Peek()
				st.Preferences.UserEmail = emailSig.Peek()
				persistPrefs(st)
				st.PushToast(state.ToastSuccess, "Profile saved", st.Preferences.UserName)
			})
		})
	})
}

// --- 4. Notifications & macOS Permissions (plugins/permissionflow) ---

func (p *Pages) renderSettingsNotifications(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	ss := &p.Settings
	if ss.PermStatuses == nil {
		ss.PermStatuses = make(map[permissionflow.Permission]permissionflow.Status)
	}

	setGroupTitle("Alerts & sound", nil)
	setCard("set-notif-card", func() {
		settingRowItem("notif-sys", "System notifications", "Send native macOS notifications when agent turns finish or need approval.", "notifications alerts macos", q, pal, func() {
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
			ui.Select(curSoundSig, soundOptions).
				Key("set-comp-sound").
				Style(style.Width(130), style.Height(28)).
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
		{Action: "request.allow", Keys: "Cmd+Enter", Category: "Approvals", Label: "Allow Pending Request"},
	}
}

func (p *Pages) renderSettingsShortcuts(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	ss := &p.Settings

	settingRowCard("sc-opt-meta", "Terminal Option-as-Meta", "Treat macOS Option key as Meta/Esc inside embedded PTY shell panes.", "option meta alt terminal", q, pal, func() {
		prefSwitch(st, "set-opt-meta", "Terminal Option-as-Meta", func() bool {
			return st.Preferences.OptionAsMeta
		}, func(v bool) {
			st.Preferences.OptionAsMeta = v
		})
	})

	ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8)).Children(func() {
		setField(ss.ShortcutSearch).
			Placeholder("Search shortcuts...").
			Key("sc-search").
			Style(style.Width(260))
		setButton("sc-reset", "arrow.clockwise", "Reset Defaults", false, func() {
			st.Preferences.Shortcuts = defaultShortcutsCatalog()
			ss.RebindingAction.Set("")
			ss.shortcutsRev.Set(ss.shortcutsRev.Peek() + 1)
			persistPrefs(st)
			st.PushToast(state.ToastInfo, "Shortcuts reset", "Restored default Nova keybindings")
		})
	})

	filteredShortcuts := ui.NewMemoFunc(func() []protocol.ShortcutBinding {
		st.Track(state.DomainData)
		_ = ss.shortcutsRev.Get()
		list := st.Preferences.Shortcuts
		if len(list) == 0 {
			list = defaultShortcutsCatalog()
		}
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

	setCard("sc-list-card", func() {
		ui.For(filteredShortcuts.Get, func(sc protocol.ShortcutBinding) string { return sc.Action }, func(sc protocol.ShortcutBinding) {
			act := sc.Action
			setListItem("sc-row-" + act).
				Style(style.Padding(theme.Space6, theme.Space16)).
				Children(func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space12), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
						theme.Label(theme.BodyStrong, sc.Label, style.Color{}).Style(style.SingleLine(true))
						theme.Small.Apply(ui.Text(sc.Category)).Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
					})
					ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
						ui.Show(func() bool { return ss.RebindingAction.Get() == act }, func() {
							setField(ss.RebindDraftKeys).
								Key("sc-rebind-input-"+act).
								Label("Keys for "+sc.Label).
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
									if reason := shortcutRefusal(trimmed); reason != "" {
										st.PushToast(state.ToastError, "Shortcut not set", reason)
										return
									}
								}
								if trimmed != "" {
									for idx := range st.Preferences.Shortcuts {
										if st.Preferences.Shortcuts[idx].Action == act {
											st.Preferences.Shortcuts[idx].Keys = trimmed
											break
										}
									}
									ss.shortcutsRev.Set(ss.shortcutsRev.Peek() + 1)
									persistPrefs(st)
								}
								ss.RebindingAction.Set("")
							})
						}, func() {
							// The binding in force: a saved one the app ignores
							// (from before Settings refused it) shows the
							// action's default, the saved keys noted.
							keys, ignored := sc.Keys, ""
							if shortcutRefusal(sc.Keys) != "" {
								keys, ignored = defaultShortcutKeys(act), sc.Keys
							}
							label := sc.Label + ": " + keys
							if ignored != "" {
								label += ", " + ignored + " ignored"
							}
							ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6)).Label(label).Children(func() {
								shortcutKeycaps(keys)
								if ignored != "" {
									theme.Small.Apply(ui.Text(ignored + " ignored")).Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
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
func shortcutRefusal(keys string) string {
	mods, key, ok := shell.ParseShortcut(keys)
	switch {
	case !ok:
		return keys + " is not a key combination, as Cmd+K or Ctrl+Shift+P."
	case shell.ShortcutTypesText(mods, key):
		return keys + " types text, so it can't be a shortcut: add Cmd or Ctrl."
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

type pageProviderModelGroup struct {
	ProviderID    string
	ProviderName  string
	DefaultModel  string
	Available     bool
	Authenticated bool
	Models        []protocol.ModelInfo
}

func groupedPageProviders(st *state.AppState) []pageProviderModelGroup {
	byProv := make(map[string]*pageProviderModelGroup)
	order := make([]string, 0, 4)

	ensureGroup := func(id, name, defModel string, avail, auth bool) *pageProviderModelGroup {
		labName := theme.LabName(id)
		if labName == "" {
			labName = name
		}
		if g, ok := byProv[id]; ok {
			if labName != "" {
				g.ProviderName = labName
			}
			if defModel != "" && g.DefaultModel == "" {
				g.DefaultModel = defModel
			}
			return g
		}
		g := &pageProviderModelGroup{
			ProviderID:    id,
			ProviderName:  labName,
			DefaultModel:  defModel,
			Available:     avail,
			Authenticated: auth,
		}
		byProv[id] = g
		order = append(order, id)
		return g
	}

	if st != nil {
		for _, pr := range st.Providers {
			g := ensureGroup(pr.ID, pr.Name, pr.DefaultModel, pr.Available, pr.Authenticated)
			for _, m := range pr.Models {
				if m.ID != "" && m.Enabled {
					g.Models = append(g.Models, m)
				}
			}
		}
		for _, m := range st.Models {
			if m.ID == "" || !m.Enabled {
				continue
			}
			provID := m.ProviderID
			if provID == "" {
				provID = "claude"
			}
			g := ensureGroup(provID, "", "", true, true)
			if !slices.ContainsFunc(g.Models, func(x protocol.ModelInfo) bool { return x.ID == m.ID }) {
				g.Models = append(g.Models, m)
			}
		}
	}

	out := make([]pageProviderModelGroup, 0, len(order))
	for _, id := range order {
		out = append(out, *byProv[id])
	}
	return out
}

func isPageDefaultModel(g pageProviderModelGroup, m protocol.ModelInfo) bool {
	if g.DefaultModel != "" {
		return m.ID == g.DefaultModel
	}
	return slices.Contains(m.Tags, "default")
}

func resolvePageDefaultModel(st *state.AppState, preferredProvID string) (provID, modelID string) {
	groups := groupedPageProviders(st)
	pickFrom := func(g pageProviderModelGroup) (string, string, bool) {
		if len(g.Models) == 0 {
			return "", "", false
		}
		if g.DefaultModel != "" && slices.ContainsFunc(g.Models, func(m protocol.ModelInfo) bool { return m.ID == g.DefaultModel }) {
			return g.ProviderID, g.DefaultModel, true
		}
		for _, m := range g.Models {
			if slices.Contains(m.Tags, "default") {
				return g.ProviderID, m.ID, true
			}
		}
		return g.ProviderID, g.Models[0].ID, true
	}
	if preferredProvID != "" {
		for _, g := range groups {
			if g.ProviderID == preferredProvID {
				if p, m, ok := pickFrom(g); ok {
					return p, m
				}
			}
		}
	}
	for _, g := range groups {
		if g.Available && g.Authenticated {
			if p, m, ok := pickFrom(g); ok {
				return p, m
			}
		}
	}
	for _, g := range groups {
		if p, m, ok := pickFrom(g); ok {
			return p, m
		}
	}
	for _, g := range groups {
		if g.Available && g.Authenticated {
			return g.ProviderID, ""
		}
	}
	return "", ""
}

func providerDisplayName(st *state.AppState, provID string) string {
	for _, g := range groupedPageProviders(st) {
		if g.ProviderID == provID {
			return g.ProviderName
		}
	}
	if provID == "" {
		if st != nil && st.ProvidersLoading {
			return "Loading…"
		}
		return "Select provider"
	}
	return provID
}

func modelLabelOrFallback(st *state.AppState, providerID, modelID string) string {
	trimmed := strings.TrimSpace(modelID)
	groups := groupedPageProviders(st)
	if trimmed != "" && !strings.EqualFold(trimmed, "default") && !strings.EqualFold(trimmed, "cli default") {
		for _, g := range groups {
			if providerID != "" && g.ProviderID != providerID {
				continue
			}
			for _, m := range g.Models {
				if m.ID == trimmed {
					return nonEmpty(m.Name, m.ID)
				}
			}
		}
		for _, g := range groups {
			for _, m := range g.Models {
				if m.ID == trimmed {
					return nonEmpty(m.Name, m.ID)
				}
			}
		}
		return trimmed
	}
	if providerID != "" {
		return providerDisplayName(st, providerID) + " Default"
	}
	if p, m := resolvePageDefaultModel(st, ""); m != "" {
		return modelLabelOrFallback(st, p, m)
	}
	if st != nil && st.ProvidersLoading {
		return "Loading models…"
	}
	return "Select model"
}

func buildGroupedModelMenu(m *ui.Menu, st *state.AppState, selectedProvID, selectedModelID, filterProvID string, onSelect func(provID, modelID string)) {
	groups := groupedPageProviders(st)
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
			if isPageDefaultModel(g, mod) {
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
	runRPC(st, func(ctx context.Context) error {
		if err := st.Backend.Call(ctx, protocol.MethodProviderProbe, protocol.ProviderProbeParams{}, &res); err == nil {
			return nil
		}
		listed, err := st.Backend.ListProviders(ctx)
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
	ss := &p.Settings

	// Local CLI providers, probed live.
	setGroupTitle("Providers", nil)
	setBox("prov-cli-card").Children(func() {
		setBoxHeader("Local CLI Providers", "Live probe of Anthropic, OpenAI, and Google CLIs, login state, versions, and supported models.", func() {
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

							ui.Row().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Align(style.Center), style.Gap(theme.Space12)).Children(func() {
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
											updBtn := ui.ButtonBase().Key("prov-upd-" + prov.ID).
												Label(updText).
												Style(style.Cursor(style.CursorPointer)).
												OnClick(func() {
													st.ShowCLIUpdatePopup = true
													st.Touch(state.DomainModal, state.DomainData)
												})
											updBtn.Children(func() {
												theme.Chip(theme.ChipSpec{Kind: theme.ChipTonal, Tone: theme.ToneWarning, Icon: "arrow.down.circle", Label: updText})
											})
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

	// Default Provider / Model / Effort
	effectiveDefaults := func() (string, string) {
		st.Track(state.DomainData, state.DomainData)
		effectiveProv := st.Preferences.DefaultProviderID
		effectiveModel := st.Preferences.DefaultModelID
		if effectiveProv == "" || effectiveModel == "" {
			rp, rm := resolvePageDefaultModel(st, effectiveProv)
			if effectiveProv == "" {
				effectiveProv = rp
			}
			if effectiveModel == "" {
				effectiveModel = rm
			}
		}
		return effectiveProv, effectiveModel
	}

	setGroupTitle("Defaults", nil)
	setCard("set-mod-defaults-card", func() {
		settingRowItem("mod-def-prov", "Default provider", "CLI adapter selected for new local threads.", "provider default claude codex", q, pal, func() {
			ui.DynamicOn(func() string {
				ep, _ := effectiveDefaults()
				return providerDisplayName(st, ep)
			}, func(disp string) {
				ui.PopoverMenuButton("Provider: "+disp, func(m *ui.Menu) {
					ep, _ := effectiveDefaults()
					groups := groupedPageProviders(st)
					if len(groups) == 0 {
						m.Item("No CLI providers discovered yet").Disabled(true)
						return
					}
					for _, grp := range groups {
						g := grp
						m.Item(g.ProviderName).Radio(ep == g.ProviderID).OnClick(func() {
							st.Preferences.DefaultProviderID = g.ProviderID
							_, nextModel := resolvePageDefaultModel(st, g.ProviderID)
							st.Preferences.DefaultModelID = nextModel
							persistPrefs(st)
						})
					}
				}, ui.PopoverMenuButtonOptions{}).Key("set-def-prov").
					Style(style.Justify(style.SpaceBetween))
			})
		})

		settingRowItem("mod-def-model", "Default model", "Live CLI model selected for new threads across Anthropic, OpenAI, and Google.", "model default anthropic openai google claude codex", q, pal, func() {
			ui.DynamicOn(func() string {
				ep, em := effectiveDefaults()
				return modelLabelOrFallback(st, ep, em)
			}, func(disp string) {
				ui.PopoverMenuButton("Model: "+disp, func(m *ui.Menu) {
					ep, em := effectiveDefaults()
					buildGroupedModelMenu(m, st, ep, em, "", func(provID, modelID string) {
						st.Preferences.DefaultProviderID = provID
						st.Preferences.DefaultModelID = modelID
						persistPrefs(st)
					})
				}, ui.PopoverMenuButtonOptions{}).Key("set-def-model").
					Style(style.Justify(style.SpaceBetween))
			})
		})

		effortOpts := []string{"low", "medium", "high", "xhigh", "max"}
		curEffSig := prefStringSignal(st, func() string {
			return nonEmpty(string(st.Preferences.DefaultEffort), "medium")
		})
		settingRowItem("mod-def-effort", "Default reasoning effort", "Controls default reasoning depth for new conversations.", "effort reasoning model", q, pal, func() {
			ui.Select(curEffSig, effortOpts).
				Key("set-def-effort").
				Style(style.Width(130)).
				OnChange(func() {
					st.Preferences.DefaultEffort = protocol.ReasoningEffort(curEffSig.Peek())
					persistPrefs(st)
				})
		})

		busyOpts := []string{busyDeliverySteerLabel, busyDeliveryQueueLabel}
		curBusySig := prefStringSignal(st, func() string {
			if st.Preferences.BusyDelivery == "queue" {
				return busyDeliveryQueueLabel
			}
			return busyDeliverySteerLabel
		})
		settingRowItem("mod-busy-delivery", "Messages sent while the agent is working", "Steer adds your message to the running turn (providers that can't steer queue it instead). Queue holds it until the turn finishes.", "steer queue busy running follow-up message interrupt", q, pal, func() {
			ui.Select(curBusySig, busyOpts).
				Key("set-busy-delivery").
				Style(style.Width(230)).
				OnChange(func() {
					st.Preferences.BusyDelivery = ""
					if curBusySig.Peek() == busyDeliveryQueueLabel {
						st.Preferences.BusyDelivery = "queue"
					}
					persistPrefs(st)
				})
		})

		settingRowItem("mod-compact-at", "Auto-compaction threshold (tokens)", "Automatically compact older messages when context approaches this token budget.", "compact compaction context tokens threshold", q, pal, func() {
			setField(ss.CompactThresholdStr).
				Placeholder("120000").
				Key("set-compact-at").
				Style(style.Width(120))
			setButton("set-compact-save", "checkmark", "Apply", false, func() {
				if n, err := strconv.ParseInt(strings.TrimSpace(ss.CompactThresholdStr.Peek()), 10, 64); err == nil && n > 0 {
					if st.Preferences.CompactAtOverrides == nil {
						st.Preferences.CompactAtOverrides = make(map[string]int64)
					}
					st.Preferences.CompactAtOverrides["default"] = n
					persistPrefs(st)
					st.PushToast(state.ToastSuccess, "Compaction threshold updated", fmt.Sprintf("%s tokens", formatCompactNumber(n)))
				}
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
						renderCheckToggle("mod-fav-chk-"+provID+"-"+mid, isFav, func() {
							var fav bool
							for i := range st.Models {
								if st.Models[i].ID == mid && st.Models[i].ProviderID == provID {
									st.Models[i].Favorite = !st.Models[i].Favorite
									fav = st.Models[i].Favorite
									break
								}
							}
							st.Touch(state.DomainData)
							runRPC(st, func(ctx context.Context) error {
								return st.Backend.Call(ctx, protocol.MethodProviderSetModelFlags, protocol.ProviderSetModelFlagsParams{
									ProviderID: provID,
									ModelID:    mid,
									Favorite:   &fav,
								}, nil)
							}, nil)
						}, pal)
					})
				})
			})
		})
	})
}

const (
	busyDeliverySteerLabel = "Steer into the current turn"
	busyDeliveryQueueLabel = "Queue until it finishes"
)

// --- 7. Projects & Worktrees ---

func fetchProjectEnvVars(st *state.AppState, ss *settingsPageState, projectID string, refresh bool) {
	if ss.EnvVars == nil {
		ss.EnvVars = make(map[string][]protocol.EnvVar)
	}
	if ss.EnvVarsFetched == nil {
		ss.EnvVarsFetched = make(map[string]bool)
	}
	if ss.EnvVarsLoading == nil {
		ss.EnvVarsLoading = make(map[string]bool)
	}
	if projectID == "" {
		return
	}
	if !refresh && (ss.EnvVarsFetched[projectID] || ss.EnvVarsLoading[projectID]) {
		return
	}
	ss.EnvVarsLoading[projectID] = true
	var res protocol.ProjectEnvListResult
	runRPC(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodProjectEnvList, protocol.ProjectEnvListParams{
			Scope:   protocol.EnvScopeProject,
			ScopeID: projectID,
		}, &res)
	}, func(err error) {
		ss.EnvVarsLoading[projectID] = false
		ss.EnvVarsFetched[projectID] = true
		if err != nil {
			return
		}
		ss.EnvVars[projectID] = res.Vars
		ss.projRev.Set(ss.projRev.Peek() + 1)
	})
}

func fetchSettingsWorktrees(st *state.AppState, ss *settingsPageState, projectID string, refresh bool) {
	if !refresh && ss.WorktreesFetched && ss.WorktreesProject == projectID {
		return
	}
	if ss.WorktreesLoading {
		return
	}
	ss.WorktreesLoading = true
	ss.WorktreesProject = projectID
	var res protocol.WorktreeListResult
	runRPC(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodWorktreeList, protocol.WorktreeListParams{
			ProjectID:       projectID,
			IncludeArchived: true,
		}, &res)
	}, func(err error) {
		ss.WorktreesLoading = false
		ss.WorktreesFetched = true
		if err != nil {
			return
		}
		ss.Worktrees = res.Worktrees
		ss.projRev.Set(ss.projRev.Peek() + 1)
	})
}

func deriveProjectNameFromRepo(repoURL, clonedPath string) string {
	trimmedPath := strings.TrimRight(strings.TrimSpace(clonedPath), "/")
	if trimmedPath != "" {
		parts := strings.Split(trimmedPath, "/")
		if last := strings.TrimSpace(parts[len(parts)-1]); last != "" {
			return last
		}
	}
	u := strings.TrimSpace(repoURL)
	u = strings.TrimSuffix(u, ".git")
	u = strings.TrimRight(u, "/")
	if idx := strings.LastIndexAny(u, "/:"); idx >= 0 && idx+1 < len(u) {
		return u[idx+1:]
	}
	if u != "" {
		return u
	}
	return "project"
}

func (p *Pages) renderSettingsProjectsWorktrees(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	ss := &p.Settings
	if ss.EnvVars == nil {
		ss.EnvVars = make(map[string][]protocol.EnvVar)
	}
	if ss.EnvVarsFetched == nil {
		ss.EnvVarsFetched = make(map[string]bool)
	}
	if ss.EnvVarsLoading == nil {
		ss.EnvVarsLoading = make(map[string]bool)
	}

	hasProject := func(id string) bool {
		return slices.ContainsFunc(st.Projects, func(pr protocol.Project) bool { return pr.ID == id })
	}

	// Reconcile project selection, sidebar requests, removal fallback, and worktree/env fetches outside view body.
	ui.Watch(func() uint64 {
		return st.Track(state.DomainData, state.DomainSidebar, state.DomainNav)
	}, func(_, _ uint64) {
		// Select the project the sidebar's "Project settings…" asked for.
		if want := st.Sidebar.SettingsProjectID; want != "" {
			st.Sidebar.SettingsProjectID = ""
			if want != ss.SelectedProjectID.Peek() && hasProject(want) {
				ss.SelectedProjectID.Set(want)
				ss.SetupLoadedProjID = ""
				ss.WorktreesFetched = false
			}
		}
		// Re-select a removed project that came back, unless the user has since
		// picked another one.
		if ss.RemovedProjectID != "" && hasProject(ss.RemovedProjectID) {
			if ss.SelectedProjectID.Peek() == ss.FallbackProjectID {
				ss.SelectedProjectID.Set(ss.RemovedProjectID)
				ss.SetupLoadedProjID = ""
				ss.WorktreesFetched = false
			}
			ss.RemovedProjectID, ss.FallbackProjectID = "", ""
		}
		// Drop a selection whose project was removed (from here, the sidebar, or another client).
		if cur := ss.SelectedProjectID.Peek(); cur != "" && !hasProject(cur) {
			ss.RemovedProjectID = cur
			ss.SelectedProjectID.Set("")
			ss.SetupLoadedProjID = ""
			ss.WorktreesFetched = false
		}
		if ss.SelectedProjectID.Peek() == "" && len(st.Projects) > 0 {
			pick := st.Projects[0].ID
			ss.SelectedProjectID.Set(pick)
			if ss.RemovedProjectID != "" {
				ss.FallbackProjectID = pick
			}
		}
		pid := ss.SelectedProjectID.Peek()
		if (!ss.WorktreesFetched || ss.WorktreesProject != pid) && !ss.WorktreesLoading {
			fetchSettingsWorktrees(st, ss, pid, false)
		}
		if pid != "" {
			if !ss.EnvVarsFetched[pid] && !ss.EnvVarsLoading[pid] {
				fetchProjectEnvVars(st, ss, pid, false)
			}
			if ss.SetupLoadedProjID != pid {
				ss.SetupLoadedProjID = pid
				ss.SetupInstallDraft.Set("")
				ss.SetupRunDraft.Set("")
				for _, pr := range st.Projects {
					if pr.ID == pid && pr.Setup != nil {
						ss.SetupInstallDraft.Set(pr.Setup.InstallScript)
						ss.SetupRunDraft.Set(pr.Setup.RunScript)
						break
					}
				}
			}
		}
	})

	ui.Watch(ss.SelectedProjectID.Get, func(pid, _ string) {
		if pid == "" {
			return
		}
		if !ss.EnvVarsFetched[pid] && !ss.EnvVarsLoading[pid] {
			fetchProjectEnvVars(st, ss, pid, false)
		}
		if ss.SetupLoadedProjID != pid {
			ss.SetupLoadedProjID = pid
			ss.SetupInstallDraft.Set("")
			ss.SetupRunDraft.Set("")
			for _, pr := range st.Projects {
				if pr.ID == pid && pr.Setup != nil {
					ss.SetupInstallDraft.Set(pr.Setup.InstallScript)
					ss.SetupRunDraft.Set(pr.Setup.RunScript)
					break
				}
			}
		}
		if (!ss.WorktreesFetched || ss.WorktreesProject != pid) && !ss.WorktreesLoading {
			fetchSettingsWorktrees(st, ss, pid, false)
		}
	})

	// Linked repositories + Enter path / Clone Git URL (hiding macOS Finder Browse when on a remote VPS hub)
	setBox("proj-repos-card").Children(func() {
		isRemote := func() bool {
			st.Track(state.DomainConnection)
			return st.IsRemoteHub()
		}

		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8), style.Wrap(true)).Children(func() {
			theme.BodyStrong.Apply(ui.Text(func() string {
				if isRemote() {
					return "Linked Hub Repositories (" + st.ActiveHubLabel() + ")"
				}
				return "Linked Local Repositories"
			})).Style(style.TextColor(style.Palette.Text))

			ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
				setPrimaryButton("proj-open-add-modal", "plus", "+ Add Project", func() {
					st.OpenAddProjectModal("", "", func(proj protocol.Project) {
						if proj.ID == "" {
							return
						}
						ss.SelectedProjectID.Set(proj.ID)
						fetchProjectEnvVars(st, ss, proj.ID, true)
						fetchSettingsWorktrees(st, ss, proj.ID, true)
						st.Touch(state.DomainData)
					})
				})
				theme.Segmented(ss.NewProjectMode, "Enter path", "Clone Git URL").
					Key("proj-add-mode").
					Label("Project add mode")
				ui.Show(func() bool { return !isRemote() && ss.NewProjectMode.Get() == 0 }, func() {
					setButton("proj-browse-btn", "folder", "Browse Folder...", false, func() {
						browse := p.OnBrowseFolder
						if browse == nil {
							browse = st.OnBrowseFolder
						}
						if browse != nil {
							browse(func(picked string) {
								if picked != "" {
									ss.NewProjectPath.Set(picked)
								}
							})
						} else {
							st.PushToast(state.ToastInfo, "Browse folder", "Enter a local repository path below or wire OnBrowseFolder in cmd/nova.")
						}
					})
				})
			})
		})

		ui.Show(func() bool { return ss.NewProjectMode.Get() == 0 }, func() {
			pathPlaceholder := "/Users/you/Projects/repo"
			if st.IsRemoteHub() {
				pathPlaceholder = "/srv/repos/my-project"
			}
			ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
				setField(ss.NewProjectName).
					Placeholder("Project name").
					Key("proj-new-name").
					Label("Project name").
					Style(style.Width(160))
				setField(ss.NewProjectPath).
					Placeholder(pathPlaceholder).
					Key("proj-new-path").
					Label("Project path").
					Style(style.Grow(1))
				setAction("proj-add-submit", theme.ButtonSecondary, "plus", "Link Repo", func() {
					rootPath := strings.TrimSpace(ss.NewProjectPath.Peek())
					if rootPath == "" {
						return
					}
					name := strings.TrimSpace(ss.NewProjectName.Peek())
					if name == "" {
						parts := strings.Split(strings.TrimRight(rootPath, "/"), "/")
						name = parts[len(parts)-1]
					}
					var created protocol.Project
					runRPC(st, func(ctx context.Context) error {
						var err error
						created, err = st.Backend.CreateProject(ctx, protocol.ProjectCreateParams{Name: name, RootPath: rootPath})
						return err
					}, func(err error) {
						if err != nil {
							st.PushToast(state.ToastError, "Link project failed", err.Error())
							return
						}
						if created.ID == "" {
							st.PushToast(state.ToastError, "Link project failed", "daemon returned empty project ID")
							return
						}
						st.Projects = append(st.Projects, created)
						ss.SelectedProjectID.Set(created.ID)
						ss.NewProjectName.Set("")
						ss.NewProjectPath.Set("")
						st.Touch(state.DomainData)
						fetchProjectEnvVars(st, ss, created.ID, true)
						fetchSettingsWorktrees(st, ss, created.ID, true)
						st.PushToast(state.ToastSuccess, "Project linked", created.Name)
					})
				})
			})
		}, func() {
			targetPlaceholder := "~/Projects/my-project (optional)"
			if st.IsRemoteHub() {
				targetPlaceholder = "/srv/repos/my-project (optional)"
			}
			ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
				setField(ss.CloneRepoURL).
					Placeholder("https://github.com/org/repo.git").
					Key("proj-clone-url").
					Label("Clone Git URL").
					Style(style.Grow(1))
				setField(ss.CloneTargetDir).
					Placeholder(targetPlaceholder).
					Key("proj-clone-target").
					Label("Clone target folder").
					Style(style.Width(200))
				ui.Show(func() bool { return !isRemote() }, func() {
					setButton("proj-clone-target-browse", "folder", "Browse…", false, func() {
						browse := p.OnBrowseFolder
						if browse == nil {
							browse = st.OnBrowseFolder
						}
						if browse != nil {
							browse(func(picked string) {
								if picked != "" {
									ss.CloneTargetDir.Set(picked)
								}
							})
						} else {
							st.PushToast(state.ToastInfo, "Browse folder", "Enter a clone target folder path or wire OnBrowseFolder in cmd/nova.")
						}
					})
				})
				ui.DynamicOn(ss.CloneBusy.Get, func(busy bool) {
					cloneLabel := "Clone & Link"
					if busy {
						cloneLabel = "Cloning…"
					}
					btn := setAction("proj-clone-submit", theme.ButtonSecondary, "arrow.down.circle", cloneLabel, func() {
						if ss.CloneBusy.Peek() {
							return
						}
						repoURL := strings.TrimSpace(ss.CloneRepoURL.Peek())
						if repoURL == "" {
							st.PushToast(state.ToastWarning, "Git URL required", "Enter a Git repository URL to clone.")
							return
						}
						targetDir := strings.TrimSpace(ss.CloneTargetDir.Peek())
						ss.CloneBusy.Set(true)
						var cloneRes protocol.ProjectCloneResult
						var created protocol.Project
						runRPC(st, func(ctx context.Context) error {
							if err := st.Backend.Call(ctx, protocol.MethodProjectClone, protocol.ProjectCloneParams{
								RemoteURL: repoURL,
								TargetDir: targetDir,
							}, &cloneRes); err != nil {
								return err
							}
							clonedPath := strings.TrimSpace(cloneRes.Path)
							if clonedPath == "" {
								return fmt.Errorf("daemon returned empty cloned repository path")
							}
							projName := deriveProjectNameFromRepo(repoURL, clonedPath)
							var err error
							created, err = st.Backend.CreateProject(ctx, protocol.ProjectCreateParams{
								Name:          projName,
								RootPath:      clonedPath,
								DefaultBranch: cloneRes.Checkout.Branch,
							})
							return err
						}, func(err error) {
							ss.CloneBusy.Set(false)
							if err != nil {
								st.PushToast(state.ToastError, "Clone project failed", err.Error())
								return
							}
							if created.ID == "" {
								st.PushToast(state.ToastError, "Clone project failed", "daemon returned empty project ID")
								return
							}
							st.Projects = append(st.Projects, created)
							ss.SelectedProjectID.Set(created.ID)
							ss.CloneRepoURL.Set("")
							ss.CloneTargetDir.Set("")
							st.Touch(state.DomainData)
							fetchProjectEnvVars(st, ss, created.ID, true)
							fetchSettingsWorktrees(st, ss, created.ID, true)
							st.PushToast(state.ToastSuccess, "Project cloned", created.Name)
						})
					})
					if busy {
						btn.Disabled(true)
					}
				})
			})
		})

		projSel := ui.NewSelector(ss.SelectedProjectID)
		ui.For(func() []protocol.Project {
			st.Track(state.DomainData)
			return slices.Clone(st.Projects)
		}, func(pr protocol.Project) string { return pr.ID }, func(proj protocol.Project) {
			pid := proj.ID
			row := ui.ButtonBase().Key("set-proj-"+pid).
				Label(proj.Name).
				Style(
					style.Width(style.Fill),
					style.Height(theme.RowHeightPage),
					style.Padding(0, theme.Space8),
					style.Gap(theme.Space8),
					style.Align(style.Center),
					style.Justify(style.SpaceBetween),
					style.Radius(theme.RowRadius),
					style.Cursor(style.CursorPointer),
					style.NoShrink(true),
					theme.HoverFade,
					style.Dynamic(func() style.Attr {
						cp := pal.Get()
						if projSel.Is(pid) {
							return style.Background(cp.Active)
						}
						return style.Of(
							style.Background(style.Transparent),
							style.Hover(style.Background(cp.Hover)),
							style.Pressed(style.Background(cp.Active)),
						)
					}),
				).
				Draw(func(pt *ui.Painter, r ui.Rect) {
					if ui.Untrack(func() bool { return projSel.Is(pid) }) {
						barH := max(r.H-16, min(r.H, 12))
						pt.Fill(ui.Rect{X: r.X, Y: r.Y + (r.H-barH)/2, W: 2, H: barH}, style.Palette.Accent, 1)
					}
				})
			row.OnClick(func() {
				ss.SelectedProjectID.Set(pid)
				ss.SetupLoadedProjID = ""
				fetchProjectEnvVars(st, ss, pid, false)
				fetchSettingsWorktrees(st, ss, pid, true)
			})
			row.Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
					ui.DynamicOn(func() style.Color { return pal.Get().TextSecondary }, func(c style.Color) {
						theme.Icon("folder", theme.IconRow, c)
					})
					theme.Label(theme.BodyStrong, proj.Name, style.Color{}).Style(style.SingleLine(true), style.NoShrink(true))
					theme.Small.Apply(ui.Text(proj.RootPath)).
						Style(style.TextColor(style.Palette.TextMuted), style.Font("monospace"), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
				})
				ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.NoShrink(true)).Children(func() {
					theme.NeutralChip(nonEmpty(proj.DefaultBranch, "main"))
					theme.IconButton("trash", "Remove project "+proj.Name, false).
						Key("set-proj-rm-"+pid).
						OnClick(func() {
							shell.ConfirmRemoveProject(st, pid)
						})
				})
			})
		})
	})

	// Setup scripts & Project Env Vars for selected project
	ui.Show(func() bool { return ss.SelectedProjectID.Get() != "" }, func() {
		setBox("proj-setup-card").Children(func() {
			ui.DynamicOn(ss.SelectedProjectID.Get, func(pid string) {
				setBoxHeader("Setup Scripts · "+projectName(st, pid), "", nil)
			})
			setFieldLabel("Install Script (runs on new worktrees)")
			ui.TextArea(ss.SetupInstallDraft).
				Placeholder("go mod download && npm ci").
				Key("proj-install-script").
				Style(style.Width(style.Fill), style.Height(60))
			setFieldLabel("Dev / Run Script")
			ui.TextArea(ss.SetupRunDraft).
				Placeholder("go run ./cmd/server").
				Key("proj-run-script").
				Style(style.Width(style.Fill), style.Height(50))
			ui.Row().Style(style.Width(style.Fill), style.Justify(style.End)).Children(func() {
				setAction("proj-setup-save", theme.ButtonSecondary, "checkmark", "Save Setup Scripts", func() {
					pid := ss.SelectedProjectID.Peek()
					if pid == "" {
						return
					}
					runRPC(st, func(ctx context.Context) error {
						return st.Backend.Call(ctx, protocol.MethodProjectSetupUpdate, protocol.ProjectSetupUpdateParams{
							ProjectID:     pid,
							InstallScript: ss.SetupInstallDraft.Peek(),
							RunScript:     ss.SetupRunDraft.Peek(),
						}, nil)
					}, nil)
					st.PushToast(state.ToastSuccess, "Setup scripts saved", projectName(st, pid))
				})
			})
		})

		setBox("proj-env-card").Children(func() {
			setBoxHeader("Project Environment Variables", "", func() {
				setAction("env-refresh", theme.ButtonGhost, "arrow.clockwise", "Refresh", func() {
					if pid := ss.SelectedProjectID.Peek(); pid != "" {
						fetchProjectEnvVars(st, ss, pid, true)
					}
				})
			})
			ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space6), style.Align(style.Center)).Children(func() {
				setMonoField(ss.NewEnvKey).
					Placeholder("KEY").
					Key("env-new-key").
					Style(style.Width(160))
				setMonoField(ss.NewEnvVal).
					Placeholder("value").
					Key("env-new-val").
					Style(style.Grow(1))
				ui.Checkbox(ss.NewEnvSecret, "Secret").Key("env-sec")
				setAction("env-add", theme.ButtonSecondary, "plus", "Set", func() {
					pid := ss.SelectedProjectID.Peek()
					k := strings.TrimSpace(ss.NewEnvKey.Peek())
					if pid == "" || k == "" {
						return
					}
					val := ss.NewEnvVal.Peek()
					sec := ss.NewEnvSecret.Peek()
					var saved protocol.EnvVar
					runRPC(st, func(ctx context.Context) error {
						return st.Backend.Call(ctx, protocol.MethodProjectEnvSet, protocol.ProjectEnvSetParams{
							Scope: protocol.EnvScopeProject, ScopeID: pid, Key: k, Value: val, Secret: sec,
						}, &saved)
					}, func(err error) {
						if err != nil {
							st.PushToast(state.ToastError, "Save env var failed", err.Error())
							return
						}
						if saved.Key == "" {
							saved = protocol.EnvVar{ID: nextLocalID("env"), Scope: protocol.EnvScopeProject, ScopeID: pid, Key: k, Value: val, Secret: sec}
						}
						if idx := slices.IndexFunc(ss.EnvVars[pid], func(x protocol.EnvVar) bool { return x.Key == saved.Key }); idx >= 0 {
							ss.EnvVars[pid][idx] = saved
						} else {
							ss.EnvVars[pid] = append(ss.EnvVars[pid], saved)
						}
						ss.NewEnvKey.Set("")
						ss.NewEnvVal.Set("")
						ss.projRev.Set(ss.projRev.Peek() + 1)
						st.PushToast(state.ToastSuccess, "Environment variable saved", saved.Key)
					})
				})
			})
			envList := ui.NewMemoFunc(func() []protocol.EnvVar {
				_ = ss.projRev.Get()
				pid := ss.SelectedProjectID.Get()
				return slices.Clone(ss.EnvVars[pid])
			}, slices.Equal)
			ui.Show(func() bool { return len(envList.Get()) == 0 }, func() {
				theme.Small.Apply(ui.Text("No project environment variables configured.")).
					Style(style.TextColor(func() style.Color { return pal.Get().TextFaint }))
			})
			setRows("env-rows", func() {
				ui.For(envList.Get, func(ev protocol.EnvVar) string { return nonEmpty(ev.ID, ev.Key) }, func(item protocol.EnvVar) {
					rowKey := nonEmpty(item.ID, item.Key)
					setListItem("env-row-"+rowKey).Style(style.MinHeight(theme.RowHeight), style.Padding(theme.Space2, 0)).Children(func() {
						valDisp := item.Value
						if item.Secret {
							valDisp = "••••••••"
						}
						ui.Row().Style(style.Gap(theme.Space8)).Children(func() {
							theme.Mono.Apply(ui.Text(item.Key)).Style(style.TextColor(style.Palette.Text))
							theme.Mono.Apply(ui.Text(valDisp)).Style(style.TextColor(style.Palette.TextMuted))
						})
						theme.IconButton("xmark", "Delete env var", false).
							Key("env-del-" + rowKey).
							OnClick(func() {
								pid := ss.SelectedProjectID.Peek()
								key := item.Key
								runRPC(st, func(ctx context.Context) error {
									return st.Backend.Call(ctx, protocol.MethodProjectEnvDelete, protocol.ProjectEnvDeleteParams{
										Scope:   protocol.EnvScopeProject,
										ScopeID: pid,
										Key:     key,
									}, nil)
								}, func(err error) {
									if err != nil {
										st.PushToast(state.ToastError, "Delete env var failed", err.Error())
										return
									}
									ss.EnvVars[pid] = slices.DeleteFunc(ss.EnvVars[pid], func(x protocol.EnvVar) bool { return x.Key == key })
									ss.projRev.Set(ss.projRev.Peek() + 1)
								})
							})
					})
				})
			})
		})
	})

	// Worktrees list
	setBox("proj-worktrees-card").Children(func() {
		setBoxHeader("Managed Git Worktrees", "", func() {
			setAction("wt-refresh", theme.ButtonGhost, "arrow.clockwise", "Refresh", func() {
				fetchSettingsWorktrees(st, ss, ss.SelectedProjectID.Peek(), true)
			})
		})
		wtList := ui.NewMemoFunc(func() []protocol.Worktree {
			_ = ss.projRev.Get()
			return slices.Clone(ss.Worktrees)
		}, func(a, b []protocol.Worktree) bool {
			if len(a) != len(b) {
				return false
			}
			for i := range a {
				if a[i].ID != b[i].ID || a[i].Dirty != b[i].Dirty || (a[i].ArchivedAt == nil) != (b[i].ArchivedAt == nil) {
					return false
				}
			}
			return true
		})
		ui.Show(func() bool { return len(wtList.Get()) == 0 }, func() {
			theme.Small.Apply(ui.Text("No active Nova worktrees on disk yet.")).
				Style(style.TextColor(style.Palette.TextMuted))
		})
		setRows("wt-rows", func() {
			ui.For(wtList.Get, func(wt protocol.Worktree) string { return wt.ID }, func(w protocol.Worktree) {
				wid := w.ID
				setListItem("wt-row-" + wid).Children(func() {
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(theme.Space2)).Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
							theme.BodyStrong.Apply(ui.Text(w.Branch)).Style(style.TextColor(style.Palette.Text))
							if w.ArchivedAt != nil {
								theme.NeutralChip("Archived")
							} else if w.Dirty {
								theme.TonalChip(theme.ToneWarning, "Dirty")
							} else {
								theme.TonalChip(theme.ToneSuccess, "Clean")
							}
						})
						theme.Small.Apply(ui.Text(w.Path)).Style(style.TextColor(style.Palette.TextMuted), style.Font("monospace"))
					})
					ui.Row().Style(style.Gap(theme.Space6), style.NoShrink(true)).Children(func() {
						if w.ArchivedAt != nil {
							setButton("wt-rest-"+wid, "arrow.clockwise", "Restore", false, func() {
								var updated protocol.Worktree
								runRPC(st, func(ctx context.Context) error {
									return st.Backend.Call(ctx, protocol.MethodWorktreeRestore, protocol.IDParams{ID: wid}, &updated)
								}, func(err error) {
									if err != nil {
										st.PushToast(state.ToastError, "Restore worktree failed", err.Error())
										return
									}
									for i := range ss.Worktrees {
										if ss.Worktrees[i].ID == wid {
											if updated.ID != "" {
												ss.Worktrees[i] = updated
											} else {
												ss.Worktrees[i].ArchivedAt = nil
											}
											break
										}
									}
									ss.projRev.Set(ss.projRev.Peek() + 1)
									st.PushToast(state.ToastSuccess, "Worktree restored", w.Branch)
								})
							})
						} else {
							setButton("wt-arch-"+wid, "tray.full", "Archive", false, func() {
								var updated protocol.Worktree
								runRPC(st, func(ctx context.Context) error {
									return st.Backend.Call(ctx, protocol.MethodWorktreeArchive, protocol.IDParams{ID: wid}, &updated)
								}, func(err error) {
									if err != nil {
										st.PushToast(state.ToastError, "Archive worktree failed", err.Error())
										return
									}
									now := time.Now()
									for i := range ss.Worktrees {
										if ss.Worktrees[i].ID == wid {
											if updated.ID != "" {
												ss.Worktrees[i] = updated
											} else {
												ss.Worktrees[i].ArchivedAt = &now
											}
											break
										}
									}
									ss.projRev.Set(ss.projRev.Peek() + 1)
									st.PushToast(state.ToastInfo, "Worktree archived", w.Branch)
								})
							})
						}
						setButton("wt-del-"+wid, "trash", "Delete", true, func() {
							confirmDeleteWorktree(st, ss, w)
						})
					})
				})
			})
		})
	})
}

// confirmDeleteWorktree asks before removing a worktree folder from disk.
func confirmDeleteWorktree(st *state.AppState, ss *settingsPageState, w protocol.Worktree) {
	st.Modal = &state.ModalState{
		Kind:         "confirm",
		Title:        fmt.Sprintf("Delete worktree %q?", w.Branch),
		Body:         "This removes the worktree folder from disk. The branch " + w.Branch + " is kept.",
		ConfirmLabel: "Delete",
		Danger:       true,
		TargetID:     w.ID,
		OnConfirm: func() {
			runRPC(st, func(ctx context.Context) error {
				return st.Backend.Call(ctx, protocol.MethodWorktreeDelete, protocol.WorktreeDeleteParams{ID: w.ID}, nil)
			}, func(err error) {
				if err != nil {
					st.PushToast(state.ToastError, "Delete worktree failed", err.Error())
					return
				}
				ss.Worktrees = slices.DeleteFunc(ss.Worktrees, func(x protocol.Worktree) bool { return x.ID == w.ID })
				ss.projRev.Set(ss.projRev.Peek() + 1)
				st.PushToast(state.ToastInfo, "Worktree deleted", w.Branch)
			})
		},
	}
	st.Touch(state.DomainModal)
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

func scanImportCandidates(st *state.AppState, ss *settingsPageState, notify bool) {
	if ss.ImportScanning.Peek() {
		return
	}
	ss.ImportScanning.Set(true)
	var res protocol.ImportScanResult
	runRPC(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodImportScan, protocol.ImportScanParams{}, &res)
	}, func(err error) {
		ss.ImportScanning.Set(false)
		ss.ImportScanned = true
		if err != nil {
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
	ss := &p.Settings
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

	setBox("imp-header-card").Children(func() {
		setBoxHeader("Import Local CLI Sessions", "Scan ~/.claude and ~/.codex transcripts and import them into local Nova threads.", func() {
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
			ui.DynamicOn(selectedCount, func(cnt int) {
				setPrimaryButton("imp-run", "square.and.arrow.down", fmt.Sprintf("Import Selected (%d)", cnt), func() {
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
					runRPC(st, func(ctx context.Context) error {
						if err := st.Backend.Call(ctx, protocol.MethodImportRun, protocol.ImportRunParams{CandidateIDs: idsCopy}, &res); err != nil {
							return err
						}
						if res.ImportedCount > 0 {
							if tl, err := st.Backend.ListThreads(ctx, protocol.ThreadListParams{IncludeArchived: true}); err == nil {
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
							st.Threads = refreshedThreads.Threads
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
						theme.Small.Apply(ui.Text(fmt.Sprintf("Imported %d session(s) into local Nova threads (%d skipped).", ss.ImportSummary.ImportedCount, ss.ImportSummary.SkippedCount))).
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
					return "Scanning local Claude Code and Codex session transcripts..."
				}
				return "No local Claude Code or Codex sessions discovered yet. Click Scan Disk to rescan."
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
							ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
								renderCheckToggle("imp-chk-"+cid, func() bool { return ss.ImportSelected.Has(cid) }, func() {
									ss.ImportSelected.Toggle(cid)
								}, pal)
								ui.Column().Style(style.Grow(1), style.Gap(theme.Space2)).Children(func() {
									ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
										theme.BodyStrong.Apply(ui.Text(item.Title)).Style(style.TextColor(style.Palette.Text))
										theme.NeutralChip(item.Source)
										if item.AlreadyImport {
											theme.TonalChip(theme.ToneSuccess, "Imported")
										}
									})
									theme.Small.Apply(ui.Text(item.SourcePath)).
										Style(style.TextColor(style.Palette.TextMuted), style.Font("monospace"), style.SingleLine(true))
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
	ss := &p.Settings

	ui.Watch(func() uint64 {
		return st.Track(state.DomainData)
	}, func(_, _ uint64) {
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

	globalInstSig := prefStringSignal(st, func() string { return st.Preferences.GlobalInstructions })

	setBox("inst-editor-card").Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
			theme.BodyStrong.Apply(ui.Text("Global Instructions (AGENTS.md / CLAUDE.md)")).Style(style.TextColor(style.Palette.Text))
			setPrimaryButton("inst-save", "checkmark", "Save", func() {
				st.Preferences.GlobalInstructions = globalInstSig.Peek()
				persistPrefs(st)
				st.PushToast(state.ToastSuccess, "Instructions saved", "Loaded before first message in every thread")
			})
		})
		ui.TextArea(globalInstSig).
			Placeholder("Write global workspace instructions...").
			OnChange(func() { st.Preferences.GlobalInstructions = globalInstSig.Peek() }).
			Key("inst-body").
			Style(style.Width(style.Fill), style.Height(150))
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
			ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.NoShrink(true)).Children(func() {
				theme.Segmented(ss.CaptainPromptMode, "Preview", "Edit").
					Key("inst-captain-mode").
					Label("Captain prompt view mode")
				setButton("inst-captain-reset", "arrow.counterclockwise", "Reset to default", false, func() {
					st.Preferences.CaptainPrompt = ""
					ss.CaptainPromptDraft.Set(protocol.DefaultCaptainRolePrompt)
					persistPrefs(st)
					st.PushToast(state.ToastInfo, "Captain prompt reset", "Restored built-in Captain orchestration prompt")
				}).Label("Reset Captain prompt to default")
				setAction("inst-captain-save", theme.ButtonSecondary, "checkmark", "Save", func() {
					trimmed := strings.TrimSpace(ss.CaptainPromptDraft.Peek())
					if trimmed == "" || trimmed == strings.TrimSpace(protocol.DefaultCaptainRolePrompt) {
						st.Preferences.CaptainPrompt = ""
						ss.CaptainPromptDraft.Set(protocol.DefaultCaptainRolePrompt)
					} else {
						st.Preferences.CaptainPrompt = trimmed
					}
					persistPrefs(st)
					st.PushToast(state.ToastSuccess, "Captain prompt saved", "Applied to Captain threads")
				}).Label("Save Captain prompt")
			})
		})
		const captainEmptyNote = "_No custom Captain prompt set. Leave blank to restore the built-in Captain orchestration prompt._"
		ui.Show(func() bool { return ss.CaptainPromptMode.Get() == 0 }, func() {
			renderPromptPreviewBox("inst-captain-preview-box", "inst-captain-preview-md", ss.CaptainPromptDraft.Get, captainEmptyNote)
		}, func() {
			ui.TextArea(ss.CaptainPromptDraft).
				Placeholder("Captain orchestration prompt...").
				Key("inst-captain-body").
				Label("Captain prompt").
				Style(style.Width(style.Fill), style.Height(180))
			theme.Divider()
			setFieldLabel("Live Preview")
			renderPromptPreviewBox("inst-captain-live-preview-box", "inst-captain-live-preview-md", ss.CaptainPromptDraft.Get, captainEmptyNote)
		})
	})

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
			ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.NoShrink(true)).Children(func() {
				theme.Segmented(ss.CrewPromptMode, "Preview", "Edit").
					Key("inst-crew-mode").
					Label("Crew prompt view mode")
				setButton("inst-crew-reset", "arrow.counterclockwise", "Reset to default", false, func() {
					st.Preferences.CrewPrompt = ""
					ss.CrewPromptDraft.Set(protocol.DefaultCrewRolePrompt)
					persistPrefs(st)
					st.PushToast(state.ToastInfo, "Crew prompt reset", "Restored built-in Crew worker prompt")
				}).Label("Reset Crew prompt to default")
				setAction("inst-crew-save", theme.ButtonSecondary, "checkmark", "Save", func() {
					trimmed := strings.TrimSpace(ss.CrewPromptDraft.Peek())
					if trimmed == "" || trimmed == strings.TrimSpace(protocol.DefaultCrewRolePrompt) {
						st.Preferences.CrewPrompt = ""
						ss.CrewPromptDraft.Set(protocol.DefaultCrewRolePrompt)
					} else {
						st.Preferences.CrewPrompt = trimmed
					}
					persistPrefs(st)
					st.PushToast(state.ToastSuccess, "Crew prompt saved", "Applied to Crew threads")
				}).Label("Save Crew prompt")
			})
		})
		const crewEmptyNote = "_No custom Crew prompt set. Leave blank to restore the built-in Crew worker prompt._"
		ui.Show(func() bool { return ss.CrewPromptMode.Get() == 0 }, func() {
			renderPromptPreviewBox("inst-crew-preview-box", "inst-crew-preview-md", ss.CrewPromptDraft.Get, crewEmptyNote)
		}, func() {
			ui.TextArea(ss.CrewPromptDraft).
				Placeholder("Crew worker prompt...").
				Key("inst-crew-body").
				Label("Crew prompt").
				Style(style.Width(style.Fill), style.Height(140))
			theme.Divider()
			setFieldLabel("Live Preview")
			renderPromptPreviewBox("inst-crew-live-preview-box", "inst-crew-live-preview-md", ss.CrewPromptDraft.Get, crewEmptyNote)
		})
	})
}

func (p *Pages) renderSettingsThreads(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	ss := &p.Settings
	ui.Watch(func() uint64 {
		return st.Track(state.DomainData)
	}, func(_, _ uint64) {
		if !ss.ArchiveIdleLoaded {
			ss.ArchiveIdleLoaded = true
			if days, ok := st.Preferences.CompactAtOverrides["archive_idle_days"]; ok && days > 0 {
				ss.ArchiveIdleDays.Set(strconv.FormatInt(days, 10))
			}
		}
	})
	titlePromptSig := prefStringSignal(st, func() string { return st.Preferences.TitlePrompt })

	setGroupTitle("Thread behavior", nil)
	setCard("set-threads-card", func() {
		settingRowItem("th-title-prompt", "Title generation instructions", "Custom prompt guidance used when auto-naming local threads.", "title generation prompt", q, pal, func() {
			setField(titlePromptSig).
				Placeholder("Concise 3-5 word imperative title").
				OnChange(func() { st.Preferences.TitlePrompt = titlePromptSig.Peek() }).
				Key("set-th-title-prompt").
				Style(style.Width(260))
		})
		settingRowItem("th-idle-arch", "Archive idle threads (days)", "Automatically archive settled threads older than this many days.", "archive idle policy threads", q, pal, func() {
			setField(ss.ArchiveIdleDays).
				Placeholder("30").
				Key("set-th-idle-arch").
				Style(style.Width(90))
		})
		settingRowItem("th-subagents", "Switch to existing thread tab", "Focus an already-open tab instead of duplicating when clicking a thread.", "subagent tab switch thread", q, pal, func() {
			prefSwitch(st, "set-switch-tab", "Switch to existing thread tab", func() bool {
				return st.Preferences.SwitchExistingTab
			}, func(v bool) {
				st.Preferences.SwitchExistingTab = v
			})
		})
	})
	ui.Row().Style(style.Width(style.Fill), style.Justify(style.End)).Children(func() {
		setPrimaryButton("set-th-save", "checkmark", "Save Thread Settings", func() {
			st.Preferences.TitlePrompt = titlePromptSig.Peek()
			if days, err := strconv.ParseInt(strings.TrimSpace(ss.ArchiveIdleDays.Peek()), 10, 64); err == nil && days > 0 {
				if st.Preferences.CompactAtOverrides == nil {
					st.Preferences.CompactAtOverrides = make(map[string]int64)
				}
				st.Preferences.CompactAtOverrides["archive_idle_days"] = days
			}
			persistPrefs(st)
			st.PushToast(state.ToastSuccess, "Saved", "Thread preferences updated")
		})
	})
}

func (p *Pages) renderSettingsGit(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	nameSig := prefStringSignal(st, func() string { return st.Preferences.UserName })
	emailSig := prefStringSignal(st, func() string { return st.Preferences.UserEmail })
	branchSig := prefStringSignal(st, func() string { return st.Preferences.BranchPref })

	setGroupTitle("Commit & branch defaults", nil)
	setCard("set-git-card", func() {
		settingRowItem("git-author", "Commit author name", "Default git author name for commits made from Nova.", "git author commit name", q, pal, func() {
			setField(nameSig).
				Placeholder("Your Name").
				OnChange(func() { st.Preferences.UserName = nameSig.Peek() }).
				Key("set-git-author").
				Style(style.Width(220))
		})
		settingRowItem("git-email", "Commit author email", "Default git author email for commits.", "git email commit", q, pal, func() {
			setField(emailSig).
				Placeholder("you@example.com").
				OnChange(func() { st.Preferences.UserEmail = emailSig.Peek() }).
				Key("set-git-email").
				Style(style.Width(220))
		})
		settingRowItem("git-branch-pref", "Branch prefix", "Prefix prepended to Nova-created worktree branches (e.g. nova/ or feat/).", "git branch prefix", q, pal, func() {
			setField(branchSig).
				Placeholder("glitched-nova/").
				OnChange(func() { st.Preferences.BranchPref = branchSig.Peek() }).
				Key("set-git-branch-pref").
				Style(style.Width(160))
		})
		settingRowItem("git-sign", "Sign commits (GPG / SSH)", "Pass -S when committing from Nova.", "git sign gpg ssh", q, pal, func() {
			prefSwitch(st, "set-git-sign", "Sign commits (GPG / SSH)", func() bool {
				return st.Preferences.GitSign
			}, func(v bool) {
				st.Preferences.GitSign = v
			})
		})
	})
	ui.Row().Style(style.Width(style.Fill), style.Justify(style.End)).Children(func() {
		setPrimaryButton("set-git-save", "checkmark", "Save Git Settings", func() {
			st.Preferences.UserName = nameSig.Peek()
			st.Preferences.UserEmail = emailSig.Peek()
			st.Preferences.BranchPref = branchSig.Peek()
			persistPrefs(st)
			st.PushToast(state.ToastSuccess, "Saved", "Git & PR settings updated")
		})
	})
}

// --- 12. Issue States ---

func (p *Pages) renderSettingsIssueStates(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	ss := &p.Settings
	prefixSig := prefStringSignal(st, func() string { return st.Preferences.IssuePrefix })

	settingRowCard("iss-prefix", "Issue code prefix", "Short uppercase code prefix for local issues (e.g. CAP -> CAP-12).", "issue prefix code kanban", q, pal, func() {
		setField(prefixSig).
			Placeholder("CAP").
			OnChange(func() { st.Preferences.IssuePrefix = prefixSig.Peek() }).
			Key("set-iss-prefix").
			Style(style.Width(110))
		setButton("set-iss-pref-save", "checkmark", "Save", false, func() {
			next := strings.ToUpper(strings.TrimSpace(prefixSig.Peek()))
			st.Preferences.IssuePrefix = next
			prefixSig.Set(next)
			persistPrefs(st)
			st.PushToast(state.ToastSuccess, "Prefix updated", next)
		})
	})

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
						col := stateColor(pal.Get(), stDef)
						setListItem("set-ist-" + sid).
							Children(func() {
								ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
									theme.Dot(col)
									ui.Show(func() bool { return ss.EditingStateID.Get() == sid }, func() {
										setField(ss.EditingStateName).
											Key("ist-edit-in-"+sid).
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
											runRPC(st, func(ctx context.Context) error {
												return st.Backend.Call(ctx, protocol.MethodIssueStateUpsert, updated, &saved)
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
											st.IssueStates[idx-1], st.IssueStates[idx] = st.IssueStates[idx], st.IssueStates[idx-1]
											normalizeIssueStatePositions(st.IssueStates)
											st.Touch(state.DomainData)
											persistIssueStateOrder(st)
										})
									}
									if idx < n-1 {
										setAction("ist-dn-"+sid, theme.ButtonGhost, "", "↓", func() {
											st.IssueStates[idx+1], st.IssueStates[idx] = st.IssueStates[idx], st.IssueStates[idx+1]
											normalizeIssueStatePositions(st.IssueStates)
											st.Touch(state.DomainData)
											persistIssueStateOrder(st)
										})
									}
									if n > 1 {
										delID := sid
										theme.IconButton("xmark", "Delete state", false).
											Key("ist-del-" + delID).
											OnClick(func() {
												runRPC(st, func(ctx context.Context) error {
													return st.Backend.Call(ctx, protocol.MethodIssueStateDelete, protocol.IDParams{ID: delID}, nil)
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
			ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
				setField(ss.NewStateName).
					Placeholder("New state name (e.g. In Review)").
					Key("ist-new-name").
					Style(style.Grow(1))
				theme.Segmented(ss.NewStateCat, "Backlog", "Unstarted", "Started", "Done", "Canceled").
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
					runRPC(st, func(ctx context.Context) error {
						return st.Backend.Call(ctx, protocol.MethodIssueStateUpsert, req, &saved)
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

func persistIssueStateOrder(st *state.AppState) {
	ids := make([]string, 0, len(st.IssueStates))
	for _, s := range st.IssueStates {
		ids = append(ids, s.ID)
	}
	runRPC(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodIssueStateReorder, protocol.IssueStateReorderParams{StateIDs: ids}, nil)
	}, nil)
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
	runRPC(st, func(ctx context.Context) error {
		var err error
		summary, err = st.Backend.GetUsageSummary(ctx, protocol.UsageSummaryParams{})
		return err
	}, func(err error) {
		ss.UsageLoading = false
		ss.UsageFetched = true
		ss.UsageFetchedAt = time.Now()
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
	ss := &p.Settings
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
			return "empty"
		}
		return fmt.Sprintf("%d:%d:%d:%d:%.2f", st.Usage.TotalRuns, st.Usage.TotalTokens, len(st.Usage.ByDay), len(st.Usage.ByModel), st.Usage.EstimatedCostUSD)
	}, func(sig string) {
		if sig == "empty" || st.Usage == nil {
			theme.EmptyState("chart.bar", "No usage recorded yet", "Run a local agent thread or automation to see token consumption, activity trends, and estimated model cost.", func() {
				setButton("usage-empty-refresh", "arrow.clockwise", "Refresh Usage", false, func() {
					fetchUsageSummary(st, ss, true)
				})
			})
			return
		}
		usage := st.Usage

		// Summary KPI cards
		setGroupTitle("Activity", nil)
		ui.Row().Key("usage-kpis").Style(style.Width(style.Fill), style.Gap(theme.Space12)).Children(func() {
			renderUsageKPI("kpi-runs", "Total Runs", fmt.Sprintf("%d", usage.TotalRuns), "Local CLI turns", pal)
			renderUsageKPI("kpi-tokens", "Total Tokens", formatCompactNumber(usage.TotalTokens), fmt.Sprintf("In %s · Out %s", formatCompactNumber(usage.InputTokens), formatCompactNumber(usage.OutputTokens)), pal)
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
			setBox("usage-tokens-chart-card").Children(func() {
				setBoxHeader("Daily Token Consumption", "", func() {
					ui.DynamicOn(ss.SelectedDayIdx.Get, func(idx int) {
						if idx >= 0 && idx < len(days) {
							sel := days[idx]
							theme.NeutralChip(fmt.Sprintf("%s: %s tokens (%s)", nonEmpty(sel.Label, sel.Key), formatCompactNumber(sel.TotalTokens), formatUsageCost(sel.EstimatedCostUSD, sel.Runs, sel.UnpricedRuns)))
						}
					})
				})

				xBand := chart.NewBand(labels...).Padding(0.30, 0.15)
				yLinear := chart.NewLinear(0, maxTokens).Nice(4)
				yLinear.Format = func(v float64) string { return formatCompactNumber(int64(v)) }

				xs := make([]float32, len(days))
				for i := range days {
					xs[i] = xBand.At(i)
				}

				chart.Plot(chart.Axes{
					Left:   yLinear.Ticks(4),
					Bottom: xBand.Ticks(),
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
						Index: ss.SelectedDayIdx,
						Xs:    func() []float32 { return xs },
						Describe: func(i int) string {
							return fmt.Sprintf("%s: %s tokens", labels[i], formatCompactNumber(int64(tokenVals[i])))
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
					Bottom: xBand.Ticks(),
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
			setBox("usage-by-model").Children(func() {
				setBoxHeader("Breakdown by Model", "", nil)
				setRows("usage-by-model-rows", func() {
					for _, bm := range usage.ByModel {
						setListItem("umod-"+bm.Key).Style(style.MinHeight(theme.RowHeight), style.Padding(theme.Space4, 0)).Children(func() {
							theme.Label(theme.BodyStrong, nonEmpty(bm.Label, bm.Key), style.Color{}).
								Style(style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
							ui.Row().Style(style.Gap(theme.Space16), style.Align(style.Center), style.NoShrink(true)).Children(func() {
								usageCell(fmt.Sprintf("%d runs", bm.Runs), func() style.Color { return pal.Get().TextMuted }, 72)
								usageCell(formatCompactNumber(bm.TotalTokens)+" tok", func() style.Color { return pal.Get().TextSecondary }, 88)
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
	theme.CardSurface(ui.Column().Key(key), theme.Palette{}).
		Style(
			style.Grow(1),
			style.Basis(0),
			style.Padding(theme.Space16),
			style.Gap(theme.Space4),
		).
		Children(func() {
			theme.Caption.Apply(ui.Text(title)).Style(style.TextColor(style.Palette.TextMuted))
			theme.Tabular(theme.Label(theme.Heading, value, style.Color{})).Style(style.SingleLine(true))
			theme.Small.Apply(ui.Text(sub)).Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
		})
}
