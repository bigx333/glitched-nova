package mobile

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	umobile "github.com/egoist/mygo/ui/mobile"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// --- Project & Host Bottom Sheet ---

var mobileArrowUpSVG = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><path d="M8 13V3"/><path d="M3.5 7.5 8 3l4.5 4.5"/></svg>`))

func (s *Shell) resetProjectSheetCache() {
	if s == nil {
		return
	}
	s.ProjectGHRequestSeq++
	s.ProjectGHHostID = ""
	s.ProjectGHLoaded = false
	s.ProjectGHLoading = false
	s.ProjectGHAvailable = false
	s.ProjectGHAuthenticated = false
	s.ProjectGHAccount = ""
	s.ProjectGHError = ""
	s.ProjectGHRepos = nil

	s.resetProjectBrowser()

	s.ProjectCheckoutsRequestSeq++
	s.ProjectCheckoutsHostID = ""
	s.ProjectCheckoutsLoaded = false
	s.ProjectCheckoutsLoading = false
	s.ProjectCheckouts = nil
	s.ProjectCheckoutsError = ""
	s.ProjectCheckoutsShowAll = false

	s.ProjectInspectRequestSeq++
	s.ProjectInspectHostID = ""
	s.ProjectInspectPath = ""
	s.ProjectInspectLoading = false
	s.ProjectInspectResult = nil
}

// resetProjectBrowser forgets the folders shown, which are of one machine.
func (s *Shell) resetProjectBrowser() {
	s.ProjectBrowseRequestSeq++
	s.ProjectBrowseHostID = ""
	s.ProjectBrowseLoaded = false
	s.ProjectBrowseLoading = false
	s.ProjectBrowsePath = ""
	s.ProjectBrowseParentPath = ""
	s.ProjectBrowseHomePath = ""
	s.ProjectBrowseQuickRoots = nil
	s.ProjectBrowseEntries = nil
	s.ProjectBrowseError = ""
	s.ProjectBrowseShowAll = false
}

func renderProjectHostSheet(st *state.AppState, s *Shell) {
	ui.Watch(s.projectSheetSig.Get, func(open, was bool) {
		if open && !was {
			s.projectSheetSession++
		} else if was && !open {
			s.projectSheetSession++ // What it still does is for no chat any more.
			s.projectSheetHost = nil
			s.projectSheetClosed()
		}
	})
	Sheet(s, s.projectSheetSig, SheetSpec{
		Detents: []float32{0.92},
		Label:   "Project and host",
	}, func() {
		ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(4, ScreenMargin, 16, ScreenMargin), mygostyle.NoShrink(true)).Children(func() {
			LabelBind(SheetTitle, func() string {
				_ = s.track()
				if s.folderOf.ID != "" {
					return "Change folder"
				}
				if s.addingProject {
					return "Add project"
				}
				return "Project & host"
			}, mygostyle.Color{}).Role(ui.RoleHeading).Level(1)
		})
		ui.Show(func() bool {
			_ = st.Track(state.DomainThreads)
			_ = s.track()
			return fixedPlacement(st, s.currentChatThreadID(st))
		}, func() { renderFixedPlacement(st, s) }, func() { renderProjectHostPicker(st, s) })
	})
}

// fixedPlacement reports whether the hub keeps a thread on the host and in the
// project it was made with, as it does managed subagents.
func fixedPlacement(st *state.AppState, threadID string) bool {
	th, ok := chatThread(st, threadID)
	return ok && th.Subagent != nil
}

// renderFixedPlacement shows where a managed subagent runs and that it stays.
func renderFixedPlacement(st *state.AppState, s *Shell) {
	type placement struct {
		place         state.HostPlace
		host, project string
	}
	ui.DynamicOn(func() placement {
		_ = st.Track(state.DomainThreads, state.DomainData, state.DomainConnection)
		_ = s.track()
		th, ok := chatThread(st, s.currentChatThreadID(st))
		if !ok {
			return placement{}
		}
		return placement{st.HostPlace(th.HostID), st.HostDisplayName(th.HostID), firstNonEmptyStr(projectNameByID(st, th.ProjectID), th.ProjectID, "Scratch workspace")}
	}, func(at placement) {
		hostNote := "Host"
		if at.place.Kind == state.HostPlaceDeleted {
			hostNote += " · " + at.place.Title
		}
		sheetInset().Style(mygostyle.Gap(12)).Children(func() {
			Group(func() {
				GroupRow("fixed-host", GroupRowSpec{Static: true, Leading: func() { IconTile(at.place.Icon, nil) }, Title: at.host, Subtitle: hostNote})
				GroupRow("fixed-project", GroupRowSpec{Static: true, Leading: func() { IconTile("folder", nil) }, Title: at.project, Subtitle: "Project"})
			})
			Label(Meta, "A subagent keeps the host and project it was started with, so they can't be changed here.", mygostyle.Color{}).Style(mygostyle.Padding(0, 4))
		})
	})
}

// projectSheetConfig is the machine and the project that the sheet is on, and the
// thread it is for, if any.
func (s *Shell) projectSheetConfig(st *state.AppState) (hostID, projID string, th *protocol.Thread) {
	if found, ok := chatThread(st, s.currentChatThreadID(st)); ok {
		th = found
	}
	_, _, _, _, _, hostID, projID = activeComposerConfig(st, s, th)
	if th == nil {
		if s.projectSheetHost != nil {
			hostID = *s.projectSheetHost
		} else if s.DraftHostID != "" {
			hostID = s.newThreadParams(st).HostID
		}
	}
	return hostID, projID, th
}

func renderProjectHostPicker(st *state.AppState, s *Shell) {
	ui.Watch(func() string {
		_ = st.Track(state.DomainThreads, state.DomainData)
		_ = s.track()
		if s.currentChatThreadID(st) == "" && s.DraftHostID != "" {
			return st.NormalizeLaunchHostID(s.DraftHostID)
		}
		return ""
	}, func(norm, _ string) {
		if norm != "" && norm != s.DraftHostID {
			s.DraftHostID = norm
			s.touch()
		}
	})

	configOf := func() (string, string, *protocol.Thread) { return s.projectSheetConfig(st) }

	notice := func() {
		sheetNotice(0, func() (theme.Tone, string) {
			_ = s.track()
			if s.ProjectActionIsErr {
				return theme.ToneDanger, s.ProjectActionStatus
			}
			return theme.ToneSuccess, s.ProjectActionStatus
		})
	}
	if s.folderOf.ID != "" {
		ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(mygostyle.Fill)).Children(func() {
			notice()
			renderProjectBrowseTab(st, s, nil, s.folderOf.HostID)
		})
		return
	}

	ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(mygostyle.Fill)).Children(func() {
		sheetInset().Children(func() {
			SectionLabel(theme.SectionLabelSpec{Title: "Target host"})
		})
		ui.Show(func() bool {
			_ = st.Track(state.DomainThreads)
			_ = s.track()
			return s.currentChatThreadID(st) != ""
		}, func() { renderThreadHostRow(st, s) }, func() { renderHostChoices(st, s, configOf) })

		sheetInset().Style(mygostyle.Margin(12, 0, 4, 0)).Children(func() {
			ui.DynamicOn(func() int {
				_ = s.track()
				mode := s.ProjectSheetMode
				if mode < 0 || mode > 3 {
					mode = 0
				}
				return mode
			}, func(mode int) {
				if s.addingProject { // the page has the list of projects
					renderSegmentedControl("mobile-proj-mode", mode-1, []string{"GitHub", "Browse", "Clone URL"}, func(idx int) {
						s.ProjectSheetMode, s.ProjectActionStatus, s.ProjectActionIsErr = idx+1, "", false
						s.touch()
					})
					return
				}
				renderSegmentedControl("mobile-proj-mode", mode, []string{"Projects", "GitHub", "Browse", "Clone URL"}, func(idx int) {
					s.ProjectSheetMode = idx
					s.ProjectActionStatus = ""
					s.ProjectActionIsErr = false
					s.touch()
				})
			})
		})

		notice()

		type projectTabKey struct {
			mode      int
			curHostID string
			threadID  string
			disabled  string // the host's name, if nothing new can run there
		}
		ui.DynamicOn(func() projectTabKey {
			_ = st.Track(state.DomainThreads, state.DomainData)
			_ = s.track()
			curHostID, _, _ := configOf()
			mode := s.ProjectSheetMode
			if mode < 0 || mode > 3 {
				mode = 0
			}
			k := projectTabKey{mode: mode, curHostID: curHostID, threadID: s.currentChatThreadID(st)}
			if st.HostDisabled(curHostID) {
				k.disabled = st.HostDisplayName(curHostID)
			}
			return k
		}, func(k projectTabKey) {
			var th *protocol.Thread
			if k.threadID != "" {
				if found, ok := chatThread(st, k.threadID); ok {
					th = found
				}
			}
			switch {
			case k.disabled != "" && th == nil:
				sheetInset().Children(func() { Notice(theme.ToneWarning, k.disabled+" is disabled. Choose another host.") })
				return
			case k.disabled != "" && k.mode != 0:
				sheetInset().Children(func() { Notice(theme.ToneWarning, k.disabled+" is disabled, so projects can't be added there.") })
				return
			}
			// The tab that adds a project takes no input until that is done.
			adding := func() bool {
				_ = s.track()
				return s.ProjectActionBusy && s.projectAddingAt.mode == k.mode
			}
			ui.Column().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Width(mygostyle.Fill)).Disabled(adding).Children(func() {
				switch k.mode {
				case 0:
					renderProjectListTab(st, s, th, k.curHostID)
				case 1:
					renderProjectGitHubTab(st, s, th, k.curHostID)
				case 2:
					renderProjectBrowseTab(st, s, th, k.curHostID)
				case 3:
					renderProjectCloneURLTab(st, s, th, k.curHostID)
				}
			})
		})
	})
}

// renderHostChoices lets the user choose where a new thread runs.
func renderHostChoices(st *state.AppState, s *Shell, configOf func() (hostID, projID string, th *protocol.Thread)) {
	edgeScroll(ui.ScrollView().Style(mygostyle.Direction(mygostyle.Horizontal), mygostyle.Overflow(mygostyle.ScrollX), mygostyle.Width(mygostyle.Fill), mygostyle.NoShrink(true)).Key("mobile-host-pills"), ScreenMargin, 8, func() {
		ui.Dynamic(func() {
			_ = st.Track(state.DomainThreads, state.DomainData)
			_ = s.track()
			curHostID, _, _ := configOf()
			renderHostChoicePill(s, "", st.HostDisplayName(""), curHostID == "" || curHostID == "local")
			for _, sp := range st.ConfiguredSandboxProviders() {
				cloudID := state.CloudProviderHostID(sp.ID)
				renderHostChoicePill(s, cloudID, st.HostDisplayName(cloudID), curHostID == cloudID)
			}
			for _, h := range st.LaunchMachines() {
				renderHostChoicePill(s, h.ID, st.HostDisplayName(h.ID), curHostID == h.ID)
			}
		})
	})
}

// renderThreadHostRow shows where the thread on the screen runs. It moves from
// its menu, as from there.
func renderThreadHostRow(st *state.AppState, s *Shell) {
	type host struct {
		thread, name string
		place        state.HostPlace
		moves        bool
	}
	ui.DynamicOn(func() host {
		_ = st.Track(state.DomainThreads, state.DomainData)
		_ = s.track()
		th, ok := chatThread(st, s.currentChatThreadID(st))
		if !ok {
			return host{}
		}
		moves := slices.ContainsFunc(threadMenuRows(st, s, *th), func(r threadMenuRow) bool { return r.key == "host" })
		return host{th.ID, st.HostDisplayName(th.HostID), st.HostPlace(th.HostID), moves}
	}, func(h host) {
		sheetInset().Children(func() {
			Group(func() {
				spec := GroupRowSpec{Leading: func() { IconTile(h.place.Icon, nil) }, Title: h.name, Static: !h.moves, Chevron: h.moves}
				if h.moves {
					spec.Subtitle = "Move to Machine / Sandbox"
				}
				row := GroupRow("thread-host", spec)
				if h.moves {
					row.OnClick(func() {
						mygo.Haptics.Selection()
						s.moveFromSheet(st, h.thread, "host")
					})
				}
			})
		})
	})
}

func (s *Shell) closeProjectSheet() {
	s.ProjectSheetOpen = false
	s.projectSheetSig.Set(false)
	s.touch()
}

// moveFromSheet closes the sheet and does what the entry of the thread's menu
// does that path leads to, or shows its choices.
func (s *Shell) moveFromSheet(st *state.AppState, threadID string, path ...string) {
	s.closeProjectSheet()
	s.followThreadMenu(st, threadID, path...)
}

// pickProject puts the thread th in a project, or the next new one if th is
// nil. As on the desktop, a thread first asks for the folder to work in.
func (s *Shell) pickProject(st *state.AppState, th *protocol.Thread, proj protocol.Project) {
	if th == nil {
		selectProjectFromSheet(st, s, th, proj)
		return
	}
	s.moveFromSheet(st, th.ID, "project", "project-"+proj.ID)
}

func renderProjectListTab(st *state.AppState, s *Shell, th *protocol.Thread, curHostID string) {
	ui.ScrollView().Key("mobile-proj-list").Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Width(mygostyle.Fill)).Children(func() {
		sheetInset().Style(mygostyle.Padding(8, ScreenMargin, sheetScrollBottom, ScreenMargin)).Children(func() {
			ui.Dynamic(func() {
				_ = st.Track(state.DomainThreads, state.DomainData)
				_ = s.track()
				_, _, _, _, _, _, curProjID := activeComposerConfig(st, s, th)
				projects := st.ProjectsForHost(curHostID)
				Group(func() {
					if th == nil || th.Kind != protocol.ThreadKindCaptain { // which the hub keeps in a project
						GroupRow("proj-scratch", GroupRowSpec{
							Leading:  func() { IconTile("sparkles", nil) },
							Title:    "Scratch workspace",
							Subtitle: "Run without attaching a project directory",
							Checked:  curProjID == "",
						}).OnClick(func() {
							mygo.Haptics.Selection()
							if th != nil {
								s.moveFromSheet(st, th.ID, "project", "scratch")
								return
							}
							s.chooseDraftProject(st, "")
							s.DraftProjectID = ""
							s.DraftWork = WorkPick{HostID: curHostID, Mode: "scratch"}
							s.closeProjectSheet()
							st.Touch(state.DomainThreads, state.DomainData)
						})
					}
					if step, ok := thread.UnansweredStep(st, curHostID, phoneRunCall(st)); ok && len(projects) == 0 {
						renderStep(step)
					}
					for _, proj := range projects {
						pr := proj
						GroupRow("proj-"+pr.ID, GroupRowSpec{
							Leading:  func() { IconTile("folder", nil) },
							Title:    firstNonEmptyStr(pr.Name, pr.RootPath, pr.RepoIdentity),
							Subtitle: firstNonEmptyStr(pr.RootPath, state.ProjectCloneURL(pr), pr.RepoIdentity),
							Checked:  pr.ID == curProjID,
						}).OnClick(func() {
							mygo.Haptics.Selection()
							s.pickProject(st, th, pr)
						})
					}
				})
			})
		})
	})
}

func renderProjectGitHubTab(st *state.AppState, s *Shell, th *protocol.Thread, curHostID string) {
	isCloud := st.IsCloudProviderHost(curHostID)
	ghHostID := projectRPCHostID(st, curHostID)

	ui.Watch(func() bool {
		_ = s.track()
		return s.projectSheetSig.Get() && (!s.ProjectGHLoaded || s.ProjectGHHostID != ghHostID) && !s.ProjectGHLoading
	}, func(shouldFetch, _ bool) {
		if shouldFetch {
			searchGitHubRepos(st, s, ghHostID, strings.TrimSpace(s.projectGHQuerySig.Peek()))
		}
	})
	search := func() {
		mygo.Haptics.Selection()
		searchGitHubRepos(st, s, ghHostID, strings.TrimSpace(s.projectGHQuerySig.Peek()))
	}

	ui.Column().Key("mobile-gh-tab").Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Width(mygostyle.Fill)).Children(func() {
		sheetInset().Style(mygostyle.Padding(8, ScreenMargin, 0, ScreenMargin), mygostyle.Gap(12)).Children(func() {
			Field("mobile-gh-search-in", s.projectGHQuerySig, FieldSpec{
				Leading: func() {
					theme.Icon("magnifyingglass", IconRow, mygostyle.Color{}).Style(mygostyle.NoShrink(true))
				},
				Trailing: func() {
					ui.Dynamic(func() {
						_ = s.track()
						Button("mobile-gh-search-btn", ButtonSpec{
							Variant:  ButtonTonal,
							Compact:  true,
							Label:    "Search",
							Loading:  s.ProjectGHLoading,
							Disabled: s.ProjectGHLoading,
						}).OnClick(search)
					})
				},
			}).
				Placeholder("Search GitHub or owner/repo…").
				Capitalize(ui.CapitalizeNone).
				Autocorrect(false).
				OnSubmit(func() { searchGitHubRepos(st, s, ghHostID, strings.TrimSpace(s.projectGHQuerySig.Peek())) }).
				Label("Search GitHub repositories")

			ui.Dynamic(func() {
				_ = s.track()
				if s.ProjectGHLoaded && s.ProjectGHAuthenticated && s.ProjectGHAccount != "" {
					Label(Meta, "Signed in as @"+s.ProjectGHAccount, theme.Roles.TextMuted).Style(mygostyle.Padding(0, 4))
				}
			})

			if !isCloud {
				Field("mobile-gh-basedir-in", s.ghCloneBaseDirSig, FieldSpec{}).
					Placeholder(func() string {
						_ = st.Track(state.DomainData)
						return cloneBaseDirPlaceholder(st)
					}).
					Capitalize(ui.CapitalizeNone).
					Autocorrect(false).
					Label("Clone folder (optional)")
			}
		})

		ui.ScrollView().Key("mobile-gh-list").TrackScroll(s.ProjectGHScroll).Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Width(mygostyle.Fill), mygostyle.Margin(12, 0, 0, 0)).Children(func() {
			sheetInset().Style(mygostyle.Padding(0, ScreenMargin, sheetScrollBottom, ScreenMargin)).Children(func() {
				ui.Dynamic(func() {
					_ = st.Track(state.DomainData)
					_ = s.track()
					curP := theme.Current()
					if s.ProjectGHLoading {
						ui.Row().Style(mygostyle.Gap(8), mygostyle.Padding(0, 4), mygostyle.Align(mygostyle.Center)).Children(func() {
							theme.Spinner(14, curP.TextMuted)
							Label(Meta, "Searching GitHub repositories…", theme.Roles.TextMuted)
						})
						return
					}
					if s.ProjectGHLoaded && (!s.ProjectGHAvailable || !s.ProjectGHAuthenticated) {
						hint := nonEmpty(s.ProjectGHError, "GitHub CLI (gh) is not signed in on this host. Run gh auth login or paste a Git URL.")
						renderSheetCard("mobile-gh-unauth-card", "GitHub CLI not connected", hint, func() {
							Button("mobile-gh-jump-clone", ButtonSpec{Variant: ButtonTonal, Label: "Use Clone URL"}).
								Style(mygostyle.Width(mygostyle.Fill)).
								OnClick(func() {
									mygo.Haptics.Selection()
									s.ProjectSheetMode = 3
									s.ProjectActionStatus = ""
									s.ProjectActionIsErr = false
									s.touch()
								})
						})
						return
					}
					if s.ProjectGHError != "" {
						Group(func() {
							ui.Column().Key("mobile-gh-err-card").Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(16), mygostyle.Gap(12)).Children(func() {
								Notice(theme.ToneDanger, s.ProjectGHError)
								Button("mobile-gh-retry-btn", ButtonSpec{Label: "Retry", AccessLabel: "Retry search"}).
									Style(mygostyle.Width(mygostyle.Fill)).
									OnClick(search)
							})
						})
						return
					}
					if len(s.ProjectGHRepos) == 0 {
						Label(Meta, "No matching GitHub repositories.", theme.Roles.TextMuted).Style(mygostyle.Padding(0, 4))
						return
					}
					Group(func() {
						for _, r := range s.ProjectGHRepos {
							repo := r
							name := nonEmpty(repo.FullName, repo.Name)
							dupProj, isAdded := findDuplicateProjectForGitHubRepo(st, curHostID, repo)
							actionText := "Clone"
							if isAdded {
								actionText = "Added"
							} else if isCloud {
								actionText = "Add"
							}
							var meta []string
							if repo.Language != "" {
								meta = append(meta, repo.Language)
							}
							if repo.Stars > 0 {
								meta = append(meta, "★ "+formatStarCount(repo.Stars))
							}
							renderSheetActionRow("gh-repo-"+name, actionText+" "+name, s.ProjectActionBusy, func() {
								mygo.Haptics.Selection()
								if isAdded {
									s.pickProject(st, th, dupProj)
									return
								}
								if isCloud {
									addCloudGitHubRepo(st, s, th, repo)
									return
								}
								cloneGitHubRepo(st, s, th, curHostID, repo)
							}, func() {
								ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(6), mygostyle.Align(mygostyle.Center)).Children(func() {
									Label(RowTitle, name, theme.Roles.Text).Style(mygostyle.SingleLine(true), mygostyle.Shrink(1), mygostyle.MinWidth(0))
									if repo.Private {
										Chip(theme.ChipSpec{Kind: theme.ChipNeutral, Label: "Private"})
									}
								})
								if desc := strings.TrimSpace(repo.Description); desc != "" {
									Label(Meta, desc, theme.Roles.TextMuted).Style(mygostyle.MaxLines(2))
								}
								if len(meta) > 0 {
									theme.Tabular(Label(Meta, strings.Join(meta, " · "), theme.Roles.TextFaint)).Style(mygostyle.SingleLine(true))
								}
							}, func() {
								if isAdded {
									Chip(theme.ChipSpec{Kind: theme.ChipTonal, Tone: theme.ToneSuccess, Icon: "checkmark", Label: actionText})
								} else {
									renderRowActionFace(curP, actionText)
								}
							})
						}
					})
				})
			})
		})
	})
}

// renderSheetCard draws a message card in a sheet: a title, one line of
// body and an action under it.
func renderSheetCard(key, title, body string, action func()) {
	Group(func() {
		ui.Column().Key(key).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(16), mygostyle.Gap(6)).Children(func() {
			Label(RowTitle, title, theme.Roles.Text)
			Label(Meta, body, theme.Roles.TextSecondary)
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(8), mygostyle.Margin(10, 0, 0, 0)).Children(action)
		})
	})
}

// renderSheetActionRow draws a tappable row in a Group whose trailing edge
// names what a tap does. The whole row is the button, so the trailing face
// is drawn, not tappable on its own.
func renderSheetActionRow(key, label string, disabled bool, onClick, body, trailing func()) {
	p := theme.Current()
	RowSeparator(ScreenMargin)
	row := ui.Row().Key(key).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinHeight(RowHeightTwoLine), mygostyle.Padding(10, ScreenMargin), mygostyle.Gap(rowGap), mygostyle.Align(mygostyle.Center)).
		Role(ui.RoleButton).
		Label(label).
		Disabled(disabled).
		OnClick(onClick)
	PressFill(row, p).Children(func() {
		ui.Column().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0), mygostyle.Gap(2)).Children(body)
		ui.Row().Style(mygostyle.NoShrink(true)).Children(trailing)
	})
}

// renderRowActionFace draws the face of a compact tonal button for a row
// that is itself the button.
func renderRowActionFace(_ theme.Palette, label string) {
	MetaStrong.Apply(ui.Row()).
		Style(
			mygostyle.Height(CompactHeight),
			mygostyle.Padding(0, 12),
			mygostyle.Align(mygostyle.Center),
			mygostyle.Justify(mygostyle.Center),
			mygostyle.Radius(RadiusChip),
			mygostyle.Background(func() mygostyle.Color { return theme.Current().Accent.Alpha(tonalAlpha) }),
			mygostyle.TextColor(func() mygostyle.Color { return theme.Current().AccentInk }),
			mygostyle.NoShrink(true),
		).
		Children(func() { ui.Text(label).Style(mygostyle.SingleLine(true)) })
}

// renderShowAllRow draws the last row of a capped Group, which shows or
// hides the rest.
func renderShowAllRow(key, label string, onClick func()) {
	p := theme.Current()
	RowSeparator(ScreenMargin)
	row := ui.Row().Key(key).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinHeight(RowHeight), mygostyle.Padding(0, ScreenMargin), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center)).
		Role(ui.RoleButton).
		Label(label).
		OnClick(func() {
			mygo.Haptics.Selection()
			onClick()
		})
	PressFill(row, p).Children(func() {
		Label(MetaStrong, label, theme.Roles.TextSecondary).Style(mygostyle.SingleLine(true))
	})
}

func renderProjectBrowseTab(st *state.AppState, s *Shell, th *protocol.Thread, curHostID string) {
	if pid, ok := state.ParseCloudProviderHostID(curHostID); ok {
		hintTitle := "Cloud sandboxes clone repositories on launch"
		hintBody := "Select a repository from GitHub or paste a Git URL to attach it to Cloud."
		if state.SandboxProviderIsLocal(pid) {
			hintTitle = "Docker sandboxes clone repositories on launch"
			hintBody = "Select a repository from GitHub or paste a Git URL to attach it to Docker."
		}
		sheetInset().Style(mygostyle.Padding(8, ScreenMargin, 0, ScreenMargin)).Children(func() {
			renderSheetCard("mobile-browse-cloud-hint", hintTitle, hintBody, func() {
				Button("mobile-cloud-to-gh", ButtonSpec{Variant: ButtonTonal, Label: "GitHub", AccessLabel: "Open GitHub"}).
					Style(mygostyle.Grow(1), mygostyle.Basis(0)).
					OnClick(func() {
						mygo.Haptics.Selection()
						s.ProjectSheetMode = 1
						s.touch()
					})
				Button("mobile-cloud-to-clone", ButtonSpec{Label: "Clone URL", AccessLabel: "Open Clone URL"}).
					Style(mygostyle.Grow(1), mygostyle.Basis(0)).
					OnClick(func() {
						mygo.Haptics.Selection()
						s.ProjectSheetMode = 3
						s.touch()
					})
			})
		})
		return
	}

	rpcHostID := projectRPCHostID(st, curHostID)
	if s.folderOf.ID == "" { // The sheet outlives its closing for a moment, when the path to add is back.
		inspectTypedPath(st, s, rpcHostID)
	}
	ui.Watch(func() bool {
		_ = s.track()
		return s.folderOf.ID == "" && s.projectSheetSig.Get() && (!s.ProjectCheckoutsLoaded || s.ProjectCheckoutsHostID != rpcHostID) && !s.ProjectCheckoutsLoading
	}, func(shouldLoad, _ bool) {
		if shouldLoad {
			loadDiscoveredCheckouts(st, s, rpcHostID)
		}
	})
	ui.Watch(func() bool {
		_ = s.track()
		return s.projectSheetSig.Get() && (!s.ProjectBrowseLoaded || s.ProjectBrowseHostID != rpcHostID) && !s.ProjectBrowseLoading
	}, func(shouldBrowse, _ bool) {
		if shouldBrowse {
			browseProjectDirs(st, s, rpcHostID, "")
		}
	})

	const (
		mobileBrowseDefaultLimit     = 6
		mobileDiscoveredDefaultLimit = 5
	)

	ui.ScrollView().Key("mobile-browse-scroll").TrackScroll(s.ProjectBrowseScroll).Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Width(mygostyle.Fill)).Children(func() {
		ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(GroupGap), mygostyle.Padding(12, 0, sheetScrollBottom, 0)).Children(func() {
			// 1. Folder browser, capped to six entries with Show all / Show less.
			ui.Dynamic(func() {
				_ = s.track()
				if !(s.ProjectBrowseLoading || s.ProjectBrowsePath != "" || len(s.ProjectBrowseQuickRoots) > 0 || s.ProjectBrowseError != "") {
					return
				}
				ui.Column().Key("mobile-browse-sec").Style(mygostyle.Width(mygostyle.Fill)).Children(func() {
					sheetInset().Children(func() {
						SectionLabel(theme.SectionLabelSpec{Title: "Browse folders"})
					})

					if len(s.ProjectBrowseQuickRoots) > 0 {
						edgeScroll(ui.ScrollView().Style(mygostyle.Direction(mygostyle.Horizontal), mygostyle.Overflow(mygostyle.ScrollX), mygostyle.Width(mygostyle.Fill), mygostyle.NoShrink(true)).Key("mobile-browse-roots"), ScreenMargin, 8, func() {
							for _, root := range s.ProjectBrowseQuickRoots {
								r := root
								ChoiceChip("browse-root-"+r, ChoiceChipSpec{
									Label:    formatQuickRootLabel(r, s.ProjectBrowseHomePath),
									Selected: cleanProjectPath(r) == cleanProjectPath(s.ProjectBrowsePath),
								}).OnClick(func() {
									mygo.Haptics.Selection()
									browseProjectDirs(st, s, rpcHostID, r)
								})
							}
						})
					}

					sheetInset().Style(mygostyle.Margin(8, 0, 0, 0), mygostyle.Gap(12)).Children(func() {
						if s.ProjectBrowsePath != "" {
							ui.Row().Key("mobile-browse-nav").Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(10), mygostyle.Align(mygostyle.Center)).Children(func() {
								Button("mobile-browse-up", ButtonSpec{
									Compact:  true,
									SVG:      mobileArrowUpSVG,
									Label:    "Up",
									Disabled: s.ProjectBrowseParentPath == "" || s.ProjectBrowseLoading,
								}).OnClick(func() {
									mygo.Haptics.Selection()
									browseProjectDirs(st, s, rpcHostID, s.ProjectBrowseParentPath)
								})
								Label(Mono, s.ProjectBrowsePath, theme.Roles.TextMuted).Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0), mygostyle.MaxLines(2))
							})
						}

						switch {
						case s.ProjectBrowseLoading:
							Label(Meta, "Loading folders…", theme.Roles.TextMuted).Style(mygostyle.Padding(0, 4))
						case s.ProjectBrowseError != "":
							Notice(theme.ToneDanger, s.ProjectBrowseError)
						case len(s.ProjectBrowseEntries) > 0:
							visibleEntries := s.ProjectBrowseEntries
							hasMoreEntries := len(visibleEntries) > mobileBrowseDefaultLimit
							if hasMoreEntries && !s.ProjectBrowseShowAll {
								visibleEntries = visibleEntries[:mobileBrowseDefaultLimit]
							}
							ui.Column().Key("mobile-browse-entries").Style(mygostyle.Width(mygostyle.Fill)).Children(func() {
								Group(func() {
									for _, de := range visibleEntries {
										entry := de
										GroupRow("browse-dir-"+entry.Path, GroupRowSpec{
											Leading: func() { IconTile("folder", nil) },
											Title:   entry.Name,
											Trailing: func() {
												if entry.IsGitRepo {
													Chip(theme.ChipSpec{Kind: theme.ChipNeutral, Icon: "arrow.triangle.branch", Label: "Git"})
												}
											},
											Chevron:     true,
											AccessLabel: "Folder " + entry.Name,
										}).OnClick(func() {
											mygo.Haptics.Selection()
											browseProjectDirs(st, s, rpcHostID, entry.Path)
										})
									}
									if hasMoreEntries {
										toggleLbl := fmt.Sprintf("Show all (%d)", len(s.ProjectBrowseEntries))
										if s.ProjectBrowseShowAll {
											toggleLbl = "Show less"
										}
										renderShowAllRow("mobile-browse-toggle-all", toggleLbl, func() {
											s.ProjectBrowseShowAll = !s.ProjectBrowseShowAll
											s.touch()
										})
									}
								})
							})
						}

						if s.ProjectBrowsePath != "" {
							variant := ButtonPrimary
							if s.folderOf.ID != "" { // The one below makes the change.
								variant = ButtonTonal
							}
							Button("mobile-browse-use", ButtonSpec{Variant: variant, Label: "Use this folder"}).
								Style(mygostyle.Width(mygostyle.Fill)).
								OnClick(func() {
									mygo.Haptics.Selection()
									s.RemotePathInput = s.ProjectBrowsePath
									s.remotePathSig.Set(s.ProjectBrowsePath)
									s.ProjectActionStatus = ""
									s.ProjectActionIsErr = false
									s.touch()
									inspectProjectDir(st, s, rpcHostID, s.ProjectBrowsePath)
								})
						}
					})
				})
			})

			// 2. Manual path, inspection preview, git init toggle and attach.
			sheetInset().Key("mobile-browse-path-sec").Children(func() {
				title := "Path & options"
				if s.folderOf.ID != "" {
					title = "New folder"
				}
				SectionLabel(theme.SectionLabelSpec{Title: title})
				ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(12)).Children(func() {
					Field("mobile-remote-path-in", s.remotePathSig, FieldSpec{Mono: true}).
						Placeholder("/srv/repos/my-app").
						Capitalize(ui.CapitalizeNone).
						Autocorrect(false).
						Label("Remote path")

					ui.Dynamic(func() {
						_ = s.track()
						curPath := s.remotePathSig.Get()
						if insp := s.inspection(rpcHostID, curPath); insp != nil && s.folderOf.ID == "" {
							ui.Row().Key("mobile-inspect-badges").Style(mygostyle.Width(mygostyle.Fill), mygostyle.Wrap(true), mygostyle.Gap(6), mygostyle.Padding(0, 4)).Children(func() {
								if insp.IsGitRepo {
									lbl := "Git repo"
									if insp.Branch != "" {
										lbl += " · " + insp.Branch
									}
									Chip(theme.ChipSpec{Kind: theme.ChipTonal, Tone: theme.ToneSuccess, Icon: "arrow.triangle.branch", Label: lbl})
								} else if insp.Exists && insp.IsDir {
									Chip(theme.ChipSpec{Kind: theme.ChipNeutral, Label: "Not a Git repo"})
								}
								for _, tech := range insp.DetectedStack {
									Chip(theme.ChipSpec{Kind: theme.ChipNeutral, Label: tech})
								}
							})
							renderSuggestedSetup(s, insp)
						}
					})
					if s.folderOf.ID != "" {
						ui.Dynamic(func() {
							_ = s.track()
							label := "Change folder"
							if s.ProjectActionBusy {
								label = "Changing…"
							}
							Button("mobile-change-folder", ButtonSpec{
								Variant: ButtonPrimary, Label: label, AccessLabel: "Change to this folder", Loading: s.ProjectActionBusy,
								Disabled: s.ProjectActionBusy || strings.TrimSpace(s.remotePathSig.Get()) == "",
							}).Style(mygostyle.Width(mygostyle.Fill)).OnClick(func() {
								mygo.Haptics.Selection()
								setProjectFolder(st, s)
							})
						})
						return
					}

					Field("mobile-remote-name-in", s.remoteProjNameSig, FieldSpec{}).
						Placeholder(func() string {
							_ = s.track()
							curPath := s.remotePathSig.Get()
							if insp := s.inspection(rpcHostID, curPath); insp != nil && insp.SuggestedName != "" {
								return "Project name (default: " + insp.SuggestedName + ")"
							}
							return "Project name (optional)"
						}).
						Label("Project name")

					Group(func() {
						GroupRow("mobile-init-git-row", GroupRowSpec{
							Title:    "Initialize Git repository",
							Subtitle: "Run git init if this folder is not a repo yet",
							Static:   true,
							Trailing: func() {
								umobile.Switch(s.projectInitGitSig, "Toggle Initialize Git repository").Key("mobile-init-git-sw")
							},
						})
					})
					ui.Watch(s.projectInitGitSig.Get, func(on, _ bool) {
						if on != s.ProjectInitGit {
							s.ProjectInitGit = on
							mygo.Haptics.Selection()
							s.touch()
						}
					})

					ui.Dynamic(func() {
						_ = st.Track(state.DomainData)
						_ = s.track()
						dupProj, hasDup := findDuplicateProjectByPath(st, curHostID, s.remotePathSig.Get())
						if hasDup {
							Notice(theme.ToneWarning, "Already linked as "+nonEmpty(dupProj.Name, dupProj.RootPath))
						}

						btnLbl := "Attach project"
						if s.ProjectActionBusy {
							btnLbl = "Attaching…"
						} else if hasDup {
							btnLbl = "Select existing project"
						}
						Button("mobile-attach-path-btn", ButtonSpec{
							Variant:  ButtonTonal,
							Label:    btnLbl,
							Loading:  s.ProjectActionBusy,
							Disabled: s.ProjectActionBusy,
						}).
							Style(mygostyle.Width(mygostyle.Fill)).
							OnClick(func() {
								mygo.Haptics.Selection()
								attachRemotePath(st, s, th, curHostID)
							})
					})
				})
			})

			// 3. Unlinked Git repositories found on the host, capped to five
			// with Show all / Show less.
			ui.Dynamic(func() {
				if s.folderOf.ID != "" {
					return
				}
				_ = st.Track(state.DomainData)
				_ = s.track()
				curP := theme.Current()
				unlinked := unlinkedCheckouts(st, curHostID, s.ProjectCheckouts)
				if !(s.ProjectCheckoutsLoading || len(unlinked) > 0) {
					return
				}
				visibleUnlinked := unlinked
				hasMoreCheckouts := len(visibleUnlinked) > mobileDiscoveredDefaultLimit
				if hasMoreCheckouts && !s.ProjectCheckoutsShowAll {
					visibleUnlinked = visibleUnlinked[:mobileDiscoveredDefaultLimit]
				}
				sheetInset().Key("mobile-browse-disc-sec").Children(func() {
					count := ""
					if len(unlinked) > 0 {
						count = fmt.Sprint(len(unlinked))
					}
					SectionLabel(theme.SectionLabelSpec{Title: "Discovered repositories", Count: count})
					if s.ProjectCheckoutsLoading {
						Label(Meta, "Scanning host for Git repos…", theme.Roles.TextMuted).Style(mygostyle.Padding(0, 4, 8, 4))
					}
					if len(visibleUnlinked) == 0 {
						return
					}
					Group(func() {
						for _, co := range visibleUnlinked {
							checkout := co
							displayName := firstNonEmptyStr(checkout.RepoFullName, path.Base(strings.TrimRight(checkout.Path, "/")), checkout.Path)
							renderSheetActionRow("disc-co-"+checkout.Path, "Attach "+displayName, s.ProjectActionBusy, func() {
								mygo.Haptics.Selection()
								attachDiscoveredCheckout(st, s, th, curHostID, checkout)
							}, func() {
								ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(6), mygostyle.Align(mygostyle.Center)).Children(func() {
									Label(RowTitle, displayName, theme.Roles.Text).Style(mygostyle.SingleLine(true), mygostyle.Shrink(1), mygostyle.MinWidth(0))
									if checkout.Branch != "" {
										Chip(theme.ChipSpec{Kind: theme.ChipNeutral, Label: checkout.Branch})
									}
								})
								Label(Meta, checkout.Path, theme.Roles.TextMuted).Style(mygostyle.SingleLine(true))
							}, func() {
								renderRowActionFace(curP, "Attach")
							})
						}
						if hasMoreCheckouts {
							toggleLbl := fmt.Sprintf("Show all (%d)", len(unlinked))
							if s.ProjectCheckoutsShowAll {
								toggleLbl = "Show less"
							}
							renderShowAllRow("mobile-discovered-toggle-all", toggleLbl, func() {
								s.ProjectCheckoutsShowAll = !s.ProjectCheckoutsShowAll
								s.touch()
							})
						}
					})
				})
			})
		})
	})
}

func renderProjectCloneURLTab(st *state.AppState, s *Shell, th *protocol.Thread, curHostID string) {
	isCloud := st.IsCloudProviderHost(curHostID)

	ui.ScrollView().Key("mobile-clone-scroll").Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Width(mygostyle.Fill)).Children(func() {
		sheetInset().Key("mobile-clone-sec").Style(mygostyle.Padding(12, ScreenMargin, sheetScrollBottom, ScreenMargin), mygostyle.Gap(16)).Children(func() {
			Field("mobile-clone-url-in", s.cloneURLSig, FieldSpec{Label: "Git repository URL"}).
				Placeholder("owner/repo or https://github.com/org/repo.git").
				Keyboard(ui.KeyboardURL).
				Capitalize(ui.CapitalizeNone).
				Autocorrect(false)

			if !isCloud {
				Field("mobile-clone-basedir-in", s.cloneBaseDirSig, FieldSpec{Label: "Clone destination folder"}).
					Placeholder(func() string {
						_ = st.Track(state.DomainData)
						return cloneBaseDirPlaceholder(st)
					}).
					Capitalize(ui.CapitalizeNone).
					Autocorrect(false)
			}

			ui.Dynamic(func() {
				_ = st.Track(state.DomainData)
				_ = s.track()
				curURL := s.cloneURLSig.Get()
				dupProj, hasDup := findDuplicateProjectByRemoteURL(st, curHostID, curURL)
				if hasDup {
					Notice(theme.ToneWarning, "Already linked as "+nonEmpty(dupProj.Name, dupProj.RootPath))
				}

				btnLbl := "Clone on host"
				if s.ProjectActionBusy {
					if isCloud {
						btnLbl = "Adding…"
					} else {
						btnLbl = "Cloning…"
					}
				} else if hasDup {
					btnLbl = "Select existing project"
				} else if pid, ok := state.ParseCloudProviderHostID(curHostID); ok {
					if state.SandboxProviderIsLocal(pid) {
						btnLbl = "Add to Docker"
					} else {
						btnLbl = "Add to Cloud"
					}
				}
				Button("mobile-clone-url-btn", ButtonSpec{
					Variant:  ButtonPrimary,
					Label:    btnLbl,
					Loading:  s.ProjectActionBusy,
					Disabled: s.ProjectActionBusy,
				}).
					Style(mygostyle.Width(mygostyle.Fill)).
					OnClick(func() {
						mygo.Haptics.Selection()
						if isCloud {
							addCloudRepoURL(st, s, th, curHostID, s.cloneURLSig.Peek())
							return
						}
						cloneRemoteRepo(st, s, th, curHostID)
					})
			})
		})
	})
}

func renderHostChoicePill(s *Shell, hostID, label string, active bool) {
	ChoiceChip("host-choice-"+hostID, ChoiceChipSpec{
		Label:       label,
		Selected:    active,
		AccessLabel: "Host " + label,
	}).OnClick(func() {
		mygo.Haptics.Selection()
		s.projectSheetHost = &hostID
		s.ProjectActionStatus = ""
		s.ProjectActionIsErr = false
		s.touch()
	})
}

// A host tap only browses its projects. Keep the old picks until the draft
// has moved with its own project and worktree.
func (s *Shell) chooseDraftProject(st *state.AppState, project string) {
	s.switchNewDraft(st, project, false)
	if host := s.projectSheetHost; host != nil {
		s.DraftHostID = *host
		if s.DraftProviderID != "" || s.DraftModelID != "" {
			s.DraftProviderID, s.DraftModelID = listedMobileModel(st, *host, s.DraftProviderID, s.DraftModelID)
		}
	}
}

func projectRPCHostID(st *state.AppState, hostID string) string {
	trimmed := strings.TrimSpace(hostID)
	if trimmed == "" || trimmed == "local" {
		return ""
	}
	if st != nil && (st.IsCloudProviderHost(trimmed) || !st.IsRemoteHost(trimmed)) {
		return ""
	}
	return trimmed
}

func cloneBaseDirPlaceholder(st *state.AppState) string {
	if st != nil && strings.TrimSpace(st.Preferences.CloneFolder) != "" {
		return "Clone folder (default: " + strings.TrimSpace(st.Preferences.CloneFolder) + ")"
	}
	return "Clone folder (optional)"
}

func formatStarCount(stars int) string {
	if stars >= 1000 {
		return fmt.Sprintf("%.1fk", float64(stars)/1000.0)
	}
	return fmt.Sprintf("%d", stars)
}

func formatQuickRootLabel(root, homePath string) string {
	cleanRoot := cleanProjectPath(root)
	cleanHome := cleanProjectPath(homePath)
	if cleanHome != "" && cleanRoot == cleanHome {
		return "~"
	}
	if cleanHome != "" && strings.HasPrefix(cleanRoot, cleanHome+"/") {
		return "~/" + strings.TrimPrefix(cleanRoot, cleanHome+"/")
	}
	if base := path.Base(cleanRoot); base != "" && base != "." && base != "/" {
		return base
	}
	return cleanRoot
}

func cleanProjectPath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	cleaned := path.Clean(strings.ReplaceAll(trimmed, "\\", "/"))
	if cleaned == "." {
		return ""
	}
	return cleaned
}

func normalizeRepoKey(raw string) string {
	trimmed := protocol.WithoutLogin(strings.TrimSpace(raw))
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "root:") || strings.HasPrefix(lower, "gitdir:") || strings.HasPrefix(lower, "/") || strings.HasPrefix(lower, ".") {
		return ""
	}
	if strings.HasPrefix(lower, "remote:") {
		lower = strings.TrimSpace(lower[len("remote:"):])
	}
	lower = strings.TrimRight(lower, "/")
	lower = strings.TrimSuffix(lower, ".git")
	switch {
	case strings.HasPrefix(lower, "https://"):
		lower = strings.TrimPrefix(lower, "https://")
	case strings.HasPrefix(lower, "http://"):
		lower = strings.TrimPrefix(lower, "http://")
	case strings.HasPrefix(lower, "ssh://"):
		lower = strings.TrimPrefix(lower, "ssh://")
		if at := strings.Index(lower, "@"); at >= 0 {
			lower = lower[at+1:]
		}
	case strings.HasPrefix(lower, "git@"):
		lower = strings.TrimPrefix(lower, "git@")
		lower = strings.Replace(lower, ":", "/", 1)
	}
	lower = strings.TrimPrefix(lower, "www.")
	lower = strings.TrimPrefix(lower, "github.com/")
	lower = strings.Trim(lower, "/")
	if !strings.Contains(lower, "/") || strings.ContainsAny(lower, " \t\n\r") {
		return ""
	}
	return lower
}

func normalizeRepoURLForProject(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(lower, "http://") ||
		strings.HasPrefix(lower, "ssh://") ||
		strings.HasPrefix(lower, "git@") {
		return trimmed
	}
	if !strings.HasPrefix(trimmed, "/") && !strings.HasPrefix(trimmed, ".") && !strings.ContainsAny(trimmed, " \t\n\r:\\") {
		parts := strings.Split(trimmed, "/")
		if len(parts) == 2 && parts[0] != "" && parts[1] != "" && parts[0] != "." && parts[0] != ".." && parts[1] != "." && parts[1] != ".." {
			repo := strings.TrimSuffix(parts[1], ".git")
			if repo != "" {
				return "https://github.com/" + parts[0] + "/" + repo + ".git"
			}
		}
	}
	return trimmed
}

func deriveRepoNameFromInput(raw string) string {
	return firstNonEmptyStr(protocol.RepoName(raw), "Cloned repo")
}

func projectMatchesRepoKey(pr protocol.Project, wantKey string) bool {
	if wantKey == "" {
		return false
	}
	if normalizeRepoKey(pr.RepoIdentity) == wantKey {
		return true
	}
	if normalizeRepoKey(state.ProjectCloneURL(pr)) == wantKey {
		return true
	}
	for _, r := range pr.Repos {
		if normalizeRepoKey(r.RepoFullName) == wantKey || normalizeRepoKey(r.RemoteURL) == wantKey {
			return true
		}
	}
	return false
}

func findDuplicateProjectForGitHubRepo(st *state.AppState, hostID string, repo protocol.GitHubRepo) (protocol.Project, bool) {
	if st == nil {
		return protocol.Project{}, false
	}
	keys := []string{
		normalizeRepoKey(repo.FullName),
		normalizeRepoKey(repo.CloneURL),
		normalizeRepoKey(repo.URL),
		normalizeRepoKey(repo.SSHURL),
	}
	fullName := strings.TrimSpace(repo.FullName)
	shortName := strings.TrimSpace(repo.Name)
	for _, pr := range st.ProjectsForHost(hostID) {
		for _, key := range keys {
			if projectMatchesRepoKey(pr, key) {
				return pr, true
			}
		}
		if fullName != "" && strings.EqualFold(strings.TrimSpace(pr.Name), fullName) {
			return pr, true
		}
		if shortName != "" && normalizeRepoKey(pr.RepoIdentity) == "" && len(pr.Repos) == 0 && strings.EqualFold(strings.TrimSpace(pr.Name), shortName) {
			return pr, true
		}
	}
	return protocol.Project{}, false
}

func findDuplicateProjectByPath(st *state.AppState, hostID, rawPath string) (protocol.Project, bool) {
	if st == nil {
		return protocol.Project{}, false
	}
	want := cleanProjectPath(rawPath)
	if want == "" {
		return protocol.Project{}, false
	}
	for _, pr := range st.ProjectsForHost(hostID) {
		if cleanProjectPath(pr.RootPath) == want {
			return pr, true
		}
		for _, r := range pr.Repos {
			if cleanProjectPath(r.LocalPath) == want {
				return pr, true
			}
		}
	}
	return protocol.Project{}, false
}

func findDuplicateProjectByRemoteURL(st *state.AppState, hostID, rawURL string) (protocol.Project, bool) {
	if st == nil {
		return protocol.Project{}, false
	}
	wantKey := normalizeRepoKey(rawURL)
	if wantKey == "" {
		return protocol.Project{}, false
	}
	for _, pr := range st.ProjectsForHost(hostID) {
		if projectMatchesRepoKey(pr, wantKey) {
			return pr, true
		}
		if strings.EqualFold(strings.TrimSpace(pr.Name), wantKey) {
			return pr, true
		}
	}
	return protocol.Project{}, false
}

func unlinkedCheckouts(st *state.AppState, hostID string, checkouts []protocol.CheckoutInfo) []protocol.CheckoutInfo {
	if len(checkouts) == 0 {
		return nil
	}
	out := make([]protocol.CheckoutInfo, 0, len(checkouts))
	for _, co := range checkouts {
		if _, exists := findDuplicateProjectByPath(st, hostID, co.Path); exists {
			continue
		}
		out = append(out, co)
	}
	return out
}

// projectPlace is a tab of the project sheet, and the machine it is for.
type projectPlace struct {
	mode   int
	hostID string
}

func (s *Shell) projectPlace(st *state.AppState) projectPlace {
	hostID, _, _ := s.projectSheetConfig(st)
	return projectPlace{s.ProjectSheetMode, hostID}
}

// startProjectAction begins to add the project what, and returns the session of
// the sheet that asked for it. One action runs at a time.
func (s *Shell) startProjectAction(st *state.AppState, what string) (session int) {
	s.ProjectActionBusy = true
	s.projectAdding, s.projectAddingAt = what, s.projectPlace(st)
	s.ProjectActionStatus, s.ProjectActionIsErr = "", false
	s.touch()
	return s.projectSheetSession
}

// endProjectAction notes how the action went, and reports whether it did. Where
// the user has left the tab or the machine it was for, a toast says it, and what
// they do there now stays as it is.
func (s *Shell) endProjectAction(st *state.AppState, session int, err error) bool {
	return s.endSheetAction(st, session, err, "Project not added")
}

func (s *Shell) endSheetAction(st *state.AppState, session int, err error, failed string) bool {
	s.ProjectActionBusy = false
	if session == s.projectSheetSession && s.projectAddingAt != s.projectPlace(st) {
		s.projectSheetSession++ // It isn't for this sheet any more, as if that had been closed.
	}
	if err != nil && session != s.projectSheetSession {
		st.PushToast(state.ToastError, failed, s.projectAdding+": "+err.Error())
	} else if err != nil {
		s.ProjectActionStatus, s.ProjectActionIsErr = err.Error(), true
	}
	s.touch()
	return err == nil
}

func selectProjectFromSheet(st *state.AppState, s *Shell, th *protocol.Thread, proj protocol.Project) {
	if s == nil {
		return
	}
	s.ProjectActionStatus = ""
	s.ProjectActionIsErr = false
	adding := s.addingProject
	if !adding && th == nil && s.currentChatThreadID(st) == "" {
		s.chooseDraftProject(st, proj.ID)
	}
	if before := s.picksBeforeAdding; adding && before != nil { // The next new chat starts in it.
		before.host, before.project, before.work = proj.HostID, proj.ID, WorkPick{}
		delete(s.newStarts, state.DraftKey(st.ActiveHub.ID, ""))
	}
	s.ProjectSheetOpen = false
	s.projectSheetSig.Set(false)
	if adding {
		st.Touch(state.DomainData)
		s.openPage(projectsPage, proj.ID)
		return
	}
	if proj.ID == "" {
		th = nil // Nothing to ask the hub for.
	}
	changeThreadSettings(st, s, th, protocol.ThreadUpdateParams{ProjectID: &proj.ID})
}

func upsertAndSelectProject(st *state.AppState, s *Shell, th *protocol.Thread, created protocol.Project, session int, cloned bool, setup state.ProjectSetupOutcome) {
	if st != nil && created.ID != "" {
		if slices.ContainsFunc(st.Projects, func(pr protocol.Project) bool { return pr.ID == created.ID }) {
			st.UpsertProject(created)
		} else {
			st.RestoreProjectAt(created, 0)
		}
	}
	if session != s.projectSheetSession || st.ProjectGone(created.ID) { // its machine may be disabled by now
		st.Touch(state.DomainData)
		st.ToastProjectAdded(created.Name, cloned, setup)
		return
	}
	if setup.Configured || setup.Err != nil {
		st.ToastProjectAdded(created.Name, cloned, setup)
	}
	s.pickProject(st, th, created)
}

func searchGitHubRepos(st *state.AppState, s *Shell, ghHostID, query string) {
	if s == nil {
		return
	}
	if st == nil || st.Backend == nil {
		s.ProjectGHHostID = ghHostID
		s.ProjectGHLoaded = true
		s.ProjectGHLoading = false
		s.touch()
		return
	}
	s.ProjectGHRequestSeq++
	seq := s.ProjectGHRequestSeq
	s.ProjectGHHostID = ghHostID
	s.ProjectGHLoading = true
	s.ProjectGHError = ""
	s.touch()

	var res protocol.ProjectSearchGitHubResult
	runOnHub(st, func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, protocol.MethodProjectSearchGitHub, protocol.ProjectSearchGitHubParams{
			HostID: ghHostID,
			Query:  query,
			Limit:  25,
		}, &res)
	}, func(err error) {
		if seq != s.ProjectGHRequestSeq {
			return
		}
		s.ProjectGHLoading = false
		s.ProjectGHLoaded = true
		s.ProjectGHHostID = ghHostID
		if err != nil {
			s.ProjectGHAvailable = true
			s.ProjectGHAuthenticated = true
			s.ProjectGHError = err.Error()
			s.ProjectGHRepos = nil
			s.touch()
			return
		}
		s.ProjectGHAvailable = res.GHAvailable
		s.ProjectGHAuthenticated = res.GHAuthenticated
		s.ProjectGHAccount = res.Account
		s.ProjectGHError = res.Error
		s.ProjectGHRepos = res.Repos
		s.touch()
	})
}

func loadDiscoveredCheckouts(st *state.AppState, s *Shell, rpcHostID string) {
	if s == nil {
		return
	}
	if st == nil || st.Backend == nil {
		s.ProjectCheckoutsHostID = rpcHostID
		s.ProjectCheckoutsLoaded = true
		s.ProjectCheckoutsLoading = false
		s.touch()
		return
	}
	s.ProjectCheckoutsRequestSeq++
	seq := s.ProjectCheckoutsRequestSeq
	s.ProjectCheckoutsHostID = rpcHostID
	s.ProjectCheckoutsLoading = true
	s.ProjectCheckoutsError = ""
	s.touch()

	var res protocol.ProjectFindCheckoutsResult
	runOnHub(st, func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, protocol.MethodProjectFindCheckout, protocol.ProjectFindCheckoutsParams{
			HostID: rpcHostID,
		}, &res)
	}, func(err error) {
		if seq != s.ProjectCheckoutsRequestSeq {
			return
		}
		s.ProjectCheckoutsLoading = false
		s.ProjectCheckoutsLoaded = true
		s.ProjectCheckoutsHostID = rpcHostID
		if err != nil {
			s.ProjectCheckoutsError = err.Error()
			s.ProjectCheckouts = nil
			s.touch()
			return
		}
		s.ProjectCheckouts = res.Checkouts
		s.touch()
	})
}

func browseProjectDirs(st *state.AppState, s *Shell, rpcHostID, dirPath string) {
	if s == nil {
		return
	}
	if st == nil || st.Backend == nil {
		s.ProjectBrowseHostID = rpcHostID
		s.ProjectBrowseLoaded = true
		s.ProjectBrowseLoading = false
		s.touch()
		return
	}
	s.ProjectBrowseRequestSeq++
	seq := s.ProjectBrowseRequestSeq
	s.ProjectBrowseHostID = rpcHostID
	s.ProjectBrowseLoading = true
	s.ProjectBrowseError = ""
	s.ProjectBrowseShowAll = false
	s.touch()

	var res protocol.ProjectBrowseDirsResult
	runOnHub(st, func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, protocol.MethodProjectBrowseDirs, protocol.ProjectBrowseDirsParams{
			HostID: rpcHostID,
			Path:   dirPath,
		}, &res)
	}, func(err error) {
		if seq != s.ProjectBrowseRequestSeq {
			return
		}
		s.ProjectBrowseLoading = false
		s.ProjectBrowseLoaded = true
		s.ProjectBrowseHostID = rpcHostID
		if err != nil {
			s.ProjectBrowseError = err.Error()
			s.touch()
			return
		}
		s.ProjectBrowsePath = res.Path
		s.ProjectBrowseParentPath = res.ParentPath
		s.ProjectBrowseHomePath = res.HomePath
		s.ProjectBrowseQuickRoots = res.QuickRoots
		s.ProjectBrowseEntries = res.Entries
		s.touch()
	})
}

// inspection is what is known of a folder on a machine, or nil.
func (s *Shell) inspection(rpcHostID, dirPath string) *protocol.ProjectInspectDirResult {
	insp, want := s.ProjectInspectResult, cleanProjectPath(dirPath)
	if insp == nil || want == "" || s.ProjectInspectHostID != rpcHostID || want != cleanProjectPath(insp.Path) && want != cleanProjectPath(s.ProjectInspectPath) {
		return nil
	}
	return insp
}

// inspectTypedPath looks at the folder in the path field once the user pauses.
func inspectTypedPath(st *state.AppState, s *Shell, rpcHostID string) {
	c, stop := ui.Current(), func() {}
	ui.OnCleanup(func() { stop() })
	ui.Watch(s.remotePathSig.Get, func(typed, _ string) {
		stop()
		typed = strings.TrimSpace(typed)
		if typed == "" || s.ProjectInspectHostID == rpcHostID && s.ProjectInspectPath == typed {
			return
		}
		stop = c.After(350*time.Millisecond, func() {
			if s.ProjectInspectHostID != rpcHostID || s.ProjectInspectPath != typed {
				inspectProjectDir(st, s, rpcHostID, typed)
			}
		})
	})
}

func inspectProjectDir(st *state.AppState, s *Shell, rpcHostID, dirPath string) {
	if s == nil || s.folderOf.ID != "" || // It is about adding one, and what is known stays for that.
		strings.TrimSpace(dirPath) == "" || st == nil || st.Backend == nil {
		return
	}
	s.ProjectInspectRequestSeq++
	seq := s.ProjectInspectRequestSeq
	if s.ProjectInspectHostID != rpcHostID || s.ProjectInspectPath != dirPath {
		s.ProjectInspectResult = nil
		perHub(s, newSetupUI).apply.Set(true)
	}
	s.ProjectInspectHostID = rpcHostID
	s.ProjectInspectPath = dirPath
	s.ProjectInspectLoading = true
	s.touch()

	var res protocol.ProjectInspectDirResult
	runOnHub(st, func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, protocol.MethodProjectInspectDir, protocol.ProjectInspectDirParams{
			HostID: rpcHostID,
			Path:   dirPath,
		}, &res)
	}, func(err error) {
		if seq != s.ProjectInspectRequestSeq {
			return
		}
		s.ProjectInspectLoading = false
		if err != nil || res.Path == "" {
			s.touch()
			return
		}
		inspCopy := res
		s.ProjectInspectResult = &inspCopy
		s.touch()
	})
}

func firstNonEmptyStr(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func addCloudGitHubRepo(st *state.AppState, s *Shell, th *protocol.Thread, repo protocol.GitHubRepo) {
	if s.ProjectActionBusy {
		return
	}
	repoURL := firstNonEmptyStr(repo.CloneURL, repo.URL, normalizeRepoURLForProject(repo.FullName))
	if repoURL == "" {
		s.ProjectActionStatus = "Repository URL is missing."
		s.ProjectActionIsErr = true
		s.touch()
		return
	}
	session := s.startProjectAction(st, nonEmpty(repo.FullName, deriveRepoNameFromInput(repoURL)))

	var created protocol.Project
	runOnHub(st, func(ctx context.Context, hub state.Backend) error {
		var err error
		created, err = hub.CreateProject(ctx, protocol.ProjectCreateParams{
			Name:          firstNonEmptyStr(repo.Name, repo.FullName, deriveRepoNameFromInput(repoURL)),
			RepoURL:       repoURL,
			DefaultBranch: repo.DefaultBranch,
		})
		return err
	}, func(err error) {
		if !s.endProjectAction(st, session, err) {
			return
		}
		if strings.TrimSpace(created.RepoIdentity) == "" {
			created.RepoIdentity = nonEmpty(repo.FullName, repoURL)
		}
		upsertAndSelectProject(st, s, th, created, session, false, state.ProjectSetupOutcome{})
	})
}

func cloneGitHubRepo(st *state.AppState, s *Shell, th *protocol.Thread, hostID string, repo protocol.GitHubRepo) {
	if s.ProjectActionBusy {
		return
	}
	repoURL := firstNonEmptyStr(repo.CloneURL, repo.URL, repo.FullName)
	if repoURL == "" {
		s.ProjectActionStatus = "Repository URL is missing."
		s.ProjectActionIsErr = true
		s.touch()
		return
	}
	rpcHostID := projectRPCHostID(st, hostID)
	baseDir := strings.TrimSpace(s.ghCloneBaseDirSig.Peek())
	if baseDir == "" {
		baseDir = strings.TrimSpace(s.ProjectGHCloneBaseDir)
	}
	session := s.startProjectAction(st, nonEmpty(repo.FullName, deriveRepoNameFromInput(repoURL)))

	var cloned protocol.ProjectCloneResult
	var created protocol.Project
	var setup state.ProjectSetupOutcome
	runOnHubWithTimeout(st, 2*time.Minute, func(ctx context.Context, hub state.Backend) error {
		if err := hub.Call(ctx, protocol.MethodProjectClone, protocol.ProjectCloneParams{
			HostID:    rpcHostID,
			RemoteURL: repoURL,
			BaseDir:   baseDir,
			Branch:    repo.DefaultBranch,
			CreateProject: &protocol.ProjectCreateParams{
				Name:          firstNonEmptyStr(repo.Name, repo.FullName, deriveRepoNameFromInput(repoURL)),
				RepoURL:       nonEmpty(repo.CloneURL, repo.URL),
				DefaultBranch: repo.DefaultBranch,
			},
			SetUp: true,
		}, &cloned); err != nil {
			return err
		}
		if cloned.Project != nil {
			created = *cloned.Project
			setup = state.SetUpFolder(ctx, hub, rpcHostID, cloned.Path, &created)
			return nil
		}
		// An older hub only clones.
		var err error
		created, err = hub.CreateProject(ctx, protocol.ProjectCreateParams{
			HostID:        rpcHostID,
			Name:          firstNonEmptyStr(repo.Name, cloned.Checkout.RepoFullName, repo.FullName, deriveRepoNameFromInput(repoURL)),
			RootPath:      cloned.Path,
			RepoURL:       nonEmpty(repo.CloneURL, repo.URL),
			DefaultBranch: nonEmpty(repo.DefaultBranch, cloned.Checkout.DefaultBranch),
		})
		if err == nil {
			setup = state.SetUpFolder(ctx, hub, rpcHostID, cloned.Path, &created)
		}
		return err
	}, func(err error) {
		if !s.endProjectAction(st, session, err) {
			return
		}
		if strings.TrimSpace(created.RepoIdentity) == "" {
			created.RepoIdentity = firstNonEmptyStr(repo.FullName, cloned.Checkout.RepoIdentity, repo.CloneURL)
		}
		upsertAndSelectProject(st, s, th, created, session, true, setup)
	})
}

func attachDiscoveredCheckout(st *state.AppState, s *Shell, th *protocol.Thread, hostID string, co protocol.CheckoutInfo) {
	if s.ProjectActionBusy {
		return
	}
	if existing, ok := findDuplicateProjectByPath(st, hostID, co.Path); ok {
		s.pickProject(st, th, existing)
		return
	}
	rpcHostID := projectRPCHostID(st, hostID)
	name := firstNonEmptyStr(co.RepoFullName, path.Base(strings.TrimRight(co.Path, "/")), co.Path)
	session := s.startProjectAction(st, name)

	var created protocol.Project
	runOnHub(st, func(ctx context.Context, hub state.Backend) error {
		var err error
		created, err = hub.CreateProject(ctx, protocol.ProjectCreateParams{
			HostID:        rpcHostID,
			Name:          name,
			RootPath:      co.Path,
			RepoURL:       co.RemoteURL,
			DefaultBranch: nonEmpty(co.DefaultBranch, co.Branch),
		})
		return err
	}, func(err error) {
		if !s.endProjectAction(st, session, err) {
			return
		}
		upsertAndSelectProject(st, s, th, created, session, false, state.ProjectSetupOutcome{})
	})
}

func attachRemotePath(st *state.AppState, s *Shell, th *protocol.Thread, hostID string) {
	if s.ProjectActionBusy {
		return
	}
	rootPath := strings.TrimSpace(s.remotePathSig.Peek())
	if rootPath == "" {
		rootPath = strings.TrimSpace(s.RemotePathInput)
	}
	if rootPath == "" {
		s.ProjectActionStatus = "Enter a path on the host."
		s.ProjectActionIsErr = true
		s.touch()
		return
	}
	if existing, ok := findDuplicateProjectByPath(st, hostID, rootPath); ok {
		s.pickProject(st, th, existing)
		return
	}
	name := strings.TrimSpace(s.remoteProjNameSig.Peek())
	if name == "" {
		name = strings.TrimSpace(s.RemoteProjectName)
	}
	if name == "" {
		if insp := s.inspection(projectRPCHostID(st, hostID), rootPath); insp != nil && insp.SuggestedName != "" {
			name = insp.SuggestedName
		} else {
			name = path.Base(strings.TrimRight(rootPath, "/"))
		}
	}
	rpcHostID := projectRPCHostID(st, hostID)
	initGit := s.projectInitGitSig.Peek() || s.ProjectInitGit
	install, run := s.suggestedScripts(rpcHostID, rootPath)
	unseen := s.inspection(rpcHostID, rootPath) == nil // The user was faster.
	session := s.startProjectAction(st, rootPath)

	var created protocol.Project
	var setup state.ProjectSetupOutcome
	runOnHub(st, func(ctx context.Context, hub state.Backend) error {
		var err error
		created, err = hub.CreateProject(ctx, protocol.ProjectCreateParams{
			HostID:   rpcHostID,
			Name:     name,
			RootPath: rootPath,
			InitGit:  initGit,
		})
		if err == nil && unseen {
			setup = state.SetUpFolder(ctx, hub, rpcHostID, rootPath, &created)
		} else if err == nil {
			setup = state.ApplyProjectSetup(ctx, hub, &created, install, run)
		}
		return err
	}, func(err error) {
		if !s.endProjectAction(st, session, err) {
			return
		}
		if session == s.projectSheetSession {
			s.RemotePathInput = ""
			s.RemoteProjectName = ""
			s.ProjectInitGit = false
			s.remotePathSig.Set("")
			s.remoteProjNameSig.Set("")
			s.projectInitGitSig.Set(false)
			s.ProjectInspectResult = nil
		}
		upsertAndSelectProject(st, s, th, created, session, false, setup)
	})
}

func addCloudRepoURL(st *state.AppState, s *Shell, th *protocol.Thread, hostID, rawURL string) {
	if s.ProjectActionBusy {
		return
	}
	repoURL := strings.TrimSpace(rawURL)
	if repoURL == "" {
		s.ProjectActionStatus = "Enter a Git repository URL or owner/repo."
		s.ProjectActionIsErr = true
		s.touch()
		return
	}
	if existing, ok := findDuplicateProjectByRemoteURL(st, hostID, repoURL); ok {
		s.pickProject(st, th, existing)
		return
	}
	normalized := normalizeRepoURLForProject(repoURL)
	name := deriveRepoNameFromInput(repoURL)
	session := s.startProjectAction(st, deriveRepoNameFromInput(repoURL))

	var created protocol.Project
	runOnHub(st, func(ctx context.Context, hub state.Backend) error {
		var err error
		created, err = hub.CreateProject(ctx, protocol.ProjectCreateParams{
			Name:    name,
			RepoURL: normalized,
		})
		return err
	}, func(err error) {
		if !s.endProjectAction(st, session, err) {
			return
		}
		if strings.TrimSpace(created.RepoIdentity) == "" {
			created.RepoIdentity = normalized
		}
		if session == s.projectSheetSession {
			s.CloneURLInput = ""
			s.cloneURLSig.Set("")
		}
		upsertAndSelectProject(st, s, th, created, session, false, state.ProjectSetupOutcome{})
	})
}

func cloneRemoteRepo(st *state.AppState, s *Shell, th *protocol.Thread, hostID string) {
	if s.ProjectActionBusy {
		return
	}
	repoURL := strings.TrimSpace(s.cloneURLSig.Peek())
	if repoURL == "" {
		repoURL = strings.TrimSpace(s.CloneURLInput)
	}
	if repoURL == "" {
		s.ProjectActionStatus = "Enter a Git repository URL or owner/repo."
		s.ProjectActionIsErr = true
		s.touch()
		return
	}
	if existing, ok := findDuplicateProjectByRemoteURL(st, hostID, repoURL); ok {
		s.pickProject(st, th, existing)
		return
	}
	rpcHostID := projectRPCHostID(st, hostID)
	baseDir := strings.TrimSpace(s.cloneBaseDirSig.Peek())
	if baseDir == "" {
		baseDir = strings.TrimSpace(s.CloneBaseDirInput)
	}
	session := s.startProjectAction(st, deriveRepoNameFromInput(repoURL))

	var cloned protocol.ProjectCloneResult
	var created protocol.Project
	var setup state.ProjectSetupOutcome
	runOnHubWithTimeout(st, 2*time.Minute, func(ctx context.Context, hub state.Backend) error {
		if err := hub.Call(ctx, protocol.MethodProjectClone, protocol.ProjectCloneParams{
			HostID:    rpcHostID,
			RemoteURL: repoURL,
			BaseDir:   baseDir,
			CreateProject: &protocol.ProjectCreateParams{
				RepoURL: normalizeRepoURLForProject(repoURL),
			},
			SetUp: true,
		}, &cloned); err != nil {
			return err
		}
		if cloned.Project != nil {
			created = *cloned.Project
			setup = state.SetUpFolder(ctx, hub, rpcHostID, cloned.Path, &created)
			return nil
		}
		// An older hub only clones.
		name := deriveRepoNameFromInput(repoURL)
		if cloned.Checkout.RepoFullName != "" {
			name = cloned.Checkout.RepoFullName
		}
		var err error
		created, err = hub.CreateProject(ctx, protocol.ProjectCreateParams{
			HostID:        rpcHostID,
			Name:          nonEmpty(name, "Cloned repo"),
			RootPath:      cloned.Path,
			RepoURL:       normalizeRepoURLForProject(repoURL),
			DefaultBranch: cloned.Checkout.DefaultBranch,
		})
		if err == nil {
			setup = state.SetUpFolder(ctx, hub, rpcHostID, cloned.Path, &created)
		}
		return err
	}, func(err error) {
		if !s.endProjectAction(st, session, err) {
			return
		}
		if strings.TrimSpace(created.RepoIdentity) == "" {
			created.RepoIdentity = nonEmpty(cloned.Checkout.RepoIdentity, normalizeRepoURLForProject(repoURL))
		}
		if session == s.projectSheetSession {
			s.CloneURLInput = ""
			s.CloneBaseDirInput = ""
			s.cloneURLSig.Set("")
			s.cloneBaseDirSig.Set("")
		}
		upsertAndSelectProject(st, s, th, created, session, true, setup)
	})
}
