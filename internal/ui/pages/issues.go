package pages

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// dragIssueCard is the typed in-window drag payload when dragging a Kanban
// issue card across IssueState columns.
type dragIssueCard struct {
	IssueID string
}

type issuesPageState struct {
	ViewMode       int // 0=List, 1=Board (Kanban); kept as int for external callers, synced with viewModeSig
	viewModeSig    *ui.Signal[int]
	Search         *ui.Signal[string]
	StateFilter    *ui.Signal[string]
	PriorityFilter *ui.Signal[int] // -1 = all, else IssuePriority
	LabelFilter    *ui.Signal[string]

	SelectedIssueID *ui.Signal[string]
	LastRouteID     string
	drafts          map[string]*issueDrafts // By issue.
	Comments        map[string][]protocol.IssueComment
	CommentsFetched map[string]bool
	CommentsLoading map[string]bool
	commentsRev     *ui.Signal[uint64]
	commentsAgain   map[string]bool   // changed while they were read
	commentsProblem map[string]string // why they couldn't be read

	// Bulk selection in List view
	Selected *ui.Set[string]

	// New Issue modal state
	NewModalOpen *ui.Signal[bool]
	NewTitle     *ui.Signal[string]
	NewDesc      *ui.Signal[string]
	NewStateID   *ui.Signal[string]
	NewPriority  *ui.Signal[int] // 0..4
	NewAssignee  *ui.Signal[string]
	NewProject   *ui.Signal[string] // the project the dialog is for, or ""

	// Relation add draft
	NewRelationTargetID *ui.Signal[string]
	NewRelationKind     *ui.Signal[protocol.IssueRelationKind]

	ListScroll   *ui.ScrollState
	BoardScroll  *ui.ScrollState
	DetailScroll *ui.ScrollState
	SearchEl     ui.Element

	sending inFlight
}

func newIssuesPageState() issuesPageState {
	return issuesPageState{
		ViewMode:            0,
		viewModeSig:         ui.NewSignal(0),
		Search:              ui.NewSignal(""),
		StateFilter:         ui.NewSignal(""),
		PriorityFilter:      ui.NewSignal(-1),
		LabelFilter:         ui.NewSignal(""),
		SelectedIssueID:     ui.NewSignal(""),
		Comments:            make(map[string][]protocol.IssueComment),
		CommentsFetched:     make(map[string]bool),
		CommentsLoading:     make(map[string]bool),
		commentsRev:         ui.NewSignal(uint64(0)),
		Selected:            ui.NewSet[string](),
		NewModalOpen:        ui.NewSignal(false),
		NewTitle:            ui.NewSignal(""),
		NewDesc:             ui.NewSignal(""),
		NewStateID:          ui.NewSignal(""),
		NewPriority:         ui.NewSignal(int(protocol.IssuePriorityMedium)),
		NewAssignee:         ui.NewSignal(""),
		NewRelationTargetID: ui.NewSignal(""),
		NewRelationKind:     ui.NewSignal(protocol.IssueRelationRelated),
		ListScroll:          ui.NewScrollState(),
		BoardScroll:         ui.NewScrollState(),
		DetailScroll:        ui.NewScrollState(),
	}
}

func (is *issuesPageState) SetViewMode(v int) {
	is.ViewMode = v
	if is.viewModeSig != nil {
		is.viewModeSig.Set(v)
	}
}

func ensureIssuesMaps(is *issuesPageState) {
	if is.viewModeSig == nil {
		is.viewModeSig = ui.NewSignal(is.ViewMode)
	}
	if is.Search == nil {
		is.Search = ui.NewSignal("")
	}
	if is.StateFilter == nil {
		is.StateFilter = ui.NewSignal("")
	}
	if is.PriorityFilter == nil {
		is.PriorityFilter = ui.NewSignal(-1)
	}
	if is.LabelFilter == nil {
		is.LabelFilter = ui.NewSignal("")
	}
	if is.SelectedIssueID == nil {
		is.SelectedIssueID = ui.NewSignal("")
	}
	if is.Comments == nil {
		is.Comments = make(map[string][]protocol.IssueComment)
	}
	if is.CommentsFetched == nil {
		is.CommentsFetched = make(map[string]bool)
	}
	if is.CommentsLoading == nil {
		is.CommentsLoading = make(map[string]bool)
	}
	if is.commentsAgain == nil {
		is.commentsAgain, is.commentsProblem = make(map[string]bool), make(map[string]string)
	}
	if is.commentsRev == nil {
		is.commentsRev = ui.NewSignal(uint64(0))
	}
	if is.Selected == nil {
		is.Selected = ui.NewSet[string]()
	}
	if is.NewModalOpen == nil {
		is.NewModalOpen = ui.NewSignal(false)
	}
	if is.NewTitle == nil {
		is.NewTitle = ui.NewSignal("")
	}
	if is.NewDesc == nil {
		is.NewDesc = ui.NewSignal("")
	}
	if is.NewStateID == nil {
		is.NewStateID = ui.NewSignal("")
	}
	if is.NewPriority == nil {
		is.NewPriority = ui.NewSignal(int(protocol.IssuePriorityMedium))
	}
	if is.NewProject == nil {
		is.NewProject = ui.NewSignal("")
	}
	if is.NewAssignee == nil {
		is.NewAssignee = ui.NewSignal("")
	}
	if is.NewRelationTargetID == nil {
		is.NewRelationTargetID = ui.NewSignal("")
	}
	if is.NewRelationKind == nil {
		is.NewRelationKind = ui.NewSignal(protocol.IssueRelationRelated)
	} else if is.NewRelationKind.Peek() == "" {
		is.NewRelationKind.Set(protocol.IssueRelationRelated)
	}
	if is.ListScroll == nil {
		is.ListScroll = ui.NewScrollState()
	}
	if is.BoardScroll == nil {
		is.BoardScroll = ui.NewScrollState()
	}
	if is.DetailScroll == nil {
		is.DetailScroll = ui.NewScrollState()
	}
}

// openIssue shows an issue beside the list. A tab that a link took to one
// issue goes to the other's own place, so the link leads there again.
func openIssue(st *state.AppState, is *issuesPageState, iss protocol.Issue) {
	if st.ActiveRoute().Kind == state.RouteIssueDetail {
		st.Navigate(state.Route{Kind: state.RouteIssueDetail, ID: iss.ID})
	}
	is.SelectedIssueID.Set(iss.ID)
}

func fetchIssueComments(st *state.AppState, is *issuesPageState, issueID string, refresh bool) {
	ensureIssuesMaps(is)
	if issueID == "" {
		return
	}
	if is.CommentsLoading[issueID] {
		is.commentsAgain[issueID] = is.commentsAgain[issueID] || refresh
		return
	}
	is.CommentsLoading[issueID] = true
	var res protocol.IssueCommentsResult
	runRPC(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodIssueComments, protocol.IDParams{ID: issueID}, &res)
	}, func(err error) {
		is.CommentsLoading[issueID] = false
		is.CommentsFetched[issueID] = err == nil
		is.commentsProblem[issueID] = ""
		if err != nil {
			is.commentsProblem[issueID] = err.Error()
		} else {
			is.Comments[issueID] = res.Comments
		}
		if is.commentsAgain[issueID] {
			delete(is.commentsAgain, issueID)
			fetchIssueComments(st, is, issueID, false)
		}
		is.commentsRev.Set(is.commentsRev.Peek() + 1)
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
		theme.Small.Apply(ui.Text(issueStatesLoadingText)).Style(style.TextColor(style.Palette.TextMuted))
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

// issueDrafts is what is being written about one issue.
type issueDrafts struct {
	Editing       *ui.Signal[bool] // The description is open for editing.
	Desc, Comment *ui.Signal[string]
}

// unsaved names the issues whose description or comment is half written.
func (is *issuesPageState) unsaved(st *state.AppState) []string {
	var out []string
	for id, d := range is.drafts {
		if !d.Editing.Peek() && strings.TrimSpace(d.Comment.Peek()) == "" {
			continue
		}
		name := "an issue"
		for _, iss := range st.Issues {
			if iss.ID == id {
				name = iss.Code + " " + iss.Title
			}
		}
		out = append(out, name)
	}
	return out
}

// Drafts returns what is being written about the issue id.
func (is *issuesPageState) Drafts(id string) *issueDrafts {
	if is.drafts == nil {
		is.drafts = make(map[string]*issueDrafts)
	}
	d := is.drafts[id]
	if d == nil {
		d = &issueDrafts{Editing: ui.NewSignal(false), Desc: ui.NewSignal(""), Comment: ui.NewSignal("")}
		is.drafts[id] = d
	}
	return d
}

// RenderIssues renders Nova's Linear-style local Issue tracker with List View,
// drag-and-drop Kanban Board View, New Issue modal, and slide-in Detail panel.
func (p *Pages) RenderIssues(st *state.AppState, route state.Route) ui.Element {
	p.ensureMarkdownLinks(st)
	pal := pagePalette(st)
	p.forHub(st)
	is := &p.Issues
	st.TrackUnsaved("issues", func() []string { return is.unsaved(st) })
	ensureIssuesMaps(is)
	is.viewModeSig = ui.NewSignal(is.ViewMode)
	ui.Watch(is.viewModeSig.Get, func(v, _ int) {
		is.ViewMode = v
	})

	if route.Kind == state.RouteIssueDetail && route.ID != "" {
		ui.Watch(func() uint64 {
			return st.Track(state.DomainData)
		}, func(_, _ uint64) {
			if is.LastRouteID != route.ID {
				for _, iss := range st.Issues {
					if iss.ID == route.ID || iss.Code == route.ID {
						is.LastRouteID = route.ID
						is.SelectedIssueID.Set(iss.ID)
						break
					}
				}
			}
		})
	} else {
		is.LastRouteID = ""
	}

	states := ui.NewMemoFunc(func() []protocol.IssueState {
		st.Track(state.DomainData)
		return activeIssueStates(st)
	}, slices.Equal)

	// Reconcile NewStateID and StateFilter when workflow states change/hydrate.
	ui.WatchFunc(func() []protocol.IssueState {
		return states.Get()
	}, func(cur, _ []protocol.IssueState) {
		if !hasIssueState(cur, is.NewStateID.Peek()) {
			is.NewStateID.Set(defaultIssueStateID(cur))
		}
		if sf := is.StateFilter.Peek(); sf != "" && !hasIssueState(cur, sf) {
			is.StateFilter.Set("")
		}
	}, slices.Equal)

	// The comments are read as an issue is opened, and as they change.
	type openedIssue struct {
		id  string
		rev state.TableRev
	}
	ui.Watch(func() openedIssue {
		st.Track(state.DomainData)
		return openedIssue{is.SelectedIssueID.Get(), st.TableRev(protocol.TableIssueComments)}
	}, func(cur, _ openedIssue) {
		fetchIssueComments(st, is, cur.id, true)
	})
	if sel := is.SelectedIssueID.Peek(); sel != "" {
		ui.Current().Post(func() { fetchIssueComments(st, is, sel, false) })
	}

	filterGoesWith(st, is.LabelFilter, func(id string) bool {
		return slices.ContainsFunc(st.IssueLabels, func(lb protocol.IssueLabel) bool { return lb.ID == id })
	})

	// Clear SelectedIssueID if the selected issue is removed.
	ui.Watch(func() bool {
		st.Track(state.DomainData)
		sel := is.SelectedIssueID.Get()
		return sel != "" && !slices.ContainsFunc(st.Issues, func(it protocol.Issue) bool { return it.ID == sel })
	}, func(gone, _ bool) {
		if gone {
			is.SelectedIssueID.Set("")
		}
	})

	filtered := ui.NewMemoFunc(func() []protocol.Issue {
		st.Track(state.DomainData)
		return filterIssues(st.Issues, is)
	}, nil)

	root := pageShell("page-issues", pal)
	root.Children(func() {
		// Toolbar: List / Board switch, filters, New Issue button
		pageToolbar("issues-toolbar", pal, func() {
			toolbarLead(func() {
				theme.Segmented(is.viewModeSig, "List", "Board").
					Key("issues-view-mode").
					Label("Issues view mode")
				pageSearch("issues-search", is.Search, &is.SearchEl, "Search issues (code, title, assignee)...", 280)

				toolbarFilters(func() {
					// Priority filter popover
					renderFilterMenu("iss-flt-prio", "Priority", func() bool {
						return is.PriorityFilter.Get() >= 0
					}, func(m *ui.Menu) {
						cur := is.PriorityFilter.Peek()
						m.Item("All priorities").Radio(cur == -1).OnClick(func() {
							is.PriorityFilter.Set(-1)
						})
						for _, pr := range []protocol.IssuePriority{
							protocol.IssuePriorityUrgent,
							protocol.IssuePriorityHigh,
							protocol.IssuePriorityMedium,
							protocol.IssuePriorityLow,
							protocol.IssuePriorityNone,
						} {
							pv := int(pr)
							m.Item(issuePriorityLabel(pr)).Radio(cur == pv).OnClick(func() {
								is.PriorityFilter.Set(pv)
							})
						}
					}, func() string { return priorityFilterLabel(is.PriorityFilter.Get()) }, pal)

					// State filter popover
					renderThreadFilterMenu("iss-flt-state", "State", is.StateFilter, func(m *ui.Menu) {
						cur := is.StateFilter.Peek()
						m.Item("All states").Radio(cur == "").OnClick(func() {
							is.StateFilter.Set("")
						})
						for _, s := range states.Peek() {
							sid := s.ID
							m.Item(s.Name).Radio(cur == sid).OnClick(func() {
								is.StateFilter.Set(sid)
							})
						}
					}, func() string { return stateNameByID(states.Get(), is.StateFilter.Get()) }, pal)

					// Label filter popover
					renderThreadFilterMenu("iss-flt-label", "Label", is.LabelFilter, func(m *ui.Menu) {
						cur := is.LabelFilter.Peek()
						m.Item("All labels").Radio(cur == "").OnClick(func() {
							is.LabelFilter.Set("")
						})
						for _, lb := range st.IssueLabels {
							lid := lb.ID
							m.Item(lb.Name).Radio(cur == lid).OnClick(func() {
								is.LabelFilter.Set(lid)
							})
						}
					}, func() string {
						st.Track(state.DomainData)
						return labelNameByID(st.IssueLabels, is.LabelFilter.Get())
					}, pal)
				})
			})

			pageAction("issues-new-btn", "plus", "New Issue", func() bool {
				return len(filtered.Get()) > 0 || is.viewModeSig.Get() == 1
			}, func() {
				is.NewModalOpen.Set(true)
			})
		})
		hairlineH()

		// Main body + optional slide-in detail panel
		ui.Row().Key("issues-body").Style(style.Grow(1), style.Width(style.Fill), style.Overflow(style.Clip)).Children(func() {
			ui.Column().Key("issues-main").Style(style.Grow(1), style.Height(style.Fill), style.Overflow(style.Clip)).Children(func() {
				ui.DynamicOn(func() int { return is.viewModeSig.Get() }, func(mode int) {
					if mode == 1 {
						renderIssuesBoard(st, is, states, filtered, pal)
					} else {
						renderIssuesList(st, is, states, filtered, pal)
					}
				})
			})

			ui.DynamicOn(func() string {
				st.Track(state.DomainData)
				sel := is.SelectedIssueID.Get()
				if sel == "" {
					return ""
				}
				if slices.ContainsFunc(st.Issues, func(it protocol.Issue) bool { return it.ID == sel }) {
					return sel
				}
				return ""
			}, func(selID string) {
				if selID == "" {
					return
				}
				theme.VerticalDivider()
				p.renderIssueDetailPanel(st, selID, states, pal)
			})
		})

		// New Issue Modal
		renderNewIssueModal(st, is, states, pal)
	})

	return root
}

func filterIssues(issues []protocol.Issue, is *issuesPageState) []protocol.Issue {
	stateFilter := is.StateFilter.Get()
	priorityFilter := is.PriorityFilter.Get()
	labelFilter := is.LabelFilter.Get()
	search := is.Search.Get()

	out := make([]protocol.Issue, 0, len(issues))
	for _, iss := range issues {
		if iss.ArchivedAt != nil {
			continue
		}
		if stateFilter != "" && iss.StateID != stateFilter {
			continue
		}
		if priorityFilter >= 0 && int(iss.Priority) != priorityFilter {
			continue
		}
		if labelFilter != "" && !slices.Contains(iss.LabelIDs, labelFilter) {
			continue
		}
		if !matchesQuery(search, iss.Code, iss.Title, iss.Description, iss.Assignee) {
			continue
		}
		out = append(out, iss)
	}
	return out
}

func selectedIssueIDs(visible []protocol.Issue, sel *ui.Set[string]) []string {
	if sel == nil {
		return nil
	}
	_ = sel.Len()
	out := make([]string, 0)
	for _, iss := range visible {
		if sel.PeekHas(iss.ID) {
			out = append(out, iss.ID)
		}
	}
	return out
}

func renderIssuesBulkBar(st *state.AppState, is *issuesPageState, states *ui.Memo[[]protocol.IssueState], selectedIDs *ui.Memo[[]string], pal *ui.Memo[theme.Palette]) {
	bulkBar("issues-bulk-bar", "iss-bulk-clear", func() int { return len(selectedIDs.Get()) }, func() { is.Selected.Clear() }, func() {
		statusBtn := subtleActionButton("iss-bulk-status", "circle.inset.filled", "Set Status", false, nil)
		statusBtn.PopoverMenuButton(func(m *ui.Menu) {
			for _, s := range states.Peek() {
				sid := s.ID
				sname := s.Name
				m.Item(sname).OnClick(func() {
					ids := selectedIDs.Peek()
					for _, id := range ids {
						moveIssueToState(st, id, sid, sname)
					}
					is.Selected.Clear()
				})
			}
		}, ui.PopoverMenuButtonOptions{Placement: ui.Placement{Align: style.End}})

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
				m.Item(issuePriorityLabel(pv)).OnClick(func() {
					ids := selectedIDs.Peek()
					for _, id := range ids {
						setIssuePriority(st, id, pv)
					}
					is.Selected.Clear()
					st.Touch(state.DomainData)
					st.PushToast(state.ToastInfo, "Priority updated", fmt.Sprintf("Updated %d issue(s)", len(ids)))
				})
			}
		}, ui.PopoverMenuButtonOptions{Placement: ui.Placement{Align: style.End}})

		subtleActionButton("iss-bulk-archive", "tray.full", "Archive", false, func() {
			var canceledState *protocol.IssueState
			curStates := states.Peek()
			for i := range curStates {
				if curStates[i].Category == protocol.IssueCategoryCanceled {
					canceledState = &curStates[i]
					break
				}
			}
			if canceledState == nil {
				// Archiving moves to that state. Deleting instead would lose them.
				st.PushToast(state.ToastWarning, "Nothing to archive to", "The workflow has no Canceled state. Add one in Settings > Issue states.")
				return
			}
			toArchive := append([]string(nil), selectedIDs.Peek()...)
			for _, id := range toArchive {
				moveIssueToState(st, id, canceledState.ID, canceledState.Name)
			}
			is.Selected.Clear()
			st.PushToast(state.ToastInfo, "Archived issues", fmt.Sprintf("Updated %d issue(s)", len(toArchive)))
		})

		subtleActionButton("iss-bulk-delete", "trash", "Delete", true, func() {
			toDelete := append([]string(nil), selectedIDs.Peek()...)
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
							if is.SelectedIssueID.Peek() == iid {
								is.SelectedIssueID.Set("")
							}
							st.Touch(state.DomainData)
						})
					}
					is.Selected.Clear()
					st.PushToast(state.ToastInfo, "Deleted issues", fmt.Sprintf("Removed %d issue(s)", len(toDelete)))
				},
			}
			st.Touch(state.DomainModal)
		})
	}, pal)
}

func renderIssuesList(st *state.AppState, is *issuesPageState, states *ui.Memo[[]protocol.IssueState], filtered *ui.Memo[[]protocol.Issue], pal *ui.Memo[theme.Palette]) {
	ensureIssuesMaps(is)

	selectedIDs := ui.NewMemoFunc(func() []string {
		return selectedIssueIDs(filtered.Get(), is.Selected)
	}, slices.Equal)
	anySelected := ui.NewMemo(func() bool {
		return len(selectedIDs.Get()) > 0
	})

	ui.Show(func() bool { return len(filtered.Get()) == 0 }, func() {
		renderIssuesEmpty(st, is)
	}, func() {
		ui.Show(func() bool { return len(states.Get()) == 0 }, func() {
			renderIssueStatesLoading()
		}, func() {
			ui.Show(anySelected.Get, func() {
				renderIssuesBulkBar(st, is, states, selectedIDs, pal)
			})

			allSelected := func() bool {
				vis := filtered.Get()
				return len(vis) > 0 && len(selectedIDs.Get()) == len(vis)
			}
			compact := listHeader("iss-list-hdr", "iss-select-all", func() string {
				return fmt.Sprintf("%d issues", len(filtered.Get()))
			}, func() {
				vis := filtered.Peek()
				if len(vis) > 0 && len(selectedIDs.Peek()) == len(vis) {
					is.Selected.Clear()
				} else {
					for _, iss := range vis {
						is.Selected.Add(iss.ID)
					}
				}
			}, allSelected, func() {
				columnTitle("Priority", colPriority)
				columnTitle("Assignee", colAssignee)
				columnTitle("Updated", colDate)
			}, pal, 820)

			listView := pageList("issues-list-scroll", is.ListScroll)
			listSize := listView.Size()
			rail := ui.NewMemo(func() bool { w := listSize.Get().Width; return w > 0 && w < 462 })
			listView.Children(func() {
				ui.Dynamic(func() {
					p := pal.Get()
					issues := filtered.Get()
					narrow, beside := compact.Get(), rail.Get()
					curStates := states.Get()
					byState := make(map[string][]protocol.Issue)
					for _, iss := range issues {
						byState[iss.StateID] = append(byState[iss.StateID], iss)
					}
					for _, s := range curStates {
						group := byState[s.ID]
						if len(group) == 0 {
							continue
						}
						ui.Column().Key("iss-list-grp-" + s.ID).Style(style.Width(style.Fill)).Children(func() {
							groupLabel("iss-list-hdr-"+s.ID, s.Name, len(group), stateColor(p, s))
							ui.Column().Key("iss-list-rows-" + s.ID).Style(style.Width(style.Fill)).Children(func() {
								for _, iss := range group {
									renderIssueListRow(st, is, iss, anySelected.Get, pal, narrow, beside)
								}
							})
						})
					}
				})
			})
		})
	})
}

// renderIssuesEmpty explains an empty tracker, or a search that matched
// nothing.
func renderIssuesEmpty(st *state.AppState, is *issuesPageState) {
	ui.DynamicOn(func() bool {
		st.Track(state.DomainData)
		return hasLiveIssues(st.Issues)
	}, func(live bool) {
		newIssue := func() {
			primaryActionButton("iss-empty-new", "plus", "New Issue", func() {
				is.NewModalOpen.Set(true)
			})
		}
		spec := theme.EmptyStateSpec{
			Icon:   "circle.inset.filled",
			Title:  "No known issues",
			Body:   "The sample size is zero. Create a local issue to track work or hand it to an agent in a thread.",
			Action: newIssue,
			Hints: []theme.EmptyHint{
				{Keys: []string{"⌘", "K"}, Text: "Jump to any issue by code or title"},
				{Keys: []string{"⌘", "N"}, Text: "Start a thread for the work right away"},
			},
		}
		if live {
			spec.Icon = "magnifyingglass"
			spec.Title = "No issues match"
			spec.Body = "Nothing matches the search and filters. Clear them to see every issue."
			spec.Hints = nil
			spec.Action = func() {
				subtleActionButton("iss-empty-reset", "xmark", "Clear Filters", false, func() {
					is.Search.Set("")
					is.StateFilter.Set("")
					is.PriorityFilter.Set(-1)
					is.LabelFilter.Set("")
				})
				newIssue()
			}
		}
		theme.EmptyStateWith(spec)
	})
}

func hasLiveIssues(issues []protocol.Issue) bool {
	return slices.ContainsFunc(issues, func(iss protocol.Issue) bool { return iss.ArchivedAt == nil })
}

func renderIssueListRow(st *state.AppState, is *issuesPageState, iss protocol.Issue, anySelected func() bool, pal *ui.Memo[theme.Palette], narrow, beside bool) {
	id := iss.ID
	selected := func() bool { return is.SelectedIssueID.Get() == id }
	checked := func() bool { return is.Selected.Has(id) }
	hovered := ui.NewSignal(false)

	outer := ui.Row().Key("iss-row-wrap-"+id).
		Style(
			style.Width(style.Fill), style.Padding(0, theme.Space8), style.Gap(theme.Space8), style.Align(style.Center), style.NoShrink(true),
			style.Height(recordHeight(narrow)), style.Radius(theme.RowRadius), theme.HoverFade,
			style.Dynamic(func() style.Attr {
				cp := pal.Get()
				if selected() || checked() {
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
			if ui.Untrack(selected) {
				barH := max(r.H-16, min(r.H, 12))
				pt.Fill(ui.Rect{X: r.X, Y: r.Y + (r.H-barH)/2, W: 2, H: barH}, style.Palette.Accent, 1)
			}
		}).
		OnHover(func(in bool) { hovered.Set(in) })

	outer.Children(func() {
		rowCheck("iss-chk-"+id, checked, func() bool { return hovered.Get() || anySelected() }, func() {
			is.Selected.Toggle(id)
		}, pal)

		row := ui.ButtonBase().Key("iss-row-"+id).
			Style(style.Grow(1), style.MinWidth(0), style.Shrink(1), style.Height(style.Fill), style.Align(style.Center), style.Gap(theme.Space8), style.Cursor(style.CursorPointer)).
			Label(iss.Code + " " + iss.Title)
		row.OnClick(func() {
			openIssue(st, is, iss)
		})

		row.Children(func() {
			if !narrow {
				codeCell(iss.Code)
			}
			recordLines(narrow, func() {
				rowTitle(iss.Title)
				if beside {
					return
				}
				if n := len(iss.LinkedThreadIDs); n > 0 {
					linkedThreadsMark(n)
				}
				if narrow {
					ui.Spacer()
					dateCell(iss.UpdatedAt)
				}
			}, func() {
				if narrow {
					theme.Label(theme.Readout, iss.Code, style.Palette.TextMuted).Style(style.SingleLine(true), style.NoShrink(true))
					if beside {
						ui.Spacer()
						icon, col := priorityGlyph(ui.Untrack(pal.Get), iss.Priority)
						theme.Icon(icon, 12, col).Tooltip(issuePriorityLabel(iss.Priority))
						return
					}
				} else {
					ui.Spacer()
				}
				ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8), style.NoShrink(true)).Children(func() {
					issueLabelChips(st, iss.LabelIDs)
				})
				if narrow {
					ui.Spacer()
				}
				priorityCell(iss.Priority)
				if narrow {
					recordMeta(iss.Assignee)
				} else {
					cell(theme.Small, iss.Assignee, style.Palette.TextMuted, colAssignee)
					dateCell(iss.UpdatedAt)
				}
			})
		})
	})
}

// linkedThreadsMark shows how many threads work on an issue.
func linkedThreadsMark(n int) {
	ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space4), style.NoShrink(true)).Tooltip(fmt.Sprintf("%d linked threads", n)).Children(func() {
		theme.Icon("bubble.left.and.bubble.right", 12, style.Palette.TextMuted)
		theme.Tabular(theme.Small.Apply(ui.Textf("%d", n))).Style(style.TextColor(style.Palette.TextMuted))
	})
}

// issueLabelChips draws an issue's labels as dot chips, at most two then +n.
func issueLabelChips(st *state.AppState, ids []string) {
	fallback := ui.Untrack(theme.Current).Info
	var names []string
	var hues []style.Color
	for _, lid := range ids {
		if lb, ok := findIssueLabel(st.IssueLabels, lid); ok {
			names = append(names, lb.Name)
			hues = append(hues, parseColorOr(lb.Color, fallback))
		}
	}
	dotChips(names, hues)
}

// priorityCell is the fixed-width priority column: icon and Small text.
func priorityCell(pr protocol.IssuePriority) {
	icon, col := priorityGlyph(ui.Untrack(theme.Current), pr)
	ui.Row().Style(style.Width(colPriority), style.Align(style.Center), style.Justify(style.End), style.Gap(theme.Space6), style.NoShrink(true)).Children(func() {
		theme.Icon(icon, 12, col)
		theme.Small.Apply(ui.Text(issuePriorityLabel(pr))).Style(style.TextColor(func() style.Color {
			pal := theme.Current()
			if pr == protocol.IssuePriorityNone {
				return pal.TextFaint
			}
			return pal.TextSecondary
		}), style.SingleLine(true))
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
func renderIssuesBoard(st *state.AppState, is *issuesPageState, states *ui.Memo[[]protocol.IssueState], filtered *ui.Memo[[]protocol.Issue], pal *ui.Memo[theme.Palette]) {
	ui.Show(func() bool { return len(states.Get()) == 0 }, func() {
		renderIssueStatesLoading()
	}, func() {
		board := ui.ScrollView().Key("issues-board-scroll").
			Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), style.Padding(theme.Space12, theme.Space12), style.Gap(theme.Space8), style.Align(style.Stretch)).
			TrackScroll(is.BoardScroll)
		size := board.Size()
		// Stable under filtering and drag. Let all six default states fit
		// on a laptop and retain horizontal scrolling on smaller screens.
		colWidth := ui.NewMemo(func() float32 {
			n := float32(max(1, len(states.Get())))
			return min(320, max(180, (size.Get().Width-2*theme.Space12-(n-1)*theme.Space8)/n))
		})
		board.Children(func() {
			ui.For(states, func(s protocol.IssueState) string { return s.ID }, func(stDef protocol.IssueState) {
				colIssues := ui.NewMemoFunc(func() []protocol.Issue {
					var out []protocol.Issue
					for _, iss := range filtered.Get() {
						if iss.StateID == stDef.ID {
							out = append(out, iss)
						}
					}
					return out
				}, nil)

				dragOver := ui.NewSignal(false)
				col := ui.Column().Key("kanban-col-"+stDef.ID).
					Style(
						style.Width(colWidth.Get), style.Height(style.Fill),
						style.Padding(theme.Space4, theme.Space6, theme.Space6, theme.Space6),
						style.Radius(theme.CardRadius),
						style.BorderWidth(theme.HairlineWidth),
						style.Gap(theme.Space6), style.NoShrink(true),
						theme.HoverFade,
						style.Background(func() style.Color {
							p := pal.Get()
							if dragOver.Get() {
								return stateColor(p, stDef).Alpha(0.13)
							}
							return p.Panel.Mix(p.Text, 0.025)
						}),
						style.BorderColor(func() style.Color {
							if dragOver.Get() {
								return stateColor(pal.Get(), stDef)
							}
							return pal.Get().BorderSubtle
						}),
					).
					OnDragOver(func(_ dragIssueCard, over bool) {
						dragOver.Set(over)
					}).
					OnDrop(func(dropped dragIssueCard, _ ui.Point) {
						dragOver.Set(false)
						moveIssueToState(st, dropped.IssueID, stDef.ID, stDef.Name)
					})

				// A light top wash tints each lane using the workflow state's color.
				col.Draw(func(pt *ui.Painter, r ui.Rect) {
					hue := stateColor(pal.Peek(), stDef)
					pt.FillGradient(r, ui.LinearGradient{Angle: 180, From: hue.Alpha(0.095), To: hue.Alpha(0), End: min(1, 148/max(1, r.H))}, theme.CardRadius)
				})
				col.Children(func() {
					ui.Row().
						Style(style.Width(style.Fill), style.Height(32), style.Align(style.Center), style.Padding(0, theme.Space2, 0, theme.Space6), style.Gap(theme.Space6), style.NoShrink(true)).
						Children(func() {
							ui.DynamicOn(func() style.Color { return stateColor(pal.Get(), stDef) }, func(c style.Color) {
								theme.Lamp(c)
							})
							theme.BodyStrong.Apply(ui.Text(stDef.Name)).Style(style.TextColor(style.Palette.Text), style.SingleLine(true), style.MinWidth(0), style.Shrink(1)).Tooltip(stDef.Name)
							theme.Tabular(theme.Readout.Apply(ui.Text(func() string {
								return fmt.Sprintf("%d", len(colIssues.Get()))
							}))).Style(style.TextColor(func() style.Color { return pal.Get().TextMuted }), style.SingleLine(true))
							ui.Box().Style(style.Grow(1))
							theme.Button("kanban-add-"+stDef.ID, theme.ButtonSpec{
								Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "plus", Tooltip: "Add issue to " + stDef.Name,
							}).OnClick(func() {
								is.NewStateID.Set(stDef.ID)
								is.NewModalOpen.Set(true)
							})
						})

					ui.ScrollView().Key("kanban-col-scroll-"+stDef.ID).
						Style(style.Grow(1), style.Width(style.Fill), style.Gap(theme.Space6)).
						Children(func() {
							ui.Show(func() bool { return len(colIssues.Get()) == 0 }, func() {
								ui.Row().Style(style.Width(style.Fill), style.Padding(theme.Space16, theme.Space8), style.Radius(theme.RowRadius), style.BorderWidth(theme.HairlineWidth), style.BorderColor(func() style.Color { return stateColor(pal.Get(), stDef).Alpha(0.18) }), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
									theme.Small.Apply(ui.Text("Drop issues here")).Style(style.TextColor(func() style.Color { return pal.Get().TextMuted }))
								})
							}, func() {
								ui.Dynamic(func() {
									for _, iss := range colIssues.Get() {
										renderKanbanCard(st, is, iss, pal)
									}
								})
							})
						})

					addRow := theme.ButtonFrame("kanban-foot-add-"+stDef.ID, theme.ButtonGhost, theme.SizeDefault, false).
						Style(style.Width(style.Fill), style.Justify(style.Start)).
						Label("New issue in " + stDef.Name)
					addRow.OnClick(func() {
						is.NewStateID.Set(stDef.ID)
						is.NewModalOpen.Set(true)
					})
					addRow.Children(func() {
						theme.Icon("plus", 12, style.Palette.TextMuted)
						theme.Small.Apply(ui.Text("New issue")).Style(style.SingleLine(true))
					})
				})
			})
		})
	})
}

func renderKanbanCard(st *state.AppState, is *issuesPageState, iss protocol.Issue, pal *ui.Memo[theme.Palette]) {
	p := pal.Get()
	id := iss.ID
	selected := func() bool { return is.SelectedIssueID.Get() == id }

	dragging := ui.NewSignal(false)
	card := theme.CardButton("kanban-card-"+id).
		Style(
			style.Width(style.Fill),
			style.Padding(theme.Space8, theme.Space12, theme.Space12, theme.Space12),
			style.Shadow(style.BoxShadow{Y: 2, Blur: 4, Color: p.CardShadow}),
			style.Hover(style.BorderColor(p.Accent.Alpha(0.47))),
			ui.LiveOpacity(func() float32 {
				if dragging.Get() {
					return 0.48
				}
				return 1
			}),
			style.Dynamic(func() style.Attr {
				if selected() {
					return style.BorderColor(pal.Get().FocusRing)
				}
				return style.Attr{}
			}),
		).
		Label(iss.Code + " " + iss.Title).
		Drag(dragIssueCard{IssueID: id}).OnDragging(dragging.Set)
	card.OnClick(func() {
		openIssue(st, is, iss)
	})

	card.Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(theme.Space6)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Height(theme.SizeCompact.Height()), style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
				theme.Tabular(theme.Readout.Apply(ui.Text(iss.Code))).Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
				ui.Box().Style(style.Grow(1))
				icon, col := priorityGlyph(p, iss.Priority)
				theme.Icon(icon, 12, col).Tooltip(issuePriorityLabel(iss.Priority))
			})
			theme.BodyStrong.Apply(ui.Text(iss.Title)).Style(style.TextColor(style.Palette.Text), style.LineHeight(1.35), style.Width(style.Fill))
			if len(iss.LabelIDs) > 0 || iss.Assignee != "" || len(iss.LinkedThreadIDs) > 0 {
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Wrap(true), style.Gap(theme.Space6), style.Margin(theme.Space2, 0, 0, 0)).Children(func() {
					issueLabelChips(st, iss.LabelIDs)
					ui.Box().Style(style.Grow(1))
					if n := len(iss.LinkedThreadIDs); n > 0 {
						linkedThreadsMark(n)
					}
					if iss.Assignee != "" {
						recordMeta(iss.Assignee)
					}
				})
			}
		})
	})
}

func moveIssueToState(st *state.AppState, issueID, targetStateID, targetStateName string) {
	i := slices.IndexFunc(st.Issues, func(x protocol.Issue) bool { return x.ID == issueID })
	if i < 0 || st.Issues[i].StateID == targetStateID {
		return
	}
	st.PushToast(state.ToastInfo, "Issue moved", fmt.Sprintf("%s moved to %s", st.Issues[i].Code, targetStateName))
	changeIssue(st, issueID, func(cur *protocol.Issue) {
		cur.StateID, cur.UpdatedAt = targetStateID, time.Now()
	}, func(cur *protocol.Issue, tried, was protocol.Issue) {
		back(&cur.StateID, tried.StateID, was.StateID)
	}, protocol.MethodIssueMove, protocol.IssueMoveParams{ID: issueID, StateID: targetStateID})
}

func setIssuePriority(st *state.AppState, id string, priority protocol.IssuePriority) {
	changeIssue(st, id, func(cur *protocol.Issue) {
		cur.Priority, cur.UpdatedAt = priority, time.Now()
	}, func(cur *protocol.Issue, tried, was protocol.Issue) {
		back(&cur.Priority, tried.Priority, was.Priority)
	}, protocol.MethodIssueUpdate, protocol.IssueUpdateParams{ID: id, Priority: &priority})
}

func toggleIssueLabel(st *state.AppState, id, labelID string) {
	i := slices.IndexFunc(st.Issues, func(x protocol.Issue) bool { return x.ID == id })
	if i < 0 {
		return
	}
	had := slices.Contains(st.Issues[i].LabelIDs, labelID)
	with := func(labels []string, on bool) []string {
		out := slices.DeleteFunc(append([]string{}, labels...), func(x string) bool { return x == labelID })
		if on {
			out = append(out, labelID)
		}
		return out
	}
	labels := with(st.Issues[i].LabelIDs, !had)
	changeIssue(st, id, func(cur *protocol.Issue) {
		cur.LabelIDs = labels
	}, func(cur *protocol.Issue, _, _ protocol.Issue) {
		cur.LabelIDs = with(cur.LabelIDs, had)
	}, protocol.MethodIssueUpdate, protocol.IssueUpdateParams{ID: id, LabelIDs: labels})
}

func (p *Pages) renderIssueDetailPanel(st *state.AppState, id string, states *ui.Memo[[]protocol.IssueState], pal *ui.Memo[theme.Palette]) {
	is := &p.Issues
	ensureIssuesMaps(is)
	findIssue := func() *protocol.Issue {
		for i := range st.Issues {
			if st.Issues[i].ID == id {
				return &st.Issues[i]
			}
		}
		return nil
	}
	iss := findIssue()
	if iss == nil {
		return
	}
	if !is.CommentsFetched[id] && !is.CommentsLoading[id] {
		ui.Current().Post(func() {
			fetchIssueComments(st, is, id, false)
		})
	}

	ui.Column().Key("issue-detail-"+id).
		Style(style.Width(style.Percent(60)), style.MinWidth(372), style.MaxWidth(460), style.Height(style.Fill), style.Background(func() style.Color { return pal.Get().Panel }), style.NoShrink(true), style.Overflow(style.Clip)).
		Children(func() {
			// Header
			ui.Row().Style(style.Width(style.Fill), style.Height(theme.PageBarHeight), style.Padding(0, theme.Space8, 0, theme.Space20), style.Align(style.Center), style.Justify(style.SpaceBetween), style.NoShrink(true)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
					theme.Caption.Apply(ui.Text("Issue Detail")).Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
					theme.Tabular(theme.Readout.Apply(ui.Text(iss.Code))).Style(style.TextColor(func() style.Color { return pal.Get().TextMuted }), style.SingleLine(true))
				})
				ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space4)).Children(func() {
					subtleActionButton("iss-det-thread", "square.and.pencil", "Start Thread", false, func() {
						cur := findIssue()
						if cur == nil {
							return
						}
						st.Navigate(state.Route{Kind: state.RouteNew, Query: cur.Code + ": " + cur.Title})
					})
					theme.Button("iss-det-close", theme.ButtonSpec{Variant: theme.ButtonGhost, Icon: "xmark", Tooltip: "Close panel"}).OnClick(func() {
						is.SelectedIssueID.Set("")
						if st.ActiveRoute().Kind == state.RouteIssueDetail {
							st.Navigate(state.Route{Kind: state.RouteIssues})
						}
					})
				})
			})
			ui.ScrollView().Key("iss-det-scroll").
				TrackScroll(is.DetailScroll).
				Style(style.Grow(1), style.Width(style.Fill), style.Padding(theme.Space4, theme.Space20, theme.Space24, theme.Space20), style.Gap(theme.Space20)).
				Children(func() {
					theme.Heading.Apply(ui.Text(func() string {
						st.Track(state.DomainData)
						if cur := findIssue(); cur != nil {
							return cur.Title
						}
						return ""
					})).Style(style.TextColor(style.Palette.Text), style.LineHeight(1.3), style.Width(style.Fill))

					// Properties: state, priority, labels, assignee, dates.
					ui.Column().Style(style.Width(style.Fill)).Children(func() {
						propRow("State", func() {
							propMenu("iss-pick-state", "State", func() string {
								st.Track(state.DomainData)
								cur := findIssue()
								if cur == nil {
									return "None"
								}
								return nonEmpty(stateNameByID(states.Get(), cur.StateID), "None")
							}, func(m *ui.Menu) {
								cur := findIssue()
								curState := ""
								if cur != nil {
									curState = cur.StateID
								}
								for _, s := range states.Peek() {
									sid := s.ID
									sname := s.Name
									m.Item(sname).Radio(curState == sid).OnClick(func() {
										moveIssueToState(st, id, sid, sname)
									})
								}
							}, pal)
						})

						propRow("Priority", func() {
							propMenu("iss-pick-prio", "Priority", func() string {
								st.Track(state.DomainData)
								if cur := findIssue(); cur != nil {
									return issuePriorityLabel(cur.Priority)
								}
								return issuePriorityLabel(protocol.IssuePriorityNone)
							}, func(m *ui.Menu) {
								cur := findIssue()
								curPrio := protocol.IssuePriorityNone
								if cur != nil {
									curPrio = cur.Priority
								}
								for _, pr := range []protocol.IssuePriority{
									protocol.IssuePriorityUrgent,
									protocol.IssuePriorityHigh,
									protocol.IssuePriorityMedium,
									protocol.IssuePriorityLow,
									protocol.IssuePriorityNone,
								} {
									pv := pr
									m.Item(issuePriorityLabel(pv)).Radio(curPrio == pv).OnClick(func() {
										setIssuePriority(st, id, pv)
									})
								}
							}, pal)
						})

						propRow("Labels", func() {
							ui.Dynamic(func() {
								st.Track(state.DomainData)
								cur := findIssue()
								if cur != nil {
									issueLabelChips(st, cur.LabelIDs)
								}
								if len(st.IssueLabels) > 0 {
									renderFilterMenu("iss-pick-labels", "Labels", func() bool { return false }, func(m *ui.Menu) {
										cur := findIssue()
										for _, lb := range st.IssueLabels {
											lid := lb.ID
											has := cur != nil && slices.Contains(cur.LabelIDs, lid)
											m.Item(lb.Name).Checked(has).OnClick(func() {
												toggleIssueLabel(st, id, lid)
											})
										}
									}, func() string { return "" }, pal)
								}
							})
						})
						propRow("Assignee", func() {
							theme.Body.Apply(ui.Text(func() string {
								st.Track(state.DomainData)
								if cur := findIssue(); cur != nil {
									return nonEmpty(cur.Assignee, "Unassigned")
								}
								return "Unassigned"
							})).Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
						})
						propRow("Updated", func() {
							theme.Tabular(theme.Body.Apply(ui.Text(func() string {
								st.Track(state.DomainData)
								if cur := findIssue(); cur != nil {
									return formatRelTime(cur.UpdatedAt)
								}
								return "—"
							}))).Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
						})
					})

					// Description (Markdown viewer + inline editor)
					detailSection("iss-desc-card", "Description", -1, func() {
						ui.Show(is.Drafts(id).Editing.Get, func() {
							ui.Row().Style(style.Gap(theme.Space6)).Children(func() {
								subtleActionButton("iss-desc-cancel", "", "Cancel", false, func() {
									is.Drafts(id).Editing.Set(false)
								})
								primaryActionButton("iss-desc-save", "checkmark", "Save", func() {
									desc := is.Drafts(id).Desc.Peek()
									is.Drafts(id).Editing.Set(false)
									changeIssue(st, id, func(cur *protocol.Issue) {
										cur.Description, cur.UpdatedAt = desc, time.Now()
									}, func(cur *protocol.Issue, tried, was protocol.Issue) {
										back(&cur.Description, tried.Description, was.Description)
										// What was written stays, to be saved again.
										is.Drafts(id).Editing.Set(true)
									}, protocol.MethodIssueUpdate, protocol.IssueUpdateParams{ID: id, Description: &desc})
								})
							})
						}, func() {
							ghostActionButton("iss-desc-edit", "square.and.pencil", "Edit", func() {
								if cur := findIssue(); cur != nil {
									is.Drafts(id).Desc.Set(cur.Description)
								}
								is.Drafts(id).Editing.Set(true)
							})
						})
					}, func() {
						ui.Show(is.Drafts(id).Editing.Get, func() {
							ui.TextArea(is.Drafts(id).Desc).
								Placeholder("Write issue description in Markdown...").
								Key("iss-desc-input").
								Style(style.Width(style.Fill), style.Height(120))
						}, func() {
							ui.Dynamic(func() {
								st.Track(state.DomainData)
								cur := findIssue()
								if cur == nil || strings.TrimSpace(cur.Description) == "" {
									theme.Body.Apply(ui.Text("No description yet.")).Style(style.TextColor(func() style.Color { return pal.Get().TextFaint }))
								} else {
									markdown.View(cur.Description, &p.MarkdownOpts).
										Key("iss-desc-md-" + id).
										Style(style.Width(style.Fill))
								}
							})
						})
					})

					// Relations
					detailSection("iss-rel-card", "Relations", -1, nil, func() {
						ui.Dynamic(func() {
							st.Track(state.DomainData)
							p := pal.Get()
							cur := findIssue()
							if cur == nil || len(cur.Relations) == 0 {
								theme.Small.Apply(ui.Text("No linked blocking or related issues.")).Style(style.TextColor(p.TextFaint))
							} else {
								for _, rel := range cur.Relations {
									r := rel
									ui.Row().Key("iss-rel-"+r.ID).Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space6)).Children(func() {
										ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
											theme.NeutralChip(string(r.Kind))
											theme.Tabular(theme.Mono.Apply(ui.Text(r.TargetCode))).Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
											theme.Body.Apply(ui.Text(r.TargetTitle)).Style(style.TextColor(p.TextSecondary), style.SingleLine(true))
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
													st.Touch(state.DomainData)
												}
											})
										})
									})
								}
							}
						})

						// Add relation controls (wired to issue.relationAdd)
						ui.Row().Key("iss-rel-add-row").Style(style.Width(style.Fill), style.Wrap(true), style.Gap(theme.Space6), style.Align(style.Center)).Children(func() {
							renderFilterMenu("iss-rel-kind", "Kind", func() bool {
								return is.NewRelationKind.Get() != ""
							}, func(m *ui.Menu) {
								cur := is.NewRelationKind.Peek()
								for _, k := range []protocol.IssueRelationKind{
									protocol.IssueRelationBlocks,
									protocol.IssueRelationBlockedBy,
									protocol.IssueRelationRelated,
									protocol.IssueRelationDuplicate,
								} {
									kind := k
									m.Item(string(kind)).Radio(cur == kind).OnClick(func() {
										is.NewRelationKind.Set(kind)
									})
								}
							}, func() string { return string(is.NewRelationKind.Get()) }, pal)

							renderThreadFilterMenu("iss-rel-target", "Target", is.NewRelationTargetID, func(m *ui.Menu) {
								curTarget := is.NewRelationTargetID.Peek()
								hasAny := false
								for _, other := range st.Issues {
									if other.ID == id || other.ArchivedAt != nil {
										continue
									}
									hasAny = true
									oid := other.ID
									lbl := strings.TrimSpace(other.Code + " " + other.Title)
									m.Item(lbl).Radio(curTarget == oid).OnClick(func() {
										is.NewRelationTargetID.Set(oid)
									})
								}
								if !hasAny {
									m.Item("No other issues").Disabled(true)
								}
							}, func() string {
								st.Track(state.DomainData)
								tid := is.NewRelationTargetID.Get()
								for _, other := range st.Issues {
									if other.ID == tid {
										return nonEmpty(other.Code, other.Title)
									}
								}
								return ""
							}, pal)

							subtleActionButton("iss-rel-add-btn", "plus", "Add Relation", false, func() {
								targetID := strings.TrimSpace(is.NewRelationTargetID.Peek())
								if targetID == "" || targetID == id {
									return
								}
								kind := is.NewRelationKind.Peek()
								if kind == "" {
									kind = protocol.IssueRelationRelated
								}
								var created protocol.IssueRelation
								is.sending.run(st, "relation", func(ctx context.Context) error {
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
										st.Touch(state.DomainData)
									}
									is.NewRelationTargetID.Set("")
									st.PushToast(state.ToastSuccess, "Relation added", string(kind))
								})
							}).Disabled(is.sending.has("relation"))
						})
					})

					// Linked Threads & PRs
					detailSection("iss-links-card", "Linked Threads & Pull Requests", -1, nil, func() {
						ui.Dynamic(func() {
							st.Track(state.DomainData, state.DomainThreads)
							p := pal.Get()
							cur := findIssue()
							if cur == nil || (len(cur.LinkedThreadIDs) == 0 && len(cur.LinkedPRURLs) == 0) {
								theme.Small.Apply(ui.Text("No threads or PRs linked yet.")).Style(style.TextColor(p.TextFaint))
								return
							}
							for _, tid := range cur.LinkedThreadIDs {
								threadID := tid
								label := threadID
								if th, ok := st.FindThread(threadID); ok && th.Title != "" {
									label = th.Title
								}
								ghostActionButton("iss-lnk-th-"+threadID, "bubble.left.and.bubble.right", label, func() {
									st.OpenOrFocusThread(threadID)
								})
							}
							for i, prURL := range cur.LinkedPRURLs {
								ui.Row().Key(fmt.Sprintf("iss-lnk-pr-%d", i)).Style(style.Align(style.Center), style.Gap(theme.Space6), style.Padding(0, theme.Space8), style.Height(theme.SizeDefault.Height())).Children(func() {
									theme.Icon("arrow.triangle.pull", theme.IconControl, style.Palette.TextMuted)
									theme.Mono.Apply(ui.Text(prURL)).Style(style.TextColor(p.TextSecondary), style.SingleLine(true))
								})
							}
						})
					})

					// Comments
					detailSection("iss-comments-card", "Comments", -1, nil, func() {
						ui.Dynamic(func() {
							_ = is.commentsRev.Get()
							if why := is.commentsProblem[id]; why != "" {
								theme.Small.Apply(ui.Text("Couldn't load the comments: "+why)).Style(style.TextColor(func() style.Color { return pal.Get().DangerInk }), style.Width(style.Fill))
							}
							for _, cm := range is.Comments[id] {
								commentCard("iss-cm-"+cm.ID, cm.Author, cm.CreatedAt, func() {
									markdown.View(cm.Body, &p.MarkdownOpts).
										Key("iss-cm-md-" + cm.ID).
										Style(style.Width(style.Fill))
								})
							}
						})
						ui.TextArea(is.Drafts(id).Comment).
							Placeholder("Add a comment...").
							Key("iss-cm-draft").
							Style(style.Width(style.Fill), style.Height(64))
						ui.Row().Style(style.Width(style.Fill), style.Justify(style.End)).Children(func() {
							primaryActionButton("iss-cm-post", "checkmark", "Comment", func() {
								body := strings.TrimSpace(is.Drafts(id).Comment.Peek())
								if body == "" {
									return
								}
								author := st.Preferences.UserName
								if author == "" {
									author = "local"
								}
								var created protocol.IssueComment
								is.sending.run(st, "comment-"+id, func(ctx context.Context) error {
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
									if !slices.ContainsFunc(is.Comments[id], func(cm protocol.IssueComment) bool { return cm.ID == created.ID }) {
										is.Comments[id] = append(is.Comments[id], created)
									}
									is.commentsRev.Set(is.commentsRev.Peek() + 1)
									clearSent(is.Drafts(id).Comment, body)
								})
							}).Disabled(is.sending.has("comment-" + id))
						})
					})
				})
		})
}

func renderNewIssueModal(st *state.AppState, is *issuesPageState, states *ui.Memo[[]protocol.IssueState], pal *ui.Memo[theme.Palette]) {
	projectOfNew(st, is.NewModalOpen, func() {
		beside := ""
		for _, iss := range st.Issues {
			if iss.ID == is.SelectedIssueID.Peek() {
				beside = iss.ProjectID
			}
		}
		is.NewProject.Set(likelyProject(st, func(protocol.Project) bool { return true }, beside, is.NewProject.Peek()))
	})
	ui.DialogBase(is.NewModalOpen, func(backdrop, panel ui.Element) {
		backdrop.Style(style.Background(func() style.Color { return pal.Get().Scrim }), style.Align(style.Center), style.Justify(style.Center), style.Padding(theme.Space24))
		theme.ModalSurface(panel, theme.Palette{}).
			Key("new-issue-modal").
			Style(
				style.Width(520),
				style.Padding(theme.Space20),
				style.Gap(theme.Space12),
				theme.Enter(theme.EnterPop),
			)

		theme.Heading.Apply(ui.Text("New Issue")).Style(style.TextColor(style.Palette.Text))
		renderProjectChoice(st, "new-iss-project", is.NewProject, func(protocol.Project) string { return "" }, "No project", is.NewProject.Set, pal)
		theme.Field(is.NewTitle, theme.FieldSpec{}).
			Placeholder("Issue title...").
			Key("new-iss-title").
			Style(style.Width(style.Fill))
		ui.TextArea(is.NewDesc).
			Placeholder("Description (Markdown supported)...").
			Key("new-iss-desc").
			Style(style.Width(style.Fill), style.Height(110))

		ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
			renderThreadFilterMenu("new-iss-state", "State", is.NewStateID, func(m *ui.Menu) {
				cur := is.NewStateID.Peek()
				for _, s := range states.Peek() {
					sid := s.ID
					m.Item(s.Name).Radio(cur == sid).OnClick(func() {
						is.NewStateID.Set(sid)
					})
				}
			}, func() string { return nonEmpty(stateNameByID(states.Get(), is.NewStateID.Get()), "Default") }, pal)

			renderFilterMenu("new-iss-prio", "Priority", func() bool {
				return true
			}, func(m *ui.Menu) {
				cur := is.NewPriority.Peek()
				for _, pr := range []protocol.IssuePriority{
					protocol.IssuePriorityUrgent,
					protocol.IssuePriorityHigh,
					protocol.IssuePriorityMedium,
					protocol.IssuePriorityLow,
					protocol.IssuePriorityNone,
				} {
					pv := int(pr)
					m.Item(issuePriorityLabel(pr)).Radio(cur == pv).OnClick(func() {
						is.NewPriority.Set(pv)
					})
				}
			}, func() string { return issuePriorityLabel(protocol.IssuePriority(is.NewPriority.Get())) }, pal)

			theme.Field(is.NewAssignee, theme.FieldSpec{}).
				Placeholder("Assignee (optional)").
				Key("new-iss-assignee").
				Style(style.Grow(1))
		})

		ui.Row().Style(style.Width(style.Fill), style.Justify(style.End), style.Gap(theme.Space8), style.Margin(theme.Space6, 0, 0, 0)).Children(func() {
			ghostActionButton("new-iss-cancel", "", "Cancel", func() {
				is.NewModalOpen.Set(false)
			})
			primaryActionButton("new-iss-submit", "plus", "Create Issue", func() {
				title := strings.TrimSpace(is.NewTitle.Peek())
				if title == "" {
					return
				}
				params := protocol.IssueCreateParams{
					ProjectID:   is.NewProject.Peek(),
					Title:       title,
					Description: is.NewDesc.Peek(),
					StateID:     is.NewStateID.Peek(),
					Priority:    protocol.IssuePriority(is.NewPriority.Peek()),
					Assignee:    strings.TrimSpace(is.NewAssignee.Peek()),
				}
				var created protocol.Issue
				is.sending.run(st, "create", func(ctx context.Context) error {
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
					st.Issues = withNewest(st.Issues, created, func(x protocol.Issue) string { return x.ID })
					is.SelectedIssueID.Set(created.ID)
					is.NewTitle.Set("")
					is.NewDesc.Set("")
					is.NewAssignee.Set("")
					is.NewModalOpen.Set(false)
					st.Touch(state.DomainData)
					st.PushToast(state.ToastSuccess, "Issue created", nonEmpty(created.Code, created.ID)+" · "+created.Title)
				})
			}).Disabled(is.sending.has("create"))
		})
	})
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
