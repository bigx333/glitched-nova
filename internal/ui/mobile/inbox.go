package mobile

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
	"glitched-nova/internal/ui/threads"
)

const (
	bucketInbox   = "inbox"
	bucketWorking = "working"
	bucketSnoozed = "snoozed"
	bucketSettled = "settled"
)

func activeMobileBucket(s *Shell) string {
	switch s.ActivityBucket {
	case bucketWorking, bucketSnoozed, bucketSettled:
		return s.ActivityBucket
	default:
		return bucketInbox
	}
}

func renderInboxTab(st *state.AppState, s *Shell) {
	c := ui.Current()

	ui.Box().Key("mobile-inbox-wrap").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Column().Key("mobile-inbox-search-bar").
				Style(style.Width(style.Fill), style.Padding(8, ScreenMargin, 4, ScreenMargin), style.Gap(4), style.NoShrink(true)).
				Children(func() {
					ui.Row().Style(style.Width(style.Fill), style.Gap(4), style.Align(style.Center)).Children(func() {
						ui.Box().Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
							Field("mobile-inbox-search", s.searchQuerySig, FieldSpec{
								Leading: func() {
									theme.Icon("magnifyingglass", IconRow, style.Palette.TextMuted).Style(style.NoShrink(true))
								},
								Trailing: func() {
									ui.Show(func() bool {
										return strings.TrimSpace(s.searchQuerySig.Get()) != ""
									}, func() {
										Button("mobile-inbox-search-clear", ButtonSpec{
											Variant:     ButtonGhost,
											Compact:     true,
											Label:       "Clear",
											AccessLabel: "Clear search",
										}).OnClick(func() {
											s.SearchQuery = ""
											s.searchQuerySig.Set("")
											s.touch()
										})
									}, func() {
										ui.Box().Style(style.Width(10))
									})
								},
							}).
								Placeholder("Search threads…").
								Keyboard(ui.KeyboardDefault).
								ReturnKey(ui.ReturnSearch).
								Label("Search threads")
						})
						navIconButton("mobile-inbox-group-by", "Group threads by", func() {
							theme.Icon("slider.horizontal.3", IconNav, style.Palette.Text)
						}).OnClick(func() {
							mygo.Haptics.Selection()
							perHub(s, newGroupsUI).choosing.Set(true)
						})
					})

					// Activity filter buckets (Captains only while they need the user)
					ui.Dynamic(func() {
						_ = s.track()
						_ = s.searchQuerySig.Get()
						_ = st.Track(state.DomainThreads, state.DomainData)
						if strings.TrimSpace(s.SearchQuery) != "" {
							return // The results are of all of them.
						}
						bucket := activeMobileBucket(s)
						counts := countActivityBuckets(st, s.SearchQuery, c.Now())
						renderActivityBucketBar(s, bucket, counts)
					})
				})

			ui.Box().Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
				renderInboxList(st, s)
			})
		})

		// Floating "+" button in bottom-right opens New Thread composer.
		FloatingButton("New thread", strokeIcon(func(path *ui.Path, r ui.Rect) {
			cx, cy := r.X+r.W/2, r.Y+r.H/2
			path.MoveTo(cx-7, cy).LineTo(cx+7, cy)
			path.MoveTo(cx, cy-7).LineTo(cx, cy+7)
		})).
			Key("mobile-inbox-fab").
			Style(style.Position(style.Absolute), style.Right(16), style.Bottom(16)).
			OnClick(func() {
				mygo.Haptics.Selection()
				s.chooseNewThread(st)
			})
	})
}

// inboxItem is a row of the Inbox: a group's heading, a thread, its subagents,
// or what an empty list says.
type inboxItem struct {
	key    string
	bucket string
	id     string // of the thread
	// Of a heading.
	group, title, count string
	first, last         bool // thread of its group, or first heading
	// Of the line that counts the subagents of a thread, and of each of them.
	under          string // the thread
	depth          int
	open, needsYou bool
}

// inboxView is the open list of the Inbox.
type inboxView struct {
	items   []inboxItem
	threads map[string]protocol.Thread
}

func newInboxView(st *state.AppState, s *Shell, now time.Time) inboxView {
	_ = s.track()
	bucket, folds := activeMobileBucket(s), perHub(s, newGroupsUI).foldsFor(s.SearchQuery) // also if it finds nothing
	var groups []state.ThreadGroup
	of := func(state.ThreadGroup) string { return bucket }
	view := s.SearchQuery + "\n" + st.SidebarView()
	if strings.TrimSpace(s.SearchQuery) == "" {
		groups = tabGroups(st.ShowGroups("inbox", view, groupsOfTabs(st, now)), bucket)
	} else {
		groups = st.ShowGroups("inbox", view, foundGroups(st, s.SearchQuery, now))
		of = func(g state.ThreadGroup) string { return g.Key }
	}
	if len(groups) == 0 {
		return inboxView{items: []inboxItem{{key: "empty-" + bucket, bucket: bucket}}}
	}
	v := inboxView{threads: make(map[string]protocol.Thread)}
	subagents := st.SubagentsByParent()
	childrenOf := func(id string) []protocol.Thread { return subagents[id] }
	found := st.SubagentSearch(s.SearchQuery, "")
	for i, g := range groups {
		bucket := of(g)
		v.items = append(v.items, inboxItem{key: "group-" + g.Key, bucket: bucket, group: g.Key, title: g.Title, count: fmt.Sprint(len(g.Threads)), first: i == 0})
		if g.Key != needsYouGroup && folds[g.Key] {
			continue
		}
		for i, th := range g.Threads {
			v.threads[th.ID] = th
			v.items = append(v.items, inboxItem{key: "thread-" + th.ID, bucket: bucket, id: th.ID, first: i == 0})
			v.addSubagents(st, s, bucket, th, childrenOf, len(found(th)) > 0)
		}
		v.items[len(v.items)-1].last = true
	}
	return v
}

var inboxTabs = []string{bucketInbox, bucketWorking, bucketSnoozed, bucketSettled}

// groupsOfTabs are the groups of all tabs, so that a thread that changes its tab
// can stay in its place too. Their keys start with the tab.
func groupsOfTabs(st *state.AppState, now time.Time) (out []state.ThreadGroup) {
	for _, bucket := range inboxTabs {
		for _, g := range inboxGroups(st, bucket, filterBucketThreads(st, "", bucket, now)) {
			g.Key = bucket + "\n" + g.Key
			out = append(out, g)
		}
	}
	return out
}

// tabGroups are the groups of one tab, with their own keys.
func tabGroups(all []state.ThreadGroup, bucket string) (out []state.ThreadGroup) {
	for _, g := range all {
		if key, ok := strings.CutPrefix(g.Key, bucket+"\n"); ok {
			g.Key = key
			out = append(out, g)
		}
	}
	return out
}

// foundGroups are the threads that the query finds, whatever tab they are on, by
// tab.
func foundGroups(st *state.AppState, query string, now time.Time) (out []state.ThreadGroup) {
	for _, bucket := range inboxTabs {
		var found []protocol.Thread
		for _, part := range inboxGroups(st, bucket, filterBucketThreads(st, query, bucket, now)) {
			found = append(found, part.Threads...)
		}
		if len(found) > 0 {
			out = append(out, state.ThreadGroup{Key: bucket, Title: bucketDisplayTitle(bucket), Threads: found})
		}
	}
	return out
}

// touchRest ends the hold of a finger whose release nobody saw, as over a sheet
// that opened under it.
const touchRest = 10 * time.Second

// releaseRows lets the rows move again that a finger held.
func releaseRows(st *state.AppState) {
	if st.HoldRows(false) {
		st.Touch(state.DomainThreads)
	}
}

// renderInboxList draws the open list. Only the rows in view are made, and each
// follows its thread by itself.
func renderInboxList(st *state.AppState, s *Shell) {
	c := ui.Current()
	stop := func() {}
	ui.OnCleanup(func() {
		stop()
		st.HoldRows(false)
	})
	view := ui.NewMemoFunc(func() inboxView {
		_ = s.track()
		_ = s.searchQuerySig.Get()
		_ = st.Track(state.DomainThreads, state.DomainData, state.DomainSidebar)
		return newInboxView(st, s, c.Now())
	}, func(_, _ inboxView) bool { return false }) // A row shows more than its thread.
	items := ui.NewMemoFunc(func() []inboxItem { return view.Get().items }, slices.Equal)

	// By list too, or a switch would scroll to the group that both have.
	ui.List(items.Get, func(it inboxItem) string { return it.bucket + " " + it.key }, func(it inboxItem, row ui.ListRow) {
		// Else a screen reader stops at it too, and reads what a row covers.
		row.Element().Role(ui.RoleNone)
		switch {
		case it.under != "":
			cardRow(ui.Column(), false, it.last).Children(func() {
				if it.id == "" {
					renderSubagentsLine(s, it)
					return
				}
				ui.Dynamic(func() {
					if sub, ok := view.Get().threads[it.id]; ok {
						renderSubagentRow(st, s, sub, it.depth)
					}
				})
			})
		case it.id != "":
			cardRow(ui.Column(), it.first, it.last).Children(func() {
				ui.Dynamic(func() {
					if th, ok := view.Get().threads[it.id]; ok {
						renderThreadSwipeRow(st, s, theme.Current(), th, it.bucket, it.first)
					}
				})
			})
		case it.group != "":
			gap := GroupGap
			if it.first {
				gap = 12
			}
			ui.Column().Style(style.Width(style.Fill), style.Padding(gap, 0, 0, 0)).Children(func() {
				if it.group == needsYouGroup {
					SectionLabel(theme.SectionLabelSpec{Title: it.title, Count: it.count})
					return
				}
				ui.Dynamic(func() {
					_ = s.track()
					_ = s.searchQuerySig.Get()
					foldHeading(s, "inbox-sec-"+it.group+"-head", it.group, it.title, it.count, perHub(s, newGroupsUI).foldsFor(s.SearchQuery))
				})
			})
		default:
			ui.Column().Style(style.Width(style.Fill), style.Padding(12, 0, 0, 0)).Children(func() {
				ui.Dynamic(func() {
					_ = s.track()
					_ = s.searchQuerySig.Get()
					_ = st.Track(state.DomainThreads, state.DomainConnection)
					renderInboxEmpty(st, s, it.bucket)
				})
			})
		}
	}).EstimatedRowHeight(RowHeightTwoLine).
		// At the top, what comes first shows. Further down, the rows in view stay.
		KeepOffset(func() bool { return s.InboxScroll.Y() <= 0 }).
		Key("mobile-inbox-scroll").
		// The rows stay where they are under a finger.
		ObserveInput(func(ev ui.InputEvent) {
			if ev.Kind == ui.InputPointerDown {
				stop()
				st.HoldRows(true)
				stop = c.After(touchRest, func() { releaseRows(st) })
			}
		}).
		TrackScroll(s.InboxScroll).
		PullToRefresh(s.Refreshing, func() { refreshAll(st, s) }).
		Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(0, ScreenMargin, 96, ScreenMargin))
}

type activityBucketCounts struct {
	inbox, working, snoozed, settled int
}

func renderActivityBucketBar(s *Shell, active string, counts activityBucketCounts) {
	tabs := []struct {
		id    string
		label string
		count int
	}{
		{bucketInbox, "Inbox", counts.inbox},
		{bucketWorking, "Working", counts.working},
		{bucketSnoozed, "Snoozed", counts.snoozed},
		{bucketSettled, "Settled", counts.settled},
	}
	selected := 0
	segments := make([]Segment, len(tabs))
	for i, t := range tabs {
		if t.id == active {
			selected = i
		}
		segments[i] = Segment{Label: t.label, AccessLabel: "Filter " + t.label, Key: "mobile-bucket-" + t.id}
		if t.count > 0 {
			segments[i].Count = fmt.Sprint(t.count)
		}
	}
	Segmented("mobile-activity-buckets", selected, segments, func(i int) {
		s.ActivityBucket = tabs[i].id
		s.touch()
	})
}

func bucketDisplayTitle(bucket string) string {
	switch bucket {
	case bucketWorking:
		return "Working"
	case bucketSnoozed:
		return "Snoozed"
	case bucketSettled:
		return "Settled"
	default:
		return "Inbox"
	}
}

func renderInboxEmpty(st *state.AppState, s *Shell, bucket string) {
	spec := theme.EmptyStateSpec{
		Icon:  "checkmark",
		Title: "Inbox zero. Nothing needs you.",
		Body:  "Start a thread to run an agent on your hub.",
		Action: func() {
			Button("mobile-inbox-empty-cta", ButtonSpec{Variant: ButtonPrimary, Icon: "plus", Label: "Start a thread"}).
				OnClick(func() {
					mygo.Haptics.Selection()
					s.chooseNewThread(st)
				})
		},
	}
	if unknown := st.ThreadsUnknown(); unknown != "" {
		spec = theme.EmptyStateSpec{Icon: "tray.full", Title: unknown}
	} else if strings.TrimSpace(s.SearchQuery) != "" {
		spec = theme.EmptyStateSpec{Icon: "magnifyingglass", Title: "No matching threads.", Body: "Try another keyword or clear your search."}
	} else {
		switch bucket {
		case bucketWorking:
			spec = theme.EmptyStateSpec{Icon: "sparkles", Title: "No working threads.", Body: "Active agent runs will appear here."}
		case bucketSnoozed:
			spec = theme.EmptyStateSpec{Icon: "clock", Title: "No snoozed threads.", Body: "Snooze any thread to revisit it later today, tomorrow, or next week."}
		case bucketSettled:
			spec = theme.EmptyStateSpec{Icon: "checkmark", Title: "No settled threads.", Body: "Mark finished threads as settled to keep your inbox clear."}
		}
	}
	ui.Column().Key("mobile-inbox-empty").Style(style.Width(style.Fill)).Children(func() { EmptyState(spec) })
}

// swipePanelWidth is the width of one swipe action, as umobile.SwipeRow.
const swipePanelWidth float32 = 80

// swipePanel is one action behind a thread row.
type swipePanel struct {
	label string
	svg   *ui.SVG
	tone  theme.Tone
	onTap func()
}

// archiveSVG is the archive box, drawn in the stroke style of the Glitched
// icons so it renders the same on every platform.
var archiveSVG = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="4" width="18" height="5" rx="1.5"/><path d="M5 9v8a3 3 0 0 0 3 3h8a3 3 0 0 0 3-3V9"/><path d="M10 13h4"/></svg>`))

// renderThreadSwipeRow draws a thread row of a group's card, over the actions a
// finger swipes it aside to reveal: Settle (or Back to inbox) to the right,
// Snooze and Archive (or Archive) to the left.
func renderThreadSwipeRow(st *state.AppState, s *Shell, p theme.Palette, th protocol.Thread, bucket string, first bool) {
	threadID := th.ID
	title := threadDisplayTitle(th)
	if !first {
		// The hairline starts at the title, past the status column.
		theme.Divider().Style(style.Margin(0, 0, 0, ScreenMargin+IconRow+rowGap))
	}
	if st.IsCaptain(th) {
		// A Captain is not settled, snoozed or archived from here.
		renderThreadRow(st, s, p, th, title, true, nil)
		return
	}
	needsYou := threadNeedsYou(st, th)
	isSnoozedOrSettled := bucket == bucketSnoozed || bucket == bucketSettled

	reopen := func() {
		mygo.Haptics.Selection()
		reopenMobileThread(st, threadID)
	}
	settle := func() {
		mygo.Haptics.Success()
		settleMobileThread(st, threadID)
	}
	snooze := func() {
		mygo.Haptics.Selection()
		s.SnoozeTargetThreadID = threadID
		s.SnoozeSheetOpen = true
		s.snoozeSheetSig.Set(true)
		s.touch()
	}
	archive := swipePanel{"Archive", archiveSVG, theme.ToneDanger, func() {
		mygo.Haptics.Medium()
		archiveThread(st, threadID)
	}}
	leading := []swipePanel{{"Settle", theme.GlitchedSVG("check-circle"), theme.ToneSuccess, settle}}
	trailing := []swipePanel{{"Snooze", theme.GlitchedSVG("clock"), theme.ToneWarning, snooze}, archive}
	if isSnoozedOrSettled {
		leading = []swipePanel{{"Back to inbox", theme.GlitchedSVG("undo"), theme.ToneAccent, reopen}}
		trailing = []swipePanel{archive}
	}

	// The inline actions a row keeps: tests and screen readers find them.
	var actions []rowAction
	switch {
	case isSnoozedOrSettled:
		actions = []rowAction{{"reopen-btn-" + threadID, "undo", "Back to inbox " + title, reopen, false}}
	case bucket == bucketInbox:
		actions = []rowAction{
			{"snooze-btn-" + threadID, "clock", "Snooze " + title, snooze, false},
			{"settle-btn-" + threadID, "check-circle", "Settle " + title, settle, false},
		}
	}

	offset := s.swipeOffsetSig(threadID)
	box := ui.Box().Key("swipe-"+threadID).Style(style.Columns(style.Repeat(1, style.Fr(1))), style.Overflow(style.Clip), style.Width(style.Fill))
	box.Children(func() {
		panels := func(list []swipePanel, end bool) {
			justify := style.Start
			if end {
				justify = style.End
			}
			row := ui.Row().Style(style.ColumnStart(1), style.RowStart(1), style.AlignSelf(style.Stretch), style.Align(style.Stretch), style.JustifySelf(justify))
			row.Children(func() {
				for i, a := range list {
					act := a
					toneKind := act.tone
					ui.Column().Key(i).
						Style(
							style.Width(swipePanelWidth),
							style.Align(style.Center),
							style.Justify(style.Center),
							style.Gap(4),
							style.Background(func() style.Color {
								cur := theme.Current()
								return theme.Over(cur.Tone(toneKind).Solid.Alpha(0.22), cur.Card)
							}),
						).
						Role(ui.RoleButton).
						Label(act.label).
						OnClick(func() {
							offset.Set(ui.Point{})
							act.onTap()
						}).
						Children(func() {
							t := p.Tone(act.tone)
							icon("", act.svg, IconRow, t.Ink)
							Label(MetaStrong, act.label, t.Ink).Style(style.TextAlign(style.Center), style.MaxLines(2))
						})
				}
			})
		}
		panels(leading, false)
		panels(trailing, true)

		lead := float32(len(leading)) * swipePanelWidth
		trail := float32(len(trailing)) * swipePanelWidth
		ui.Box().
			Style(
				style.ColumnStart(1),
				style.RowStart(1),
				style.Background(func() style.Color { return theme.Current().Card }),
			).
			Draggable(offset, ui.DraggableOptions{
				Axis:   style.Horizontal,
				Bounds: &ui.Rect{X: -trail, W: trail + lead},
				Snap:   ui.Nearest(ui.Point{}, ui.Point{X: -trail}, ui.Point{X: lead}),
			}).
			Children(func() {
				renderThreadRow(st, s, p, th, title, needsYou, actions)
			})
	})
}

// rowAction is an inline action of a thread row: a ghost icon button.
type rowAction struct {
	key, icon, label string
	onTap            func()
	busy             bool // it is being done
}

// renderThreadRow draws a thread row: the status column, the title on up to
// two lines with the time on its first line, and the meta line or the amber
// reason. actions, when set, sits at the trailing end of the last line, below
// the title and the time, so no hit area covers them. Next to actions or a diff
// the meta text has a line of its own, else a narrow phone shows little of it.
// A tap opens the thread, and holding the row its menu.
func renderThreadRow(st *state.AppState, s *Shell, p theme.Palette, th protocol.Thread, title string, needsYou bool, actions []rowAction) {
	onScreen := func() bool {
		_ = s.track()
		_ = st.Track(state.DomainThreads)
		return s.listBeside() && s.currentChatThreadID(st) == th.ID
	}
	threadRow(st, p, th, title, needsYou, actions, rowParts{}).OnClick(func() {
		mygo.Haptics.Selection()
		if s.listBeside() {
			s.openBeside(st, th.ID)
		} else {
			s.openThread(st, th.ID)
		}
	}).OnLongPress(func() { s.openThreadMenu(st, th.ID) }).
		AccessSelected(onScreen).
		Style(style.Dynamic(func() style.Attr {
			if onScreen() {
				return style.Background(theme.Current().Active)
			}
			return style.Of()
		}))
}

// rowParts is what some lists add to a thread's row.
type rowParts struct {
	lead    func() // takes the place of the status
	details string // a line under the title
	tags    []protocol.Tag
}

// threadRow is renderThreadRow without what a tap does.
func threadRow(st *state.AppState, p theme.Palette, th protocol.Thread, title string, needsYou bool, actions []rowAction, parts rowParts) ui.Element {
	c := ui.Current()
	meta, metaCol := threadMetaLine(st, th, c.Now()), theme.Roles.TextMuted
	if needsYou {
		meta, metaCol = st.AttentionLabel(th), theme.ToneInk(theme.ToneWarning)
	} else if th.Status == protocol.ThreadStatusBackground {
		meta, metaCol = state.BackgroundLabel, theme.ToneInk(theme.ToneInfo)
	} else if threadStatus(st, th) == StatusFailed && st.PendingLaunch(th.ID) == nil && !state.Snoozed(th, c.Now()) {
		// A snoozed thread says until when.
		meta, metaCol = errorLine(st, th), theme.Roles.DangerInk
	}
	titleCol := theme.Roles.TextSecondary
	if needsYou || th.UnreadCount > 0 {
		titleCol = theme.Roles.Text
	}
	label := title
	if meta != "" {
		label += ", " + meta
	}
	place := st.HostPlace(th.HostID)
	label += ", " + place.Description() + diffWords(diffOf(th))
	if th.Pinned {
		label += ", Pinned"
	}
	if parts.details != "" {
		label += ", " + parts.details
	}
	if len(parts.tags) > 0 {
		label += ", tagged " + strings.Join(threads.TagNames(parts.tags), ", ")
	}
	row := ui.Column().Key("row-"+th.ID).
		Style(style.Width(style.Fill), style.MinHeight(RowHeightTwoLine), style.Padding(12, ScreenMargin, 12, ScreenMargin), style.Gap(2), style.Justify(style.Center)).
		Role(ui.RoleButton).
		Label(label)
	PressFill(row, p).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Gap(rowGap), style.Align(style.Start)).Children(func() {
			// The glyph centers on the title's first line.
			if parts.lead != nil {
				parts.lead()
			} else {
				StatusGlyph(threadStatus(st, th)).Style(style.Margin(1, 0, 0, 0))
			}
			Label(RowTitle, title, titleCol).Style(style.MaxLines(2), style.Grow(1), style.Basis(0), style.MinWidth(0))
			if ago := shortAgo(c.Now(), threadActivityTime(th)); ago != "" {
				theme.Tabular(theme.Readout.Apply(ui.Text(thread.FollowTime(func() time.Time { return threadActivityTime(th) }, shortAgo)))).Style(style.TextColor(p.TextMuted), style.SingleLine(true), style.NoShrink(true), style.Margin(2, 0, 0, 0))
			}
		})
		renderRowDetails(parts)
		metaAttrs := []style.Attr{
			style.MinHeight(18),
			style.Padding(0, 0, 0, IconRow+rowGap),
			style.Align(style.Center),
			style.Justify(style.End),
		}
		if len(actions) > 0 {
			// The ghost icons carry their own padding: their hit areas
			// reach 4 from the trailing edge and down to the row's bottom.
			metaAttrs = append(metaAttrs, style.Margin(0, 4-ScreenMargin, -12, 0))
		}
		add, del := diffOf(th)
		ownLine := meta != "" && (len(actions) > 0 || add+del > 0)
		if ownLine {
			ui.Row().Style(style.Width(style.Fill), style.Padding(0, 0, 0, IconRow+rowGap), style.Align(style.Center)).Children(func() {
				pinMark(th.Pinned)
				Label(Meta, meta, metaCol).Style(style.SingleLine(true), style.Grow(1), style.Basis(0), style.MinWidth(0))
			})
			if len(actions) > 0 {
				metaAttrs = append(metaAttrs, style.Margin(-8, 4-ScreenMargin, -12, 0))
			}
			meta = ""
		}
		metaLine := ui.Row().Style(metaAttrs...)
		metaLine.Children(func() {
			pinMark(th.Pinned && !ownLine)
			metaWithPlace(meta, metaCol, place)
			diffMark(add, del)
			for _, a := range actions {
				Button(a.key, ButtonSpec{Variant: ButtonGhost, Compact: true, SVG: theme.GlitchedSVG(a.icon), AccessLabel: a.label, Loading: a.busy, Disabled: a.busy}).OnClick(a.onTap)
			}
		})
	})
	return row
}

func renderSnoozeSheet(st *state.AppState, s *Shell) {
	c := ui.Current()
	Sheet(s, s.snoozeSheetSig, SheetSpec{
		Detents: []float32{0.52},
		Title:   "Snooze thread",
	}, func() {
		ui.ScrollView().Key("mobile-snooze-scroll").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Dynamic(func() {
				_ = s.track()
				_ = st.Track(state.DomainThreads)
				tid := s.SnoozeTargetThreadID
				var th *protocol.Thread
				if tid != "" {
					if found, ok := st.FindThread(tid); ok {
						th = found
					}
				}
				// The thread may be gone or a Captain by the time of the tap.
				menuHasSnooze := func() bool {
					_, ok := s.threadMenuEntry(st, tid, threadMenuRow{key: "snooze", title: "Snooze"})
					return ok
				}
				now := c.Now()
				presets := []struct {
					key, title, icon string
					at               time.Time
					format           string
				}{
					{"snooze-later", "Later today", "clock", computeMobileSnoozeUntil(now, "later"), "3:04 PM"},
					{"snooze-tomorrow", "Tomorrow", "sun.max", computeMobileSnoozeUntil(now, "tomorrow"), "Mon, 3:04 PM"},
					{"snooze-nextweek", "Next week", "calendar", computeMobileSnoozeUntil(now, "next_week"), "Mon Jan 2, 3:04 PM"},
				}
				ui.Column().Style(style.Width(style.Fill), style.Padding(0, ScreenMargin, ScreenMargin, ScreenMargin), style.Gap(GroupGap)).Children(func() {
					if th != nil {
						if subtitle := threadDisplayTitle(*th); subtitle != "" {
							Label(Body, subtitle, theme.Roles.TextSecondary)
						}
					}
					Group(func() {
						for _, pr := range presets {
							preset := pr
							when := preset.at.Format(preset.format)
							GroupRow(preset.key, GroupRowSpec{Leading: func() { theme.Icon(preset.icon, 18, theme.Roles.AccentInk) }, Title: preset.title, Value: when, AccessLabel: preset.title + ", " + when}).
								OnClick(func() {
									mygo.Haptics.Selection()
									if menuHasSnooze() {
										snoozeMobileThread(st, tid, preset.at, preset.title+" · "+when)
									}
									s.SnoozeSheetOpen = false
									s.snoozeSheetSig.Set(false)
									s.touch()
								})
						}
					})
					Group(func() {
						if th != nil && (state.Snoozed(*th, now) || th.Disposition == protocol.DispositionSettled || th.Settled) {
							GroupRow("snooze-back-inbox", GroupRowSpec{
								Leading:  func() { IconTile("", theme.GlitchedSVG("undo")) },
								Title:    "Back to inbox",
								Subtitle: "Return this thread to your inbox now",
							}).OnClick(func() {
								mygo.Haptics.Selection()
								if menuHasSnooze() {
									reopenMobileThread(st, tid)
								}
								s.SnoozeSheetOpen = false
								s.snoozeSheetSig.Set(false)
								s.touch()
							})
							return
						}
						GroupRow("snooze-settle", GroupRowSpec{
							Leading:  func() { IconTile("", theme.GlitchedSVG("check-circle")) },
							Title:    "Settle",
							Subtitle: "Mark done and move out of your inbox",
						}).OnClick(func() {
							mygo.Haptics.Success()
							if menuHasSnooze() {
								settleMobileThread(st, tid)
							}
							s.SnoozeSheetOpen = false
							s.snoozeSheetSig.Set(false)
							s.touch()
						})
					})
				})
			})
		})
	})
}

func computeMobileSnoozeUntil(now time.Time, preset string) time.Time {
	switch preset {
	case "tomorrow":
		t := now.AddDate(0, 0, 1)
		return time.Date(t.Year(), t.Month(), t.Day(), 9, 0, 0, 0, now.Location())
	case "next_week":
		daysUntilMon := (8 - int(now.Weekday())) % 7
		if daysUntilMon == 0 {
			daysUntilMon = 7
		}
		t := now.AddDate(0, 0, daysUntilMon)
		return time.Date(t.Year(), t.Month(), t.Day(), 9, 0, 0, 0, now.Location())
	default: // "later"
		return now.Add(3 * time.Hour)
	}
}

func snoozeMobileThread(st *state.AppState, threadID string, until time.Time, label string) {
	u := until.UTC()
	st.PushToast(state.ToastInfo, "Snoozed", label)
	setDisposition(st, threadID, "Snooze failed", protocol.DispositionSnoozed, &u)
}

func settleMobileThread(st *state.AppState, threadID string) {
	st.PushToast(state.ToastSuccess, "Settled. Provisionally.", "")
	setDisposition(st, threadID, "Settle failed", protocol.DispositionSettled, nil)
}

func reopenMobileThread(st *state.AppState, threadID string) {
	st.PushToast(state.ToastInfo, "Back in inbox", "")
	setDisposition(st, threadID, "Move to inbox failed", protocol.DispositionOpen, nil)
}

// setDisposition moves a thread to another list, and back if the hub refuses.
func setDisposition(st *state.AppState, threadID, failed string, to protocol.ThreadDisposition, until *time.Time) {
	st.TryThreadChange(phoneRunCall(st), threadID, failed, func(th *protocol.Thread) {
		th.Disposition, th.Settled, th.SnoozedUntil = to, to == protocol.DispositionSettled, until
	}, func(cur *protocol.Thread, tried, was protocol.Thread) {
		state.Back(&cur.Disposition, tried.Disposition, was.Disposition)
		state.Back(&cur.Settled, tried.Settled, was.Settled)
		state.Back(&cur.SnoozedUntil, tried.SnoozedUntil, was.SnoozedUntil)
	}, func(ctx context.Context, hub state.Backend) error {
		_, err := hub.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: threadID, Disposition: &to, SnoozedUntil: until, ClearSnooze: until == nil})
		return err
	})
}

func archiveThread(st *state.AppState, threadID string) {
	st.ArchiveThread(phoneRunCall(st), threadID)
}

func classifyMobileThreadBucket(st *state.AppState, th protocol.Thread, now time.Time) (string, bool) {
	if th.Archived || th.ArchivedAt != nil {
		return "", false
	}
	if st.CaptainStandsFor(th.ID) {
		return bucketWorking, true
	}
	// Of the Captains, inboxThreads has only those that need the user.
	if st.IsCaptain(th) || threadNeedsYou(st, th) {
		return bucketInbox, true
	}
	if threadRunning(th) {
		return bucketWorking, true
	}
	if state.Snoozed(th, now) {
		return bucketSnoozed, true
	}
	if th.Disposition == protocol.DispositionSettled || th.Settled {
		return bucketSettled, true
	}
	return bucketInbox, true
}

func countActivityBuckets(st *state.AppState, query string, now time.Time) activityBucketCounts {
	var counts activityBucketCounts
	if st == nil {
		return counts
	}
	found := threadFinder(st, query)
	for _, th := range inboxThreads(st) {
		if !found(th) {
			continue
		}
		b, ok := classifyMobileThreadBucket(st, th, now)
		if !ok {
			continue
		}
		switch b {
		case bucketInbox:
			counts.inbox++
		case bucketWorking:
			counts.working++
		case bucketSnoozed:
			counts.snoozed++
		case bucketSettled:
			counts.settled++
		}
	}
	return counts
}

func filterBucketThreads(st *state.AppState, query, bucket string, now time.Time) []protocol.Thread {
	if st == nil {
		return nil
	}
	found := threadFinder(st, query)
	var out []protocol.Thread
	for _, th := range inboxThreads(st) {
		if !found(th) {
			continue
		}
		b, ok := classifyMobileThreadBucket(st, th, now)
		if !ok || b != bucket {
			continue
		}
		out = append(out, th)
	}
	return state.ApplySidebarThreadOrder(out, st.Preferences.SidebarThreadOrder)
}

// threadFinder returns what says whether the query finds a thread, by itself or
// by one of its subagents.
func threadFinder(st *state.AppState, query string) func(protocol.Thread) bool {
	q, subagents := strings.ToLower(strings.TrimSpace(query)), st.SubagentSearch(query, "")
	return func(th protocol.Thread) bool {
		return q == "" || threadMatchesQuery(st, th, q) || len(subagents(th)) > 0
	}
}

func threadMatchesQuery(st *state.AppState, th protocol.Thread, q string) bool {
	if strings.Contains(strings.ToLower(th.Title), q) ||
		strings.Contains(strings.ToLower(th.Code), q) ||
		strings.Contains(strings.ToLower(th.Branch), q) ||
		strings.Contains(strings.ToLower(st.HostDisplayName(th.HostID)), q) ||
		strings.Contains(strings.ToLower(st.HostPlace(th.HostID).NamedLabel()), q) {
		return true
	}
	if projName := projectNameByID(st, th.ProjectID); projName != "" && strings.Contains(strings.ToLower(projName), q) {
		return true
	}
	return false
}

// threadMetaLine is the meta line of a thread row: the launch step while a
// thread sets up, else, when it is snoozed, until when, then its project and
// branch. Where the thread runs follows it (metaWithPlace).
func threadMetaLine(st *state.AppState, th protocol.Thread, now time.Time) string {
	if pl := st.PendingLaunch(th.ID); pl != nil && !pl.Failed {
		if stepLbl := st.ActivePendingStepLabel(th.ID); stepLbl != "" {
			return stepLbl
		}
	}
	var parts []string
	// The wake time leads so that only the project ellipsizes.
	if state.Snoozed(th, now) && th.SnoozedUntil != nil {
		parts = append(parts, "Until "+th.SnoozedUntil.Local().Format("Mon 3:04 PM"))
	}
	if work := projectAndBranch(st, th); work != "" {
		parts = append(parts, work)
	}
	return strings.Join(parts, " · ")
}

func projectAndBranch(st *state.AppState, th protocol.Thread) string {
	return strings.Trim(projectNameByID(st, th.ProjectID)+" · "+th.Branch, " ·")
}

// threadActivityTime is when a thread was last active, as the lists sort them.
func threadActivityTime(th protocol.Thread) time.Time {
	if th.LastMessageAt != nil {
		return *th.LastMessageAt
	}
	return th.UpdatedAt
}

// shortAgo is relativeTime without "ago", for the time column of a row.
func shortAgo(now, ts time.Time) string {
	ago := relativeTime(now, ts)
	if ago == "just now" {
		return "now"
	}
	return strings.TrimSuffix(ago, " ago")
}

func threadNeedsYou(st *state.AppState, th protocol.Thread) bool {
	return st.NeedsYou(th)
}

func threadRunning(th protocol.Thread) bool {
	return th.AtWork()
}

// threadStatus is what the leading glyph of a thread row shows.
func threadStatus(st *state.AppState, th protocol.Thread) Status {
	switch {
	case threadNeedsYou(st, th):
		return StatusNeedsYou
	case th.Status == protocol.ThreadStatusBackground:
		return StatusBackground
	case threadRunning(th):
		return StatusRunning
	case th.Status == protocol.ThreadStatusError:
		return StatusFailed
	case th.UnreadCount > 0:
		return StatusUnread
	case th.Disposition == protocol.DispositionSettled || th.Settled:
		return StatusSettled
	}
	return StatusIdle
}

func threadStatusColor(st *state.AppState, p theme.Palette, th protocol.Thread) (style.Color, bool) {
	if threadNeedsYou(st, th) {
		return p.Amber, true
	}
	if threadRunning(th) {
		return p.Accent, true
	}
	if th.Status == protocol.ThreadStatusError {
		return p.Red, false
	}
	return p.BorderStrong, false
}

// projectLabelByID is projectNameByID with what tells it from others of its name.
func projectLabelByID(st *state.AppState, projectID string) string {
	pr, ok := st.KnownProject(projectID)
	if !ok {
		return ""
	}
	return st.ProjectLabel(pr)
}

func projectNameByID(st *state.AppState, projectID string) string {
	if st == nil || projectID == "" {
		return ""
	}
	pr, _ := st.KnownProject(projectID)
	return nonEmpty(strings.TrimSpace(pr.Name), pr.RootPath)
}
