package chat

import (
	"slices"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
)

// RoomKey is the key of the last row of a chat's list while a message sent from
// here has room below it for its reply.
const RoomKey = "room-for-the-reply"

// Place decides where a chat's list is scrolled. It knows the rows only by their
// keys and boxes, whatever they show.
//
// A message sent from here goes to the top of the view: the list follows its
// end, and the empty last row is as high as what the reply doesn't fill yet. Once
// the reply is longer than that, the list follows the reply. A list that is
// scrolled up follows nothing.
//
// A chat that the user scrolled up in opens there again, or else at its end.
type Place struct {
	Thread string
	// Prompt returns the key of a message's row.
	Prompt func(messageID string) string
	// Keys returns the keys of all rows of the list.
	Keys func() []string
	// Top, Bottom and Side are the list's padding, and Gap is between its rows.
	Top, Bottom, Side, Gap float32
	// Gaps returns where the chat lacks steps, which load as the reader comes near.
	Gaps func() []StepGap
	// Joined is called as steps may have joined the row with the key was, which has
	// the step next. It returns the key that the row has now, and leaves it open if
	// it was. It is nil where the steps of an open row are rows too.
	Joined func(was, next string) (now string)

	order   *ui.Memo[placeOrder]
	rows    map[string]ui.Element
	heights map[string]float32 // of the rows, as last laid out
	room    *ui.Signal[float32]
	back    *state.ChatPlaceRow // where the list is to go
	shown   state.ChatPlace     // the rows in view
	size    ui.Rect             // of that view
	left    bool                // the user scrolled away from the end
	toEnd   float32             // how far below the view the end is
	linked  bool                // a link is about to scroll the list
	moved   bool                // the rows were placed since the last frame
	kept    bool                // the app's state has where this list is
	away    *readerPlace        // where a search took the reader from
	want    string              // the row that is to come into view
	tries   int                 // to get it or back there, as rows come meanwhile
	grown   *grownRow           // what stays as steps come above it
	held    stepHold            // where steps may come above what is in view
	signs   map[string]stepSign // of missing steps, by gap
	loader  StepLoader
	gaps    []StepGap // as of the last frame
	list    placeList
}

// grownRow is a row that steps are added above, or in above the part being read.
type grownRow struct {
	key  string
	rest float32 // how much of it is from that part on, or 0 for all of it
	// at is where that part is to be in the view, if the list can't hold it.
	at *float32
}

// placeOrder changes with the list's keys, independently of row heights.
type placeOrder struct {
	keys  []string
	index map[string]int
	reply []string // from the prompt sent here to the end
}

// readerPlace is where a chat was before a search went through it.
type readerPlace struct {
	rows []state.ChatPlaceRow // none at the end
	left bool
}

// placeList is what a Place asks of its list, which has no list before it is made.
type placeList struct {
	visible  func() (first, last int)
	atEnd    func() bool
	hold     func()
	scrollTo func(row int, align style.Alignment)
	toEnd    func()
}

// HasRoom reports whether the thread's list ends with the row of RoomKey.
func HasRoom(st *state.AppState, threadID string) bool {
	st.TrackThreadRows(threadID)
	return st.PromptSentHere(threadID) != ""
}

// Row draws the row of key with fn.
func (p *Place) Row(key string, fn func()) {
	el := ui.Column().Style(style.Width(style.Fill))
	if key == RoomKey {
		el.Style(style.Dynamic(func() style.Attr { return style.Height(p.room.Get()) }))
	} else {
		el.Children(fn)
	}
	rows := p.rows
	rows[key] = el
	ui.OnCleanup(func() {
		if rows[key] == el {
			delete(rows, key)
		}
	})
}

// WatchPlace has p place the list, which follows its end. Call it as the list is
// made.
func WatchPlace[T any](st *state.AppState, p *Place, list *ui.ListElement[T, string]) {
	p.rows, p.heights = map[string]ui.Element{}, map[string]float32{}
	p.order = ui.NewMemoFunc(func() placeOrder {
		keys := p.Keys()
		order := placeOrder{keys: keys, index: make(map[string]int, len(keys))}
		for i, key := range keys {
			order.index[key] = i
		}
		if id := st.PromptSentHere(p.Thread); id != "" {
			if i, ok := order.index[p.Prompt(id)]; ok {
				order.reply = keys[i:]
			}
		}
		return order
	}, nil)
	p.room, p.back, p.shown, p.left, p.kept = ui.NewSignal(float32(0)).OwnedWrite(), nil, nil, false, false
	p.away, p.want, p.list = nil, "", placeList{list.Visible, list.AtEnd, list.HoldPlace, func(row int, align style.Alignment) {
		list.HoldPlace()
		list.ScrollTo(row, align)
	}, list.ScrollToEnd}
	ui.OnCleanup(func() { p.away, p.list = nil, placeList{} })
	if place := st.ChatPlaceOf(p.Thread); st.PendingMessageJumpFor(p.Thread) == "" {
		if p.goBack(place) {
			p.left, p.kept = true, true
		} else if place != nil {
			st.KeepChatPlace(p.Thread, nil) // Its rows are gone.
		}
	}
	seen := st.NewestAsked(p.Thread)
	ui.Watch(func() int {
		st.Track(state.DomainNav)
		return st.NewestAsked(p.Thread)
	}, func(asked, _ int) {
		if asked != seen { // It also runs as the list is made.
			seen, p.back, p.away, p.want = asked, nil, nil, ""
			list.ScrollToEnd()
		}
	})
	// The list asks for these rows each time it has placed its rows. What changes
	// here is placed before the frame shows, if the list is asked to do so again.
	var placed func() []int
	placed = func() []int {
		first, last := list.Visible()
		view := p.view(list.LayoutBounds())
		again := p.measure()
		if back := p.back; back != nil {
			if el := p.rows[back.Key]; el.Valid() {
				p.back = nil
				box := el.LayoutBounds()
				y := back.At(box)
				if g := p.grown; g != nil && g.at != nil && g.key == back.Key {
					y = *g.at + g.rest - box.H
				}
				list.ScrollBy(box.Y - view.Y - y)
				again = true
			}
		} else if g := p.grown; g != nil && g.at != nil && p.rows[g.key].Valid() {
			box := p.rows[g.key].LayoutBounds()
			list.ScrollBy(box.Y + box.H - g.rest - view.Y - *g.at)
			again = true
		}
		if p.back == nil {
			p.grown = nil
		}
		if p.look(view, first, last); again {
			p.shown = nil // The rows are about to move: hold none where it is.
		}
		if p.fit(view.H) || again {
			list.Keep(placed)
		}
		return nil
	}
	list.Keep(placed)
	// What is read stays as rows above it change, and as the view gets wider or
	// narrower: the same part of the top row then, not as many points of it.
	list.HoldRow(func() (int, float32, bool) {
		view := p.view(list.LayoutBounds())
		p.fit(view.H) // rows may have gone
		if g := p.grown; g != nil {
			if g.at != nil {
				return 0, 0, false
			}
			i, ok := p.order.Peek().index[g.key]
			el := p.rows[g.key]
			if !ok || !el.Valid() {
				return 0, 0, false
			}
			if g.rest == 0 {
				return i, 0, true
			}
			_, height := el.MeasureWithin(view.W, 1e30)
			return i, height - g.rest, true
		}
		p.held = stepHold{}
		if len(p.shown) == 0 {
			return 0, 0, false
		}
		var row int
		var y float32
		var ok bool
		if p.held, row, y, ok = p.holdSteps(view); ok {
			return row, y, true
		}
		top := p.shown[0]
		i, ok := p.order.Peek().index[top.Key]
		el := p.rows[top.Key]
		if !ok || !el.Valid() {
			return 0, 0, false
		}
		box := ui.Rect{W: view.W}
		if view.W != top.Width {
			_, box.H = el.MeasureWithin(view.W, 1e30)
		}
		return i, max(-top.At(box), 0), true
	})
	ui.AfterFrame(func() {
		p.seek()
		p.loadSteps(st)
		switch {
		case p.back != nil || p.away != nil || len(p.shown) == 0:
			return
		case ui.Untrack(list.AtEnd):
			p.left = false
		}
		// Another pane may show the same chat: only one whose place changes
		// says so. It also does as the reply grows below a reader who had
		// scrolled up only a little.
		switch up := p.left && p.toEnd > p.size.H/4; {
		case up && (p.moved || !p.kept):
			st.KeepChatPlace(p.Thread, p.shown)
			p.kept = true
		case !up && p.kept:
			st.KeepChatPlace(p.Thread, nil)
			p.kept = false
		}
		p.moved = false
	})
}

// HoldInsertion keeps the part of a tall desktop cluster that is in view below
// button, as older calls are added there.
func (p *Place) HoldInsertion(key string, button ui.Element) {
	if p.list.hold == nil || !button.Valid() {
		return
	}
	p.list.hold()
	el := p.rows[key]
	if !el.Valid() {
		return
	}
	box, row := button.LayoutBounds(), el.LayoutBounds()
	from := max(box.Y+box.H, p.size.Y)
	if rest := row.Y + row.H - from; rest > 0 && from < p.size.Y+p.size.H {
		p.grown = &grownRow{key: key, rest: rest}
	}
}

// Linked is called as a link to a message scrolls the list, which isn't the user
// scrolling away from the end.
func (p *Place) Linked() { p.linked, p.away, p.want = true, nil, "" }

// goBack scrolls to the first of rows that is still there, and reports whether
// one is.
func (p *Place) goBack(rows []state.ChatPlaceRow) bool {
	index := p.order.Peek().index
	for _, row := range rows {
		if i, ok := index[row.Key]; ok {
			p.back, p.want, p.tries = &row, "", 0
			p.list.scrollTo(i, style.Start)
			return true
		}
	}
	return false
}

// Leave notes where the reader is, before a search scrolls to its first match.
// Until Return the chat's place stays that one, also for the next time it opens.
// What the search opens at the end of the chat doesn't scroll it.
func (p *Place) Leave() {
	if p.list.atEnd == nil {
		return
	}
	if p.list.hold(); p.away != nil {
		return
	}
	p.away = &readerPlace{left: p.left}
	if !ui.Untrack(p.list.atEnd) {
		p.away.rows = p.shown
	}
}

// Show scrolls to the row of key, unless it is in view. It isn't the user
// scrolling.
func (p *Place) Show(key string) {
	if p.list.hold != nil {
		p.back, p.want, p.tries = nil, key, 0
		p.list.hold() // for another frame, after which seek scrolls
	}
}

// seek scrolls to the row that is to come into view. The rows of the last frame
// may have moved since it was asked for, as earlier messages load.
func (p *Place) seek() {
	key, align := p.want, style.Center
	if p.back != nil {
		key, align = p.back.Key, style.Start
	}
	if key == "" {
		return
	}
	i, ok := p.order.Peek().index[key]
	first, last := p.list.visible()
	if there := p.back == nil && first <= i && i < last; there || !ok || p.tries == 10 {
		p.back, p.want, p.grown = nil, "", nil
		return
	}
	p.tries++
	p.list.scrollTo(i, align)
}

// Return goes back to where Leave was called.
func (p *Place) Return() {
	was := p.away
	if was == nil {
		return
	}
	p.away, p.want, p.left = nil, "", was.left
	if !p.goBack(was.rows) {
		p.list.toEnd()
	}
}

// Stay makes what is in view the reader's place, as they went there themselves.
func (p *Place) Stay() { p.away, p.want = nil, "" }

// view returns the part of the list's box that shows rows.
func (p *Place) view(box ui.Rect) ui.Rect {
	box.Y += p.Top
	box.W -= 2 * p.Side
	box.H -= p.Top + p.Bottom
	return box
}

// measure notes how high the rows are, and reports whether one is new.
func (p *Place) measure() (isNew bool) {
	for key, el := range p.rows {
		if h := el.LayoutBounds().H; key != RoomKey && h > 0 {
			if _, ok := p.heights[key]; !ok {
				isNew = true
			}
			p.heights[key] = h
		}
	}
	return isNew
}

// look notes the rows in view, and whether the user scrolled there: whatever
// else changes leaves the top row where it is, or shows the end.
func (p *Place) look(view ui.Rect, first, last int) {
	keys := ui.Untrack(p.Keys)
	first, last = min(first, len(keys)), min(last, len(keys))
	was, size := p.shown, p.size
	p.shown, p.size = nil, view // Not the same slice: the app's state has it.
	for _, key := range keys[first:last] {
		if el := p.rows[key]; key != RoomKey && el.Valid() {
			box := el.LayoutBounds()
			p.shown = append(p.shown, state.ChatPlaceRow{Key: key, Y: box.Y - view.Y, Width: box.W, Height: box.H})
		}
	}
	p.toEnd = view.H // at least, if the last row isn't made
	if len(keys) > 0 {
		if el := p.rows[keys[len(keys)-1]]; el.Valid() {
			box := el.LayoutBounds()
			p.toEnd = box.Y + box.H - view.Y - view.H
		}
	}
	if len(was) > 0 && size.W == view.W && size.H == view.H {
		i := slices.IndexFunc(p.shown, func(r state.ChatPlaceRow) bool { return r.Key == was[0].Key })
		if i < 0 || p.shown[i].Y > was[0].Y+1 || p.shown[i].Y < was[0].Y-1 {
			p.moved = true
			p.left = p.left || !p.linked && (i < 0 || p.shown[i].Y > was[0].Y)
			p.linked = false
		}
	} else {
		p.moved = true
	}
}

// fit makes the last row as high as the room below the reply in a view of height
// h, and reports whether that changed.
func (p *Place) fit(h float32) bool {
	room := max(h-p.used(h), 0)
	if room == p.room.Peek() {
		return false
	}
	p.room.Set(room)
	return true
}

// used returns how much of h the prompt sent from here and what follows it take:
// all of it if that isn't known, so that the list makes the rows.
func (p *Place) used(h float32) (sum float32) {
	reply := p.order.Peek().reply
	if len(reply) == 0 {
		return h
	}
	for _, key := range reply {
		if key == RoomKey {
			continue
		}
		row, ok := p.heights[key]
		if !ok {
			return h
		}
		if sum += row + p.Gap; sum >= h {
			return h
		}
	}
	return sum
}
