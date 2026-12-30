package panes

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/hostplace"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

const (
	// crewTitleMin is what a crew row's title keeps in a narrow pane; the name
	// of the machine it runs on gives way instead.
	crewTitleMin float32 = 64
)

// crewListState is what a Captain crew card keeps while its pane exists, shown
// or not.
type crewListState struct {
	state.CrewList // its Archived is the Captain's, which no roster carries
	// filterScroll is how far the filter is scrolled where it does not fit.
	filterScroll *ui.ScrollState
}

func newCrewListState() crewListState {
	return crewListState{CrewList: state.NewCrewList(), filterScroll: ui.NewScrollState()}
}

// crewView is what the Captain crew card shows. Its parts are rebuilt only
// where they differ from the view before.
type crewView struct {
	err     string // the roster fetch's
	pending bool   // still waiting on the first roster
	members string // the crew's IDs, "" until they are known

	state.CrewView

	archivedErr string
}

func (a crewView) equal(b crewView) bool {
	return a.sameRows(b) && a.head() == b.head() && a.foot() == b.foot() && a.members == b.members
}

func (a crewView) sameRows(b crewView) bool {
	return slices.EqualFunc(a.Rows, b.Rows, func(x, y state.CrewRow) bool { return crewKey(x) == crewKey(y) })
}

type crewRowKey struct {
	id, title, host string
	kind            protocol.ThreadKind
	status          protocol.ThreadStatus
	group           state.CrewGroup
	archived        bool
	needsYou        bool
	err             string
}

// crewKey is all of a row that shows.
func crewKey(r state.CrewRow) crewRowKey {
	return crewRowKey{r.Thread.ID, r.Thread.Title, r.Thread.HostID, r.Thread.Kind, r.Thread.Status, state.CrewGroupOf(r.Thread), r.Thread.Archived, r.NeedsYou, r.Thread.LastError}
}

type crewHead struct {
	err        string
	pending    bool
	total      int
	counts     [3]int
	showFilter bool
}

func (a crewView) head() crewHead { return crewHead{a.err, a.pending, a.Total, a.Counts, a.ShowFilter} }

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
	return crewFoot{a.pending, a.Filter, a.NoMatch, a.Left, a.Expanded, a.archivedErr, len(a.Rows) == 0 && !a.ShowFilter && a.err == ""}
}

func (m *Manager) renderOverviewCaptainCrew(st *state.AppState, threadID, leafID string, os *overviewPaneState, key string) {
	list := &os.crewList
	list.Restart() // shown again
	fresh := true  // archived crew may have come and gone meanwhile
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
			_, roster = st.CrewReadOf(threadID)
		}
		crew := mergeCaptainCrew(threadID, crewIDs, roster, st.Threads)
		archived := st.ArchivedCrewOf(threadID)
		list.Archived = archived.List
		v := crewView{CrewView: list.View(st, crew, hovered.Get())}
		if v.Filter == state.CrewDone || !v.ShowFilter {
			v.archivedErr = archived.Err
		}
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
		members  string
		deferred bool
		done     bool   // whether archived crew are listed now
		seq      uint64 // of the hub's threads
	}
	ui.Watch(func() fetchKey {
		_ = st.Track(state.DomainData)
		_ = st.Track(state.DomainConnection)
		_ = st.Track(state.DomainThreads)
		v := view.Get()
		return fetchKey{v.members, st.ReadsDeferred(threadID), v.Filter == state.CrewDone || !v.ShowFilter, st.ThreadsSeq}
	}, func(k, was fetchKey) {
		if k.done && (!was.done || k.seq != was.seq) {
			fresh = true // One may be back that no list has.
		}
		st.LoadArchivedCrew(threadID, k.members, fresh)
		fresh = k.deferred || fresh && k.members == ""
	})

	// Bring the filter chosen into view, by the arrows too.
	ui.Watch(list.Filter.Get, func(filter, _ int) {
		switch state.CrewGroup(filter) {
		case state.CrewBusy:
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
					for _, r := range rows.Get().Rows {
						renderCrewRow(st, threadID, leafID, key, r)
					}
				})
			})
		ui.DynamicOn(func() crewFoot { return view.Get().foot() }, func(f crewFoot) {
			renderCrewFoot(st, threadID, os, key, f)
		})
	})
}

// renderCrewHead draws the card's title, its filter and a failed roster fetch.
func renderCrewHead(st *state.AppState, threadID, leafID string, os *overviewPaneState, key string, h crewHead) {
	count := ""
	if !h.pending {
		count = fmt.Sprintf("%d", h.total)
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
			theme.SegmentedItems(os.crewList.Filter, theme.SizeCompact, items...).Key("ov-crew-filter-" + key).Label("Filter crew")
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

func renderCrewRow(st *state.AppState, threadID, leafID, key string, r state.CrewRow) {
	mb := r.Thread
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
	if tip := st.ThreadErrorTooltip(mb); tip != "" {
		row.Tooltip(tip)
	}
	row.Children(func() {
		if state.CrewWorking(mb) && !mb.Archived {
			theme.Activity(theme.IconControl, mb.Status != protocol.ThreadStatusBackground)
		} else {
			theme.Icon("person.crop.circle", theme.IconControl, style.Palette.TextMuted)
		}
		dynLabel(theme.Body, title, func(p theme.Palette) style.Color { return p.Text }).Style(style.Grow(1), style.Shrink(1), style.MinWidth(crewTitleMin), style.SingleLine(true))
		hostplace.Mark(st, mb)
		switch {
		case mb.Archived:
			theme.NeutralChip("archived")
		case r.NeedsYou && mb.Status != protocol.ThreadStatusWaiting:
			theme.TonalChip(theme.ToneWarning, "needs you")
		case state.CrewGroupOf(mb) == state.CrewDone:
			theme.NeutralChip("done")
		default:
			theme.TonalChip(threadStatusTone(mb.Status), state.StatusLabel(mb.Status))
		}
	})
}

// renderCrewFoot draws what follows the rows: that there are none, and paging.
func renderCrewFoot(st *state.AppState, threadID string, os *overviewPaneState, key string, f crewFoot) {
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
			st.ReloadArchivedCrew(threadID)
		})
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
			button("more", "chevron.down", fmt.Sprintf("Show more (%d left)", f.left), list.ShowMore)
		}
		if f.expanded {
			button("less", "chevron.up", "Show less", list.ShowLess)
		}
	})
}
