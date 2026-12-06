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
	Scroll ui.ScrollState

	// Appearance / Custom theme editor & Background
	CustomThemeOpen         bool
	CustomThemeName         string
	CustomThemeAccent       string
	CustomThemeBackground   string
	CustomThemeSurface      string
	CustomThemeAccentCol    ui.Color
	CustomThemeBgCol        ui.Color
	CustomThemeSurfaceCol   ui.Color
	customSyncedAccentHex   string
	customSyncedBgHex       string
	customSyncedSurfaceHex  string
	CustomThemeMode         int // 0=Light, 1=Dark
	BackgroundOpacityDraft  float64
	BackgroundOpacityLoaded bool

	// Instructions / Captain & Crew prompt overrides
	CaptainPromptDraft  string
	CrewPromptDraft     string
	CaptainPromptLoaded bool
	CrewPromptLoaded    bool
	CaptainPromptMode   int // 0=Preview (default), 1=Edit
	CrewPromptMode      int // 0=Preview (default), 1=Edit

	// Permissions cache (populated lazily or via Refresh to avoid OS calls per frame)
	PermChecked  bool
	PermStatuses map[permissionflow.Permission]permissionflow.Status

	// External editor detection cache, refreshed every editorRecheck.
	editorSnap editorSnapshot

	// Shortcuts
	ShortcutSearch  string
	RebindingAction string
	RebindDraftKeys string

	// Providers & Models
	CompactThresholdStr string
	ProbingProviders    bool

	// Projects & Worktrees
	SelectedProjectID string
	// RemovedProjectID remembers a selection dropped because its project left
	// the list, and FallbackProjectID the project auto-selected in its place.
	// If the removed project comes back (failed removal or Undo) while the
	// fallback is still selected, Settings selects it again.
	RemovedProjectID  string
	FallbackProjectID string
	NewProjectMode    int // 0=Enter path, 1=Clone Git URL
	NewProjectPath    string
	NewProjectName    string
	CloneRepoURL      string
	CloneTargetDir    string
	CloneBusy         bool
	SetupInstallDraft string
	SetupRunDraft     string
	SetupLoadedProjID string
	EnvVars           map[string][]protocol.EnvVar
	EnvVarsFetched    map[string]bool
	EnvVarsLoading    map[string]bool
	NewEnvKey         string
	NewEnvVal         string
	NewEnvSecret      bool
	Worktrees         []protocol.Worktree
	WorktreesFetched  bool
	WorktreesLoading  bool
	WorktreesProject  string

	// Session Import
	ImportCandidates []protocol.ImportCandidate
	ImportSelected   map[string]bool
	ImportScanned    bool
	ImportScanning   bool
	ImportRunning    bool
	ImportProgress   float64
	ImportSummary    *protocol.ImportResult

	// Agent / Threads policy
	ArchiveIdleDays   string
	ArchiveIdleLoaded bool

	// Issue States editor
	NewStateName     string
	NewStateCat      int // 0..4
	NewStateHex      string
	EditingStateID   string
	EditingStateName string

	// Usage charts selection state
	SelectedDayIdx int
	UsageFetched   bool
	UsageLoading   bool
	UsageFetchedAt time.Time

	// Machines & Sandboxes ("devices")
	HubsFetched             bool
	ShowConnectHub          bool
	ConnectHubMode          int // 0=Pair with code (default), 1=URL + Token
	HubDraftAddress         string
	HubDraftPairingCode     string
	HubDraftToken           string
	HubDraftTokenHeader     string
	HubDraftName            string
	HubActionBusy           bool
	HubStatusMessage        string
	HubStatusIsError        bool
	PeerJoinBusy            bool
	DevicesFetched          bool
	DevicesLoading          bool
	TailscalePeers          []protocol.TailscalePeer
	TailscaleSelfDNS        string
	TailscaleWarning        string
	TailscaleScanning       bool
	TailscaleScanned        bool
	TailscaleShowAll        bool
	TailscaleTotalOnline    int
	TailscaleNovaCount      int
	TailscalePairingCount   int
	TailscalePairTargetID   string
	TailscalePairCodeDraft  string
	TailscalePairingBusyID  string
	ShowAddMachine          bool
	AddMachineMode          int // 0=SSH, 1=Direct / Tailscale
	MachineDraftName        string
	MachineDraftSSHTarget   string
	MachineDraftSSHPort     string
	MachineDraftRemotePort  string
	MachineDraftAddress     string
	MachineDraftToken       string
	MachineDraftPairCode    string
	HostBusyID              string
	HostTestResults         map[string]protocol.HostTestResult
	ExpandedSandboxProvider protocol.SandboxProviderID
	SandboxDrafts           map[protocol.SandboxProviderID]*sandboxCredDraft
	SandboxCredBusy         protocol.SandboxProviderID
	ShowNewSandbox          bool
	ShowStoppedSandboxes    bool
	NewSandboxProviderIdx   int
	NewSandboxName          string
	NewSandboxSizeIdx       int // 0=small, 1=default, 2=large, 3=xlarge
	NewSandboxImage         string
	NewSandboxSnapshot      string
	NewSandboxRepoURL       string
	SandboxCreating         bool
	SandboxBusyID           string
	SnapshotTargetSandboxID string
	SnapshotDraftName       string
}

func newSettingsPageState() settingsPageState {
	return settingsPageState{
		CustomThemeName:        "My Local Theme",
		CustomThemeAccent:      "#8b7cf6",
		CustomThemeBackground:  "#111917",
		CustomThemeSurface:     "#18221F",
		CustomThemeAccentCol:   ui.Hex("#8b7cf6"),
		CustomThemeBgCol:       ui.Hex("#111917"),
		CustomThemeSurfaceCol:  ui.Hex("#18221F"),
		customSyncedAccentHex:  "#8b7cf6",
		customSyncedBgHex:      "#111917",
		customSyncedSurfaceHex: "#18221F",
		CustomThemeMode:        1,
		BackgroundOpacityDraft: 0.35,
		CompactThresholdStr:    "120000",
		ArchiveIdleDays:        "30",
		NewStateHex:            "#6366F1",
		SelectedDayIdx:         -1,
		PermStatuses:           make(map[permissionflow.Permission]permissionflow.Status),
		EnvVars:                make(map[string][]protocol.EnvVar),
		EnvVarsFetched:         make(map[string]bool),
		EnvVarsLoading:         make(map[string]bool),
		ImportSelected:         make(map[string]bool),
		HostTestResults:        make(map[string]protocol.HostTestResult),
		SandboxDrafts:          make(map[protocol.SandboxProviderID]*sandboxCredDraft),
		NewSandboxSizeIdx:      1,
	}
}

// RenderSettings renders the active local Settings section selected in
// SettingsSidebar, honoring st.Sidebar.SettingsSearch highlight/filter.
func (p *Pages) RenderSettings(c *ui.Context, st *state.AppState, section string) ui.Element {
	p.ensureMarkdownLinks(c, st)
	pal := theme.Current(c)
	ss := &p.Settings
	if section == "" {
		section = st.Sidebar.ActiveSettingsSection
	}
	if section == "" {
		section = "general"
	}
	searchQuery := strings.TrimSpace(st.Sidebar.SettingsSearch)

	root := pageShell(c, "page-settings-"+section)
	root.Children(func() {
		ui.Scroll(c.Key("settings-scroll-"+section)).
			TrackScroll(&ss.Scroll).
			Grow(1).
			FillWidth().
			Padding(theme.Space32, theme.Space24, 48, theme.Space24).
			Children(func() {
				ui.Column(c.Key("settings-center-wrap")).
					FillWidth().
					AlignItems(ui.Center).
					Children(func() {
						ui.Column(c.Key("settings-container")).
							FillWidth().
							MaxWidth(768).
							Gap(theme.Space12).
							Children(func() {
								ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(theme.Space12).Padding(0, theme.Space4, theme.Space8, theme.Space4).Children(func() {
									ui.Column(c).Gap(theme.Space4).Grow(1).Shrink(1).MinWidth(0).Children(func() {
										theme.Label(c, theme.Heading, state.SettingsSectionTitle(section), ui.Color{})
										theme.Label(c, theme.Body, settingsSectionSubtitle(section), pal.TextSecondary)
									})
									if searchQuery != "" {
										theme.Chip(c, theme.ChipSpec{Kind: theme.ChipTonal, Tone: theme.ToneAccent, Icon: "magnifyingglass", Label: "Filtering: " + searchQuery})
									}
								})

								switch section {
								case "appearance":
									p.renderSettingsAppearance(c, st, searchQuery)
								case "profile":
									p.renderSettingsProfile(c, st, searchQuery)
								case "notifications":
									p.renderSettingsNotifications(c, st, searchQuery)
								case "shortcuts":
									p.renderSettingsShortcuts(c, st, searchQuery)
								case "models":
									p.renderSettingsProvidersModels(c, st, searchQuery)
								case "projects":
									p.renderSettingsProjectsWorktrees(c, st, searchQuery)
								case "mcp", "skills":
									renderSettingsMovedToDriveCard(c, st, section)
								case "devices":
									p.renderSettingsMachinesAndSandboxes(c, st, searchQuery)
								case "import":
									p.renderSettingsImport(c, st, searchQuery)
								case "instructions":
									p.renderSettingsInstructions(c, st, searchQuery)
								case "threads":
									p.renderSettingsThreads(c, st, searchQuery)
								case "git":
									p.renderSettingsGit(c, st, searchQuery)
								case "issue-states":
									p.renderSettingsIssueStates(c, st, searchQuery)
								case "usage":
									p.renderSettingsUsage(c, st, searchQuery)
								default:
									p.renderSettingsGeneral(c, st, searchQuery)
								}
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
func settingRowItem(c *ui.Context, key, title, desc, keywords, searchQuery string, control func()) {
	pal := theme.Current(c)
	matched := searchQuery != "" && matchesQuery(searchQuery, title, desc, keywords)

	row := ui.Row(c.Key("set-row-"+key)).
		FillWidth().
		MinHeight(56).
		Padding(theme.Space12, theme.Space16).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(theme.Space24)
	if matched {
		row.Background(pal.Accent.Alpha(0.07))
	}
	row.Children(func() {
		ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(theme.Space2).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(theme.Space6).Children(func() {
				theme.Label(c, theme.BodyStrong, title, ui.Color{})
				if matched {
					theme.TonalChip(c, theme.ToneAccent, "Match")
				}
			})
			if desc != "" {
				theme.Label(c, theme.Small, desc, pal.TextSecondary).MaxWidth(settingsDescWidth)
			}
		})
		if control != nil {
			ui.Row(c).AlignItems(ui.Center).Gap(theme.Space8).Shrink(0).Children(control)
		}
	})
}

func settingRowCard(c *ui.Context, key, title, desc, keywords, searchQuery string, control func()) {
	setCard(c, "set-card-"+key, func() {
		settingRowItem(c, key, title, desc, keywords, searchQuery, control)
	})
}

func persistPrefs(st *state.AppState) {
	st.ApplyPreferences(st.Preferences)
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
	var res *protocol.ProviderCheckUpdatesResult
	runRPC(st, func(ctx context.Context) error {
		var err error
		res, err = st.Backend.CheckCLIUpdates(ctx, protocol.ProviderCheckUpdatesParams{Force: true})
		return err
	}, func(err error) {
		st.CLIUpdatesLoading = false
		if err != nil {
			st.PushToast(state.ToastError, "CLI update check failed", err.Error())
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
func (p *Pages) renderExternalEditorSetting(c *ui.Context, st *state.AppState, q string) {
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

	desc := "Editor used when opening local files or folders from Nova."
	switch {
	case snap.err != nil:
		desc = "No supported editor found. Install VS Code, Zed, Cursor or Windsurf."
	case pref != "" && snap.effective.Auto:
		desc = fmt.Sprintf("%s is not installed; using %s.", pref, snap.effective.Editor.Name)
	}

	settingRowItem(c, "gen-ext-editor", "External editor", desc, "vscode code cursor zed windsurf editor", q, func() {
		if ui.Select(c.Key("set-ext-editor"), &cur, options).Width(150).Height(28).Changed() {
			if cur == autoLabel {
				st.Preferences.ExternalEditor = ""
			} else {
				st.Preferences.ExternalEditor = cur
			}
			persistPrefs(st)
		}
	})
}

func (p *Pages) renderSettingsGeneral(c *ui.Context, st *state.AppState, q string) {
	setGroupTitle(c, "Workspace & navigation", nil)
	setCard(c, "set-gen-nav-card", func() {
		layoutIdx := 0
		if st.Sidebar.Mode == state.SidebarSplit {
			layoutIdx = 1
		}
		settingRowItem(c, "gen-sidebar-layout", "Sidebar layout", "Switch between unified Hybrid threads list or Split Threads / Captains tabs.", "sidebar hybrid split captains", q, func() {
			if theme.Segmented(c.Key("set-sb-layout"), &layoutIdx, "Hybrid", "Split").Changed() {
				if layoutIdx == 1 {
					st.Preferences.SidebarLayout = string(state.SidebarSplit)
				} else {
					st.Preferences.SidebarLayout = string(state.SidebarHybrid)
				}
				persistPrefs(st)
			}
		})

		navIdx := 0
		if st.Sidebar.NavPosition == state.NavTop {
			navIdx = 1
		}
		settingRowItem(c, "gen-pages-pos", "Sidebar pages navigation", "Place primary pages in the compact bottom icon bar or at the top of the sidebar.", "pages top bottom icon bar nav", q, func() {
			if theme.Segmented(c.Key("set-pages-pos"), &navIdx, "Bottom Bar", "Top List").Changed() {
				st.Preferences.PagesAtTop = navIdx == 1
				persistPrefs(st)
			}
		})

		p.renderExternalEditorSetting(c, st, q)
	})

	setGroupTitle(c, "Composer & runtime", nil)
	setCard(c, "set-gen-run-card", func() {
		submitIdx := 0
		if st.Preferences.SubmitBehavior == "cmd_enter" {
			submitIdx = 1
		}
		settingRowItem(c, "gen-submit", "Composer submit shortcut", "Choose whether Enter or ⌘+Enter sends a prompt.", "enter cmd+enter submit composer", q, func() {
			if theme.Segmented(c.Key("set-submit-mode"), &submitIdx, "Enter", "⌘+Enter").Changed() {
				if submitIdx == 1 {
					st.Preferences.SubmitBehavior = "cmd_enter"
				} else {
					st.Preferences.SubmitBehavior = "enter"
				}
				persistPrefs(st)
			}
		})

		settingRowItem(c, "gen-keep-awake", "Keep awake while running", "Prevent macOS sleep while an agent run or automation is actively executing.", "sleep awake caffeinate running", q, func() {
			if ui.Switch(c.Key("set-keep-awake"), &st.Preferences.KeepAwake).Changed() {
				persistPrefs(st)
			}
		})

		settingRowItem(
			c,
			"gen-compact-before-expire",
			"Compact before cache expires",
			"Compact idle threads over 200k tokens automatically before their 1-hour prompt cache expires (Claude Code, and Gemini models on Antigravity).",
			"compact cache expire idle 200k claude gemini antigravity",
			q,
			func() {
				compactPtr := ensureBoolPref(&st.Preferences.CompactBeforeExpire, true)
				if ui.Switch(c.Key("set-compact-before-expire"), compactPtr).Label("Toggle Compact before cache expires").Changed() {
					persistPrefs(st)
				}
			},
		)

		settingRowItem(
			c,
			"gen-prompt-suggestions",
			"Suggest next prompt",
			"Predict a follow-up message in the empty composer after a thread or Captain finishes a turn. Press Tab to fill, Esc to dismiss.",
			"prompt suggestion predict tab ghost autocomplete captain",
			q,
			func() {
				sugPtr := ensureBoolPref(&st.Preferences.PromptSuggestions, true)
				if ui.Switch(c.Key("set-prompt-suggestions"), sugPtr).Label("Toggle Suggest next prompt").Changed() {
					persistPrefs(st)
				}
			},
		)

		settingRowItem(
			c,
			"gen-floating-browser",
			"Auto-show floating browser",
			"While an agent uses the browser and its pane is closed or hidden, show the page in a floating browser over the thread, with buttons to dock it back to a pane or close it.",
			"browser floating popover picture agent preview pane dock",
			q,
			func() {
				floatPtr := ensureBoolPref(&st.Preferences.AutoShowFloatingBrowser, true)
				if ui.Switch(c.Key("set-floating-browser"), floatPtr).Label("Toggle Auto-show floating browser").Changed() {
					persistPrefs(st)
				}
			},
		)

		settingRowItem(
			c,
			"gen-auto-resume-limit",
			"Resume after usage limit resets",
			"When a run stops because a Claude or Codex subscription limit was reached, send \"continue\" to that thread once the limit resets. Skipped if you have sent anything since. Only while the hub keeps running: a restart drops pending resumes. Off by default.",
			"usage limit rate limit resume continue retry reset subscription",
			q,
			func() {
				resumePtr := ensureBoolPref(&st.Preferences.AutoResumeAfterLimit, false)
				if ui.Switch(c.Key("set-auto-resume-limit"), resumePtr).Label("Toggle Resume after usage limit resets").Changed() {
					persistPrefs(st)
				}
			},
		)

		settingRowItem(
			c,
			"gen-cli-updates",
			"Check for CLI updates",
			"Check connected servers periodically for newer Anthropic, OpenAI, and Google CLI releases.",
			"cli updates version check claude codex antigravity",
			q,
			func() {
				checkPtr := ensureBoolPref(&st.Preferences.CheckCLIUpdates, true)
				if ui.Switch(c.Key("set-check-cli-updates"), checkPtr).Label("Toggle Check for CLI updates").Changed() {
					persistPrefs(st)
				}
				checkLbl := "Check now"
				if st.CLIUpdatesLoading {
					checkLbl = "Checking…"
				}
				btn := setButton(c, "set-cli-check-now", "arrow.clockwise", checkLbl, false, func() {
					checkCLIUpdatesNow(st)
				}).Label("Check now")
				if st.CLIUpdatesLoading {
					btn.Disabled(true)
				}
			},
		)

		settingRowItem(c, "gen-worktree-dir", "Worktree folder", "Local base directory for Nova-managed git worktrees.", "worktree folder path git", q, func() {
			setField(c.Key("set-worktree-folder"), &st.Preferences.WorktreeFolder).Width(220).Placeholder("~/.glitched-nova/worktrees")
			setButton(c, "set-wt-save", "checkmark", "Save", false, func() {
				persistPrefs(st)
				st.PushToast(state.ToastSuccess, "Saved", "Worktree folder updated")
			})
		})

		settingRowItem(
			c,
			"gen-use-rift-worktrees",
			"Use Rift for worktrees",
			"Create isolated copy-on-write workspaces with anomalyco/rift (APFS/btrfs/reflinks) instead of git worktree add. Requires the rift CLI (npm install -g rift-snapshot).",
			"rift worktree copy-on-write snapshot workspace clonefile",
			q,
			func() {
				if st.DaemonInfo != nil {
					if st.DaemonInfo.RiftAvailable {
						theme.TonalChip(c, theme.ToneSuccess, "rift installed")
					} else {
						theme.NeutralChip(c, "rift not found")
					}
				}
				if ui.Switch(c.Key("set-use-rift-worktrees"), &st.Preferences.UseRiftWorktrees).Label("Toggle Use Rift for worktrees").Changed() {
					persistPrefs(st)
				}
			},
		)
	})
}

// --- 2. Appearance ---

func syncColorDraft(hexStr *string, syncedHex *string, col *ui.Color, fallback ui.Color) {
	if *col == (ui.Color{}) {
		*col = parseColorOr(*hexStr, fallback)
	}
	if *hexStr != *syncedHex {
		if parsed, ok := theme.ParseHex(*hexStr); ok {
			*col = parsed
		}
		*syncedHex = *hexStr
	}
}

func (p *Pages) renderSettingsAppearance(c *ui.Context, st *state.AppState, q string) {
	pal := theme.Current(c)
	ss := &p.Settings

	syncColorDraft(&ss.CustomThemeAccent, &ss.customSyncedAccentHex, &ss.CustomThemeAccentCol, pal.Accent)
	syncColorDraft(&ss.CustomThemeBackground, &ss.customSyncedBgHex, &ss.CustomThemeBgCol, pal.Canvas)
	syncColorDraft(&ss.CustomThemeSurface, &ss.customSyncedSurfaceHex, &ss.CustomThemeSurfaceCol, pal.Surface)

	activePresetID := st.ActiveThemePresetID()

	var resetAction func()
	if st.HasCustomThemeColors() {
		resetAction = func() {
			setButton(c, "app-reset-theme-bg", "arrow.counterclockwise", "Reset to default", false, func() {
				st.ClearCustomThemeColors()
				st.Preferences.ActiveThemeID = theme.DefaultThemePresetID
				st.Accent = theme.DefaultAccentName
				st.AccentColor = theme.AccentByName(theme.DefaultAccentName)
				ss.CustomThemeOpen = false
				persistPrefs(st)
				st.PushToast(state.ToastInfo, "Theme reset", "Restored default background and surface colors")
			})
		}
	}

	// Coordinated Themes preset gallery with implicit Glitched default and folded Custom card
	setGroupTitle(c, "Themes", resetAction)
	ui.Column(c.Key("set-themes-card")).FillWidth().Gap(theme.Space12).Children(func() {
		theme.Label(c, theme.Small, "Choose a coordinated canvas, surface, and accent palette, or create a custom theme.", pal.TextSecondary).
			Padding(0, theme.Space4)

		ui.Row(c.Key("set-themes-grid")).FillWidth().Wrap().Gap(theme.Space12).AlignItems(ui.Stretch).Children(func() {
			for _, tp := range theme.BuiltInPresets {
				preset := tp
				isActive := strings.EqualFold(activePresetID, preset.ID)
				bgCol := parseColorOr(preset.BgHex, pal.Panel)
				surfCol := parseColorOr(preset.SurfaceHex, pal.Surface)
				accCol := parseColorOr(preset.AccentHex, pal.Accent)
				hexPreview := preset.BgHex + " · " + preset.AccentHex
				renderSettingsThemeCard(c, preset.ID, preset.Name, preset.Tagline, hexPreview, preset.Appearance, bgCol, surfCol, accCol, isActive, func() {
					ss.CustomThemeOpen = false
					applyThemePreset(st, preset)
				})
			}

			// Folded Custom theme option card directly inside the Themes grid
			isCustomActive := strings.HasPrefix(strings.ToLower(activePresetID), "custom-") || ss.CustomThemeOpen
			customModeBadge := "dark"
			if ss.CustomThemeMode == 0 {
				customModeBadge = "light"
			}
			customHexPreview := nonEmpty(strings.TrimSpace(ss.CustomThemeBackground), "#111917") + " · " + nonEmpty(strings.TrimSpace(ss.CustomThemeAccent), "#8b7cf6")
			renderSettingsThemeCard(
				c,
				"custom",
				"Custom",
				"Pick your own accent, background, and surface colors.",
				customHexPreview,
				customModeBadge,
				parseColorOr(ss.CustomThemeBackground, pal.Canvas),
				parseColorOr(ss.CustomThemeSurface, pal.Surface),
				parseColorOr(ss.CustomThemeAccent, pal.Accent),
				isCustomActive,
				func() {
					ss.CustomThemeOpen = !ss.CustomThemeOpen
				},
			)
		})

		// Inline custom theme editor with native color wells.
		if ss.CustomThemeOpen {
			setBox(c, "app-custom-theme-inline").
				Children(func() {
					ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(theme.Space8).Children(func() {
						theme.Label(c, theme.BodyStrong, "Custom Theme", ui.Color{})
						ui.Row(c).AlignItems(ui.Center).Gap(theme.Space8).Children(func() {
							theme.Segmented(c.Key("ct-mode"), &ss.CustomThemeMode, "Light", "Dark").Label("Custom theme appearance")
							setPrimaryButton(c, "ct-apply", "checkmark", "Apply & Save", func() {
								appMode := "light"
								if ss.CustomThemeMode == 1 {
									appMode = "dark"
								}
								accentHex := nonEmpty(strings.TrimSpace(ss.CustomThemeAccent), "#8b7cf6")
								bgHex := strings.TrimSpace(ss.CustomThemeBackground)
								surfaceHex := strings.TrimSpace(ss.CustomThemeSurface)
								name := nonEmpty(strings.TrimSpace(ss.CustomThemeName), "Custom Theme")
								preset := theme.Preset{
									ID:         "custom-" + strings.ToLower(strings.ReplaceAll(nonEmpty(strings.TrimSpace(ss.CustomThemeName), "theme"), " ", "-")),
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

					setField(c.Key("ct-name"), &ss.CustomThemeName).
						FillWidth().
						Placeholder("Theme name").
						Label("Custom theme name")

					ui.Row(c).FillWidth().Gap(theme.Space12).AlignItems(ui.Center).Children(func() {
						ui.Column(c).Grow(1).Gap(theme.Space4).Children(func() {
							setFieldLabel(c, "Accent")
							ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(theme.Space6).Children(func() {
								if ui.ColorWell(c.Key("ct-accent-well"), &ss.CustomThemeAccentCol).Label("Accent color").Changed() {
									ss.CustomThemeAccent = theme.FormatHex(ss.CustomThemeAccentCol)
									ss.customSyncedAccentHex = ss.CustomThemeAccent
								}
								if setMonoField(c.Key("ct-accent"), &ss.CustomThemeAccent).
									Grow(1).
									Placeholder("#8b7cf6").
									Label("Accent hex").
									Changed() {
									if parsed, ok := theme.ParseHex(ss.CustomThemeAccent); ok {
										ss.CustomThemeAccentCol = parsed
									}
									ss.customSyncedAccentHex = ss.CustomThemeAccent
								}
							})
						})

						ui.Column(c).Grow(1).Gap(theme.Space4).Children(func() {
							setFieldLabel(c, "Background")
							ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(theme.Space6).Children(func() {
								if ui.ColorWell(c.Key("ct-bg-well"), &ss.CustomThemeBgCol).Label("Background color").Changed() {
									ss.CustomThemeBackground = theme.FormatHex(ss.CustomThemeBgCol)
									ss.customSyncedBgHex = ss.CustomThemeBackground
								}
								if setMonoField(c.Key("ct-bg"), &ss.CustomThemeBackground).
									Grow(1).
									Placeholder("#111917").
									Label("Background hex").
									Changed() {
									if parsed, ok := theme.ParseHex(ss.CustomThemeBackground); ok {
										ss.CustomThemeBgCol = parsed
									}
									ss.customSyncedBgHex = ss.CustomThemeBackground
								}
							})
						})

						ui.Column(c).Grow(1).Gap(theme.Space4).Children(func() {
							setFieldLabel(c, "Surface")
							ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(theme.Space6).Children(func() {
								if ui.ColorWell(c.Key("ct-surface-well"), &ss.CustomThemeSurfaceCol).Label("Surface color").Changed() {
									ss.CustomThemeSurface = theme.FormatHex(ss.CustomThemeSurfaceCol)
									ss.customSyncedSurfaceHex = ss.CustomThemeSurface
								}
								if setMonoField(c.Key("ct-surface"), &ss.CustomThemeSurface).
									Grow(1).
									Placeholder("#18221F").
									Label("Surface hex").
									Changed() {
									if parsed, ok := theme.ParseHex(ss.CustomThemeSurface); ok {
										ss.CustomThemeSurfaceCol = parsed
									}
									ss.customSyncedSurfaceHex = ss.CustomThemeSurface
								}
							})
						})
					})
				})
		}
	})

	setGroupTitle(c, "Appearance & typography", nil)
	setCard(c, "set-app-card", func() {
		modeIdx := 0
		switch st.ThemeMode {
		case "light":
			modeIdx = 1
		case "dark":
			modeIdx = 2
		}
		settingRowItem(c, "app-mode", "Appearance mode", "Follow macOS System appearance or lock Light or Dark mode.", "light dark system theme mode", q, func() {
			if theme.Segmented(c.Key("set-theme-mode"), &modeIdx, "System", "Light", "Dark").Changed() {
				modes := []string{"system", "light", "dark"}
				st.SetThemeMode(modes[modeIdx])
				persistPrefs(st)
			}
		})

		fontSizes := []string{"11", "12", "13", "14", "15", "16", "18"}
		curSize := fmt.Sprintf("%.0f", max(st.Preferences.CodeFontSize, 13))
		settingRowItem(c, "app-code-font", "Code font size", "Monospace size in DIPs for code editors, diffs, and terminal views.", "font monospace code size", q, func() {
			if ui.Select(c.Key("set-code-font"), &curSize, fontSizes).Width(90).Height(28).Changed() {
				if v, err := strconv.ParseFloat(curSize, 32); err == nil {
					st.Preferences.CodeFontSize = float32(v)
					persistPrefs(st)
				}
			}
		})

		diffIdx := 0
		if st.Preferences.DiffLayout == "unified" {
			diffIdx = 1
		}
		settingRowItem(c, "app-diff-layout", "Default diff view", "Display PR and turn diffs side-by-side (Split) or inline (Unified).", "diff split unified layout", q, func() {
			if theme.Segmented(c.Key("set-diff-layout"), &diffIdx, "Split", "Unified").Changed() {
				if diffIdx == 1 {
					st.Preferences.DiffLayout = "unified"
				} else {
					st.Preferences.DiffLayout = "split"
				}
				persistPrefs(st)
			}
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
		activeBg := st.ActiveBackgroundMode()
		bgIdx := 0
		for i, m := range bgModes {
			if m == activeBg {
				bgIdx = i
				break
			}
		}
		bgMatched := q != "" && matchesQuery(q, "Background", "wind color aurora dot grid starfield image wallpaper opacity canvas", "background effect")
		bgBlock := ui.Column(c.Key("set-row-app-bg")).
			FillWidth().
			Padding(theme.Space12, theme.Space16).
			Gap(theme.Space12)
		if bgMatched {
			bgBlock.Background(pal.Accent.Alpha(0.07))
		}
		bgBlock.Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(theme.Space12).Wrap().Children(func() {
				ui.Column(c).Grow(1).Shrink(1).Basis(240).Gap(theme.Space2).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(theme.Space6).Children(func() {
						theme.Label(c, theme.BodyStrong, "Background", ui.Color{})
						if bgMatched {
							theme.TonalChip(c, theme.ToneAccent, "Match")
						}
					})
					theme.Label(c, theme.Small, "Choose a live canvas effect, solid theme color, or custom wallpaper behind Home and Chat.", pal.TextSecondary).
						MaxWidth(settingsDescWidth)
				})
				if theme.Segmented(c.Key("set-bg-mode"), &bgIdx, "Wind", "Color", "Aurora", "Dot Grid", "Starfield", "Image").
					Label("Background mode").
					Changed() {
					chosen := bgModes[bgIdx]
					st.Preferences.BackgroundMode = chosen
					st.Preferences.WindBackground = (chosen == theme.BgEffectWind)
					persistPrefs(st)
				}
			})

			if activeBg == theme.BgEffectImage {
				if !ss.BackgroundOpacityLoaded {
					ss.BackgroundOpacityDraft = float64(st.Preferences.EffectiveBackgroundImageOpacity())
					ss.BackgroundOpacityLoaded = true
				}
				setInset(c, "set-bg-image-controls").
					Children(func() {
						ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(theme.Space8).Children(func() {
							imgIn := setMonoField(c.Key("set-bg-image-path"), &st.Preferences.BackgroundImage).
								Grow(1).
								Placeholder("/path/to/wallpaper.png").
								Label("Background image path")
							if imgIn.Submitted() {
								persistPrefs(st)
							}
							setButton(c, "set-bg-image-browse", "photo", "Browse…", false, func() {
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
										st.Preferences.BackgroundImage = picked
										persistPrefs(st)
										st.PushToast(state.ToastSuccess, "Background updated", picked)
									})
								} else {
									st.PushToast(state.ToastInfo, "Choose image", "Enter an image file path in the field.")
								}
							})
							setButton(c, "set-bg-image-clear", "xmark", "Clear", false, func() {
								st.Preferences.BackgroundImage = ""
								persistPrefs(st)
							})
						})

						ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(theme.Space12).Children(func() {
							theme.Label(c, theme.SmallStrong, "Opacity", pal.TextSecondary)
							if ui.Slider(c.Key("set-bg-image-opacity"), &ss.BackgroundOpacityDraft, 0.05, 0.85).
								Grow(1).
								Label("Background image opacity").
								Changed() {
								st.Preferences.BackgroundImageOpacity = float32(ss.BackgroundOpacityDraft)
								persistPrefs(st)
							}
							pct := int(math.Round(ss.BackgroundOpacityDraft * 100))
							theme.Tabular(theme.Label(c, theme.Small, fmt.Sprintf("%d%%", pct), pal.TextSecondary)).Width(38)
						})
					})
			}
		})
	})
}

func renderSettingsThemeCard(
	c *ui.Context,
	id, name, tagline, hexPreview, appearance string,
	bgCol, surfCol, accCol ui.Color,
	isActive bool,
	onClick func(),
) {
	pal := theme.Current(c)
	card := theme.CardButton(c, "set-theme-"+id).
		Column().
		Grow(1).
		Basis(220).
		MaxWidth(248).
		Padding(theme.Space6, theme.Space6, theme.Space8, theme.Space6).
		Gap(theme.Space8).
		Label(name)
	if isActive {
		card.BorderColor(pal.Accent).Shadow(0, 0, 0, 3, pal.Accent.Alpha(0.18))
	}
	card.OnClick(onClick)
	card.Children(func() {
		themeMiniature(c, appearance, bgCol, surfCol, accCol)
		ui.Column(c).FillWidth().Gap(theme.Space2).Padding(0, theme.Space4).Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(theme.Space8).Children(func() {
				theme.Label(c, theme.BodyStrong, name, ui.Color{}).SingleLine()
				mode := "dark"
				if appearance == "light" {
					mode = "light"
				}
				theme.Label(c, theme.Small, mode, pal.TextMuted).SingleLine()
			})
			if tagline != "" {
				theme.Label(c, theme.Small, tagline, pal.TextSecondary).MaxLines(2)
			}
		})
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(theme.Space6).Padding(0, theme.Space4).Children(func() {
			theme.Label(c, theme.Small, hexPreview, pal.TextFaint).Font("monospace").SingleLine().Grow(1).Shrink(1).MinWidth(0)
			if isActive {
				ui.Row(c).AlignItems(ui.Center).Gap(theme.Space4).Shrink(0).Children(func() {
					theme.Icon(c, "checkmark.circle.fill", theme.IconControl, pal.Accent)
					theme.Label(c, theme.SmallStrong, "Active", pal.AccentInk).SingleLine()
				})
			}
		})
	})
}

// themeMiniature draws a small window in a preset's own palette: chrome with
// a sidebar, the panel above it, a card with a line of text and the accent.
func themeMiniature(c *ui.Context, appearance string, bgCol, surfCol, accCol ui.Color) {
	base := theme.DarkPalette(accCol)
	if appearance == "light" {
		base = theme.LightPalette(accCol)
	}
	mp := theme.ApplyPaletteOverrides(base, theme.Overrides{Accent: accCol, Background: bgCol, Surface: surfCol})
	ui.Row(c).
		FillWidth().
		Height(64).
		Padding(theme.Space6).
		Gap(theme.Space6).
		Radius(theme.RowRadius).
		Background(mp.Chrome).
		Border(theme.HairlineWidth, mp.Border).
		Clip().
		Children(func() {
			ui.Column(c).Width(26).Gap(theme.Space4).Padding(theme.Space4, theme.Space2).Children(func() {
				ui.Box(c).FillWidth().Height(4).Radius(2).Background(mp.Accent)
				for _, w := range []float32{18, 14, 20} {
					ui.Box(c).Width(w).Height(4).Radius(2).Background(mp.TextFaint.Alpha(0.6))
				}
			})
			ui.Column(c).
				Grow(1).
				Padding(theme.Space6, theme.Space8).
				Gap(theme.Space4).
				Radius(theme.ControlRadius).
				Background(mp.Panel).
				Border(theme.HairlineWidth, mp.PanelBorder).
				Children(func() {
					theme.Label(c, theme.SmallStrong, "Aa", mp.Text).SingleLine()
					ui.Row(c).
						FillWidth().
						Height(18).
						Padding(0, theme.Space6).
						Gap(theme.Space6).
						AlignItems(ui.Center).
						Radius(theme.KbdRadius).
						Background(mp.Card).
						Border(theme.HairlineWidth, mp.Border).
						Children(func() {
							ui.Box(c).Width(40).Height(4).Radius(2).Background(mp.TextMuted.Alpha(0.7))
							ui.Box(c).Grow(1)
							ui.Box(c).Width(18).Height(10).Radius(theme.PillRadius).Background(mp.Accent)
						})
				})
		})
}

// --- 3. Profile ---

func (p *Pages) renderSettingsProfile(c *ui.Context, st *state.AppState, q string) {
	setGroupTitle(c, "Local author identity", nil)
	setCard(c, "set-prof-card", func() {
		settingRowItem(c, "prof-name", "Display / Git Name", "Local author name used for issue comments and git commits.", "profile name author", q, func() {
			setField(c.Key("set-prof-name"), &st.Preferences.UserName).Width(240).Placeholder("Local Developer")
		})
		settingRowItem(c, "prof-email", "Git Email", "Local email address used in git commits.", "profile email author", q, func() {
			setField(c.Key("set-prof-email"), &st.Preferences.UserEmail).Width(240).Placeholder("dev@localhost")
			setPrimaryButton(c, "set-prof-save", "checkmark", "Save", func() {
				persistPrefs(st)
				st.PushToast(state.ToastSuccess, "Profile saved", st.Preferences.UserName)
			})
		})
	})
}

// --- 4. Notifications & macOS Permissions (plugins/permissionflow) ---

func (p *Pages) renderSettingsNotifications(c *ui.Context, st *state.AppState, q string) {
	pal := theme.Current(c)
	ss := &p.Settings
	if ss.PermStatuses == nil {
		ss.PermStatuses = make(map[permissionflow.Permission]permissionflow.Status)
	}

	setGroupTitle(c, "Alerts & sound", nil)
	setCard(c, "set-notif-card", func() {
		settingRowItem(c, "notif-sys", "System notifications", "Send native macOS notifications when agent turns finish or need approval.", "notifications alerts macos", q, func() {
			if ui.Switch(c.Key("set-sys-notif"), &st.Preferences.SystemNotifications).Changed() {
				persistPrefs(st)
			}
		})

		soundOptions := []string{"none"}
		if st.Sound != nil {
			soundOptions = append(soundOptions, st.Sound.Names()...)
		} else {
			soundOptions = append(soundOptions, "bloom", "chime", "droplet", "knock", "trio")
		}
		curSound := st.Preferences.CompletionSound
		if curSound == "" {
			curSound = "none"
		}
		settingRowItem(c, "notif-sound", "Completion sound", "Play a procedural audio chime when a run settles.", "sound audio chime bloom test", q, func() {
			if ui.Select(c.Key("set-comp-sound"), &curSound, soundOptions).Width(130).Height(28).Changed() {
				if curSound == "none" {
					st.Preferences.CompletionSound = ""
				} else {
					st.Preferences.CompletionSound = curSound
				}
				persistPrefs(st)
			}
			setButton(c, "set-test-sound", "bolt", "Test Sound", false, func() {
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
	}

	setGroupTitle(c, "macOS System Permissions", func() {
		setButton(c, "perm-refresh", "arrow.clockwise", "Check Permissions", false, func() {
			checkAll()
			st.PushToast(state.ToastInfo, "Permissions checked", "Updated macOS TCC permission status")
		})
	})
	setCard(c, "notif-permflow-card", func() {
		for _, perm := range perms {
			pr := perm
			status := ss.PermStatuses[pr]
			tone := permissionTone(status)
			fg := pal.Tone(tone).Solid
			ui.Row(c.Key("perm-row-"+string(pr))).
				FillWidth().
				Padding(theme.Space12, theme.Space16).
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(theme.Space8).Children(func() {
						theme.Icon(c, "shield", theme.IconControl, fg)
						theme.BodyStrong.Apply(ui.Text(c, pr.Title())).TextColor(pal.Text)
					})
					ui.Row(c).AlignItems(ui.Center).Gap(theme.Space8).Children(func() {
						label := status.String()
						if !ss.PermChecked {
							label = "not checked"
						}
						theme.TonalChip(c, tone, label)
						setButton(c, "perm-open-"+string(pr), "gearshape", "System Settings", false, func() {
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

func (p *Pages) renderSettingsShortcuts(c *ui.Context, st *state.AppState, q string) {
	pal := theme.Current(c)
	ss := &p.Settings
	if len(st.Preferences.Shortcuts) == 0 {
		st.Preferences.Shortcuts = defaultShortcutsCatalog()
	}

	settingRowCard(c, "sc-opt-meta", "Terminal Option-as-Meta", "Treat macOS Option key as Meta/Esc inside embedded PTY shell panes.", "option meta alt terminal", q, func() {
		if ui.Switch(c.Key("set-opt-meta"), &st.Preferences.OptionAsMeta).Changed() {
			persistPrefs(st)
		}
	})

	ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(theme.Space8).Children(func() {
		setField(c.Key("sc-search"), &ss.ShortcutSearch).Width(260).Placeholder("Search shortcuts...")
		setButton(c, "sc-reset", "arrow.clockwise", "Reset Defaults", false, func() {
			st.Preferences.Shortcuts = defaultShortcutsCatalog()
			ss.RebindingAction = ""
			persistPrefs(st)
			st.PushToast(state.ToastInfo, "Shortcuts reset", "Restored default Nova keybindings")
		})
	})

	filterQ := strings.TrimSpace(ss.ShortcutSearch)
	if filterQ == "" {
		filterQ = q
	}

	setCard(c, "sc-list-card", func() {
		for i := range st.Preferences.Shortcuts {
			sc := &st.Preferences.Shortcuts[i]
			if filterQ != "" && !matchesQuery(filterQ, sc.Label, sc.Action, sc.Category, sc.Keys) {
				continue
			}
			act := sc.Action
			setListItem(c, "sc-row-"+act).
				Padding(theme.Space6, theme.Space16).
				Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(theme.Space12).Grow(1).Shrink(1).MinWidth(0).Children(func() {
						theme.Label(c, theme.BodyStrong, sc.Label, ui.Color{}).SingleLine()
						theme.Label(c, theme.Small, sc.Category, pal.TextMuted).SingleLine()
					})
					ui.Row(c).AlignItems(ui.Center).Gap(theme.Space6).Children(func() {
						if ss.RebindingAction == act {
							setField(c.Key("sc-rebind-in-"+act), &ss.RebindDraftKeys).Width(120)
							setPrimaryButton(c, "sc-rebind-save-"+act, "checkmark", "Set", func() {
								if strings.TrimSpace(ss.RebindDraftKeys) != "" {
									sc.Keys = strings.TrimSpace(ss.RebindDraftKeys)
									persistPrefs(st)
								}
								ss.RebindingAction = ""
							})
						} else {
							shortcutKeycaps(c, sc.Keys)
							setAction(c, "sc-rebind-"+act, theme.ButtonGhost, "", "Rebind", func() {
								ss.RebindingAction = act
								ss.RebindDraftKeys = sc.Keys
							})
						}
					})
				})
		}
	})
}

// shortcutKeycaps draws "Cmd+Shift+T" as one keycap per key: ⌘ ⇧ T.
func shortcutKeycaps(c *ui.Context, keys string) {
	glyphs := map[string]string{"cmd": "⌘", "shift": "⇧", "alt": "⌥", "option": "⌥", "opt": "⌥", "ctrl": "⌃", "control": "⌃", "enter": "↵", "return": "↵"}
	ui.Row(c).AlignItems(ui.Center).Gap(theme.Space4).Shrink(0).Children(func() {
		for _, k := range strings.Split(keys, "+") {
			k = strings.TrimSpace(k)
			if k == "" {
				k = "+"
			}
			if g, ok := glyphs[strings.ToLower(k)]; ok {
				k = g
			}
			theme.Keycap(c, k)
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
				if m.Item(g.ProviderName + " Default").
					Subtitle("Use " + g.ProviderName + "'s default model").
					Radio(sel).
					Chosen() {
					onSelect(g.ProviderID, "")
				}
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
			if it.Chosen() {
				onSelect(provID, id)
			}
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
	if m.Item("Refresh models").Subtitle("Re-probe installed Claude & Codex CLIs").Chosen() {
		refreshProvidersAndModels(st, func(err error) {
			if err != nil {
				st.PushToast(state.ToastError, "Model refresh failed", err.Error())
				return
			}
			st.PushToast(state.ToastSuccess, "Models refreshed", fmt.Sprintf("Loaded %d live CLI models", len(st.Models)))
		})
	}
}

func refreshProvidersAndModels(st *state.AppState, onDone func(error)) {
	st.ProvidersLoading = true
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
		if onDone != nil {
			onDone(err)
		}
	})
}

func (p *Pages) renderSettingsProvidersModels(c *ui.Context, st *state.AppState, q string) {
	pal := theme.Current(c)
	ss := &p.Settings

	providers := st.Providers

	// Local CLI providers, probed live.
	setGroupTitle(c, "Providers", nil)
	setBox(c, "prov-cli-card").Children(func() {
		setBoxHeader(c, "Local CLI Providers", "Live probe of Anthropic, OpenAI, and Google CLIs, login state, versions, and supported models.", func() {
			setButton(c, "prov-reprobe", "arrow.clockwise", "Re-probe CLIs", false, func() {
				ss.ProbingProviders = true
				refreshProvidersAndModels(st, func(err error) {
					ss.ProbingProviders = false
					if err != nil {
						st.PushToast(state.ToastError, "Provider probe failed", err.Error())
						return
					}
					st.PushToast(state.ToastSuccess, "Providers probed", fmt.Sprintf("Checked CLIs and discovered %d live models", len(st.Models)))
				})
			})
		})

		if len(providers) == 0 {
			theme.Label(c, theme.Small, "No CLI providers probed yet. Click Re-probe CLIs to discover installed CLIs and live models.", pal.TextMuted)
		}

		setRows(c, "prov-rows", func() {
			for _, pr := range providers {
				prov := pr
				updInfo, hasUpdInfo := findProviderCLIUpdate(st.CLIUpdates, prov.ID)
				labName := theme.LabName(prov.ID)
				labSub := theme.LabSubtitle(prov.ID)
				versionStr := nonEmpty(prov.Version, updInfo.Installed)

				setListItem(c, "prov-row-"+prov.ID).
					Padding(theme.Space12, 0).
					Children(func() {
						ui.Row(c).Grow(1).Shrink(1).MinWidth(0).AlignItems(ui.Center).Gap(theme.Space12).Children(func() {
							theme.ProviderTile(c, prov.ID, 28)
							ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(theme.Space4).Children(func() {
								ui.Row(c).AlignItems(ui.Center).Wrap().Gap(theme.Space6).Children(func() {
									theme.BodyStrong.Apply(ui.Text(c, labName)).TextColor(pal.Text).SingleLine()
									if labSub != "" && !strings.EqualFold(labSub, labName) {
										theme.Small.Apply(ui.Text(c, labSub)).TextColor(pal.TextMuted).SingleLine()
									}
									if versionStr != "" {
										theme.NeutralChip(c, formatVersionTag(versionStr))
									}
									if hasUpdInfo && updInfo.Available {
										updText := "Update available"
										if updInfo.Latest != "" {
											updText = "Update " + formatVersionTag(updInfo.Latest)
										}
										updBtn := ui.ButtonBase(c.Key("prov-upd-" + prov.ID)).
											Label(updText).
											Cursor(ui.CursorPointer).
											OnClick(func() {
												st.ShowCLIUpdatePopup = true
											})
										updBtn.Children(func() {
											theme.Chip(c, theme.ChipSpec{Kind: theme.ChipTonal, Tone: theme.ToneWarning, Icon: "arrow.down.circle", Label: updText})
										})
									} else if hasUpdInfo && (!updInfo.Checked.IsZero() || updInfo.Latest != "") {
										theme.TonalChip(c, theme.ToneSuccess, "Up to date")
									}
									if prov.Available {
										theme.TonalChip(c, theme.ToneSuccess, "Installed")
									} else {
										theme.TonalChip(c, theme.ToneDanger, "Not Found")
									}
									if prov.Authenticated {
										theme.TonalChip(c, theme.ToneSuccess, "Logged In")
									} else {
										theme.TonalChip(c, theme.ToneWarning, "Sign In Needed")
									}
								})
								meta := nonEmpty(prov.BinaryPath, prov.ID)
								if prov.AccountLabel != "" {
									meta += " · " + prov.AccountLabel
								}
								if plan := providerPlan(st, prov); plan != "" {
									meta += " · " + plan
								}
								theme.Label(c, theme.Small, meta, pal.TextMuted).SingleLine()
							})
						})
						if prov.DefaultModel != "" {
							theme.NeutralChip(c, prov.DefaultModel)
						}
					})
			}
		})
	})

	// Default Provider / Model / Effort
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

	setGroupTitle(c, "Defaults", nil)
	setCard(c, "set-mod-defaults-card", func() {
		settingRowItem(c, "mod-def-prov", "Default provider", "CLI adapter selected for new local threads.", "provider default claude codex", q, func() {
			ui.PopoverMenuButton(c.Key("set-def-prov"), "Provider: "+providerDisplayName(st, effectiveProv), func(m *ui.Menu) {
				groups := groupedPageProviders(st)
				if len(groups) == 0 {
					m.Item("No CLI providers discovered yet").Disabled(true)
					return
				}
				for _, grp := range groups {
					g := grp
					if m.Item(g.ProviderName).Radio(effectiveProv == g.ProviderID).Chosen() {
						st.Preferences.DefaultProviderID = g.ProviderID
						_, nextModel := resolvePageDefaultModel(st, g.ProviderID)
						st.Preferences.DefaultModelID = nextModel
						persistPrefs(st)
					}
				}
			}, ui.PopoverMenuButtonOptions{At: ui.AnchorBottomStart, Self: ui.AnchorTopStart}).Justify(ui.SpaceBetween)
		})

		settingRowItem(c, "mod-def-model", "Default model", "Live CLI model selected for new threads across Anthropic, OpenAI, and Google.", "model default anthropic openai google claude codex", q, func() {
			ui.PopoverMenuButton(c.Key("set-def-model"), "Model: "+modelLabelOrFallback(st, effectiveProv, effectiveModel), func(m *ui.Menu) {
				buildGroupedModelMenu(m, st, effectiveProv, effectiveModel, "", func(provID, modelID string) {
					st.Preferences.DefaultProviderID = provID
					st.Preferences.DefaultModelID = modelID
					persistPrefs(st)
				})
			}, ui.PopoverMenuButtonOptions{At: ui.AnchorBottomStart, Self: ui.AnchorTopStart}).Justify(ui.SpaceBetween)
		})

		effortOpts := []string{"low", "medium", "high", "xhigh", "max"}
		curEff := nonEmpty(string(st.Preferences.DefaultEffort), "medium")
		settingRowItem(c, "mod-def-effort", "Default reasoning effort", "Controls default reasoning depth for new conversations.", "effort reasoning model", q, func() {
			if ui.Select(c.Key("set-def-effort"), &curEff, effortOpts).Width(130).Changed() {
				st.Preferences.DefaultEffort = protocol.ReasoningEffort(curEff)
				persistPrefs(st)
			}
		})

		busyOpts := []string{busyDeliverySteerLabel, busyDeliveryQueueLabel}
		curBusy := busyDeliverySteerLabel
		if st.Preferences.BusyDelivery == "queue" {
			curBusy = busyDeliveryQueueLabel
		}
		settingRowItem(c, "mod-busy-delivery", "Messages sent while the agent is working", "Steer adds your message to the running turn (providers that can't steer queue it instead). Queue holds it until the turn finishes.", "steer queue busy running follow-up message interrupt", q, func() {
			if ui.Select(c.Key("set-busy-delivery"), &curBusy, busyOpts).Width(230).Changed() {
				st.Preferences.BusyDelivery = ""
				if curBusy == busyDeliveryQueueLabel {
					st.Preferences.BusyDelivery = "queue"
				}
				persistPrefs(st)
			}
		})

		settingRowItem(c, "mod-compact-at", "Auto-compaction threshold (tokens)", "Automatically compact older messages when context approaches this token budget.", "compact compaction context tokens threshold", q, func() {
			setField(c.Key("set-compact-at"), &ss.CompactThresholdStr).Width(120).Placeholder("120000")
			setButton(c, "set-compact-save", "checkmark", "Apply", false, func() {
				if n, err := strconv.ParseInt(strings.TrimSpace(ss.CompactThresholdStr), 10, 64); err == nil && n > 0 {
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
	setGroupTitle(c, "Models", nil)
	setBox(c, "mod-favorites-card").Children(func() {
		setBoxHeader(c, "Discovered CLI Models", "Favorite models appear first in the composer model picker.", func() {
			setButton(c, "mod-favorites-refresh", "arrow.clockwise", "Refresh models", false, func() {
				refreshProvidersAndModels(st, func(err error) {
					if err != nil {
						st.PushToast(state.ToastError, "Model refresh failed", err.Error())
						return
					}
					st.PushToast(state.ToastSuccess, "Models refreshed", fmt.Sprintf("Loaded %d live CLI models", len(st.Models)))
				})
			})
		})
		if len(st.Models) == 0 {
			theme.Label(c, theme.Small, "No live models discovered yet. Sign in to Claude Code or Codex CLI and click Refresh models.", pal.TextMuted)
			return
		}
		setRows(c, "mod-fav-rows", func() {
			for i := range st.Models {
				mod := &st.Models[i]
				mid := mod.ID
				setListItem(c, "mod-fav-"+mod.ProviderID+"-"+mid).MinHeight(theme.RowHeight).Padding(theme.Space4, 0).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(theme.Space8).Children(func() {
						theme.ProviderTile(c, mod.ProviderID, 18)
						theme.Label(c, theme.BodyStrong, nonEmpty(mod.Name, mod.ID), ui.Color{})
						theme.Label(c, theme.Small, theme.LabName(mod.ProviderID), pal.TextMuted)
					})
					renderCheckToggle(c, "mod-fav-chk-"+mod.ProviderID+"-"+mid, mod.Favorite, func() {
						mod.Favorite = !mod.Favorite
						fav := mod.Favorite
						provID := mod.ProviderID
						runRPC(st, func(ctx context.Context) error {
							return st.Backend.Call(ctx, protocol.MethodProviderSetModelFlags, protocol.ProviderSetModelFlagsParams{
								ProviderID: provID,
								ModelID:    mid,
								Favorite:   &fav,
							}, nil)
						}, nil)
					})
				})
			}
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

func (p *Pages) renderSettingsProjectsWorktrees(c *ui.Context, st *state.AppState, q string) {
	pal := theme.Current(c)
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
	// Select the project the sidebar's "Project settings…" asked for.
	if want := st.Sidebar.SettingsProjectID; want != "" {
		st.Sidebar.SettingsProjectID = ""
		if want != ss.SelectedProjectID && slices.ContainsFunc(st.Projects, func(pr protocol.Project) bool { return pr.ID == want }) {
			ss.SelectedProjectID = want
			ss.SetupLoadedProjID = ""
			ss.WorktreesFetched = false
		}
	}
	hasProject := func(id string) bool {
		return slices.ContainsFunc(st.Projects, func(pr protocol.Project) bool { return pr.ID == id })
	}
	// Re-select a removed project that came back, unless the user has since
	// picked another one.
	if ss.RemovedProjectID != "" && hasProject(ss.RemovedProjectID) {
		if ss.SelectedProjectID == ss.FallbackProjectID {
			ss.SelectedProjectID = ss.RemovedProjectID
			ss.SetupLoadedProjID = ""
			ss.WorktreesFetched = false
		}
		ss.RemovedProjectID, ss.FallbackProjectID = "", ""
	}
	// Drop a selection whose project was removed (from here, the sidebar, or another client).
	if ss.SelectedProjectID != "" && !hasProject(ss.SelectedProjectID) {
		ss.RemovedProjectID = ss.SelectedProjectID
		ss.SelectedProjectID = ""
		ss.SetupLoadedProjID = ""
		ss.WorktreesFetched = false
	}
	if ss.SelectedProjectID == "" && len(st.Projects) > 0 {
		ss.SelectedProjectID = st.Projects[0].ID
		if ss.RemovedProjectID != "" {
			ss.FallbackProjectID = ss.SelectedProjectID
		}
	}

	if (!ss.WorktreesFetched || ss.WorktreesProject != ss.SelectedProjectID) && !ss.WorktreesLoading {
		fetchSettingsWorktrees(st, ss, ss.SelectedProjectID, false)
	}

	// Linked repositories + Enter path / Clone Git URL (hiding macOS Finder Browse when on a remote VPS hub)
	setBox(c, "proj-repos-card").Children(func() {
		isRemoteHub := st.IsRemoteHub()
		cardTitle := "Linked Local Repositories"
		if isRemoteHub {
			cardTitle = "Linked Hub Repositories (" + st.ActiveHubLabel() + ")"
		}
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(theme.Space8).Wrap().Children(func() {
			theme.BodyStrong.Apply(ui.Text(c, cardTitle)).TextColor(pal.Text)
			ui.Row(c).AlignItems(ui.Center).Gap(theme.Space8).Children(func() {
				setPrimaryButton(c, "proj-open-add-modal", "plus", "+ Add Project", func() {
					st.OpenAddProjectModal("", "", func(proj protocol.Project) {
						if proj.ID == "" {
							return
						}
						ss.SelectedProjectID = proj.ID
						fetchProjectEnvVars(st, ss, proj.ID, true)
						fetchSettingsWorktrees(st, ss, proj.ID, true)
					})
				})
				theme.Segmented(c.Key("proj-add-mode"), &ss.NewProjectMode, "Enter path", "Clone Git URL").Label("Project add mode")
				if !isRemoteHub && ss.NewProjectMode == 0 {
					setButton(c, "proj-browse-btn", "folder", "Browse Folder...", false, func() {
						browse := p.OnBrowseFolder
						if browse == nil {
							browse = st.OnBrowseFolder
						}
						if browse != nil {
							browse(func(picked string) {
								if picked != "" {
									ss.NewProjectPath = picked
								}
							})
						} else {
							st.PushToast(state.ToastInfo, "Browse folder", "Enter a local repository path below or wire OnBrowseFolder in cmd/nova.")
						}
					})
				}
			})
		})

		if ss.NewProjectMode == 0 {
			pathPlaceholder := "/Users/you/Projects/repo"
			if isRemoteHub {
				pathPlaceholder = "/srv/repos/my-project"
			}
			ui.Row(c).FillWidth().Gap(theme.Space8).AlignItems(ui.Center).Children(func() {
				setField(c.Key("proj-add-name"), &ss.NewProjectName).Width(160).Placeholder("Project name").Label("Project name")
				setField(c.Key("proj-add-path"), &ss.NewProjectPath).Grow(1).Placeholder(pathPlaceholder).Label("Project path")
				setAction(c, "proj-add-submit", theme.ButtonSecondary, "plus", "Link Repo", func() {
					rootPath := strings.TrimSpace(ss.NewProjectPath)
					if rootPath == "" {
						return
					}
					name := strings.TrimSpace(ss.NewProjectName)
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
						ss.SelectedProjectID = created.ID
						ss.NewProjectName = ""
						ss.NewProjectPath = ""
						fetchProjectEnvVars(st, ss, created.ID, true)
						fetchSettingsWorktrees(st, ss, created.ID, true)
						st.PushToast(state.ToastSuccess, "Project linked", created.Name)
					})
				})
			})
		} else {
			targetPlaceholder := "~/Projects/my-project (optional)"
			if isRemoteHub {
				targetPlaceholder = "/srv/repos/my-project (optional)"
			}
			cloneLabel := "Clone & Link"
			if ss.CloneBusy {
				cloneLabel = "Cloning…"
			}
			ui.Row(c).FillWidth().Gap(theme.Space8).AlignItems(ui.Center).Children(func() {
				setField(c.Key("proj-clone-url"), &ss.CloneRepoURL).Grow(1).Placeholder("https://github.com/org/repo.git").Label("Clone Git URL")
				setField(c.Key("proj-clone-target"), &ss.CloneTargetDir).Width(200).Placeholder(targetPlaceholder).Label("Clone target folder")
				if !isRemoteHub {
					setButton(c, "proj-clone-target-browse", "folder", "Browse…", false, func() {
						browse := p.OnBrowseFolder
						if browse == nil {
							browse = st.OnBrowseFolder
						}
						if browse != nil {
							browse(func(picked string) {
								if picked != "" {
									ss.CloneTargetDir = picked
								}
							})
						} else {
							st.PushToast(state.ToastInfo, "Browse folder", "Enter a clone target folder path or wire OnBrowseFolder in cmd/nova.")
						}
					})
				}
				btn := setAction(c, "proj-clone-submit", theme.ButtonSecondary, "arrow.down.circle", cloneLabel, func() {
					if ss.CloneBusy {
						return
					}
					repoURL := strings.TrimSpace(ss.CloneRepoURL)
					if repoURL == "" {
						st.PushToast(state.ToastWarning, "Git URL required", "Enter a Git repository URL to clone.")
						return
					}
					targetDir := strings.TrimSpace(ss.CloneTargetDir)
					ss.CloneBusy = true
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
						ss.CloneBusy = false
						if err != nil {
							st.PushToast(state.ToastError, "Clone project failed", err.Error())
							return
						}
						if created.ID == "" {
							st.PushToast(state.ToastError, "Clone project failed", "daemon returned empty project ID")
							return
						}
						st.Projects = append(st.Projects, created)
						ss.SelectedProjectID = created.ID
						ss.CloneRepoURL = ""
						ss.CloneTargetDir = ""
						fetchProjectEnvVars(st, ss, created.ID, true)
						fetchSettingsWorktrees(st, ss, created.ID, true)
						st.PushToast(state.ToastSuccess, "Project cloned", created.Name)
					})
				})
				if ss.CloneBusy {
					btn.Disabled(true)
				}
			})
		}

		for _, pr := range st.Projects {
			proj := pr
			isSel := ss.SelectedProjectID == proj.ID
			row := theme.ListRow(c, "set-proj-"+proj.ID, theme.ListRowSpec{Height: theme.RowHeightPage, Selected: isSel, AccentBar: true}).
				Justify(ui.SpaceBetween).
				Label(proj.Name)
			row.OnClick(func() {
				ss.SelectedProjectID = proj.ID
				ss.SetupLoadedProjID = ""
				fetchProjectEnvVars(st, ss, proj.ID, false)
				fetchSettingsWorktrees(st, ss, proj.ID, true)
			})
			row.Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(theme.Space8).Grow(1).Shrink(1).MinWidth(0).Children(func() {
					theme.Icon(c, "folder", theme.IconRow, pal.TextSecondary)
					theme.Label(c, theme.BodyStrong, proj.Name, ui.Color{}).SingleLine().Shrink(0)
					theme.Label(c, theme.Small, proj.RootPath, pal.TextMuted).Font("monospace").SingleLine().Shrink(1).MinWidth(0)
				})
				ui.Row(c).AlignItems(ui.Center).Gap(theme.Space6).Shrink(0).Children(func() {
					theme.NeutralChip(c, nonEmpty(proj.DefaultBranch, "main"))
					theme.IconButton(c.Key("set-proj-rm-"+proj.ID), "trash", "Remove project "+proj.Name, false).OnClick(func() {
						shell.ConfirmRemoveProject(st, proj.ID)
					})
				})
			})
		}
	})

	// Setup scripts & Project Env Vars for selected project
	if ss.SelectedProjectID != "" {
		pid := ss.SelectedProjectID
		if !ss.EnvVarsFetched[pid] && !ss.EnvVarsLoading[pid] {
			fetchProjectEnvVars(st, ss, pid, false)
		}
		if ss.SetupLoadedProjID != pid {
			ss.SetupLoadedProjID = pid
			ss.SetupInstallDraft = ""
			ss.SetupRunDraft = ""
			for _, pr := range st.Projects {
				if pr.ID == pid && pr.Setup != nil {
					ss.SetupInstallDraft = pr.Setup.InstallScript
					ss.SetupRunDraft = pr.Setup.RunScript
					break
				}
			}
		}

		setBox(c, "proj-setup-card").Children(func() {
			setBoxHeader(c, "Setup Scripts · "+projectName(st, pid), "", nil)
			setFieldLabel(c, "Install Script (runs on new worktrees)")
			ui.TextArea(c.Key("proj-install-script"), &ss.SetupInstallDraft).FillWidth().Height(60).Placeholder("go mod download && npm ci")
			setFieldLabel(c, "Dev / Run Script")
			ui.TextArea(c.Key("proj-run-script"), &ss.SetupRunDraft).FillWidth().Height(50).Placeholder("go run ./cmd/server")
			ui.Row(c).FillWidth().Justify(ui.End).Children(func() {
				setAction(c, "proj-setup-save", theme.ButtonSecondary, "checkmark", "Save Setup Scripts", func() {
					runRPC(st, func(ctx context.Context) error {
						return st.Backend.Call(ctx, protocol.MethodProjectSetupUpdate, protocol.ProjectSetupUpdateParams{
							ProjectID:     pid,
							InstallScript: ss.SetupInstallDraft,
							RunScript:     ss.SetupRunDraft,
						}, nil)
					}, nil)
					st.PushToast(state.ToastSuccess, "Setup scripts saved", projectName(st, pid))
				})
			})
		})

		setBox(c, "proj-env-card").Children(func() {
			setBoxHeader(c, "Project Environment Variables", "", func() {
				setAction(c, "env-refresh", theme.ButtonGhost, "arrow.clockwise", "Refresh", func() {
					fetchProjectEnvVars(st, ss, pid, true)
				})
			})
			ui.Row(c).FillWidth().Gap(theme.Space6).AlignItems(ui.Center).Children(func() {
				setMonoField(c.Key("env-key"), &ss.NewEnvKey).Width(160).Placeholder("KEY")
				setMonoField(c.Key("env-val"), &ss.NewEnvVal).Grow(1).Placeholder("value")
				ui.Checkbox(c.Key("env-sec"), &ss.NewEnvSecret, "Secret")
				setAction(c, "env-add", theme.ButtonSecondary, "plus", "Set", func() {
					k := strings.TrimSpace(ss.NewEnvKey)
					if k == "" {
						return
					}
					val := ss.NewEnvVal
					sec := ss.NewEnvSecret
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
						ss.NewEnvKey = ""
						ss.NewEnvVal = ""
						st.PushToast(state.ToastSuccess, "Environment variable saved", saved.Key)
					})
				})
			})
			if len(ss.EnvVars[pid]) == 0 {
				theme.Small.Apply(ui.Text(c, "No project environment variables configured.")).TextColor(pal.TextFaint)
			}
			setRows(c, "env-rows", func() {
				for _, ev := range ss.EnvVars[pid] {
					item := ev
					rowKey := nonEmpty(item.ID, item.Key)
					setListItem(c, "env-row-"+rowKey).MinHeight(theme.RowHeight).Padding(theme.Space2, 0).Children(func() {
						valDisp := item.Value
						if item.Secret {
							valDisp = "••••••••"
						}
						ui.Row(c).Gap(theme.Space8).Children(func() {
							theme.Mono.Apply(ui.Text(c, item.Key)).TextColor(pal.Text)
							theme.Mono.Apply(ui.Text(c, valDisp)).TextColor(pal.TextMuted)
						})
						theme.IconButton(c.Key("env-del-"+rowKey), "xmark", "Delete env var", false).OnClick(func() {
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
							})
						})
					})
				}
			})
		})
	}

	// Worktrees list
	setBox(c, "proj-worktrees-card").Children(func() {
		setBoxHeader(c, "Managed Git Worktrees", "", func() {
			setAction(c, "wt-refresh", theme.ButtonGhost, "arrow.clockwise", "Refresh", func() {
				fetchSettingsWorktrees(st, ss, ss.SelectedProjectID, true)
			})
		})
		if len(ss.Worktrees) == 0 {
			theme.Small.Apply(ui.Text(c, "No active Nova worktrees on disk yet.")).TextColor(pal.TextMuted)
		}
		setRows(c, "wt-rows", func() {
			for _, wt := range ss.Worktrees {
				w := wt
				setListItem(c, "wt-row-"+w.ID).Children(func() {
					ui.Column(c).Grow(1).MinWidth(0).Gap(theme.Space2).Children(func() {
						ui.Row(c).AlignItems(ui.Center).Gap(theme.Space6).Children(func() {
							theme.BodyStrong.Apply(ui.Text(c, w.Branch)).TextColor(pal.Text)
							if w.ArchivedAt != nil {
								theme.NeutralChip(c, "Archived")
							} else if w.Dirty {
								theme.TonalChip(c, theme.ToneWarning, "Dirty")
							} else {
								theme.TonalChip(c, theme.ToneSuccess, "Clean")
							}
						})
						theme.Label(c, theme.Small, w.Path, pal.TextMuted).Font("monospace")
					})
					ui.Row(c).Gap(theme.Space6).Shrink(0).Children(func() {
						wid := w.ID
						if w.ArchivedAt != nil {
							setButton(c, "wt-rest-"+wid, "arrow.clockwise", "Restore", false, func() {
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
									st.PushToast(state.ToastSuccess, "Worktree restored", w.Branch)
								})
							})
						} else {
							setButton(c, "wt-arch-"+wid, "tray.full", "Archive", false, func() {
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
									st.PushToast(state.ToastInfo, "Worktree archived", w.Branch)
								})
							})
						}
						setButton(c, "wt-del-"+wid, "trash", "Delete", true, func() {
							confirmDeleteWorktree(st, ss, w)
						})
					})
				})
			}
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
				st.PushToast(state.ToastInfo, "Worktree deleted", w.Branch)
			})
		},
	}
}

// --- 8. Moved sections redirect (Skills & MCP Servers now live in Drive) ---

func renderSettingsMovedToDriveCard(c *ui.Context, st *state.AppState, section string) {
	pal := theme.Current(c)
	targetSection := "skills"
	ctaLabel := "Open Skills in Drive"
	if section == "mcp" {
		targetSection = "mcp"
		ctaLabel = "Open MCP Servers in Drive"
	}
	setBox(c, "set-moved-drive-"+targetSection).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(theme.Space8).Children(func() {
			theme.Icon(c, "externaldrive", theme.IconRow, pal.TextSecondary)
			theme.Label(c, theme.Title, "Skills & MCP Servers moved to Drive", ui.Color{})
		})
		theme.Label(c, theme.Body, "Memory, Skills, and MCP Servers now live alongside your Drive volumes so everything that syncs stays in one place.", pal.TextSecondary).
			MaxWidth(settingsDescWidth)
		ui.Row(c).FillWidth().Justify(ui.Start).Children(func() {
			setPrimaryButton(c, "set-moved-drive-btn-"+targetSection, "externaldrive", ctaLabel, func() {
				st.Navigate(state.Route{Kind: state.RouteDrive, Section: targetSection})
			})
		})
	})
}

// --- 9. Machines & Sandboxes (implemented in settings_machines.go) ---

// --- 10. Import Sessions (Claude Code & Codex) ---

func scanImportCandidates(st *state.AppState, ss *settingsPageState, notify bool) {
	if ss.ImportScanning {
		return
	}
	ss.ImportScanning = true
	var res protocol.ImportScanResult
	runRPC(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodImportScan, protocol.ImportScanParams{}, &res)
	}, func(err error) {
		ss.ImportScanning = false
		ss.ImportScanned = true
		if err != nil {
			if notify {
				st.PushToast(state.ToastError, "Scan failed", err.Error())
			}
			return
		}
		ss.ImportCandidates = res.Candidates
		if notify {
			st.PushToast(state.ToastInfo, "Scan complete", fmt.Sprintf("Found %d local session(s)", len(ss.ImportCandidates)))
		}
	})
}

func (p *Pages) renderSettingsImport(c *ui.Context, st *state.AppState, q string) {
	pal := theme.Current(c)
	ss := &p.Settings
	if ss.ImportSelected == nil {
		ss.ImportSelected = make(map[string]bool)
	}
	if !ss.ImportScanned && !ss.ImportScanning {
		scanImportCandidates(st, ss, false)
	}

	setBox(c, "imp-header-card").Children(func() {
		setBoxHeader(c, "Import Local CLI Sessions", "Scan ~/.claude and ~/.codex transcripts and import them into local Nova threads.", func() {
			setButton(c, "imp-scan", "magnifyingglass", "Scan Disk", false, func() {
				scanImportCandidates(st, ss, true)
			})

			selIDs := make([]string, 0)
			for _, cand := range ss.ImportCandidates {
				if ss.ImportSelected[cand.ID] {
					selIDs = append(selIDs, cand.ID)
				}
			}
			setPrimaryButton(c, "imp-run", "square.and.arrow.down", fmt.Sprintf("Import Selected (%d)", len(selIDs)), func() {
				if len(selIDs) == 0 {
					st.PushToast(state.ToastWarning, "Nothing selected", "Check one or more sessions to import.")
					return
				}
				ss.ImportRunning = true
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
					ss.ImportRunning = false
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
					clear(ss.ImportSelected)
					if threadsOK && len(refreshedThreads.Threads) > 0 {
						st.Threads = refreshedThreads.Threads
					}
					if len(res.Errors) > 0 {
						st.PushToast(state.ToastWarning, "Import finished with errors", fmt.Sprintf("Imported %d, skipped %d, %d error(s)", res.ImportedCount, res.SkippedCount, len(res.Errors)))
					} else {
						st.PushToast(state.ToastSuccess, "Import complete", fmt.Sprintf("Imported %d session(s)", res.ImportedCount))
					}
				})
			})
		})

		if ss.ImportSummary != nil {
			ok := pal.Tone(theme.ToneSuccess)
			ui.Row(c).FillWidth().Padding(theme.Space8, theme.Space12).Radius(theme.ControlRadius).Background(ok.Soft).AlignItems(ui.Center).Gap(theme.Space8).Children(func() {
				theme.Icon(c, "checkmark", theme.IconControl, ok.Solid)
				theme.Label(c, theme.Small, fmt.Sprintf("Imported %d session(s) into local Nova threads (%d skipped).", ss.ImportSummary.ImportedCount, ss.ImportSummary.SkippedCount), ok.Ink)
			})
		}

		if len(ss.ImportCandidates) == 0 {
			if ss.ImportScanning {
				theme.Small.Apply(ui.Text(c, "Scanning local Claude Code and Codex session transcripts...")).TextColor(pal.TextMuted)
			} else {
				theme.Small.Apply(ui.Text(c, "No local Claude Code or Codex sessions discovered yet. Click Scan Disk to rescan.")).TextColor(pal.TextFaint)
			}
			return
		}

		setRows(c, "imp-rows", func() {
			for _, cand := range ss.ImportCandidates {
				item := cand
				cid := item.ID
				checked := ss.ImportSelected[cid]
				setListItem(c, "imp-row-"+cid).
					Children(func() {
						ui.Row(c).AlignItems(ui.Center).Gap(theme.Space8).Grow(1).Shrink(1).MinWidth(0).Children(func() {
							renderCheckToggle(c, "imp-chk-"+cid, checked, func() {
								ss.ImportSelected[cid] = !ss.ImportSelected[cid]
							})
							ui.Column(c).Grow(1).Gap(theme.Space2).Children(func() {
								ui.Row(c).AlignItems(ui.Center).Gap(theme.Space6).Children(func() {
									theme.BodyStrong.Apply(ui.Text(c, item.Title)).TextColor(pal.Text)
									theme.NeutralChip(c, item.Source)
									if item.AlreadyImport {
										theme.TonalChip(c, theme.ToneSuccess, "Imported")
									}
								})
								theme.Label(c, theme.Small, item.SourcePath, pal.TextMuted).Font("monospace").SingleLine()
							})
						})
						theme.Tabular(theme.Label(c, theme.Small, fmt.Sprintf("%d msgs · %s", item.MessageCount, formatRelTime(item.UpdatedAt)), pal.TextFaint)).SingleLine().Shrink(0)
					})
			}
		})
	})
}

// --- 11. Agent: Instructions, Skills, Threads, Git ---

func (p *Pages) renderSettingsInstructions(c *ui.Context, st *state.AppState, q string) {
	pal := theme.Current(c)
	ss := &p.Settings

	if !ss.CaptainPromptLoaded {
		if strings.TrimSpace(st.Preferences.CaptainPrompt) != "" {
			ss.CaptainPromptDraft = st.Preferences.CaptainPrompt
		} else {
			ss.CaptainPromptDraft = protocol.DefaultCaptainRolePrompt
		}
		ss.CaptainPromptLoaded = true
	}
	if !ss.CrewPromptLoaded {
		if strings.TrimSpace(st.Preferences.CrewPrompt) != "" {
			ss.CrewPromptDraft = st.Preferences.CrewPrompt
		} else {
			ss.CrewPromptDraft = protocol.DefaultCrewRolePrompt
		}
		ss.CrewPromptLoaded = true
	}

	setBox(c, "inst-editor-card").Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			theme.BodyStrong.Apply(ui.Text(c, "Global Instructions (AGENTS.md / CLAUDE.md)")).TextColor(pal.Text)
			setPrimaryButton(c, "inst-save", "checkmark", "Save", func() {
				persistPrefs(st)
				st.PushToast(state.ToastSuccess, "Instructions saved", "Loaded before first message in every thread")
			})
		})
		ui.TextArea(c.Key("inst-body"), &st.Preferences.GlobalInstructions).FillWidth().Height(150).Placeholder("Write global workspace instructions...")
		theme.Divider(c)
		setFieldLabel(c, "Live Context Preview")
		preview := st.Preferences.GlobalInstructions
		if strings.TrimSpace(preview) == "" {
			preview = "_No custom global instructions set. Workspace `AGENTS.md` and `CLAUDE.md` files are still discovered automatically._"
		}
		markdown.View(c.Key("inst-preview-md"), preview, &p.MarkdownOpts).FillWidth()
	})

	setGroupTitle(c, "Captain & Crew prompts", nil)

	renderPromptPreviewBox := func(boxKey, mdKey, text, emptyNote string) {
		preview := text
		if strings.TrimSpace(preview) == "" {
			preview = emptyNote
		}
		ui.Column(c.Key(boxKey)).
			FillWidth().
			Background(pal.Hover).
			Border(theme.HairlineWidth, pal.Hairline).
			Radius(theme.ControlRadius).
			Padding(theme.Space12).
			Children(func() {
				markdown.View(c.Key(mdKey), preview, &p.MarkdownOpts).FillWidth()
			})
	}

	// Captain prompt editor
	setBox(c, "inst-captain-prompt-card").Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(theme.Space8).Wrap().Children(func() {
			ui.Column(c).Grow(1).Gap(theme.Space2).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(theme.Space6).Children(func() {
					theme.BodyStrong.Apply(ui.Text(c, "Captain prompt")).TextColor(pal.Text)
					if strings.TrimSpace(st.Preferences.CaptainPrompt) != "" {
						theme.TonalChip(c, theme.ToneAccent, "Custom")
					} else {
						theme.NeutralChip(c, "Default")
					}
				})
				theme.Small.Apply(ui.Text(c, "System prompt injected for persistent Captain orchestration threads.")).TextColor(pal.TextSecondary)
			})
			ui.Row(c).AlignItems(ui.Center).Gap(theme.Space6).Shrink(0).Children(func() {
				theme.Segmented(c.Key("inst-captain-mode"), &ss.CaptainPromptMode, "Preview", "Edit").
					Label("Captain prompt view mode")
				setButton(c, "inst-captain-reset", "arrow.counterclockwise", "Reset to default", false, func() {
					st.Preferences.CaptainPrompt = ""
					ss.CaptainPromptDraft = protocol.DefaultCaptainRolePrompt
					persistPrefs(st)
					st.PushToast(state.ToastInfo, "Captain prompt reset", "Restored built-in Captain orchestration prompt")
				}).Label("Reset Captain prompt to default")
				setAction(c, "inst-captain-save", theme.ButtonSecondary, "checkmark", "Save", func() {
					trimmed := strings.TrimSpace(ss.CaptainPromptDraft)
					if trimmed == "" || trimmed == strings.TrimSpace(protocol.DefaultCaptainRolePrompt) {
						st.Preferences.CaptainPrompt = ""
						ss.CaptainPromptDraft = protocol.DefaultCaptainRolePrompt
					} else {
						st.Preferences.CaptainPrompt = trimmed
					}
					persistPrefs(st)
					st.PushToast(state.ToastSuccess, "Captain prompt saved", "Applied to Captain threads")
				}).Label("Save Captain prompt")
			})
		})
		const captainEmptyNote = "_No custom Captain prompt set. Leave blank to restore the built-in Captain orchestration prompt._"
		if ss.CaptainPromptMode == 0 {
			renderPromptPreviewBox("inst-captain-preview-box", "inst-captain-preview-md", ss.CaptainPromptDraft, captainEmptyNote)
		} else {
			ui.TextArea(c.Key("inst-captain-body"), &ss.CaptainPromptDraft).
				FillWidth().
				Height(180).
				Placeholder("Captain orchestration prompt...").
				Label("Captain prompt")
			theme.Divider(c)
			setFieldLabel(c, "Live Preview")
			renderPromptPreviewBox("inst-captain-live-preview-box", "inst-captain-live-preview-md", ss.CaptainPromptDraft, captainEmptyNote)
		}
	})

	// Crew prompt editor
	setBox(c, "inst-crew-prompt-card").Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(theme.Space8).Wrap().Children(func() {
			ui.Column(c).Grow(1).Gap(theme.Space2).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(theme.Space6).Children(func() {
					theme.BodyStrong.Apply(ui.Text(c, "Crew prompt")).TextColor(pal.Text)
					if strings.TrimSpace(st.Preferences.CrewPrompt) != "" {
						theme.TonalChip(c, theme.ToneAccent, "Custom")
					} else {
						theme.NeutralChip(c, "Default")
					}
				})
				theme.Small.Apply(ui.Text(c, "System prompt injected for Crew worker threads spawned by a Captain.")).TextColor(pal.TextSecondary)
			})
			ui.Row(c).AlignItems(ui.Center).Gap(theme.Space6).Shrink(0).Children(func() {
				theme.Segmented(c.Key("inst-crew-mode"), &ss.CrewPromptMode, "Preview", "Edit").
					Label("Crew prompt view mode")
				setButton(c, "inst-crew-reset", "arrow.counterclockwise", "Reset to default", false, func() {
					st.Preferences.CrewPrompt = ""
					ss.CrewPromptDraft = protocol.DefaultCrewRolePrompt
					persistPrefs(st)
					st.PushToast(state.ToastInfo, "Crew prompt reset", "Restored built-in Crew worker prompt")
				}).Label("Reset Crew prompt to default")
				setAction(c, "inst-crew-save", theme.ButtonSecondary, "checkmark", "Save", func() {
					trimmed := strings.TrimSpace(ss.CrewPromptDraft)
					if trimmed == "" || trimmed == strings.TrimSpace(protocol.DefaultCrewRolePrompt) {
						st.Preferences.CrewPrompt = ""
						ss.CrewPromptDraft = protocol.DefaultCrewRolePrompt
					} else {
						st.Preferences.CrewPrompt = trimmed
					}
					persistPrefs(st)
					st.PushToast(state.ToastSuccess, "Crew prompt saved", "Applied to Crew threads")
				}).Label("Save Crew prompt")
			})
		})
		const crewEmptyNote = "_No custom Crew prompt set. Leave blank to restore the built-in Crew worker prompt._"
		if ss.CrewPromptMode == 0 {
			renderPromptPreviewBox("inst-crew-preview-box", "inst-crew-preview-md", ss.CrewPromptDraft, crewEmptyNote)
		} else {
			ui.TextArea(c.Key("inst-crew-body"), &ss.CrewPromptDraft).
				FillWidth().
				Height(140).
				Placeholder("Crew worker prompt...").
				Label("Crew prompt")
			theme.Divider(c)
			setFieldLabel(c, "Live Preview")
			renderPromptPreviewBox("inst-crew-live-preview-box", "inst-crew-live-preview-md", ss.CrewPromptDraft, crewEmptyNote)
		}
	})
}

func (p *Pages) renderSettingsThreads(c *ui.Context, st *state.AppState, q string) {
	ss := &p.Settings
	if !ss.ArchiveIdleLoaded {
		ss.ArchiveIdleLoaded = true
		if days, ok := st.Preferences.CompactAtOverrides["archive_idle_days"]; ok && days > 0 {
			ss.ArchiveIdleDays = strconv.FormatInt(days, 10)
		}
	}
	setGroupTitle(c, "Thread behavior", nil)
	setCard(c, "set-threads-card", func() {
		settingRowItem(c, "th-title-prompt", "Title generation instructions", "Custom prompt guidance used when auto-naming local threads.", "title generation prompt", q, func() {
			setField(c.Key("set-title-prompt"), &st.Preferences.TitlePrompt).Width(260).Placeholder("Concise 3-5 word imperative title")
		})
		settingRowItem(c, "th-idle-arch", "Archive idle threads (days)", "Automatically archive settled threads older than this many days.", "archive idle policy threads", q, func() {
			setField(c.Key("set-idle-days"), &ss.ArchiveIdleDays).Width(90).Placeholder("30")
		})
		settingRowItem(c, "th-subagents", "Switch to existing thread tab", "Focus an already-open tab instead of duplicating when clicking a thread.", "subagent tab switch thread", q, func() {
			if ui.Switch(c.Key("set-switch-tab"), &st.Preferences.SwitchExistingTab).Changed() {
				persistPrefs(st)
			}
		})
	})
	ui.Row(c).FillWidth().Justify(ui.End).Children(func() {
		setPrimaryButton(c, "set-th-save", "checkmark", "Save Thread Settings", func() {
			if days, err := strconv.ParseInt(strings.TrimSpace(ss.ArchiveIdleDays), 10, 64); err == nil && days > 0 {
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

func (p *Pages) renderSettingsGit(c *ui.Context, st *state.AppState, q string) {
	setGroupTitle(c, "Commit & branch defaults", nil)
	setCard(c, "set-git-card", func() {
		settingRowItem(c, "git-author", "Commit author name", "Default git author name for commits made from Nova.", "git author commit name", q, func() {
			setField(c.Key("set-git-name"), &st.Preferences.UserName).Width(220).Placeholder("Your Name")
		})
		settingRowItem(c, "git-email", "Commit author email", "Default git author email for commits.", "git email commit", q, func() {
			setField(c.Key("set-git-email"), &st.Preferences.UserEmail).Width(220).Placeholder("you@example.com")
		})
		settingRowItem(c, "git-branch-pref", "Branch prefix", "Prefix prepended to Nova-created worktree branches (e.g. nova/ or feat/).", "git branch prefix", q, func() {
			setField(c.Key("set-git-branch-pref"), &st.Preferences.BranchPref).Width(160).Placeholder("glitched-nova/")
		})
		settingRowItem(c, "git-sign", "Sign commits (GPG / SSH)", "Pass -S when committing from Nova.", "git sign gpg ssh", q, func() {
			if ui.Switch(c.Key("set-git-sign"), &st.Preferences.GitSign).Changed() {
				persistPrefs(st)
			}
		})
	})
	ui.Row(c).FillWidth().Justify(ui.End).Children(func() {
		setPrimaryButton(c, "set-git-save", "checkmark", "Save Git Settings", func() {
			persistPrefs(st)
			st.PushToast(state.ToastSuccess, "Saved", "Git & PR settings updated")
		})
	})
}

// --- 12. Issue States ---

func (p *Pages) renderSettingsIssueStates(c *ui.Context, st *state.AppState, q string) {
	pal := theme.Current(c)
	ss := &p.Settings

	settingRowCard(c, "iss-prefix", "Issue code prefix", "Short uppercase code prefix for local issues (e.g. CAP -> CAP-12).", "issue prefix code kanban", q, func() {
		setField(c.Key("set-iss-prefix"), &st.Preferences.IssuePrefix).Width(110).Placeholder("CAP")
		setButton(c, "set-iss-pref-save", "checkmark", "Save", false, func() {
			st.Preferences.IssuePrefix = strings.ToUpper(strings.TrimSpace(st.Preferences.IssuePrefix))
			persistPrefs(st)
			st.PushToast(state.ToastSuccess, "Prefix updated", st.Preferences.IssuePrefix)
		})
	})

	setBox(c, "iss-states-crud").Children(func() {
		setBoxHeader(c, "Kanban Workflow States", "", nil)
		if len(st.IssueStates) == 0 {
			renderIssueStatesLoading(c)
			return
		}

		setRows(c, "ist-rows", func() {
			for i := range st.IssueStates {
				idx := i
				stDef := st.IssueStates[idx]
				col := stateColor(pal, stDef)
				setListItem(c, "set-ist-"+stDef.ID).
					Children(func() {
						ui.Row(c).AlignItems(ui.Center).Gap(theme.Space8).Children(func() {
							theme.Dot(c, col)
							if ss.EditingStateID == stDef.ID {
								setField(c.Key("ist-edit-in-"+stDef.ID), &ss.EditingStateName).Width(160)
								setAction(c, "ist-edit-save-"+stDef.ID, theme.ButtonSecondary, "checkmark", "Save", func() {
									newName := strings.TrimSpace(ss.EditingStateName)
									if newName == "" {
										ss.EditingStateID = ""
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
											if st.IssueStates[j].ID == stDef.ID {
												if saved.ID != "" {
													st.IssueStates[j] = saved
												} else {
													st.IssueStates[j].Name = newName
												}
												break
											}
										}
										ss.EditingStateID = ""
										st.PushToast(state.ToastSuccess, "Issue state updated", newName)
									})
								})
							} else {
								theme.BodyStrong.Apply(ui.Text(c, stDef.Name)).TextColor(pal.Text)
							}
							theme.Label(c, theme.Small, string(stDef.Category), pal.TextMuted)
						})
						ui.Row(c).AlignItems(ui.Center).Gap(theme.Space4).Children(func() {
							if ss.EditingStateID != stDef.ID {
								setAction(c, "ist-edit-"+stDef.ID, theme.ButtonGhost, "square.and.pencil", "Edit", func() {
									ss.EditingStateID = stDef.ID
									ss.EditingStateName = stDef.Name
								})
							}
							if idx > 0 {
								setAction(c, "ist-up-"+stDef.ID, theme.ButtonGhost, "", "↑", func() {
									st.IssueStates[idx-1], st.IssueStates[idx] = st.IssueStates[idx], st.IssueStates[idx-1]
									normalizeIssueStatePositions(st.IssueStates)
									persistIssueStateOrder(st)
								})
							}
							if idx < len(st.IssueStates)-1 {
								setAction(c, "ist-dn-"+stDef.ID, theme.ButtonGhost, "", "↓", func() {
									st.IssueStates[idx+1], st.IssueStates[idx] = st.IssueStates[idx], st.IssueStates[idx+1]
									normalizeIssueStatePositions(st.IssueStates)
									persistIssueStateOrder(st)
								})
							}
							if len(st.IssueStates) > 1 {
								delID := stDef.ID
								theme.IconButton(c.Key("ist-del-"+delID), "xmark", "Delete state", false).OnClick(func() {
									runRPC(st, func(ctx context.Context) error {
										return st.Backend.Call(ctx, protocol.MethodIssueStateDelete, protocol.IDParams{ID: delID}, nil)
									}, func(err error) {
										if err != nil {
											st.PushToast(state.ToastError, "Delete state failed", err.Error())
											return
										}
										st.IssueStates = slices.DeleteFunc(st.IssueStates, func(s protocol.IssueState) bool { return s.ID == delID })
										normalizeIssueStatePositions(st.IssueStates)
									})
								})
							}
						})
					})
			}
		})

		// Add new state row
		ui.Row(c).FillWidth().Gap(theme.Space8).AlignItems(ui.Center).Children(func() {
			setField(c.Key("ist-new-name"), &ss.NewStateName).Grow(1).Placeholder("New state name (e.g. In Review)")
			theme.Segmented(c.Key("ist-new-cat"), &ss.NewStateCat, "Backlog", "Unstarted", "Started", "Done", "Canceled").Label("Category")
			setPrimaryButton(c, "ist-new-add", "plus", "Add State", func() {
				name := strings.TrimSpace(ss.NewStateName)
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
					Category: cats[ss.NewStateCat],
					Color:    nonEmpty(ss.NewStateHex, "#6366F1"),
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
					ss.NewStateName = ""
					st.PushToast(state.ToastSuccess, "Issue state created", saved.Name)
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

// --- 13. Usage & Cost Dashboard (MyGo v0.10.0 ui/chart) ---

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
			return
		}
		copySum := summary
		st.Usage = &copySum
	})
}

func (p *Pages) renderSettingsUsage(c *ui.Context, st *state.AppState, q string) {
	pal := theme.Current(c)
	ss := &p.Settings

	if st.Usage == nil && !ss.UsageFetched && !ss.UsageLoading {
		fetchUsageSummary(st, ss, false)
	}
	// Auto-refresh the charts while the page is in front.
	now := time.Now()
	if c.WindowActive() && ss.UsageFetched && !ss.UsageLoading && now.Sub(ss.UsageFetchedAt) >= state.RateLimitPollInterval {
		fetchUsageSummary(st, ss, true)
	}
	// Come back when the charts are next due; the poll above runs then.
	// Overdue only while the window is inactive; activating it redraws anyway.
	if ss.UsageFetched {
		wait := ss.UsageFetchedAt.Add(state.RateLimitPollInterval).Sub(now)
		if wait <= 0 {
			wait = state.RateLimitPollInterval
		}
		c.After(wait)
	}
	st.PollRateLimits(now, c.WindowActive(), false)
	renderSubscriptionLimits(c, st, now)

	usage := st.Usage
	if usage == nil || (usage.TotalRuns == 0 && usage.TotalTokens == 0 && len(usage.ByDay) == 0) {
		theme.EmptyState(c, "chart.bar", "No usage recorded yet", "Run a local agent thread or automation to see token consumption, activity trends, and estimated model cost.", func() {
			setButton(c, "usage-empty-refresh", "arrow.clockwise", "Refresh Usage", false, func() {
				fetchUsageSummary(st, ss, true)
			})
		})
		return
	}

	// Summary KPI cards
	setGroupTitle(c, "Activity", nil)
	ui.Row(c.Key("usage-kpis")).FillWidth().Gap(theme.Space12).Children(func() {
		renderUsageKPI(c, "kpi-runs", "Total Runs", fmt.Sprintf("%d", usage.TotalRuns), "Local CLI turns")
		renderUsageKPI(c, "kpi-tokens", "Total Tokens", formatCompactNumber(usage.TotalTokens), fmt.Sprintf("In %s · Out %s", formatCompactNumber(usage.InputTokens), formatCompactNumber(usage.OutputTokens)))
		costSub := "Local BYOK / CLI estimate"
		if usage.UnpricedRuns > 0 {
			costSub = fmt.Sprintf("Excludes %d unpriced runs (e.g. Codex)", usage.UnpricedRuns)
		}
		renderUsageKPI(c, "kpi-cost", "Estimated Cost", formatUsageCost(usage.EstimatedCostUSD, usage.TotalRuns, usage.UnpricedRuns), costSub)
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
			theme.Tabular(theme.Label(c, theme.Small, tk.Label, pal.TextFaint)).NoWrap()
		}

		// Chart 1: daily tokens as bars.
		setBox(c, "usage-tokens-chart-card").Children(func() {
			setBoxHeader(c, "Daily Token Consumption", "", func() {
				if ss.SelectedDayIdx >= 0 && ss.SelectedDayIdx < len(days) {
					sel := days[ss.SelectedDayIdx]
					theme.NeutralChip(c, fmt.Sprintf("%s: %s tokens (%s)", nonEmpty(sel.Label, sel.Key), formatCompactNumber(sel.TotalTokens), formatUsageCost(sel.EstimatedCostUSD, sel.Runs, sel.UnpricedRuns)))
				}
			})

			xBand := chart.NewBand(labels...).Padding(0.30, 0.15)
			yLinear := chart.NewLinear(0, maxTokens).Nice(4)
			yLinear.Format = func(v float64) string { return formatCompactNumber(int64(v)) }

			xs := make([]float32, len(days))
			for i := range days {
				xs[i] = xBand.At(i)
			}

			chart.Plot(c.Key("usage-bar-plot"), chart.Axes{
				Left:   yLinear.Ticks(4),
				Bottom: xBand.Ticks(),
				Label:  tickLabel,
			}, func(area ui.Element) {
				area.Draw(func(painter *ui.Painter, r ui.Rect) {
					for _, tk := range yLinear.Ticks(4) {
						yy := chart.Y(r, tk.At)
						painter.Line(r.X, yy, r.X+r.W, yy, theme.HairlineWidth, pal.Hairline)
					}
				})
				chart.Select(c, area, &ss.SelectedDayIdx, xs, func(i int) string {
					return fmt.Sprintf("%s: %s tokens", labels[i], formatCompactNumber(int64(tokenVals[i])))
				})
				for i, v := range tokenVals {
					barCol := pal.Accent.Alpha(0.85)
					if i == ss.SelectedDayIdx {
						barCol = pal.Accent
					}
					chart.Rect(c, xBand.Band(i), yLinear.Span(0, v)).
						Background(barCol).
						Radius(theme.KbdRadius)
				}
				if idx := ss.SelectedDayIdx; idx >= 0 && idx < len(xs) {
					chart.RuleX(c, xs[idx], theme.HairlineWidth).Background(pal.BorderStrong)
				}
			}).FillWidth().Height(190).Gap(theme.Space8)
		})

		// Chart 2: daily runs as a line over a soft area.
		setBox(c, "usage-runs-chart-card").Children(func() {
			setBoxHeader(c, "Agent Run Activity Trend", "", nil)

			xBand := chart.NewBand(labels...).Padding(0.25, 0.15)
			yRuns := chart.NewLinear(0, maxRuns).Nice(4)
			xs := make([]float32, len(days))
			ys := make([]float32, len(days))
			for i, v := range runVals {
				xs[i] = xBand.At(i)
				ys[i] = yRuns.At(v)
			}
			line := pal.Tone(theme.ToneInfo).Solid

			chart.Plot(c.Key("usage-line-plot"), chart.Axes{
				Left:   yRuns.Ticks(4),
				Bottom: xBand.Ticks(),
				Label:  tickLabel,
			}, func(area ui.Element) {
				area.Draw(func(painter *ui.Painter, r ui.Rect) {
					for _, tk := range yRuns.Ticks(4) {
						yy := chart.Y(r, tk.At)
						painter.Line(r.X, yy, r.X+r.W, yy, theme.HairlineWidth, pal.Hairline)
					}
					if len(xs) >= 2 {
						painter.FillPath(chart.Area(r, xs, nil, ys, chart.CurveMonotone), line.Alpha(0.12))
						painter.StrokePath(chart.Line(r, xs, ys, chart.CurveMonotone), 2, line)
					}
				})
				for i := range xs {
					chart.Point(c, xs[i], ys[i], 7, 7).Radius(theme.PillRadius).Background(line).Border(2, pal.Card)
				}
			}).FillWidth().Height(165).Gap(theme.Space8)
		})
	}

	// Breakdown by model, in fixed right-aligned columns.
	if len(usage.ByModel) > 0 {
		setBox(c, "usage-by-model").Children(func() {
			setBoxHeader(c, "Breakdown by Model", "", nil)
			setRows(c, "usage-by-model-rows", func() {
				for _, bm := range usage.ByModel {
					setListItem(c, "umod-"+bm.Key).MinHeight(theme.RowHeight).Padding(theme.Space4, 0).Children(func() {
						theme.Label(c, theme.BodyStrong, nonEmpty(bm.Label, bm.Key), ui.Color{}).SingleLine().Grow(1).Shrink(1).MinWidth(0)
						ui.Row(c).Gap(theme.Space16).AlignItems(ui.Center).Shrink(0).Children(func() {
							usageCell(c, fmt.Sprintf("%d runs", bm.Runs), pal.TextMuted, 72)
							usageCell(c, formatCompactNumber(bm.TotalTokens)+" tok", pal.TextSecondary, 88)
							usageCell(c, formatUsageCost(bm.EstimatedCostUSD, bm.Runs, bm.UnpricedRuns), pal.Text, 72)
						})
					})
				}
			})
		})
	}
}

// usageCell is one right-aligned tabular column of the model breakdown.
func usageCell(c *ui.Context, text string, col ui.Color, width float32) {
	theme.Tabular(theme.Label(c, theme.Small, text, col)).SingleLine().Width(width).TextAlign(ui.End)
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

func renderUsageKPI(c *ui.Context, key, title, value, sub string) {
	pal := theme.Current(c)
	theme.CardSurface(ui.Column(c.Key(key)), pal).
		Grow(1).
		Basis(0).
		Padding(theme.Space16).
		Gap(theme.Space4).
		Children(func() {
			theme.Label(c, theme.Caption, title, pal.TextMuted)
			theme.Tabular(theme.Label(c, theme.Heading, value, ui.Color{})).SingleLine()
			theme.Label(c, theme.Small, sub, pal.TextMuted).SingleLine()
		})
}
