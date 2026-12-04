package pages

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// dragIssueCard is the typed in-window drag payload when dragging a Kanban
// issue card across IssueState columns.
type dragIssueCard struct {
	IssueID string
}

type issuesPageState struct {
	ViewMode       int    // 0=List, 1=Board (Kanban)
	Search         string
	StateFilter    string
	PriorityFilter int // -1 = all, else IssuePriority
	LabelFilter    string

	SelectedIssueID string
	LastRouteID     string
	EditingDesc     bool
	DescDraft       string
	CommentDraft    string
	Comments        map[string][]protocol.IssueComment
	CommentsFetched map[string]bool
	CommentsLoading map[string]bool

	// Bulk selection in List view
	Selected map[string]bool

	// New Issue modal state
	NewModalOpen bool
	NewTitle     string
	NewDesc      string
	NewStateID   string
	NewPriority  int // 0..4
	NewAssignee  string

	// Relation add draft
	NewRelationTargetID string
	NewRelationKind     protocol.IssueRelationKind

	ListScroll   ui.ScrollState
	BoardScroll  ui.ScrollState
	DetailScroll ui.ScrollState
	SearchHandle ui.Handle
}

func newIssuesPageState() issuesPageState {
	return issuesPageState{
		ViewMode:        0,
		PriorityFilter:  -1,
		NewPriority:     int(protocol.IssuePriorityMedium),
		NewRelationKind: protocol.IssueRelationRelated,
		Comments:        make(map[string][]protocol.IssueComment),
		CommentsFetched: make(map[string]bool),
		CommentsLoading: make(map[string]bool),
		Selected:        make(map[string]bool),
	}
}

func ensureIssuesMaps(is *issuesPageState) {
	if is.Comments == nil {
		is.Comments = make(map[string][]protocol.IssueComment)
	}
	if is.CommentsFetched == nil {
		is.CommentsFetched = make(map[string]bool)
	}
	if is.CommentsLoading == nil {
		is.CommentsLoading = make(map[string]bool)
	}
	if is.Selected == nil {
		is.Selected = make(map[string]bool)
	}
	if is.NewRelationKind == "" {
		is.NewRelationKind = protocol.IssueRelationRelated
	}
}

func fetchIssueComments(st *state.AppState, is *issuesPageState, issueID string, refresh bool) {
	ensureIssuesMaps(is)
	if issueID == "" {
		return
	}
	if !refresh && (is.CommentsFetched[issueID] || is.CommentsLoading[issueID]) {
		return
	}
	is.CommentsLoading[issueID] = true
	var res protocol.IssueCommentsResult
	runRPC(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodIssueComments, protocol.IDParams{ID: issueID}, &res)
	}, func(err error) {
		is.CommentsLoading[issueID] = false
		is.CommentsFetched[issueID] = true
		if err != nil {
			return
		}
		is.Comments[issueID] = res.Comments
	})
}

const issueStatesLoadingText = "Loading workflow states…"

func activeIssueStates(st *state.AppState) []protocol.IssueState {
	if len(st.IssueStates) == 0 {
		return nil
	}
	out := slices.Clone(st.IssueStates)
	slices.SortFunc(out, func(a, b protocol.IssueState) int {
		return a.Position - b.Position
	})
	return out
}

func renderIssueStatesLoading(c *ui.Context) {
	ui.Row(c.Key("iss-states-loading")).FillWidth().Padding(14, 16).Children(func() {
		ui.Text(c, issueStatesLoadingText).FontSize(12).TextColor(novaStyle(theme.Current(c)).Muted2)
	})
}

func hasIssueState(states []protocol.IssueState, id string) bool {
	return slices.ContainsFunc(states, func(s protocol.IssueState) bool { return s.ID == id })
}

// defaultIssueStateID returns the daemon's default state, or "" before the
// states hydrate so issue.create lets the daemon choose.
func defaultIssueStateID(states []protocol.IssueState) string {
	if len(states) == 0 {
		return ""
	}
	for _, s := range states {
		if s.IsDefault {
			return s.ID
		}
	}
	return states[0].ID
}

// RenderIssues renders Nova's Linear-style local Issue tracker with List View,
// drag-and-drop Kanban Board View, New Issue modal, and slide-in Detail panel.
func (p *Pages) RenderIssues(c *ui.Context, st *state.AppState, route state.Route) ui.Element {
	p.ensureMarkdownLinks(c, st)
	pal := theme.Current(c)
	is := &p.Issues
	ensureIssuesMaps(is)
	if route.Kind == state.RouteIssueDetail && route.ID != "" {
		if is.LastRouteID != route.ID {
			is.LastRouteID = route.ID
			for _, iss := range st.Issues {
				if iss.ID == route.ID || iss.Code == route.ID {
					is.SelectedIssueID = iss.ID
					is.EditingDesc = false
					fetchIssueComments(st, is, iss.ID, false)
					break
				}
			}
		}
	} else {
		is.LastRouteID = ""
	}

	states := activeIssueStates(st)
	if !hasIssueState(states, is.NewStateID) {
		is.NewStateID = defaultIssueStateID(states)
	}
	if is.StateFilter != "" && !hasIssueState(states, is.StateFilter) {
		is.StateFilter = ""
	}

	root := pageShell(c, "page-issues")
	root.Children(func() {
		// Toolbar: List / Board switch, filters, New Issue button
		pageToolbar(c, "issues-toolbar", func() {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
				ui.Segmented(c.Key("issues-view-mode"), &is.ViewMode, "List", "Board").Label("Issues view mode")
				ui.TextInput(c.Key("issues-search"), &is.Search).
					Bind(&is.SearchHandle).
					Placeholder("Search issues (code, title, assignee)...").
					Width(230).
					Height(30).
					Padding(0, 10)

				// Priority filter popover
				renderThreadFilterMenu(c, "iss-flt-prio", "Priority", priorityFilterKey(is.PriorityFilter), func(m *ui.Menu) {
					if m.Item("All priorities").Radio(is.PriorityFilter == -1).Chosen() {
						is.PriorityFilter = -1
					}
					for _, pr := range []protocol.IssuePriority{
						protocol.IssuePriorityUrgent,
						protocol.IssuePriorityHigh,
						protocol.IssuePriorityMedium,
						protocol.IssuePriorityLow,
						protocol.IssuePriorityNone,
					} {
						pv := int(pr)
						if m.Item(issuePriorityLabel(pr)).Radio(is.PriorityFilter == pv).Chosen() {
							is.PriorityFilter = pv
						}
					}
				}, priorityFilterLabel(is.PriorityFilter))

				// State filter popover
				renderThreadFilterMenu(c, "iss-flt-state", "State", is.StateFilter, func(m *ui.Menu) {
					if m.Item("All states").Radio(is.StateFilter == "").Chosen() {
						is.StateFilter = ""
					}
					for _, s := range states {
						sid := s.ID
						if m.Item(s.Name).Radio(is.StateFilter == sid).Chosen() {
							is.StateFilter = sid
						}
					}
				}, stateNameByID(states, is.StateFilter))

				// Label filter popover
				renderThreadFilterMenu(c, "iss-flt-label", "Label", is.LabelFilter, func(m *ui.Menu) {
					if m.Item("All labels").Radio(is.LabelFilter == "").Chosen() {
						is.LabelFilter = ""
					}
					for _, lb := range st.IssueLabels {
						lid := lb.ID
						if m.Item(lb.Name).Radio(is.LabelFilter == lid).Chosen() {
							is.LabelFilter = lid
						}
					}
				}, labelNameByID(st.IssueLabels, is.LabelFilter))
			})

			primaryActionButton(c, "issues-new-btn", "plus", "New Issue", func() {
				is.NewModalOpen = true
			})
		})

		filtered := filterIssues(st.Issues, is)

		// Main body + optional slide-in detail panel
		ui.Row(c.Key("issues-body")).Grow(1).FillWidth().Clip().Children(func() {
			ui.Column(c.Key("issues-main")).Grow(1).FillHeight().Clip().Children(func() {
				if is.ViewMode == 1 {
					renderIssuesBoard(c, st, is, states, filtered)
				} else {
					renderIssuesList(c, st, is, states, filtered)
				}
			})

			if is.SelectedIssueID != "" {
				if idx := slices.IndexFunc(st.Issues, func(it protocol.Issue) bool { return it.ID == is.SelectedIssueID }); idx >= 0 {
					theme.VerticalDivider(c)
					p.renderIssueDetailPanel(c, st, &st.Issues[idx], states)
				} else {
					is.SelectedIssueID = ""
				}
			}
		})

		// New Issue Modal
		if is.NewModalOpen {
			renderNewIssueModal(c, st, is, states, pal)
		}
	})

	return root
}

func filterIssues(issues []protocol.Issue, is *issuesPageState) []protocol.Issue {
	out := make([]protocol.Issue, 0, len(issues))
	for _, iss := range issues {
		if iss.ArchivedAt != nil {
			continue
		}
		if is.StateFilter != "" && iss.StateID != is.StateFilter {
			continue
		}
		if is.PriorityFilter >= 0 && int(iss.Priority) != is.PriorityFilter {
			continue
		}
		if is.LabelFilter != "" && !slices.Contains(iss.LabelIDs, is.LabelFilter) {
			continue
		}
		if !matchesQuery(is.Search, iss.Code, iss.Title, iss.Description, iss.Assignee) {
			continue
		}
		out = append(out, iss)
	}
	return out
}

func selectedIssueIDs(visible []protocol.Issue, sel map[string]bool) []string {
	out := make([]string, 0)
	for _, iss := range visible {
		if sel[iss.ID] {
			out = append(out, iss.ID)
		}
	}
	return out
}

func renderIssuesBulkBar(c *ui.Context, st *state.AppState, is *issuesPageState, states []protocol.IssueState, ids []string) {
	pal := theme.Current(c)
	ui.Row(c.Key("issues-bulk-bar")).
		FillWidth().
		Padding(8, 16).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(8).
		Background(pal.AccentSoft).
		Shrink(0).
		Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
				theme.Badge(c, fmt.Sprintf("%d selected", len(ids)), pal.Accent, pal.Panel)
				subtleActionButton(c, "iss-bulk-clear", "xmark", "Clear", false, func() {
					clear(is.Selected)
				})
			})

			ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
				statusBtn := subtleActionButton(c, "iss-bulk-status", "circle.inset.filled", "Set Status", false, nil)
				statusBtn.PopoverMenuButton(func(m *ui.Menu) {
					for _, s := range states {
						sid := s.ID
						sname := s.Name
						if m.Item(sname).Chosen() {
							for _, id := range ids {
								moveIssueToState(st, id, sid, sname)
							}
							clear(is.Selected)
						}
					}
				}, ui.PopoverMenuButtonOptions{At: ui.AnchorBottomEnd, Self: ui.AnchorTopEnd})

				prioBtn := subtleActionButton(c, "iss-bulk-prio", "exclamationmark.triangle", "Set Priority", false, nil)
				prioBtn.PopoverMenuButton(func(m *ui.Menu) {
					for _, pr := range []protocol.IssuePriority{
						protocol.IssuePriorityUrgent,
						protocol.IssuePriorityHigh,
						protocol.IssuePriorityMedium,
						protocol.IssuePriorityLow,
						protocol.IssuePriorityNone,
					} {
						pv := pr
						if m.Item(issuePriorityLabel(pv)).Chosen() {
							for _, id := range ids {
								iid := id
								for i := range st.Issues {
									if st.Issues[i].ID == iid {
										st.Issues[i].Priority = pv
										st.Issues[i].UpdatedAt = time.Now()
										break
									}
								}
								runRPC(st, func(ctx context.Context) error {
									return st.Backend.Call(ctx, protocol.MethodIssueUpdate, protocol.IssueUpdateParams{
										ID:       iid,
										Priority: &pv,
									}, nil)
								}, nil)
							}
							clear(is.Selected)
							st.PushToast(state.ToastInfo, "Priority updated", fmt.Sprintf("Updated %d issue(s)", len(ids)))
						}
					}
				}, ui.PopoverMenuButtonOptions{At: ui.AnchorBottomEnd, Self: ui.AnchorTopEnd})

				subtleActionButton(c, "iss-bulk-archive", "tray.full", "Archive", false, func() {
					var canceledState *protocol.IssueState
					for i := range states {
						if states[i].Category == protocol.IssueCategoryCanceled {
							canceledState = &states[i]
							break
						}
					}
					toArchive := append([]string(nil), ids...)
					if canceledState != nil {
						for _, id := range toArchive {
							moveIssueToState(st, id, canceledState.ID, canceledState.Name)
						}
					} else {
						for _, id := range toArchive {
							iid := id
							runRPC(st, func(ctx context.Context) error {
								return st.Backend.Call(ctx, protocol.MethodIssueDelete, protocol.IDParams{ID: iid}, nil)
							}, func(err error) {
								if err != nil {
									return
								}
								st.Issues = slices.DeleteFunc(st.Issues, func(x protocol.Issue) bool { return x.ID == iid })
								if is.SelectedIssueID == iid {
									is.SelectedIssueID = ""
								}
							})
						}
					}
					clear(is.Selected)
					st.PushToast(state.ToastInfo, "Archived issues", fmt.Sprintf("Updated %d issue(s)", len(toArchive)))
				})

				subtleActionButton(c, "iss-bulk-delete", "trash", "Delete", true, func() {
					toDelete := append([]string(nil), ids...)
					st.Modal = &state.ModalState{
						Kind:         "confirm",
						Title:        fmt.Sprintf("Delete %d issue(s)?", len(toDelete)),
						Body:         "This removes the selected local issue records permanently.",
						ConfirmLabel: "Delete",
						Danger:       true,
						OnConfirm: func() {
							for _, id := range toDelete {
								iid := id
								runRPC(st, func(ctx context.Context) error {
									return st.Backend.Call(ctx, protocol.MethodIssueDelete, protocol.IDParams{ID: iid}, nil)
								}, func(err error) {
									if err != nil {
										st.PushToast(state.ToastError, "Delete failed", err.Error())
										return
									}
									st.Issues = slices.DeleteFunc(st.Issues, func(x protocol.Issue) bool { return x.ID == iid })
									if is.SelectedIssueID == iid {
										is.SelectedIssueID = ""
									}
								})
							}
							clear(is.Selected)
							st.PushToast(state.ToastInfo, "Deleted issues", fmt.Sprintf("Removed %d issue(s)", len(toDelete)))
						},
					}
				})
			})
		})
}

func renderIssuesList(c *ui.Context, st *state.AppState, is *issuesPageState, states []protocol.IssueState, issues []protocol.Issue) {
	pal := theme.Current(c)
	tk := novaStyle(pal)
	ensureIssuesMaps(is)
	if len(issues) == 0 {
		theme.EmptyState(c, "circle.inset.filled", "No issues found", "Create your first local issue to track work in List or Kanban view.", func() {
			primaryActionButton(c, "iss-empty-new", "plus", "New Issue", func() {
				is.NewModalOpen = true
			})
		})
		return
	}
	if len(states) == 0 {
		renderIssueStatesLoading(c)
		return
	}

	selectedIDs := selectedIssueIDs(issues, is.Selected)
	if len(selectedIDs) > 0 {
		renderIssuesBulkBar(c, st, is, states, selectedIDs)
		hairlineH(c, tk)
	}

	allSelected := len(selectedIDs) == len(issues) && len(issues) > 0
	ui.Row(c.Key("iss-list-hdr")).
		FillWidth().
		Height(32).
		Padding(0, 16).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Background(pal.Panel).
		Shrink(0).
		Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(10).Children(func() {
				renderCheckToggle(c, "iss-select-all", allSelected, func() {
					if allSelected {
						clear(is.Selected)
					} else {
						for _, iss := range issues {
							is.Selected[iss.ID] = true
						}
					}
				})
				ui.Textf(c, "%d issues", len(issues)).FontSize(12).FontWeight(500).TextColor(tk.Muted2).FontFeatures("tnum")
			})
		})
	hairlineH(c, tk)

	byState := make(map[string][]protocol.Issue)
	for _, iss := range issues {
		byState[iss.StateID] = append(byState[iss.StateID], iss)
	}

	ui.Scroll(c.Key("issues-list-scroll")).
		TrackScroll(&is.ListScroll).
		Grow(1).
		FillWidth().
		Padding(12, 16, 20, 16).
		Gap(14).
		Children(func() {
			for _, s := range states {
				group := byState[s.ID]
				if len(group) == 0 {
					continue
				}
				stateCol := stateColor(pal, s)
				ui.Column(c.Key("iss-list-grp-"+s.ID)).FillWidth().Gap(4).Children(func() {
					sectionGroupBar(c, "iss-list-hdr-"+s.ID, s.Name, len(group), stateCol, nil)
					ui.Column(c.Key("iss-list-rows-"+s.ID)).FillWidth().Dividers(0.5, tk.Border1).Children(func() {
						for _, iss := range group {
							renderIssueListRow(c, st, is, iss, stateCol)
						}
					})
				})
			}
		})
}

func renderIssueListRow(c *ui.Context, st *state.AppState, is *issuesPageState, iss protocol.Issue, stateCol ui.Color) {
	pal := theme.Current(c)
	tk := novaStyle(pal)
	selected := is.SelectedIssueID == iss.ID
	checked := is.Selected[iss.ID]
	id := iss.ID

	outer := ui.Row(c.Key("iss-row-wrap-"+id)).
		FillWidth().
		MinHeight(44).
		Padding(6, 10).
		Radius(novaRadiusControl).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(10)
	if checked {
		outer.Background(pal.AccentSoft)
	} else if selected || outer.Hovered() {
		outer.Background(tk.Secondary)
	}

	outer.Children(func() {
		renderCheckToggle(c, "iss-chk-"+id, checked, func() {
			if is.Selected[id] {
				delete(is.Selected, id)
			} else {
				is.Selected[id] = true
			}
		})

		row := ui.ButtonBase(c.Key("iss-row-"+id)).
			Grow(1).
			AlignItems(ui.Center).
			Justify(ui.SpaceBetween).
			Gap(10).
			Label(iss.Code + " " + iss.Title)
		row.OnClick(func() {
			is.SelectedIssueID = id
			is.EditingDesc = false
			fetchIssueComments(st, is, id, false)
		})

		row.Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Grow(1).Children(func() {
				ui.Box(c).Size(8, 8).Radius(4).Background(stateCol).Shrink(0)
				if iss.Code != "" {
					ui.Text(c, iss.Code).FontSize(12).Font("monospace").TextColor(tk.Muted2).FontFeatures("tnum").Shrink(0)
				}
				ui.Text(c, iss.Title).FontSize(13).FontWeight(500).TextColor(pal.Text).SingleLine().Grow(1)
				for _, lid := range iss.LabelIDs {
					if lb, ok := findIssueLabel(st.IssueLabels, lid); ok {
						col := parseColorOr(lb.Color, tk.Info)
						theme.Badge(c, lb.Name, col, col.Alpha(0.14))
					}
				}
			})

			ui.Row(c).AlignItems(ui.Center).Gap(8).Shrink(0).Children(func() {
				pfg, pbg := priorityColors(pal, iss.Priority)
				theme.Badge(c, issuePriorityLabel(iss.Priority), pfg, pbg)
				if iss.Assignee != "" {
					theme.Badge(c, iss.Assignee, tk.Muted1, tk.Secondary)
				}
				if len(iss.LinkedThreadIDs) > 0 {
					theme.Badge(c, fmt.Sprintf("%d threads", len(iss.LinkedThreadIDs)), tk.PrimaryInk, pal.AccentSoft)
				}
				ui.Text(c, formatRelTime(iss.UpdatedAt)).FontSize(12).TextColor(tk.Muted2).FontFeatures("tnum")
			})
		})
	})
}

// renderIssuesBoard builds Nova's Kanban board: 272px bg-section 8px-radius
// columns with Card 8px-radius p-2.5 cards, 0.5px borders, and ui.Drag/ui.Drop.
func renderIssuesBoard(c *ui.Context, st *state.AppState, is *issuesPageState, states []protocol.IssueState, issues []protocol.Issue) {
	if len(states) == 0 {
		renderIssueStatesLoading(c)
		return
	}
	pal := theme.Current(c)
	tk := novaStyle(pal)
	byState := make(map[string][]protocol.Issue)
	for _, iss := range issues {
		byState[iss.StateID] = append(byState[iss.StateID], iss)
	}

	var pendingMove func()

	ui.ScrollHorizontal(c.Key("issues-board-scroll")).
		TrackScroll(&is.BoardScroll).
		Grow(1).
		Fill().
		Padding(14, 16).
		Gap(10).
		AlignItems(ui.Stretch).
		Children(func() {
			for _, s := range states {
				stDef := s
				colIssues := byState[stDef.ID]
				colColor := stateColor(pal, stDef)

				col := ui.Column(c.Key("kanban-col-"+stDef.ID)).
					Width(272).
					FillHeight().
					Padding(6).
					Radius(novaRadiusCard).
					Background(tk.Section).
					Gap(6).
					Shrink(0)

				if _, over := ui.DragOver[dragIssueCard](col); over {
					col.Background(pal.AccentSoft).Border(1, pal.Accent)
				}
				if dropped, ok := ui.Drop[dragIssueCard](col); ok {
					issueID := dropped.IssueID
					targetState := stDef.ID
					targetName := stDef.Name
					pendingMove = func() {
						moveIssueToState(st, issueID, targetState, targetName)
					}
				}

				col.Children(func() {
					// Column header (32px, sentence-case title + tabular count + quick add)
					ui.Row(c).FillWidth().Height(32).Padding(0, 6).AlignItems(ui.Center).Justify(ui.SpaceBetween).Shrink(0).Children(func() {
						ui.Row(c).AlignItems(ui.Center).Gap(7).Children(func() {
							ui.Box(c).Size(8, 8).Radius(4).Background(colColor)
							ui.Text(c, stDef.Name).FontSize(13).FontWeight(500).TextColor(pal.Text)
							ui.Text(c, fmt.Sprintf("%d", len(colIssues))).FontSize(12).TextColor(tk.Muted2).FontFeatures("tnum")
						})
						theme.IconButton(c.Key("kanban-add-"+stDef.ID), "plus", "Add issue to "+stDef.Name, false).
							OnClick(func() {
								is.NewStateID = stDef.ID
								is.NewModalOpen = true
							})
					})

					ui.Scroll(c.Key("kanban-col-scroll-"+stDef.ID)).
						Grow(1).
						FillWidth().
						Gap(6).
						Children(func() {
							if len(colIssues) == 0 {
								ui.Row(c).FillWidth().Padding(14, 8).Center().Radius(novaRadiusCard).Border(0.5, tk.Border1).Children(func() {
									ui.Text(c, "Drop issues here").FontSize(12).TextColor(tk.Muted3)
								})
								return
							}
							for _, iss := range colIssues {
								renderKanbanCard(c, st, is, iss)
							}
						})

					// Nova footer "+ New issue" row (32px)
					addRow := ui.ButtonBase(c.Key("kanban-foot-add-"+stDef.ID)).
						FillWidth().
						Height(32).
						Padding(0, 8).
						Radius(novaRadiusControl).
						AlignItems(ui.Center).
						Gap(5).
						Label("New issue in " + stDef.Name)
					addFg := tk.Muted3
					if addRow.Hovered() {
						addRow.Background(tk.Secondary)
						addFg = pal.Text
					}
					addRow.OnClick(func() {
						is.NewStateID = stDef.ID
						is.NewModalOpen = true
					})
					addRow.Children(func() {
						theme.Icon(c, "plus", 11.5, addFg)
						ui.Text(c, "New issue").FontSize(12).TextColor(addFg).SingleLine()
					})
				})
			}
		})

	if pendingMove != nil {
		pendingMove()
	}
}

func renderKanbanCard(c *ui.Context, st *state.AppState, is *issuesPageState, iss protocol.Issue) {
	pal := theme.Current(c)
	tk := novaStyle(pal)
	id := iss.ID
	selected := is.SelectedIssueID == id

	// Nova BoardCard: bg-card, 8px radius, 0.5px hairline + --sh-card, p-2.5 (10px), gap-1.5 (6px).
	card := applyCardChrome(
		ui.ButtonBase(c.Key("kanban-card-"+id)).
			FillWidth().
			Padding(10).
			Label(iss.Code+" "+iss.Title).
			Drag(dragIssueCard{IssueID: id}),
		tk,
	)

	if selected {
		card.Background(tk.CardHover).Border(1, pal.Accent)
	} else if card.Hovered() {
		card.Background(tk.CardHover).Border(0.5, tk.Border3)
	}
	card.OnClick(func() {
		is.SelectedIssueID = id
		is.EditingDesc = false
		fetchIssueComments(st, is, id, false)
	})

	card.Children(func() {
		ui.Column(c).FillWidth().Gap(6).Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
				ui.Text(c, iss.Code).FontSize(11.5).Font("monospace").TextColor(tk.Muted2).FontFeatures("tnum")
				pfg, pbg := priorityColors(pal, iss.Priority)
				theme.Badge(c, issuePriorityLabel(iss.Priority), pfg, pbg)
			})
			ui.Text(c, iss.Title).FontSize(13).FontWeight(500).TextColor(pal.Text)
			if len(iss.LabelIDs) > 0 || iss.Assignee != "" || len(iss.LinkedThreadIDs) > 0 {
				ui.Row(c).FillWidth().Wrap().Gap(4).AlignItems(ui.Center).Children(func() {
					for _, lid := range iss.LabelIDs {
						if lb, ok := findIssueLabel(st.IssueLabels, lid); ok {
							col := parseColorOr(lb.Color, tk.Info)
							theme.Badge(c, lb.Name, col, col.Alpha(0.14))
						}
					}
					if iss.Assignee != "" {
						theme.Badge(c, "@"+iss.Assignee, tk.Muted1, tk.Secondary)
					}
					if len(iss.LinkedThreadIDs) > 0 {
						theme.Badge(c, fmt.Sprintf("%d threads", len(iss.LinkedThreadIDs)), tk.PrimaryInk, pal.AccentSoft)
					}
				})
			}
		})
	})
}

func moveIssueToState(st *state.AppState, issueID, targetStateID, targetStateName string) {
	for i := range st.Issues {
		if st.Issues[i].ID == issueID {
			if st.Issues[i].StateID == targetStateID {
				return
			}
			st.Issues[i].StateID = targetStateID
			st.Issues[i].UpdatedAt = time.Now()
			code := st.Issues[i].Code
			runRPC(st, func(ctx context.Context) error {
				return st.Backend.Call(ctx, protocol.MethodIssueMove, protocol.IssueMoveParams{
					ID:      issueID,
					StateID: targetStateID,
				}, nil)
			}, nil)
			st.PushToast(state.ToastInfo, "Issue moved", fmt.Sprintf("%s moved to %s", code, targetStateName))
			return
		}
	}
}

func (p *Pages) renderIssueDetailPanel(c *ui.Context, st *state.AppState, iss *protocol.Issue, states []protocol.IssueState) {
	pal := theme.Current(c)
	is := &p.Issues
	ensureIssuesMaps(is)
	id := iss.ID
	if !is.CommentsFetched[id] && !is.CommentsLoading[id] {
		fetchIssueComments(st, is, id, false)
	}

	ui.Column(c.Key("issue-detail-"+id)).
		Width(440).
		FillHeight().
		Background(pal.Panel).
		Shrink(0).
		Clip().
		Children(func() {
			// Header
			ui.Row(c).FillWidth().Height(44).Padding(0, 14).AlignItems(ui.Center).Justify(ui.SpaceBetween).Shrink(0).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
					theme.Badge(c, iss.Code, pal.Accent, pal.AccentSoft)
					ui.Text(c, "Issue Detail").FontSize(12.5).Bold().TextColor(pal.TextMuted)
				})
				ui.Row(c).AlignItems(ui.Center).Gap(4).Children(func() {
					subtleActionButton(c, "iss-det-thread", "square.and.pencil", "Start Thread", false, func() {
						st.Navigate(state.Route{Kind: state.RouteNew, Query: iss.Code + ": " + iss.Title})
					})
					theme.IconButton(c.Key("iss-det-close"), "xmark", "Close panel", false).OnClick(func() {
						is.SelectedIssueID = ""
						if st.ActiveRoute().Kind == state.RouteIssueDetail {
							st.Navigate(state.Route{Kind: state.RouteIssues})
						}
					})
				})
			})
			theme.Divider(c)

			ui.Scroll(c.Key("iss-det-scroll")).
				TrackScroll(&is.DetailScroll).
				Grow(1).
				FillWidth().
				Padding(16).
				Gap(14).
				Children(func() {
					ui.Text(c, iss.Title).FontSize(16).Bold().TextColor(pal.Text)

					// Status / Priority / Labels pickers
					ui.Row(c).FillWidth().Wrap().Gap(8).AlignItems(ui.Center).Children(func() {
						renderThreadFilterMenu(c, "iss-pick-state", "State", iss.StateID, func(m *ui.Menu) {
							for _, s := range states {
								sid := s.ID
								sname := s.Name
								if m.Item(sname).Radio(iss.StateID == sid).Chosen() {
									moveIssueToState(st, id, sid, sname)
								}
							}
						}, stateNameByID(states, iss.StateID))

						renderThreadFilterMenu(c, "iss-pick-prio", "Priority", fmt.Sprintf("%d", iss.Priority), func(m *ui.Menu) {
							for _, pr := range []protocol.IssuePriority{
								protocol.IssuePriorityUrgent,
								protocol.IssuePriorityHigh,
								protocol.IssuePriorityMedium,
								protocol.IssuePriorityLow,
								protocol.IssuePriorityNone,
							} {
								pv := pr
								if m.Item(issuePriorityLabel(pv)).Radio(iss.Priority == pv).Chosen() {
									iss.Priority = pv
									iss.UpdatedAt = time.Now()
									runRPC(st, func(ctx context.Context) error {
										return st.Backend.Call(ctx, protocol.MethodIssueUpdate, protocol.IssueUpdateParams{
											ID:       id,
											Priority: &pv,
										}, nil)
									}, nil)
								}
							}
						}, issuePriorityLabel(iss.Priority))

						if len(st.IssueLabels) > 0 {
							renderThreadFilterMenu(c, "iss-pick-labels", "Labels", "", func(m *ui.Menu) {
								for _, lb := range st.IssueLabels {
									lid := lb.ID
									has := slices.Contains(iss.LabelIDs, lid)
									if m.Item(lb.Name).Checked(has).Chosen() {
										if has {
											iss.LabelIDs = slices.DeleteFunc(iss.LabelIDs, func(x string) bool { return x == lid })
										} else {
											iss.LabelIDs = append(iss.LabelIDs, lid)
										}
										labelsCopy := slices.Clone(iss.LabelIDs)
										runRPC(st, func(ctx context.Context) error {
											return st.Backend.Call(ctx, protocol.MethodIssueUpdate, protocol.IssueUpdateParams{
												ID:       id,
												LabelIDs: labelsCopy,
											}, nil)
										}, nil)
									}
								}
							}, fmt.Sprintf("%d", len(iss.LabelIDs)))
						}
					})

					// Description (Markdown viewer + inline editor)
					cardBox(c, "iss-desc-card").Children(func() {
						ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
							ui.Text(c, "Description").FontSize(12).Bold().TextColor(pal.TextMuted)
							if is.EditingDesc {
								ui.Row(c).Gap(6).Children(func() {
									subtleActionButton(c, "iss-desc-cancel", "", "Cancel", false, func() {
										is.EditingDesc = false
									})
									primaryActionButton(c, "iss-desc-save", "checkmark", "Save", func() {
										iss.Description = is.DescDraft
										iss.UpdatedAt = time.Now()
										is.EditingDesc = false
										desc := iss.Description
										runRPC(st, func(ctx context.Context) error {
											return st.Backend.Call(ctx, protocol.MethodIssueUpdate, protocol.IssueUpdateParams{
												ID:          id,
												Description: &desc,
											}, nil)
										}, nil)
									})
								})
							} else {
								subtleActionButton(c, "iss-desc-edit", "square.and.pencil", "Edit", false, func() {
									is.DescDraft = iss.Description
									is.EditingDesc = true
								})
							}
						})
						if is.EditingDesc {
							ui.TextArea(c.Key("iss-desc-input"), &is.DescDraft).FillWidth().Height(120).Placeholder("Write issue description in Markdown...")
						} else if strings.TrimSpace(iss.Description) == "" {
							ui.Text(c, "No description yet.").FontSize(12.5).TextColor(pal.TextFaint)
						} else {
							markdown.View(c.Key("iss-desc-md-"+id), iss.Description, &p.MarkdownOpts).FillWidth()
						}
					})

					// Relations
					cardBox(c, "iss-rel-card").Children(func() {
						ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
							ui.Text(c, "Relations").FontSize(12).Bold().TextColor(pal.TextMuted)
							theme.Badge(c, fmt.Sprintf("%d", len(iss.Relations)), pal.TextMuted, pal.Panel)
						})
						if len(iss.Relations) == 0 {
							ui.Text(c, "No linked blocking or related issues.").FontSize(12).TextColor(pal.TextFaint)
						} else {
							for _, rel := range iss.Relations {
								r := rel
								ui.Row(c.Key("iss-rel-"+r.ID)).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(6).Children(func() {
									ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
										theme.Badge(c, string(r.Kind), pal.Warning, pal.WarningSoft)
										ui.Text(c, r.TargetCode+" "+r.TargetTitle).FontSize(12).TextColor(pal.Text).SingleLine()
									})
									theme.IconButton(c.Key("iss-rel-del-"+r.ID), "xmark", "Remove relation", false).OnClick(func() {
										relID := r.ID
										runRPC(st, func(ctx context.Context) error {
											return st.Backend.Call(ctx, protocol.MethodIssueRelationDelete, protocol.IDParams{ID: relID}, nil)
										}, func(err error) {
											if err != nil {
												st.PushToast(state.ToastError, "Remove relation failed", err.Error())
												return
											}
											if idx := slices.IndexFunc(st.Issues, func(x protocol.Issue) bool { return x.ID == id }); idx >= 0 {
												st.Issues[idx].Relations = slices.DeleteFunc(st.Issues[idx].Relations, func(x protocol.IssueRelation) bool { return x.ID == relID })
											}
										})
									})
								})
							}
						}

						// Add relation controls (wired to issue.relationAdd)
						ui.Row(c.Key("iss-rel-add-row")).FillWidth().Wrap().Gap(6).AlignItems(ui.Center).Children(func() {
							renderThreadFilterMenu(c, "iss-rel-kind", "Kind", string(is.NewRelationKind), func(m *ui.Menu) {
								for _, k := range []protocol.IssueRelationKind{
									protocol.IssueRelationBlocks,
									protocol.IssueRelationBlockedBy,
									protocol.IssueRelationRelated,
									protocol.IssueRelationDuplicate,
								} {
									kind := k
									if m.Item(string(kind)).Radio(is.NewRelationKind == kind).Chosen() {
										is.NewRelationKind = kind
									}
								}
							}, string(is.NewRelationKind))

							targetDisplay := ""
							for _, other := range st.Issues {
								if other.ID == is.NewRelationTargetID {
									targetDisplay = nonEmpty(other.Code, other.Title)
									break
								}
							}
							renderThreadFilterMenu(c, "iss-rel-target", "Target", is.NewRelationTargetID, func(m *ui.Menu) {
								hasAny := false
								for _, other := range st.Issues {
									if other.ID == id || other.ArchivedAt != nil {
										continue
									}
									hasAny = true
									oid := other.ID
									lbl := strings.TrimSpace(other.Code + " " + other.Title)
									if m.Item(lbl).Radio(is.NewRelationTargetID == oid).Chosen() {
										is.NewRelationTargetID = oid
									}
								}
								if !hasAny {
									m.Item("No other issues").Disabled(true)
								}
							}, targetDisplay)

							subtleActionButton(c, "iss-rel-add-btn", "plus", "Add Relation", false, func() {
								targetID := strings.TrimSpace(is.NewRelationTargetID)
								if targetID == "" || targetID == id {
									return
								}
								kind := is.NewRelationKind
								if kind == "" {
									kind = protocol.IssueRelationRelated
								}
								var created protocol.IssueRelation
								runRPC(st, func(ctx context.Context) error {
									return st.Backend.Call(ctx, protocol.MethodIssueRelationAdd, protocol.IssueRelationAddParams{
										IssueID:       id,
										TargetIssueID: targetID,
										Kind:          kind,
									}, &created)
								}, func(err error) {
									if err != nil {
										st.PushToast(state.ToastError, "Add relation failed", err.Error())
										return
									}
									if created.TargetIssueID == "" {
										created.TargetIssueID = targetID
									}
									if created.Kind == "" {
										created.Kind = kind
									}
									if created.TargetCode == "" || created.TargetTitle == "" {
										for _, other := range st.Issues {
											if other.ID == created.TargetIssueID {
												created.TargetCode = nonEmpty(created.TargetCode, other.Code)
												created.TargetTitle = nonEmpty(created.TargetTitle, other.Title)
												break
											}
										}
									}
									if idx := slices.IndexFunc(st.Issues, func(x protocol.Issue) bool { return x.ID == id }); idx >= 0 && created.ID != "" {
										st.Issues[idx].Relations = append(st.Issues[idx].Relations, created)
									}
									is.NewRelationTargetID = ""
									st.PushToast(state.ToastSuccess, "Relation added", string(kind))
								})
							})
						})
					})

					// Linked Threads & PRs
					cardBox(c, "iss-links-card").Children(func() {
						ui.Text(c, "Linked Threads & Pull Requests").FontSize(12).Bold().TextColor(pal.TextMuted)
						if len(iss.LinkedThreadIDs) == 0 && len(iss.LinkedPRURLs) == 0 {
							ui.Text(c, "No threads or PRs linked yet.").FontSize(12).TextColor(pal.TextFaint)
						}
						for _, tid := range iss.LinkedThreadIDs {
							threadID := tid
							label := threadID
							if th, ok := st.FindThread(threadID); ok && th.Title != "" {
								label = th.Title
							}
							subtleActionButton(c, "iss-lnk-th-"+threadID, "bubble.left.and.bubble.right", label, false, func() {
								st.OpenOrFocusThread(threadID)
							})
						}
						for i, prURL := range iss.LinkedPRURLs {
							ui.Row(c.Key(fmt.Sprintf("iss-lnk-pr-%d", i))).AlignItems(ui.Center).Gap(6).Children(func() {
								theme.Icon(c, "arrow.triangle.pull", 12, pal.Accent)
								ui.Text(c, prURL).FontSize(12).TextColor(pal.Accent).SingleLine()
							})
						}
					})

					// Comments
					cardBox(c, "iss-comments-card").Children(func() {
						comments := is.Comments[id]
						ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
							ui.Text(c, "Comments").FontSize(12).Bold().TextColor(pal.TextMuted)
							theme.Badge(c, fmt.Sprintf("%d", len(comments)), pal.TextMuted, pal.Panel)
						})
						for _, cm := range comments {
							ui.Column(c.Key("iss-cm-"+cm.ID)).FillWidth().Padding(8).Radius(6).Background(pal.Panel).Border(1, pal.BorderSubtle).Gap(4).Children(func() {
								ui.Row(c).FillWidth().Justify(ui.SpaceBetween).Children(func() {
									ui.Text(c, cm.Author).FontSize(11.5).Bold().TextColor(pal.Text)
									ui.Text(c, formatRelTime(cm.CreatedAt)).FontSize(11).TextColor(pal.TextFaint)
								})
								markdown.View(c.Key("iss-cm-md-"+cm.ID), cm.Body, &p.MarkdownOpts).FillWidth()
							})
						}
						ui.TextArea(c.Key("iss-cm-draft"), &is.CommentDraft).FillWidth().Height(64).Placeholder("Add a comment...")
						ui.Row(c).FillWidth().Justify(ui.End).Children(func() {
							primaryActionButton(c, "iss-cm-post", "checkmark", "Comment", func() {
								body := strings.TrimSpace(is.CommentDraft)
								if body == "" {
									return
								}
								author := st.Preferences.UserName
								if author == "" {
									author = "local"
								}
								var created protocol.IssueComment
								runRPC(st, func(ctx context.Context) error {
									return st.Backend.Call(ctx, protocol.MethodIssueAddComment, protocol.IssueAddCommentParams{
										IssueID: id,
										Author:  author,
										Body:    body,
									}, &created)
								}, func(err error) {
									if err != nil {
										st.PushToast(state.ToastError, "Comment failed", err.Error())
										return
									}
									if created.ID == "" {
										st.PushToast(state.ToastError, "Comment failed", "daemon returned empty comment ID")
										return
									}
									is.Comments[id] = append(is.Comments[id], created)
									is.CommentDraft = ""
								})
							})
						})
					})
				})
		})
}

func renderNewIssueModal(c *ui.Context, st *state.AppState, is *issuesPageState, states []protocol.IssueState, pal theme.Palette) {
	open := true
	ui.DialogBase(c.Key("new-issue-modal"), &open, func(backdrop, panel ui.Element) {
		backdrop.Background(ui.RGBA(0, 0, 0, 0.45)).Center().Padding(24)
		panel.
			Width(500).
			Radius(12).
			Background(pal.SurfaceElevated).
			Border(1, pal.Border).
			Shadow(0, 16, 40, 0, ui.RGBA(0, 0, 0, 0.35)).
			Padding(20).
			Gap(12)

		ui.Text(c, "New Issue").FontSize(15).Bold().TextColor(pal.Text)
		ui.TextInput(c.Key("new-iss-title"), &is.NewTitle).FillWidth().Placeholder("Issue title...")
		ui.TextArea(c.Key("new-iss-desc"), &is.NewDesc).FillWidth().Height(110).Placeholder("Description (Markdown supported)...")

		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			renderThreadFilterMenu(c, "new-iss-state", "State", is.NewStateID, func(m *ui.Menu) {
				for _, s := range states {
					sid := s.ID
					if m.Item(s.Name).Radio(is.NewStateID == sid).Chosen() {
						is.NewStateID = sid
					}
				}
			}, nonEmpty(stateNameByID(states, is.NewStateID), "Default"))

			renderThreadFilterMenu(c, "new-iss-prio", "Priority", fmt.Sprintf("%d", is.NewPriority), func(m *ui.Menu) {
				for _, pr := range []protocol.IssuePriority{
					protocol.IssuePriorityUrgent,
					protocol.IssuePriorityHigh,
					protocol.IssuePriorityMedium,
					protocol.IssuePriorityLow,
					protocol.IssuePriorityNone,
				} {
					pv := int(pr)
					if m.Item(issuePriorityLabel(pr)).Radio(is.NewPriority == pv).Chosen() {
						is.NewPriority = pv
					}
				}
			}, issuePriorityLabel(protocol.IssuePriority(is.NewPriority)))

			ui.TextInput(c.Key("new-iss-assignee"), &is.NewAssignee).Grow(1).Height(30).Padding(0, 10).Placeholder("Assignee (optional)")
		})

		ui.Row(c).FillWidth().Justify(ui.End).Gap(8).Margin(6, 0, 0, 0).Children(func() {
			ui.Button(c.Key("new-iss-cancel"), "Cancel").OnClick(func() {
				is.NewModalOpen = false
			})
			primaryActionButton(c, "new-iss-submit", "plus", "Create Issue", func() {
				title := strings.TrimSpace(is.NewTitle)
				if title == "" {
					return
				}
				projID := ""
				if len(st.Projects) > 0 {
					projID = st.Projects[0].ID
				}
				params := protocol.IssueCreateParams{
					ProjectID:   projID,
					Title:       title,
					Description: is.NewDesc,
					StateID:     is.NewStateID,
					Priority:    protocol.IssuePriority(is.NewPriority),
					Assignee:    strings.TrimSpace(is.NewAssignee),
				}
				var created protocol.Issue
				runRPC(st, func(ctx context.Context) error {
					return st.Backend.Call(ctx, protocol.MethodIssueCreate, params, &created)
				}, func(err error) {
					if err != nil {
						st.PushToast(state.ToastError, "Create issue failed", err.Error())
						return
					}
					if created.ID == "" {
						st.PushToast(state.ToastError, "Create issue failed", "daemon returned empty issue ID")
						return
					}
					st.Issues = append([]protocol.Issue{created}, st.Issues...)
					is.SelectedIssueID = created.ID
					is.NewTitle = ""
					is.NewDesc = ""
					is.NewAssignee = ""
					is.NewModalOpen = false
					st.PushToast(state.ToastSuccess, "Issue created", nonEmpty(created.Code, created.ID)+" · "+created.Title)
				})
			})
		})
	})
	if !open {
		is.NewModalOpen = false
	}
}

func issuePriorityLabel(pr protocol.IssuePriority) string {
	switch pr {
	case protocol.IssuePriorityUrgent:
		return "Urgent"
	case protocol.IssuePriorityHigh:
		return "High"
	case protocol.IssuePriorityMedium:
		return "Medium"
	case protocol.IssuePriorityLow:
		return "Low"
	default:
		return "None"
	}
}

func priorityFilterKey(v int) string {
	if v < 0 {
		return ""
	}
	return fmt.Sprintf("%d", v)
}

func priorityFilterLabel(v int) string {
	if v < 0 {
		return ""
	}
	return issuePriorityLabel(protocol.IssuePriority(v))
}

func priorityColors(pal theme.Palette, pr protocol.IssuePriority) (ui.Color, ui.Color) {
	switch pr {
	case protocol.IssuePriorityUrgent:
		return pal.Danger, pal.DangerSoft
	case protocol.IssuePriorityHigh:
		return pal.Warning, pal.WarningSoft
	case protocol.IssuePriorityMedium:
		return pal.Info, pal.InfoSoft
	case protocol.IssuePriorityLow:
		return pal.TextMuted, pal.SurfaceHover
	default:
		return pal.TextFaint, pal.Surface
	}
}

func stateColor(pal theme.Palette, s protocol.IssueState) ui.Color {
	tk := novaStyle(pal)
	if col, ok := theme.ParseHex(s.Color); ok {
		return col
	}
	switch s.Category {
	case protocol.IssueCategoryStarted:
		return tk.Progress
	case protocol.IssueCategoryCompleted:
		return tk.Complete
	case protocol.IssueCategoryCanceled:
		return tk.Muted3
	case protocol.IssueCategoryUnstarted:
		return tk.Muted3
	default:
		return tk.Muted3
	}
}

func stateNameByID(states []protocol.IssueState, id string) string {
	if id == "" {
		return ""
	}
	for _, s := range states {
		if s.ID == id {
			return s.Name
		}
	}
	return id
}

func labelNameByID(labels []protocol.IssueLabel, id string) string {
	if id == "" {
		return ""
	}
	for _, lb := range labels {
		if lb.ID == id {
			return lb.Name
		}
	}
	return id
}

func findIssueLabel(labels []protocol.IssueLabel, id string) (protocol.IssueLabel, bool) {
	for _, lb := range labels {
		if lb.ID == id {
			return lb, true
		}
	}
	return protocol.IssueLabel{}, false
}

func parseColorOr(hex string, fallback ui.Color) ui.Color {
	if c, ok := theme.ParseHex(hex); ok {
		return c
	}
	return fallback
}
