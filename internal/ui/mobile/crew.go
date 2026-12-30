package mobile

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// crewPage lists a Captain's crew, and the subagents and side threads below
// any thread, as two cards of the desktop's Overview do.
const crewPage = "crew"

func init() {
	registerPage(phonePage{Key: crewPage, Title: "Crew", InThread: true, Render: renderCrewPage, ItemTitle: crewPageTitle})
}

func crewPageTitle(st *state.AppState, threadID string) string {
	if th, ok := chatThread(st, threadID); ok && st.IsCaptain(*th) {
		return "Crew"
	}
	return "Subagents & tasks"
}

// crewUI is what the page keeps of each thread.
type crewUI struct {
	lists    map[string]*state.CrewList
	children map[string]*threadChildren
}

func newCrewUI() *crewUI {
	return &crewUI{map[string]*state.CrewList{}, map[string]*threadChildren{}}
}

// threadChildren is what the hub says of the threads right below another.
type threadChildren struct {
	list            []protocol.Thread
	loading, loaded bool
	err             string
	seq             uint64 // ThreadsSeq as the last fetch began
}

func (ch *threadChildren) load(st *state.AppState, threadID string) {
	if ch.loading || st.Backend == nil {
		return
	}
	ch.loading, ch.seq = true, st.ThreadsSeq
	var res protocol.ThreadChildrenResult
	runOnHub(st, func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, protocol.MethodThreadChildren, protocol.IDParams{ID: threadID}, &res)
	}, func(err error) {
		ch.loading, ch.err = false, ""
		if err != nil {
			ch.err = err.Error()
		} else {
			ch.loaded, ch.list = true, res.Children
		}
		st.Touch(state.DomainThreads)
	})
}

// crewPageView is what the page shows.
type crewPageView struct {
	crew, subs []agentItem
	crewPageInfo
}

type crewPageInfo struct {
	captain bool
	head    agentsCrewHead
	foot    agentsCrewFoot
	missing int    // crew that no roster has yet
	members string // see state.LoadArchivedCrew

	direct             int // of subs, those that the thread started itself
	subsLoaded         bool
	archiveErr, subErr string
}

func (a crewPageView) equal(b crewPageView) bool {
	return a.crewPageInfo == b.crewPageInfo && slices.Equal(a.crew, b.crew) && slices.Equal(a.subs, b.subs)
}

func newCrewPageView(st *state.AppState, list *state.CrewList, ch *threadChildren, threadID string) crewPageView {
	var v crewPageView
	th, ok := chatThread(st, threadID)
	if !ok {
		th = &protocol.Thread{ID: threadID}
	}
	roster, known := st.CaptainRosters[threadID]
	var crewIDs []string
	if v.captain = st.IsCaptain(*th); v.captain {
		if th.CaptainMeta != nil {
			crewIDs = th.CaptainMeta.CrewIDs
		}
		crew, missing := st.CaptainCrew(*th)
		archived := st.ArchivedCrewOf(threadID)
		list.Archived = archived.List
		cv := list.View(st, crew, false)
		for _, r := range cv.Rows {
			v.crew = append(v.crew, crewItem(st, r))
		}
		v.head, v.foot = crewHeadAndFoot(cv)
		if v.head.filter == state.CrewDone || !v.head.showFilter {
			v.archiveErr = archived.Err
		}
		if len(v.crew) == 0 && !v.head.showFilter {
			v.foot.none = "No crew threads assigned to this Captain yet."
		}
		if known {
			ids := make([]string, len(crew))
			for i := range crew {
				ids[i] = crew[i].ID
			}
			slices.Sort(ids)
			v.members = "crew:" + strings.Join(ids, ",")
		} else {
			v.missing = missing
		}
	}
	roots, below := state.ThreadSubagents(threadID, crewIDs, roster, slices.Concat(st.Threads, st.Subagents), ch.list)
	for _, r := range state.SubagentRows(roots, below) {
		it := crewItem(st, state.CrewRow{Thread: r.Thread, NeedsYou: st.NeedsYou(r.Thread)})
		it.depth = r.Depth
		v.subs = append(v.subs, it)
	}
	v.direct, v.subsLoaded, v.subErr = len(roots), ch.loaded, ch.err
	return v
}

func renderCrewPage(st *state.AppState, s *Shell, threadID string) {
	u, scroll := perHub(s, newCrewUI), s.screenScroll(st)
	list, ch := u.lists[threadID], u.children[threadID]
	if list == nil {
		l := state.NewCrewList()
		list, ch = &l, &threadChildren{}
		u.lists[threadID], u.children[threadID] = list, ch
	}
	list.Restart()
	ch.seq = 0 // They may have changed while the page was away.
	st.ReloadArchivedCrew(threadID)
	view := ui.NewMemoFunc(func() crewPageView {
		_ = st.Track(state.DomainThreads, state.DomainData)
		return newCrewPageView(st, list, ch, threadID)
	}, crewPageView.equal)

	type fetchKey struct {
		rev, seq uint64
		members  string
		asleep   bool
	}
	ui.Watch(func() fetchKey {
		rev := st.Track(state.DomainThreads, state.DomainData)
		return fetchKey{rev, st.ThreadsSeq, view.Get().members, issuesOffline(st) || st.ThreadBoatStatus(threadID).DeferReads}
	}, func(now, was fetchKey) {
		if now.asleep {
			return
		}
		if ch.seq != now.seq || was.asleep || !ch.loaded && ch.err == "" {
			ch.load(st, threadID)
		}
		st.LoadArchivedCrew(threadID, now.members)
	})

	info := func() crewPageInfo { return view.Get().crewPageInfo }
	retry := func(key, text string, again func()) {
		Notice(theme.ToneWarning, text)
		Button(key, ButtonSpec{Variant: ButtonTonal, Tone: theme.ToneNeutral, Icon: "arrow.clockwise", Label: "Try Again"}).OnClick(again)
	}
	loading := func() {
		ui.Row().Style(style.Width(style.Fill), style.Justify(style.Center), style.Padding(24)).Children(func() {
			theme.Spinner(24, style.Palette.Accent)
		})
	}
	section := func(key, title string, count func() int, body func()) {
		ui.Column().Key(key).Style(style.Width(style.Fill), style.NoShrink(true)).Children(func() {
			ui.DynamicOn(count, func(n int) {
				SectionLabel(theme.SectionLabelSpec{Title: title, Count: fmt.Sprint(n)})
			})
			body()
		})
	}
	ui.ScrollView().Key("mobile-crew-scroll").TrackScroll(scroll).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Padding(12, ScreenMargin, 36, ScreenMargin), style.Gap(GroupGap)).Children(func() {
			ui.Show(func() bool { return info().captain }, func() {
				section("crew-sec-crew", "Crew", func() int { v := info(); return v.head.counts[state.CrewAll] + v.missing }, func() {
					crew := func() []agentItem { return view.Get().crew }
					renderCrewList(list, func() agentsCrewHead { return info().head }, func() agentsCrewFoot { return info().foot }, crew, func() { agentRows(st, s, "crew", crew) })
					ui.DynamicOn(func() bool { return info().missing > 0 }, func(missing bool) {
						if missing {
							loading()
						}
					})
					ui.DynamicOn(func() string { return info().archiveErr }, func(why string) {
						if why != "" {
							retry("mobile-crew-archived-again", "Couldn't load archived crew: "+why, func() { st.ReloadArchivedCrew(threadID) })
						}
					})
				})
			})
			section("crew-sec-subs", "Subagents & tasks", func() int { return info().direct }, func() {
				subs := func() []agentItem { return view.Get().subs }
				ui.Show(func() bool { return len(subs()) > 0 }, func() { agentRows(st, s, "sub", subs) })
				type rest struct {
					none, loaded bool
					err          string
				}
				ui.DynamicOn(func() rest { v := info(); return rest{v.direct == 0, v.subsLoaded, v.subErr} }, func(r rest) {
					switch {
					case r.err != "":
						retry("mobile-subs-again", "Couldn't load all of them: "+r.err, func() { ch.load(st, threadID) })
					case r.none && r.loaded:
						Label(Meta, "No nested subagents or side threads spawned.", style.Color{}).Style(style.Padding(12, 4))
					case r.none && !issuesOffline(st):
						loading()
					}
				})
			})
		})
	})
}

// crewButton leads from a Captain's row to its crew.
func crewButton(s *Shell, it agentItem) {
	Button("agents-crew-of-"+it.id, ButtonSpec{Variant: ButtonGhost, Compact: true, Icon: "person.2", AccessLabel: "Crew of " + it.title}).OnClick(func() {
		mygo.Haptics.Selection()
		s.openPage(crewPage, it.id)
	})
}
