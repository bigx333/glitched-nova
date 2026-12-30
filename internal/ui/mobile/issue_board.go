package mobile

import (
	"math"
	"slices"
	"strconv"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/issueboard"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// issueBoard is the board of the Issues tab: a column for each state, one on
// the screen at a time.
type issueBoard struct {
	on     *ui.Signal[bool]   // instead of the list
	column *ui.Signal[string] // the state on the screen
	pages  *ui.ScrollState
	lists  map[string]*ui.ScrollState // of the columns, by state

	move      *ui.Signal[string] // the issue that moveSheet moves
	moveSheet *ui.Signal[bool]
}

func newIssueBoard() issueBoard {
	return issueBoard{
		on: ui.NewSignal(false), column: ui.NewSignal(""), pages: ui.NewScrollState(), lists: make(map[string]*ui.ScrollState),
		move: ui.NewSignal(""), moveSheet: ui.NewSignal(false),
	}
}

func (b issueBoard) leaveHub() {
	b.column.Set("")
	b.move.Set("")
	clear(b.lists)
}

// IssuesBoard reports whether the Issues tab shows the board, and
// ShowIssuesBoard has it do so, for the app to come back as it was.
func (s *Shell) IssuesBoard() bool       { return s.issues.board.on.Peek() }
func (s *Shell) ShowIssuesBoard(on bool) { s.issues.board.on.Set(on) }

// shown is the state whose column is on the screen, or "" without a board: a hub
// without issues has none.
func (b issueBoard) shown(st *state.AppState) string {
	id := b.column.Peek()
	if !b.on.Peek() || len(state.IssueFilter{Priority: state.AnyIssuePriority}.Of(st.Issues)) == 0 ||
		!slices.ContainsFunc(st.IssueStates, func(ws protocol.IssueState) bool { return ws.ID == id }) {
		return ""
	}
	return id
}

// button switches between the list and the board.
func (b issueBoard) button() {
	ui.DynamicOn(b.on.Get, func(on bool) {
		spec := ButtonSpec{Variant: ButtonSecondary, Icon: "rectangle.split.2x1", AccessLabel: "Show as a board"}
		if on {
			spec.Variant = ButtonTonal
		}
		Button("mobile-issues-board", spec).Style(style.NoShrink(true)).Checked(on).OnClick(func() {
			mygo.Haptics.Selection()
			b.on.Set(!on)
		})
	})
}

// matches reports whether an issue passes the filters.
func (v issuesView) matches() bool {
	return slices.ContainsFunc(v.groups, func(g issueGroup) bool { return g.total > 0 })
}

// group is the one of a state, or an empty one.
func (v issuesView) group(stateID string) issueGroup {
	if i := v.index(stateID); i >= 0 {
		return v.groups[i]
	}
	return issueGroup{}
}

func (v issuesView) index(stateID string) int {
	return slices.IndexFunc(v.groups, func(g issueGroup) bool { return g.state.ID == stateID })
}

const (
	boardGap  float32 = 8
	boardPeek float32 = 16 // how much of the next column shows
)

// renderIssueBoard builds the board. The view has a group for each state.
func renderIssueBoard(st *state.AppState, s *Shell, view *ui.Memo[issuesView]) {
	is := s.issues
	b := is.board
	columns := ui.NewMemoFunc(func() []string {
		var ids []string
		for _, g := range view.Get().groups {
			ids = append(ids, g.state.ID)
		}
		return ids
	}, slices.Equal)

	ui.Show(func() bool { return issuesOffline(st) }, func() {
		ui.Box().Style(style.Width(style.Fill), style.Padding(8, ScreenMargin), style.NoShrink(true)).Children(func() {
			Notice(theme.ToneWarning, "Not connected to the hub. This board may be out of date.")
		})
	})
	step := ui.NewSignal(float32(0)) // from one column to the next
	// It jumps there: after a glide of ScrollTo, a container that snaps goes back
	// to where it rested before as soon as something is laid out.
	show := func(id string) {
		b.pages.ScrollTo(float32(max(0, slices.Index(columns.Peek(), id)))*step.Peek(), 0)
	}
	renderBoardChips(is, view, func(id string) {
		b.column.Set(id)
		show(id)
	})

	pages := ui.ScrollView().Key("mobile-issues-board-pages").
		TrackScroll(b.pages).
		ScrollSnap(style.SnapPaged).
		Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.Grow(1), style.Basis(0), style.Width(style.Fill), style.Align(style.Stretch),
			style.Gap(boardGap), style.Padding(0, ScreenMargin+boardGap, 0, ScreenMargin))
	size := pages.Size()
	ui.Watch(func() float32 { return size.Get().Width }, func(w, _ float32) {
		step.Set(max(0, w-ScreenMargin-boardPeek))
	})
	// The column follows the swipe, and stays when the layout moves it.
	type place struct {
		step float32
		x    float32
		ids  string
	}
	follow := func(now, was place) {
		ids := columns.Peek()
		if now.step <= 0 || len(ids) == 0 {
			return
		}
		if now.step != was.step || now.ids != was.ids {
			// It opens where it was left, else on the first state with issues.
			if !slices.Contains(ids, b.column.Peek()) {
				first := slices.IndexFunc(view.Peek().groups, func(g issueGroup) bool { return g.total > 0 })
				b.column.Set(ids[max(0, first)])
			}
			show(b.column.Peek())
			return
		}
		i := int(math.Round(float64(now.x / now.step)))
		b.column.Set(ids[max(0, min(i, len(ids)-1))])
	}
	ui.Watch(func() place {
		x, _, ok := b.pages.Target()
		if !ok {
			x = b.pages.X()
		}
		return place{step.Get(), x, joinIDs(columns.Get())}
	}, follow)

	pages.Children(func() {
		ui.For(columns, func(id string) string { return id }, func(id string) {
			ui.Column().Key("board-column-"+id).
				Style(style.Width(func() float32 { return max(0, step.Get()-boardGap) }), style.Height(style.Fill), style.NoShrink(true), style.SnapAlignX(style.Start)).
				Children(func() { renderBoardColumn(st, is, view, id) })
		})
	})
}

func joinIDs(ids []string) string {
	out := ""
	for _, id := range ids {
		out += id + "\x00"
	}
	return out
}

// renderBoardChips has a chip for each state, which shows its column, and the
// button to select issues.
func renderBoardChips(is *issuesUI, view *ui.Memo[issuesView], show func(id string)) {
	type chip struct {
		state protocol.IssueState
		total int
	}
	chips := ui.NewMemoFunc(func() []chip {
		var out []chip
		for _, g := range view.Get().groups {
			out = append(out, chip{g.state, g.total})
		}
		return out
	}, slices.Equal)
	ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.NoShrink(true), style.Padding(0, 0, 4, 0)).Children(func() {
		scroll := ui.ScrollView().Key("mobile-issues-board-chips").Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.Grow(1), style.Basis(0), style.MinWidth(0))
		edgeScroll(scroll, ScreenMargin, 8, func() {
			ui.For(chips, func(c chip) string { return c.state.ID }, func(c chip) {
				ui.DynamicOn(func() bool { return is.board.column.Get() == c.state.ID }, func(on bool) {
					el := ChoiceChip("board-chip-"+c.state.ID, ChoiceChipSpec{
						Label: c.state.Name + "  " + strconv.Itoa(c.total), Selected: on,
						Leading:     func() { theme.Dot(state.IssueStateColor(theme.Current(), c.state)) },
						AccessLabel: c.state.Name + ", " + strconv.Itoa(c.total),
					}).OnClick(func() {
						mygo.Haptics.Selection()
						show(c.state.ID)
					})
					if on {
						el.ScrollIntoView(ui.ScrollIntoViewOptions{Align: style.Center, NearestContainer: true})
					}
				})
			})
		})
		ui.Show(func() bool { return !is.picking.on.Get() }, func() { is.selectButton().Style(style.NoShrink(true)) })
	})
}

func renderBoardColumn(st *state.AppState, is *issuesUI, view *ui.Memo[issuesView], id string) {
	list := is.board.lists[id]
	if list == nil {
		list = ui.NewScrollState()
		is.board.lists[id] = list
	}
	group := ui.NewMemoFunc(func() issueGroup { return view.Get().group(id) }, issueGroup.equal)
	ui.ScrollView().Key("mobile-issues-board-"+id).
		TrackScroll(list).
		PullToRefresh(is.refreshing, func() { refreshIssues(st, is) }).
		Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).
		Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(8, 0, 96, 0), style.Gap(8)).Children(func() {
				ui.Dynamic(func() {
					g, picking := group.Get(), is.picking.on.Get()
					if !view.Get().matches() {
						if is.board.column.Get() == id { // once is enough
							is.renderNoMatch()
						}
						return
					}
					if g.total == 0 {
						Label(Meta, "No issues here", style.Color{}).Style(style.Width(style.Fill), style.Padding(24, 0), style.TextAlign(style.Center))
					}
					for _, row := range g.rows {
						if iss := st.FindIssue(row.id); iss != nil {
							renderBoardCard(st, is, row, *iss, g.state.Name, picking)
						}
					}
					if left := g.total - len(g.rows); left > 0 {
						Group(func() { renderIssuesMore(is, g, left) })
					}
				})
			})
		})
}

func renderBoardCard(st *state.AppState, is *issuesUI, row issueRow, iss protocol.Issue, stateName string, picking bool) {
	card := CardFill(ui.Column().Key("board-card-"+row.id), theme.Palette{}).
		Style(style.Width(style.Fill), style.Padding(6, 14, 14, 14), style.Radius(RadiusGroup), style.NoShrink(true))
	issueTaps(is, card, row, stateName, &is.picking, picking)
	look := issueboard.Look{
		Code: func(text string) ui.Element { return theme.Tabular(Label(Meta, text, style.Color{})) },
		Title: func(text string) ui.Element {
			return Label(RowTitle, text, style.Color{})
		},
		Meta: func(text string) ui.Element { return Label(Meta, text, style.Color{}) },
		Chip: Chip,
		Icon: 14,
	}
	look.Corner = func() {
		if picking {
			pickCircle(func() bool { return is.picking.has(row.id) })
			return
		}
		issuePriorityIcon(row.priority)
		Button("board-move-"+row.id, ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Move", AccessLabel: "Move " + row.code}).Style(style.Margin(0, -12, 0, 0)).OnClick(func() {
			mygo.Haptics.Selection()
			is.board.move.Set(row.id)
			is.board.moveSheet.Set(true)
		})
	}
	card.Children(func() { issueboard.Card(st, iss, look) })
}
