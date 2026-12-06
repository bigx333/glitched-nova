package mobile

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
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

func renderInboxTab(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette) {
	now := c.Now()
	bucket := activeMobileBucket(s)
	counts := countActivityBuckets(st, s.SearchQuery, now)

	ui.Box(c.Key("mobile-inbox-wrap")).Fill().Children(func() {
		ui.Column(c).Fill().Children(func() {
			ui.Column(c.Key("mobile-inbox-search-bar")).
				FillWidth().
				Padding(8, ScreenMargin, 4, ScreenMargin).
				Gap(4).
				Shrink(0).
				Children(func() {
					Field(c, "mobile-inbox-search", &s.SearchQuery, FieldSpec{
						Leading: func() { theme.Icon(c, "magnifyingglass", IconRow, p.TextMuted).Shrink(0) },
						Trailing: func() {
							if strings.TrimSpace(s.SearchQuery) == "" {
								ui.Box(c).Width(10)
								return
							}
							Button(c, "mobile-inbox-search-clear", ButtonSpec{
								Variant:     ButtonGhost,
								Compact:     true,
								Label:       "Clear",
								AccessLabel: "Clear search",
							}).OnClick(func() { s.SearchQuery = "" })
						},
					}).
						Placeholder("Search threads…").
						Keyboard(ui.KeyboardDefault).
						ReturnKey(ui.ReturnSearch).
						Label("Search threads")

					// Activity filter buckets (normal threads only; Captains stay untouched on Agents tab)
					renderActivityBucketBar(c, s, bucket, counts)
				})

			// Scrollable threads list with pull-to-refresh.
			list := ui.Scroll(c.Key("mobile-inbox-scroll")).
				TrackScroll(&s.InboxScroll).
				Grow(1).
				Basis(0).
				FillWidth()
			if list.PullToRefresh(&s.Refresh) {
				refreshAll(st, s)
			}

			items := filterBucketThreads(st, s.SearchQuery, bucket, now)

			list.Children(func() {
				ui.Column(c).
					FillWidth().
					Padding(12, ScreenMargin, 96, ScreenMargin).
					Gap(GroupGap).
					Children(func() {
						if len(items) == 0 {
							renderInboxEmpty(c, st, s, bucket)
							return
						}

						section := func(key, title string, threads []protocol.Thread) {
							ui.Column(c.Key(key)).FillWidth().Shrink(0).Children(func() {
								SectionLabel(c, theme.SectionLabelSpec{Title: title, Count: fmt.Sprint(len(threads))})
								Group(c, func() {
									for _, th := range threads {
										renderThreadSwipeRow(c, st, s, p, th, bucket)
									}
								})
							})
						}

						if bucket == bucketInbox {
							var needsInput, ready []protocol.Thread
							for _, th := range items {
								if threadNeedsYou(st, th) {
									needsInput = append(needsInput, th)
								} else {
									ready = append(ready, th)
								}
							}
							if len(needsInput) > 0 {
								section("inbox-sec-active", "Needs your input", needsInput)
							}
							if len(ready) > 0 {
								title := "Inbox"
								if len(needsInput) > 0 {
									title = "Ready"
								}
								section("inbox-sec-recent", title, ready)
							}
							return
						}
						section("inbox-sec-"+bucket, bucketDisplayTitle(bucket), items)
					})
			})
		})

		// Floating "+" button in bottom-right opens New Thread composer.
		fab := FloatingButton(c.Key("mobile-inbox-fab"), "New thread", strokeIcon(func(path *ui.Path, r ui.Rect) {
			cx, cy := r.X+r.W/2, r.Y+r.H/2
			path.MoveTo(cx-7, cy).LineTo(cx+7, cy)
			path.MoveTo(cx, cy-7).LineTo(cx, cy+7)
		}))
		fab.Absolute().Right(16).Bottom(16).OnClick(func() {
			mygo.Haptics.Selection()
			s.startNewThread(st)
		})
	})
}

type activityBucketCounts struct {
	inbox, working, snoozed, settled int
}

func renderActivityBucketBar(c *ui.Context, s *Shell, active string, counts activityBucketCounts) {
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
	Segmented(c, "mobile-activity-buckets", selected, segments, func(i int) {
		s.ActivityBucket = tabs[i].id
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

func renderInboxEmpty(c *ui.Context, st *state.AppState, s *Shell, bucket string) {
	spec := theme.EmptyStateSpec{
		Icon:  "checkmark",
		Title: "Inbox zero. Nothing needs you.",
		Body:  "Start a thread to run an agent on your hub.",
		Action: func() {
			Button(c, "mobile-inbox-empty-cta", ButtonSpec{Variant: ButtonPrimary, Icon: "plus", Label: "Start a thread"}).
				OnClick(func() {
					mygo.Haptics.Selection()
					s.startNewThread(st)
				})
		},
	}
	if strings.TrimSpace(s.SearchQuery) != "" {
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
	ui.Column(c.Key("mobile-inbox-empty")).FillWidth().Children(func() { EmptyState(c, spec) })
}

// swipeOffset keys a thread row's swipe offset on the root, so an open row
// stays open while the list rebuilds.
type swipeOffset struct{ threadID string }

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

// renderThreadSwipeRow draws a thread row in a Group, over the actions a
// finger swipes it aside to reveal: Settle (or Back to inbox) to the right,
// Snooze and Archive (or Archive) to the left.
func renderThreadSwipeRow(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette, th protocol.Thread, bucket string) {
	threadID := th.ID
	title := threadDisplayTitle(th)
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
		actions = []rowAction{{"reopen-btn-" + threadID, "undo", "Back to inbox " + title, reopen}}
	case bucket == bucketInbox:
		actions = []rowAction{
			{"snooze-btn-" + threadID, "clock", "Snooze " + title, snooze},
			{"settle-btn-" + threadID, "check-circle", "Settle " + title, settle},
		}
	}

	// The hairline starts at the title, past the status column.
	RowSeparator(c, ScreenMargin+IconRow+rowGap)
	offset := ui.Local(c.Root(), swipeOffset{threadID}, func() ui.Point { return ui.Point{} })
	box := ui.Grid(c.Key("swipe-" + threadID)).Columns(1).Clip().FillWidth()
	box.Children(func() {
		panels := func(list []swipePanel, end bool) {
			row := ui.Row(c).ColumnStart(1).RowStart(1).AlignSelf(ui.Stretch).AlignItems(ui.Stretch)
			if end {
				row.JustifySelf(ui.End)
			} else {
				row.JustifySelf(ui.Start)
			}
			row.Children(func() {
				for i, a := range list {
					t := p.Tone(a.tone)
					ui.Column(c.Key(i)).
						Width(swipePanelWidth).
						Center().
						Gap(4).
						Background(theme.Over(t.Solid.Alpha(0.22), p.Card)).
						Role(ui.RoleButton).
						Label(a.label).
						OnClick(func() {
							*offset = ui.Point{}
							a.onTap()
						}).
						Children(func() {
							icon(c, "", a.svg, IconRow, t.Ink)
							Label(c, MetaStrong, a.label, t.Ink).TextAlign(ui.Center).MaxLines(2)
						})
				}
			})
		}
		panels(leading, false)
		panels(trailing, true)

		lead := float32(len(leading)) * swipePanelWidth
		trail := float32(len(trailing)) * swipePanelWidth
		ui.Box(c).ColumnStart(1).RowStart(1).Background(p.Card).Draggable(offset, ui.DraggableOptions{
			Axis:   ui.Horizontal,
			Bounds: &ui.Rect{X: -trail, W: trail + lead},
			Snap:   ui.Nearest(ui.Point{}, ui.Point{X: -trail}, ui.Point{X: lead}),
		}).Children(func() {
			renderThreadRow(c, st, s, p, th, title, needsYou, actions)
		})
	})
}

// rowAction is an inline action of a thread row: a ghost icon button.
type rowAction struct {
	key, icon, label string
	onTap            func()
}

// renderThreadRow draws a thread row: the status column, the title on up to
// two lines with the time on its first line, and the meta line or the amber
// reason. actions, when set, sits at the trailing end of the meta line, so
// the title keeps the full width.
func renderThreadRow(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette, th protocol.Thread, title string, needsYou bool, actions []rowAction) {
	threadID := th.ID
	meta, metaCol := threadMetaLine(st, th), p.TextMuted
	if needsYou {
		meta, metaCol = st.AttentionLabel(th), p.WarningInk
	}
	titleCol := p.TextSecondary
	if needsYou || th.UnreadCount > 0 {
		titleCol = p.Text
	}
	label := title
	if meta != "" {
		label += ", " + meta
	}
	const actionsInset = 4 // the ghost icons carry their own padding
	metaEnd := float32(0)
	if len(actions) > 0 {
		metaEnd = float32(len(actions))*HitMin + actionsInset - ScreenMargin
	}
	row := ui.Column(c.Key("row-"+threadID)).
		FillWidth().
		MinHeight(RowHeightTwoLine).
		Padding(12, ScreenMargin, 12, ScreenMargin).
		Gap(2).
		Justify(ui.Center).
		Role(ui.RoleButton).
		Label(label)
	PressFill(row, p).Children(func() {
		ui.Row(c).FillWidth().Gap(rowGap).AlignItems(ui.Start).Children(func() {
			// The glyph centers on the title's first line.
			StatusGlyph(c, threadStatus(st, th)).Margin(1, 0, 0, 0)
			Label(c, RowTitle, title, titleCol).MaxLines(2).Grow(1).Basis(0).MinWidth(0)
			if ago := shortAgo(c.Now(), threadActivityTime(th)); ago != "" {
				theme.Tabular(Label(c, Meta, ago, p.TextFaint)).SingleLine().Shrink(0).Margin(2, 0, 0, 0)
			}
		})
		ui.Row(c).FillWidth().MinHeight(18).Padding(0, metaEnd, 0, IconRow+rowGap).Children(func() {
			if meta != "" {
				Label(c, Meta, meta, metaCol).SingleLine().MinWidth(0)
			}
		})
		if len(actions) > 0 {
			// Centered on the meta line: its center is 21 above the bottom.
			ui.Row(c).Absolute().Right(actionsInset).Bottom(0).AlignItems(ui.Center).Children(func() {
				for _, a := range actions {
					Button(c, a.key, ButtonSpec{Variant: ButtonGhost, Compact: true, SVG: theme.GlitchedSVG(a.icon), AccessLabel: a.label}).OnClick(a.onTap)
				}
			})
		}
	})
	if row.Clicked() {
		mygo.Haptics.Selection()
		s.openThread(st, threadID)
	}
}

func renderSnoozeSheet(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette) {
	tid := s.SnoozeTargetThreadID
	var th *protocol.Thread
	if tid != "" {
		if found, ok := st.FindThread(tid); ok {
			th = found
		}
	}
	subtitle := ""
	if th != nil {
		subtitle = threadDisplayTitle(*th)
	}
	Sheet(c, &s.SnoozeSheetOpen, SheetSpec{
		Detents:  []float32{0.52},
		Title:    "Snooze thread",
		Subtitle: subtitle,
	}, func() {
		now := c.Now()
		presets := []struct {
			key, title, toast string
			at                time.Time
			format            string
		}{
			{"snooze-later", "☕ Later today", "Later today", computeMobileSnoozeUntil(now, "later"), "3:04 PM"},
			{"snooze-tomorrow", "🌙 Tomorrow", "Tomorrow", computeMobileSnoozeUntil(now, "tomorrow"), "Mon, 3:04 PM"},
			{"snooze-nextweek", "🏝 Next week", "Next week", computeMobileSnoozeUntil(now, "next_week"), "Mon Jan 2, 3:04 PM"},
		}
		ui.Column(c).FillWidth().Padding(0, ScreenMargin, ScreenMargin, ScreenMargin).Gap(GroupGap).Children(func() {
			Group(c, func() {
				for _, pr := range presets {
					when := pr.at.Format(pr.format)
					GroupRow(c, pr.key, GroupRowSpec{Title: pr.title, Value: when, AccessLabel: pr.title + ", " + when}).
						OnClick(func() {
							mygo.Haptics.Selection()
							snoozeMobileThread(st, tid, pr.at, pr.toast)
							s.SnoozeSheetOpen = false
						})
				}
			})
			Group(c, func() {
				if th != nil && (th.Disposition == protocol.DispositionSnoozed || th.Disposition == protocol.DispositionSettled || th.Settled) {
					GroupRow(c, "snooze-back-inbox", GroupRowSpec{
						Leading:  func() { IconTile(c, "", theme.GlitchedSVG("undo")) },
						Title:    "Back to inbox",
						Subtitle: "Return this thread to your inbox now",
					}).OnClick(func() {
						mygo.Haptics.Selection()
						reopenMobileThread(st, tid)
						s.SnoozeSheetOpen = false
					})
					return
				}
				GroupRow(c, "snooze-settle", GroupRowSpec{
					Leading:  func() { IconTile(c, "", theme.GlitchedSVG("check-circle")) },
					Title:    "Settle",
					Subtitle: "Mark done and move out of your inbox",
				}).OnClick(func() {
					mygo.Haptics.Success()
					settleMobileThread(st, tid)
					s.SnoozeSheetOpen = false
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
	if st == nil || threadID == "" {
		return
	}
	u := until.UTC()
	snoozed := protocol.DispositionSnoozed
	if th, ok := st.FindThread(threadID); ok {
		th.Disposition = snoozed
		th.Settled = false
		th.SnoozedUntil = &u
	}
	runBackend(st, func(ctx context.Context) error {
		_, err := st.Backend.UpdateThread(ctx, protocol.ThreadUpdateParams{
			ID:           threadID,
			Disposition:  &snoozed,
			SnoozedUntil: &u,
		})
		return err
	}, func(err error) {
		if err != nil {
			st.PushToast(state.ToastError, "Snooze failed", err.Error())
		}
	})
	st.PushToast(state.ToastInfo, "Snoozed", label)
}

func settleMobileThread(st *state.AppState, threadID string) {
	if st == nil || threadID == "" {
		return
	}
	settled := protocol.DispositionSettled
	if th, ok := st.FindThread(threadID); ok {
		th.Disposition = settled
		th.Settled = true
		th.SnoozedUntil = nil
	}
	runBackend(st, func(ctx context.Context) error {
		_, err := st.Backend.UpdateThread(ctx, protocol.ThreadUpdateParams{
			ID:          threadID,
			Disposition: &settled,
			ClearSnooze: true,
		})
		return err
	}, func(err error) {
		if err != nil {
			st.PushToast(state.ToastError, "Settle failed", err.Error())
		}
	})
	st.PushToast(state.ToastSuccess, "Settled. Phew.", "")
}

func reopenMobileThread(st *state.AppState, threadID string) {
	if st == nil || threadID == "" {
		return
	}
	open := protocol.DispositionOpen
	if th, ok := st.FindThread(threadID); ok {
		th.Disposition = open
		th.Settled = false
		th.SnoozedUntil = nil
	}
	runBackend(st, func(ctx context.Context) error {
		_, err := st.Backend.UpdateThread(ctx, protocol.ThreadUpdateParams{
			ID:          threadID,
			Disposition: &open,
			ClearSnooze: true,
		})
		return err
	}, func(err error) {
		if err != nil {
			st.PushToast(state.ToastError, "Move to inbox failed", err.Error())
		}
	})
	st.PushToast(state.ToastInfo, "Back in inbox", "")
}

func archiveThread(st *state.AppState, threadID string) {
	if st == nil || threadID == "" {
		return
	}
	if th, ok := st.FindThread(threadID); ok {
		th.Archived = true
	}
	runBackend(st, func(ctx context.Context) error {
		return st.Backend.ArchiveThread(ctx, threadID, true)
	}, func(err error) {
		if err != nil {
			if th, ok := st.FindThread(threadID); ok {
				th.Archived = false
			}
			st.PushToast(state.ToastError, "Archive failed", err.Error())
		}
	})
}

func classifyMobileThreadBucket(st *state.AppState, th protocol.Thread, now time.Time) (string, bool) {
	if th.Archived || th.ArchivedAt != nil {
		return "", false
	}
	// Activity buckets affect ONLY normal threads; Captains remain untouched.
	if th.Kind == protocol.ThreadKindCaptain {
		return "", false
	}
	if threadNeedsYou(st, th) {
		return bucketInbox, true
	}
	if threadRunning(th) {
		return bucketWorking, true
	}
	if th.Disposition == protocol.DispositionSnoozed && (th.SnoozedUntil == nil || th.SnoozedUntil.After(now)) {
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
	q := strings.ToLower(strings.TrimSpace(query))
	for _, th := range st.Threads {
		if q != "" && !threadMatchesQuery(st, th, q) {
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
	q := strings.ToLower(strings.TrimSpace(query))
	var out []protocol.Thread
	for _, th := range st.Threads {
		if q != "" && !threadMatchesQuery(st, th, q) {
			continue
		}
		b, ok := classifyMobileThreadBucket(st, th, now)
		if !ok || b != bucket {
			continue
		}
		out = append(out, th)
	}
	sortThreadsDesc(out)
	return out
}

func sortThreadsDesc(list []protocol.Thread) {
	slices.SortFunc(list, func(a, b protocol.Thread) int {
		if a.NeedsAttention != b.NeedsAttention {
			if a.NeedsAttention {
				return -1
			}
			return 1
		}
		ta, tb := a.UpdatedAt, b.UpdatedAt
		if a.LastMessageAt != nil && a.LastMessageAt.After(ta) {
			ta = *a.LastMessageAt
		}
		if b.LastMessageAt != nil && b.LastMessageAt.After(tb) {
			tb = *b.LastMessageAt
		}
		if !ta.Equal(tb) {
			if ta.After(tb) {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.ID, b.ID)
	})
}

func threadMatchesQuery(st *state.AppState, th protocol.Thread, q string) bool {
	if strings.Contains(strings.ToLower(th.Title), q) ||
		strings.Contains(strings.ToLower(th.Code), q) ||
		strings.Contains(strings.ToLower(st.HostDisplayName(th.HostID)), q) {
		return true
	}
	if projName := projectNameByID(st, th.ProjectID); projName != "" && strings.Contains(strings.ToLower(projName), q) {
		return true
	}
	return false
}

// threadMetaLine is the meta line of a thread row: the launch step while a
// thread sets up, else, when it is snoozed, until when, then project and host.
func threadMetaLine(st *state.AppState, th protocol.Thread) string {
	if pl := st.PendingLaunch(th.ID); pl != nil && !pl.Failed {
		if stepLbl := st.ActivePendingStepLabel(th.ID); stepLbl != "" {
			return stepLbl
		}
	}
	var parts []string
	// The wake time leads so that only project and host ellipsize.
	if th.Disposition == protocol.DispositionSnoozed && th.SnoozedUntil != nil && !th.SnoozedUntil.IsZero() {
		parts = append(parts, "Until "+th.SnoozedUntil.Local().Format("Mon 3:04 PM"))
	}
	if proj := projectNameByID(st, th.ProjectID); proj != "" {
		parts = append(parts, proj)
	}
	if host := st.HostDisplayName(th.HostID); host != "" {
		parts = append(parts, host)
	}
	return strings.Join(parts, " · ")
}

// threadActivityTime is when a thread last changed.
func threadActivityTime(th protocol.Thread) time.Time {
	if th.LastMessageAt != nil && th.LastMessageAt.After(th.UpdatedAt) {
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
	return th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting || (st != nil && len(st.PendingRequestsFor(th.ID)) > 0)
}

func threadRunning(th protocol.Thread) bool {
	return th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != ""
}

// threadStatus is what the leading glyph of a thread row shows.
func threadStatus(st *state.AppState, th protocol.Thread) Status {
	switch {
	case threadNeedsYou(st, th):
		return StatusNeedsYou
	case threadRunning(th):
		return StatusRunning
	case th.Status == protocol.ThreadStatusError:
		return StatusFailed
	case th.Disposition == protocol.DispositionSettled || th.Settled:
		return StatusSettled
	case th.UnreadCount > 0:
		return StatusUnread
	}
	return StatusIdle
}

func threadStatusColor(st *state.AppState, p theme.Palette, th protocol.Thread) (ui.Color, bool) {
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

func projectNameByID(st *state.AppState, projectID string) string {
	if st == nil || projectID == "" {
		return ""
	}
	for _, pr := range st.Projects {
		if pr.ID == projectID {
			if strings.TrimSpace(pr.Name) != "" {
				return strings.TrimSpace(pr.Name)
			}
			return pr.RootPath
		}
	}
	return ""
}
