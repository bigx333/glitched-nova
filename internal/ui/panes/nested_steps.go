package panes

import (
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

const nestedStepGap float32 = 4 // between the rows of the steps

// nestedSteps loads the steps that a nested chat lacks as the reader comes near
// where they belong.
type nestedSteps struct {
	st       *state.AppState
	scroll   *ui.ScrollState
	threadID string
	loader   chat.StepLoader
	view     ui.Element
	signs    map[string]ui.Element // by gap
	calls    map[string]ui.Element // by ID, all as high as a sign
	before   map[string]int        // the row of each as they were drawn
}

// show is called as the rows of a thread are made.
func (n *nestedSteps) show(threadID string) {
	if n.threadID != threadID {
		n.threadID, n.loader = threadID, chat.StepLoader{}
	}
	n.signs, n.calls, n.before = map[string]ui.Element{}, map[string]ui.Element{}, n.order()
}

// order is the row that each call has below the title.
func (n *nestedSteps) order() map[string]int {
	rows, signs := map[string]int{}, len(n.st.EarlierSteps[n.threadID])
	for i, it := range n.st.TurnItemsFor(n.threadID) {
		rows[it.ID] = signs + i
	}
	return rows
}

func (n *nestedSteps) sign(id string) {
	n.signs[id] = n.loader.Sign(n.st, n.threadID, id, theme.RowHeight, n.added)
}

// added keeps the first call in view where it is as others come above it.
func (n *nestedSteps) added(string) {
	view := n.view.LayoutBounds()
	first, top := "", view.Y+view.H
	for id, el := range n.calls {
		if at := el.LayoutBounds(); el.Valid() && at.Y >= view.Y && at.Y < top {
			first, top = id, at.Y
		}
	}
	if more := n.order()[first] - n.before[first]; first != "" && more > 0 {
		n.scroll.ScrollTo(n.scroll.X(), n.scroll.Y()+float32(more)*(theme.RowHeight+nestedStepGap))
	}
}

func (n *nestedSteps) load(view ui.Element) {
	n.view = view
	gaps := n.st.EarlierSteps[n.threadID]
	box := view.LayoutBounds()
	if len(gaps) == 0 || box.H <= 0 {
		return
	}
	ids := make([]string, len(gaps))
	for i, g := range gaps {
		ids[len(gaps)-1-i] = g.FirstID
	}
	// The messages are above the steps. Only once they are out of view do steps come
	// between: those in view then stay. So it is the reader who goes on from there.
	n.loader.Load(n.st, n.threadID, ids, func(id string) (float32, bool) {
		el := n.signs[id]
		if !el.Valid() {
			return 0, false
		}
		at := el.LayoutBounds()
		y := at.Y - box.Y
		return y, at.H > 0 && y+at.H > -box.H && (y < 2*theme.RowHeight || n.fits(box))
	}, n.added)
}

// fits reports whether all the calls end in view, so that there may be no more to
// scroll.
func (n *nestedSteps) fits(view ui.Rect) bool {
	for _, el := range n.calls {
		if at := el.LayoutBounds(); at.H <= 0 || at.Y+at.H > view.Y+view.H {
			return false
		}
	}
	return true
}
