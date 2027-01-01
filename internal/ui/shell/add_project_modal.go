package shell

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// addProjectModalState holds per-open modal state inside the DialogBase scope.
type addProjectModalState struct {
	ctx      *ui.Context
	pal      *ui.Signal[theme.Palette]
	rev      *ui.Signal[uint64]
	OpenSeq  uint64
	FolderOf string // see state.AddProjectModalState
	HostID   string
	TabIdx   *ui.Signal[int]

	// Clone destination directory (Local Mac & Remote VPS)
	CloneBaseDir          *ui.Signal[string]
	EditingCloneBaseDir   bool
	BrowsingRemoteCloneTo bool

	// GitHub tab
	GHQuery         *ui.Signal[string]
	GHLastFetchedQ  string
	GHHasFetched    bool
	GHLoading       bool
	GHSeq           uint64
	GHDebounceGen   uint64
	GHRepos         []protocol.GitHubRepo
	GHAvailable     bool
	GHAuthenticated bool
	GHAccount       string
	GHError         string
	GHBusyKey       string
	ghTimerCancel   func()

	// Folder tab
	FolderPath          *ui.Signal[string]
	FolderName          *ui.Signal[string]
	FolderInitGit       *ui.Signal[bool]
	ApplySuggestedSetup *ui.Signal[bool]
	FolderLastInsp      string
	FolderInspectSeq    uint64
	FolderDebounce      uint64
	FolderInspecting    bool
	FolderInsp          *protocol.ProjectInspectDirResult
	FolderInspErr       string
	FolderSubmitting    bool
	FolderError         string
	folderTimerCancel   func()

	// Auto-discovered checkouts (Folder tab)
	CheckoutsLoaded  bool
	CheckoutsLoading bool
	CheckoutsSeq     uint64
	Checkouts        []protocol.CheckoutInfo
	CheckoutsFilter  *ui.Signal[string]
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
	URLInput  *ui.Signal[string]
	URLName   *ui.Signal[string]
	URLBranch *ui.Signal[string]
	URLBusy   bool
	URLError  string

	ActionError string
}

func (ms *addProjectModalState) touch() {
	if ms != nil && ms.rev != nil {
		ms.rev.Update(func(n uint64) uint64 { return n + 1 })
	}
}

func (ms *addProjectModalState) cancelTimers() {
	if ms == nil {
		return
	}
	if ms.ghTimerCancel != nil {
		ms.ghTimerCancel()
		ms.ghTimerCancel = nil
	}
	if ms.folderTimerCancel != nil {
		ms.folderTimerCancel()
		ms.folderTimerCancel = nil
	}
}

// AddProjectDialog renders Nova's unified frosted Add Project modal whenever
// st.AddProjectModal.Open is true. Mounted right after NewCaptainDialog in
// RootView so opening "+ Add project…" from inside New Captain floats cleanly
// on top of it.
func AddProjectDialog(st *state.AppState) {
	open := ui.NewSignal(st != nil && st.AddProjectModal.Open)
	ui.Watch(func() bool {
		_ = st.Track(state.DomainModal)
		return st != nil && st.AddProjectModal.Open
	}, func(v, _ bool) {
		open.Set(v)
	})
	ui.Watch(open.Get, func(isOpen, wasOpen bool) {
		if !isOpen && wasOpen && st != nil && st.AddProjectModal.Open {
			st.CloseAddProjectModal()
		}
	})

	theme.CoverWhile(open)
	ui.DialogBase(open, func(backdrop, panel ui.Element) {
		if st == nil {
			return
		}
		c := ui.Current()
		pal := theme.Current()
		palSig := watchPalette(st)
		hostID := st.AddProjectModal.HostID
		isCloud := st.IsCloudProviderHost(hostID)
		isLocalMac := st.IsLocalMacHost(hostID)
		isRemoteVPS := !isCloud && !isLocalMac

		ms := newAddProjectModalState(c, st, hostID, isCloud)
		ms.pal = palSig
		ui.OnCleanup(ms.cancelTimers)

		backdrop.Style(
			s.Background(func() s.Color { return palSig.Get().Scrim }),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Padding(theme.Space24),
		)
		theme.ModalSurface(panel, theme.Palette{}).
			Key("add-project-modal").
			Style(
				s.Width(580),
				s.MaxHeight(640),
				s.Padding(theme.Space20),
				s.Gap(theme.Space12),
				s.Overflow(s.Clip),
				theme.Enter(theme.EnterPop),
			)

		closeLabel := "Close Add Project"
		if ms.FolderOf != "" {
			closeLabel = "Close Change Folder"
		}
		// Header: Title + Host pill + close button
		theme.SurfaceRow(theme.Roles.Popover).Key("add-proj-header").
			Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8), s.NoShrink(true)).
			Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
					theme.Icon("folder.badge.plus", theme.IconRow, pal.AccentInk)
					title := "Add Project"
					if ms.FolderOf != "" {
						title = "Change Folder"
					}
					theme.Label(theme.Heading, title, s.Color{}).Style(s.SingleLine(true))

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
					theme.Chip(theme.ChipSpec{Kind: theme.ChipNeutral, Icon: hostIcon, Label: hostLabel})
				})

				theme.IconButton("xmark", closeLabel, false).
					Key("add-proj-close").
					OnClick(func() {
						st.CloseAddProjectModal()
					})
			})

		// Segmented tabs
		ui.Row().Key("add-proj-tab-row").Style(s.Width(s.Fill), s.NoShrink(true)).Children(func() {
			if ms.FolderOf != "" {
				theme.Label(theme.Small, "Choose the folder that has the project now. Nova moves nothing on disk.", s.Palette.TextMuted)
			} else if isCloud {
				theme.Segmented(ms.TabIdx, "GitHub", "Git URL").
					Key("add-proj-tabs-cloud").
					Label("Add project source")
			} else {
				theme.Segmented(ms.TabIdx, "GitHub", "Folder", "Git URL").
					Key("add-proj-tabs").
					Label("Add project source")
			}
		})

		tabMemo := ui.NewMemo(func() string {
			return activeAddProjectTab(isCloud, ms.TabIdx.Get())
		})

		// Trigger initial auto-fetches when entering a tab (inside Watch apply, never view body).
		ui.Watch(tabMemo.Get, func(tab, _ string) {
			switch tab {
			case "github":
				if !ms.GHHasFetched && !ms.GHLoading {
					fetchGitHubReposForModal(st, ms, hostID, "")
				}
			case "folder":
				if ms.FolderOf == "" && !ms.CheckoutsLoaded && !ms.CheckoutsLoading {
					fetchCheckoutsForModal(st, ms, hostID)
				}
				if !isLocalMac && !ms.BrowseLoaded && !ms.BrowseLoading {
					fetchRemoteDirsForModal(st, ms, hostID, "")
				}
			}
		})

		// Scrollable body with right gutter so vertical scrollbar never overlaps buttons
		ui.DynamicOn(tabMemo.Get, func(tab string) {
			ui.ScrollView().Key("add-proj-body-"+tab).
				Style(s.Grow(1), s.Width(s.Fill)).
				Children(func() {
					ui.Column().Key("add-proj-body-inner-"+tab).
						Style(s.Width(s.Fill), s.Padding(0, 14, 0, 0), s.Gap(10)).
						Children(func() {
							switch tab {
							case "github":
								renderAddProjectGitHubTab(st, ms, hostID, isCloud, isLocalMac)
							case "folder":
								renderAddProjectFolderTab(st, ms, hostID, isLocalMac)
							case "url":
								renderAddProjectURLTab(st, ms, hostID, isCloud, isLocalMac)
							}
						})
				})
		})

		hasActionErr := ui.NewMemo(func() bool {
			_ = ms.rev.Get()
			return ms.ActionError != ""
		})
		ui.Show(hasActionErr, func() {
			ui.Row().Key("add-proj-action-err").
				Style(
					s.Width(s.Fill),
					s.Padding(8, 10),
					s.Radius(theme.RowRadius),
					s.Background(func() s.Color { return ms.pal.Get().DangerSoft }),
					s.Align(s.Center),
					s.Gap(8),
					s.NoShrink(true),
				).
				Children(func() {
					theme.Icon("exclamationmark.triangle", 13, s.Palette.Danger).Style(s.NoShrink(true))
					theme.Small.Apply(ui.Text(func() string {
						_ = ms.rev.Get()
						return ms.ActionError
					})).Style(s.TextColor(func() s.Color { return ms.pal.Get().DangerInk }), s.Grow(1))
				})
		})
	})
}

func newAddProjectModalState(c *ui.Context, st *state.AppState, hostID string, isCloud bool) *addProjectModalState {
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
	return &addProjectModalState{
		ctx:                 c,
		rev:                 ui.NewSignal(uint64(0)),
		OpenSeq:             st.AddProjectModal.OpenSeq,
		FolderOf:            st.AddProjectModal.FolderOf,
		HostID:              hostID,
		TabIdx:              ui.NewSignal(tabIdx),
		CloneBaseDir:        ui.NewSignal(strings.TrimSpace(st.Preferences.CloneFolder)),
		GHQuery:             ui.NewSignal(""),
		GHAvailable:         true,
		GHAuthenticated:     true,
		FolderPath:          ui.NewSignal(""),
		FolderName:          ui.NewSignal(""),
		FolderInitGit:       ui.NewSignal(false),
		ApplySuggestedSetup: ui.NewSignal(false),
		CheckoutsFilter:     ui.NewSignal(""),
		URLInput:            ui.NewSignal(""),
		URLName:             ui.NewSignal(""),
		URLBranch:           ui.NewSignal(""),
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

// typeFirst gives the first field of a tab the keyboard as the tab opens, but not
// while the arrow keys go through the tabs.
func typeFirst(field ui.Element) {
	if c := ui.Current(); !c.KeyDown(ui.KeyLeft) && !c.KeyDown(ui.KeyRight) {
		field.AutoFocus()
	}
}

// finishAddProjectSelection gives proj to what opened the dialog of ms. Another
// one may show by the time that a project is made.
func finishAddProjectSelection(st *state.AppState, ms *addProjectModalState, proj protocol.Project) {
	if st == nil {
		return
	}
	if proj.ID != "" {
		st.UpsertProject(proj)
	}
	if !st.AddProjectModal.Open || st.AddProjectModal.OpenSeq != ms.OpenSeq {
		return
	}
	cb := st.AddProjectModal.OnCreated
	st.CloseAddProjectModal()
	if cb != nil {
		cb(proj)
	} else {
		st.ComposeInProject(proj.ID)
	}
}

// --- GitHub Tab ---

func renderAddProjectGitHubTab(st *state.AppState, ms *addProjectModalState, hostID string, isCloud, isLocalMac bool) {
	// Debounced search when GHQuery changes
	ui.Watch(ms.GHQuery.Get, func(q, prev string) {
		if q != prev {
			scheduleGitHubSearch(st, ms, hostID)
		}
	})

	// Search bar (mounted once so typing keeps focus & caret)
	ui.Row().Key("add-proj-gh-search-row").Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
		typeFirst(theme.Field(ms.GHQuery, theme.FieldSpec{Size: theme.SizeLarge}).
			Placeholder("Search GitHub repositories or paste owner/repo…").
			OnSubmit(func() {
				fetchGitHubReposForModal(st, ms, hostID, strings.TrimSpace(ms.GHQuery.Peek()))
			}).
			Style(s.Grow(1)).
			Key("add-proj-gh-query").
			Label("Search GitHub repositories"))

		hasQuery := ui.NewMemo(func() bool { return strings.TrimSpace(ms.GHQuery.Get()) != "" })
		ui.DynamicOn(hasQuery.Get, func(hq bool) {
			searchLbl := "Refresh"
			if hq {
				searchLbl = "Search"
			}
			theme.Button("add-proj-gh-search-btn", theme.ButtonSpec{Variant: theme.ButtonSecondary, Label: searchLbl}).
				Disabled(func() bool { _ = ms.rev.Get(); return ms.GHLoading }).
				Label("Search GitHub").
				OnClick(func() {
					fetchGitHubReposForModal(st, ms, hostID, strings.TrimSpace(ms.GHQuery.Peek()))
				})
		})
	})

	ui.Dynamic(func() {
		_ = ms.rev.Get()
		_ = st.Track(state.DomainTheme)
		pal := theme.Current()
		if ms.GHAccount != "" && ms.GHAuthenticated {
			ui.Row().Key("add-proj-gh-acct").Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
				theme.Icon("person.crop.circle", 12, pal.TextMuted)
				theme.Label(theme.Small, "GitHub account: @"+ms.GHAccount, pal.TextMuted).Style(s.SingleLine(true))
			})
		}
	})

	// Clone destination bar (Local Mac & Remote VPS, NOT Cloud)
	if !isCloud {
		renderCloneDestinationBar(st, ms, hostID, isLocalMac, "gh")
	}

	ui.Dynamic(func() {
		_ = ms.rev.Get()
		_ = st.Track(state.DomainData, state.DomainTheme)
		pal := theme.Current()
		trimmedQ := strings.TrimSpace(ms.GHQuery.Get())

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
			ui.Column().Key("add-proj-gh-auth-banner").
				Style(s.Width(s.Fill), s.Padding(10, 12), s.Radius(theme.CardRadius), s.Background(pal.WarningSoft), s.Gap(8)).
				Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
						theme.Icon("exclamationmark.triangle", theme.IconControl, pal.Warning).Style(s.NoShrink(true))
						theme.Label(theme.Small, errMsg, pal.Text).Style(s.Grow(1))
					})
					ui.Row().Style(s.Width(s.Fill), s.Justify(s.End)).Children(func() {
						theme.Button("add-proj-gh-use-url", theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: "Use Git URL instead"}).
							OnClick(func() {
								q := strings.TrimSpace(ms.GHQuery.Peek())
								if looksLikeGitRepoRef(q) {
									ms.URLInput.Set(q)
								}
								if isCloud {
									ms.TabIdx.Set(1)
								} else {
									ms.TabIdx.Set(2)
								}
							})
					})
				})
		} else if ms.GHError != "" && len(ms.GHRepos) == 0 {
			ui.Row().Key("add-proj-gh-err").
				Style(s.Width(s.Fill), s.Padding(theme.Space8, 10), s.Radius(theme.RowRadius), s.Background(pal.DangerSoft), s.Align(s.Center), s.Gap(8)).
				Children(func() {
					theme.Icon("exclamationmark.triangle", 13, pal.Danger).Style(s.NoShrink(true))
					theme.Label(theme.Small, ms.GHError, pal.DangerInk).Style(s.Grow(1))
				})
		}

		// Filter already-loaded repos immediately while typing
		filtered := filterGitHubRepos(ms.GHRepos, trimmedQ, ms.GHLastFetchedQ)

		// Smart paste fallback when query looks like a Git URL or owner/repo and isn't already listed
		if looksLikeGitRepoRef(trimmedQ) && !hasMatchingGitHubRepo(filtered, trimmedQ) {
			renderSmartPasteRepoRow(st, ms, hostID, trimmedQ, isCloud)
		}

		if ms.GHLoading && len(filtered) == 0 {
			ui.Row().Key("add-proj-gh-loading").
				Style(s.Width(s.Fill), s.Padding(20, 12), s.Align(s.Center), s.Justify(s.Center), s.Gap(8)).
				Children(func() {
					theme.Spinner(14, pal.Accent)
					theme.Label(theme.Body, "Loading GitHub repositories…", pal.TextMuted)
				})
			return
		}

		if len(filtered) == 0 {
			if ms.GHHasFetched && ms.GHAvailable && ms.GHAuthenticated {
				ui.Column().Key("add-proj-gh-empty").
					Style(s.Width(s.Fill), s.Padding(20, 12), s.Align(s.Center), s.Justify(s.Center), s.Gap(4)).
					Children(func() {
						theme.Label(theme.BodyStrong, "No matching repositories", pal.Text)
						theme.Label(theme.Small, "Try another search query or paste owner/repo directly.", pal.TextMuted)
					})
			}
			return
		}

		ui.Column().Key("add-proj-gh-list").Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
			for _, repo := range filtered {
				r := repo
				renderGitHubRepoRow(st, ms, hostID, r, isCloud)
			}
		})
	})
}

func renderSmartPasteRepoRow(st *state.AppState, ms *addProjectModalState, hostID, query string, isCloud bool) {
	pal := theme.Current()
	existing, isDup := findExistingProjectForModal(st, hostID, "", query)
	busy := ms.GHBusyKey == "paste:"+query

	ui.Row().Key("add-proj-gh-smart-paste").
		Style(s.Width(s.Fill), s.Padding(10, 12), s.Radius(theme.CardRadius), s.Background(pal.AccentSoft), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10)).
		Children(func() {
			ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
				theme.Label(theme.BodyStrong, query, pal.Text).Style(s.SingleLine(true))
				theme.Small.Apply(ui.Text(func() string {
					if pid, ok := state.ParseCloudProviderHostID(hostID); ok {
						if state.SandboxProviderIsLocal(pid) {
							return "Add directly for Docker sandboxes"
						}
						return "Add directly for Cloud sandboxes"
					}
					if baseDir := strings.TrimSpace(ms.CloneBaseDir.Get()); baseDir != "" {
						return "Clone into " + baseDir
					}
					return "Direct repository reference"
				})).Style(s.TextColor(pal.TextMuted), s.SingleLine(true))
			})

			if isDup {
				ui.Row().Style(s.Align(s.Center), s.Gap(6), s.NoShrink(true)).Children(func() {
					theme.Badge("Added", pal.Success, pal.SuccessSoft)
					theme.Button("add-proj-paste-select", theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: "Select"}).
						OnClick(func() {
							finishAddProjectSelection(st, ms, existing)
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
				btn := theme.Button("add-proj-paste-go", theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: lbl})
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
						cloneAndAddProjectFromModal(st, ms, hostID, "paste:"+query, query, repoName, ms.CloneBaseDir.Peek(), "")
					}
				})
			}
		})
}

func renderGitHubRepoRow(st *state.AppState, ms *addProjectModalState, hostID string, repo protocol.GitHubRepo, isCloud bool) {
	c := ui.Current()
	pal := theme.Current()
	existing, isDup := findExistingProjectForModal(st, hostID, "", repo.FullName)
	if !isDup && repo.CloneURL != "" {
		existing, isDup = findExistingProjectForModal(st, hostID, "", repo.CloneURL)
	}
	rowKey := "gh:" + repo.FullName
	rowBusy := ms.GHBusyKey == rowKey

	ui.Row().Key("add-proj-gh-row-"+repo.FullName).
		Style(s.Width(s.Fill), s.Padding(9, 12), s.Radius(theme.CardRadius), s.Background(pal.Surface), s.BorderWidth(theme.HairlineWidth), s.BorderColor(pal.Border), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10)).
		Children(func() {
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(3)).Children(func() {
				// Name + Private/Archived/Fork badges
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6), s.Wrap(true)).Children(func() {
					theme.Label(theme.BodyStrong, repo.FullName, pal.Text).Style(s.SingleLine(true))
					if repo.Private {
						theme.Pill("lock", "Private", pal.TextMuted, pal.Card)
					}
					if repo.Archived {
						theme.Badge("Archived", pal.Warning, pal.WarningSoft)
					}
					if repo.Fork {
						theme.Badge("Fork", pal.TextMuted, pal.Card)
					}
				})

				if desc := strings.TrimSpace(repo.Description); desc != "" {
					theme.Label(theme.Small, desc, pal.TextSecondary).Style(s.SingleLine(true))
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
					theme.Label(theme.Small, strings.Join(metaParts, " · "), pal.TextMuted).Style(s.SingleLine(true))
				}
			})

			// Right action area
			ui.Row().Style(s.Align(s.Center), s.Gap(6), s.NoShrink(true)).Children(func() {
				if isDup {
					theme.Badge("Added", pal.Success, pal.SuccessSoft)
					theme.Button("add-proj-gh-select-"+repo.FullName, theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: "Select"}).
						Tooltip("Select " + repo.FullName).
						OnClick(func() {
							finishAddProjectSelection(st, ms, existing)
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
					btn := theme.Button("add-proj-gh-add-"+repo.FullName, theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: lbl}).Tooltip("Add " + repo.FullName)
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
					btn := theme.Button("add-proj-gh-clone-"+repo.FullName, theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: lbl}).Tooltip("Clone & Add " + repo.FullName)
					if ms.GHBusyKey != "" {
						btn.Disabled(true)
					}
					btn.OnClick(func() {
						if ms.GHBusyKey != "" {
							return
						}
						cloneAndAddProjectFromModal(st, ms, hostID, rowKey, cloneURL, repoName, ms.CloneBaseDir.Peek(), repo.DefaultBranch)
					})
				}
			})
		})
}

func renderCloneDestinationBar(st *state.AppState, ms *addProjectModalState, hostID string, isLocalMac bool, scope string) {
	ui.Column().Key("add-proj-clone-dest-"+scope).
		Style(
			s.Width(s.Fill),
			s.Padding(8, 10),
			s.Radius(theme.CardRadius),
			s.Background(func() s.Color { return ms.pal.Get().Surface }),
			s.BorderWidth(theme.HairlineWidth),
			s.BorderColor(func() s.Color { return ms.pal.Get().Border }),
			s.Gap(6),
		).
		Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
				ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(6)).Children(func() {
					theme.Icon("folder", 12.5, s.Palette.TextMuted).Style(s.NoShrink(true))
					theme.Label(theme.Small, "Clone into:", s.Palette.TextMuted).Style(s.NoShrink(true), s.SingleLine(true))
					theme.Mono.Apply(ui.Text(func() string {
						if destLabel := strings.TrimSpace(ms.CloneBaseDir.Get()); destLabel != "" {
							return destLabel
						}
						return "Default clone folder"
					})).Style(s.TextColor(func() s.Color { return ms.pal.Get().Text }), s.SingleLine(true))
				})

				theme.Button("add-proj-clone-change-"+scope, theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: "Change folder…"}).
					OnClick(func() {
						if isLocalMac && st.OnBrowseFolder != nil {
							st.OnBrowseFolder(func(picked string) {
								if p := strings.TrimSpace(picked); p != "" {
									ms.CloneBaseDir.Set(p)
								}
							})
							return
						}
						ms.EditingCloneBaseDir = !ms.EditingCloneBaseDir
						if !ms.EditingCloneBaseDir {
							ms.BrowsingRemoteCloneTo = false
						}
						ms.touch()
					})
			})

			editingMemo := ui.NewMemo(func() bool {
				_ = ms.rev.Get()
				return ms.EditingCloneBaseDir
			})
			ui.Show(editingMemo, func() {
				placeholder := "~/Projects"
				if !isLocalMac {
					placeholder = "/srv/repos"
				}
				ui.Row().Key("add-proj-clone-edit-"+scope).Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
					theme.Field(ms.CloneBaseDir, theme.FieldSpec{}).
						Placeholder(placeholder).
						Style(s.Grow(1)).
						Key("add-proj-clone-input-" + scope).
						Label("Clone destination folder")

					if !isLocalMac {
						ui.Dynamic(func() {
							_ = ms.rev.Get()
							browseLbl := "Browse"
							if ms.BrowsingRemoteCloneTo {
								browseLbl = "Hide"
							}
							theme.Button("add-proj-clone-remote-browse-"+scope, theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: browseLbl}).
								OnClick(func() {
									ms.BrowsingRemoteCloneTo = !ms.BrowsingRemoteCloneTo
									if ms.BrowsingRemoteCloneTo && !ms.BrowseLoaded && !ms.BrowseLoading {
										fetchRemoteDirsForModal(st, ms, hostID, ms.CloneBaseDir.Peek())
									} else {
										ms.touch()
									}
								})
						})
					}
					theme.Button("add-proj-clone-done-"+scope, theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: "Done"}).
						OnClick(func() {
							ms.EditingCloneBaseDir = false
							ms.BrowsingRemoteCloneTo = false
							ms.touch()
						})
				})

				if !isLocalMac {
					browsingMemo := ui.NewMemo(func() bool {
						_ = ms.rev.Get()
						return ms.BrowsingRemoteCloneTo
					})
					ui.Show(browsingMemo, func() {
						ui.Dynamic(func() {
							_ = ms.rev.Get()
							_ = st.Track(state.DomainTheme)
							renderCompactRemoteDirPicker(st, ms, hostID, scope, func(chosenPath string) {
								ms.CloneBaseDir.Set(chosenPath)
								ms.EditingCloneBaseDir = false
								ms.BrowsingRemoteCloneTo = false
								ms.touch()
							})
						})
					})
				}
			})
		})
}

func renderCompactRemoteDirPicker(st *state.AppState, ms *addProjectModalState, hostID, scope string, onPick func(path string)) {
	pal := theme.Current()
	ui.Column().Key("add-proj-remote-clone-browser-"+scope).
		Style(s.Width(s.Fill), s.Padding(8), s.Radius(theme.ControlRadius), s.Background(pal.Card), s.BorderWidth(theme.HairlineWidth), s.BorderColor(pal.Border), s.Gap(6)).
		Children(func() {
			if len(ms.BrowseQuickRoots) > 0 {
				ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(4)).Children(func() {
					for _, root := range ms.BrowseQuickRoots {
						r := root
						theme.Button("add-proj-rcb-root-"+scope+"-"+r, theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: filepath.Base(r)}).
							Tooltip(r).
							OnClick(func() {
								fetchRemoteDirsForModal(st, ms, hostID, r)
							})
					}
				})
			}

			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(6)).Children(func() {
				upBtn := theme.Button("add-proj-rcb-up-"+scope, theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: "↑ Up"})
				if ms.BrowseParentPath == "" || ms.BrowseLoading {
					upBtn.Disabled(true)
				}
				upBtn.OnClick(func() {
					if ms.BrowseParentPath != "" {
						fetchRemoteDirsForModal(st, ms, hostID, ms.BrowseParentPath)
					}
				})
				theme.Label(theme.Mono, ms.BrowsePath, pal.TextSecondary).Style(s.Grow(1), s.SingleLine(true))
				useBtn := theme.Button("add-proj-rcb-use-"+scope, theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: "Use"})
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
				ui.ScrollView().Key("add-proj-rcb-scroll-"+scope).
					Style(s.Width(s.Fill), s.MaxHeight(160)).
					Children(func() {
						ui.Column().Key("add-proj-rcb-list-"+scope).
							Style(s.Width(s.Fill), s.Padding(0, 12, 0, 0), s.Gap(2)).
							Children(func() {
								for _, entry := range ms.BrowseEntries {
									e := entry
									row := ui.ButtonBase().Key("add-proj-rcb-ent-"+scope+"-"+e.Path).
										Style(
											s.Width(s.Fill),
											s.Height(26),
											s.Padding(0, 8),
											s.Radius(theme.ControlRadius),
											s.Align(s.Center),
											s.Justify(s.SpaceBetween),
											s.Gap(6),
											s.Background(s.Transparent),
											s.Hover(s.Background(pal.Hover)),
										).
										Label(e.Name)
									row.OnClick(func() {
										fetchRemoteDirsForModal(st, ms, hostID, e.Path)
									})
									row.Children(func() {
										ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
											theme.Icon("folder", 12, pal.TextMuted)
											theme.Label(theme.Small, e.Name, pal.Text).Style(s.SingleLine(true))
										})
										if e.IsGitRepo {
											theme.Badge(".git", pal.Success, pal.SuccessSoft)
										}
									})
								}
							})
					})
			}
		})
}

// --- Folder Tab ---

func renderAddProjectFolderTab(st *state.AppState, ms *addProjectModalState, hostID string, isLocalMac bool) {
	ui.Watch(ms.FolderPath.Get, func(p, prev string) {
		if p != prev {
			ms.FolderError = ""
			ms.touch()
			scheduleFolderInspect(st, ms, hostID)
		}
	})

	if isLocalMac {
		renderLocalFolderPickerSection(st, ms, hostID)
	} else {
		renderRemoteFolderBrowserSection(st, ms, hostID)
	}

	// Live project.inspectDir preview strip
	ui.Dynamic(func() {
		if ms.FolderOf != "" {
			return // It is about adding one. The hub checks the folder.
		}
		_ = ms.rev.Get()
		_ = ms.FolderPath.Get()
		_ = st.Track(state.DomainData, state.DomainTheme)
		renderFolderInspectPreview(st, ms, hostID)
	})

	// Optional Display Name + Primary Add Project submit row (Name field mounted once!)
	ui.Row().Key("add-proj-folder-submit-row").Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
		if ms.FolderOf == "" {
			theme.Field(ms.FolderName, theme.FieldSpec{Size: theme.SizeLarge}).
				Placeholder("Display name (optional)").
				OnSubmit(func() { submitFolderProjectFromModal(st, ms, hostID) }).
				Style(s.Grow(1)).
				Key("add-proj-folder-name").
				Label("Display name")
		}

		submittingMemo := ui.NewMemo(func() bool {
			_ = ms.rev.Get()
			return ms.FolderSubmitting
		})
		ui.DynamicOn(submittingMemo.Get, func(submitting bool) {
			addLbl, does := "Add Project", "Confirm Add Project"
			switch {
			case ms.FolderOf != "" && submitting:
				addLbl, does = "Changing…", "Confirm Change Folder"
			case ms.FolderOf != "":
				addLbl, does = "Change Folder", "Confirm Change Folder"
			case submitting:
				addLbl = "Adding…"
			}
			theme.Button("add-proj-folder-submit", theme.ButtonSpec{Variant: theme.ButtonPrimary, Label: addLbl}).
				Disabled(func() bool {
					_ = ms.rev.Get()
					return ms.FolderSubmitting || strings.TrimSpace(ms.FolderPath.Get()) == ""
				}).
				Label(does).
				OnClick(func() {
					submitFolderProjectFromModal(st, ms, hostID)
				})
		})
	})

	hasFolderErr := ui.NewMemo(func() bool {
		_ = ms.rev.Get()
		return ms.FolderError != ""
	})
	ui.Show(hasFolderErr, func() {
		theme.Small.Apply(ui.Text(func() string {
			_ = ms.rev.Get()
			return ms.FolderError
		})).Style(s.TextColor(func() s.Color { return ms.pal.Get().DangerInk }))
	})

	// Auto-discovered repos section
	if ms.FolderOf != "" {
		return
	}
	renderDiscoveredCheckoutsSection(st, ms, hostID, isLocalMac)
}

func renderLocalFolderPickerSection(st *state.AppState, ms *addProjectModalState, hostID string) {
	ui.Row().Key("add-proj-local-path-row").Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
		typeFirst(theme.Field(ms.FolderPath, theme.FieldSpec{Size: theme.SizeLarge}).
			Placeholder("/Users/you/Projects/my-app").
			OnSubmit(func() { submitFolderProjectFromModal(st, ms, hostID) }).
			Style(s.Grow(1)).
			Key("add-proj-folder-path").
			Label("Folder path"))

		chooseBtn := theme.Button("add-proj-choose-folder", theme.ButtonSpec{Variant: theme.ButtonSecondary, Label: "Choose Folder…"})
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
				ms.FolderPath.Set(p)
				ms.FolderError = ""
				inspectFolderForModal(st, ms, hostID, p)
			})
		})
	})
}

func renderRemoteFolderBrowserSection(st *state.AppState, ms *addProjectModalState, hostID string) {
	// Path bar + Use this folder
	ui.Row().Key("add-proj-remote-path-row").Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
		theme.Button("add-proj-browse-up", theme.ButtonSpec{Variant: theme.ButtonSecondary, Label: "↑ Up"}).
			Disabled(func() bool {
				_ = ms.rev.Get()
				return ms.BrowseParentPath == "" || ms.BrowseLoading
			}).
			OnClick(func() {
				if ms.BrowseParentPath != "" {
					fetchRemoteDirsForModal(st, ms, hostID, ms.BrowseParentPath)
				}
			})

		typeFirst(theme.Field(ms.FolderPath, theme.FieldSpec{Size: theme.SizeLarge}).
			Placeholder("/srv/repos/myapp").
			OnSubmit(func() {
				target := strings.TrimSpace(ms.FolderPath.Peek())
				if target != "" && target == strings.TrimSpace(ms.BrowsePath) && !ms.BrowseLoading {
					submitFolderProjectFromModal(st, ms, hostID) // Its folders show already.
				} else if target != "" {
					fetchRemoteDirsForModal(st, ms, hostID, target)
					inspectFolderForModal(st, ms, hostID, target)
				}
			}).
			Style(s.Grow(1)).
			Key("add-proj-remote-path").
			Label("Remote folder path"))

		theme.Button("add-proj-use-folder", theme.ButtonSpec{Variant: theme.ButtonSecondary, Label: "Use this folder"}).
			Disabled(func() bool {
				_ = ms.rev.Get()
				return strings.TrimSpace(ms.BrowsePath) == "" && strings.TrimSpace(ms.FolderPath.Get()) == ""
			}).
			OnClick(func() {
				target := strings.TrimSpace(ms.BrowsePath)
				if target == "" {
					target = strings.TrimSpace(ms.FolderPath.Peek())
				}
				if target != "" {
					ms.FolderPath.Set(target)
					inspectFolderForModal(st, ms, hostID, target)
				}
			})
	})

	ui.Dynamic(func() {
		_ = ms.rev.Get()
		_ = st.Track(state.DomainTheme)
		pal := theme.Current()

		// Quick root chips
		if len(ms.BrowseQuickRoots) > 0 {
			ui.Row().Key("add-proj-quick-roots").Style(s.Width(s.Fill), s.Wrap(true), s.Gap(6)).Children(func() {
				for _, root := range ms.BrowseQuickRoots {
					r := root
					label := filepath.Base(r)
					if label == "" || label == "/" || label == "." {
						label = r
					}
					active := filepath.Clean(ms.BrowsePath) == filepath.Clean(r)
					bg := pal.Hover
					hoverBg := pal.Active
					if active {
						bg = pal.AccentSoft
						hoverBg = pal.AccentSoft
					}
					chip := ui.ButtonBase().Key("add-proj-qroot-"+r).
						Style(
							s.Height(theme.SizeCompact.Height()),
							s.Padding(0, theme.Space8),
							s.Radius(theme.PillRadius),
							s.Align(s.Center),
							s.Gap(theme.Space4),
							s.Background(bg),
							s.Hover(s.Background(hoverBg)),
							theme.HoverFade,
						).
						Tooltip(r).
						Label(r)
					chip.OnClick(func() {
						fetchRemoteDirsForModal(st, ms, hostID, r)
					})
					chip.Children(func() {
						theme.Icon("folder", 11, pal.TextMuted)
						theme.Label(theme.Small, label, pal.Text).Style(s.SingleLine(true))
					})
				}
			})
		}

		// Browser directory list box
		ui.Column().Key("add-proj-remote-browser").
			Style(s.Width(s.Fill), s.Padding(8), s.Radius(theme.CardRadius), s.Background(pal.Surface), s.BorderWidth(theme.HairlineWidth), s.BorderColor(pal.Border), s.Gap(4)).
			Children(func() {
				if ms.BrowsePath != "" {
					theme.Label(theme.Mono, ms.BrowsePath, pal.TextMuted).Style(s.SingleLine(true))
				}
				if ms.BrowseError != "" {
					theme.Label(theme.Small, ms.BrowseError, pal.DangerInk)
				} else if ms.BrowseLoading && len(ms.BrowseEntries) == 0 {
					ui.Row().Style(s.Padding(8, 0), s.Align(s.Center), s.Gap(6)).Children(func() {
						theme.Spinner(13, pal.Accent)
						theme.Label(theme.Small, "Browsing remote folders…", pal.TextMuted)
					})
				} else if len(ms.BrowseEntries) == 0 {
					theme.Label(theme.Small, "No subdirectories in this folder.", pal.TextMuted).Style(s.Padding(4, 0))
				} else {
					ui.ScrollView().Key("add-proj-remote-browser-scroll").
						Style(s.Width(s.Fill), s.MaxHeight(220)).
						Children(func() {
							ui.Column().Key("add-proj-remote-browser-list").
								Style(s.Width(s.Fill), s.Padding(0, 12, 0, 0), s.Gap(2)).
								Children(func() {
									for _, entry := range ms.BrowseEntries {
										e := entry
										row := ui.ButtonBase().Key("add-proj-browse-ent-"+e.Path).
											Style(
												s.Width(s.Fill),
												s.Height(28),
												s.Padding(0, 8),
												s.Radius(theme.ControlRadius),
												s.Align(s.Center),
												s.Justify(s.SpaceBetween),
												s.Gap(8),
												s.Background(s.Transparent),
												s.Hover(s.Background(pal.Hover)),
											).
											Label(e.Name)
										row.OnClick(func() {
											ms.FolderPath.Set(e.Path)
											fetchRemoteDirsForModal(st, ms, hostID, e.Path)
											inspectFolderForModal(st, ms, hostID, e.Path)
										})
										row.Children(func() {
											ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
												ic := pal.TextMuted
												if e.IsGitRepo {
													ic = pal.Success
												}
												theme.Icon("folder", 12.5, ic)
												theme.Label(theme.Body, e.Name, pal.Text).Style(s.SingleLine(true))
											})
											if e.IsGitRepo {
												theme.Badge(".git", pal.Success, pal.SuccessSoft)
											}
										})
									}
								})
						})
				}
			})
	})
}

func renderFolderInspectPreview(st *state.AppState, ms *addProjectModalState, hostID string) {
	pal := theme.Current()
	trimmed := strings.TrimSpace(ms.FolderPath.Get())
	if trimmed == "" {
		return
	}

	if ms.FolderInspecting && ms.FolderInsp == nil {
		ui.Row().Key("add-proj-insp-loading").
			Style(s.Width(s.Fill), s.Padding(8, 10), s.Radius(theme.CardRadius), s.Background(pal.Surface), s.BorderWidth(theme.HairlineWidth), s.BorderColor(pal.Border), s.Align(s.Center), s.Gap(8)).
			Children(func() {
				theme.Spinner(13, pal.Accent)
				theme.Label(theme.Small, "Inspecting folder…", pal.TextMuted)
			})
		return
	}

	if ms.FolderInspErr != "" {
		ui.Row().Key("add-proj-insp-err").
			Style(s.Width(s.Fill), s.Padding(8, 10), s.Radius(theme.CardRadius), s.Background(pal.DangerSoft)).
			Children(func() {
				theme.Label(theme.Small, ms.FolderInspErr, pal.DangerInk)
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

	ui.Column().Key("add-proj-insp-card").
		Style(s.Width(s.Fill), s.Padding(10, 12), s.Radius(theme.CardRadius), s.Background(pal.Surface), s.BorderWidth(theme.HairlineWidth), s.BorderColor(pal.Border), s.Gap(6)).
		Children(func() {
			if isDup {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
					ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
						theme.Badge("Already added", pal.Success, pal.SuccessSoft)
						theme.Label(theme.BodyStrong, existing.Name, pal.Text).Style(s.SingleLine(true))
					})
					theme.Button("add-proj-insp-select-existing", theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: "Select existing"}).
						OnClick(func() {
							finishAddProjectSelection(st, ms, existing)
						})
				})
				return
			}

			if insp.IsGitRepo {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6), s.Wrap(true)).Children(func() {
					theme.Badge("Git repository", pal.Success, pal.SuccessSoft)
					if insp.RepoFullName != "" {
						theme.Label(theme.SmallStrong, insp.RepoFullName, pal.Text).Style(s.SingleLine(true))
					}
					br := insp.Branch
					if br == "" {
						br = insp.DefaultBranch
					}
					if br != "" {
						theme.Pill("arrow.triangle.pull", br, pal.TextSecondary, pal.Card)
					}
				})
			} else {
				note := "Not a Git repository"
				if !insp.Exists {
					note = "Not a Git repository — folder will be created if Git is initialized"
				}
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
					theme.Icon("info.circle", 13, pal.Warning)
					theme.Label(theme.Small, note, pal.TextSecondary)
				})
				ui.Checkbox(ms.FolderInitGit, "Initialize Git repository (git init)").Key("add-proj-init-git")
			}

			if len(insp.DetectedStack) > 0 {
				ui.Row().Key("add-proj-insp-stack").Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6), s.Wrap(true)).Children(func() {
					for _, tech := range insp.DetectedStack {
						theme.NeutralChip(tech)
					}
				})
			}

			if state.HasSuggestedSetup(insp) {
				ui.Column().Key("add-proj-insp-setup").
					Style(s.Width(s.Fill), s.Padding(8, 10), s.Radius(theme.ControlRadius), s.Background(pal.Card), s.BorderWidth(theme.HairlineWidth), s.BorderColor(pal.Border), s.Gap(4)).
					Children(func() {
						ui.Checkbox(ms.ApplySuggestedSetup, "Auto-configure worktree setup").Key("add-proj-apply-setup")
						if note := strings.TrimSpace(insp.SuggestedSetupNote); note != "" {
							theme.Label(theme.Small, note, pal.TextMuted)
						}
						if inst := strings.TrimSpace(insp.SuggestedInstallScript); inst != "" {
							ui.Row().Key("add-proj-insp-setup-install").
								Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).
								Children(func() {
									theme.Label(theme.Small, "Install", pal.TextMuted).Style(s.NoShrink(true), s.SingleLine(true))
									theme.Label(theme.Mono, inst, pal.TextSecondary).Style(s.Grow(1), s.SingleLine(true))
								})
						}
						if run := strings.TrimSpace(insp.SuggestedRunScript); run != "" {
							ui.Row().Key("add-proj-insp-setup-run").
								Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).
								Children(func() {
									theme.Label(theme.Small, "Run", pal.TextMuted).Style(s.NoShrink(true), s.SingleLine(true))
									theme.Label(theme.Mono, run, pal.TextSecondary).Style(s.Grow(1), s.SingleLine(true))
								})
						}
					})
			}
		})
}

func renderDiscoveredCheckoutsSection(st *state.AppState, ms *addProjectModalState, hostID string, isLocalMac bool) {
	title := "Discovered repositories"
	if !isLocalMac {
		title = "Discovered repos on host"
	}

	theme.Divider()

	ui.Row().Key("add-proj-disc-hdr").Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
		theme.SmallStrong.Apply(ui.Text(title)).Style(s.TextColor(func() s.Color { return ms.pal.Get().TextSecondary }), s.SingleLine(true))
		hasCheckouts := ui.NewMemo(func() bool {
			_ = ms.rev.Get()
			return len(ms.Checkouts) > 0
		})
		ui.Show(hasCheckouts, func() {
			theme.Field(ms.CheckoutsFilter, theme.FieldSpec{Size: theme.SizeCompact}).
				Placeholder("Filter discovered…").
				Style(s.Width(180)).
				Key("add-proj-disc-filter").
				Label("Filter discovered repositories")
		})
	})

	ui.Dynamic(func() {
		_ = ms.rev.Get()
		_ = st.Track(state.DomainData, state.DomainTheme)
		pal := theme.Current()

		if ms.CheckoutsLoading && len(ms.Checkouts) == 0 {
			ui.Row().Key("add-proj-disc-loading").Style(s.Padding(8, 0), s.Align(s.Center), s.Gap(6)).Children(func() {
				theme.Spinner(13, pal.Accent)
				theme.Label(theme.Small, "Scanning default developer folders…", pal.TextMuted)
			})
			return
		}

		filterQ := strings.ToLower(strings.TrimSpace(ms.CheckoutsFilter.Get()))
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
			theme.Label(theme.Small, msg, pal.TextMuted)
			return
		}

		ui.Column().Key("add-proj-disc-list").Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
			for _, co := range visible {
				item := co
				existing, isDup := findExistingProjectForModal(st, hostID, item.Path, "")
				name := strings.TrimSpace(item.RepoFullName)
				if name == "" {
					name = filepath.Base(item.Path)
				}
				busy := ms.CheckoutBusyPath == item.Path

				ui.Row().Key("add-proj-disc-row-"+item.Path).
					Style(s.Width(s.Fill), s.Padding(8, 10), s.Radius(theme.CardRadius), s.Background(pal.Surface), s.BorderWidth(theme.HairlineWidth), s.BorderColor(pal.Border), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).
					Children(func() {
						ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
							ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
								theme.Label(theme.BodyStrong, name, pal.Text).Style(s.SingleLine(true))
								if item.Branch != "" {
									theme.Badge(item.Branch, pal.TextSecondary, pal.Card)
								}
							})
							theme.Label(theme.Mono, item.Path, pal.TextMuted).Style(s.SingleLine(true))
						})

						ui.Row().Style(s.Align(s.Center), s.Gap(6), s.NoShrink(true)).Children(func() {
							if isDup {
								theme.Badge("Added", pal.Success, pal.SuccessSoft)
								theme.Button("add-proj-disc-sel-"+item.Path, theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: "Select"}).
									OnClick(func() {
										finishAddProjectSelection(st, ms, existing)
									})
								return
							}
							lbl := "Add"
							if busy {
								lbl = "Adding…"
							}
							btn := theme.Button("add-proj-disc-add-"+item.Path, theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: lbl}).Tooltip("Add " + name)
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
	})
}

// --- Git URL Tab ---

func renderAddProjectURLTab(st *state.AppState, ms *addProjectModalState, hostID string, isCloud, isLocalMac bool) {
	ui.Column().Key("add-proj-url-form").Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
		submit := func() { submitURLProjectFromModal(st, ms, hostID, isCloud) }
		typeFirst(theme.Field(ms.URLInput, theme.FieldSpec{Size: theme.SizeLarge}).
			Placeholder("https://github.com/owner/repo.git or owner/repo").
			OnSubmit(submit).
			Style(s.Width(s.Fill)).
			Key("add-proj-url-input").
			Label("Git URL or owner/repo"))

		ui.Row().Key("add-proj-url-opt-row").Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
			theme.Field(ms.URLName, theme.FieldSpec{Size: theme.SizeLarge}).
				Placeholder("Project name (optional)").
				OnSubmit(submit).
				Style(s.Grow(1)).
				Key("add-proj-url-name").
				Label("Project name")
			theme.Field(ms.URLBranch, theme.FieldSpec{Size: theme.SizeLarge}).
				Placeholder("Branch (optional)").
				OnSubmit(submit).
				Style(s.Width(180)).
				Key("add-proj-url-branch").
				Label("Branch")
		})
	})

	// Duplicate guard
	ui.Dynamic(func() {
		_ = st.Track(state.DomainData, state.DomainTheme)
		pal := theme.Current()
		trimmedURL := strings.TrimSpace(ms.URLInput.Get())
		if trimmedURL == "" {
			return
		}
		if existing, isDup := findExistingProjectForModal(st, hostID, "", trimmedURL); isDup {
			ui.Row().Key("add-proj-url-dup").
				Style(s.Width(s.Fill), s.Padding(8, 10), s.Radius(theme.CardRadius), s.Background(pal.SuccessSoft), s.BorderWidth(theme.HairlineWidth), s.BorderColor(pal.Success.Alpha(0.35)), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).
				Children(func() {
					ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
						theme.Badge("Added", pal.Success, pal.Card)
						theme.Label(theme.Small, existing.Name+" is already added.", pal.Text).Style(s.SingleLine(true))
					})
					theme.Button("add-proj-url-select-dup", theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: "Select existing"}).
						OnClick(func() {
							finishAddProjectSelection(st, ms, existing)
						})
				})
		}
	})

	if !isCloud {
		renderCloneDestinationBar(st, ms, hostID, isLocalMac, "url")
	}

	hasURLErr := ui.NewMemo(func() bool {
		_ = ms.rev.Get()
		return ms.URLError != ""
	})
	ui.Show(hasURLErr, func() {
		theme.Small.Apply(ui.Text(func() string {
			_ = ms.rev.Get()
			return ms.URLError
		})).Style(s.TextColor(func() s.Color { return ms.pal.Get().DangerInk }))
	})

	ui.Row().Key("add-proj-url-actions").Style(s.Width(s.Fill), s.Justify(s.End), s.Align(s.Center), s.Gap(8)).Children(func() {
		urlBusyMemo := ui.NewMemo(func() bool {
			_ = ms.rev.Get()
			return ms.URLBusy
		})
		ui.DynamicOn(urlBusyMemo.Get, func(busy bool) {
			submitLbl := "Clone & Add"
			if pid, ok := state.ParseCloudProviderHostID(hostID); ok {
				if state.SandboxProviderIsLocal(pid) {
					submitLbl = "Add for Docker"
				} else {
					submitLbl = "Add for Cloud"
				}
			}
			if busy {
				if isCloud {
					submitLbl = "Adding…"
				} else {
					submitLbl = "Cloning…"
				}
			}
			theme.Button("add-proj-url-submit", theme.ButtonSpec{Variant: theme.ButtonPrimary, Label: submitLbl}).
				Disabled(func() bool {
					_ = ms.rev.Get()
					return ms.URLBusy || strings.TrimSpace(ms.URLInput.Get()) == ""
				}).
				OnClick(func() {
					submitURLProjectFromModal(st, ms, hostID, isCloud)
				})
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
	q := strings.TrimSpace(ms.GHQuery.Peek())
	if ms.ghTimerCancel != nil {
		ms.ghTimerCancel()
		ms.ghTimerCancel = nil
	}

	if st.Window() == nil || ms.ctx == nil {
		fetchGitHubReposForModal(st, ms, hostID, q)
		return
	}
	ms.ghTimerCancel = ms.ctx.After(280*time.Millisecond, func() {
		ms.ghTimerCancel = nil
		if !st.AddProjectModal.Open || ms.OpenSeq != openSeq || ms.GHDebounceGen != gen {
			return
		}
		fetchGitHubReposForModal(st, ms, hostID, q)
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
	ms.touch()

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
			ms.touch()
			return
		}
		ms.GHRepos = res.Repos
		ms.GHAvailable = res.GHAvailable
		ms.GHAuthenticated = res.GHAuthenticated
		ms.GHAccount = strings.TrimSpace(res.Account)
		ms.GHError = strings.TrimSpace(res.Error)
		ms.touch()
	})
}

func scheduleFolderInspect(st *state.AppState, ms *addProjectModalState, hostID string) {
	if st == nil || ms == nil {
		return
	}
	if ms.folderTimerCancel != nil {
		ms.folderTimerCancel()
		ms.folderTimerCancel = nil
	}
	trimmed := strings.TrimSpace(ms.FolderPath.Peek())
	if trimmed == "" {
		ms.FolderInspectSeq++
		ms.FolderInspecting = false
		ms.FolderInsp = nil
		ms.FolderInspErr = ""
		ms.FolderLastInsp = ""
		ms.ApplySuggestedSetup.Set(false)
		ms.touch()
		return
	}
	if trimmed == ms.FolderLastInsp {
		return
	}
	// An answer about the path typed before says nothing about this one.
	ms.FolderInspectSeq++
	ms.FolderInspecting = false
	ms.FolderLastInsp = ""
	ms.FolderInsp = nil
	ms.ApplySuggestedSetup.Set(false)
	ms.FolderDebounce++
	gen := ms.FolderDebounce
	openSeq := ms.OpenSeq
	ms.touch()

	if st.Window() == nil || ms.ctx == nil {
		inspectFolderForModal(st, ms, hostID, trimmed)
		return
	}
	ms.folderTimerCancel = ms.ctx.After(220*time.Millisecond, func() {
		ms.folderTimerCancel = nil
		if !st.AddProjectModal.Open || ms.OpenSeq != openSeq || ms.FolderDebounce != gen {
			return
		}
		inspectFolderForModal(st, ms, hostID, trimmed)
	})
}

func inspectFolderForModal(st *state.AppState, ms *addProjectModalState, hostID, dirPath string) {
	if ms != nil && ms.FolderOf != "" {
		return // Nothing of it is shown.
	}
	if st == nil || st.Backend == nil || ms == nil {
		return
	}
	trimmed := strings.TrimSpace(dirPath)
	if trimmed == "" {
		ms.FolderInsp = nil
		ms.FolderInspErr = ""
		ms.FolderLastInsp = ""
		ms.ApplySuggestedSetup.Set(false)
		ms.touch()
		return
	}
	isFreshPath := trimmed != ms.FolderLastInsp || ms.FolderInsp == nil
	if isFreshPath {
		ms.ApplySuggestedSetup.Set(false)
	}
	ms.FolderInspectSeq++
	seq := ms.FolderInspectSeq
	openSeq := ms.OpenSeq
	ms.FolderInspecting = true
	ms.FolderInspErr = ""
	ms.FolderLastInsp = trimmed
	ms.touch()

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
			ms.ApplySuggestedSetup.Set(false)
			ms.touch()
			return
		}
		copyRes := res
		ms.FolderInsp = &copyRes
		if copyRes.IsGitRepo {
			ms.FolderInitGit.Set(false)
		}
		if isFreshPath {
			ms.ApplySuggestedSetup.Set(state.HasSuggestedSetup(&copyRes))
		} else if !state.HasSuggestedSetup(&copyRes) {
			ms.ApplySuggestedSetup.Set(false)
		}
		ms.touch()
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
	ms.touch()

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
		ms.touch()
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
	ms.touch()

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
			ms.touch()
			return
		}
		ms.BrowsePath = res.Path
		ms.BrowseParentPath = res.ParentPath
		ms.BrowseHomePath = res.HomePath
		ms.BrowseQuickRoots = res.QuickRoots
		ms.BrowseEntries = res.Entries
		ms.touch()
	})
}

func callCreateProjectWithFallback(ctx context.Context, backend state.Backend, params protocol.ProjectCreateParams) (protocol.Project, error) {
	proj, err := backend.CreateProject(ctx, params)
	if errors.Is(err, state.ErrBackendUnavailable) {
		err = backend.Call(ctx, protocol.MethodProjectCreate, params, &proj)
	}
	return proj, err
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
			ms.failed(st, openSeq, &ms.ActionError, "Failed to add project", err)
			return
		}
		if created.ID == "" {
			if ms.OpenSeq == openSeq {
				ms.ActionError = "daemon returned empty project ID"
			}
			ms.touch()
			return
		}
		ms.touch()
		if strings.TrimSpace(created.RepoIdentity) == "" {
			created.RepoIdentity = params.RepoURL
		}
		st.PushToast(state.ToastSuccess, "Project added", created.Name)
		finishAddProjectSelection(st, ms, created)
	})
}

func cloneAndAddProjectFromModal(st *state.AppState, ms *addProjectModalState, hostID, busyKey, remoteURL, name, baseDir, branch string) {
	if st == nil || st.Backend == nil || ms == nil {
		return
	}
	openSeq := ms.OpenSeq
	ms.GHBusyKey = busyKey
	ms.ActionError = ""
	ms.touch()
	rpcHostID := addProjectRPCHostID(st, hostID)

	var (
		cloneRes protocol.ProjectCloneResult
		created  protocol.Project
		setup    state.ProjectSetupOutcome
	)
	runShellBackendResultWithTimeout(st, 3*time.Minute, func(ctx context.Context) error {
		if err := st.Backend.Call(ctx, protocol.MethodProjectClone, protocol.ProjectCloneParams{
			HostID:    rpcHostID,
			RemoteURL: strings.TrimSpace(remoteURL),
			BaseDir:   strings.TrimSpace(baseDir),
			Branch:    strings.TrimSpace(branch),
			CreateProject: &protocol.ProjectCreateParams{
				Name:          strings.TrimSpace(name),
				DefaultBranch: strings.TrimSpace(branch),
			},
			SetUp: true,
		}, &cloneRes); err != nil {
			return err
		}
		clonedPath := strings.TrimSpace(cloneRes.Path)
		if clonedPath == "" {
			return errors.New("daemon returned empty cloned repository path")
		}
		if cloneRes.Project != nil {
			created = *cloneRes.Project
			setup = state.SetUpFolder(ctx, st.Backend, rpcHostID, clonedPath, &created)
			return nil
		}
		// An older hub only clones.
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
		setup = state.SetUpFolder(ctx, st.Backend, rpcHostID, clonedPath, &created)
		return nil
	}, func(err error) {
		if ms.OpenSeq == openSeq {
			ms.GHBusyKey = ""
		}
		if err != nil {
			ms.failed(st, openSeq, &ms.ActionError, "Clone failed", err)
			return
		}
		if created.ID == "" {
			if ms.OpenSeq == openSeq {
				ms.ActionError = "daemon returned empty project ID"
			}
			ms.touch()
			return
		}
		ms.touch()
		if created.HostID == "" && rpcHostID != "" {
			created.HostID = rpcHostID
		}
		st.ToastProjectAdded(created.Name, true, setup)
		finishAddProjectSelection(st, ms, created)
	})
}

func submitFolderProjectFromModal(st *state.AppState, ms *addProjectModalState, hostID string) {
	if st == nil || st.Backend == nil || ms == nil || ms.FolderSubmitting {
		return
	}
	rootPath := strings.TrimSpace(ms.FolderPath.Peek())
	if rootPath == "" {
		ms.FolderError = "Enter or choose a folder path."
		ms.touch()
		return
	}
	if ms.FolderOf != "" {
		changeFolderFromModal(st, ms, rootPath)
		return
	}
	name := strings.TrimSpace(ms.FolderName.Peek())
	if name == "" && ms.FolderInsp != nil && strings.TrimSpace(ms.FolderInsp.SuggestedName) != "" {
		name = strings.TrimSpace(ms.FolderInsp.SuggestedName)
	}
	if name == "" {
		name = deriveModalRepoName("", rootPath)
	}

	defBranch := ""
	repoURL := ""
	initGit := ms.FolderInitGit.Peek()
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
		if ms.ApplySuggestedSetup.Peek() {
			setupInstall = strings.TrimSpace(ms.FolderInsp.SuggestedInstallScript)
			setupRun = strings.TrimSpace(ms.FolderInsp.SuggestedRunScript)
		}
	}

	openSeq := ms.OpenSeq
	ms.FolderSubmitting = true
	ms.FolderError = ""
	ms.ActionError = ""
	ms.touch()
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
		created protocol.Project
		setup   state.ProjectSetupOutcome
	)
	runShellBackendResult(st, func(ctx context.Context) error {
		proj, err := callCreateProjectWithFallback(ctx, st.Backend, params)
		if err != nil {
			return err
		}
		created = proj
		setup = state.ApplyProjectSetup(ctx, st.Backend, &created, setupInstall, setupRun)
		return nil
	}, func(err error) {
		if ms.OpenSeq == openSeq {
			ms.FolderSubmitting = false
		}
		if err != nil {
			ms.failed(st, openSeq, ms.errorOn(st, "folder", &ms.FolderError), "Failed to add project", err)
			return
		}
		if created.ID == "" {
			if ms.OpenSeq == openSeq {
				ms.FolderError = "daemon returned empty project ID"
			}
			ms.touch()
			return
		}
		ms.touch()
		if created.HostID == "" && rpcHostID != "" {
			created.HostID = rpcHostID
		}
		st.ToastProjectAdded(created.Name, false, setup)
		finishAddProjectSelection(st, ms, created)
	})
}

// errorOn returns where a problem of tab is said: there, or for the whole dialog
// if the user has gone to another tab.
func (ms *addProjectModalState) errorOn(st *state.AppState, tab string, field *string) *string {
	if activeAddProjectTab(st.IsCloudProviderHost(ms.HostID), ms.TabIdx.Peek()) != tab {
		return &ms.ActionError
	}
	return field
}

// failed tells once why nothing was added: in the dialog, if it is still the one
// that asked, or else in a toast.
func (ms *addProjectModalState) failed(st *state.AppState, openSeq uint64, where *string, title string, err error) {
	if ms.OpenSeq == openSeq && st.AddProjectModal.Open && st.AddProjectModal.OpenSeq == openSeq {
		*where = err.Error()
	} else {
		st.PushToast(state.ToastError, title, err.Error())
	}
	ms.touch()
}

func changeFolderFromModal(st *state.AppState, ms *addProjectModalState, rootPath string) {
	ms.FolderSubmitting, ms.FolderError = true, ""
	ms.touch()
	var now protocol.Project
	hub, run := st.OnHub(st.RunAsync)
	run(0, func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodProjectSetFolder, protocol.ProjectSetFolderParams{ID: ms.FolderOf, RootPath: rootPath}, &now)
	}, func(err error) {
		ms.FolderSubmitting = false
		open := st.AddProjectModal.Open && st.AddProjectModal.OpenSeq == ms.OpenSeq
		if err != nil {
			ms.FolderError = err.Error()
			if !open {
				st.PushToast(state.ToastError, "Folder not changed", err.Error())
			}
		} else {
			st.UpsertProject(now)
			st.PushToast(state.ToastSuccess, "Folder changed", now.Name+" is in "+now.RootPath+" now.")
			if open {
				st.CloseAddProjectModal()
			}
		}
		ms.touch()
	})
}

func addDiscoveredCheckoutFromModal(st *state.AppState, ms *addProjectModalState, hostID string, co protocol.CheckoutInfo) {
	if st == nil || st.Backend == nil || ms == nil {
		return
	}
	openSeq := ms.OpenSeq
	ms.CheckoutBusyPath = co.Path
	ms.ActionError = ""
	ms.touch()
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
			ms.failed(st, openSeq, &ms.ActionError, "Failed to add project", err)
			return
		}
		if created.ID == "" {
			if ms.OpenSeq == openSeq {
				ms.ActionError = "daemon returned empty project ID"
			}
			ms.touch()
			return
		}
		ms.touch()
		if created.HostID == "" && rpcHostID != "" {
			created.HostID = rpcHostID
		}
		st.PushToast(state.ToastSuccess, "Project added", created.Name)
		finishAddProjectSelection(st, ms, created)
	})
}

func submitURLProjectFromModal(st *state.AppState, ms *addProjectModalState, hostID string, isCloud bool) {
	if st == nil || st.Backend == nil || ms == nil || ms.URLBusy {
		return
	}
	rawURL := strings.TrimSpace(ms.URLInput.Peek())
	if rawURL == "" {
		ms.URLError = "Enter a Git URL or owner/repo."
		ms.touch()
		return
	}
	name := strings.TrimSpace(ms.URLName.Peek())
	branch := strings.TrimSpace(ms.URLBranch.Peek())
	openSeq := ms.OpenSeq
	ms.URLBusy = true
	ms.URLError = ""
	ms.ActionError = ""
	ms.touch()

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
				ms.failed(st, openSeq, ms.errorOn(st, "url", &ms.URLError), "Failed to add project", err)
				return
			}
			if created.ID == "" {
				if ms.OpenSeq == openSeq {
					ms.URLError = "daemon returned empty project ID"
				}
				ms.touch()
				return
			}
			ms.touch()
			if strings.TrimSpace(created.RepoIdentity) == "" {
				created.RepoIdentity = repoURL
			}
			st.PushToast(state.ToastSuccess, "Project added", created.Name)
			finishAddProjectSelection(st, ms, created)
		})
		return
	}

	rpcHostID := addProjectRPCHostID(st, hostID)
	baseDir := strings.TrimSpace(ms.CloneBaseDir.Peek())
	var (
		cloneRes protocol.ProjectCloneResult
		created  protocol.Project
		setup    state.ProjectSetupOutcome
	)
	runShellBackendResultWithTimeout(st, 3*time.Minute, func(ctx context.Context) error {
		if err := st.Backend.Call(ctx, protocol.MethodProjectClone, protocol.ProjectCloneParams{
			HostID:    rpcHostID,
			RemoteURL: rawURL,
			BaseDir:   baseDir,
			Branch:    branch,
			CreateProject: &protocol.ProjectCreateParams{
				Name:          name,
				DefaultBranch: branch,
			},
			SetUp: true,
		}, &cloneRes); err != nil {
			return err
		}
		clonedPath := strings.TrimSpace(cloneRes.Path)
		if clonedPath == "" {
			return errors.New("daemon returned empty cloned repository path")
		}
		if cloneRes.Project != nil {
			created = *cloneRes.Project
			setup = state.SetUpFolder(ctx, st.Backend, rpcHostID, clonedPath, &created)
			return nil
		}
		// An older hub only clones.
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
		setup = state.SetUpFolder(ctx, st.Backend, rpcHostID, clonedPath, &created)
		return nil
	}, func(err error) {
		if ms.OpenSeq == openSeq {
			ms.URLBusy = false
		}
		if err != nil {
			ms.failed(st, openSeq, ms.errorOn(st, "url", &ms.URLError), "Clone failed", err)
			return
		}
		if created.ID == "" {
			if ms.OpenSeq == openSeq {
				ms.URLError = "daemon returned empty project ID"
			}
			ms.touch()
			return
		}
		ms.touch()
		if created.HostID == "" && rpcHostID != "" {
			created.HostID = rpcHostID
		}
		st.ToastProjectAdded(created.Name, true, setup)
		finishAddProjectSelection(st, ms, created)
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
	return cmp.Or(protocol.RepoName(repoRef), "project")
}
