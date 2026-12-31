package mobile

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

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

// threadChildren is how reading the threads right below another went, and the
// crew of a Captain that no shared roster has.
type threadChildren struct {
	loading, loaded bool
	err             string
	seq             uint64 // ThreadsSeq as the last fetch began

	crewLoaded bool
	crewErr    string
}

// stale is a seq that has the page ask again.
const stale = math.MaxUint64

func (ch *threadChildren) load(st *state.AppState, threadID string) {
	if ch.loading || st.Backend == nil {
		return
	}
	ch.loading, ch.seq = true, st.ThreadsSeq
	th, ok := chatThread(st, threadID)
	_, shared := st.CaptainRosters[threadID]
	withCrew := ok && st.IsCaptain(*th) && !shared
	var read state.CrewRead
	// ReadCrew has a deadline of 15 seconds for each of the two.
	runOnHubWithTimeout(st, 31*time.Second, func(ctx context.Context, hub state.Backend) error {
		read = state.ReadCrew(ctx, hub, threadID, withCrew)
		return nil
	}, func(error) {
		ch.loading = false
		ch.err, ch.crewErr = "", ""
		if read.ChildrenErr != nil {
			ch.err = read.ChildrenErr.Error()
		} else {
			ch.loaded = true
		}
		if read.CrewErr != nil {
			ch.crewErr = read.CrewErr.Error()
		} else if withCrew {
			ch.crewLoaded = true
		}
		st.NoteCrewRead(threadID, read)
	})
}

// crewPageView is what the page shows.
type crewPageView struct {
	crew, subs, crewSubs []agentItem
	crewPageInfo
}

type crewPageInfo struct {
	captain bool
	head    agentsCrewHead
	foot    agentsCrewFoot
	crewSub agentsSubHead // subagents that the crew started
	missing int           // crew that no roster has yet
	away    bool          // see state.ReadsDeferred
	members string        // see state.LoadArchivedCrew
	done    bool          // whether archived crew are listed now

	direct                      int // of subs, those that the thread started itself
	subsLoaded                  bool
	crewErr, archiveErr, subErr string // why reading them failed; "" while away
}

func (a crewPageView) equal(b crewPageView) bool {
	return a.crewPageInfo == b.crewPageInfo && slices.Equal(a.crew, b.crew) && slices.Equal(a.subs, b.subs) && slices.Equal(a.crewSubs, b.crewSubs)
}

func newCrewPageView(st *state.AppState, list *state.CrewList, ch *threadChildren, threadID string, now time.Time) crewPageView {
	var v crewPageView
	th, ok := chatThread(st, threadID)
	if !ok {
		th = &protocol.Thread{ID: threadID}
	}
	children, readCrew := st.CrewReadOf(threadID)
	roster, known := st.CaptainRosters[threadID]
	if !known {
		roster, known = readCrew, ch.crewLoaded
	}
	v.away = st.ReadsDeferred(threadID)
	var crewIDs []string
	if v.captain = st.IsCaptain(*th); v.captain {
		if th.CaptainMeta != nil {
			crewIDs = th.CaptainMeta.CrewIDs
		}
		crew, missing := st.CaptainCrewIn(*th, roster)
		archived := st.ArchivedCrewOf(threadID)
		list.Archived = archived.List
		cv := list.View(st, crew, false)
		for _, r := range cv.Rows {
			v.crew = append(v.crew, crewItem(st, r, now))
		}
		v.head, v.foot = crewHeadAndFoot(cv)
		v.crewSubs, v.crewSub = subagentItems(st, st.OtherSubagents(crew, true, roster...), now)
		if v.done = v.head.filter == state.CrewDone || !v.head.showFilter; v.done {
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
			v.missing, v.crewErr = missing, ch.crewErr
		}
	}
	roots, below := state.ThreadSubagents(threadID, crewIDs, roster, slices.Concat(st.Threads, st.Subagents), children)
	groups := st.CrewGrouper()
	for _, r := range state.SubagentTree(threadID, below) {
		it := crewItem(st, state.CrewRow{Thread: r.Thread, NeedsYou: st.NeedsYou(r.Thread), Group: groups.Of(r.Thread)}, now)
		it.depth = r.Depth
		v.subs = append(v.subs, it)
	}
	v.direct, v.subsLoaded, v.subErr = len(roots), ch.loaded, ch.err
	if v.away { // They are read again when it is back.
		v.crewErr, v.archiveErr, v.subErr = "", "", ""
	}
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
	ch.seq = stale // They may have changed while the page was away.
	fresh := true  // and the archived crew
	now := state.Minutes()
	view := ui.NewMemoFunc(func() crewPageView {
		_ = st.Track(state.DomainThreads, state.DomainData, state.DomainConnection)
		return newCrewPageView(st, list, ch, threadID, now())
	}, crewPageView.equal)

	type fetchKey struct {
		rev, seq uint64
		members  string
		done     bool
		away     bool
	}
	ui.Watch(func() fetchKey {
		rev := st.Track(state.DomainThreads, state.DomainData)
		v := view.Get()
		return fetchKey{rev, st.ThreadsSeq, v.members, v.done, v.away}
	}, func(now, was fetchKey) {
		if now.away {
			ch.seq, fresh = stale, true // also what a call from before brings
			return
		}
		if ch.seq != now.seq || !ch.loaded && ch.err == "" {
			ch.load(st, threadID)
		}
		if now.done && (!was.done || now.seq != was.seq) {
			fresh = true // One may be back that no list has.
		}
		st.LoadArchivedCrew(threadID, now.members, fresh)
		fresh = fresh && now.members == ""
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
	away := func() {
		Label(Meta, "They show when the machine is back.", style.Color{}).Style(style.Padding(12, 4))
	}
	section := func(key, title string, count func() string, body func()) {
		ui.Column().Key(key).Style(style.Width(style.Fill), style.NoShrink(true)).Children(func() {
			ui.DynamicOn(count, func(n string) {
				SectionLabel(theme.SectionLabelSpec{Title: title, Count: n})
			})
			body()
		})
	}
	ui.ScrollView().Key("mobile-crew-scroll").TrackScroll(scroll).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Padding(12, ScreenMargin, 36, ScreenMargin), style.Gap(GroupGap)).Children(func() {
			ui.Show(func() bool { return info().captain }, func() {
				section("crew-sec-crew", "Crew", func() string { return fmt.Sprint(info().head.total) }, func() {
					renderCrewList(st, s, list, func() agentsCrewHead { return info().head }, func() agentsCrewFoot { return info().foot }, func() []agentItem { return view.Get().crew })
					type rest struct {
						missing, away bool
						err           string
					}
					ui.DynamicOn(func() rest { v := info(); return rest{v.missing > 0, v.away, v.crewErr} }, func(r rest) {
						switch {
						case r.err != "":
							retry("mobile-crew-again", "Couldn't load crew: "+r.err, func() { ch.load(st, threadID) })
						case r.missing && r.away:
							away()
						case r.missing:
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
			crewSubs := func() []agentItem { return view.Get().crewSubs }
			ui.Show(func() bool { return len(crewSubs()) > 0 }, func() {
				section("crew-sec-crew-subs", "Subagents of crew", func() string { return info().crewSub.count() }, func() { agentRows(st, s, "crew-sub", crewSubs) })
			})
			section("crew-sec-subs", "Subagents & tasks", func() string { return fmt.Sprint(info().direct) }, func() {
				subs := func() []agentItem { return view.Get().subs }
				ui.Show(func() bool { return len(subs()) > 0 }, func() { agentRows(st, s, "sub", subs) })
				type rest struct {
					none, loaded, away bool
					err                string
				}
				ui.DynamicOn(func() rest { v := info(); return rest{v.direct == 0, v.subsLoaded, v.away, v.subErr} }, func(r rest) {
					switch {
					case r.err != "":
						retry("mobile-subs-again", "Couldn't load all of them: "+r.err, func() { ch.load(st, threadID) })
					case r.none && r.loaded:
						Label(Meta, "No nested subagents or side threads spawned.", style.Color{}).Style(style.Padding(12, 4))
					case r.none && r.away:
						away()
					case r.none:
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
