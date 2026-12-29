package panes

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/hostplace"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

const (
	// crewFirstRows is how many crew the Captain crew card shows before "Show
	// more", which adds crewMoreRows at a time.
	crewFirstRows = 8
	crewMoreRows  = 20
	// crewSlackRows more than a page are shown rather than paged away.
	crewSlackRows = 2
	// crewFilterMin is the fewest crew worth filtering, unless some are
	// archived: only the filter leads to those.
	crewFilterMin = 6
	// crewTitleMin is what a crew row's title keeps in a narrow pane; the name
	// of the machine it runs on gives way instead.
	crewTitleMin float32 = 64
)

// crewListState is what a Captain crew card keeps while its pane exists, shown
// or not.
type crewListState struct {
	filter *ui.Signal[int] // a state.CrewGroup
	// filterScroll is how far the filter is scrolled where it does not fit.
	filterScroll *ui.ScrollState
	extra        *ui.Signal[int] // rows shown past the first page

	order crewOrder
	// shown are the rows last laid out and shownFor what for. They stay put
	// while the pointer is over them.
	shown    []protocol.Thread
	shownFor crewPage
	paged    bool // some crew were behind "Show more" then
	expanded bool // "Show less" showed then
	filtered bool // the filter has shown, so it stays

	// archived is the Captain's archived crew, which no roster carries.
	// archivedFor is the membership it was fetched for since the card was
	// opened and members the current one: crew only become archived by leaving
	// the roster, so nothing else needs a fetch.
	members         string
	archived        []protocol.Thread
	archivedFor     string
	archivedLoading bool
	archivedErr     string
}

func newCrewListState() crewListState {
	return crewListState{filter: ui.NewSignal(int(state.CrewAll)), extra: ui.NewSignal(0), filterScroll: ui.NewScrollState()}
}

type crewPage struct {
	filter state.CrewGroup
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

// crewView is what the Captain crew card shows. Its parts are rebuilt only
// where they differ from the view before.
type crewView struct {
	err     string // the roster fetch's
	pending bool   // still waiting on the first roster
	members string // the crew's IDs, "" until they are known

	counts     [4]int // by state.CrewGroup
	showFilter bool
	filter     state.CrewGroup

	rows     []crewRow
	noMatch  bool // no crew pass the filter
	left     int  // rows behind "Show more"
	expanded bool

	archivedErr string
}

type crewRow struct {
	th       protocol.Thread
	needsYou bool
}

func (a crewView) equal(b crewView) bool {
	rows := a.sameRows(b)
	a.rows, b.rows = nil, nil
	return rows && a.head() == b.head() && a.foot() == b.foot() && a.members == b.members
}

func (a crewView) sameRows(b crewView) bool {
	return slices.EqualFunc(a.rows, b.rows, func(x, y crewRow) bool { return x.key() == y.key() })
}

type crewRowKey struct {
	id, title, host string
	kind            protocol.ThreadKind
	status          protocol.ThreadStatus
	group           state.CrewGroup
	archived        bool
	needsYou        bool
}

// key is all of a row that shows.
func (r crewRow) key() crewRowKey {
	return crewRowKey{r.th.ID, r.th.Title, r.th.HostID, r.th.Kind, r.th.Status, state.CrewGroupOf(r.th), r.th.Archived, r.needsYou}
}

type crewHead struct {
	err        string
	pending    bool
	counts     [4]int
	showFilter bool
}

func (a crewView) head() crewHead { return crewHead{a.err, a.pending, a.counts, a.showFilter} }

type crewFoot struct {
	pending     bool
	filter      state.CrewGroup
	noMatch     bool
	left        int
	expanded    bool
	archivedErr string
	empty       bool
}

func (a crewView) foot() crewFoot {
	return crewFoot{a.pending, a.filter, a.noMatch, a.left, a.expanded, a.archivedErr, len(a.rows) == 0 && !a.showFilter && a.err == ""}
}

// view lays out crew, the Captain's current crew. While hold is set the rows
// shown stay where they are, even those of crew that left: they only update,
// and crew that come to need the user join at the end.
func (l *crewListState) view(st *state.AppState, crew []protocol.Thread, hold bool) crewView {
	var v crewView
	current := make(map[string]bool, len(crew))
	for i := range crew {
		current[crew[i].ID] = true
		v.counts[state.CrewGroupOf(crew[i])]++
	}
	v.counts[state.CrewAll] = len(crew)
	all := slices.Clip(crew)
	for _, t := range l.archived {
		if !current[t.ID] {
			all = append(all, t)
			v.counts[state.CrewDone]++
		}
	}
	l.filtered = l.filtered || !hold && (len(all) >= crewFilterMin || len(all) > len(crew))
	v.showFilter = l.filtered
	if v.showFilter {
		v.filter = state.CrewGroup(l.filter.Get())
	}
	page := crewPage{filter: v.filter, extra: l.extra.Get()}

	needsYou := func(t *protocol.Thread) bool { return !t.Archived && st.NeedsYou(*t) }
	matches := func(t *protocol.Thread) bool {
		if page.filter == state.CrewAll {
			return !t.Archived
		}
		return state.CrewGroupOf(*t) == page.filter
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
				v.left++ // but no paging appears under the pointer
			}
		}
	} else {
		first := 0
		var order []int
		for _, i := range l.order.arrange(all, func(t *protocol.Thread) int {
			if needsYou(t) {
				return 0
			}
			return int(state.CrewGroupOf(*t))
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
			v.left = len(order) - n
			order = order[:n]
		}
		for _, i := range order {
			rows = append(rows, all[i])
		}
		l.paged = v.left > 0
	}
	l.shown, l.shownFor = rows, page

	v.rows = make([]crewRow, len(rows))
	for i := range rows {
		v.rows[i] = crewRow{th: rows[i], needsYou: needsYou(&rows[i])}
	}
	if !hold {
		l.expanded = page.extra > 0 && len(rows)+v.left > crewFirstRows+crewSlackRows
	}
	v.expanded = l.expanded
	v.noMatch = v.showFilter && v.counts[page.filter] == 0
	if page.filter == state.CrewDone {
		v.archivedErr = l.archivedErr
	}
	return v
}

func (m *Manager) renderOverviewCaptainCrew(st *state.AppState, threadID, leafID string, os *overviewPaneState, key string) {
	c := ui.Current()
	list := &os.crewList
	list.shownFor = crewPage{filter: -1} // shown again: start the order anew
	list.archivedFor = ""                // crew may have come and gone meanwhile
	hovered := ui.NewSignal(false)

	view := ui.NewMemoFunc(func() crewView {
		_ = st.Track(state.DomainThreads)
		_ = os.crewRev.Get()
		th, _ := st.FindThread(threadID)
		if th == nil {
			return crewView{}
		}
		var crewIDs []string
		if th.CaptainMeta != nil {
			crewIDs = th.CaptainMeta.CrewIDs
		}
		// Prefer the shared roster the sidebar reads: answers and request
		// deltas update it in place (UpdateThreadCopies). The pane's own fetch
		// covers a Captain the shared sync hasn't reached yet.
		roster, shared := st.CaptainRosters[threadID]
		if !shared {
			roster = os.crew
		}
		crew := mergeCaptainCrew(threadID, crewIDs, roster, st.Threads)
		v := list.view(st, crew, hovered.Get())
		v.err = os.crewErr
		// Still waiting on the first roster fetch while the Captain reports more
		// crew than we can resolve (subagent crew only arrive via the roster).
		v.pending = !os.crewLoaded && os.crewErr == "" && len(crewIDs) > len(crew)
		if shared || os.crewLoaded {
			ids := make([]string, len(crew))
			for i := range crew {
				ids[i] = crew[i].ID
			}
			slices.Sort(ids)
			v.members = "crew:" + strings.Join(ids, ",")
		}
		return v
	}, crewView.equal)

	type fetchKey struct {
		members string
		asleep  bool
	}
	ui.Watch(func() fetchKey {
		_ = st.Track(state.DomainData)
		return fetchKey{view.Get().members, st.ThreadBoatStatus(threadID).DeferReads}
	}, func(k, _ fetchKey) {
		list.members = k.members
		if !k.asleep {
			m.fetchArchivedCrew(c, st, threadID, os)
		}
	})

	// Bring the filter chosen into view, by the arrows too.
	ui.Watch(list.filter.Get, func(filter, _ int) {
		switch state.CrewGroup(filter) {
		case state.CrewAll:
			list.filterScroll.ScrollTo(0, 0)
		case state.CrewDone:
			list.filterScroll.ScrollTo(math.MaxFloat32, 0)
		}
	})

	ui.Column().Key("ov-crew-"+key).Style(style.Width(style.Fill), style.Gap(theme.Space2)).Children(func() {
		ui.DynamicOn(func() crewHead { return view.Get().head() }, func(h crewHead) {
			renderCrewHead(st, threadID, leafID, os, key, h)
		})
		rows := ui.NewMemoFunc(func() crewView { return view.Get() }, crewView.sameRows)
		ui.Column().Style(style.Width(style.Fill), style.Gap(theme.Space2)).
			OnHover(func(in bool) { hovered.Set(in) }).
			Children(func() {
				ui.Dynamic(func() {
					for _, r := range rows.Get().rows {
						renderCrewRow(st, threadID, leafID, key, r)
					}
				})
			})
		ui.DynamicOn(func() crewFoot { return view.Get().foot() }, func(f crewFoot) {
			m.renderCrewFoot(c, st, threadID, os, key, f)
		})
	})
}

// renderCrewHead draws the card's title, its filter and a failed roster fetch.
func renderCrewHead(st *state.AppState, threadID, leafID string, os *overviewPaneState, key string, h crewHead) {
	count := ""
	if !h.pending {
		count = fmt.Sprintf("%d", h.counts[state.CrewAll])
	}
	theme.SectionLabel(theme.SectionLabelSpec{Title: "Captain crew", Count: count, Trailing: func() {
		// The filter counts them too.
		if n := h.counts[state.CrewBusy]; n > 0 && !h.showFilter {
			theme.TonalChip(theme.ToneAccent, fmt.Sprintf("%d working", n))
		}
		paneIconButton("ov-cap-issues-"+key, "circle.inset.filled", "Issues", false).OnClick(func() {
			st.OpenPaneTab(threadID, leafID, state.PaneTab{
				Kind:       state.PaneCaptainIssues,
				Title:      "Captain issues",
				ResourceID: threadID,
				Closable:   true,
			})
		})
	}})
	if h.showFilter {
		items := make([]theme.SegmentedItem, len(h.counts))
		for g, n := range h.counts {
			items[g].Label = fmt.Sprintf("%s %d", state.CrewGroup(g), n)
		}
		// It fits a narrow pane until the counts take three digits, then scrolls.
		ui.ScrollView().Key("ov-crew-filter-scroll-"+key).TrackScroll(os.crewList.filterScroll).Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.Width(style.Fill), style.NoShrink(true), style.Padding(0, 0, theme.Space4, theme.Space8)).Children(func() {
			theme.SegmentedItems(os.crewList.filter, theme.SizeCompact, items...).Key("ov-crew-filter-" + key).Label("Filter crew")
		})
	}
	// Errors are surfaced even when (possibly stale) rows exist.
	if h.err != "" {
		crewErrorRow("ov-crew-retry-"+key, "Couldn't load crew: "+h.err, func() {
			os.crewErr = ""
			os.loadedChildren = false
			os.crewRev.Set(os.crewRev.Peek() + 1)
		})
	}
}

func crewErrorRow(key, text string, retry func()) {
	ui.Row().Style(style.Width(style.Fill), style.Padding(0, theme.Space4, 0, theme.Space8), style.Height(theme.RowHeight), style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
		theme.Icon("exclamationmark.triangle", theme.IconControl, style.Palette.Danger)
		dynLabel(theme.Small, text, dangerTextColor).Style(style.Grow(1), style.Shrink(1), style.SingleLine(true))
		compactButton(key, "arrow.clockwise", "Retry", false).OnClick(retry)
	})
}

func renderCrewRow(st *state.AppState, threadID, leafID, key string, r crewRow) {
	mb := r.th
	title := mb.Title
	if title == "" {
		title = mb.ID
	}
	row := overviewRow("ov-crew-row-"+key+"-"+mb.ID, 0)
	row.OnClick(func() {
		kind := state.PaneTask
		if mb.Kind == protocol.ThreadKindSideThread {
			kind = state.PaneSideThread
		}
		st.OpenPaneTab(threadID, leafID, state.PaneTab{
			Kind:       kind,
			Title:      title,
			ResourceID: mb.ID,
			Closable:   true,
		})
	})
	row.Children(func() {
		if state.CrewWorking(mb) && !mb.Archived {
			theme.Activity(theme.IconControl, true)
		} else {
			theme.Icon("person.crop.circle", theme.IconControl, style.Palette.TextMuted)
		}
		dynLabel(theme.Body, title, func(p theme.Palette) style.Color { return p.Text }).Style(style.Grow(1), style.Shrink(1), style.MinWidth(crewTitleMin), style.SingleLine(true))
		hostplace.Mark(st, mb)
		switch {
		case mb.Archived:
			theme.NeutralChip("archived")
		case r.needsYou && mb.Status != protocol.ThreadStatusWaiting:
			theme.TonalChip(theme.ToneWarning, "needs you")
		case state.CrewGroupOf(mb) == state.CrewDone:
			theme.NeutralChip("done")
		default:
			theme.TonalChip(threadStatusTone(mb.Status), string(mb.Status))
		}
	})
}

// renderCrewFoot draws what follows the rows: that there are none, and paging.
func (m *Manager) renderCrewFoot(c *ui.Context, st *state.AppState, threadID string, os *overviewPaneState, key string, f crewFoot) {
	note := func(text string) {
		theme.Label(theme.Small, text, style.Color{}).Style(style.Padding(0, theme.Space8))
	}
	if f.pending {
		ui.Row().Style(style.Padding(0, theme.Space8), style.Height(theme.RowHeight), style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
			theme.Spinner(12, style.Palette.TextMuted)
			theme.Label(theme.Small, "Loading crew…", style.Color{})
		})
		return
	}
	switch {
	case f.archivedErr != "":
		crewErrorRow("ov-crew-archived-retry-"+key, "Couldn't load archived crew: "+f.archivedErr, func() {
			os.crewList.archivedFor = ""
			m.fetchArchivedCrew(c, st, threadID, os)
		})
	case f.noMatch && f.filter == state.CrewAll:
		note("No current crew.")
	case f.empty:
		note("No crew threads assigned to this Captain yet.")
	case f.noMatch:
		note("No " + strings.ToLower(f.filter.String()) + " crew.")
	}
	if f.left == 0 && !f.expanded {
		return
	}
	list := &os.crewList
	button := func(id, icon, label string, press func()) {
		compactButton("ov-crew-"+id+"-"+key, icon, label, false).OnClick(press)
	}
	ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space4), style.Align(style.Center)).Children(func() {
		if f.left > 0 {
			button("more", "chevron.down", fmt.Sprintf("Show more (%d left)", f.left), func() { list.extra.Set(list.extra.Peek() + crewMoreRows) })
		}
		if f.expanded {
			button("less", "chevron.up", "Show less", func() { list.extra.Set(0) })
		}
	})
}

// fetchArchivedCrew fetches the Captain's archived crew once for each
// membership of its crew.
func (m *Manager) fetchArchivedCrew(c *ui.Context, st *state.AppState, threadID string, os *overviewPaneState) {
	list := &os.crewList
	if list.members == "" || list.members == list.archivedFor || list.archivedLoading || st.Backend == nil {
		return
	}
	params := protocol.ThreadListParams{HostID: "local", CaptainID: threadID, IncludeArchived: true, IncludeSubagent: true}
	if th, _ := st.FindThread(threadID); th != nil && th.HostID != "" {
		params.HostID = th.HostID
	}
	list.archivedLoading = true
	list.archivedFor = list.members
	backend := st.Backend
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		var res protocol.ThreadListResult
		err := backend.Call(ctx, protocol.MethodThreadList, params, &res)
		m.postUICtx(c, st, func() {
			list.archivedLoading = false
			list.archivedErr = ""
			if err != nil {
				list.archivedErr = err.Error()
			} else {
				list.archived = slices.DeleteFunc(res.Threads, func(t protocol.Thread) bool { return !t.Archived })
			}
			os.crewRev.Set(os.crewRev.Peek() + 1)
			m.fetchArchivedCrew(c, st, threadID, os) // the crew may have changed meanwhile
		})
	}()
}
