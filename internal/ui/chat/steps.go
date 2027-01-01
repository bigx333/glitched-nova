package chat

import (
	"fmt"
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
	// all of them go to a closed row. More come as the reader scrolls on.
	stepPages = 8
)

// StepGap is where a chat lacks steps.
type StepGap struct {
	ID    string   // FirstID of its protocol.EarlierItems
	Rows  []string // the keys of the rows that lack them, if it loads as one of these is made
	Below string   // the key of the first row that is sure to stay below them, if they go to several places
	Joins string   // and that of the row with Next, which some of them may join
	Next  string   // BeforeItemID of the gap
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
			gap := StepGap{ID: g.FirstID, Next: g.BeforeItemID}
			if len(e.Items) > 0 {
				if g.Rows <= stepsAhead {
					gap.Rows = []string{key}
				}
			} else { // Each place of the run down to the first step here may lack some.
				from, to := i, i
				for j := i + 1; j < len(keys); j++ {
					below := entry(keys[j])
					if slices.ContainsFunc(below.Items, func(it protocol.TurnItem) bool { return it.ID == g.BeforeItemID }) {
						to, gap.Joins = j, keys[j]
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

// StepsBefore returns the gaps of an open row by the call that each comes before.
// That is the first one if the next step isn't in the row. shown has the calls that
// have a line: of to-do lists that follow each other only the last has one.
func StepsBefore(items, shown []protocol.TurnItem, gaps []protocol.EarlierItems) map[string][]protocol.EarlierItems {
	if len(shown) == 0 || len(gaps) == 0 {
		return nil
	}
	before := map[string][]protocol.EarlierItems{}
	for _, g := range gaps {
		id := shown[0].ID
		at := slices.IndexFunc(items, func(it protocol.TurnItem) bool { return it.ID == g.BeforeItemID })
		for ; at >= 0 && at < len(items); at++ {
			if slices.ContainsFunc(shown, func(it protocol.TurnItem) bool { return it.ID == items[at].ID }) {
				id = items[at].ID
				break
			}
		}
		before[id] = append(before[id], g)
	}
	return before
}

// StepLoader loads the steps that a chat lacks as the reader comes near them, one
// page at a time.
type StepLoader struct {
	pages map[string]stepRun
}

// stepRun is the reads in a row for a gap.
type stepRun struct {
	pages int
	full  bool    // stepPages are here, and left the gap
	at    float32 // there
}

// Load reads the steps before the first of gaps that is near, which returns where it
// is too. added runs once they are here, before they show.
func (l *StepLoader) Load(st *state.AppState, threadID string, gaps []string, near func(id string) (at float32, ok bool), added func(id string)) {
	if l.pages == nil {
		l.pages = map[string]stepRun{}
	}
	next := ""
	for _, id := range gaps {
		busy, failed := st.EarlierItemsLoad(threadID, id)
		if busy {
			return
		}
		at, ok := near(id)
		run := l.pages[id]
		switch {
		case !ok, run.full && (at > run.at+1 || at < run.at-1): // The reader went on.
			run = stepRun{}
		case run.pages >= stepPages && !run.full:
			run.full, run.at = true, at
		}
		if l.pages[id] = run; ok && next == "" && failed == "" && !run.full {
			next = id
		}
	}
	if next == "" || !st.CanLoadEarlierItems() {
		return
	}
	l.pages[next] = stepRun{pages: l.pages[next].pages + 1}
	st.LoadEarlierItems(threadID, next, func() { added(next) })
}

// Sign stands where steps are missing: how many, a spinner as they load, and if that
// failed a line that says so. It is height high whatever it shows.
func (l *StepLoader) Sign(st *state.AppState, threadID, id string, height float32, added func(id string)) ui.Element {
	type look struct {
		busy, away bool
		failed     string
		calls      int
	}
	row := ui.Row().Key("earlier-steps-"+id).
		Style(style.Width(style.Fill), style.Height(height), style.Align(style.Center), style.Justify(style.Center), style.Gap(theme.Space8), style.NoShrink(true))
	row.Children(func() {
		ui.DynamicOn(func() look {
			st.Track(state.DomainMessages, state.DomainConnection)
			now := look{away: !st.CanLoadEarlierItems()}
			now.busy, now.failed = st.EarlierItemsLoad(threadID, id)
			for _, g := range st.EarlierSteps[threadID] {
				if g.FirstID == id {
					now.calls = g.Calls
				}
			}
			return now
		}, func(now look) {
			say := func(text string) {
				theme.Small.Apply(ui.Text(text)).Style(style.TextColor(func() style.Color { return theme.Current().TextMuted }), style.SingleLine(true), style.MinWidth(0))
			}
			switch {
			case now.busy:
				theme.Spinner(12, theme.Roles.TextMuted).Label("Loading earlier steps")
			case now.away:
				say("Earlier steps load once the app is connected.")
			case now.failed != "":
				say("Earlier steps couldn't be loaded.")
				theme.Button("earlier-steps-load-"+id, theme.ButtonSpec{Variant: theme.ButtonGhost, Label: "Retry"}).Style(style.MinHeight(height)).
					OnClick(func() { st.LoadEarlierItems(threadID, id, func() { added(id) }) })
			case now.calls == 1:
				say("1 earlier step")
			case now.calls > 1:
				say(fmt.Sprintf("%d earlier steps", now.calls))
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
	p.gaps = gaps
	if len(gaps) == 0 {
		return
	}
	byID := make(map[string]StepGap, len(gaps))
	ids := make([]string, len(gaps))
	for i, g := range gaps {
		ids[i], byID[g.ID] = g.ID, g
	}
	p.loader.Load(st, p.Thread, ids, func(id string) (float32, bool) {
		if s, ok := p.signs[id]; ok && s.el.Valid() {
			if box := s.el.LayoutBounds(); box.H > 0 && box.Y+box.H > p.size.Y-p.size.H && box.Y < p.size.Y+2*p.size.H {
				return box.Y, true
			}
		}
		return 0, slices.ContainsFunc(byID[id].Rows, func(key string) bool {
			el := p.rows[key]
			if !el.Valid() {
				return false
			}
			box := el.LayoutBounds()
			end := box.Y + box.H
			if key == byID[id].Joins { // at its top, which may be far up in an open row
				end = box.Y
			}
			return box.H > 0 && end > p.size.Y-p.size.H && box.Y < p.size.Y+2*p.size.H
		})
	}, p.stepsAdded)
}

// stepHold is what stays where it is as steps come above it: the part of a row
// that is below sign, the row below, or what shows of the row joins.
type stepHold struct {
	sign  stepSign
	below string
	joins string
	rest  float32 // of that row, from at on
	at    float32 // in the view
}

// stepsAdded keeps what is below missing steps in view where it is, also at the
// end of the chat, which the list would otherwise glide to.
func (p *Place) stepsAdded(id string) {
	held, s := p.held, p.signs[id]
	joined := ""
	if i := slices.IndexFunc(p.gaps, func(g StepGap) bool { return g.ID == id && g.Joins != "" }); i >= 0 && p.Joined != nil {
		joined = p.Joined(p.gaps[i].Joins, p.gaps[i].Next)
		if held.joins != p.gaps[i].Joins {
			joined = held.joins
		}
	}
	// The list holds nothing while it is at its very top.
	top := len(p.shown) > 0 && p.shown[0].Y >= 0 && p.order.Peek().index[p.shown[0].Key] == 0
	switch {
	case p.list.hold == nil:
	case held.sign.row != "":
		if p.HoldInsertion(held.sign.row, held.sign.el); p.grown != nil && top {
			p.grown.at = &held.at
		}
	case joined != "": // perhaps with another key
		if p.goBack([]state.ChatPlaceRow{{Key: joined}}) {
			p.grown = &grownRow{key: joined, rest: held.rest, at: &held.at}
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
	order, last := p.order.Peek(), float32(-1)
	index := order.index
	hold := func(key string) {
		i, listed := index[key]
		if el := p.rows[key]; listed && el.Valid() {
			if at := el.LayoutBounds().Y - view.Y; at > last && at < view.H {
				held, last, row, y = stepHold{below: key, at: at}, at, i, 0
			}
		}
	}
	apart := map[string]bool{}
	if p.Gaps != nil {
		for _, g := range ui.Untrack(p.Gaps) {
			if g.Below != "" {
				apart[g.ID] = true
				hold(g.Below)
			}
			if i, listed := index[g.Joins]; listed && p.Joined != nil && last < 0 {
				if el := p.rows[g.Joins]; el.Valid() {
					box := el.LayoutBounds()
					at := max(box.Y-view.Y, 0)
					if rest := box.Y + box.H - view.Y - at; at < view.H && rest > 0 {
						held, last, row, y = stepHold{joins: g.Joins, rest: rest, at: at}, at, i, view.Y+at-box.Y
					}
				}
			}
		}
	}
	for id, s := range p.signs {
		i, listed := index[s.row]
		if el := p.rows[s.row]; s.in && listed && s.el.Valid() && el.Valid() {
			box := s.el.LayoutBounds()
			if at := box.Y + box.H - view.Y; box.H > 0 && at > last && at < view.H {
				held, last, row, y = stepHold{sign: s, at: at}, at, i, box.Y+box.H-el.LayoutBounds().Y
			}
		} else if !s.in && listed && !apart[id] && i+1 < len(order.keys) { // The calls are rows too.
			hold(order.keys[i+1])
		}
	}
	return held, row, y, last >= 0
}
