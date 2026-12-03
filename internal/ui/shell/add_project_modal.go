package shell

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type addProjectModalStateKey struct{}

// addProjectModalState holds per-open modal state in ui.Local on the DialogBase
// panel. Strictly plain Go data (zero transient MyGo ui.* build values).
type addProjectModalState struct {
	OpenSeq uint64
	HostID  string
	TabIdx  int

	// Clone destination directory (Local Mac & Remote VPS)
	CloneBaseDir          string
	EditingCloneBaseDir   bool
	BrowsingRemoteCloneTo bool

	// GitHub tab
	GHQuery          string
	GHLastFetchedQ   string
	GHHasFetched     bool
	GHLoading        bool
	GHSeq            uint64
	GHDebounceGen    uint64
	GHRepos          []protocol.GitHubRepo
	GHAvailable      bool
	GHAuthenticated  bool
	GHAccount        string
	GHError          string
	GHBusyKey        string

	// Folder tab
	FolderPath          string
	FolderName          string
	FolderInitGit       bool
	ApplySuggestedSetup bool
	FolderLastInsp      string
	FolderInspectSeq    uint64
	FolderDebounce      uint64
	FolderInspecting    bool
	FolderInsp          *protocol.ProjectInspectDirResult
	FolderInspErr       string
	FolderSubmitting    bool
	FolderError         string

	// Auto-discovered checkouts (Folder tab)
	CheckoutsLoaded  bool
	CheckoutsLoading bool
	CheckoutsSeq     uint64
	Checkouts        []protocol.CheckoutInfo
	CheckoutsFilter  string
	CheckoutBusyPath string

	// Remote folder browser (Folder tab & clone-folder picker on Remote VPS)
	BrowseLoaded     bool
	BrowseLoading    bool
	BrowseSeq        uint64
	BrowsePath       string
	BrowseParentPath string
	BrowseHomePath   string
	BrowseQuickRoots []string
	BrowseEntries    []protocol.ProjectDirEntry
	BrowseError      string

	// Git URL tab
	URLInput  string
	URLName   string
	URLBranch string
	URLBusy   bool
	URLError  string

	ActionError string
}

// AddProjectDialog renders Nova's unified frosted Add Project modal whenever
// st.AddProjectModal.Open is true. Mounted right after NewCaptainDialog in
// RootView so opening "+ Add project…" from inside New Captain floats cleanly
// on top of it.
func AddProjectDialog(c *ui.Context, st *state.AppState) ui.Element {
	if st == nil || !st.AddProjectModal.Open {
		return ui.Element{}
	}

	pal := theme.Current(c)
	hostID := st.AddProjectModal.HostID
	isCloud := st.IsCloudProviderHost(hostID)
	isLocalMac := st.IsLocalMacHost(hostID)
	isRemoteVPS := !isCloud && !isLocalMac

	dlg := ui.DialogBase(c.Key("add-project-modal"), &st.AddProjectModal.Open, func(backdrop, panel ui.Element) {
		backdrop.Background(ui.RGBA(0, 0, 0, 0.48)).Center().Padding(24)
		panel.
			Width(580).
			MaxHeight(640).
			Radius(theme.PanelRadius).
			Padding(18).
			Gap(12).
			Shadow(0, 16, 40, 0, ui.RGBA(0, 0, 0, 0.28)).
			Clip()
		theme.Frosted(c, panel, pal)

		ms := ui.Local(panel, addProjectModalStateKey{}, func() addProjectModalState {
			return addProjectModalState{
				GHAvailable:     true,
				GHAuthenticated: true,
			}
		})

		// Reset cleanly whenever OpenAddProjectModal opens a fresh session.
		if ms.OpenSeq != st.AddProjectModal.OpenSeq {
			resetAddProjectModalState(ms, st, hostID, isCloud)
		}

		// Header: Title + Host pill + close button
		ui.Row(c.Key("add-proj-header")).
			FillWidth().
			AlignItems(ui.Center).
			Justify(ui.SpaceBetween).
			Gap(8).
			Shrink(0).
			Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
					theme.Icon(c, "folder.badge.plus", 15, pal.Accent)
					ui.Text(c, "Add Project").FontSize(15).FontWeight(600).TextColor(pal.Text).SingleLine()

					hostIcon := "laptopcomputer"
					if pid, ok := state.ParseCloudProviderHostID(hostID); ok {
						hostIcon = state.SandboxProviderIcon(pid)
					} else if h, ok := st.HostByID(hostID); ok && h.Kind == protocol.HostKindSandbox {
						if h.Sandbox != nil {
							hostIcon = state.SandboxProviderIcon(h.Sandbox.ProviderID)
						} else {
							hostIcon = "cloud"
						}
					} else if isRemoteVPS {
						hostIcon = "server.rack"
					}
					hostLabel := st.HostDisplayName(hostID)
					if hostLabel == "" {
						hostLabel = "Local Mac"
					}
					theme.Pill(c, hostIcon, hostLabel, pal.TextSecondary, pal.Surface)
				})

				theme.IconButton(c.Key("add-proj-close"), "xmark", "Close Add Project", false).
					OnClick(func() {
						st.CloseAddProjectModal()
					})
			})

		// Segmented tabs
		ui.Row(c.Key("add-proj-tab-row")).FillWidth().Shrink(0).Children(func() {
			if isCloud {
				if ms.TabIdx < 0 || ms.TabIdx > 1 {
					ms.TabIdx = 0
				}
				ui.Segmented(c.Key("add-proj-tabs-cloud"), &ms.TabIdx, "GitHub", "Git URL").
					Label("Add project source")
			} else {
				if ms.TabIdx < 0 || ms.TabIdx > 2 {
					ms.TabIdx = 1
				}
				ui.Segmented(c.Key("add-proj-tabs"), &ms.TabIdx, "GitHub", "Folder", "Git URL").
					Label("Add project source")
			}
		})

		tab := activeAddProjectTab(isCloud, ms.TabIdx)

		// Scrollable body with right gutter so vertical scrollbar never overlaps buttons
		ui.Scroll(c.Key("add-proj-body-"+tab)).
			Grow(1).
			FillWidth().
			Children(func() {
				ui.Column(c.Key("add-proj-body-inner-"+tab)).
					FillWidth().
					Padding(0, 14, 0, 0).
					Gap(10).
					Children(func() {
						switch tab {
						case "github":
							renderAddProjectGitHubTab(c, st, ms, hostID, isCloud, isLocalMac)
						case "folder":
							renderAddProjectFolderTab(c, st, ms, hostID, isLocalMac)
						case "url":
							renderAddProjectURLTab(c, st, ms, hostID, isCloud, isLocalMac)
						}
					})
			})

		if ms.ActionError != "" {
			ui.Row(c.Key("add-proj-action-err")).
				FillWidth().
				Padding(8, 10).
				Radius(8).
				Background(pal.DangerSoft).
				Border(theme.HairlineWidth, pal.Danger.Alpha(0.35)).
				AlignItems(ui.Center).
				Gap(8).
				Shrink(0).
				Children(func() {
					theme.Icon(c, "exclamationmark.triangle", 13, pal.Danger).Shrink(0)
					ui.Text(c, ms.ActionError).FontSize(12).TextColor(pal.Danger).Grow(1)
				})
		}
	})

	// If DialogBase dismissed on Escape or backdrop click, clear modal callback state.
	if !st.AddProjectModal.Open {
		st.CloseAddProjectModal()
	}
	return dlg
}

func resetAddProjectModalState(ms *addProjectModalState, st *state.AppState, hostID string, isCloud bool) {
	tabIdx := 1 // Default to Folder on Local Mac / Remote VPS
	initial := strings.ToLower(strings.TrimSpace(st.AddProjectModal.InitialTab))
	if isCloud {
		tabIdx = 0 // Default to GitHub on Cloud
		if initial == "url" {
			tabIdx = 1
		}
	} else {
		switch initial {
		case "github":
			tabIdx = 0
		case "folder":
			tabIdx = 1
		case "url":
			tabIdx = 2
		}
	}
	*ms = addProjectModalState{
		OpenSeq:         st.AddProjectModal.OpenSeq,
		HostID:          hostID,
		TabIdx:          tabIdx,
		CloneBaseDir:    strings.TrimSpace(st.Preferences.CloneFolder),
		GHAvailable:     true,
		GHAuthenticated: true,
	}
}

func activeAddProjectTab(isCloud bool, tabIdx int) string {
	if isCloud {
		if tabIdx == 1 {
			return "url"
		}
		return "github"
	}
	switch tabIdx {
	case 0:
		return "github"
	case 2:
		return "url"
	default:
		return "folder"
	}
}

func addProjectRPCHostID(st *state.AppState, hostID string) string {
	if st == nil || st.IsCloudProviderHost(hostID) || st.IsLocalMacHost(hostID) {
		return ""
	}
	trimmed := strings.TrimSpace(hostID)
	if trimmed == "" || trimmed == "local" {
		return ""
	}
	return trimmed
}

func findExistingProjectForModal(st *state.AppState, hostID, rootPath, repoRef string) (protocol.Project, bool) {
	if st == nil {
		return protocol.Project{}, false
	}
	existing, ok := st.FindExistingProject(hostID, rootPath, repoRef)
	if !ok {
		return protocol.Project{}, false
	}
	// On non-cloud hosts, a cloud-only project record (empty RootPath) cannot be
	// opened locally, so only treat records with a concrete RootPath as added.
	if !st.IsCloudProviderHost(hostID) && strings.TrimSpace(rootPath) == "" && strings.TrimSpace(existing.RootPath) == "" {
		return protocol.Project{}, false
	}
	return existing, true
}

func finishAddProjectSelection(st *state.AppState, proj protocol.Project) {
	if st == nil {
		return
	}
	if proj.ID != "" {
		st.UpsertProject(proj)
	}
	cb := st.AddProjectModal.OnCreated
	st.CloseAddProjectModal()
	if cb != nil {
		cb(proj)
	}
}

// --- GitHub Tab ---

func renderAddProjectGitHubTab(c *ui.Context, st *state.AppState, ms *addProjectModalState, hostID string, isCloud, isLocalMac bool) {
	pal := theme.Current(c)

	// Auto-fetch recent repos once when opening the GitHub tab.
	if !ms.GHHasFetched && !ms.GHLoading {
		fetchGitHubReposForModal(st, ms, hostID, "")
	}

	// Search bar
	ui.Row(c.Key("add-proj-gh-search-row")).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
		inp := ui.TextInput(c.Key("add-proj-gh-query"), &ms.GHQuery).
			Grow(1).
			Height(32).
			Padding(0, 10).
			Placeholder("Search GitHub repositories or paste owner/repo…").
			Label("Search GitHub repositories")
		if inp.Changed() {
			scheduleGitHubSearch(st, ms, hostID)
		}
		if inp.Submitted() {
			fetchGitHubReposForModal(st, ms, hostID, strings.TrimSpace(ms.GHQuery))
		}

		searchLbl := "Search"
		if strings.TrimSpace(ms.GHQuery) == "" {
			searchLbl = "Refresh"
		}
		btn := ui.Button(c.Key("add-proj-gh-search-btn"), searchLbl).
			Height(30).
			Padding(0, 10).
			FontSize(12).
			Label("Search GitHub")
		if ms.GHLoading {
			btn.Disabled(true)
		}
		btn.OnClick(func() {
			fetchGitHubReposForModal(st, ms, hostID, strings.TrimSpace(ms.GHQuery))
		})
	})

	if ms.GHAccount != "" && ms.GHAuthenticated {
		ui.Row(c.Key("add-proj-gh-acct")).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
			theme.Icon(c, "person.crop.circle", 12, pal.TextMuted)
			ui.Text(c, "GitHub account: @"+ms.GHAccount).FontSize(11.5).TextColor(pal.TextMuted).SingleLine()
		})
	}

	// Clone destination bar (Local Mac & Remote VPS, NOT Cloud)
	if !isCloud {
		renderCloneDestinationBar(c, st, ms, hostID, isLocalMac, "gh")
	}

	// Inline banner if gh CLI is unavailable or unauthenticated
	if ms.GHHasFetched && (!ms.GHAvailable || !ms.GHAuthenticated) {
		errMsg := strings.TrimSpace(ms.GHError)
		if errMsg == "" {
			if !ms.GHAvailable {
				errMsg = "GitHub CLI (gh) is not installed on this host."
			} else {
				errMsg = "GitHub CLI (gh) is not authenticated. Run `gh auth login` or add by Git URL."
			}
		}
		ui.Column(c.Key("add-proj-gh-auth-banner")).
			FillWidth().
			Padding(10, 12).
			Radius(theme.CardRadius).
			Background(pal.Amber.Alpha(0.10)).
			Border(theme.HairlineWidth, pal.Amber.Alpha(0.32)).
			Gap(8).
			Children(func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
					theme.Icon(c, "exclamationmark.triangle", 14, pal.Amber).Shrink(0)
					ui.Text(c, errMsg).FontSize(12).TextColor(pal.Text).Grow(1)
				})
				ui.Row(c).FillWidth().Justify(ui.End).Children(func() {
					ui.Button(c.Key("add-proj-gh-use-url"), "Use Git URL instead").
						Height(26).
						Padding(0, 10).
						FontSize(12).
						OnClick(func() {
							q := strings.TrimSpace(ms.GHQuery)
							if looksLikeGitRepoRef(q) {
								ms.URLInput = q
							}
							if isCloud {
								ms.TabIdx = 1
							} else {
								ms.TabIdx = 2
							}
						})
				})
			})
	} else if ms.GHError != "" && len(ms.GHRepos) == 0 {
		ui.Row(c.Key("add-proj-gh-err")).
			FillWidth().
			Padding(8, 10).
			Radius(8).
			Background(pal.DangerSoft).
			AlignItems(ui.Center).
			Gap(8).
			Children(func() {
				theme.Icon(c, "exclamationmark.triangle", 13, pal.Danger).Shrink(0)
				ui.Text(c, ms.GHError).FontSize(12).TextColor(pal.Danger).Grow(1)
			})
	}

	// Filter already-loaded repos immediately while typing
	trimmedQ := strings.TrimSpace(ms.GHQuery)
	filtered := filterGitHubRepos(ms.GHRepos, trimmedQ, ms.GHLastFetchedQ)

	// Smart paste fallback when query looks like a Git URL or owner/repo and isn't already listed
	if looksLikeGitRepoRef(trimmedQ) && !hasMatchingGitHubRepo(filtered, trimmedQ) {
		renderSmartPasteRepoRow(c, st, ms, hostID, trimmedQ, isCloud)
	}

	if ms.GHLoading && len(filtered) == 0 {
		ui.Row(c.Key("add-proj-gh-loading")).
			FillWidth().
			Padding(20, 12).
			Center().
			Gap(8).
			Children(func() {
				theme.Spinner(c, 14, pal.Accent)
				ui.Text(c, "Loading GitHub repositories…").FontSize(12.5).TextColor(pal.TextMuted)
			})
		return
	}

	if len(filtered) == 0 {
		if ms.GHHasFetched && ms.GHAvailable && ms.GHAuthenticated {
			ui.Column(c.Key("add-proj-gh-empty")).
				FillWidth().
				Padding(20, 12).
				Center().
				Gap(4).
				Children(func() {
					ui.Text(c, "No matching repositories").FontSize(13).FontWeight(500).TextColor(pal.Text)
					ui.Text(c, "Try another search query or paste owner/repo directly.").FontSize(12).TextColor(pal.TextMuted)
				})
		}
		return
	}

	ui.Column(c.Key("add-proj-gh-list")).FillWidth().Gap(6).Children(func() {
		for _, repo := range filtered {
			r := repo
			renderGitHubRepoRow(c, st, ms, hostID, r, isCloud)
		}
	})
}

func renderSmartPasteRepoRow(c *ui.Context, st *state.AppState, ms *addProjectModalState, hostID, query string, isCloud bool) {
	pal := theme.Current(c)
	existing, isDup := findExistingProjectForModal(st, hostID, "", query)
	busy := ms.GHBusyKey == "paste:"+query

	ui.Row(c.Key("add-proj-gh-smart-paste")).
		FillWidth().
		Padding(10, 12).
		Radius(theme.CardRadius).
		Background(pal.AccentSoft).
		Border(theme.HairlineWidth, pal.Accent.Alpha(0.35)).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(10).
		Children(func() {
			ui.Column(c).Grow(1).Gap(2).Children(func() {
				ui.Text(c, query).FontSize(13).FontWeight(500).TextColor(pal.Text).SingleLine()
				sub := "Direct repository reference"
				if pid, ok := state.ParseCloudProviderHostID(hostID); ok {
					if state.SandboxProviderIsLocal(pid) {
						sub = "Add directly for Docker sandboxes"
					} else {
						sub = "Add directly for Cloud sandboxes"
					}
				} else if ms.CloneBaseDir != "" {
					sub = "Clone into " + ms.CloneBaseDir
				}
				ui.Text(c, sub).FontSize(11.5).TextColor(pal.TextMuted).SingleLine()
			})

			if isDup {
				ui.Row(c).AlignItems(ui.Center).Gap(6).Shrink(0).Children(func() {
					theme.Badge(c, "Added", pal.Success, pal.SuccessSoft)
					ui.Button(c.Key("add-proj-paste-select"), "Select").
						Height(26).
						Padding(0, 10).
						FontSize(12).
						OnClick(func() {
							finishAddProjectSelection(st, existing)
						})
				})
			} else {
				lbl := "Clone " + query
				if isCloud {
					lbl = "Add " + query
				}
				if busy {
					lbl = "Working…"
				}
				btn := ui.PrimaryButton(c.Key("add-proj-paste-go"), lbl).
					Height(26).
					Padding(0, 10).
					FontSize(12)
				if busy || ms.GHBusyKey != "" {
					btn.Disabled(true)
				}
				btn.OnClick(func() {
					if ms.GHBusyKey != "" {
						return
					}
					repoName := deriveModalRepoName(query, "")
					if isCloud {
						addCloudProjectFromModal(st, ms, "paste:"+query, repoName, normalizeDirectCloneURL(query), "")
					} else {
						cloneAndAddProjectFromModal(st, ms, hostID, "paste:"+query, query, repoName, ms.CloneBaseDir, "")
					}
				})
			}
		})
}

func renderGitHubRepoRow(c *ui.Context, st *state.AppState, ms *addProjectModalState, hostID string, repo protocol.GitHubRepo, isCloud bool) {
	pal := theme.Current(c)
	existing, isDup := findExistingProjectForModal(st, hostID, "", repo.FullName)
	if !isDup && repo.CloneURL != "" {
		existing, isDup = findExistingProjectForModal(st, hostID, "", repo.CloneURL)
	}
	rowKey := "gh:" + repo.FullName
	rowBusy := ms.GHBusyKey == rowKey

	ui.Row(c.Key("add-proj-gh-row-"+repo.FullName)).
		FillWidth().
		Padding(9, 12).
		Radius(theme.CardRadius).
		Background(pal.Surface).
		Border(theme.HairlineWidth, pal.Border).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(10).
		Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
				// Name + Private/Archived/Fork badges
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Wrap().Children(func() {
					ui.Text(c, repo.FullName).FontSize(13).FontWeight(550).TextColor(pal.Text).SingleLine()
					if repo.Private {
						theme.Pill(c, "lock", "Private", pal.TextMuted, pal.Card)
					}
					if repo.Archived {
						theme.Badge(c, "Archived", pal.Warning, pal.WarningSoft)
					}
					if repo.Fork {
						theme.Badge(c, "Fork", pal.TextMuted, pal.Card)
					}
				})

				if desc := strings.TrimSpace(repo.Description); desc != "" {
					ui.Text(c, desc).FontSize(12).TextColor(pal.TextSecondary).SingleLine()
				}

				// Language, stars, relative updated time
				metaParts := make([]string, 0, 3)
				if repo.Language != "" {
					metaParts = append(metaParts, repo.Language)
				}
				if repo.Stars > 0 {
					metaParts = append(metaParts, fmt.Sprintf("★ %d", repo.Stars))
				}
				if !repo.UpdatedAt.IsZero() {
					metaParts = append(metaParts, state.FormatRelativeAgo(c.Now(), repo.UpdatedAt))
				}
				if len(metaParts) > 0 {
					ui.Text(c, strings.Join(metaParts, " · ")).
						FontSize(11).
						TextColor(pal.TextMuted).
						SingleLine()
				}
			})

			// Right action area
			ui.Row(c).AlignItems(ui.Center).Gap(6).Shrink(0).Children(func() {
				if isDup {
					theme.Badge(c, "Added", pal.Success, pal.SuccessSoft)
					ui.Button(c.Key("add-proj-gh-select-"+repo.FullName), "Select").
						Height(26).
						Padding(0, 10).
						FontSize(12).
						Tooltip("Select " + repo.FullName).
						OnClick(func() {
							finishAddProjectSelection(st, existing)
						})
					return
				}

				cloneURL := strings.TrimSpace(repo.CloneURL)
				if cloneURL == "" {
					cloneURL = normalizeDirectCloneURL(repo.FullName)
				}
				repoName := strings.TrimSpace(repo.Name)
				if repoName == "" {
					repoName = deriveModalRepoName(repo.FullName, "")
				}

				if isCloud {
					lbl := "Add"
					if rowBusy {
						lbl = "Adding…"
					}
					btn := ui.PrimaryButton(c.Key("add-proj-gh-add-"+repo.FullName), lbl).
						Height(26).
						Padding(0, 10).
						FontSize(12).
						Tooltip("Add " + repo.FullName)
					if ms.GHBusyKey != "" {
						btn.Disabled(true)
					}
					btn.OnClick(func() {
						if ms.GHBusyKey != "" {
							return
						}
						addCloudProjectFromModal(st, ms, rowKey, repoName, cloneURL, repo.DefaultBranch)
					})
				} else {
					lbl := "Clone & Add"
					if rowBusy {
						lbl = "Cloning…"
					}
					btn := ui.PrimaryButton(c.Key("add-proj-gh-clone-"+repo.FullName), lbl).
						Height(26).
						Padding(0, 10).
						FontSize(12).
						Tooltip("Clone & Add " + repo.FullName)
					if ms.GHBusyKey != "" {
						btn.Disabled(true)
					}
					btn.OnClick(func() {
						if ms.GHBusyKey != "" {
							return
						}
						cloneAndAddProjectFromModal(st, ms, hostID, rowKey, cloneURL, repoName, ms.CloneBaseDir, repo.DefaultBranch)
					})
				}
			})
		})
}

func renderCloneDestinationBar(c *ui.Context, st *state.AppState, ms *addProjectModalState, hostID string, isLocalMac bool, scope string) {
	pal := theme.Current(c)
	destLabel := strings.TrimSpace(ms.CloneBaseDir)
	if destLabel == "" {
		destLabel = "Default clone folder"
	}

	ui.Column(c.Key("add-proj-clone-dest-"+scope)).
		FillWidth().
		Padding(8, 10).
		Radius(theme.CardRadius).
		Background(pal.Surface).
		Border(theme.HairlineWidth, pal.Border).
		Gap(6).
		Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
				ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(6).Children(func() {
					theme.Icon(c, "folder", 12.5, pal.TextMuted).Shrink(0)
					ui.Text(c, "Clone into:").FontSize(12).TextColor(pal.TextMuted).Shrink(0).SingleLine()
					ui.Text(c, destLabel).Font("monospace").FontSize(11.5).TextColor(pal.Text).SingleLine()
				})

				ui.Button(c.Key("add-proj-clone-change-"+scope), "Change folder…").
					Height(24).
					Padding(0, 8).
					FontSize(11.5).
					OnClick(func() {
						if isLocalMac && st.OnBrowseFolder != nil {
							st.OnBrowseFolder(func(picked string) {
								if p := strings.TrimSpace(picked); p != "" {
									ms.CloneBaseDir = p
								}
							})
							return
						}
						ms.EditingCloneBaseDir = !ms.EditingCloneBaseDir
						if !ms.EditingCloneBaseDir {
							ms.BrowsingRemoteCloneTo = false
						}
					})
			})

			if ms.EditingCloneBaseDir {
				placeholder := "~/Projects"
				if !isLocalMac {
					placeholder = "/srv/repos"
				}
				ui.Row(c.Key("add-proj-clone-edit-"+scope)).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
					ui.TextInput(c.Key("add-proj-clone-input-"+scope), &ms.CloneBaseDir).
						Grow(1).
						Height(28).
						Padding(0, 8).
						Placeholder(placeholder).
						Label("Clone destination folder").
						FontSize(12)
					if !isLocalMac {
						browseLbl := "Browse"
						if ms.BrowsingRemoteCloneTo {
							browseLbl = "Hide"
						}
						ui.Button(c.Key("add-proj-clone-remote-browse-"+scope), browseLbl).
							Height(26).
							Padding(0, 8).
							FontSize(11.5).
							OnClick(func() {
								ms.BrowsingRemoteCloneTo = !ms.BrowsingRemoteCloneTo
								if ms.BrowsingRemoteCloneTo && !ms.BrowseLoaded && !ms.BrowseLoading {
									fetchRemoteDirsForModal(st, ms, hostID, ms.CloneBaseDir)
								}
							})
					}
					ui.Button(c.Key("add-proj-clone-done-"+scope), "Done").
						Height(26).
						Padding(0, 8).
						FontSize(11.5).
						OnClick(func() {
							ms.EditingCloneBaseDir = false
							ms.BrowsingRemoteCloneTo = false
						})
				})

				if !isLocalMac && ms.BrowsingRemoteCloneTo {
					renderCompactRemoteDirPicker(c, st, ms, hostID, scope, func(chosenPath string) {
						ms.CloneBaseDir = chosenPath
						ms.EditingCloneBaseDir = false
						ms.BrowsingRemoteCloneTo = false
					})
				}
			}
		})
}

func renderCompactRemoteDirPicker(c *ui.Context, st *state.AppState, ms *addProjectModalState, hostID, scope string, onPick func(path string)) {
	pal := theme.Current(c)
	ui.Column(c.Key("add-proj-remote-clone-browser-"+scope)).
		FillWidth().
		Padding(8).
		Radius(theme.ControlRadius).
		Background(pal.Card).
		Border(theme.HairlineWidth, pal.Border).
		Gap(6).
		Children(func() {
			if len(ms.BrowseQuickRoots) > 0 {
				ui.Row(c).FillWidth().Wrap().Gap(4).Children(func() {
					for _, root := range ms.BrowseQuickRoots {
						r := root
						ui.Button(c.Key("add-proj-rcb-root-"+scope+"-"+r), filepath.Base(r)).
							Height(22).
							Padding(0, 8).
							FontSize(11).
							Tooltip(r).
							OnClick(func() {
								fetchRemoteDirsForModal(st, ms, hostID, r)
							})
					}
				})
			}

			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(6).Children(func() {
				upBtn := ui.Button(c.Key("add-proj-rcb-up-"+scope), "↑ Up").
					Height(22).
					Padding(0, 8).
					FontSize(11)
				if ms.BrowseParentPath == "" || ms.BrowseLoading {
					upBtn.Disabled(true)
				}
				upBtn.OnClick(func() {
					if ms.BrowseParentPath != "" {
						fetchRemoteDirsForModal(st, ms, hostID, ms.BrowseParentPath)
					}
				})
				ui.Text(c, ms.BrowsePath).Font("monospace").FontSize(11).TextColor(pal.TextSecondary).Grow(1).SingleLine()
				useBtn := ui.PrimaryButton(c.Key("add-proj-rcb-use-"+scope), "Use").
					Height(22).
					Padding(0, 8).
					FontSize(11)
				if strings.TrimSpace(ms.BrowsePath) == "" {
					useBtn.Disabled(true)
				}
				useBtn.OnClick(func() {
					if p := strings.TrimSpace(ms.BrowsePath); p != "" && onPick != nil {
						onPick(p)
					}
				})
			})

			if len(ms.BrowseEntries) > 0 {
				ui.Scroll(c.Key("add-proj-rcb-scroll-"+scope)).
					FillWidth().
					MaxHeight(160).
					Children(func() {
						ui.Column(c.Key("add-proj-rcb-list-"+scope)).
							FillWidth().
							Padding(0, 12, 0, 0).
							Gap(2).
							Children(func() {
								for _, entry := range ms.BrowseEntries {
									e := entry
									row := ui.ButtonBase(c.Key("add-proj-rcb-ent-"+scope+"-"+e.Path)).
										FillWidth().
										Height(26).
										Padding(0, 8).
										Radius(theme.ControlRadius).
										AlignItems(ui.Center).
										Justify(ui.SpaceBetween).
										Gap(6).
										Label(e.Name)
									if row.Hovered() {
										row.Background(pal.SurfaceHover)
									}
									row.OnClick(func() {
										fetchRemoteDirsForModal(st, ms, hostID, e.Path)
									})
									row.Children(func() {
										ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
											theme.Icon(c, "folder", 12, pal.TextMuted)
											ui.Text(c, e.Name).FontSize(12).TextColor(pal.Text).SingleLine()
										})
										if e.IsGitRepo {
											theme.Badge(c, ".git", pal.Success, pal.SuccessSoft)
										}
									})
								}
							})
					})
			}
		})
}

// --- Folder Tab ---

func renderAddProjectFolderTab(c *ui.Context, st *state.AppState, ms *addProjectModalState, hostID string, isLocalMac bool) {
	pal := theme.Current(c)

	// Auto-discover git checkouts on this host once per modal open.
	if !ms.CheckoutsLoaded && !ms.CheckoutsLoading {
		fetchCheckoutsForModal(st, ms, hostID)
	}

	if isLocalMac {
		renderLocalFolderPickerSection(c, st, ms, hostID)
	} else {
		// Remote VPS: auto-load remote directory browser once.
		if !ms.BrowseLoaded && !ms.BrowseLoading {
			fetchRemoteDirsForModal(st, ms, hostID, "")
		}
		renderRemoteFolderBrowserSection(c, st, ms, hostID)
	}

	// Live project.inspectDir preview strip
	renderFolderInspectPreview(c, st, ms, hostID)

	// Optional Display Name + Primary Add Project submit row
	ui.Row(c.Key("add-proj-folder-submit-row")).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
		ui.TextInput(c.Key("add-proj-folder-name"), &ms.FolderName).
			Grow(1).
			Height(32).
			Padding(0, 10).
			Placeholder("Display name (optional)").
			Label("Display name")

		addLbl := "Add Project"
		if ms.FolderSubmitting {
			addLbl = "Adding…"
		}
		addBtn := ui.PrimaryButton(c.Key("add-proj-folder-submit"), addLbl).
			Height(30).
			Padding(0, 14).
			FontSize(12).
			Label("Confirm Add Project")
		if ms.FolderSubmitting || strings.TrimSpace(ms.FolderPath) == "" {
			addBtn.Disabled(true)
		}
		addBtn.OnClick(func() {
			if ms.FolderSubmitting {
				return
			}
			submitFolderProjectFromModal(st, ms, hostID)
		})
	})

	if ms.FolderError != "" {
		ui.Text(c, ms.FolderError).FontSize(12).TextColor(pal.Danger)
	}

	// Auto-discovered repos section
	renderDiscoveredCheckoutsSection(c, st, ms, hostID, isLocalMac)
}

func renderLocalFolderPickerSection(c *ui.Context, st *state.AppState, ms *addProjectModalState, hostID string) {
	ui.Row(c.Key("add-proj-local-path-row")).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
		inp := ui.TextInput(c.Key("add-proj-folder-path"), &ms.FolderPath).
			Grow(1).
			Height(32).
			Padding(0, 10).
			Placeholder("/Users/you/Projects/my-app").
			Label("Folder path")
		if inp.Changed() {
			ms.FolderError = ""
			scheduleFolderInspect(st, ms, hostID)
		}
		if inp.Submitted() {
			inspectFolderForModal(st, ms, hostID, strings.TrimSpace(ms.FolderPath))
		}

		chooseBtn := ui.Button(c.Key("add-proj-choose-folder"), "Choose Folder…").
			Height(30).
			Padding(0, 12).
			FontSize(12)
		if st.OnBrowseFolder == nil {
			chooseBtn.Disabled(true)
		}
		chooseBtn.OnClick(func() {
			if st.OnBrowseFolder == nil {
				return
			}
			st.OnBrowseFolder(func(picked string) {
				p := strings.TrimSpace(picked)
				if p == "" {
					return
				}
				ms.FolderPath = p
				ms.FolderError = ""
				inspectFolderForModal(st, ms, hostID, p)
			})
		})
	})
}

func renderRemoteFolderBrowserSection(c *ui.Context, st *state.AppState, ms *addProjectModalState, hostID string) {
	pal := theme.Current(c)

	// Path bar + Use this folder
	ui.Row(c.Key("add-proj-remote-path-row")).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
		upBtn := ui.Button(c.Key("add-proj-browse-up"), "↑ Up").
			Height(30).
			Padding(0, 10).
			FontSize(12)
		if ms.BrowseParentPath == "" || ms.BrowseLoading {
			upBtn.Disabled(true)
		}
		upBtn.OnClick(func() {
			if ms.BrowseParentPath != "" {
				fetchRemoteDirsForModal(st, ms, hostID, ms.BrowseParentPath)
			}
		})

		inp := ui.TextInput(c.Key("add-proj-remote-path"), &ms.FolderPath).
			Grow(1).
			Height(30).
			Padding(0, 10).
			Placeholder("/srv/repos/myapp").
			Label("Remote folder path")
		if inp.Submitted() {
			target := strings.TrimSpace(ms.FolderPath)
			if target != "" {
				fetchRemoteDirsForModal(st, ms, hostID, target)
				inspectFolderForModal(st, ms, hostID, target)
			}
		}

		useBtn := ui.Button(c.Key("add-proj-use-folder"), "Use this folder").
			Height(30).
			Padding(0, 10).
			FontSize(12)
		if strings.TrimSpace(ms.BrowsePath) == "" && strings.TrimSpace(ms.FolderPath) == "" {
			useBtn.Disabled(true)
		}
		useBtn.OnClick(func() {
			target := strings.TrimSpace(ms.BrowsePath)
			if target == "" {
				target = strings.TrimSpace(ms.FolderPath)
			}
			if target != "" {
				ms.FolderPath = target
				inspectFolderForModal(st, ms, hostID, target)
			}
		})
	})

	// Quick root chips
	if len(ms.BrowseQuickRoots) > 0 {
		ui.Row(c.Key("add-proj-quick-roots")).FillWidth().Wrap().Gap(6).Children(func() {
			for _, root := range ms.BrowseQuickRoots {
				r := root
				label := filepath.Base(r)
				if label == "" || label == "/" || label == "." {
					label = r
				}
				active := filepath.Clean(ms.BrowsePath) == filepath.Clean(r)
				chip := ui.ButtonBase(c.Key("add-proj-qroot-"+r)).
					Height(24).
					Padding(0, 8).
					Radius(theme.PillRadius).
					AlignItems(ui.Center).
					Gap(4).
					Border(theme.HairlineWidth, pal.Border).
					Tooltip(r).
					Label(r)
				if active {
					chip.Background(pal.AccentSoft).Border(theme.HairlineWidth, pal.Accent.Alpha(0.45))
				} else if chip.Hovered() {
					chip.Background(pal.SurfaceHover)
				} else {
					chip.Background(pal.Surface)
				}
				chip.OnClick(func() {
					fetchRemoteDirsForModal(st, ms, hostID, r)
				})
				chip.Children(func() {
					theme.Icon(c, "folder", 11, pal.TextMuted)
					ui.Text(c, label).FontSize(11.5).TextColor(pal.Text).SingleLine()
				})
			}
		})
	}

	// Browser directory list box
	ui.Column(c.Key("add-proj-remote-browser")).
		FillWidth().
		Padding(8).
		Radius(theme.CardRadius).
		Background(pal.Surface).
		Border(theme.HairlineWidth, pal.Border).
		Gap(4).
		Children(func() {
			if ms.BrowsePath != "" {
				ui.Text(c, ms.BrowsePath).Font("monospace").FontSize(11).TextColor(pal.TextMuted).SingleLine()
			}
			if ms.BrowseError != "" {
				ui.Text(c, ms.BrowseError).FontSize(12).TextColor(pal.Danger)
			} else if ms.BrowseLoading && len(ms.BrowseEntries) == 0 {
				ui.Row(c).Padding(8, 0).AlignItems(ui.Center).Gap(6).Children(func() {
					theme.Spinner(c, 13, pal.Accent)
					ui.Text(c, "Browsing remote folders…").FontSize(12).TextColor(pal.TextMuted)
				})
			} else if len(ms.BrowseEntries) == 0 {
				ui.Text(c, "No subdirectories in this folder.").FontSize(12).TextColor(pal.TextMuted).Padding(4, 0)
			} else {
				ui.Scroll(c.Key("add-proj-remote-browser-scroll")).
					FillWidth().
					MaxHeight(220).
					Children(func() {
						ui.Column(c.Key("add-proj-remote-browser-list")).
							FillWidth().
							Padding(0, 12, 0, 0).
							Gap(2).
							Children(func() {
								for _, entry := range ms.BrowseEntries {
									e := entry
									row := ui.ButtonBase(c.Key("add-proj-browse-ent-"+e.Path)).
										FillWidth().
										Height(28).
										Padding(0, 8).
										Radius(theme.ControlRadius).
										AlignItems(ui.Center).
										Justify(ui.SpaceBetween).
										Gap(8).
										Label(e.Name)
									if row.Hovered() {
										row.Background(pal.SurfaceHover)
									}
									row.OnClick(func() {
										ms.FolderPath = e.Path
										fetchRemoteDirsForModal(st, ms, hostID, e.Path)
										inspectFolderForModal(st, ms, hostID, e.Path)
									})
									row.Children(func() {
										ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
											ic := pal.TextMuted
											if e.IsGitRepo {
												ic = pal.Success
											}
											theme.Icon(c, "folder", 12.5, ic)
											ui.Text(c, e.Name).FontSize(12.5).TextColor(pal.Text).SingleLine()
										})
										if e.IsGitRepo {
											theme.Badge(c, ".git", pal.Success, pal.SuccessSoft)
										}
									})
								}
							})
					})
			}
		})
}

func renderFolderInspectPreview(c *ui.Context, st *state.AppState, ms *addProjectModalState, hostID string) {
	pal := theme.Current(c)
	trimmed := strings.TrimSpace(ms.FolderPath)
	if trimmed == "" {
		return
	}

	if ms.FolderInspecting && ms.FolderInsp == nil {
		ui.Row(c.Key("add-proj-insp-loading")).
			FillWidth().
			Padding(8, 10).
			Radius(theme.CardRadius).
			Background(pal.Surface).
			Border(theme.HairlineWidth, pal.Border).
			AlignItems(ui.Center).
			Gap(8).
			Children(func() {
				theme.Spinner(c, 13, pal.Accent)
				ui.Text(c, "Inspecting folder…").FontSize(12).TextColor(pal.TextMuted)
			})
		return
	}

	if ms.FolderInspErr != "" {
		ui.Row(c.Key("add-proj-insp-err")).
			FillWidth().
			Padding(8, 10).
			Radius(theme.CardRadius).
			Background(pal.DangerSoft).
			Children(func() {
				ui.Text(c, ms.FolderInspErr).FontSize(12).TextColor(pal.Danger)
			})
		return
	}

	insp := ms.FolderInsp
	if insp == nil {
		return
	}

	checkPath := insp.Path
	if checkPath == "" {
		checkPath = trimmed
	}
	existing, isDup := findExistingProjectForModal(st, hostID, checkPath, insp.RepoFullName)

	ui.Column(c.Key("add-proj-insp-card")).
		FillWidth().
		Padding(10, 12).
		Radius(theme.CardRadius).
		Background(pal.Surface).
		Border(theme.HairlineWidth, pal.Border).
		Gap(6).
		Children(func() {
			if isDup {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
						theme.Badge(c, "Already added", pal.Success, pal.SuccessSoft)
						ui.Text(c, existing.Name).FontSize(12.5).FontWeight(500).TextColor(pal.Text).SingleLine()
					})
					ui.Button(c.Key("add-proj-insp-select-existing"), "Select existing").
						Height(26).
						Padding(0, 10).
						FontSize(12).
						OnClick(func() {
							finishAddProjectSelection(st, existing)
						})
				})
				return
			}

			if insp.IsGitRepo {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Wrap().Children(func() {
					theme.Badge(c, "Git repository", pal.Success, pal.SuccessSoft)
					if insp.RepoFullName != "" {
						ui.Text(c, insp.RepoFullName).FontSize(12).FontWeight(500).TextColor(pal.Text).SingleLine()
					}
					br := insp.Branch
					if br == "" {
						br = insp.DefaultBranch
					}
					if br != "" {
						theme.Pill(c, "arrow.triangle.pull", br, pal.TextSecondary, pal.Card)
					}
				})
			} else {
				note := "Not a Git repository"
				if !insp.Exists {
					note = "Not a Git repository — folder will be created if Git is initialized"
				}
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
					theme.Icon(c, "info.circle", 13, pal.Warning)
					ui.Text(c, note).FontSize(12).TextColor(pal.TextSecondary)
				})
				ui.Checkbox(c.Key("add-proj-init-git"), &ms.FolderInitGit, "Initialize Git repository (git init)")
			}

			if len(insp.DetectedStack) > 0 {
				ui.Row(c.Key("add-proj-insp-stack")).FillWidth().AlignItems(ui.Center).Gap(6).Wrap().Children(func() {
					for _, tech := range insp.DetectedStack {
						theme.Badge(c, tech, pal.AccentInk, pal.AccentSoft)
					}
				})
			}

			if hasSuggestedSetup(insp) {
				ui.Column(c.Key("add-proj-insp-setup")).
					FillWidth().
					Padding(8, 10).
					Radius(theme.ControlRadius).
					Background(pal.Card).
					Border(theme.HairlineWidth, pal.Border).
					Gap(4).
					Children(func() {
						ui.Checkbox(c.Key("add-proj-apply-setup"), &ms.ApplySuggestedSetup, "Auto-configure worktree setup")
						if note := strings.TrimSpace(insp.SuggestedSetupNote); note != "" {
							ui.Text(c, note).FontSize(11).TextColor(pal.TextMuted)
						}
						if inst := strings.TrimSpace(insp.SuggestedInstallScript); inst != "" {
							ui.Row(c.Key("add-proj-insp-setup-install")).
								FillWidth().
								AlignItems(ui.Center).
								Gap(6).
								Children(func() {
									ui.Text(c, "Install").FontSize(11).TextColor(pal.TextMuted).Shrink(0).SingleLine()
									ui.Text(c, inst).Font("monospace").FontSize(11).TextColor(pal.TextSecondary).Grow(1).SingleLine()
								})
						}
						if run := strings.TrimSpace(insp.SuggestedRunScript); run != "" {
							ui.Row(c.Key("add-proj-insp-setup-run")).
								FillWidth().
								AlignItems(ui.Center).
								Gap(6).
								Children(func() {
									ui.Text(c, "Run").FontSize(11).TextColor(pal.TextMuted).Shrink(0).SingleLine()
									ui.Text(c, run).Font("monospace").FontSize(11).TextColor(pal.TextSecondary).Grow(1).SingleLine()
								})
						}
					})
			}
		})
}

func hasSuggestedSetup(insp *protocol.ProjectInspectDirResult) bool {
	if insp == nil {
		return false
	}
	return strings.TrimSpace(insp.SuggestedInstallScript) != "" || strings.TrimSpace(insp.SuggestedRunScript) != ""
}

func renderDiscoveredCheckoutsSection(c *ui.Context, st *state.AppState, ms *addProjectModalState, hostID string, isLocalMac bool) {
	pal := theme.Current(c)
	title := "Discovered repositories"
	if !isLocalMac {
		title = "Discovered repos on host"
	}

	theme.Divider(c)

	ui.Row(c.Key("add-proj-disc-hdr")).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
		ui.Text(c, title).FontSize(12.5).FontWeight(550).TextColor(pal.TextSecondary).SingleLine()
		if len(ms.Checkouts) > 0 {
			ui.TextInput(c.Key("add-proj-disc-filter"), &ms.CheckoutsFilter).
				Width(180).
				Height(26).
				Padding(0, 8).
				Placeholder("Filter discovered…").
				Label("Filter discovered repositories").
				FontSize(11.5)
		}
	})

	if ms.CheckoutsLoading && len(ms.Checkouts) == 0 {
		ui.Row(c.Key("add-proj-disc-loading")).Padding(8, 0).AlignItems(ui.Center).Gap(6).Children(func() {
			theme.Spinner(c, 13, pal.Accent)
			ui.Text(c, "Scanning default developer folders…").FontSize(12).TextColor(pal.TextMuted)
		})
		return
	}

	filterQ := strings.ToLower(strings.TrimSpace(ms.CheckoutsFilter))
	visible := make([]protocol.CheckoutInfo, 0, len(ms.Checkouts))
	for _, co := range ms.Checkouts {
		if filterQ != "" {
			hay := strings.ToLower(co.Path + " " + co.RepoFullName + " " + co.Branch)
			if !strings.Contains(hay, filterQ) {
				continue
			}
		}
		visible = append(visible, co)
	}

	if len(visible) == 0 {
		msg := "No additional Git repositories discovered."
		if filterQ != "" {
			msg = "No discovered repositories match your filter."
		}
		ui.Text(c, msg).FontSize(12).TextColor(pal.TextMuted)
		return
	}

	ui.Column(c.Key("add-proj-disc-list")).FillWidth().Gap(6).Children(func() {
		for _, co := range visible {
			item := co
			existing, isDup := findExistingProjectForModal(st, hostID, item.Path, "")
			name := strings.TrimSpace(item.RepoFullName)
			if name == "" {
				name = filepath.Base(item.Path)
			}
			busy := ms.CheckoutBusyPath == item.Path

			ui.Row(c.Key("add-proj-disc-row-"+item.Path)).
				FillWidth().
				Padding(8, 10).
				Radius(theme.CardRadius).
				Background(pal.Surface).
				Border(theme.HairlineWidth, pal.Border).
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Gap(8).
				Children(func() {
					ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
						ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
							ui.Text(c, name).FontSize(12.5).FontWeight(550).TextColor(pal.Text).SingleLine()
							if item.Branch != "" {
								theme.Badge(c, item.Branch, pal.TextSecondary, pal.Card)
							}
						})
						ui.Text(c, item.Path).Font("monospace").FontSize(11).TextColor(pal.TextMuted).SingleLine()
					})

					ui.Row(c).AlignItems(ui.Center).Gap(6).Shrink(0).Children(func() {
						if isDup {
							theme.Badge(c, "Added", pal.Success, pal.SuccessSoft)
							ui.Button(c.Key("add-proj-disc-sel-"+item.Path), "Select").
								Height(24).
								Padding(0, 8).
								FontSize(11.5).
								OnClick(func() {
									finishAddProjectSelection(st, existing)
								})
							return
						}
						lbl := "Add"
						if busy {
							lbl = "Adding…"
						}
						btn := ui.Button(c.Key("add-proj-disc-add-"+item.Path), lbl).
							Height(24).
							Padding(0, 10).
							FontSize(11.5).
							Tooltip("Add " + name)
						if ms.CheckoutBusyPath != "" {
							btn.Disabled(true)
						}
						btn.OnClick(func() {
							if ms.CheckoutBusyPath != "" {
								return
							}
							addDiscoveredCheckoutFromModal(st, ms, hostID, item)
						})
					})
				})
		}
	})
}

// --- Git URL Tab ---

func renderAddProjectURLTab(c *ui.Context, st *state.AppState, ms *addProjectModalState, hostID string, isCloud, isLocalMac bool) {
	pal := theme.Current(c)

	ui.Column(c.Key("add-proj-url-form")).FillWidth().Gap(8).Children(func() {
		ui.TextInput(c.Key("add-proj-url-input"), &ms.URLInput).
			FillWidth().
			Height(32).
			Padding(0, 10).
			Placeholder("https://github.com/owner/repo.git or owner/repo").
			Label("Git URL or owner/repo")

		ui.Row(c.Key("add-proj-url-opt-row")).FillWidth().Gap(8).Children(func() {
			ui.TextInput(c.Key("add-proj-url-name"), &ms.URLName).
				Grow(1).
				Height(32).
				Padding(0, 10).
				Placeholder("Project name (optional)").
				Label("Project name")
			ui.TextInput(c.Key("add-proj-url-branch"), &ms.URLBranch).
				Width(180).
				Height(32).
				Padding(0, 10).
				Placeholder("Branch (optional)").
				Label("Branch")
		})
	})

	// Duplicate guard
	trimmedURL := strings.TrimSpace(ms.URLInput)
	if trimmedURL != "" {
		if existing, isDup := findExistingProjectForModal(st, hostID, "", trimmedURL); isDup {
			ui.Row(c.Key("add-proj-url-dup")).
				FillWidth().
				Padding(8, 10).
				Radius(theme.CardRadius).
				Background(pal.SuccessSoft).
				Border(theme.HairlineWidth, pal.Success.Alpha(0.35)).
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Gap(8).
				Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
						theme.Badge(c, "Added", pal.Success, pal.Card)
						ui.Text(c, existing.Name+" is already added.").FontSize(12).TextColor(pal.Text).SingleLine()
					})
					ui.Button(c.Key("add-proj-url-select-dup"), "Select existing").
						Height(26).
						Padding(0, 10).
						FontSize(12).
						OnClick(func() {
							finishAddProjectSelection(st, existing)
						})
				})
		}
	}

	if !isCloud {
		renderCloneDestinationBar(c, st, ms, hostID, isLocalMac, "url")
	}

	if ms.URLError != "" {
		ui.Text(c, ms.URLError).FontSize(12).TextColor(pal.Danger)
	}

	ui.Row(c.Key("add-proj-url-actions")).FillWidth().Justify(ui.End).AlignItems(ui.Center).Gap(8).Children(func() {
		submitLbl := "Clone & Add"
		if pid, ok := state.ParseCloudProviderHostID(hostID); ok {
			if state.SandboxProviderIsLocal(pid) {
				submitLbl = "Add for Docker"
			} else {
				submitLbl = "Add for Cloud"
			}
		}
		if ms.URLBusy {
			if isCloud {
				submitLbl = "Adding…"
			} else {
				submitLbl = "Cloning…"
			}
		}
		btn := ui.PrimaryButton(c.Key("add-proj-url-submit"), submitLbl).
			Height(30).
			Padding(0, 14).
			FontSize(12)
		if ms.URLBusy || trimmedURL == "" {
			btn.Disabled(true)
		}
		btn.OnClick(func() {
			if ms.URLBusy {
				return
			}
			submitURLProjectFromModal(st, ms, hostID, isCloud)
		})
	})
}

// --- Async RPC helpers ---

func scheduleGitHubSearch(st *state.AppState, ms *addProjectModalState, hostID string) {
	if st == nil || ms == nil {
		return
	}
	ms.GHDebounceGen++
	gen := ms.GHDebounceGen
	openSeq := ms.OpenSeq
	q := strings.TrimSpace(ms.GHQuery)

	if st.Window() == nil {
		fetchGitHubReposForModal(st, ms, hostID, q)
		return
	}
	time.AfterFunc(280*time.Millisecond, func() {
		st.Dispatch(func() {
			if !st.AddProjectModal.Open || ms.OpenSeq != openSeq || ms.GHDebounceGen != gen {
				return
			}
			fetchGitHubReposForModal(st, ms, hostID, q)
		})
	})
}

func fetchGitHubReposForModal(st *state.AppState, ms *addProjectModalState, hostID, query string) {
	if st == nil || st.Backend == nil || ms == nil {
		return
	}
	ms.GHSeq++
	seq := ms.GHSeq
	openSeq := ms.OpenSeq
	ms.GHLoading = true
	ms.GHError = ""

	params := protocol.ProjectSearchGitHubParams{
		HostID: addProjectRPCHostID(st, hostID),
		Query:  strings.TrimSpace(query),
		Limit:  25,
	}
	var res protocol.ProjectSearchGitHubResult
	runShellBackendResult(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodProjectSearchGitHub, params, &res)
	}, func(err error) {
		if ms.OpenSeq != openSeq || ms.GHSeq != seq {
			return
		}
		ms.GHLoading = false
		ms.GHHasFetched = true
		ms.GHLastFetchedQ = params.Query
		if err != nil {
			ms.GHError = err.Error()
			return
		}
		ms.GHRepos = res.Repos
		ms.GHAvailable = res.GHAvailable
		ms.GHAuthenticated = res.GHAuthenticated
		ms.GHAccount = strings.TrimSpace(res.Account)
		ms.GHError = strings.TrimSpace(res.Error)
	})
}

func scheduleFolderInspect(st *state.AppState, ms *addProjectModalState, hostID string) {
	if st == nil || ms == nil {
		return
	}
	trimmed := strings.TrimSpace(ms.FolderPath)
	if trimmed == "" {
		ms.FolderInsp = nil
		ms.FolderInspErr = ""
		ms.FolderLastInsp = ""
		ms.ApplySuggestedSetup = false
		return
	}
	if trimmed == ms.FolderLastInsp {
		return
	}
	ms.FolderInsp = nil
	ms.ApplySuggestedSetup = false
	ms.FolderDebounce++
	gen := ms.FolderDebounce
	openSeq := ms.OpenSeq

	if st.Window() == nil {
		inspectFolderForModal(st, ms, hostID, trimmed)
		return
	}
	time.AfterFunc(220*time.Millisecond, func() {
		st.Dispatch(func() {
			if !st.AddProjectModal.Open || ms.OpenSeq != openSeq || ms.FolderDebounce != gen {
				return
			}
			inspectFolderForModal(st, ms, hostID, trimmed)
		})
	})
}

func inspectFolderForModal(st *state.AppState, ms *addProjectModalState, hostID, dirPath string) {
	if st == nil || st.Backend == nil || ms == nil {
		return
	}
	trimmed := strings.TrimSpace(dirPath)
	if trimmed == "" {
		ms.FolderInsp = nil
		ms.FolderInspErr = ""
		ms.FolderLastInsp = ""
		ms.ApplySuggestedSetup = false
		return
	}
	isFreshPath := trimmed != ms.FolderLastInsp || ms.FolderInsp == nil
	if isFreshPath {
		ms.ApplySuggestedSetup = false
	}
	ms.FolderInspectSeq++
	seq := ms.FolderInspectSeq
	openSeq := ms.OpenSeq
	ms.FolderInspecting = true
	ms.FolderInspErr = ""
	ms.FolderLastInsp = trimmed

	params := protocol.ProjectInspectDirParams{
		HostID: addProjectRPCHostID(st, hostID),
		Path:   trimmed,
	}
	var res protocol.ProjectInspectDirResult
	runShellBackendResult(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodProjectInspectDir, params, &res)
	}, func(err error) {
		if ms.OpenSeq != openSeq || ms.FolderInspectSeq != seq {
			return
		}
		ms.FolderInspecting = false
		if err != nil {
			if !errors.Is(err, state.ErrBackendUnavailable) {
				ms.FolderInspErr = err.Error()
			}
			ms.FolderInsp = nil
			ms.ApplySuggestedSetup = false
			return
		}
		copyRes := res
		ms.FolderInsp = &copyRes
		if copyRes.IsGitRepo {
			ms.FolderInitGit = false
		}
		if isFreshPath {
			ms.ApplySuggestedSetup = hasSuggestedSetup(&copyRes)
		} else if !hasSuggestedSetup(&copyRes) {
			ms.ApplySuggestedSetup = false
		}
	})
}

func fetchCheckoutsForModal(st *state.AppState, ms *addProjectModalState, hostID string) {
	if st == nil || st.Backend == nil || ms == nil {
		return
	}
	ms.CheckoutsSeq++
	seq := ms.CheckoutsSeq
	openSeq := ms.OpenSeq
	ms.CheckoutsLoading = true

	params := protocol.ProjectFindCheckoutsParams{
		HostID: addProjectRPCHostID(st, hostID),
	}
	var res protocol.ProjectFindCheckoutsResult
	runShellBackendResult(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodProjectFindCheckout, params, &res)
	}, func(err error) {
		if ms.OpenSeq != openSeq || ms.CheckoutsSeq != seq {
			return
		}
		ms.CheckoutsLoading = false
		ms.CheckoutsLoaded = true
		if err == nil {
			ms.Checkouts = res.Checkouts
		}
	})
}

func fetchRemoteDirsForModal(st *state.AppState, ms *addProjectModalState, hostID, dirPath string) {
	if st == nil || st.Backend == nil || ms == nil {
		return
	}
	ms.BrowseSeq++
	seq := ms.BrowseSeq
	openSeq := ms.OpenSeq
	ms.BrowseLoading = true
	ms.BrowseError = ""

	params := protocol.ProjectBrowseDirsParams{
		HostID: addProjectRPCHostID(st, hostID),
		Path:   strings.TrimSpace(dirPath),
	}
	var res protocol.ProjectBrowseDirsResult
	runShellBackendResult(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodProjectBrowseDirs, params, &res)
	}, func(err error) {
		if ms.OpenSeq != openSeq || ms.BrowseSeq != seq {
			return
		}
		ms.BrowseLoading = false
		ms.BrowseLoaded = true
		if err != nil {
			ms.BrowseError = err.Error()
			return
		}
		ms.BrowsePath = res.Path
		ms.BrowseParentPath = res.ParentPath
		ms.BrowseHomePath = res.HomePath
		ms.BrowseQuickRoots = res.QuickRoots
		ms.BrowseEntries = res.Entries
	})
}

func callCreateProjectWithFallback(ctx context.Context, backend state.Backend, params protocol.ProjectCreateParams) (protocol.Project, error) {
	proj, err := backend.CreateProject(ctx, params)
	if errors.Is(err, state.ErrBackendUnavailable) {
		err = backend.Call(ctx, protocol.MethodProjectCreate, params, &proj)
	}
	return proj, err
}

func applySuggestedProjectSetup(ctx context.Context, backend state.Backend, proj *protocol.Project, installScript, runScript string) (bool, error) {
	if backend == nil || proj == nil || proj.ID == "" {
		return false, nil
	}
	installScript = strings.TrimSpace(installScript)
	runScript = strings.TrimSpace(runScript)
	if installScript == "" && runScript == "" {
		return false, nil
	}
	var setupRes protocol.ProjectSetup
	if err := backend.Call(ctx, protocol.MethodProjectSetupUpdate, protocol.ProjectSetupUpdateParams{
		ProjectID:     proj.ID,
		InstallScript: installScript,
		RunScript:     runScript,
	}, &setupRes); err != nil {
		if errors.Is(err, state.ErrBackendUnavailable) {
			return false, nil
		}
		return false, err
	}
	if setupRes.ProjectID == "" {
		setupRes.ProjectID = proj.ID
		setupRes.InstallScript = installScript
		setupRes.RunScript = runScript
	}
	proj.Setup = &setupRes
	return true, nil
}

func autoConfigureClonedProjectSetup(ctx context.Context, backend state.Backend, rpcHostID, clonedPath string, proj *protocol.Project) (bool, error) {
	if backend == nil || proj == nil || proj.ID == "" || strings.TrimSpace(clonedPath) == "" {
		return false, nil
	}
	var insp protocol.ProjectInspectDirResult
	if err := backend.Call(ctx, protocol.MethodProjectInspectDir, protocol.ProjectInspectDirParams{
		HostID: rpcHostID,
		Path:   clonedPath,
	}, &insp); err != nil {
		if errors.Is(err, state.ErrBackendUnavailable) {
			return false, nil
		}
		return false, err
	}
	return applySuggestedProjectSetup(ctx, backend, proj, insp.SuggestedInstallScript, insp.SuggestedRunScript)
}

func addCloudProjectFromModal(st *state.AppState, ms *addProjectModalState, busyKey, name, repoURL, branch string) {
	if st == nil || st.Backend == nil || ms == nil {
		return
	}
	openSeq := ms.OpenSeq
	ms.GHBusyKey = busyKey
	ms.ActionError = ""

	params := protocol.ProjectCreateParams{
		Name:          strings.TrimSpace(name),
		RepoURL:       strings.TrimSpace(repoURL),
		DefaultBranch: strings.TrimSpace(branch),
	}
	if params.Name == "" {
		params.Name = deriveModalRepoName(params.RepoURL, "")
	}

	var created protocol.Project
	runShellBackendResult(st, func(ctx context.Context) error {
		proj, err := callCreateProjectWithFallback(ctx, st.Backend, params)
		if err != nil {
			return err
		}
		created = proj
		return nil
	}, func(err error) {
		if ms.OpenSeq == openSeq {
			ms.GHBusyKey = ""
		}
		if err != nil {
			if ms.OpenSeq == openSeq {
				ms.ActionError = err.Error()
			}
			st.PushToast(state.ToastError, "Failed to add project", err.Error())
			return
		}
		if created.ID == "" {
			if ms.OpenSeq == openSeq {
				ms.ActionError = "daemon returned empty project ID"
			}
			return
		}
		if strings.TrimSpace(created.RepoIdentity) == "" {
			created.RepoIdentity = params.RepoURL
		}
		st.PushToast(state.ToastSuccess, "Project added", created.Name)
		finishAddProjectSelection(st, created)
	})
}

func cloneAndAddProjectFromModal(st *state.AppState, ms *addProjectModalState, hostID, busyKey, remoteURL, name, baseDir, branch string) {
	if st == nil || st.Backend == nil || ms == nil {
		return
	}
	openSeq := ms.OpenSeq
	ms.GHBusyKey = busyKey
	ms.ActionError = ""
	rpcHostID := addProjectRPCHostID(st, hostID)

	var (
		cloneRes        protocol.ProjectCloneResult
		created         protocol.Project
		setupConfigured bool
	)
	runShellBackendResultWithTimeout(st, 3*time.Minute, func(ctx context.Context) error {
		if err := st.Backend.Call(ctx, protocol.MethodProjectClone, protocol.ProjectCloneParams{
			HostID:    rpcHostID,
			RemoteURL: strings.TrimSpace(remoteURL),
			BaseDir:   strings.TrimSpace(baseDir),
			Branch:    strings.TrimSpace(branch),
		}, &cloneRes); err != nil {
			return err
		}
		clonedPath := strings.TrimSpace(cloneRes.Path)
		if clonedPath == "" {
			return errors.New("daemon returned empty cloned repository path")
		}
		projName := strings.TrimSpace(name)
		if projName == "" {
			projName = deriveModalRepoName(remoteURL, clonedPath)
		}
		defBranch := strings.TrimSpace(branch)
		if defBranch == "" {
			defBranch = strings.TrimSpace(cloneRes.Checkout.DefaultBranch)
		}
		if defBranch == "" {
			defBranch = strings.TrimSpace(cloneRes.Checkout.Branch)
		}
		repoURL := strings.TrimSpace(cloneRes.Checkout.RemoteURL)
		if repoURL == "" {
			repoURL = normalizeDirectCloneURL(remoteURL)
		}
		proj, err := callCreateProjectWithFallback(ctx, st.Backend, protocol.ProjectCreateParams{
			HostID:        rpcHostID,
			Name:          projName,
			RootPath:      clonedPath,
			RepoURL:       repoURL,
			DefaultBranch: defBranch,
		})
		if err != nil {
			return err
		}
		created = proj
		setupConfigured, _ = autoConfigureClonedProjectSetup(ctx, st.Backend, rpcHostID, clonedPath, &created)
		return nil
	}, func(err error) {
		if ms.OpenSeq == openSeq {
			ms.GHBusyKey = ""
		}
		if err != nil {
			if ms.OpenSeq == openSeq {
				ms.ActionError = err.Error()
			}
			st.PushToast(state.ToastError, "Clone failed", err.Error())
			return
		}
		if created.ID == "" {
			if ms.OpenSeq == openSeq {
				ms.ActionError = "daemon returned empty project ID"
			}
			return
		}
		if created.HostID == "" && rpcHostID != "" {
			created.HostID = rpcHostID
		}
		if setupConfigured {
			st.PushToast(state.ToastSuccess, "Project cloned · Setup configured", created.Name)
		} else {
			st.PushToast(state.ToastSuccess, "Repository cloned", created.Name)
		}
		finishAddProjectSelection(st, created)
	})
}

func submitFolderProjectFromModal(st *state.AppState, ms *addProjectModalState, hostID string) {
	if st == nil || st.Backend == nil || ms == nil {
		return
	}
	rootPath := strings.TrimSpace(ms.FolderPath)
	if rootPath == "" {
		ms.FolderError = "Enter or choose a folder path."
		return
	}
	name := strings.TrimSpace(ms.FolderName)
	if name == "" && ms.FolderInsp != nil && strings.TrimSpace(ms.FolderInsp.SuggestedName) != "" {
		name = strings.TrimSpace(ms.FolderInsp.SuggestedName)
	}
	if name == "" {
		name = deriveModalRepoName("", rootPath)
	}

	defBranch := ""
	repoURL := ""
	initGit := ms.FolderInitGit
	setupInstall := ""
	setupRun := ""
	if ms.FolderInsp != nil {
		if ms.FolderInsp.IsGitRepo {
			initGit = false
		}
		defBranch = strings.TrimSpace(ms.FolderInsp.DefaultBranch)
		if defBranch == "" {
			defBranch = strings.TrimSpace(ms.FolderInsp.Branch)
		}
		repoURL = strings.TrimSpace(ms.FolderInsp.RemoteURL)
		if ms.ApplySuggestedSetup {
			setupInstall = strings.TrimSpace(ms.FolderInsp.SuggestedInstallScript)
			setupRun = strings.TrimSpace(ms.FolderInsp.SuggestedRunScript)
		}
	}

	openSeq := ms.OpenSeq
	ms.FolderSubmitting = true
	ms.FolderError = ""
	ms.ActionError = ""
	rpcHostID := addProjectRPCHostID(st, hostID)

	params := protocol.ProjectCreateParams{
		HostID:        rpcHostID,
		Name:          name,
		RootPath:      rootPath,
		RepoURL:       repoURL,
		DefaultBranch: defBranch,
		InitGit:       initGit,
	}

	var (
		created         protocol.Project
		setupConfigured bool
		setupErr        error
	)
	runShellBackendResult(st, func(ctx context.Context) error {
		proj, err := callCreateProjectWithFallback(ctx, st.Backend, params)
		if err != nil {
			return err
		}
		created = proj
		setupConfigured, setupErr = applySuggestedProjectSetup(ctx, st.Backend, &created, setupInstall, setupRun)
		return nil
	}, func(err error) {
		if ms.OpenSeq == openSeq {
			ms.FolderSubmitting = false
		}
		if err != nil {
			if ms.OpenSeq == openSeq {
				ms.FolderError = err.Error()
			}
			st.PushToast(state.ToastError, "Failed to add project", err.Error())
			return
		}
		if created.ID == "" {
			if ms.OpenSeq == openSeq {
				ms.FolderError = "daemon returned empty project ID"
			}
			return
		}
		if created.HostID == "" && rpcHostID != "" {
			created.HostID = rpcHostID
		}
		if setupConfigured {
			st.PushToast(state.ToastSuccess, "Project added · Setup configured", created.Name)
		} else if setupErr != nil {
			st.PushToast(state.ToastWarning, "Project added", fmt.Sprintf("%s (auto-setup skipped: %v)", created.Name, setupErr))
		} else {
			st.PushToast(state.ToastSuccess, "Project added", created.Name)
		}
		finishAddProjectSelection(st, created)
	})
}

func addDiscoveredCheckoutFromModal(st *state.AppState, ms *addProjectModalState, hostID string, co protocol.CheckoutInfo) {
	if st == nil || st.Backend == nil || ms == nil {
		return
	}
	openSeq := ms.OpenSeq
	ms.CheckoutBusyPath = co.Path
	ms.ActionError = ""
	rpcHostID := addProjectRPCHostID(st, hostID)

	name := deriveModalRepoName(co.RepoFullName, co.Path)
	defBranch := strings.TrimSpace(co.DefaultBranch)
	if defBranch == "" {
		defBranch = strings.TrimSpace(co.Branch)
	}
	params := protocol.ProjectCreateParams{
		HostID:        rpcHostID,
		Name:          name,
		RootPath:      co.Path,
		RepoURL:       strings.TrimSpace(co.RemoteURL),
		DefaultBranch: defBranch,
	}

	var created protocol.Project
	runShellBackendResult(st, func(ctx context.Context) error {
		proj, err := callCreateProjectWithFallback(ctx, st.Backend, params)
		if err != nil {
			return err
		}
		created = proj
		return nil
	}, func(err error) {
		if ms.OpenSeq == openSeq {
			ms.CheckoutBusyPath = ""
		}
		if err != nil {
			if ms.OpenSeq == openSeq {
				ms.ActionError = err.Error()
			}
			st.PushToast(state.ToastError, "Failed to add project", err.Error())
			return
		}
		if created.ID == "" {
			if ms.OpenSeq == openSeq {
				ms.ActionError = "daemon returned empty project ID"
			}
			return
		}
		if created.HostID == "" && rpcHostID != "" {
			created.HostID = rpcHostID
		}
		st.PushToast(state.ToastSuccess, "Project added", created.Name)
		finishAddProjectSelection(st, created)
	})
}

func submitURLProjectFromModal(st *state.AppState, ms *addProjectModalState, hostID string, isCloud bool) {
	if st == nil || st.Backend == nil || ms == nil {
		return
	}
	rawURL := strings.TrimSpace(ms.URLInput)
	if rawURL == "" {
		ms.URLError = "Enter a Git URL or owner/repo."
		return
	}
	name := strings.TrimSpace(ms.URLName)
	branch := strings.TrimSpace(ms.URLBranch)
	openSeq := ms.OpenSeq
	ms.URLBusy = true
	ms.URLError = ""
	ms.ActionError = ""

	if isCloud {
		if name == "" {
			name = deriveModalRepoName(rawURL, "")
		}
		repoURL := normalizeDirectCloneURL(rawURL)
		var created protocol.Project
		runShellBackendResult(st, func(ctx context.Context) error {
			proj, err := callCreateProjectWithFallback(ctx, st.Backend, protocol.ProjectCreateParams{
				Name:          name,
				RepoURL:       repoURL,
				DefaultBranch: branch,
			})
			if err != nil {
				return err
			}
			created = proj
			return nil
		}, func(err error) {
			if ms.OpenSeq == openSeq {
				ms.URLBusy = false
			}
			if err != nil {
				if ms.OpenSeq == openSeq {
					ms.URLError = err.Error()
				}
				st.PushToast(state.ToastError, "Failed to add project", err.Error())
				return
			}
			if created.ID == "" {
				if ms.OpenSeq == openSeq {
					ms.URLError = "daemon returned empty project ID"
				}
				return
			}
			if strings.TrimSpace(created.RepoIdentity) == "" {
				created.RepoIdentity = repoURL
			}
			st.PushToast(state.ToastSuccess, "Project added", created.Name)
			finishAddProjectSelection(st, created)
		})
		return
	}

	rpcHostID := addProjectRPCHostID(st, hostID)
	baseDir := strings.TrimSpace(ms.CloneBaseDir)
	var (
		cloneRes        protocol.ProjectCloneResult
		created         protocol.Project
		setupConfigured bool
	)
	runShellBackendResultWithTimeout(st, 3*time.Minute, func(ctx context.Context) error {
		if err := st.Backend.Call(ctx, protocol.MethodProjectClone, protocol.ProjectCloneParams{
			HostID:    rpcHostID,
			RemoteURL: rawURL,
			BaseDir:   baseDir,
			Branch:    branch,
		}, &cloneRes); err != nil {
			return err
		}
		clonedPath := strings.TrimSpace(cloneRes.Path)
		if clonedPath == "" {
			return errors.New("daemon returned empty cloned repository path")
		}
		projName := name
		if projName == "" {
			projName = deriveModalRepoName(rawURL, clonedPath)
		}
		defBranch := branch
		if defBranch == "" {
			defBranch = strings.TrimSpace(cloneRes.Checkout.DefaultBranch)
		}
		if defBranch == "" {
			defBranch = strings.TrimSpace(cloneRes.Checkout.Branch)
		}
		repoURL := strings.TrimSpace(cloneRes.Checkout.RemoteURL)
		if repoURL == "" {
			repoURL = normalizeDirectCloneURL(rawURL)
		}
		proj, err := callCreateProjectWithFallback(ctx, st.Backend, protocol.ProjectCreateParams{
			HostID:        rpcHostID,
			Name:          projName,
			RootPath:      clonedPath,
			RepoURL:       repoURL,
			DefaultBranch: defBranch,
		})
		if err != nil {
			return err
		}
		created = proj
		setupConfigured, _ = autoConfigureClonedProjectSetup(ctx, st.Backend, rpcHostID, clonedPath, &created)
		return nil
	}, func(err error) {
		if ms.OpenSeq == openSeq {
			ms.URLBusy = false
		}
		if err != nil {
			if ms.OpenSeq == openSeq {
				ms.URLError = err.Error()
			}
			st.PushToast(state.ToastError, "Clone failed", err.Error())
			return
		}
		if created.ID == "" {
			if ms.OpenSeq == openSeq {
				ms.URLError = "daemon returned empty project ID"
			}
			return
		}
		if created.HostID == "" && rpcHostID != "" {
			created.HostID = rpcHostID
		}
		if setupConfigured {
			st.PushToast(state.ToastSuccess, "Project cloned · Setup configured", created.Name)
		} else {
			st.PushToast(state.ToastSuccess, "Repository cloned", created.Name)
		}
		finishAddProjectSelection(st, created)
	})
}

// --- Pure text/URL helpers ---

func filterGitHubRepos(repos []protocol.GitHubRepo, query, lastFetchedQ string) []protocol.GitHubRepo {
	if query == "" || query == strings.TrimSpace(lastFetchedQ) {
		return repos
	}
	low := strings.ToLower(query)
	out := make([]protocol.GitHubRepo, 0, len(repos))
	for _, r := range repos {
		hay := strings.ToLower(r.FullName + " " + r.Description + " " + r.Language)
		if strings.Contains(hay, low) {
			out = append(out, r)
		}
	}
	return out
}

func looksLikeGitRepoRef(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, " \t\n\r") {
		return false
	}
	low := strings.ToLower(s)
	if strings.HasPrefix(low, "https://") ||
		strings.HasPrefix(low, "http://") ||
		strings.HasPrefix(low, "ssh://") ||
		strings.HasPrefix(low, "git@") {
		return true
	}
	if strings.HasPrefix(s, "/") || strings.HasPrefix(s, ".") || strings.HasPrefix(s, "~") {
		return false
	}
	parts := strings.Split(s, "/")
	return len(parts) == 2 && parts[0] != "" && parts[1] != "" && parts[0] != "." && parts[0] != ".." && parts[1] != "." && parts[1] != ".."
}

func hasMatchingGitHubRepo(repos []protocol.GitHubRepo, query string) bool {
	normQ := state.NormalizeRepoRef(query)
	if normQ == "" {
		return false
	}
	for _, r := range repos {
		if state.NormalizeRepoRef(r.FullName) == normQ || state.NormalizeRepoRef(r.CloneURL) == normQ {
			return true
		}
	}
	return false
}

func normalizeDirectCloneURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	low := strings.ToLower(s)
	if strings.HasPrefix(low, "https://") ||
		strings.HasPrefix(low, "http://") ||
		strings.HasPrefix(low, "ssh://") ||
		strings.HasPrefix(low, "git@") {
		return s
	}
	if ref := state.NormalizeRepoRef(s); ref != "" {
		return "https://github.com/" + ref + ".git"
	}
	return s
}

func deriveModalRepoName(repoRef, path string) string {
	if trimmedPath := strings.TrimRight(strings.TrimSpace(path), "/"); trimmedPath != "" {
		if base := filepath.Base(trimmedPath); base != "" && base != "." && base != "/" {
			return base
		}
	}
	u := strings.TrimSpace(repoRef)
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
