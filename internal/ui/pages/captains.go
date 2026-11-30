package pages

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type captainsPageState struct {
	Search            string
	SelectedCaptainID string
	DetailTab         int // 0=Crew, 1=Captain Issues

	// Create / Promote Captain modal
	ModalOpen         bool
	ModalMode         int // 0=Create New, 1=Promote Thread
	NewTitle          string
	NewAlias          string
	NewDesc           string
	NewEmoji          string
	PromoteThreadID   string

	// Quick add crew thread
	NewCrewTitle string

	ListScroll   ui.ScrollState
	DetailScroll ui.ScrollState
	SearchHandle ui.Handle
}

func newCaptainsPageState() captainsPageState {
	return captainsPageState{
		NewEmoji: "🧭",
	}
}

// RenderCaptains renders Nova's Captains & Crew management view with roster
// cards, Create/Promote modal, Crew management, Drive shortcuts, and Captain
// Issues tab.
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
					Placeholder("Search captains by name, alias, role...").
					Width(250).
					Height(28)
				theme.Badge(c, fmt.Sprintf("%d captains", len(st.Captains)), tk.Muted1, tk.Secondary)
			})

			ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
				subtleActionButton(c, "cap-promote-btn", "sparkles", "Promote Thread", false, func() {
					cs.ModalMode = 1
					cs.ModalOpen = true
				})
				primaryActionButton(c, "cap-create-btn", "plus", "New Captain", func() {
					cs.ModalMode = 0
					cs.NewTitle = ""
					cs.NewAlias = ""
					cs.NewDesc = ""
					cs.NewEmoji = "🧭"
					cs.ModalOpen = true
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
			if matchesQuery(cs.Search, capThread.Title, alias, desc) {
				filtered = append(filtered, capThread)
			}
		}

		if cs.SelectedCaptainID == "" && len(filtered) > 0 {
			cs.SelectedCaptainID = filtered[0].ID
		}

		if len(st.Captains) == 0 {
			theme.EmptyState(c, "sparkles", "No Captains yet", "Create a persistent Captain persona to coordinate crew threads, Drive files, and scoped issues.", func() {
				primaryActionButton(c, "cap-empty-create", "plus", "Create Captain", func() {
					cs.ModalMode = 0
					cs.ModalOpen = true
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
					// Avatar badge (emoji or SF Symbol)
					ui.Row(c).Size(34, 34).Center().Radius(8).Background(pal.AccentSoft).Border(0.5, pal.Accent.Alpha(0.25)).Shrink(0).Children(func() {
						if meta.AvatarEmoji != "" {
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
				if meta.AvatarEmoji != "" {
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
			ui.TextInput(c.Key("cap-new-crew-title"), &cs.NewCrewTitle).Grow(1).Height(30).Placeholder("Assign a new crew thread title...")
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
						subtleActionButton(c, "crew-promote-"+mid, "sparkles", "Promote", false, func() {
							promoteThreadToCaptain(st, cs, mid, m.Title, "", "Ship crew promoted to Captain", "⭐")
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

func renderCaptainModal(c *ui.Context, st *state.AppState, cs *captainsPageState) {
	pal := theme.Current(c)
	tk := novaStyle(pal)
	open := true
	ui.DialogBase(c.Key("captain-modal"), &open, func(backdrop, panel ui.Element) {
		backdrop.Background(ui.RGBA(0, 0, 0, 0.45)).Center().Padding(24)
		panel.Width(480).Radius(novaRadiusPanel).Background(tk.Card).Border(0.5, tk.Border2).Shadow(0, 12, 32, 0, ui.RGBA(0, 0, 0, 0.16)).Padding(20).Gap(12)

		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			ui.Text(c, "Captain Setup").FontSize(15).Bold().TextColor(pal.Text)
			ui.Segmented(c.Key("cap-modal-mode"), &cs.ModalMode, "Create New", "Promote Thread").Label("Captain modal mode")
		})

		if cs.ModalMode == 1 {
			ui.Text(c, "Select an existing thread to promote into a Captain:").FontSize(12).TextColor(pal.TextMuted)
			renderThreadFilterMenu(c, "cap-prom-pick", "Thread", cs.PromoteThreadID, func(m *ui.Menu) {
				for _, th := range st.Threads {
					if th.Kind == protocol.ThreadKindCaptain || th.Archived {
						continue
					}
					id := th.ID
					if m.Item(nonEmpty(th.Title, id)).Radio(cs.PromoteThreadID == id).Chosen() {
						cs.PromoteThreadID = id
						if cs.NewTitle == "" {
							cs.NewTitle = th.Title
						}
					}
				}
			}, threadTitleOrID(st, cs.PromoteThreadID))
		} else {
			ui.TextInput(c.Key("cap-new-title"), &cs.NewTitle).FillWidth().Placeholder("Captain name (e.g. Release Captain)")
		}

		ui.Row(c).FillWidth().Gap(8).Children(func() {
			ui.TextInput(c.Key("cap-new-emoji"), &cs.NewEmoji).Width(64).Placeholder("🧭")
			ui.TextInput(c.Key("cap-new-alias"), &cs.NewAlias).Grow(1).Placeholder("Alias (e.g. release)")
		})
		ui.TextArea(c.Key("cap-new-desc"), &cs.NewDesc).FillWidth().Height(80).Placeholder("Role & responsibilities...")

		ui.Row(c).FillWidth().Justify(ui.End).Gap(8).Children(func() {
			ui.Button(c.Key("cap-mod-cancel"), "Cancel").OnClick(func() { cs.ModalOpen = false })
			primaryActionButton(c, "cap-mod-submit", "sparkles", "Confirm", func() {
				if cs.ModalMode == 1 {
					if cs.PromoteThreadID == "" {
						return
					}
					promoteThreadToCaptain(st, cs, cs.PromoteThreadID, cs.NewTitle, cs.NewAlias, cs.NewDesc, cs.NewEmoji)
					cs.ModalOpen = false
					return
				}
				title := strings.TrimSpace(cs.NewTitle)
				if title == "" {
					return
				}
				meta := protocol.CaptainMeta{
					Alias:       strings.TrimSpace(cs.NewAlias),
					Description: strings.TrimSpace(cs.NewDesc),
					AvatarEmoji: nonEmpty(cs.NewEmoji, "🧭"),
				}
				projID := ""
				if len(st.Projects) > 0 {
					projID = st.Projects[0].ID
				}
				var created protocol.Thread
				runRPC(st, func(ctx context.Context) error {
					return st.Backend.Call(ctx, protocol.MethodCaptainCreate, protocol.CaptainCreateParams{
						Title:     title,
						ProjectID: projID,
						Meta:      meta,
					}, &created)
				}, func(err error) {
					if err != nil {
						st.PushToast(state.ToastError, "Create captain failed", err.Error())
						return
					}
					if created.ID == "" {
						st.PushToast(state.ToastError, "Create captain failed", "daemon returned empty captain ID")
						return
					}
					created.Kind = protocol.ThreadKindCaptain
					if created.CaptainMeta == nil {
						m := meta
						created.CaptainMeta = &m
					}
					st.UpsertThread(created)
					cs.SelectedCaptainID = created.ID
					cs.ModalOpen = false
					st.PushToast(state.ToastSuccess, "Captain created", nonEmpty(created.Title, title))
				})
			})
		})
	})
	if !open {
		cs.ModalOpen = false
	}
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

func promoteThreadToCaptain(st *state.AppState, cs *captainsPageState, threadID, title, alias, desc, emoji string) {
	meta := protocol.CaptainMeta{
		Alias:       strings.TrimSpace(alias),
		Description: strings.TrimSpace(desc),
		AvatarEmoji: nonEmpty(emoji, "⭐"),
	}
	if th, ok := st.FindThread(threadID); ok {
		th.Kind = protocol.ThreadKindCaptain
		if strings.TrimSpace(title) != "" {
			th.Title = strings.TrimSpace(title)
		}
		th.CaptainMeta = &meta
		th.UpdatedAt = time.Now()
		st.UpsertThread(*th)
		cs.SelectedCaptainID = th.ID
	}
	runRPC(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodCaptainPromoteThread, protocol.CaptainPromoteThreadParams{
			ThreadID: threadID,
			Meta:     meta,
		}, nil)
	}, nil)
	st.PushToast(state.ToastSuccess, "Promoted to Captain", nonEmpty(title, threadID))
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

func threadTitleOrID(st *state.AppState, id string) string {
	if id == "" {
		return ""
	}
	if th, ok := st.FindThread(id); ok && th.Title != "" {
		return th.Title
	}
	return id
}
