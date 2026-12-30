package mobile

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/pulls"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

const linkedPage = "linked"

func init() {
	registerPage(phonePage{Key: linkedPage, Title: "Pull requests & issues", InThread: true, Render: renderLinkedPage})
}

// linkedItem is a row of the page: the heading of a part, a pull request, an
// issue, the row that shows the merged ones, why there is nothing, or what the
// lists may lack.
type linkedItem struct {
	key, title, value string
	kind              linkedKind
	pull              pullItem
	tone              theme.Tone // of a notice
	first, last       bool
}

type linkedKind uint8

const (
	linkedHead linkedKind = iota
	linkedPull
	linkedIssue
	linkedClosed
	linkedNone
	linkedNotice
)

// linkedCrew is what the hub says about a Captain's crew.
type linkedCrew struct {
	asking bool
	read   state.CrewRead
}

// readLinkedCrew reads it once the page is there and the hub and the Captain's
// machine can be asked, and anew when the Captain moves. again reads it anew
// and reports whether an answer is still to come.
func readLinkedCrew(st *state.AppState, threadID string) (crew *ui.Signal[linkedCrew], again func() bool) {
	crew = ui.NewSignalFunc(linkedCrew{}, func(linkedCrew, linkedCrew) bool { return false })
	type place struct {
		hub     uint64
		machine string
		can     bool
	}
	at := func() place {
		_ = st.Track(state.DomainThreads, state.DomainData, state.DomainConnection)
		th, ok := chatThread(st, threadID)
		if !ok {
			return place{hub: st.HubEpoch()}
		}
		return place{st.HubEpoch(), th.HostID, state.HasCrew(th) && !issuesOffline(st) && !st.MachineAsleep(th.HostID)}
	}
	stop := func() {} // ends the read that is under way, whose answer is dropped
	again = func() bool {
		was := crew.Peek()
		if was.asking || !ui.Untrack(at).can {
			return was.asking
		}
		crew.Set(linkedCrew{asking: true, read: was.read})
		_, listed := st.CaptainRosters[threadID]
		var now state.CrewRead
		wanted, cancel := context.WithCancel(context.Background())
		stop = cancel
		runOnHubWithTimeout(st, 30*time.Second, func(ctx context.Context, hub state.Backend) error {
			ctx, done := context.WithCancel(ctx)
			defer done()
			defer context.AfterFunc(wanted, done)()
			now = state.ReadCrew(ctx, hub, threadID, !listed)
			return nil
		}, func(error) {
			if wanted.Err() != nil {
				return
			}
			cancel()
			if now.ChildrenErr != nil {
				now.Children = was.read.Children
			}
			if now.CrewErr != nil {
				now.Crew = was.read.Crew
			}
			crew.Set(linkedCrew{read: now})
		})
		return crew.Peek().asking
	}
	ui.Watch(at, func(now, was place) { // at once, and as it changes
		stop()
		if now.hub != was.hub || now.machine != was.machine {
			crew.Set(linkedCrew{})
		} else if old := crew.Peek(); old.asking {
			crew.Set(linkedCrew{read: old.read})
		}
		if now.can {
			again()
		}
	})
	ui.OnCleanup(func() { stop() })
	return crew, again
}

func linkedItems(st *state.AppState, c *ui.Context, threadID string, showClosed bool, crew linkedCrew) []linkedItem {
	_ = st.Track(state.DomainData, state.DomainThreads)
	var rows []linkedItem
	open, closed := 0, 0
	for _, lp := range st.LinkedPulls(threadID, crew.read.Children, crew.read.Crew) {
		if state.OpenPull(lp.PR.State) {
			open++
		} else if closed++; !showClosed {
			continue
		}
		it := newPullItem(c, lp.PR, pulls.StateTone(theme.Current(), lp.PR).Solid)
		it.meta = pulls.StateLabel(lp.PR) + " · " + it.meta
		if lp.Source != nil {
			it.where = threadDisplayTitle(*lp.Source) + " · " + it.where
		}
		rows = append(rows, linkedItem{key: it.key, kind: linkedPull, pull: it})
	}
	if closed > 0 {
		toggle := linkedItem{key: "closed", kind: linkedClosed, title: fmt.Sprintf("Show %d merged/closed", closed)}
		if showClosed {
			toggle.title = "Hide merged/closed"
		}
		rows = slices.Insert(rows, open, toggle)
	}
	count := func(n int) string {
		if n == 0 {
			return ""
		}
		return strconv.Itoa(n)
	}
	part := func(key, title string, n int, none string, rows []linkedItem) []linkedItem {
		out := []linkedItem{{key: key, title: title, value: count(n)}}
		if len(rows) == 0 {
			return append(out, linkedItem{key: key + "-none", kind: linkedNone, title: none})
		}
		rows[0].first, rows[len(rows)-1].last = true, true
		return append(out, rows...)
	}
	ls := pulls.ListStateOf(st)
	none := "No pull requests linked to this thread."
	switch {
	case issuesOffline(st):
		none = "Linked ones appear once the app reaches the hub again."
	case ls.Asking || crew.asking:
		none = "Loading pull requests…"
	case ls.Problem != "" || ls.Missing != "":
		none = "None in the lists that could be loaded."
	}
	var out []linkedItem
	for i, n := range pullListNotices(st, ls) {
		out = append(out, linkedItem{key: strconv.Itoa(i), kind: linkedNotice, title: n.text, tone: n.tone, first: i == 0})
	}
	out = append(out, part("pulls", "Linked pull requests", open, none, rows)...)

	if !crew.asking && (crew.read.ChildrenErr != nil || crew.read.CrewErr != nil) {
		out = append(out, linkedItem{key: "crew", kind: linkedNone, title: "Couldn't load the whole crew, so some pull requests may be missing."})
	}

	var issues []linkedItem
	for _, iss := range st.LinkedIssues(threadID) {
		issues = append(issues, linkedItem{key: iss.ID, kind: linkedIssue, title: iss.Title, value: strings.Trim(iss.Code+" · "+state.IssueStateName(st.IssueStates, iss.StateID), " ·")})
	}
	none = "No issues linked to this thread."
	if waiting := !st.IssuesListed(); waiting && issuesOffline(st) {
		none = "Linked ones appear once the app reaches the hub again."
	} else if waiting {
		none = "Loading issues…"
		if why := st.IssuesProblem(); why != "" {
			none = "Couldn't load the issues. Pull down to try again.\n" + why
		}
	}
	return append(out, part("issues", "Linked issues", len(issues), none, issues)...)
}

// renderLinkedPage lists the pull requests and the issues of a thread, as the
// desktop's Overview and Issue panes do.
func renderLinkedPage(st *state.AppState, s *Shell, threadID string) {
	c := ui.Current()
	pulls.KeepCurrent(st)
	showClosed, refreshing, readingIssues := ui.NewSignal(false), ui.NewSignal(false), ui.NewSignal(false)
	crew, readCrew := readLinkedCrew(st, threadID)
	items := ui.NewMemoFunc(func() []linkedItem { return linkedItems(st, c, threadID, showClosed.Get(), crew.Get()) }, slices.Equal)
	asking := func() bool {
		_ = st.Track(state.DomainData)
		return pulls.ListStateOf(st).Asking
	}
	ui.Watch(func() bool { return asking() || readingIssues.Get() || crew.Get().asking }, func(on, _ bool) {
		if !on {
			refreshing.Set(false)
		}
	})
	ui.List(items.Get, func(it linkedItem) string { return strconv.Itoa(int(it.kind)) + it.key }, func(it linkedItem, _ ui.ListRow) {
		renderLinkedItem(s, it, showClosed)
	}).Key("mobile-linked-scroll").TrackScroll(s.screenScroll(st)).
		PullToRefresh(refreshing, func() { refreshLinked(st, c.Now(), refreshing, readingIssues, readCrew) }).
		Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(0, ScreenMargin, 36, ScreenMargin))
}

// refreshLinked reads all parts of the page again. readCrew reports whether its
// answer is still to come.
func refreshLinked(st *state.AppState, now time.Time, refreshing, readingIssues *ui.Signal[bool], readCrew func() bool) {
	readingCrew := readCrew()
	readingIssues.Set(true)
	readIssues(st, func() { readingIssues.Set(false) })
	pulls.Refresh(st, now)
	refreshing.Set(readingCrew || readingIssues.Peek() || pulls.ListStateOf(st).Asking)
}

func renderLinkedItem(s *Shell, it linkedItem, showClosed *ui.Signal[bool]) {
	row := func(spec GroupRowSpec, do func()) {
		cardRow(ui.Column(), it.first, it.last).Children(func() {
			if !it.first {
				theme.Divider().Style(style.Margin(0, 0, 0, ScreenMargin))
			}
			GroupRow("linked-"+it.key, spec).OnClick(func() {
				mygo.Haptics.Selection()
				do()
			})
		})
	}
	switch it.kind {
	case linkedHead:
		ui.Row().Style(style.Width(style.Fill), style.Padding(GroupGap, 0, 0, 0)).Children(func() {
			SectionLabel(theme.SectionLabelSpec{Title: it.title, Count: it.value})
		})
	case linkedPull:
		it.pull.first, it.pull.last = it.first, it.last
		renderPullRow(it.pull, func() { s.openPage(pullsPage, it.pull.id) })
	case linkedIssue:
		row(GroupRowSpec{Leading: func() { IconTile("circle.inset.filled", nil) }, Title: it.title, Subtitle: it.value, Chevron: true}, func() { s.openIssue(it.key) })
	case linkedClosed:
		row(GroupRowSpec{Title: it.title}, func() { showClosed.Set(!showClosed.Peek()) })
	case linkedNotice:
		top := float32(8)
		if it.first {
			top = 12
		}
		ui.Box().Style(style.Width(style.Fill), style.Padding(top, 0, 0, 0)).Children(func() { Notice(it.tone, it.title) })
	case linkedNone:
		var top float32
		if it.key == "crew" { // it comes after rows
			top = 8
		}
		Label(Meta, it.title, style.Color{}).Style(style.Width(style.Fill), style.Padding(top, 4, 0, 4))
	}
}

// openIssue shows an issue over the Issues tab.
func (s *Shell) openIssue(id string) {
	s.openTab(TabIssues)
	s.issues.open.Set(id)
}
