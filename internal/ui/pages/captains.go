package pages

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type captainsPageState struct {
	Search            string
	SelectedCaptainID string
	DetailTab         int // 0=Crew, 1=Captain Issues

	// New Captain modal state (strictly plain Go data & persistent handles)
	ModalOpen          bool
	ModalInitialized   bool
	NewTitle           string
	NewHostID          string
	NewProjectID       string
	NewWorktreeMode    string // "worktree" | "checkout" | "scratch"
	NewBranch          string
	NewProviderID      string
	NewModelID         string
	NewEffort          protocol.ReasoningEffort
	NewSpeed           protocol.ModelSpeed
	NewPermissionMode  protocol.PermissionMode
	HostProvsRequested map[string]bool
	BranchCache        map[string]protocol.GitBranchesResult
	BranchRequested    map[string]bool
	Launching          bool

	// Quick add crew thread
	NewCrewTitle string

	ListScroll   ui.ScrollState
	DetailScroll ui.ScrollState
	ModalScroll  ui.ScrollState
	SearchHandle ui.Handle
}

func newCaptainsPageState() captainsPageState {
	return captainsPageState{
		NewWorktreeMode:    "worktree",
		NewEffort:          protocol.EffortMedium,
		NewSpeed:           protocol.ModelSpeedStandard,
		NewPermissionMode:  protocol.PermissionSupervised,
		HostProvsRequested: make(map[string]bool),
		BranchCache:        make(map[string]protocol.GitBranchesResult),
		BranchRequested:    make(map[string]bool),
	}
}

type captainProviderGroup struct {
	ProviderID   string
	ProviderName string
	DefaultModel string
	Models       []protocol.ModelInfo
}

// RenderCaptains renders Nova's Captains & Crew management view with roster
// cards, the New Captain launch modal, Crew management, Drive shortcuts, and
// Captain Issues tab.
func (p *Pages) RenderCaptains(c *ui.Context, st *state.AppState) ui.Element {
	pal := theme.Current(c)
	tk := novaStyle(pal)
	cs := &p.Captains

	root := pageShell(c, "page-captains")
	root.Children(func() {
		pageToolbar(c, "captains-toolbar", func() {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
				ui.TextInput(c.Key("cap-search"), &cs.Search).
					Bind(&cs.SearchHandle).
					Placeholder("Search captains by name, project, model...").
					Width(260).
					Height(30).
					Padding(0, 10)
				theme.Badge(c, fmt.Sprintf("%d captains", len(st.Captains)), tk.Muted1, tk.Secondary)
			})

			ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
				primaryActionButton(c, "cap-create-btn", "plus", "New Captain", func() {
					openNewCaptainModal(st, cs)
				})
			})
		})

		filtered := make([]protocol.Thread, 0, len(st.Captains))
		for _, capThread := range st.Captains {
			alias, desc := "", ""
			if capThread.CaptainMeta != nil {
				alias = capThread.CaptainMeta.Alias
				desc = capThread.CaptainMeta.Description
			}
			if matchesQuery(cs.Search, capThread.Title, alias, desc, projectName(st, capThread.ProjectID), capThread.ModelID) {
				filtered = append(filtered, capThread)
			}
		}

		if cs.SelectedCaptainID == "" && len(filtered) > 0 {
			cs.SelectedCaptainID = filtered[0].ID
		}

		if len(st.Captains) == 0 {
			theme.EmptyState(c, "sparkles", "No Captains yet", "Launch a persistent Captain with built-in orchestration prompts to coordinate crew threads, Drive files, and scoped issues.", func() {
				primaryActionButton(c, "cap-empty-create", "plus", "New Captain", func() {
					openNewCaptainModal(st, cs)
				})
			})
			if cs.ModalOpen {
				renderCaptainModal(c, st, cs)
			}
			return
		}

		ui.Row(c.Key("captains-body")).Grow(1).FillWidth().Clip().Children(func() {
			// Left roster column on quiet Nova section wash
			ui.Scroll(c.Key("cap-roster-scroll")).
				TrackScroll(&cs.ListScroll).
				Width(380).
				FillHeight().
				Background(tk.Section).
				Padding(12).
				Gap(8).
				Shrink(0).
				Children(func() {
					for _, capThread := range filtered {
						renderCaptainRosterCard(c, st, cs, capThread)
					}
				})

			hairlineV(c, tk)

			// Right captain detail: Crew management + Captain Issues
			var selected *protocol.Thread
			for i := range st.Captains {
				if st.Captains[i].ID == cs.SelectedCaptainID {
					selected = &st.Captains[i]
					break
				}
			}
			if selected == nil {
				theme.EmptyState(c, "sparkles", "Select a Captain", "Inspect crew threads, open their Drive volume, or track Captain issues.", nil)
				return
			}
			renderCaptainDetailPane(c, st, cs, selected)
		})

		if cs.ModalOpen {
			renderCaptainModal(c, st, cs)
		}
	})

	return root
}

func renderCaptainRosterCard(c *ui.Context, st *state.AppState, cs *captainsPageState, capThread protocol.Thread) {
	pal := theme.Current(c)
	tk := novaStyle(pal)
	isSel := cs.SelectedCaptainID == capThread.ID
	id := capThread.ID

	meta := protocol.CaptainMeta{}
	if capThread.CaptainMeta != nil {
		meta = *capThread.CaptainMeta
	}

	crewCount := len(crewForCaptain(st, id))

	card := applyCardChrome(
		ui.ButtonBase(c.Key("cap-card-"+id)).
			FillWidth().
			Padding(12).
			Label(capThread.Title),
		tk,
	)
	if isSel {
		card.Border(1, pal.Accent.Alpha(0.55))
	} else if card.Hovered() {
		card.Background(tk.CardHover)
	}
	card.OnClick(func() {
		cs.SelectedCaptainID = id
	})

	card.Children(func() {
		ui.Column(c).FillWidth().Gap(8).Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(10).Grow(1).Children(func() {
					ui.Row(c).Size(34, 34).Center().Radius(8).Background(pal.AccentSoft).Border(0.5, pal.Accent.Alpha(0.25)).Shrink(0).Children(func() {
						if capThread.ProviderID != "" {
							theme.ProviderTile(c, capThread.ProviderID, 20)
						} else if meta.AvatarEmoji != "" {
							ui.Text(c, meta.AvatarEmoji).FontSize(16)
						} else {
							theme.IconFilled(c, "sparkles", 15, tk.PrimaryInk)
						}
					})
					ui.Column(c).Grow(1).Gap(2).Children(func() {
						ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
							ui.Text(c, capThread.Title).FontSize(13.5).FontWeight(500).TextColor(pal.Text).SingleLine()
							if meta.Alias != "" {
								theme.Badge(c, "@"+meta.Alias, tk.PrimaryInk, pal.AccentSoft)
							}
						})
						if meta.Description != "" {
							ui.Text(c, meta.Description).FontSize(11.5).TextColor(tk.Muted1).SingleLine()
						} else if capThread.ModelID != "" {
							ui.Text(c, captainModelDisplayName(st, capThread.HostID, capThread.ProviderID, capThread.ModelID)).FontSize(11.5).TextColor(tk.Muted1).SingleLine()
						}
					})
				})

				if capThread.Status == protocol.ThreadStatusWorking {
					theme.Pill(c, "bolt", "Active", tk.Success, pal.SuccessSoft)
				} else {
					theme.Badge(c, "Ready", tk.Muted1, tk.Secondary)
				}
			})

			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
					theme.Badge(c, fmt.Sprintf("%d crew", crewCount), pal.TextSecondary, tk.Secondary)
					if capThread.ProjectID != "" {
						theme.Badge(c, projectName(st, capThread.ProjectID), tk.Muted1, tk.Secondary)
					}
					if st.IsRemoteHost(capThread.HostID) {
						theme.Badge(c, st.HostDisplayName(capThread.HostID), tk.Muted1, tk.Secondary)
					}
				})
				ui.Row(c).AlignItems(ui.Center).Gap(4).Children(func() {
					volID := meta.VolumeID
					subtleActionButton(c, "cap-drv-"+id, "externaldrive", "Drive", false, func() {
						st.Navigate(state.Route{Kind: state.RouteDrive, ID: volID})
					})
					subtleActionButton(c, "cap-open-"+id, "bubble.left.and.bubble.right", "Chat", false, func() {
						st.OpenOrFocusThread(id)
					})
				})
			})
		})
	})
}

func renderCaptainDetailPane(c *ui.Context, st *state.AppState, cs *captainsPageState, capThread *protocol.Thread) {
	pal := theme.Current(c)
	tk := novaStyle(pal)
	cid := capThread.ID
	meta := protocol.CaptainMeta{}
	if capThread.CaptainMeta != nil {
		meta = *capThread.CaptainMeta
	}

	ui.Column(c.Key("cap-detail-"+cid)).Grow(1).FillHeight().Background(pal.Panel).Clip().Children(func() {
		// Detail header
		ui.Row(c).FillWidth().Padding(12, 16).AlignItems(ui.Center).Justify(ui.SpaceBetween).Background(pal.Panel).Shrink(0).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(10).Children(func() {
				if capThread.ProviderID != "" {
					theme.ProviderTile(c, capThread.ProviderID, 24)
				} else if meta.AvatarEmoji != "" {
					ui.Text(c, meta.AvatarEmoji).FontSize(20)
				} else {
					theme.IconFilled(c, "sparkles", 18, tk.PrimaryInk)
				}
				ui.Column(c).Gap(2).Children(func() {
					ui.Text(c, capThread.Title).FontSize(14.5).FontWeight(500).TextColor(pal.Text)
					ui.Text(c, nonEmpty(meta.Description, "Persistent Captain thread coordinating crew work.")).FontSize(12).TextColor(tk.Muted1)
				})
			})

			ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
				ui.Segmented(c.Key("cap-detail-tab"), &cs.DetailTab, "Crew", "Captain Issues").Label("Captain section")
				subtleActionButton(c, "cap-det-demote", "arrow.down.right.and.arrow.up.left", "Demote", true, func() {
					demoteCaptain(st, cs, cid)
				})
			})
		})
		hairlineH(c, tk)

		ui.Scroll(c.Key("cap-det-scroll")).TrackScroll(&cs.DetailScroll).Grow(1).FillWidth().Padding(16).Gap(12).Children(func() {
			if cs.DetailTab == 1 {
				renderCaptainIssuesTab(c, st, capThread)
				return
			}
			renderCaptainCrewTab(c, st, cs, capThread)
		})
	})
}

func renderCaptainCrewTab(c *ui.Context, st *state.AppState, cs *captainsPageState, capThread *protocol.Thread) {
	pal := theme.Current(c)
	cid := capThread.ID
	crew := crewForCaptain(st, cid)

	// Add new crew thread bar
	cardBox(c, "cap-add-crew-card").Children(func() {
		ui.Text(c, "Add Crew Thread").FontSize(12).Bold().TextColor(pal.TextMuted)
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.TextInput(c.Key("cap-new-crew-title"), &cs.NewCrewTitle).Grow(1).Height(30).Padding(0, 10).Placeholder("Assign a new crew thread title...")
			primaryActionButton(c, "cap-add-crew-btn", "plus", "Add Crew", func() {
				title := strings.TrimSpace(cs.NewCrewTitle)
				if title == "" {
					return
				}
				projID := capThread.ProjectID
				var created protocol.Thread
				runRPC(st, func(ctx context.Context) error {
					var err error
					created, err = st.Backend.CreateThread(ctx, protocol.ThreadCreateParams{
						Kind:      protocol.ThreadKindThread,
						ProjectID: projID,
						CaptainID: cid,
						Title:     title,
					})
					if err != nil {
						return err
					}
					if created.ID == "" {
						return fmt.Errorf("daemon returned empty thread ID")
					}
					return st.Backend.Call(ctx, protocol.MethodCaptainCrewAdd, protocol.CaptainCrewParams{
						CaptainID: cid,
						ThreadID:  created.ID,
					}, nil)
				}, func(err error) {
					if err != nil {
						st.PushToast(state.ToastError, "Add crew failed", err.Error())
						return
					}
					created.CaptainID = cid
					st.UpsertThread(created)
					cs.NewCrewTitle = ""
					st.PushToast(state.ToastSuccess, "Crew member added", nonEmpty(created.Title, title))
				})
			})
			attachBtn := subtleActionButton(c, "cap-attach-crew-btn", "bubble.left.and.bubble.right", "Attach Existing", false, nil)
			attachBtn.PopoverMenuButton(func(m *ui.Menu) {
				hasCandidates := false
				for _, th := range st.Threads {
					if th.Kind == protocol.ThreadKindCaptain || th.Archived || th.CaptainID == cid || th.ID == cid {
						continue
					}
					hasCandidates = true
					tid := th.ID
					tTitle := nonEmpty(th.Title, tid)
					if m.Item(tTitle).Chosen() {
						runRPC(st, func(ctx context.Context) error {
							return st.Backend.Call(ctx, protocol.MethodCaptainCrewAdd, protocol.CaptainCrewParams{
								CaptainID: cid,
								ThreadID:  tid,
							}, nil)
						}, func(err error) {
							if err != nil {
								st.PushToast(state.ToastError, "Attach crew failed", err.Error())
								return
							}
							if target, ok := st.FindThread(tid); ok {
								target.CaptainID = cid
							}
							st.PushToast(state.ToastSuccess, "Crew member attached", tTitle)
						})
					}
				}
				if !hasCandidates {
					m.Item("No available threads").Disabled(true)
				}
			}, ui.PopoverMenuButtonOptions{At: ui.AnchorBottomEnd, Self: ui.AnchorTopEnd})
		})
	})

	tk := novaStyle(pal)
	sectionGroupBar(c, "cap-crew-hdr-"+cid, "Crew threads", len(crew), pal.Accent, nil)
	if len(crew) == 0 {
		ui.Text(c, "No crew threads assigned to this Captain yet.").FontSize(12.5).TextColor(tk.Muted2).Padding(4, 10)
		return
	}

	ui.Column(c.Key("cap-crew-list-"+cid)).FillWidth().Dividers(0.5, tk.Border1).Children(func() {
		for _, member := range crew {
			m := member
			mid := m.ID
			ui.Row(c.Key("cap-crew-row-"+mid)).
				FillWidth().
				MinHeight(44).
				Padding(8, 10).
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Gap(10).
				Children(func() {
					ui.Column(c).Grow(1).Gap(2).Children(func() {
						ui.Text(c, nonEmpty(m.Title, "Untitled crew thread")).FontSize(13).FontWeight(500).TextColor(pal.Text).SingleLine()
						ui.Text(c, fmt.Sprintf("Status: %s · Updated %s", m.Status, formatRelTime(m.UpdatedAt))).FontSize(11.5).TextColor(tk.Muted1)
					})

					ui.Row(c).AlignItems(ui.Center).Gap(6).Shrink(0).Children(func() {
						subtleActionButton(c, "crew-open-"+mid, "bubble.left.and.bubble.right", "Open", false, func() {
							st.OpenOrFocusThread(mid)
						})

						if len(st.Captains) > 1 {
							mvBtn := subtleActionButton(c, "crew-move-"+mid, "arrow.right", "Move", false, nil)
							mvBtn.PopoverMenuButton(func(menu *ui.Menu) {
								for _, other := range st.Captains {
									if other.ID == cid {
										continue
									}
									targetID := other.ID
									if menu.Item("Move to "+other.Title).Chosen() {
										if th, ok := st.FindThread(mid); ok {
											th.CaptainID = targetID
										}
										runRPC(st, func(ctx context.Context) error {
											return st.Backend.Call(ctx, protocol.MethodCaptainCrewMove, protocol.CaptainCrewMoveParams{
												FromCaptainID: cid,
												ToCaptainID:   targetID,
												ThreadID:      mid,
											}, nil)
										}, nil)
										st.PushToast(state.ToastInfo, "Crew moved", "Moved to "+other.Title)
									}
								}
							}, ui.PopoverMenuButtonOptions{At: ui.AnchorBottomEnd, Self: ui.AnchorTopEnd})
						}

						subtleActionButton(c, "crew-remove-"+mid, "xmark", "Detach", true, func() {
							if th, ok := st.FindThread(mid); ok {
								th.CaptainID = ""
							}
							runRPC(st, func(ctx context.Context) error {
								return st.Backend.Call(ctx, protocol.MethodCaptainCrewRemove, protocol.CaptainCrewParams{
									CaptainID: cid,
									ThreadID:  mid,
								}, nil)
							}, nil)
						})
					})
				})
		}
	})
}

func renderCaptainIssuesTab(c *ui.Context, st *state.AppState, capThread *protocol.Thread) {
	pal := theme.Current(c)
	tk := novaStyle(pal)
	cid := capThread.ID
	issues := make([]protocol.Issue, 0)
	for _, iss := range st.Issues {
		if iss.CaptainID == cid && iss.ArchivedAt == nil {
			issues = append(issues, iss)
		}
	}

	sectionGroupBar(c, "cap-issues-hdr-"+cid, "Issues owned by "+capThread.Title, len(issues), tk.Progress, func() {
		primaryActionButton(c, "cap-new-issue", "plus", "Open Issues Tracker", func() {
			st.Navigate(state.Route{Kind: state.RouteIssues})
		})
	})

	if len(issues) == 0 {
		cardBox(c, "cap-no-issues").Children(func() {
			ui.Text(c, "No issues assigned to this Captain yet.").FontSize(12.5).TextColor(tk.Muted1)
		})
		return
	}

	ui.Column(c.Key("cap-iss-list-"+cid)).FillWidth().Dividers(0.5, tk.Border1).Children(func() {
		for _, iss := range issues {
			item := iss
			btn := ui.ButtonBase(c.Key("cap-iss-"+item.ID)).
				FillWidth().
				MinHeight(44).
				Padding(8, 10).
				Radius(novaRadiusControl).
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Label(item.Code + " " + item.Title)
			if btn.Hovered() {
				btn.Background(tk.Section)
			}
			btn.OnClick(func() {
				st.Navigate(state.Route{Kind: state.RouteIssueDetail, ID: item.ID})
			})
			btn.Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
					theme.Badge(c, item.Code, tk.PrimaryInk, pal.AccentSoft)
					ui.Text(c, item.Title).FontSize(13).FontWeight(500).TextColor(pal.Text)
				})
				pfg, pbg := priorityColors(pal, item.Priority)
				theme.Badge(c, issuePriorityLabel(item.Priority), pfg, pbg)
			})
		}
	})
}

// --- New Captain Launch Modal ---

func openNewCaptainModal(st *state.AppState, cs *captainsPageState) {
	cs.NewTitle = ""
	cs.NewHostID = ""
	cs.NewProjectID = ""
	cs.NewWorktreeMode = ""
	cs.NewBranch = ""
	cs.NewProviderID = ""
	cs.NewModelID = ""
	cs.NewEffort = ""
	cs.NewSpeed = protocol.ModelSpeedStandard
	cs.NewPermissionMode = ""
	cs.Launching = false
	cs.ModalInitialized = false
	ensureCaptainModalDefaults(st, cs)
	cs.ModalOpen = true
}

func ensureCaptainModalDefaults(st *state.AppState, cs *captainsPageState) {
	if cs.HostProvsRequested == nil {
		cs.HostProvsRequested = make(map[string]bool)
	}
	if cs.BranchCache == nil {
		cs.BranchCache = make(map[string]protocol.GitBranchesResult)
	}
	if cs.BranchRequested == nil {
		cs.BranchRequested = make(map[string]bool)
	}

	if !cs.ModalInitialized {
		if st != nil {
			hostProjects := st.ProjectsForHost(cs.NewHostID)
			if cs.NewProjectID == "" && len(hostProjects) > 0 {
				cs.NewProjectID = hostProjects[0].ID
				if cs.NewBranch == "" {
					cs.NewBranch = nonEmpty(hostProjects[0].DefaultBranch, "main")
				}
				if cs.NewWorktreeMode == "" || cs.NewWorktreeMode == "scratch" {
					cs.NewWorktreeMode = "worktree"
				}
			}
			if cs.NewProviderID == "" {
				cs.NewProviderID = strings.TrimSpace(st.Preferences.DefaultProviderID)
			}
			if cs.NewModelID == "" {
				cs.NewModelID = strings.TrimSpace(st.Preferences.DefaultModelID)
			}
			if cs.NewEffort == "" {
				cs.NewEffort = st.Preferences.DefaultEffort
			}
			if cs.NewPermissionMode == "" {
				cs.NewPermissionMode = st.Preferences.DefaultPermissions
			}
		}
		cs.ModalInitialized = true
	}

	// Keep project synced to host.
	hostProjects := st.ProjectsForHost(cs.NewHostID)
	if cs.NewProjectID != "" && !slices.ContainsFunc(hostProjects, func(pr protocol.Project) bool { return pr.ID == cs.NewProjectID }) {
		cs.NewProjectID = ""
		cs.NewBranch = ""
	}
	if cs.NewProjectID == "" {
		cs.NewWorktreeMode = "scratch"
		cs.NewBranch = ""
	} else {
		if cs.NewWorktreeMode == "" || cs.NewWorktreeMode == "scratch" {
			cs.NewWorktreeMode = "worktree"
		}
		if cs.NewBranch == "" {
			for _, pr := range hostProjects {
				if pr.ID == cs.NewProjectID {
					cs.NewBranch = nonEmpty(pr.DefaultBranch, "main")
					break
				}
			}
		}
	}

	// Keep model/provider synced to host's live providers.
	groups := captainProviderGroupsForHost(st, cs.NewHostID)
	if len(groups) > 0 {
		if !captainModelExistsInGroups(groups, cs.NewProviderID, cs.NewModelID) {
			if pid, mid, ok := pickDefaultCaptainModel(groups, cs.NewProviderID); ok {
				cs.NewProviderID = pid
				cs.NewModelID = mid
			}
		}
		if cs.NewProviderID == "" && cs.NewModelID != "" {
			cs.NewProviderID = captainProviderForModel(groups, cs.NewModelID)
		}
	}

	// Normalize effort, speed, and strictly 3 access levels.
	cs.NewEffort = normalizeCaptainEffort(cs.NewEffort)
	cs.NewPermissionMode = normalizeCaptainPermission(cs.NewPermissionMode)
	speeds := captainSupportedSpeeds(groups, cs.NewProviderID, cs.NewModelID)
	if cs.NewSpeed != protocol.ModelSpeedStandard && !slices.Contains(speeds, cs.NewSpeed) {
		cs.NewSpeed = protocol.ModelSpeedStandard
	}
}

func selectCaptainHost(st *state.AppState, cs *captainsPageState, hostID string) {
	if !st.IsRemoteHost(hostID) {
		cs.NewHostID = ""
	} else {
		cs.NewHostID = strings.TrimSpace(hostID)
	}

	hostProjects := st.ProjectsForHost(cs.NewHostID)
	if len(hostProjects) > 0 {
		cs.NewProjectID = hostProjects[0].ID
		cs.NewBranch = nonEmpty(hostProjects[0].DefaultBranch, "main")
		if cs.NewWorktreeMode == "" || cs.NewWorktreeMode == "scratch" {
			cs.NewWorktreeMode = "worktree"
		}
	} else {
		cs.NewProjectID = ""
		cs.NewBranch = ""
		cs.NewWorktreeMode = "scratch"
	}

	groups := captainProviderGroupsForHost(st, cs.NewHostID)
	if len(groups) > 0 && !captainModelExistsInGroups(groups, cs.NewProviderID, cs.NewModelID) {
		if pid, mid, ok := pickDefaultCaptainModel(groups, cs.NewProviderID); ok {
			cs.NewProviderID = pid
			cs.NewModelID = mid
		}
	}
	speeds := captainSupportedSpeeds(groups, cs.NewProviderID, cs.NewModelID)
	if cs.NewSpeed != protocol.ModelSpeedStandard && !slices.Contains(speeds, cs.NewSpeed) {
		cs.NewSpeed = protocol.ModelSpeedStandard
	}

	// Lazily load remote host providers once if not yet cached.
	if st != nil && st.Backend != nil && st.IsRemoteHost(cs.NewHostID) && len(st.ProvidersForHost(cs.NewHostID)) == 0 {
		if cs.HostProvsRequested == nil {
			cs.HostProvsRequested = make(map[string]bool)
		}
		hid := cs.NewHostID
		if !cs.HostProvsRequested[hid] {
			cs.HostProvsRequested[hid] = true
			var res protocol.ProviderListResult
			runRPC(st, func(ctx context.Context) error {
				return st.Backend.Call(ctx, protocol.MethodProviderList, protocol.ProviderListParams{HostID: hid}, &res)
			}, func(err error) {
				if err == nil && len(res.Providers) > 0 {
					st.SetHostProviders(hid, res.Providers)
				}
			})
		}
	}
}

func renderCaptainModal(c *ui.Context, st *state.AppState, cs *captainsPageState) {
	pal := theme.Current(c)
	tk := novaStyle(pal)
	ensureCaptainModalDefaults(st, cs)

	hostProjects := st.ProjectsForHost(cs.NewHostID)
	var activeProject *protocol.Project
	for i := range hostProjects {
		if hostProjects[i].ID == cs.NewProjectID {
			activeProject = &hostProjects[i]
			break
		}
	}
	hasProject := activeProject != nil

	groups := captainProviderGroupsForHost(st, cs.NewHostID)
	speeds := captainSupportedSpeeds(groups, cs.NewProviderID, cs.NewModelID)

	var fetchedBranches protocol.GitBranchesResult
	hasFetchedBranches := false
	branchLabel := cs.NewBranch
	if hasProject {
		fetchedBranches, hasFetchedBranches = ensureCaptainBranchesLoaded(st, cs, cs.NewHostID, activeProject.RootPath)
		if hasFetchedBranches && fetchedBranches.Current != "" {
			if branchLabel == "" || (len(fetchedBranches.Branches) > 0 && !slices.Contains(fetchedBranches.Branches, branchLabel) && branchLabel != fetchedBranches.Current) {
				branchLabel = fetchedBranches.Current
				cs.NewBranch = fetchedBranches.Current
			}
		}
		if branchLabel == "" {
			branchLabel = nonEmpty(activeProject.DefaultBranch, "main")
		}
	}

	open := true
	ui.DialogBase(c.Key("captain-modal"), &open, func(backdrop, panel ui.Element) {
		backdrop.Background(ui.RGBA(0, 0, 0, 0.48)).Center().Padding(24)
		panel.
			Width(560).
			MaxHeight(720).
			Radius(novaRadiusPanel).
			Background(tk.Card).
			Border(0.5, tk.Border2).
			Shadow(0, 16, 40, 0, ui.RGBA(0, 0, 0, 0.24)).
			Padding(20).
			Gap(14).
			Clip()

		// Header: New Captain + built-in orchestration subtitle
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Shrink(0).Children(func() {
			ui.Column(c).Gap(3).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(7).Children(func() {
					if svg := theme.GlitchedSVG("sparkles"); svg != nil {
						ui.Icon(c, svg).Size(16, 16).TextColor(pal.Accent)
					} else {
						theme.IconFilled(c, "sparkles", 15, pal.Accent)
					}
					ui.Text(c, "New Captain").FontSize(16).FontWeight(600).TextColor(pal.Text)
				})
				ui.Text(c, "Uses built-in Captain orchestration prompts automatically.").
					FontSize(12).
					TextColor(tk.Muted1)
			})
			theme.IconButton(c.Key("cap-mod-close"), "xmark", "Close New Captain", false).
				OnClick(func() {
					cs.ModalOpen = false
					cs.ModalInitialized = false
				})
		})

		hairlineH(c, tk)

		// Scrollable form body so smaller viewports never clip controls
		ui.Scroll(c.Key("cap-mod-scroll")).TrackScroll(&cs.ModalScroll).Grow(1).FillWidth().Children(func() {
			ui.Column(c).FillWidth().Gap(14).Children(func() {
				// 1. Where it runs (Host)
				ui.Column(c.Key("cap-mod-host-sec")).FillWidth().Gap(6).Children(func() {
					ui.Text(c, "Where it runs").FontSize(12).FontWeight(500).TextColor(pal.TextSecondary)
					hostLabel := captainHostDisplayLabel(st, cs.NewHostID)
					hostIcon := "laptopcomputer"
					if h, ok := st.HostByID(cs.NewHostID); ok && h.Kind == protocol.HostKindSandbox {
						hostIcon = "cloud"
					} else if st.IsRemoteHub() && !st.IsRemoteHost(cs.NewHostID) {
						hostIcon = "server.rack"
					}
					hostBtn := captainSelectorButton(c.Key("cap-new-host"), hostIcon, hostLabel, "Where it runs: "+hostLabel)
					hostBtn.PopoverMenuButton(func(m *ui.Menu) {
						localLabel := "This machine"
						localSub := st.HostDisplayName("")
						if st.IsRemoteHub() {
							localLabel = st.ActiveHubLabel()
							localSub = "Active VPS hub"
						}
						if m.Item(localLabel).Subtitle(localSub).Radio(!st.IsRemoteHost(cs.NewHostID)).Chosen() {
							selectCaptainHost(st, cs, "")
						}

						var machines []protocol.Host
						var sandboxes []protocol.Host
						for _, h := range st.Hosts {
							if h.IsLocal || h.Kind == protocol.HostKindLocal {
								continue
							}
							if h.Kind == protocol.HostKindSandbox {
								sandboxes = append(sandboxes, h)
							} else {
								machines = append(machines, h)
							}
						}
						if len(machines) > 0 {
							m.Separator()
							m.Item("Remote machines").Disabled(true)
							for _, h := range machines {
								host := h
								name := nonEmpty(host.Name, host.ID)
								if m.Item(name).Subtitle(captainHostSubtitle(host)).Radio(cs.NewHostID == host.ID).Chosen() {
									selectCaptainHost(st, cs, host.ID)
								}
							}
						}
						if len(sandboxes) > 0 {
							m.Separator()
							m.Item("Sandboxes").Disabled(true)
							for _, h := range sandboxes {
								host := h
								name := nonEmpty(host.Name, host.ID)
								if m.Item(name).Subtitle(captainHostSubtitle(host)).Radio(cs.NewHostID == host.ID).Chosen() {
									selectCaptainHost(st, cs, host.ID)
								}
							}
						}
					}, ui.PopoverMenuButtonOptions{At: ui.AnchorBottomStart, Self: ui.AnchorTopStart})
				})

				// 2. Project & Workspace (Project, Run on, Base branch)
				ui.Column(c.Key("cap-mod-proj-sec")).FillWidth().Gap(6).Children(func() {
					ui.Text(c, "Project & Workspace").FontSize(12).FontWeight(500).TextColor(pal.TextSecondary)
					ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
						projLabel := "No project (Scratch)"
						if hasProject {
							projLabel = activeProject.Name
						}
						projBtn := captainSelectorButton(c.Key("cap-new-project"), "folder", projLabel, "Project: "+projLabel).Grow(1)
						projBtn.PopoverMenuButton(func(m *ui.Menu) {
							if m.Item("No project (Scratch)").Radio(cs.NewProjectID == "").Chosen() {
								cs.NewProjectID = ""
								cs.NewWorktreeMode = "scratch"
								cs.NewBranch = ""
							}
							if len(hostProjects) > 0 {
								m.Separator()
							}
							for _, pr := range hostProjects {
								proj := pr
								if m.Item(proj.Name).Subtitle(proj.RootPath).Radio(cs.NewProjectID == proj.ID).Chosen() {
									cs.NewProjectID = proj.ID
									cs.NewBranch = nonEmpty(proj.DefaultBranch, "main")
									if cs.NewWorktreeMode == "" || cs.NewWorktreeMode == "scratch" {
										cs.NewWorktreeMode = "worktree"
									}
								}
							}
						}, ui.PopoverMenuButtonOptions{At: ui.AnchorBottomStart, Self: ui.AnchorTopStart})

						if hasProject {
							branches := collectCaptainBranches(activeProject, branchLabel, fetchedBranches, hasFetchedBranches)
							brBtn := captainSelectorButton(c.Key("cap-new-branch"), "arrow.triangle.pull", branchLabel, "Base branch: "+branchLabel)
							brBtn.PopoverMenuButton(func(m *ui.Menu) {
								for _, br := range branches {
									b := br
									if m.Item(b).Radio(branchLabel == b).Chosen() {
										cs.NewBranch = b
									}
								}
							}, ui.PopoverMenuButtonOptions{At: ui.AnchorBottomEnd, Self: ui.AnchorTopEnd})
						}
					})

					// Run on mode pills
					ui.Row(c.Key("cap-new-runon-row")).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
						ui.Text(c, "Run on").FontSize(11.5).TextColor(tk.Muted1).Shrink(0)
						if !hasProject {
							theme.Badge(c, "Scratch", pal.TextSecondary, tk.Secondary)
						} else {
							renderCaptainChoicePill(c, "cap-runon-worktree", "Local Worktree", cs.NewWorktreeMode == "worktree", func() {
								cs.NewWorktreeMode = "worktree"
							})
							renderCaptainChoicePill(c, "cap-runon-checkout", "Current Checkout", cs.NewWorktreeMode == "checkout", func() {
								cs.NewWorktreeMode = "checkout"
							})
						}
					})
				})

				// 3. Model (grouped by lab with real SVG ProviderTile + LabName)
				ui.Column(c.Key("cap-mod-model-sec")).FillWidth().Gap(6).Children(func() {
					ui.Text(c, "Model").FontSize(12).FontWeight(500).TextColor(pal.TextSecondary)
					if len(groups) == 0 {
						ui.Box(c).FillWidth().Padding(10, 12).Radius(novaRadiusControl).Background(tk.Section).Border(0.5, tk.Border1).Children(func() {
							ui.Text(c, "No discovered models for this host yet — default provider will be used.").FontSize(12).TextColor(tk.Muted1)
						})
					} else {
						ui.Column(c.Key("cap-mod-model-groups")).
							FillWidth().
							Padding(8, 10).
							Radius(novaRadiusControl).
							Background(tk.Section).
							Border(0.5, tk.Border1).
							Gap(8).
							Children(func() {
								for _, grp := range groups {
									g := grp
									labName := theme.LabName(g.ProviderID)
									if labName == "" {
										labName = nonEmpty(g.ProviderName, g.ProviderID)
									}
									ui.Column(c.Key("cap-lab-"+g.ProviderID)).FillWidth().Gap(4).Children(func() {
										ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
											theme.ProviderTile(c, g.ProviderID, 18)
											ui.Text(c, labName).FontSize(12).FontWeight(600).TextColor(pal.TextSecondary).SingleLine()
										})
										ui.Row(c).FillWidth().Wrap().Gap(6).Children(func() {
											if len(g.Models) == 0 {
												selected := cs.NewProviderID == g.ProviderID && cs.NewModelID == ""
												renderCaptainModelChip(c, "cap-m-"+g.ProviderID+"-default", labName+" Default", selected, func() {
													cs.NewProviderID = g.ProviderID
													cs.NewModelID = ""
													cs.NewSpeed = protocol.ModelSpeedStandard
												})
												return
											}
											for _, m := range g.Models {
												mod := m
												modLabel := nonEmpty(mod.Name, mod.ID)
												selected := cs.NewModelID == mod.ID && (cs.NewProviderID == "" || cs.NewProviderID == g.ProviderID)
												renderCaptainModelChip(c, "cap-m-"+g.ProviderID+"-"+mod.ID, modLabel, selected, func() {
													cs.NewProviderID = g.ProviderID
													cs.NewModelID = mod.ID
													nextSpeeds := captainSupportedSpeeds(groups, g.ProviderID, mod.ID)
													if cs.NewSpeed != protocol.ModelSpeedStandard && !slices.Contains(nextSpeeds, cs.NewSpeed) {
														cs.NewSpeed = protocol.ModelSpeedStandard
													}
												})
											}
										})
									})
								}
							})
					}
				})

				// 4. Effort & conditional Speed
				ui.Row(c.Key("cap-mod-effort-speed")).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Wrap().Gap(10).Children(func() {
					ui.Column(c).Gap(6).Children(func() {
						ui.Text(c, "Effort").FontSize(12).FontWeight(500).TextColor(pal.TextSecondary)
						ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
							efforts := []struct {
								val   protocol.ReasoningEffort
								label string
							}{
								{protocol.EffortLow, "Low"},
								{protocol.EffortMedium, "Medium"},
								{protocol.EffortHigh, "High"},
								{protocol.EffortMax, "Max"},
							}
							for _, ef := range efforts {
								item := ef
								renderCaptainChoicePill(c, "cap-eff-"+string(item.val), item.label, cs.NewEffort == item.val, func() {
									cs.NewEffort = item.val
								})
							}
						})
					})

					if len(speeds) > 0 {
						ui.Column(c.Key("cap-mod-speed-sec")).Gap(6).Children(func() {
							ui.Text(c, "Speed").FontSize(12).FontWeight(500).TextColor(pal.TextSecondary)
							ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
								if slices.Contains(speeds, protocol.ModelSpeedFast) {
									renderCaptainSpeedToggle(c, "cap-spd-fast", "Fast", protocol.ModelSpeedFast, cs.NewSpeed == protocol.ModelSpeedFast, func() {
										if cs.NewSpeed == protocol.ModelSpeedFast {
											cs.NewSpeed = protocol.ModelSpeedStandard
										} else {
											cs.NewSpeed = protocol.ModelSpeedFast
										}
									})
								}
								if slices.Contains(speeds, protocol.ModelSpeedUltrafast) {
									renderCaptainSpeedToggle(c, "cap-spd-ultrafast", "Superfast", protocol.ModelSpeedUltrafast, cs.NewSpeed == protocol.ModelSpeedUltrafast, func() {
										if cs.NewSpeed == protocol.ModelSpeedUltrafast {
											cs.NewSpeed = protocol.ModelSpeedStandard
										} else {
											cs.NewSpeed = protocol.ModelSpeedUltrafast
										}
									})
								}
							})
						})
					}
				})

				// 5. Access (strictly 3 Glitched levels — NO "Plan only")
				ui.Column(c.Key("cap-mod-access-sec")).FillWidth().Gap(6).Children(func() {
					ui.Text(c, "Access").FontSize(12).FontWeight(500).TextColor(pal.TextSecondary)
					ui.Row(c).FillWidth().Gap(6).Children(func() {
						accessOpts := []struct {
							mode protocol.PermissionMode
							name string
							icon string
						}{
							{protocol.PermissionSupervised, "Ask for approval", "hand"},
							{protocol.PermissionAutoEdit, "Approve for me", "shield-check"},
							{protocol.PermissionFullAccess, "Full access", "shield-warning"},
						}
						for _, opt := range accessOpts {
							o := opt
							renderCaptainAccessButton(c, pal, tk, "cap-acc-"+string(o.mode), o.mode, o.name, o.icon, cs.NewPermissionMode == o.mode, func() {
								cs.NewPermissionMode = o.mode
							})
						}
					})
				})

				// 6. Optional Name
				ui.Column(c.Key("cap-mod-name-sec")).FillWidth().Gap(6).Children(func() {
					ui.Text(c, "Name").FontSize(12).FontWeight(500).TextColor(pal.TextSecondary)
					ui.TextInput(c.Key("cap-new-title"), &cs.NewTitle).
						FillWidth().
						Height(32).
						Padding(0, 10).
						Placeholder("Optional name (defaults to project name)").
						Label("Captain name")
				})
			})
		})

		hairlineH(c, tk)

		// Footer: Cancel + Launch Captain (always enabled even when Name is empty)
		ui.Row(c).FillWidth().Justify(ui.End).AlignItems(ui.Center).Gap(8).Shrink(0).Children(func() {
			ui.Button(c.Key("cap-mod-cancel"), "Cancel").OnClick(func() {
				cs.ModalOpen = false
				cs.ModalInitialized = false
			})
			launchLbl := "Launch Captain"
			if cs.Launching {
				launchLbl = "Launching…"
			}
			launchBtn := primaryActionButton(c, "cap-mod-submit", "sparkles", launchLbl, func() {
				if cs.Launching {
					return
				}
				submitNewCaptain(st, cs)
			})
			if cs.Launching {
				launchBtn.Disabled(true)
			}
		})
	})
	if !open {
		cs.ModalOpen = false
		cs.ModalInitialized = false
	}
}

func submitNewCaptain(st *state.AppState, cs *captainsPageState) {
	if st == nil || st.Backend == nil {
		return
	}
	title := strings.TrimSpace(cs.NewTitle)
	projID := strings.TrimSpace(cs.NewProjectID)
	wtMode := strings.TrimSpace(cs.NewWorktreeMode)
	branch := strings.TrimSpace(cs.NewBranch)
	if projID == "" {
		wtMode = "scratch"
		branch = ""
	} else if wtMode == "" || wtMode == "scratch" {
		wtMode = "worktree"
	}

	params := protocol.CaptainCreateParams{
		Title:          title,
		HostID:         strings.TrimSpace(cs.NewHostID),
		ProjectID:      projID,
		WorktreeMode:   wtMode,
		Branch:         branch,
		ProviderID:     strings.TrimSpace(cs.NewProviderID),
		ModelID:        strings.TrimSpace(cs.NewModelID),
		Effort:         normalizeCaptainEffort(cs.NewEffort),
		Speed:          cs.NewSpeed,
		PermissionMode: normalizeCaptainPermission(cs.NewPermissionMode),
		AutoStart:      true,
	}

	cs.Launching = true
	var created protocol.Thread
	runRPC(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodCaptainCreate, params, &created)
	}, func(err error) {
		cs.Launching = false
		if err != nil {
			st.PushToast(state.ToastError, "Launch captain failed", err.Error())
			return
		}
		if created.ID == "" {
			st.PushToast(state.ToastError, "Launch captain failed", "daemon returned empty captain ID")
			return
		}
		created.Kind = protocol.ThreadKindCaptain
		if created.Title == "" {
			if title != "" {
				created.Title = title
			} else if projID != "" {
				created.Title = projectName(st, projID) + " Captain"
			} else {
				created.Title = "Captain"
			}
		}
		if created.HostID == "" && params.HostID != "" {
			created.HostID = params.HostID
		}
		if created.ProjectID == "" {
			created.ProjectID = params.ProjectID
		}
		if created.ProviderID == "" {
			created.ProviderID = params.ProviderID
		}
		if created.ModelID == "" {
			created.ModelID = params.ModelID
		}
		if created.Effort == "" {
			created.Effort = params.Effort
		}
		if created.Speed == "" {
			created.Speed = params.Speed
		}
		if created.PermissionMode == "" {
			created.PermissionMode = params.PermissionMode
		}
		st.UpsertThread(created)
		cs.SelectedCaptainID = created.ID
		cs.ModalOpen = false
		cs.ModalInitialized = false
		st.Navigate(state.Route{Kind: state.RouteThread, ID: created.ID})
		st.PushToast(state.ToastSuccess, "Captain launched", created.Title)
	})
}

func captainSelectorButton(c *ui.Context, iconName, text, label string) ui.Element {
	pal := theme.Current(c)
	tk := novaStyle(pal)
	btn := ui.ButtonBase(c).
		Height(32).
		Padding(0, 10).
		Radius(novaRadiusControl).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(8).
		Background(tk.Section).
		Border(0.5, tk.Border2).
		Cursor(ui.CursorPointer).
		Label(label)
	if btn.Hovered() {
		btn.Background(tk.CardHover)
	}
	btn.Children(func() {
		ui.Row(c).AlignItems(ui.Center).Gap(7).Grow(1).Shrink(1).MinWidth(0).Children(func() {
			if iconName != "" {
				theme.Icon(c, iconName, 13, tk.Muted1)
			}
			ui.Text(c, text).FontSize(12.5).FontWeight(500).TextColor(pal.Text).SingleLine()
		})
		theme.Icon(c, "chevron.down", 10, tk.Muted2)
	})
	return btn
}

func renderCaptainChoicePill(c *ui.Context, key, label string, active bool, onClick func()) {
	pal := theme.Current(c)
	tk := novaStyle(pal)
	btn := ui.ButtonBase(c.Key(key)).
		Height(28).
		Padding(0, 10).
		Radius(novaRadiusControl).
		AlignItems(ui.Center).
		Cursor(ui.CursorPointer).
		Label(label)
	fg := tk.Muted1
	if active {
		btn.Background(pal.AccentSoft).Border(0.5, pal.Accent.Alpha(0.55))
		fg = tk.PrimaryInk
	} else {
		btn.Background(tk.Section).Border(0.5, tk.Border1)
		if btn.Hovered() {
			btn.Background(tk.CardHover)
			fg = pal.Text
		}
	}
	if onClick != nil {
		btn.OnClick(onClick)
	}
	btn.Children(func() {
		ui.Text(c, label).FontSize(12).FontWeight(500).TextColor(fg).SingleLine()
	})
}

func renderCaptainModelChip(c *ui.Context, key, label string, selected bool, onClick func()) {
	pal := theme.Current(c)
	tk := novaStyle(pal)
	btn := ui.ButtonBase(c.Key(key)).
		Height(28).
		Padding(0, 10).
		Gap(5).
		Radius(novaRadiusControl).
		AlignItems(ui.Center).
		Cursor(ui.CursorPointer).
		Label(label)
	fg := pal.Text
	if selected {
		btn.Background(pal.AccentSoft).Border(0.5, pal.Accent.Alpha(0.6))
		fg = tk.PrimaryInk
	} else {
		btn.Background(tk.Card).Border(0.5, tk.Border1)
		if btn.Hovered() {
			btn.Background(tk.CardHover)
		}
	}
	if onClick != nil {
		btn.OnClick(onClick)
	}
	btn.Children(func() {
		ui.Text(c, label).FontSize(12).FontWeight(500).TextColor(fg).SingleLine()
		if selected {
			theme.Icon(c, "checkmark", 11, pal.Accent)
		}
	})
}

func renderCaptainSpeedToggle(c *ui.Context, key, label string, speed protocol.ModelSpeed, active bool, onClick func()) {
	pal := theme.Current(c)
	tk := novaStyle(pal)
	accent := theme.ElectricBlue
	if speed == protocol.ModelSpeedUltrafast {
		accent = theme.UltrafastColor
	}
	btn := ui.ButtonBase(c.Key(key)).
		Height(28).
		Padding(0, 10).
		Gap(4).
		Radius(novaRadiusControl).
		AlignItems(ui.Center).
		Role(ui.RoleSwitch).
		Checked(active).
		Cursor(ui.CursorPointer).
		Label(label)
	fg := tk.Muted1
	iconCol := tk.Muted1
	if active {
		btn.Background(accent.Alpha(0.16)).Border(0.5, accent.Alpha(0.55))
		fg = accent
		iconCol = accent
		if !pal.Dark && speed == protocol.ModelSpeedFast {
			fg = ui.Hex("#0284c7")
		} else if !pal.Dark && speed == protocol.ModelSpeedUltrafast {
			fg = theme.UltraCool
		}
	} else {
		btn.Background(tk.Section).Border(0.5, tk.Border1)
		if btn.Hovered() {
			btn.Background(tk.CardHover)
			fg = pal.Text
			iconCol = pal.Text
		}
	}
	if onClick != nil {
		btn.OnClick(onClick)
	}
	btn.Children(func() {
		ui.Icon(c, theme.ZapSVG(active)).Size(12, 12).TextColor(iconCol)
		ui.Text(c, label).FontSize(12).FontWeight(500).TextColor(fg).SingleLine()
	})
}

func renderCaptainAccessButton(
	c *ui.Context,
	pal theme.Palette,
	tk novaTokens,
	key string,
	mode protocol.PermissionMode,
	label, iconName string,
	active bool,
	onClick func(),
) {
	col := pal.Blue
	switch mode {
	case protocol.PermissionAutoEdit:
		col = pal.Green
	case protocol.PermissionFullAccess:
		col = pal.Danger
	}

	btn := ui.ButtonBase(c.Key(key)).
		Grow(1).
		Basis(0).
		Height(32).
		Padding(0, 8).
		Gap(6).
		Radius(novaRadiusControl).
		AlignItems(ui.Center).
		Justify(ui.Center).
		Cursor(ui.CursorPointer).
		Label(label)

	fg := pal.TextSecondary
	iconCol := tk.Muted1
	if active {
		if mode == protocol.PermissionFullAccess {
			btn.Background(pal.DangerSoft).Border(0.5, pal.Danger.Alpha(0.55))
			fg = pal.Danger
			iconCol = pal.Danger
		} else {
			btn.Background(col.Alpha(0.14)).Border(0.5, col.Alpha(0.5))
			fg = col
			iconCol = col
		}
	} else {
		btn.Background(tk.Section).Border(0.5, tk.Border1)
		if btn.Hovered() {
			btn.Background(tk.CardHover)
			fg = pal.Text
			iconCol = col
		}
	}
	if onClick != nil {
		btn.OnClick(onClick)
	}
	btn.Children(func() {
		if svg := theme.GlitchedSVG(iconName); svg != nil {
			ui.Icon(c, svg).Size(13, 13).TextColor(iconCol)
		}
		ui.Text(c, label).FontSize(12).FontWeight(500).TextColor(fg).SingleLine()
	})
}

func captainHostDisplayLabel(st *state.AppState, hostID string) string {
	if !st.IsRemoteHost(hostID) {
		if st.IsRemoteHub() {
			return st.ActiveHubLabel()
		}
		return "This machine"
	}
	return st.HostDisplayName(hostID)
}

func captainHostSubtitle(h protocol.Host) string {
	parts := make([]string, 0, 3)
	if h.Sandbox != nil && h.Sandbox.ProviderID != "" {
		parts = append(parts, state.SandboxProviderShortName(h.Sandbox.ProviderID))
	}
	if h.Status != "" {
		parts = append(parts, string(h.Status))
	}
	if h.Platform != "" || h.Arch != "" {
		parts = append(parts, strings.Trim(h.Platform+"/"+h.Arch, "/"))
	}
	return strings.Join(parts, " · ")
}

func captainProviderGroupsForHost(st *state.AppState, hostID string) []captainProviderGroup {
	if st == nil {
		return nil
	}
	provs := st.ProvidersForHost(hostID)
	models := st.ModelsForHost(hostID)

	byProv := make(map[string]*captainProviderGroup, len(provs))
	order := make([]string, 0, len(provs))
	for _, pr := range provs {
		if pr.ID == "" {
			continue
		}
		g := &captainProviderGroup{
			ProviderID:   pr.ID,
			ProviderName: nonEmpty(pr.Name, pr.ID),
			DefaultModel: pr.DefaultModel,
		}
		byProv[pr.ID] = g
		order = append(order, pr.ID)
	}
	for _, m := range models {
		if m.ID == "" {
			continue
		}
		pid := m.ProviderID
		if pid == "" {
			continue
		}
		g, ok := byProv[pid]
		if !ok {
			g = &captainProviderGroup{
				ProviderID:   pid,
				ProviderName: theme.LabName(pid),
			}
			byProv[pid] = g
			order = append(order, pid)
		}
		if !slices.ContainsFunc(g.Models, func(existing protocol.ModelInfo) bool { return existing.ID == m.ID }) {
			g.Models = append(g.Models, m)
		}
	}
	out := make([]captainProviderGroup, 0, len(order))
	for _, pid := range order {
		out = append(out, *byProv[pid])
	}
	return out
}

func captainModelExistsInGroups(groups []captainProviderGroup, providerID, modelID string) bool {
	if strings.TrimSpace(modelID) == "" {
		return false
	}
	for _, g := range groups {
		if providerID != "" && g.ProviderID != providerID {
			continue
		}
		for _, m := range g.Models {
			if m.ID == modelID {
				return true
			}
		}
	}
	return false
}

func captainProviderForModel(groups []captainProviderGroup, modelID string) string {
	for _, g := range groups {
		for _, m := range g.Models {
			if m.ID == modelID {
				return g.ProviderID
			}
		}
	}
	return ""
}

func pickDefaultCaptainModel(groups []captainProviderGroup, preferProv string) (string, string, bool) {
	if preferProv != "" {
		for _, g := range groups {
			if g.ProviderID == preferProv {
				if g.DefaultModel != "" {
					return g.ProviderID, g.DefaultModel, true
				}
				if len(g.Models) > 0 {
					return g.ProviderID, g.Models[0].ID, true
				}
				return g.ProviderID, "", true
			}
		}
	}
	for _, g := range groups {
		if g.DefaultModel != "" {
			return g.ProviderID, g.DefaultModel, true
		}
		if len(g.Models) > 0 {
			return g.ProviderID, g.Models[0].ID, true
		}
	}
	if len(groups) > 0 {
		return groups[0].ProviderID, "", true
	}
	return "", "", false
}

func captainSupportedSpeeds(groups []captainProviderGroup, providerID, modelID string) []protocol.ModelSpeed {
	trimmedModel := strings.TrimSpace(modelID)
	if trimmedModel == "" {
		return nil
	}
	filter := func(raw []protocol.ModelSpeed) []protocol.ModelSpeed {
		var out []protocol.ModelSpeed
		for _, sp := range raw {
			if (sp == protocol.ModelSpeedFast || sp == protocol.ModelSpeedUltrafast) && !slices.Contains(out, sp) {
				out = append(out, sp)
			}
		}
		return out
	}
	for _, g := range groups {
		if providerID != "" && g.ProviderID != providerID {
			continue
		}
		for _, m := range g.Models {
			if m.ID == trimmedModel {
				return filter(m.Speeds)
			}
		}
	}
	for _, g := range groups {
		for _, m := range g.Models {
			if m.ID == trimmedModel {
				return filter(m.Speeds)
			}
		}
	}
	return nil
}

func captainModelDisplayName(st *state.AppState, hostID, providerID, modelID string) string {
	if st != nil {
		for _, m := range st.ModelsForHost(hostID) {
			if m.ID == modelID && (providerID == "" || m.ProviderID == providerID) && strings.TrimSpace(m.Name) != "" {
				return m.Name
			}
		}
	}
	return modelID
}

func normalizeCaptainEffort(e protocol.ReasoningEffort) protocol.ReasoningEffort {
	switch e {
	case protocol.EffortLow, protocol.EffortMedium, protocol.EffortHigh, protocol.EffortMax:
		return e
	default:
		return protocol.EffortMedium
	}
}

func normalizeCaptainPermission(mode protocol.PermissionMode) protocol.PermissionMode {
	switch mode {
	case protocol.PermissionAutoEdit, protocol.PermissionFullAccess:
		return mode
	default:
		return protocol.PermissionSupervised
	}
}

func ensureCaptainBranchesLoaded(st *state.AppState, cs *captainsPageState, hostID, repoPath string) (protocol.GitBranchesResult, bool) {
	repoPath = strings.TrimSpace(repoPath)
	if st == nil || st.Backend == nil || repoPath == "" {
		return protocol.GitBranchesResult{}, false
	}
	cacheKey := strings.TrimSpace(hostID) + "|" + repoPath
	if res, ok := cs.BranchCache[cacheKey]; ok {
		return res, true
	}
	if !cs.BranchRequested[cacheKey] {
		cs.BranchRequested[cacheKey] = true
		var res protocol.GitBranchesResult
		runRPC(st, func(ctx context.Context) error {
			return st.Backend.Call(ctx, protocol.MethodGitBranches, protocol.GitStatusParams{
				HostID:       strings.TrimSpace(hostID),
				WorktreePath: repoPath,
			}, &res)
		}, func(err error) {
			if err == nil && (res.Current != "" || len(res.Branches) > 0) {
				cs.BranchCache[cacheKey] = res
			}
		})
	}
	return protocol.GitBranchesResult{}, false
}

func collectCaptainBranches(proj *protocol.Project, current string, fetched protocol.GitBranchesResult, hasFetched bool) []string {
	out := make([]string, 0, len(fetched.Branches)+2)
	add := func(b string) {
		b = strings.TrimSpace(b)
		if b != "" && !slices.Contains(out, b) {
			out = append(out, b)
		}
	}
	if hasFetched && (len(fetched.Branches) > 0 || fetched.Current != "") {
		add(current)
		add(fetched.Current)
		for _, b := range fetched.Branches {
			add(b)
		}
		return out
	}
	add(current)
	if proj != nil {
		add(proj.DefaultBranch)
		for _, r := range proj.Repos {
			add(r.BaseBranch)
		}
	}
	if len(out) == 0 {
		add("main")
	}
	return out
}

func crewForCaptain(st *state.AppState, captainID string) []protocol.Thread {
	out := make([]protocol.Thread, 0)
	for _, th := range st.Threads {
		if th.CaptainID == captainID && th.ID != captainID && !th.Archived {
			out = append(out, th)
		}
	}
	return out
}

func demoteCaptain(st *state.AppState, cs *captainsPageState, captainID string) {
	st.Captains = slices.DeleteFunc(st.Captains, func(t protocol.Thread) bool { return t.ID == captainID })
	if th, ok := st.FindThread(captainID); ok {
		th.Kind = protocol.ThreadKindThread
		th.CaptainMeta = nil
	}
	cs.SelectedCaptainID = ""
	runRPC(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodCaptainDemote, protocol.IDParams{ID: captainID}, nil)
	}, nil)
	st.PushToast(state.ToastInfo, "Captain demoted", "Converted back to a standard thread")
}
