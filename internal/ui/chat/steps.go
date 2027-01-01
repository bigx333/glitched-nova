package chat

import (
	"slices"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/timeline"
)

const (
	// A closed row gets the steps it lacks before it is opened, if one read
	// brings them all.
	stepsAhead = 128
	// stepPages is how many reads in a row fill a gap that stays near, as where
	// all of them go to a closed row. More come if the user asks or comes back.
	stepPages = 8
)

// StepGap is where a chat lacks steps.
type StepGap struct {
	ID    string   // FirstID of its protocol.EarlierItems
	Rows  []string // the keys of the rows that lack them, if it loads as one of these is made
	Below string   // the key of the first row that is sure to stay below them, if they go to several places
}

// StepGaps returns the gaps of the rows with keys, the newest first. messages are
// those of the chat.
func StepGaps(keys []string, entry func(key string) timeline.Entry, messages []protocol.Message) []StepGap {
	run := func(e timeline.Entry) string {
		switch {
		case e.MessageIdx >= 0 && e.MessageIdx < len(messages):
			return messages[e.MessageIdx].RunID
		case len(e.Items) > 0:
			return e.Items[0].RunID
		}
		return ""
	}
	var gaps []StepGap
	for i, key := range slices.Backward(keys) {
		e := entry(key)
		if e.Kind != timeline.KindActivityCluster {
			continue
		}
		for _, g := range e.Earlier {
			gap := StepGap{ID: g.FirstID}
			if len(e.Items) > 0 {
				if g.Rows <= stepsAhead {
					gap.Rows = []string{key}
				}
			} else { // Each place of the run down to the first step here may lack some.
				from, to := i, i
				for j := i + 1; j < len(keys); j++ {
					below := entry(keys[j])
					if slices.ContainsFunc(below.Items, func(it protocol.TurnItem) bool { return it.ID == g.BeforeItemID }) {
						to = j
						break
					}
				}
				// Calls that join a row change its key.
				gap.Below = RoomKey
				for _, k := range keys[to+1:] {
					if entry(k).Kind != timeline.KindActivityCluster {
						gap.Below = k
						break
					}
				}
				for from > 0 && g.RunID != "" {
					// The calls of an open row have no entries.
					if above := entry(keys[from-1]); above.Key != "" && run(above) != g.RunID {
						break
					}
					from--
				}
				gap.Rows = keys[from : to+1]
			}
			gaps = append(gaps, gap)
		}
	}
	return gaps
}

// StepLoader loads the steps that a chat lacks as the reader comes near them, one
// page at a time.
type StepLoader struct {
	pages  map[string]int     // read in a row, by gap
	paused *ui.Signal[string] // the gap that got stepPages
}

func (l *StepLoader) ready() {
	if l.pages == nil {
		l.pages = map[string]int{}
	}
}

func (l *StepLoader) pause() *ui.Signal[string] {
	if l.paused == nil {
		l.paused = ui.NewSignal("").OwnedWrite()
	}
	return l.paused
}

// Load reads the steps before the first of gaps that is near. added runs once they
// are here, before they show.
func (l *StepLoader) Load(st *state.AppState, threadID string, gaps []string, near func(id string) bool, added func(id string)) {
	next := ""
	for _, id := range gaps {
		busy, failed := st.EarlierItemsLoad(threadID, id)
		switch {
		case !near(id):
			delete(l.pages, id)
			if l.pause().Peek() == id {
				l.pause().Set("")
			}
		case l.pages[id] >= stepPages:
			if !busy {
				l.pause().Set(id)
			}
		case next == "" && failed == "" && !busy:
			next = id
		}
		if busy {
			return
		}
	}
	if next == "" || !st.CanLoadEarlierItems() {
		return
	}
	l.ready()
	l.pages[next]++
	st.LoadEarlierItems(threadID, next, func() { added(next) })
}

// Sign stands where steps are missing: nothing until they load, then a spinner, and
// if that failed a line that says so. It is height high whatever it shows.
func (l *StepLoader) Sign(st *state.AppState, threadID, id string, height float32, added func(id string)) ui.Element {
	l.ready()
	type look struct {
		busy, paused, away bool
		failed             string
	}
	load := func() {
		l.pages[id] = 1
		l.pause().Set("")
		st.LoadEarlierItems(threadID, id, func() { added(id) })
	}
	row := ui.Row().Key("earlier-steps-"+id).
		Style(style.Width(style.Fill), style.Height(height), style.Align(style.Center), style.Justify(style.Center), style.Gap(theme.Space8), style.NoShrink(true))
	row.Children(func() {
		ui.DynamicOn(func() look {
			st.Track(state.DomainMessages, state.DomainConnection)
			busy, failed := st.EarlierItemsLoad(threadID, id)
			return look{busy, l.pause().Get() == id, !st.CanLoadEarlierItems(), failed}
		}, func(now look) {
			say := func(text string) {
				theme.Small.Apply(ui.Text(text)).Style(style.TextColor(func() style.Color { return theme.Current().TextMuted }), style.SingleLine(true), style.MinWidth(0))
			}
			button := func(label string) {
				theme.Button("earlier-steps-load-"+id, theme.ButtonSpec{Variant: theme.ButtonGhost, Label: label}).Style(style.MinHeight(height)).OnClick(load)
			}
			switch {
			case now.busy:
				theme.Spinner(12, theme.Roles.TextMuted).Label("Loading earlier steps")
			case now.away:
				say("Earlier steps load once the app is connected.")
			case now.failed != "":
				say("Earlier steps couldn't be loaded.")
				button("Retry")
			case now.paused:
				button("Load more steps")
			}
		})
	})
	return row
}

// stepSign is a Sign in the list of a Place.
type stepSign struct {
	el  ui.Element
	row string // the key of the row it is in
	in  bool   // with what was before and comes after the steps, in a tall row
}

// EarlierSteps draws the sign for the gap of id. It is the row with the key row, or
// in the open cluster of that row, above the calls that are there.
func (p *Place) EarlierSteps(st *state.AppState, id, row string, inCluster bool, height float32) {
	if p.signs == nil {
		p.signs = map[string]stepSign{}
	}
	signs, el := p.signs, p.loader.Sign(st, p.Thread, id, height, p.stepsAdded)
	signs[id] = stepSign{el, row, inCluster}
	ui.OnCleanup(func() {
		if signs[id].el == el {
			delete(signs, id)
		}
	})
}

// loadSteps loads what is missing in the rows made, and round the view.
func (p *Place) loadSteps(st *state.AppState) {
	if p.Gaps == nil || p.size.H <= 0 || p.back != nil {
		return
	}
	gaps := ui.Untrack(p.Gaps)
	if len(gaps) == 0 {
		return
	}
	rows := make(map[string][]string, len(gaps))
	ids := make([]string, len(gaps))
	for i, g := range gaps {
		ids[i], rows[g.ID] = g.ID, g.Rows
	}
	p.loader.Load(st, p.Thread, ids, func(id string) bool {
		if s, ok := p.signs[id]; ok && s.el.Valid() {
			if box := s.el.LayoutBounds(); box.H > 0 && box.Y+box.H > p.size.Y-p.size.H && box.Y < p.size.Y+2*p.size.H {
				return true
			}
		}
		return slices.ContainsFunc(rows[id], func(key string) bool { return p.rows[key].Valid() })
	}, p.stepsAdded)
}

// stepHold is what stays where it is as steps come above it: the part of a row
// that is below sign, or the row below.
type stepHold struct {
	sign  stepSign
	below string
	at    float32 // in the view
}

// stepsAdded keeps what is below missing steps in view where it is, also at the
// end of the chat, which the list would otherwise glide to.
func (p *Place) stepsAdded(id string) {
	held, s := p.held, p.signs[id]
	// The list holds nothing while it is at its very top.
	top := len(p.shown) > 0 && p.shown[0].Y >= 0 && p.order.Peek().index[p.shown[0].Key] == 0
	switch {
	case p.list.hold == nil:
	case held.sign.row != "":
		if p.HoldInsertion(held.sign.row, held.sign.el); p.grown != nil && top {
			p.grown.at = &held.at
		}
	case held.below != "" && top:
		p.goBack([]state.ChatPlaceRow{{Key: held.below, Y: held.at}})
	case held.below != "":
		p.list.hold()
		p.grown = &grownRow{key: held.below}
	case s.in && len(p.shown) > 0 && p.shown[0].Key == s.row: // The reader is past the sign.
		p.HoldInsertion(s.row, s.el)
	}
}

// holdSteps returns the last place in view that steps may come above, as a row
// and a point below its top: what is below stays whichever of them come.
func (p *Place) holdSteps(view ui.Rect) (held stepHold, row int, y float32, ok bool) {
	index, last := p.order.Peek().index, float32(-1)
	for _, s := range p.signs {
		i, listed := index[s.row]
		if el := p.rows[s.row]; s.in && listed && s.el.Valid() && el.Valid() {
			box := s.el.LayoutBounds()
			if at := box.Y + box.H - view.Y; box.H > 0 && at > last && at < view.H {
				held, last, row, y = stepHold{sign: s, at: at}, at, i, box.Y+box.H-el.LayoutBounds().Y
			}
		}
	}
	if p.Gaps != nil {
		for _, g := range ui.Untrack(p.Gaps) {
			i, listed := index[g.Below]
			if el := p.rows[g.Below]; listed && el.Valid() {
				if at := el.LayoutBounds().Y - view.Y; at > last && at < view.H {
					held, last, row, y = stepHold{below: g.Below, at: at}, at, i, 0
				}
			}
		}
	}
	return held, row, y, last >= 0
}
