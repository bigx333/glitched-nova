package state

import (
	"cmp"
	"slices"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
)

const (
	// crewFirstRows is how many crew a list shows before "Show more", which
	// adds crewMoreRows at a time.
	crewFirstRows = 8
	crewMoreRows  = 20
	// crewSlackRows more than a page are shown rather than paged away.
	crewSlackRows = 2
	// crewFilterMin is the fewest crew worth filtering, unless some are
	// archived: only the filter leads to those.
	crewFilterMin = 6
)

// CrewList lays out crew for the lists that show them, the desktop's Captain
// crew card and the phone's Agents tab: which group, in what order, how many.
// It lasts as long as its place in the app, shown or not.
type CrewList struct {
	Filter *ui.Signal[int] // the CrewGroup chosen
	extra  *ui.Signal[int] // rows shown past the first page
	// Archived are archived crew to count and show as done.
	Archived []protocol.Thread

	order crewOrder
	// shown are the rows last laid out and shownFor what for. They stay put
	// while the list is held.
	shown    []protocol.Thread
	shownFor crewPage
	paged    bool // some crew were behind "Show more" then
	expanded bool // "Show less" showed then
	filtered bool // the filter has shown, so it stays
}

// NewCrewList returns a list of the first page of the crew at work.
func NewCrewList() CrewList {
	return CrewList{Filter: ui.NewSignal(int(CrewBusy)), extra: ui.NewSignal(0)}
}

// Restart starts the order anew, for a list that is shown again.
func (l *CrewList) Restart() { l.shownFor = crewPage{filter: -2} }

// ShowMore shows another page, and ShowLess the first alone.
func (l *CrewList) ShowMore() { l.extra.Set(l.extra.Peek() + crewMoreRows) }
func (l *CrewList) ShowLess() { l.extra.Set(0) }

// crewUnfiltered is the filter of a list that shows none: all but the archived.
const crewUnfiltered CrewGroup = -1

type crewPage struct {
	filter CrewGroup
	extra  int
}

// crewOrder keeps crew rows in a steady order: needs you, working, idle, done,
// each with the most recently active first when the order starts. After that
// only crew that change group move, to the top of their new one.
type crewOrder struct {
	ids  []string
	rank map[string]int
}

func (o *crewOrder) reset() { *o = crewOrder{} }

// arrange returns the indexes of crew in order, where rank gives a member's
// group. It runs on every thread update, so it does not copy threads.
func (o *crewOrder) arrange(crew []protocol.Thread, rank func(*protocol.Thread) int) []int {
	was := make(map[string]int, len(o.ids))
	for i, id := range o.ids {
		was[id] = i
	}
	type entry struct {
		at     int // in crew
		rank   int
		place  int // in the order before, or -1 where it joins its group
		active time.Time
	}
	rows := make([]entry, len(crew))
	next := make(map[string]int, len(crew))
	for i := range crew {
		t := &crew[i]
		e := entry{at: i, rank: rank(t), place: -1, active: crewActiveAt(t)}
		if at, ok := was[t.ID]; ok && o.rank[t.ID] == e.rank {
			e.place = at
		}
		rows[i] = e
		next[t.ID] = e.rank
	}
	slices.SortFunc(rows, func(a, b entry) int {
		if c := cmp.Compare(a.rank, b.rank); c != 0 {
			return c
		}
		if a.place >= 0 || b.place >= 0 {
			return cmp.Compare(a.place, b.place)
		}
		return cmp.Or(b.active.Compare(a.active), cmp.Compare(crew[a.at].ID, crew[b.at].ID))
	})
	out := make([]int, len(rows))
	o.ids = make([]string, len(rows))
	for i, e := range rows {
		out[i], o.ids[i] = e.at, crew[e.at].ID
	}
	o.rank = next
	return out
}

// crewActiveAt is when t was last active, as the hub sorts threads.
func crewActiveAt(t *protocol.Thread) time.Time {
	if t.LastMessageAt != nil {
		return *t.LastMessageAt
	}
	return t.UpdatedAt
}

// CrewView is what a CrewList shows.
type CrewView struct {
	Total      int    // of the current crew
	Counts     [3]int // by CrewGroup, archived crew too
	ShowFilter bool
	Filter     CrewGroup

	Rows     []CrewRow
	NoMatch  bool // no crew pass the filter
	Left     int  // rows behind "Show more"
	Expanded bool // "Show less" has rows to take away
}

type CrewRow struct {
	Thread   protocol.Thread
	NeedsYou bool
}

// View lays out crew, the current ones. While hold is set the rows shown stay
// where they are, even those of crew that left: they only update, and crew that
// come to need the user join at the end.
func (l *CrewList) View(st *AppState, crew []protocol.Thread, hold bool) CrewView {
	v := CrewView{Total: len(crew), Filter: crewUnfiltered}
	needsYou := func(t *protocol.Thread) bool { return !t.Archived && st.NeedsYou(*t) }
	group := func(t *protocol.Thread) CrewGroup {
		if needsYou(t) {
			return CrewBusy // where the list opens
		}
		return CrewGroupOf(*t)
	}
	current := make(map[string]bool, len(crew))
	for i := range crew {
		current[crew[i].ID] = true
		v.Counts[group(&crew[i])]++
	}
	all := slices.Clip(crew)
	for _, t := range l.Archived {
		if !current[t.ID] {
			all = append(all, t)
			v.Counts[CrewDone]++
		}
	}
	l.filtered = l.filtered || !hold && (len(all) >= crewFilterMin || len(all) > len(crew))
	v.ShowFilter = l.filtered
	if v.ShowFilter {
		v.Filter = CrewGroup(l.Filter.Get())
	}
	page := crewPage{filter: v.Filter, extra: l.extra.Get()}

	matches := func(t *protocol.Thread) bool {
		if page.filter == crewUnfiltered {
			return !t.Archived
		}
		return group(t) == page.filter
	}
	if page.filter != l.shownFor.filter {
		l.order.reset()
	}

	var rows []protocol.Thread
	hold = hold && page == l.shownFor
	if hold {
		at := make(map[string]int, len(l.shown))
		rows = slices.Clone(l.shown)
		for i, t := range rows {
			at[t.ID] = i
		}
		for i := range all {
			t := &all[i]
			if row, ok := at[t.ID]; ok {
				rows[row] = *t
			} else if needsYou(t) {
				rows = append(rows, *t)
			} else if matches(t) && l.paged {
				v.Left++ // but no paging appears under the pointer
			}
		}
	} else {
		first := 0
		var order []int
		for _, i := range l.order.arrange(all, func(t *protocol.Thread) int {
			if needsYou(t) {
				return -1
			}
			return int(CrewGroupOf(*t))
		}) {
			switch t := &all[i]; {
			case needsYou(t):
				first++
			case !matches(t):
				continue
			}
			order = append(order, i)
		}
		// Crew that need the user are never paged away.
		if n := max(crewFirstRows+page.extra, first); len(order) > n+crewSlackRows {
			v.Left = len(order) - n
			order = order[:n]
		}
		for _, i := range order {
			rows = append(rows, all[i])
		}
		l.paged = v.Left > 0
	}
	l.shown, l.shownFor = rows, page

	v.Rows = make([]CrewRow, len(rows))
	for i := range rows {
		v.Rows[i] = CrewRow{Thread: rows[i], NeedsYou: needsYou(&rows[i])}
	}
	if !hold {
		l.expanded = page.extra > 0 && len(rows)+v.Left > crewFirstRows+crewSlackRows
	}
	v.Expanded = l.expanded
	v.NoMatch = v.ShowFilter && v.Counts[page.filter] == 0
	return v
}
