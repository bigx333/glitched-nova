package mobile

import (
	"slices"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// orderUI is the sheet that changes the order of the threads of a group, or of
// the Captains. Holding a row of the Inbox opens its menu, so the rows are
// dragged here.
type orderUI struct {
	open   *ui.Signal[bool]
	group  *ui.Signal[orderedGroup]
	saving state.InFlight
}

func newOrderUI() *orderUI {
	return &orderUI{open: ui.NewSignal(false), group: ui.NewSignal(orderedGroup{})}
}

// orderedGroup is a group of a list of the Inbox, or the Captains.
type orderedGroup struct {
	captains    bool
	bucket, key string
	title       string
}

type orderedRow struct {
	id, title   string
	first, last bool
}

// groupToOrder returns the group whose order places th, if there is another
// thread in it. Those that need the user are in the order in which they ask.
func groupToOrder(st *state.AppState, th protocol.Thread) (orderedGroup, bool) {
	at := orderedGroup{captains: true, title: "Captains"}
	if !st.IsCaptain(th) {
		bucket, ok := classifyMobileThreadBucket(st, th, time.Now())
		if !ok {
			return at, false
		}
		at = orderedGroup{bucket: bucket}
		for _, g := range inboxGroups(st, bucket, filterBucketThreads(st, "", bucket, time.Now())) {
			if g.Key != needsYouGroup && slices.ContainsFunc(g.Threads, func(o protocol.Thread) bool { return o.ID == th.ID }) {
				at.key, at.title = g.Key, g.Title
			}
		}
		if at.key == "" {
			return at, false
		}
	}
	return at, len(at.rows(st)) > 1
}

// rows are the threads of the group as they are now, in their order.
func (g orderedGroup) rows(st *state.AppState) []orderedRow {
	var list []protocol.Thread
	if g.captains {
		_, list, _ = collectAgentsView(st)
	} else {
		for _, in := range inboxGroups(st, g.bucket, filterBucketThreads(st, "", g.bucket, time.Now())) {
			if in.Key == g.key {
				list = in.Threads
			}
		}
	}
	var out []orderedRow
	for _, th := range list {
		if !state.IsPendingLaunchID(th.ID) {
			out = append(out, orderedRow{id: th.ID, title: threadDisplayTitle(th), first: len(out) == 0})
		}
	}
	if len(out) > 0 {
		out[len(out)-1].last = true
	}
	return out
}

// renderOrderSheet has the rows of the group to drag, and buttons that move
// them a step, for those who can't drag.
func renderOrderSheet(st *state.AppState, s *Shell) {
	o := perHub(s, newOrderUI)
	Sheet(o.open, SheetSpec{Detents: []float32{0.6, 0.9}, Title: "Change order", Subtitle: "Hold a row to drag it"}, func() {
		rows := ui.NewMemoFunc(func() []orderedRow {
			_ = st.Track(state.DomainThreads, state.DomainData, state.DomainSidebar)
			return o.group.Get().rows(st)
		}, slices.Equal)
		// The others can leave the group while the sheet is open.
		ui.Watch(func() bool { return len(rows.Get()) < 2 }, func(few, _ bool) {
			if few {
				o.open.Set(false)
			}
		})
		// move puts the row from before the one that is at to.
		move := func(from, to int) {
			list := rows.Peek()
			if from < 0 || from >= len(list) || to < 0 || to > len(list) {
				return
			}
			ids := make([]string, len(list))
			for i, r := range list {
				ids[i] = r.id
			}
			target, edge := len(ids)-1, state.DropAfter
			if to < len(ids) {
				target, edge = to, state.DropBefore
			}
			mygo.Haptics.Selection()
			st.MoveInSidebarOrder(&o.saving, ids, ids[from], ids[target], edge, o.group.Peek().captains, func(err error) {
				st.PushToast(state.ToastError, "Order not changed", err.Error())
			})
		}
		step := func(id string, by int) {
			i := slices.IndexFunc(rows.Peek(), func(r orderedRow) bool { return r.id == id })
			if by > 0 {
				by++ // before the one after the next
			}
			if i >= 0 {
				move(i, i+by)
			}
		}
		ui.List(rows.Get, func(r orderedRow) string { return r.id }, func(r orderedRow, row ui.ListRow) {
			row.Element().Role(ui.RoleNone).DragLook(style.Opacity(1))
			cardRow(ui.Column(), r.first, r.last).Children(func() {
				if !r.first {
					theme.Divider().Style(style.Margin(0, 0, 0, ScreenMargin))
				}
				ui.Row().Style(style.Width(style.Fill), style.MinHeight(RowHeight), style.Padding(4, 4, 4, ScreenMargin), style.Gap(4), style.Align(style.Center)).Children(func() {
					Label(RowTitle, r.title, style.Color{}).Style(style.MaxLines(2), style.Grow(1), style.Basis(0), style.MinWidth(0))
					button := func(key, icon, where string, off bool, by int) {
						navIconButton("mobile-order-"+key+"-"+r.id, "Move "+r.title+" "+where, func() {
							ink := style.Palette.TextMuted
							if off {
								ink = style.Palette.Border
							}
							theme.Icon(icon, IconRow, ink)
						}).Disabled(off).OnClick(func() { step(r.id, by) })
					}
					button("up", "chevron.up", "up", r.first, -1)
					button("down", "chevron.down", "down", r.last, 1)
				})
			})
		}).EstimatedRowHeight(RowHeight).
			Reorder(func(moved []int, to int) { move(moved[0], to) }).
			Key("mobile-order-list").
			Style(style.Width(style.Fill), style.Grow(1), style.Basis(0), style.Padding(0, ScreenMargin, sheetScrollBottom, ScreenMargin))
	})
}
