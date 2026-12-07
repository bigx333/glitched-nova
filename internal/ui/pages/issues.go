package pages

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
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

// TODO(mygo 1.0): a ui.ScrollState is made with ui.NewScrollState() and bound with .TrackScroll(state); read its X(), Y(), MaxX() and MaxY(), and scroll with state.ScrollTo(x, y) (math.MaxFloat32 is the end)
// TODO(mygo 1.0): ui.Handle is gone: an ui.Element lasts as long as the element; keep it with .Ref(&el)
type issuesPageState struct {
	ViewMode       int // 0=List, 1=Board (Kanban)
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

func renderIssueStatesLoading() {
	ui.Row().Key("iss-states-loading").Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16)).Children(func() {
		theme.Small.Apply(ui.Text(issueStatesLoadingText)).TextColor(theme.Current().TextMuted)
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
func (p *Pages) RenderIssues(st *state.AppState, route state.Route) ui.Element {
	c := ui.Current()
	p.ensureMarkdownLinks(st)
	pal := theme.Current()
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

	filtered := filterIssues(st.Issues, is)
	root := pageShell("page-issues")
	root.Children(func() {
		// Toolbar: List / Board switch, filters, New Issue button
		pageToolbar("issues-toolbar", func() {
			toolbarLead(func() {
				// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
				theme.Segmented(c.Key("issues-view-mode"), &is.ViewMode, "List", "Board").Label("Issues view mode")
				pageSearch("issues-search", &is.Search, &is.SearchHandle, "Search issues (code, title, assignee)...", 280)

				toolbarFilters(func() {
					// Priority filter popover
					renderThreadFilterMenu("iss-flt-prio", "Priority", priorityFilterKey(is.PriorityFilter), func(m *ui.Menu) {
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
					renderThreadFilterMenu("iss-flt-state", "State", is.StateFilter, func(m *ui.Menu) {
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
					renderThreadFilterMenu("iss-flt-label", "Label", is.LabelFilter, func(m *ui.Menu) {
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
			})

			pageAction("issues-new-btn", "plus", "New Issue", len(filtered) > 0 || is.ViewMode == 1, func() {
				is.NewModalOpen = true
			})
		})
		hairlineH()

		// Main body + optional slide-in detail panel
		ui.Row().Key("issues-body").Style(style.Grow(1), style.Width(style.Fill), style.Overflow(style.Clip)).Children(func() {
			ui.Column().Key("issues-main").Style(style.Grow(1), style.Height(style.Fill), style.Overflow(style.Clip)).Children(func() {
				if is.ViewMode == 1 {
					renderIssuesBoard(st, is, states, filtered)
				} else {
					renderIssuesList(st, is, states, filtered)
				}
			})

			if is.SelectedIssueID != "" {
				if idx := slices.IndexFunc(st.Issues, func(it protocol.Issue) bool { return it.ID == is.SelectedIssueID }); idx >= 0 {
					theme.VerticalDivider()
					p.renderIssueDetailPanel(st, &st.Issues[idx], states)
				} else {
					is.SelectedIssueID = ""
				}
			}
		})

		// New Issue Modal
		if is.NewModalOpen {
			renderNewIssueModal(st, is, states, pal)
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

func renderIssuesBulkBar(st *state.AppState, is *issuesPageState, states []protocol.IssueState, ids []string) {
	bulkBar("issues-bulk-bar", "iss-bulk-clear", len(ids), func() { clear(is.Selected) }, func() {
		statusBtn := subtleActionButton("iss-bulk-status", "circle.inset.filled", "Set Status", false, nil)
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
		}, ui.PopoverMenuButtonOptions{At: style.AnchorBottomEnd, Self: style.AnchorTopEnd})

		prioBtn := subtleActionButton("iss-bulk-prio", "exclamationmark.triangle", "Set Priority", false, nil)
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
		}, ui.PopoverMenuButtonOptions{At: style.AnchorBottomEnd, Self: style.AnchorTopEnd})

		subtleActionButton("iss-bulk-archive", "tray.full", "Archive", false, func() {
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

		subtleActionButton("iss-bulk-delete", "trash", "Delete", true, func() {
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
}

func renderIssuesList(st *state.AppState, is *issuesPageState, states []protocol.IssueState, issues []protocol.Issue) {
	pal := theme.Current()
	ensureIssuesMaps(is)
	if len(issues) == 0 {
		renderIssuesEmpty(st, is)
		return
	}
	if len(states) == 0 {
		renderIssueStatesLoading()
		return
	}

	selectedIDs := selectedIssueIDs(issues, is.Selected)
	if len(selectedIDs) > 0 {
		renderIssuesBulkBar(st, is, states, selectedIDs)
	}

	allSelected := len(selectedIDs) == len(issues)
	listHeader("iss-list-hdr", "iss-select-all", fmt.Sprintf("%d issues", len(issues)), func() {
		if allSelected {
			clear(is.Selected)
		} else {
			for _, iss := range issues {
				is.Selected[iss.ID] = true
			}
		}
	}, allSelected, func() {
		columnTitle("Priority", colPriority)
		columnTitle("Assignee", colAssignee)
		columnTitle("Updated", colDate)
	})

	byState := make(map[string][]protocol.Issue)
	for _, iss := range issues {
		byState[iss.StateID] = append(byState[iss.StateID], iss)
	}

	anySelected := len(selectedIDs) > 0
	pageList("issues-list-scroll", &is.ListScroll).Children(func() {
		for _, s := range states {
			group := byState[s.ID]
			if len(group) == 0 {
				continue
			}
			ui.Column().Key("iss-list-grp-" + s.ID).Style(style.Width(style.Fill)).Children(func() {
				groupLabel("iss-list-hdr-"+s.ID, s.Name, len(group), stateColor(pal, s))
				ui.Column().Key("iss-list-rows-" + s.ID).Style(style.Width(style.Fill)).Children(func() {
					for _, iss := range group {
						renderIssueListRow(st, is, iss, anySelected)
					}
				})
			})
		}
	})
}

// renderIssuesEmpty explains an empty tracker, or a search that matched
// nothing.
func renderIssuesEmpty(st *state.AppState, is *issuesPageState) {
	newIssue := func() {
		primaryActionButton("iss-empty-new", "plus", "New Issue", func() {
			is.NewModalOpen = true
		})
	}
	spec := theme.EmptyStateSpec{
		Icon:   "circle.inset.filled",
		Title:  "No issues yet",
		Body:   "Track work as local issues, then start a thread from any issue to hand it to an agent.",
		Action: newIssue,
		Hints: []theme.EmptyHint{
			{Keys: []string{"⌘", "K"}, Text: "Jump to any issue by code or title"},
			{Keys: []string{"⌘", "N"}, Text: "Start a thread for the work right away"},
		},
	}
	if hasLiveIssues(st.Issues) {
		spec.Icon = "magnifyingglass"
		spec.Title = "No issues match"
		spec.Body = "Nothing matches the search and filters. Clear them to see every issue."
		spec.Hints = nil
		spec.Action = func() {
			subtleActionButton("iss-empty-reset", "xmark", "Clear Filters", false, func() {
				is.Search = ""
				is.StateFilter = ""
				is.PriorityFilter = -1
				is.LabelFilter = ""
			})
			newIssue()
		}
	}
	theme.EmptyStateWith(spec)
}

func hasLiveIssues(issues []protocol.Issue) bool {
	return slices.ContainsFunc(issues, func(iss protocol.Issue) bool { return iss.ArchivedAt == nil })
}

func renderIssueListRow(st *state.AppState, is *issuesPageState, iss protocol.Issue, anySelected bool) {
	pal := theme.Current()
	selected := is.SelectedIssueID == iss.ID
	checked := is.Selected[iss.ID]
	id := iss.ID

	outer := theme.StyleListRow(
		ui.Row().Key("iss-row-wrap-"+id).Style(style.Width(style.Fill), style.Padding(0, theme.Space8), style.Gap(theme.Space8), style.Align(style.Center), style.NoShrink(true)),
		pal,
		theme.ListRowSpec{Height: theme.RowHeightPage, Selected: selected || checked, AccentBar: selected},
	)
	hovered := outer.Hovered()

	outer.Children(func() {
		rowCheck("iss-chk-"+id, checked, hovered || anySelected, func() {
			if is.Selected[id] {
				delete(is.Selected, id)
			} else {
				is.Selected[id] = true
			}
		})

		row := ui.ButtonBase().Key("iss-row-"+id).
			Style(style.Grow(1), style.Height(style.Fill), style.Align(style.Center), style.Gap(theme.Space8), style.Cursor(style.CursorPointer)).
			Label(iss.Code + " " + iss.Title)
		row.OnClick(func() {
			is.SelectedIssueID = id
			is.EditingDesc = false
			fetchIssueComments(st, is, id, false)
		})

		row.Children(func() {
			codeCell(iss.Code)
			rowTitle(iss.Title)
			if n := len(iss.LinkedThreadIDs); n > 0 {
				linkedThreadsMark(n)
			}
			ui.Box().Style(style.Grow(1))
			ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8), style.NoShrink(true)).Children(func() {
				issueLabelChips(st, iss.LabelIDs)
			})
			priorityCell(iss.Priority)
			cell(theme.Small, iss.Assignee, pal.TextMuted, colAssignee)
			dateCell(iss.UpdatedAt)
		})
	})
}

// linkedThreadsMark shows how many threads work on an issue.
func linkedThreadsMark(n int) {
	pal := theme.Current()
	ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space4), style.NoShrink(true)).Tooltip(fmt.Sprintf("%d linked threads", n)).Children(func() {
		theme.Icon("bubble.left.and.bubble.right", 12, pal.TextMuted)
		theme.Tabular(theme.Small.Apply(ui.Textf("%d", n))).TextColor(pal.TextMuted)
	})
}

// issueLabelChips draws an issue's labels as dot chips, at most two then +n.
func issueLabelChips(st *state.AppState, ids []string) {
	pal := theme.Current()
	var names []string
	var hues []style.Color
	for _, lid := range ids {
		if lb, ok := findIssueLabel(st.IssueLabels, lid); ok {
			names = append(names, lb.Name)
			hues = append(hues, parseColorOr(lb.Color, pal.Info))
		}
	}
	dotChips(names, hues)
}

// priorityCell is the fixed-width priority column: icon and Small text.
func priorityCell(pr protocol.IssuePriority) {
	pal := theme.Current()
	icon, col := priorityGlyph(pal, pr)
	fg := pal.TextSecondary
	if pr == protocol.IssuePriorityNone {
		fg = pal.TextFaint
	}
	ui.Row().Style(style.Width(colPriority), style.Align(style.Center), style.Justify(style.End), style.Gap(theme.Space6), style.NoShrink(true)).Children(func() {
		theme.Icon(icon, 12, col)
		theme.Small.Apply(ui.Text(issuePriorityLabel(pr))).TextColor(fg).SingleLine()
	})
}

// priorityGlyph returns the icon and its color for a priority. Urgent and
// High carry a tone; the rest stay neutral.
func priorityGlyph(pal theme.Palette, pr protocol.IssuePriority) (string, style.Color) {
	switch pr {
	case protocol.IssuePriorityUrgent:
		return "exclamationmark.square.fill", pal.Tone(theme.ToneDanger).Solid
	case protocol.IssuePriorityHigh:
		return "arrow.up", pal.Tone(theme.ToneWarning).Solid
	case protocol.IssuePriorityMedium:
		return "equal", pal.TextMuted
	case protocol.IssuePriorityLow:
		return "arrow.down", pal.TextMuted
	default:
		return "minus", pal.TextFaint
	}
}

// renderIssuesBoard builds the Kanban board: one track per state with a
// section label head, cards inside, and drag and drop between tracks.
func renderIssuesBoard(st *state.AppState, is *issuesPageState, states []protocol.IssueState, issues []protocol.Issue) {
	if len(states) == 0 {
		renderIssueStatesLoading()
		return
	}
	pal := theme.Current()
	byState := make(map[string][]protocol.Issue)
	for _, iss := range issues {
		byState[iss.StateID] = append(byState[iss.StateID], iss)
	}

	var pendingMove func()

	ui.ScrollView().Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), style.Padding(theme.Space12, theme.Space16), style.Gap(theme.Space12), style.Align(style.Stretch)).Key("issues-board-scroll").
		TrackScroll(&is.BoardScroll).
		Children(func() {
			for _, s := range states {
				stDef := s
				colIssues := byState[stDef.ID]

				// TODO(mygo 1.0): .Background(pal.Hover) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
				col := ui.Column().Key("kanban-col-"+stDef.ID).
					Style(style.Width(272), style.Height(style.Fill), style.Padding(theme.Space4, theme.Space6, theme.Space6, theme.Space6), style.Radius(theme.CardRadius), style.Background(pal.Hover), style.BorderWidth(theme.HairlineWidth), style.BorderColor(style.Transparent), style.Gap(theme.Space6), style.NoShrink(true)).
					Transition(theme.HoverFade)

				// TODO(mygo 1.0): ui.DragOver is gone: use el.OnDragOver(func(v T, over bool) { … })
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if _, over := ui.DragOver[dragIssueCard](col); over {
					// TODO(mygo 1.0): .BorderColor is an attribute now: put s.BorderColor(…) in the element's Style, given a signal or a function of the state
					// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
					col.Background(pal.AccentSoft).BorderColor(pal.FocusRing)
				}
				// TODO(mygo 1.0): ui.Drop is gone: use el.OnDrop(func(v T, at ui.Point) { … })
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if dropped, ok := ui.Drop[dragIssueCard](col); ok {
					issueID := dropped.IssueID
					targetState := stDef.ID
					targetName := stDef.Name
					pendingMove = func() {
						moveIssueToState(st, issueID, targetState, targetName)
					}
				}

				col.Children(func() {
					theme.SectionLabel(theme.SectionLabelSpec{
						Title: stDef.Name,
						Count: fmt.Sprintf("%d", len(colIssues)),
						Dot:   stateColor(pal, stDef),
						Trailing: func() {
							theme.Button("kanban-add-"+stDef.ID, theme.ButtonSpec{
								Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "plus", Tooltip: "Add issue to " + stDef.Name,
							}).OnClick(func() {
								is.NewStateID = stDef.ID
								is.NewModalOpen = true
							})
						},
					}).Padding(0, theme.Space2, 0, theme.Space6)

					ui.ScrollView().Key("kanban-col-scroll-"+stDef.ID).
						Style(style.Grow(1), style.Width(style.Fill), style.Gap(theme.Space6)).
						Children(func() {
							// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
							if len(colIssues) == 0 {
								ui.Row().Style(style.Width(style.Fill), style.Padding(theme.Space16, theme.Space8), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
									theme.Small.Apply(ui.Text("Drop issues here")).TextColor(pal.TextFaint)
								})
								return
							}
							for _, iss := range colIssues {
								renderKanbanCard(st, is, iss)
							}
						})

					addRow := theme.ButtonFrame("kanban-foot-add-"+stDef.ID, theme.ButtonGhost, theme.SizeDefault, false).
						FillWidth().
						Justify(style.Start).
						Label("New issue in " + stDef.Name)
					addRow.OnClick(func() {
						is.NewStateID = stDef.ID
						is.NewModalOpen = true
					})
					addRow.Children(func() {
						theme.Icon("plus", 12, pal.TextMuted)
						theme.Small.Apply(ui.Text("New issue")).SingleLine()
					})
				})
			}
		})

	if pendingMove != nil {
		pendingMove()
	}
}

func renderKanbanCard(st *state.AppState, is *issuesPageState, iss protocol.Issue) {
	pal := theme.Current()
	id := iss.ID
	selected := is.SelectedIssueID == id

	card := theme.CardButton("kanban-card-"+id).
		FillWidth().
		Padding(theme.Space8, theme.Space12, theme.Space12, theme.Space12).
		Label(iss.Code + " " + iss.Title).
		Drag(dragIssueCard{IssueID: id})
	if selected {
		card.BorderColor(pal.FocusRing)
	}
	card.OnClick(func() {
		is.SelectedIssueID = id
		is.EditingDesc = false
		fetchIssueComments(st, is, id, false)
	})

	card.Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(theme.Space6)).Children(func() {
			// TODO(mygo 1.0): .Height(theme.SizeCompact.Height()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Row().Style(style.Width(style.Fill), style.Height(theme.SizeCompact.Height()), style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
				theme.Tabular(theme.Mono.Apply(ui.Text(iss.Code))).TextColor(pal.TextMuted).SingleLine()
				ui.Box().Style(style.Grow(1))
				icon, col := priorityGlyph(pal, iss.Priority)
				theme.Icon(icon, 12, col).Tooltip(issuePriorityLabel(iss.Priority))
			})
			theme.BodyStrong.Apply(ui.Text(iss.Title)).TextColor(pal.Text).LineHeight(1.35).FillWidth()
			if len(iss.LabelIDs) > 0 || iss.Assignee != "" || len(iss.LinkedThreadIDs) > 0 {
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space8), style.Margin(theme.Space2, 0, 0, 0)).Children(func() {
					issueLabelChips(st, iss.LabelIDs)
					ui.Box().Style(style.Grow(1))
					if n := len(iss.LinkedThreadIDs); n > 0 {
						linkedThreadsMark(n)
					}
					if iss.Assignee != "" {
						theme.Small.Apply(ui.Text(iss.Assignee)).TextColor(pal.TextMuted).SingleLine()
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

func (p *Pages) renderIssueDetailPanel(st *state.AppState, iss *protocol.Issue, states []protocol.IssueState) {
	c := ui.Current()
	pal := theme.Current()
	is := &p.Issues
	ensureIssuesMaps(is)
	id := iss.ID
	if !is.CommentsFetched[id] && !is.CommentsLoading[id] {
		fetchIssueComments(st, is, id, false)
	}

	// TODO(mygo 1.0): .Background(pal.Panel) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Column().Key("issue-detail-"+id).
		Style(style.Width(460), style.Height(style.Fill), style.Background(pal.Panel), style.NoShrink(true), style.Overflow(style.Clip)).
		Children(func() {
			// Header
			ui.Row().Style(style.Width(style.Fill), style.Height(theme.PageBarHeight), style.Padding(0, theme.Space8, 0, theme.Space20), style.Align(style.Center), style.Justify(style.SpaceBetween), style.NoShrink(true)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
					theme.Caption.Apply(ui.Text("Issue Detail")).TextColor(pal.TextMuted).SingleLine()
					theme.Tabular(theme.Mono.Apply(ui.Text(iss.Code))).TextColor(pal.TextFaint).SingleLine()
				})
				ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space4)).Children(func() {
					subtleActionButton("iss-det-thread", "square.and.pencil", "Start Thread", false, func() {
						st.Navigate(state.Route{Kind: state.RouteNew, Query: iss.Code + ": " + iss.Title})
					})
					theme.Button("iss-det-close", theme.ButtonSpec{Variant: theme.ButtonGhost, Icon: "xmark", Tooltip: "Close panel"}).OnClick(func() {
						is.SelectedIssueID = ""
						if st.ActiveRoute().Kind == state.RouteIssueDetail {
							st.Navigate(state.Route{Kind: state.RouteIssues})
						}
					})
				})
			})
			ui.ScrollView().Key("iss-det-scroll").
				TrackScroll(&is.DetailScroll).
				Style(style.Grow(1), style.Width(style.Fill), style.Padding(theme.Space4, theme.Space20, theme.Space24, theme.Space20), style.Gap(theme.Space20)).
				Children(func() {
					theme.Heading.Apply(ui.Text(iss.Title)).TextColor(pal.Text).LineHeight(1.3).FillWidth()

					// Properties: state, priority, labels, assignee, dates.
					ui.Column().Style(style.Width(style.Fill)).Children(func() {
						propRow("State", func() {
							propMenu("iss-pick-state", "State", nonEmpty(stateNameByID(states, iss.StateID), "None"), func(m *ui.Menu) {
								for _, s := range states {
									sid := s.ID
									sname := s.Name
									if m.Item(sname).Radio(iss.StateID == sid).Chosen() {
										moveIssueToState(st, id, sid, sname)
									}
								}
							})
						})

						propRow("Priority", func() {
							propMenu("iss-pick-prio", "Priority", issuePriorityLabel(iss.Priority), func(m *ui.Menu) {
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
							})
						})

						propRow("Labels", func() {
							issueLabelChips(st, iss.LabelIDs)
							if len(st.IssueLabels) > 0 {
								renderThreadFilterMenu("iss-pick-labels", "Labels", "", func(m *ui.Menu) {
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
								}, "")
							}
						})
						propRow("Assignee", func() {
							theme.Body.Apply(ui.Text(nonEmpty(iss.Assignee, "Unassigned"))).TextColor(pal.TextSecondary)
						})
						propRow("Updated", func() {
							theme.Tabular(theme.Body.Apply(ui.Text(formatRelTime(iss.UpdatedAt)))).TextColor(pal.TextSecondary)
						})
					})

					// Description (Markdown viewer + inline editor)
					detailSection("iss-desc-card", "Description", -1, func() {
						// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
						if is.EditingDesc {
							ui.Row().Style(style.Gap(theme.Space6)).Children(func() {
								subtleActionButton("iss-desc-cancel", "", "Cancel", false, func() {
									is.EditingDesc = false
								})
								primaryActionButton("iss-desc-save", "checkmark", "Save", func() {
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
							ghostActionButton("iss-desc-edit", "square.and.pencil", "Edit", func() {
								is.DescDraft = iss.Description
								is.EditingDesc = true
							})
						}
					}, func() {
						// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
						if is.EditingDesc {
							// TODO(mygo 1.0): ui.TextArea takes a signal in 1.0, not a pointer: keep is.DescDraft in a *ui.Signal and pass it
							ui.TextArea(&is.DescDraft).Placeholder("Write issue description in Markdown...").Key("iss-desc-input").Style(style.Width(style.Fill), style.Height(120))
						} else if strings.TrimSpace(iss.Description) == "" {
							theme.Body.Apply(ui.Text("No description yet.")).TextColor(pal.TextFaint)
						} else {
							// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
							markdown.View(c.Key("iss-desc-md-"+id), iss.Description, &p.MarkdownOpts).FillWidth()
						}
					})

					// Relations
					detailSection("iss-rel-card", "Relations", len(iss.Relations), nil, func() {
						// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
						if len(iss.Relations) == 0 {
							theme.Small.Apply(ui.Text("No linked blocking or related issues.")).TextColor(pal.TextFaint)
						} else {
							for _, rel := range iss.Relations {
								r := rel
								ui.Row().Key("iss-rel-"+r.ID).Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space6)).Children(func() {
									ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
										theme.NeutralChip(string(r.Kind))
										theme.Tabular(theme.Mono.Apply(ui.Text(r.TargetCode))).TextColor(pal.TextMuted).SingleLine()
										theme.Body.Apply(ui.Text(r.TargetTitle)).TextColor(pal.TextSecondary).SingleLine()
									})
									theme.Button("iss-rel-del-"+r.ID, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "xmark", Tooltip: "Remove relation"}).OnClick(func() {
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
						ui.Row().Key("iss-rel-add-row").Style(style.Width(style.Fill), style.Wrap(true), style.Gap(theme.Space6), style.Align(style.Center)).Children(func() {
							renderThreadFilterMenu("iss-rel-kind", "Kind", string(is.NewRelationKind), func(m *ui.Menu) {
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
							renderThreadFilterMenu("iss-rel-target", "Target", is.NewRelationTargetID, func(m *ui.Menu) {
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

							subtleActionButton("iss-rel-add-btn", "plus", "Add Relation", false, func() {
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
					detailSection("iss-links-card", "Linked Threads & Pull Requests", -1, nil, func() {
						// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
						if len(iss.LinkedThreadIDs) == 0 && len(iss.LinkedPRURLs) == 0 {
							theme.Small.Apply(ui.Text("No threads or PRs linked yet.")).TextColor(pal.TextFaint)
						}
						for _, tid := range iss.LinkedThreadIDs {
							threadID := tid
							label := threadID
							if th, ok := st.FindThread(threadID); ok && th.Title != "" {
								label = th.Title
							}
							ghostActionButton("iss-lnk-th-"+threadID, "bubble.left.and.bubble.right", label, func() {
								st.OpenOrFocusThread(threadID)
							})
						}
						// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
						for i, prURL := range iss.LinkedPRURLs {
							// TODO(mygo 1.0): .Height(theme.SizeDefault.Height()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							ui.Row().Key(fmt.Sprintf("iss-lnk-pr-%d", i)).Style(style.Align(style.Center), style.Gap(theme.Space6), style.Padding(0, theme.Space8), style.Height(theme.SizeDefault.Height())).Children(func() {
								theme.Icon("arrow.triangle.pull", theme.IconControl, pal.TextMuted)
								theme.Mono.Apply(ui.Text(prURL)).TextColor(pal.TextSecondary).SingleLine()
							})
						}
					})

					// Comments
					comments := is.Comments[id]
					detailSection("iss-comments-card", "Comments", len(comments), nil, func() {
						for _, cm := range comments {
							commentCard("iss-cm-"+cm.ID, cm.Author, cm.CreatedAt, func() {
								markdown.View(c.Key("iss-cm-md-"+cm.ID), cm.Body, &p.MarkdownOpts).FillWidth()
							})
						}
						// TODO(mygo 1.0): ui.TextArea takes a signal in 1.0, not a pointer: keep is.CommentDraft in a *ui.Signal and pass it
						ui.TextArea(&is.CommentDraft).Placeholder("Add a comment...").Key("iss-cm-draft").Style(style.Width(style.Fill), style.Height(64))
						ui.Row().Style(style.Width(style.Fill), style.Justify(style.End)).Children(func() {
							primaryActionButton("iss-cm-post", "checkmark", "Comment", func() {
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

func renderNewIssueModal(st *state.AppState, is *issuesPageState, states []protocol.IssueState, pal theme.Palette) {
	c := ui.Current()
	open := true
	// TODO(mygo 1.0): ui.DialogBase takes a signal in 1.0, not a pointer: keep open in a *ui.Signal and pass it
	ui.DialogBase(&open, func(backdrop, panel ui.Element) {
		backdrop.Background(pal.Scrim).Center().Padding(theme.Space24)
		theme.ModalSurface(panel, pal).
			Width(520).
			Padding(theme.Space20).
			Gap(theme.Space12).
			Transition(theme.Enter(theme.EnterPop))

		theme.Heading.Apply(ui.Text("New Issue")).TextColor(pal.Text)
		// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
		theme.Field(c.Key("new-iss-title"), &is.NewTitle, theme.FieldSpec{}).FillWidth().Placeholder("Issue title...")
		// TODO(mygo 1.0): ui.TextArea takes a signal in 1.0, not a pointer: keep is.NewDesc in a *ui.Signal and pass it
		ui.TextArea(&is.NewDesc).Placeholder("Description (Markdown supported)...").Key("new-iss-desc").Style(style.Width(style.Fill), style.Height(110))

		ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
			renderThreadFilterMenu("new-iss-state", "State", is.NewStateID, func(m *ui.Menu) {
				for _, s := range states {
					sid := s.ID
					if m.Item(s.Name).Radio(is.NewStateID == sid).Chosen() {
						is.NewStateID = sid
					}
				}
			}, nonEmpty(stateNameByID(states, is.NewStateID), "Default"))

			renderThreadFilterMenu("new-iss-prio", "Priority", fmt.Sprintf("%d", is.NewPriority), func(m *ui.Menu) {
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

			theme.Field(c.Key("new-iss-assignee"), &is.NewAssignee, theme.FieldSpec{}).Grow(1).Placeholder("Assignee (optional)")
		})

		ui.Row().Style(style.Width(style.Fill), style.Justify(style.End), style.Gap(theme.Space8), style.Margin(theme.Space6, 0, 0, 0)).Children(func() {
			ghostActionButton("new-iss-cancel", "", "Cancel", func() {
				is.NewModalOpen = false
			})
			primaryActionButton("new-iss-submit", "plus", "Create Issue", func() {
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
	}).Key("new-issue-modal")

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

func stateColor(pal theme.Palette, s protocol.IssueState) style.Color {
	if col, ok := theme.ParseHex(s.Color); ok {
		return col
	}
	switch s.Category {
	case protocol.IssueCategoryStarted:
		return pal.Progress
	case protocol.IssueCategoryCompleted:
		return pal.Complete
	case protocol.IssueCategoryCanceled:
		return pal.TextFaint
	case protocol.IssueCategoryUnstarted:
		return pal.TextFaint
	default:
		return pal.TextFaint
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

func parseColorOr(hex string, fallback style.Color) style.Color {
	if c, ok := theme.ParseHex(hex); ok {
		return c
	}
	return fallback
}
