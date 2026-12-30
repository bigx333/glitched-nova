package mobile

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/issueboard"
	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// issuesUI is what the Issues tab and the screen of one issue hold.
type issuesUI struct {
	open *ui.Signal[string] // the issue whose screen is shown, or ""
	talk state.IssueTalk

	search, project *ui.Signal[string]
	more            map[string]int // rows shown beyond the first ones, by issueGroup.more
	moreRev         *ui.Signal[int]
	scroll          *ui.ScrollState
	refreshing      *ui.Signal[bool]

	filters issueFilters
	picking issuePicking
	board   issueBoard
	relate  issueRelate

	stateSheet, prioritySheet, labelsSheet *ui.Signal[bool]

	formSheet *ui.Signal[bool]
	formFor   *ui.Signal[string]    // the one of forms that it shows
	forms     map[string]*issueForm // by hub and issue; what is half written stays
}

func newIssuesUI() *issuesUI {
	return &issuesUI{
		open: ui.NewSignal(""), search: ui.NewSignal(""), project: ui.NewSignal(""),
		more: make(map[string]int), moreRev: ui.NewSignal(0), scroll: ui.NewScrollState(), refreshing: ui.NewSignal(false),
		filters: newIssueFilters(), picking: newIssuePicking(), board: newIssueBoard(), relate: newIssueRelate(), stateSheet: ui.NewSignal(false), prioritySheet: ui.NewSignal(false), labelsSheet: ui.NewSignal(false),
		formSheet: ui.NewSignal(false), formFor: ui.NewSignal(""), forms: make(map[string]*issueForm),
	}
}

func (is *issuesUI) sheets() []*ui.Signal[bool] {
	return []*ui.Signal[bool]{is.stateSheet, is.prioritySheet, is.labelsSheet, is.formSheet, is.filters.open, is.picking.sheet, is.relate.open, is.board.moveSheet}
}

func (is *issuesUI) closeSheets() {
	for _, open := range is.sheets() {
		open.Set(false)
	}
}

func (is *issuesUI) sheetOpen() bool {
	return slices.ContainsFunc(is.sheets(), func(open *ui.Signal[bool]) bool { return open.Peek() })
}

// leaveHub closes what is open of the last hub. What is written about its
// issues stays, by hub and issue.
func (is *issuesUI) leaveHub() {
	is.open.Set("")
	is.project.Set("")
	is.filters.state.Set("")
	is.filters.label.Set("")
	clear(is.more)
	is.closeSheets()
	is.picking.stop()
	is.board.leaveHub()
	is.refreshing.Set(false)
	is.talk = is.talk.OnlyDrafts()
}

const (
	issueRowsFirst = 30 // of a state that is not closed, and of each when searching
	issueRowsMore  = 50
)

// issueRow is all that a row of the Issues tab shows. card is what else a card
// of the board shows, to tell when it changes.
type issueRow struct {
	id, code, title, meta, card string
	priority                    protocol.IssuePriority
}

type issueGroup struct {
	state protocol.IssueState
	more  string // its key in issuesUI.more
	total int
	rows  []issueRow
}

type issuesView struct {
	waiting bool // The hub has not sent its issues yet.
	why     state.IssuesMissing
	any     bool // There are issues, also if none pass the filters.
	groups  []issueGroup
}

func (g issueGroup) equal(o issueGroup) bool {
	return g.state == o.state && g.total == o.total && slices.Equal(g.rows, o.rows)
}

func (v issuesView) equal(o issuesView) bool {
	return v.waiting == o.waiting && v.why == o.why && v.any == o.any && slices.EqualFunc(v.groups, o.groups, issueGroup.equal)
}

func closedIssueState(st protocol.IssueState) bool {
	return st.Category == protocol.IssueCategoryCompleted || st.Category == protocol.IssueCategoryCanceled
}

func newIssuesView(st *state.AppState, is *issuesUI) issuesView {
	all := state.IssueFilter{Priority: state.AnyIssuePriority}
	shown := all
	shown.Query, shown.ProjectID = is.search.Get(), is.project.Get()
	shown.StateID, shown.LabelID, shown.Priority = is.filters.state.Get(), is.filters.label.Get(), is.filters.priority.Get()
	return is.viewOf(st, all, shown, is.board.on.Get())
}

// viewOf has the issues that pass shown, by state, of a list that has all. For
// the board it also has the states without issues, and doesn't fold the closed
// ones.
func (is *issuesUI) viewOf(st *state.AppState, all, shown state.IssueFilter, board bool) issuesView {
	states, issues := st.OrderedIssueStates(), shown.Of(st.Issues)
	v := issuesView{any: len(all.Of(st.Issues)) > 0}
	if v.waiting = states == nil || !v.any && !st.IssuesListed(); v.waiting {
		v.why = st.WhyNoIssues()
	}
	for _, ws := range states {
		g := issueGroup{state: ws, more: shown.CaptainID + "/" + ws.ID}
		show := is.more[g.more]
		if board || !closedIssueState(ws) || strings.TrimSpace(shown.Query) != "" || shown.StateID != "" {
			show += issueRowsFirst
		}
		column := issueboard.Column(issues, ws.ID)
		g.total = len(column)
		for _, iss := range column[:min(show, g.total)] {
			g.rows = append(g.rows, newIssueRow(st, iss, shown.ProjectID == ""))
		}
		if g.total > 0 || board && (shown.StateID == "" || shown.StateID == ws.ID) {
			v.groups = append(v.groups, g)
		}
	}
	return v
}

func newIssueRow(st *state.AppState, iss protocol.Issue, withProject bool) issueRow {
	meta := []string{iss.Code}
	if iss.Priority != protocol.IssuePriorityNone {
		meta = append(meta, state.IssuePriorityLabel(iss.Priority))
	}
	if name := projectNameByID(st, iss.ProjectID); withProject && name != "" {
		meta = append(meta, name)
	}
	if names := issueLabelNames(st, &iss); names != "" {
		meta = append(meta, names)
	}
	card := fmt.Sprintf("%q %d", iss.Assignee, len(iss.LinkedThreadIDs))
	for _, lb := range st.IssueLabelsOf(iss.LabelIDs) {
		card += fmt.Sprintf(" %q %s", lb.Name, lb.Color)
	}
	return issueRow{card: card, id: iss.ID, code: iss.Code, title: iss.Title, meta: strings.Join(meta, " · "), priority: iss.Priority}
}

func issuesOffline(st *state.AppState) bool {
	_ = st.Track(state.DomainConnection)
	return st.Connection != state.ConnConnected
}

func renderIssuesTab(st *state.AppState, s *Shell) {
	is := s.issues
	is.filters.watch(st)
	view := ui.NewMemoFunc(func() issuesView {
		_ = st.Track(state.DomainData)
		_ = is.moreRev.Get()
		return newIssuesView(st, is)
	}, issuesView.equal)
	picked := is.picking.of(view)

	ui.Box().Key("mobile-issues-wrap").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(8, 0, 4, 0), style.Gap(4), style.NoShrink(true)).Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Padding(0, ScreenMargin), style.Gap(8)).Children(func() {
					ui.Box().Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
						searchField("mobile-issues-search", is.search, "Search issues…", "Search issues")
					})
					is.board.button()
					is.filters.button()
				})
				renderIssueProjects(st, is)
			})
			ui.Show(func() bool { return is.board.on.Get() && view.Get().any && !view.Get().waiting }, func() {
				renderIssueBoard(st, s, view)
			}, func() {
				ui.ScrollView().Key("mobile-issues-scroll").
					TrackScroll(is.scroll).
					PullToRefresh(is.refreshing, func() { refreshIssues(st, is) }).
					Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).
					Children(func() {
						ui.Column().Style(style.Width(style.Fill), style.Padding(12, ScreenMargin, 96, ScreenMargin), style.Gap(GroupGap)).Children(func() {
							ui.Show(func() bool { return issuesOffline(st) && !view.Get().waiting }, func() {
								Notice(theme.ToneWarning, "Not connected to the hub. This list may be out of date.")
							})
							ui.Dynamic(func() { renderIssueGroups(st, s, view.Get()) })
						})
					})
			})
			ui.Show(is.picking.on.Get, func() { renderIssuePickBar(s, view, picked) })
		})
		renderIssuePickSheet(st, is, picked)
		ui.Show(func() bool { return !is.picking.on.Get() }, func() {
			addButton("mobile-issues-fab", "New issue", func() { openIssueForm(st, is, "") })
		})
	})
}

// addButton is the plus over the lower corner of a list.
func addButton(key, label string, add func()) {
	FloatingButton(label, plusIcon).
		Key(key).
		Style(style.Position(style.Absolute), style.Right(16), style.Bottom(16)).
		OnClick(func() {
			mygo.Haptics.Selection()
			add()
		})
}

var plusIcon = strokeIcon(func(path *ui.Path, r ui.Rect) {
	cx, cy := r.X+r.W/2, r.Y+r.H/2
	path.MoveTo(cx-7, cy).LineTo(cx+7, cy)
	path.MoveTo(cx, cy-7).LineTo(cx, cy+7)
})

// renderIssueProjects builds the project filter. It has the projects with
// issues, and shows only if there is something to choose.
func renderIssueProjects(st *state.AppState, is *issuesUI) {
	type choice struct{ id, name string }
	// Whether some issues are of no project, or of one that is not known.
	others := ui.NewMemo(func() bool {
		_ = st.Track(state.DomainData)
		return slices.ContainsFunc(st.Issues, func(iss protocol.Issue) bool {
			return iss.ArchivedAt == nil && projectNameByID(st, iss.ProjectID) == ""
		})
	})
	choices := ui.NewMemoFunc(func() []choice {
		_ = st.Track(state.DomainData)
		var out []choice
		for _, pr := range st.Projects {
			if slices.ContainsFunc(st.Issues, func(iss protocol.Issue) bool { return iss.ProjectID == pr.ID && iss.ArchivedAt == nil }) {
				out = append(out, choice{pr.ID, nonEmpty(pr.Name, pr.RootPath)})
			}
		}
		return out
	}, slices.Equal)
	// A project that has no issues any more filters nothing.
	ui.Watch(func() bool {
		return !slices.ContainsFunc(choices.Get(), func(c choice) bool { return c.id == is.project.Get() })
	}, func(gone, _ bool) {
		if gone && is.project.Peek() != "" && len(st.Issues) > 0 {
			is.project.Set("")
		}
	})
	ui.Dynamic(func() {
		all, cur := choices.Get(), is.project.Get()
		if len(all) == 0 || len(all) == 1 && !others.Get() && cur == "" {
			return
		}
		scroll := ui.ScrollView().Key("mobile-issues-projects").Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.Width(style.Fill))
		edgeScroll(scroll, ScreenMargin, 8, func() {
			for _, c := range append([]choice{{"", "All projects"}}, all...) {
				ChoiceChip("issues-project-"+c.id, ChoiceChipSpec{Label: c.name, Selected: c.id == cur, AccessLabel: "Show " + c.name}).OnClick(func() {
					mygo.Haptics.Selection()
					is.project.Set(c.id)
				})
			}
		})
	})
}

// renderIssuesWaiting says why the hub's issues aren't there.
func renderIssuesWaiting(st *state.AppState, is *issuesUI, why state.IssuesMissing) {
	if why.Loading {
		loadingState(why.Title)
		return
	}
	spec := theme.EmptyStateSpec{Icon: "exclamationmark.triangle", Title: why.Title, Body: why.Body}
	if why.Failed {
		spec.Action = func() {
			Button("mobile-issues-again", ButtonSpec{Variant: ButtonSecondary, Icon: "arrow.clockwise", Label: "Try again"}).OnClick(func() { refreshIssues(st, is) })
		}
	}
	EmptyState(spec)
}

func renderIssueGroups(st *state.AppState, s *Shell, v issuesView) {
	is := s.issues
	switch {
	case v.waiting:
		renderIssuesWaiting(st, is, v.why)
		return
	case !v.any:
		EmptyState(theme.EmptyStateSpec{Icon: "circle.inset.filled", Title: "No issues yet", Body: "Create one to track work, or ask an agent to.", Action: func() {
			Button("mobile-issues-empty-cta", ButtonSpec{Variant: ButtonPrimary, Icon: "plus", Label: "Create an issue"}).OnClick(func() { openIssueForm(st, is, "") })
		}})
		return
	case !v.matches():
		is.renderNoMatch()
		return
	}
	picking := is.picking.on.Get()
	for i, g := range v.groups {
		var trailing func()
		if i == 0 && !picking {
			trailing = func() {
				is.selectButton().Style(style.Margin(-16, -8, -16, 0)) // no higher than the label, so that the list stays where it is
			}
		}
		renderIssueGroup(is, g, &is.picking, picking, trailing)
	}
}

func (is *issuesUI) renderNoMatch() {
	EmptyState(theme.EmptyStateSpec{Icon: "magnifyingglass", Title: "No issues match", Body: "Nothing matches the search and the filters.", Action: func() {
		Button("mobile-issues-reset", ButtonSpec{Variant: ButtonSecondary, Label: "Show all issues"}).OnClick(func() {
			is.search.Set("")
			is.project.Set("")
			is.filters.clear()
		})
	}})
}

func (is *issuesUI) selectButton() ui.Element {
	return Button("mobile-issues-select", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Select", AccessLabel: "Select issues"}).OnClick(func() {
		mygo.Haptics.Selection()
		is.picking.start("")
	})
}

// renderIssueGroup has the issues of one state. Without pick, they can't be
// selected.
func renderIssueGroup(is *issuesUI, g issueGroup, pick *issuePicking, picking bool, trailing func()) {
	ui.Column().Key("issues-state-"+g.state.ID).Style(style.Width(style.Fill), style.NoShrink(true)).Children(func() {
		SectionLabel(theme.SectionLabelSpec{Title: g.state.Name, Count: strconv.Itoa(g.total), Dot: state.IssueStateColor(theme.Current(), g.state), Trailing: trailing})
		Group(func() {
			for _, row := range g.rows {
				renderIssueRow(is, row, g.state.Name, pick, picking)
			}
			if left := g.total - len(g.rows); left > 0 {
				renderIssuesMore(is, g, left)
			}
		})
	})
}

// renderIssuesMore is the row that shows more of the issues of a state.
func renderIssuesMore(is *issuesUI, g issueGroup, left int) {
	title, count := "Show more", strconv.Itoa(left)+" left"
	if len(g.rows) == 0 {
		title, count = "Show "+strings.ToLower(g.state.Name), strconv.Itoa(left)
	}
	GroupRow("issues-more-"+g.state.ID, GroupRowSpec{Title: title, Value: count, AccessLabel: title + ", " + count}).OnClick(func() {
		mygo.Haptics.Selection()
		is.more[g.more] += issueRowsMore
		is.moreRev.Set(is.moreRev.Peek() + 1)
	})
}

func renderIssueRow(is *issuesUI, it issueRow, stateName string, pick *issuePicking, picking bool) {
	RowSeparator(ScreenMargin + IconRow + rowGap)
	row := ui.Row().Key("issue-"+it.id).
		Style(style.Width(style.Fill), style.MinHeight(RowHeightTwoLine), style.Padding(10, ScreenMargin), style.Gap(rowGap), style.Align(style.Center))
	issueTaps(is, row, it, stateName, pick, picking)
	PressFill(row, theme.Palette{}).Children(func() {
		if picking {
			pickCircle(func() bool { return pick.has(it.id) })
		} else {
			issuePriorityIcon(it.priority)
		}
		ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(2)).Children(func() {
			Label(RowTitle, it.title, style.Color{}).Style(style.MaxLines(2))
			theme.Tabular(Label(Meta, it.meta, style.Color{})).Style(style.SingleLine(true))
		})
	})
}

// issueTaps has a tap on el open the issue, or select it, and a long press
// start to select.
func issueTaps(is *issuesUI, el ui.Element, it issueRow, stateName string, pick *issuePicking, picking bool) {
	el.Role(ui.RoleButton).
		Label(it.code + " " + it.title + ", " + stateName + ", " + state.IssuePriorityLabel(it.priority) + " priority").
		OnClick(func() {
			mygo.Haptics.Selection()
			if picking {
				pick.toggle(it.id)
			} else {
				is.open.Set(it.id)
			}
		})
	if picking {
		el.Checked(func() bool { return pick.has(it.id) })
	} else if pick != nil {
		el.OnLongPress(func() {
			mygo.Haptics.Selection()
			pick.start(it.id)
		})
	}
}

func issuePriorityIcon(pr protocol.IssuePriority) {
	name, col := state.IssuePriorityGlyph(theme.Current(), pr)
	ui.Row().Style(style.Width(IconRow), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
		theme.Icon(name, 16, col)
	})
}

// refreshIssues reads the issues anew, as the list is pulled down.
func refreshIssues(st *state.AppState, is *issuesUI) {
	readIssues(st, func() { is.refreshing.Set(false) })
}

// readIssues reads the issues of the hub on screen, and calls done unless
// there is another one by then.
func readIssues(st *state.AppState, done func()) { readIssuesTries(st, 2, done) }

func readIssuesTries(st *state.AppState, tries int, done func()) {
	if st.Backend == nil {
		done()
		return
	}
	var res protocol.IssueListResult
	// A live update that comes meanwhile, or is still to come, is newer.
	// The issues, their states and their labels each come on their own.
	type age struct {
		rev     state.TableRev
		applied uint64
	}
	at := func() (issues, states, labels age) {
		applied := st.IssuesApplied()
		return age{st.TableRev(protocol.TableIssues, protocol.TableIssueComments, protocol.TableIssueRelations), applied.Issues},
			age{st.TableRev(protocol.TableIssueStates), applied.States},
			age{st.TableRev(protocol.TableIssueLabels), applied.Labels}
	}
	issues, states, labels := at()
	call, epoch := st.PinHub().Call, st.HubEpoch()
	st.IssuesAsked()
	runBackend(st, func(ctx context.Context) error {
		return call(ctx, protocol.MethodIssueList, protocol.IssueListParams{}, &res)
	}, func(err error) {
		if epoch != st.HubEpoch() {
			return
		}
		issuesNow, statesNow, labelsNow := at()
		if err == nil && issuesNow != issues && !st.IssuesListed() {
			// Something newer came, such as an issue just filed, but no list.
			if tries > 1 {
				readIssuesTries(st, tries-1, done)
				return
			}
			err = errors.New("They changed while they were read.")
		}
		done()
		if err != nil {
			st.IssuesFailed(err)
			if st.IssuesListed() { // else the page says it
				st.PushToast(state.ToastError, "Issues not refreshed", st.IssuesProblem())
			}
			st.Touch(state.DomainData)
			return
		}
		if issuesNow == issues {
			st.SetIssues(res.Issues)
		}
		// Every hub has states: an answer without any is from one that doesn't
		// send them along.
		if len(res.States) > 0 {
			if statesNow == states || len(st.IssueStates) == 0 {
				st.SetIssueStates(res.States)
			}
			if labelsNow == labels {
				st.SetIssueLabels(res.Labels)
			}
		}
		st.Touch(state.DomainData)
	})
}

// renderIssueScreen shows one issue over the tabs.
func renderIssueScreen(st *state.AppState, s *Shell, id string) {
	is := s.issues
	s.ensureMarkdownLinks(st)
	s.bindMarkdownTheme(st)
	issue := func() *protocol.Issue {
		_ = st.Track(state.DomainData)
		return st.FindIssue(id)
	}
	// The comments are read as the issue opens, and as they change.
	ui.Watch(func() state.TableRev {
		_ = st.Track(state.DomainData, state.DomainConnection)
		return st.TableRev(protocol.TableIssueComments)
	}, func(_, _ state.TableRev) { is.talk.Fetch(st, id, true) })

	navBar("mobile-issue-header", func() string {
		if iss := issue(); iss != nil {
			return iss.Code
		}
		return "Issue"
	}, func() {
		backButton(st, s, "mobile-issue-back")
	}, func(func() float32) {
		ui.Show(func() bool { return issue() != nil }, func() {
			navIconButton("mobile-issue-edit", "Edit issue", func() {
				theme.Icon("square.and.pencil", IconNav, style.Palette.Text)
			}).OnClick(func() {
				mygo.Haptics.Selection()
				openIssueForm(st, is, id)
			})
		})
	})

	scroll := s.screenScroll(st)
	c := ui.Current()
	ui.Watch(func() bool { return is.talk.Posting(st, id) }, func(on, was bool) {
		if was && !on {
			c.Post(func() { scroll.ScrollTo(0, math.MaxFloat32) })
		}
	})
	ui.Show(func() bool { return issue() != nil }, func() {
		ui.ScrollView().Key("mobile-issue-scroll").TrackScroll(scroll).
			Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).
			Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.Padding(16, ScreenMargin, 24, ScreenMargin), style.Gap(GroupGap)).Children(func() {
					ui.Column().Style(style.Width(style.Fill), style.Gap(4)).Children(func() {
						LabelBind(SheetTitle, func() string {
							if iss := issue(); iss != nil {
								return iss.Title
							}
							return ""
						}, style.Color{}).Role(ui.RoleHeading).Level(2)
						ui.Dynamic(func() {
							if iss := issue(); iss != nil && !iss.UpdatedAt.IsZero() {
								Label(Meta, "Updated "+relativeTime(c.Now(), iss.UpdatedAt), style.Color{})
							}
						})
					})
					ui.Dynamic(func() {
						if iss := issue(); iss != nil {
							renderIssueFacts(st, is, iss)
						}
					})
					Button("mobile-issue-thread", ButtonSpec{Variant: ButtonSecondary, Icon: "bubble.left.and.bubble.right", Label: "Start thread"}).Style(style.Width(style.Fill)).OnClick(func() {
						if iss := issue(); iss != nil {
							mygo.Haptics.Selection()
							s.startIssueThread(st, iss)
						}
					})
					renderIssueDescription(s, issue)
					ui.Dynamic(func() {
						if iss := issue(); iss != nil {
							renderIssueRelations(st, is, iss)
						}
					})
					ui.Dynamic(func() {
						_ = st.Track(state.DomainThreads)
						if iss := issue(); iss != nil {
							renderIssueLinks(st, s, iss)
						}
					})
					renderIssueComments(s, id)
				})
			})
		renderCommentBox(st, is, id)
	}, func() {
		ui.Dynamic(func() { // A link can come before the issues.
			_ = st.Track(state.DomainData)
			if !st.IssuesListed() {
				renderIssuesWaiting(st, is, st.WhyNoIssues())
				return
			}
			EmptyState(theme.EmptyStateSpec{Icon: "circle.inset.filled", Title: "This issue is gone", Body: "It was deleted or archived."})
		})
	})
}

func renderIssueFacts(st *state.AppState, is *issuesUI, iss *protocol.Issue) {
	Group(func() {
		change := func(title, value string, sheet *ui.Signal[bool]) {
			GroupRow("mobile-issue-"+title, GroupRowSpec{Title: title, Value: value, Chevron: true, AccessLabel: title + ": " + value}).OnClick(func() {
				mygo.Haptics.Selection()
				sheet.Set(true)
			})
		}
		change("State", state.IssueStateName(st.IssueStates, iss.StateID), is.stateSheet)
		change("Priority", state.IssuePriorityLabel(iss.Priority), is.prioritySheet)
		if len(st.IssueLabels) > 0 {
			change("Labels", nonEmpty(issueLabelNames(st, iss), "None"), is.labelsSheet)
		}
		fact := func(title, value string) {
			if value != "" {
				GroupRow("mobile-issue-"+title, GroupRowSpec{Title: title, Value: value, Static: true})
			}
		}
		fact("Project", projectNameByID(st, iss.ProjectID))
		fact("Assignee", iss.Assignee)
		if g := iss.GitHub; g != nil {
			web := g.Number > 0 && state.IsWebLink(g.URL)
			by := ""
			if g.Author != "" {
				by = "by " + g.Author
			}
			c := ui.Current()
			GroupRow("mobile-issue-github", GroupRowSpec{Title: "GitHub", Subtitle: by, Value: nonEmpty(g.Label(), "Not there yet"), Chevron: web, Static: !web}).OnClick(func() {
				if web {
					c.OpenURL(g.URL)
				}
			})
		}
	})
	if iss.GitHub != nil && iss.GitHub.Problem != "" {
		Notice(theme.ToneDanger, iss.GitHub.Problem)
	}
}

func renderIssueDescription(s *Shell, issue func() *protocol.Issue) {
	desc := ui.NewMemo(func() string {
		if iss := issue(); iss != nil {
			return strings.TrimSpace(iss.Description)
		}
		return ""
	})
	ui.DynamicOn(desc.Get, func(text string) {
		if text == "" {
			Label(Body, "No description.", theme.Current().TextMuted)
			return
		}
		s.markdownView(func(o *markdown.Options) {
			markdown.View(text, o).Key("mobile-issue-desc").Style(style.Width(style.Fill))
		})
	})
}

func renderIssueLinks(st *state.AppState, s *Shell, iss *protocol.Issue) {
	n := len(iss.LinkedThreadIDs) + len(iss.LinkedPRURLs)
	if n == 0 {
		return
	}
	c := ui.Current()
	groupSection("mobile-issue-links", "Threads & pull requests", strconv.Itoa(n), func() {
		for _, id := range iss.LinkedThreadIDs {
			leading := func() { IconTile("bubble.left.and.bubble.right", nil) }
			title := id // The app keeps only the newest threads.
			if th, ok := chatThread(st, id); ok {
				title = threadDisplayTitle(*th)
			}
			GroupRow("issue-thread-"+id, GroupRowSpec{Leading: leading, Title: title, Chevron: true}).OnClick(func() {
				mygo.Haptics.Selection()
				s.openThread(st, id)
			})
		}
		for _, link := range iss.LinkedPRURLs {
			web := state.IsWebLink(link)
			GroupRow("issue-pr-"+link, GroupRowSpec{
				Leading: func() { IconTile("arrow.triangle.pull", nil) },
				Title:   pullLinkName(link), Chevron: web, Static: !web,
			}).OnClick(func() {
				if web {
					c.OpenURL(link)
				}
			})
		}
	})
}

// pullLinkName shortens the address of a pull request to "repo#12".
func pullLinkName(link string) string {
	if u, err := url.Parse(link); err == nil {
		if p := strings.Split(strings.Trim(u.Path, "/"), "/"); len(p) >= 4 && p[2] == "pull" {
			return p[1] + "#" + p[3]
		}
	}
	return link
}

func renderIssueComments(s *Shell, id string) {
	c := ui.Current()
	ui.Dynamic(func() {
		comments, known, problem := s.issues.talk.Of(id)
		ui.Column().Key("mobile-issue-comments").Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
			count := ""
			if known {
				count = strconv.Itoa(len(comments))
			}
			SectionLabel(theme.SectionLabelSpec{Title: "Comments", Count: count})
			switch {
			case problem != "":
				Notice(theme.ToneDanger, "Couldn't load the comments. "+problem)
			case !known:
				Label(Meta, "Loading comments…", style.Color{}).Style(style.Padding(0, 4))
			case len(comments) == 0:
				Label(Meta, "No comments yet.", style.Color{}).Style(style.Padding(0, 4))
			}
			for _, cm := range comments {
				CardFill(ui.Column().Key("issue-comment-"+cm.ID), theme.Palette{}).
					Style(style.Width(style.Fill), style.Padding(12, 14), style.Gap(6), style.Radius(RadiusGroup)).
					Children(func() {
						ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center)).Children(func() {
							Label(MetaStrong, nonEmpty(cm.Author, "Unknown"), style.Color{}).Style(style.SingleLine(true), style.Shrink(1))
							Label(Meta, shortAgo(c.Now(), cm.CreatedAt), style.Color{}).Style(style.SingleLine(true), style.NoShrink(true))
						})
						s.markdownView(func(o *markdown.Options) {
							markdown.View(cm.Body, o).Key("issue-comment-md-" + cm.ID).Style(style.Width(style.Fill))
						})
					})
			}
		})
	})
}

func renderCommentBox(st *state.AppState, is *issuesUI, id string) {
	commentBar("mobile-issue-comment", is.talk.Drafts(st, id).Comment, func() bool { return is.talk.Posting(st, id) }, func() { is.talk.Post(st, id) })
}

// commentBar is the row under a screen in which a comment is written.
func commentBar(key string, draft *ui.Signal[string], posting func() bool, post func()) {
	ui.Column().Key(key+"-box").
		Style(style.Width(style.Fill), style.NoShrink(true), style.Background(func() style.Color { return theme.Current().Panel })).
		Children(func() {
			theme.Divider()
			ui.Row().Style(style.Width(style.Fill), style.Padding(8, 8, 8, ScreenMargin), style.Gap(4), style.Align(style.End)).Children(func() {
				ui.Box().Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
					textBox(key, draft, "Add a comment…", "Comment", 1, 5)
				})
				ui.Dynamic(func() {
					posting := posting()
					off := posting || strings.TrimSpace(draft.Get()) == ""
					Button(key+"-send", ButtonSpec{Variant: ButtonPrimary, Icon: "arrow.up", AccessLabel: "Send comment", Loading: posting, Disabled: off}).OnClick(func() {
						if !off {
							mygo.Haptics.Light()
							post()
						}
					})
				})
			})
		})
}

// textBox is a Field of several lines that grows with its text.
func textBox(key string, value *ui.Signal[string], placeholder, label string, minLines, maxLines int) *ui.TextAreaElement {
	in := ui.TextArea(value).Lines(minLines, maxLines).Placeholder(placeholder)
	RowTitle.Apply(in.Key(key)).Style(
		style.Width(style.Fill),
		style.MinHeight(FieldHeight),
		style.Padding(13, 14),
		style.Radius(RadiusControl),
		style.Background(func() style.Color { return theme.Current().Card }),
		style.BorderWidth(theme.HairlineWidth),
		style.BorderColor(func() style.Color { return theme.Current().Border }),
		style.FontWeight(style.Weight(typeScale[Body].Weight)),
		style.TextColor(func() style.Color { return theme.Current().Text }),
		style.PlaceholderColor(func() style.Color { return theme.Current().TextMuted }),
	).Label(label)
	return in
}

// issueForm is a new issue, or the changes of one, while it is written.
type issueForm struct {
	was            protocol.Issue // what is edited, as it was when the form opened
	title, desc    *ui.Signal[string]
	project, state *ui.Signal[string] // of a new issue, as are the two below
	assignee       *ui.Signal[string]
	priority       *ui.Signal[protocol.IssuePriority]
	busy           *ui.Signal[bool]
	problem        *ui.Signal[string] // why it was not saved
}

func newIssueForm(was protocol.Issue) *issueForm {
	return &issueForm{
		was: was, title: ui.NewSignal(was.Title), desc: ui.NewSignal(was.Description),
		project: ui.NewSignal(was.ProjectID), state: ui.NewSignal(was.StateID), assignee: ui.NewSignal(was.Assignee), priority: ui.NewSignal(was.Priority),
		busy: ui.NewSignal(false), problem: ui.NewSignal(""),
	}
}

func (f *issueForm) written() bool {
	return f.title.Peek() != f.was.Title || f.desc.Peek() != f.was.Description || f.priority.Peek() != f.was.Priority ||
		f.assignee.Peek() != f.was.Assignee
}

// openIssueForm opens the form of the issue id, or of a new one. It has what
// was written before and not saved.
func openIssueForm(st *state.AppState, is *issuesUI, id string) {
	key := st.ActiveHub.ID + " " + id
	if f := is.forms[key]; f == nil || !f.written() && !f.busy.Peek() {
		was := protocol.Issue{ProjectID: is.project.Peek(), Priority: protocol.IssuePriorityMedium}
		was.StateID = is.board.shown(st)
		if id != "" {
			cur := st.FindIssue(id)
			if cur == nil {
				return
			}
			was = *cur
		}
		is.forms[key] = newIssueForm(was)
	}
	is.formFor.Set(key)
	is.formSheet.Set(true)
}

func renderIssueFormSheet(st *state.AppState, s *Shell) {
	is := s.issues
	Sheet(is.formSheet, SheetSpec{Detents: []float32{0.92}, Label: "Issue form"}, func() {
		ui.DynamicOn(is.formFor.Get, func(key string) {
			if f := is.forms[key]; f != nil {
				renderIssueForm(st, is, key, f)
			}
		})
	})
}

func renderIssueForm(st *state.AppState, is *issuesUI, key string, f *issueForm) {
	id, title, action := f.was.ID, "New issue", "Create"
	if id != "" {
		title, action = "Edit "+f.was.Code, "Save"
	}
	// The buttons are up here, so that the keyboard leaves room for the text.
	ui.Row().Style(style.Width(style.Fill), style.Padding(0, ScreenMargin, 8, ScreenMargin), style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		Label(SheetTitle, title, style.Color{}).Style(style.Grow(1), style.Basis(0), style.SingleLine(true)).Role(ui.RoleHeading).Level(1)
		Button("mobile-issue-form-discard", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Discard"}).OnClick(func() {
			if !f.busy.Peek() {
				delete(is.forms, key)
			}
			is.formSheet.Set(false)
		})
		ui.Dynamic(func() {
			busy := f.busy.Get()
			off := busy || strings.TrimSpace(f.title.Get()) == ""
			Button("mobile-issue-form-save", ButtonSpec{Variant: ButtonPrimary, Compact: true, Label: action, AccessLabel: action + " issue", Loading: busy, Disabled: off}).OnClick(func() {
				if !off {
					mygo.Haptics.Light()
					saveIssueForm(st, is, key, f)
				}
			})
		})
	})
	ui.Show(func() bool { return f.problem.Get() != "" }, func() {
		sheetInset().Style(style.Padding(0, ScreenMargin, 8, ScreenMargin)).Children(func() {
			ui.DynamicOn(f.problem.Get, func(why string) { Notice(theme.ToneDanger, "Not saved. "+why) })
		})
	})
	ui.ScrollView().Key("mobile-issue-form-scroll").Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Disabled(f.busy.Get).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(16), style.Padding(4, 0, 16, 0)).Children(func() {
			sheetInset().Style(style.Gap(16)).Children(func() {
				Field("mobile-issue-title", f.title, FieldSpec{Label: "Title"}).Placeholder("What needs to be done?")
				ui.Column().Style(style.Width(style.Fill), style.Gap(LabelGap)).Children(func() {
					Label(Meta, "Description", style.Color{}).Style(style.Padding(0, 4))
					textBox("mobile-issue-desc-in", f.desc, "Markdown works here", "Description", 4, 12)
				})
				ui.Dynamic(func() {
					_ = st.Track(state.DomainData)
					cur := st.FindIssue(id)
					if cur != nil && (cur.Description != f.was.Description && f.desc.Get() != f.was.Description || cur.Title != f.was.Title && f.title.Get() != f.was.Title) {
						Notice(theme.ToneWarning, "This issue changed while you were editing. Saving replaces what is newer.")
					}
				})
			})
			if id == "" {
				renderIssueChips("Project", f.project, func() []issueChoice {
					out := []issueChoice{{id: "", name: "No project"}}
					for _, pr := range st.Projects {
						out = append(out, issueChoice{id: pr.ID, name: nonEmpty(pr.Name, pr.RootPath)})
					}
					return out
				}, st)
				renderIssueChips("State", f.state, func() []issueChoice {
					var out []issueChoice
					states := st.OrderedIssueStates()
					first := state.DefaultIssueStateID(states)
					for _, ws := range states {
						out = append(out, issueChoice{id: ws.ID, name: ws.Name, first: ws.ID == first})
					}
					return out
				}, st)
				renderIssueChips("Priority", f.priority, func() []issueChoiceOf[protocol.IssuePriority] {
					var out []issueChoiceOf[protocol.IssuePriority]
					for _, pr := range state.IssuePriorities {
						out = append(out, issueChoiceOf[protocol.IssuePriority]{id: pr, name: state.IssuePriorityLabel(pr)})
					}
					return out
				}, st)
				sheetInset().Children(func() {
					Field("mobile-issue-assignee", f.assignee, FieldSpec{Label: "Assignee"}).Placeholder("Optional")
				})
			}
		})
	})
}

// issueChoiceOf is one choice of a row of chips. The first stands for a value
// that is not among them.
type issueChoiceOf[T comparable] struct {
	id    T
	name  string
	first bool
}

type issueChoice = issueChoiceOf[string]

func renderIssueChips[T comparable](title string, value *ui.Signal[T], choices func() []issueChoiceOf[T], st *state.AppState) {
	ui.Column().Key("mobile-issue-form-"+title).Style(style.Width(style.Fill), style.NoShrink(true)).Children(func() {
		sheetInset().Children(func() { SectionLabel(theme.SectionLabelSpec{Title: title}) })
		ui.Dynamic(func() {
			_ = st.Track(state.DomainData)
			all, cur := choices(), value.Get()
			known := slices.ContainsFunc(all, func(c issueChoiceOf[T]) bool { return c.id == cur })
			edgeScroll(ui.ScrollView().Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.Width(style.Fill)).Key("mobile-issue-chips-"+title), ScreenMargin, 8, func() {
				for i, c := range all {
					ChoiceChip(title+"-"+strconv.Itoa(i), ChoiceChipSpec{Label: c.name, Selected: c.id == cur || !known && c.first, AccessLabel: title + " " + c.name}).OnClick(func() {
						mygo.Haptics.Selection()
						value.Set(c.id)
					})
				}
			})
		})
	})
}

// saveIssueForm sends the form. It stays open with the reason if the hub
// refuses.
func saveIssueForm(st *state.AppState, is *issuesUI, key string, f *issueForm) {
	id, title := f.was.ID, strings.TrimSpace(f.title.Peek())
	desc := f.desc.Peek()
	if title == "" || f.busy.Peek() || st.Backend == nil || id == "" && st.RefuseGoneProject(f.project.Peek()) {
		return
	}
	done := func(iss protocol.Issue) {
		if is.formFor.Peek() == key {
			is.formSheet.Set(false)
		}
		if iss.ID != "" {
			st.ShowIssue(iss)
		}
	}
	call, epoch := st.PinHub().Call, st.HubEpoch()
	var got protocol.Issue
	made := protocol.IssueCreateParams{Title: title, Description: desc, Priority: f.priority.Peek(), ProjectID: f.project.Peek(), StateID: f.state.Peek(), Assignee: strings.TrimSpace(f.assignee.Peek())}
	work := func(ctx context.Context) (err error) {
		got, err = state.CreateIssue(ctx, call, made)
		return err
	}
	if id != "" {
		p := protocol.IssueUpdateParams{ID: id}
		if title != f.was.Title {
			p.Title = &title
		}
		if desc != f.was.Description {
			p.Description = &desc
		}
		if p.Title == nil && p.Description == nil {
			delete(is.forms, key)
			done(protocol.Issue{})
			return
		}
		work = func(ctx context.Context) error { return call(ctx, protocol.MethodIssueUpdate, p, &got) }
	}
	f.busy.Set(true)
	f.problem.Set("")
	runBackend(st, work, func(err error) {
		f.busy.Set(false)
		if err != nil {
			f.problem.Set(err.Error())
			return
		}
		delete(is.forms, key) // It is of the hub that has saved it.
		if epoch != st.HubEpoch() {
			return
		}
		shown := is.formSheet.Peek() && is.formFor.Peek() == key
		done(got)
		if id == "" && shown { // else the user went on to something else
			is.open.Set(got.ID)
		}
	})
}
