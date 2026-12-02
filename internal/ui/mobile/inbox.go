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
	umobile "github.com/egoist/mygo/ui/mobile"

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
			// Search bar
			ui.Row(c.Key("mobile-inbox-search-bar")).
				FillWidth().
				Padding(10, 14, 6, 14).
				Gap(8).
				AlignItems(ui.Center).
				Shrink(0).
				Children(func() {
					ui.TextInput(c.Key("mobile-inbox-search"), &s.SearchQuery).
						Grow(1).
						Basis(0).
						MinHeight(44).
						Padding(10, 14).
						Radius(12).
						Background(p.Surface).
						Border(1, p.Border).
						FontSize(14).
						Placeholder("Search threads…").
						Keyboard(ui.KeyboardDefault).
						ReturnKey(ui.ReturnSearch).
						Label("Search threads")

					if strings.TrimSpace(s.SearchQuery) != "" {
						ui.Row(c.Key("mobile-inbox-search-clear")).
							MinHeight(44).
							PaddingX(10).
							Center().
							Radius(10).
							Role(ui.RoleButton).
							Label("Clear search").
							OnClick(func() {
								s.SearchQuery = ""
							}).
							Children(func() {
								ui.Text(c, "Clear").FontSize(13).FontWeight(500).TextColor(p.TextMuted)
							})
					}
				})

			// Activity filter buckets (normal threads only; Captains stay untouched on Agents tab)
			renderActivityBucketBar(c, s, p, bucket, counts)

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
					Padding(4, 0, 96, 0).
					Gap(16).
					Children(func() {
						if len(items) == 0 {
							renderInboxEmpty(c, st, s, p, bucket)
							return
						}

						if bucket == bucketInbox {
							var needsInput, ready []protocol.Thread
							for _, th := range items {
								if th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting || len(st.PendingRequestsFor(th.ID)) > 0 {
									needsInput = append(needsInput, th)
								} else {
									ready = append(ready, th)
								}
							}
							if len(needsInput) > 0 {
								umobile.Section(c.Key("inbox-sec-active"), "Needs your input", func() {
									for _, th := range needsInput {
										renderThreadSwipeRow(c, st, s, p, th, bucket)
									}
								})
							}
							if len(ready) > 0 {
								title := "Inbox"
								if len(needsInput) > 0 {
									title = "Ready"
								}
								umobile.Section(c.Key("inbox-sec-recent"), title, func() {
									for _, th := range ready {
										renderThreadSwipeRow(c, st, s, p, th, bucket)
									}
								})
							}
							return
						}

						secTitle := bucketDisplayTitle(bucket)
						umobile.Section(c.Key("inbox-sec-"+bucket), secTitle, func() {
							for _, th := range items {
								renderThreadSwipeRow(c, st, s, p, th, bucket)
							}
						})
					})
			})
		})

		// Floating "+" button in bottom-right opens New Thread composer.
		fab := umobile.FloatingButton(c.Key("mobile-inbox-fab"), "New thread", strokeIcon(func(path *ui.Path, r ui.Rect) {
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

func renderActivityBucketBar(c *ui.Context, s *Shell, p theme.Palette, active string, counts activityBucketCounts) {
	tabs := []struct {
		id    string
		label string
		icon  string
		count int
	}{
		{bucketInbox, "Inbox", "inbox", counts.inbox},
		{bucketWorking, "Working", "sparkles", counts.working},
		{bucketSnoozed, "Snoozed", "clock", counts.snoozed},
		{bucketSettled, "Settled", "check-circle", counts.settled},
	}

	ui.Row(c.Key("mobile-activity-buckets")).
		FillWidth().
		Padding(2, 14, 8, 14).
		Gap(6).
		Shrink(0).
		Children(func() {
			for _, tab := range tabs {
				t := tab
				isActive := active == t.id
				pill := ui.Row(c.Key("mobile-bucket-"+t.id)).
					Grow(1).
					Basis(0).
					MinHeight(36).
					Padding(6, 6).
					Gap(4).
					Center().
					Radius(10).
					Role(ui.RoleTab).
					Label("Filter " + t.label).
					Checked(isActive).
					OnClick(func() {
						if s.ActivityBucket != t.id {
							mygo.Haptics.Selection()
							s.ActivityBucket = t.id
						}
					})
				if isActive {
					pill.Background(p.AccentSoft).Border(1, p.Accent.Alpha(0.6))
				} else {
					pill.Background(p.Surface).Border(1, p.Border)
				}
				pill.Children(func() {
					fg := p.TextMuted
					if isActive {
						fg = p.AccentInk
					}
					if svg := theme.GlitchedSVG(t.icon); svg != nil {
						ui.Icon(c, svg).FontSize(12).TextColor(fg)
					}
					lbl := t.label
					if t.count > 0 {
						lbl = fmt.Sprintf("%s %d", t.label, t.count)
					}
					ui.Text(c, lbl).FontSize(11.5).FontWeight(600).TextColor(fg).SingleLine()
				})
			}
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

func renderInboxEmpty(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette, bucket string) {
	msg := "Inbox zero. Nothing needs you."
	sub := "Start a thread to run an agent on your hub."
	showCTA := bucket == bucketInbox
	if strings.TrimSpace(s.SearchQuery) != "" {
		msg = "No matching threads."
		sub = "Try another keyword or clear your search."
		showCTA = false
	} else {
		switch bucket {
		case bucketWorking:
			msg = "No working threads."
			sub = "Active agent runs will appear here."
		case bucketSnoozed:
			msg = "No snoozed threads."
			sub = "Snooze any thread to revisit it later today, tomorrow, or next week."
		case bucketSettled:
			msg = "No settled threads."
			sub = "Mark finished threads as settled to keep your inbox clear."
		}
	}
	ui.Column(c.Key("mobile-inbox-empty")).
		FillWidth().
		AlignItems(ui.Center).
		Padding(48, 24).
		Gap(10).
		Children(func() {
			if bucket == bucketInbox && strings.TrimSpace(s.SearchQuery) == "" {
				if svg := theme.GlitchedSVG("inbox"); svg != nil {
					ui.Icon(c, svg).FontSize(28).TextColor(p.Accent)
				}
			}
			ui.Text(c, msg).FontSize(16).FontWeight(600).TextColor(p.Text).TextAlign(ui.Center)
			ui.Text(c, sub).FontSize(14).TextColor(p.TextMuted).TextAlign(ui.Center)
			if showCTA {
				ui.Row(c.Key("mobile-inbox-empty-cta")).
					MinHeight(48).
					Padding(12, 20).
					Margin(8, 0, 0, 0).
					Center().
					Radius(12).
					Background(p.Accent).
					Role(ui.RoleButton).
					Label("Start a thread").
					OnClick(func() {
						mygo.Haptics.Selection()
						s.startNewThread(st)
					}).
					Children(func() {
						ui.Text(c, "Start a thread").FontSize(14).FontWeight(600).TextColor(p.AccentText)
					})
			}
		})
}

func renderThreadSwipeRow(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette, th protocol.Thread, bucket string) {
	sw, ok := s.SwipeStates[th.ID]
	if !ok {
		sw = &umobile.SwipeState{}
		s.SwipeStates[th.ID] = sw
	}

	threadID := th.ID
	title := threadDisplayTitle(th)
	sub := threadMetaLine(c, st, th)
	dotColor, hasPulse := threadStatusColor(st, p, th)
	isSnoozedOrSettled := bucket == bucketSnoozed || bucket == bucketSettled

	var leading []umobile.SwipeAction
	var trailing []umobile.SwipeAction
	if isSnoozedOrSettled {
		leading = []umobile.SwipeAction{
			{
				Label: "Back to inbox",
				OnTap: func() {
					mygo.Haptics.Selection()
					reopenMobileThread(st, threadID)
				},
			},
		}
		trailing = []umobile.SwipeAction{
			{
				Label:       "Archive",
				Destructive: true,
				OnTap: func() {
					mygo.Haptics.Medium()
					archiveThread(st, threadID)
				},
			},
		}
	} else {
		leading = []umobile.SwipeAction{
			{
				Label: "Settle",
				OnTap: func() {
					mygo.Haptics.Success()
					settleMobileThread(st, threadID)
				},
			},
		}
		trailing = []umobile.SwipeAction{
			{
				Label: "Snooze",
				OnTap: func() {
					mygo.Haptics.Selection()
					s.SnoozeTargetThreadID = threadID
					s.SnoozeSheetOpen = true
				},
			},
			{
				Label:       "Archive",
				Destructive: true,
				OnTap: func() {
					mygo.Haptics.Medium()
					archiveThread(st, threadID)
				},
			},
		}
	}

	umobile.SwipeRow(c.Key("swipe-"+threadID), sw, umobile.SwipeOptions{
		Leading:  leading,
		Trailing: trailing,
	}, func() {
		row := umobile.ListRow(c.Key("row-"+threadID), umobile.RowOptions{
			Title:      title,
			Subtitle:   sub,
			Disclosure: true,
			Leading: func() {
				ui.Box(c).Size(10, 10).Radius(5).Background(dotColor).Shrink(0)
			},
			Trailing: func() {
				ui.Row(c).AlignItems(ui.Center).Gap(6).Shrink(0).Children(func() {
					if hasPulse {
						statusLabel := "Working"
						statusCol := p.Accent
						if th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting || len(st.PendingRequestsFor(th.ID)) > 0 {
							statusLabel = "Needs input"
							statusCol = p.Amber
						}
						ui.Text(c, statusLabel).FontSize(11.5).FontWeight(500).TextColor(statusCol).SingleLine()
					}
					if isSnoozedOrSettled {
						ui.Row(c.Key("reopen-btn-"+threadID)).
							Size(32, 32).
							Center().
							Radius(8).
							Background(p.SurfaceHover).
							Role(ui.RoleButton).
							Label("Back to inbox " + title).
							OnClick(func() {
								mygo.Haptics.Selection()
								reopenMobileThread(st, threadID)
							}).
							Children(func() {
								if svg := theme.GlitchedSVG("undo"); svg != nil {
									ui.Icon(c, svg).FontSize(15).TextColor(p.Accent)
								}
							})
					} else {
						ui.Row(c.Key("snooze-btn-"+threadID)).
							Size(32, 32).
							Center().
							Radius(8).
							Background(p.SurfaceHover).
							Role(ui.RoleButton).
							Label("Snooze " + title).
							OnClick(func() {
								mygo.Haptics.Selection()
								s.SnoozeTargetThreadID = threadID
								s.SnoozeSheetOpen = true
							}).
							Children(func() {
								if svg := theme.GlitchedSVG("clock"); svg != nil {
									ui.Icon(c, svg).FontSize(15).TextColor(p.TextMuted)
								}
							})
						ui.Row(c.Key("settle-btn-"+threadID)).
							Size(32, 32).
							Center().
							Radius(8).
							Background(p.SurfaceHover).
							Role(ui.RoleButton).
							Label("Settle " + title).
							OnClick(func() {
								mygo.Haptics.Success()
								settleMobileThread(st, threadID)
							}).
							Children(func() {
								if svg := theme.GlitchedSVG("check-circle"); svg != nil {
									ui.Icon(c, svg).FontSize(15).TextColor(p.Green)
								}
							})
					}
				})
			},
		})
		if row.Clicked() {
			mygo.Haptics.Selection()
			s.openThread(st, threadID)
		}
	})
}

func renderSnoozeSheet(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette) {
	bg := p.Surface
	umobile.Sheet(c, &s.SnoozeSheetOpen, umobile.SheetOptions{
		Detents:    []float32{0.52},
		Background: &bg,
		Label:      "Snooze thread",
	}, func() {
		now := c.Now()
		tid := s.SnoozeTargetThreadID
		var th *protocol.Thread
		if tid != "" {
			if found, ok := st.FindThread(tid); ok {
				th = found
			}
		}

		laterAt := computeMobileSnoozeUntil(now, "later")
		tomorrowAt := computeMobileSnoozeUntil(now, "tomorrow")
		nextWeekAt := computeMobileSnoozeUntil(now, "next_week")

		ui.Column(c).Fill().Padding(6, 16, 16, 16).Gap(10).Children(func() {
			ui.Text(c, "Snooze thread").FontSize(18).FontWeight(600).TextColor(p.Text)
			ui.Column(c).FillWidth().Dividers(0.5, p.Border).Children(func() {
				if umobile.ListRow(c.Key("snooze-later"), umobile.RowOptions{
					Title:    "☕ Later today",
					Subtitle: laterAt.Format("3:04 PM"),
				}).Clicked() {
					mygo.Haptics.Selection()
					snoozeMobileThread(st, tid, laterAt, "Later today")
					s.SnoozeSheetOpen = false
				}
				if umobile.ListRow(c.Key("snooze-tomorrow"), umobile.RowOptions{
					Title:    "🌙 Tomorrow",
					Subtitle: tomorrowAt.Format("Mon, 3:04 PM"),
				}).Clicked() {
					mygo.Haptics.Selection()
					snoozeMobileThread(st, tid, tomorrowAt, "Tomorrow")
					s.SnoozeSheetOpen = false
				}
				if umobile.ListRow(c.Key("snooze-nextweek"), umobile.RowOptions{
					Title:    "🏝 Next week",
					Subtitle: nextWeekAt.Format("Mon Jan 2, 3:04 PM"),
				}).Clicked() {
					mygo.Haptics.Selection()
					snoozeMobileThread(st, tid, nextWeekAt, "Next week")
					s.SnoozeSheetOpen = false
				}
				if th != nil && (th.Disposition == protocol.DispositionSnoozed || th.Disposition == protocol.DispositionSettled || th.Settled) {
					if umobile.ListRow(c.Key("snooze-back-inbox"), umobile.RowOptions{
						Title:    "Back to inbox",
						Subtitle: "Return this thread to your inbox now",
					}).Clicked() {
						mygo.Haptics.Selection()
						reopenMobileThread(st, tid)
						s.SnoozeSheetOpen = false
					}
				} else {
					if umobile.ListRow(c.Key("snooze-settle"), umobile.RowOptions{
						Title:    "Settle",
						Subtitle: "Mark done and move out of your inbox",
					}).Clicked() {
						mygo.Haptics.Success()
						settleMobileThread(st, tid)
						s.SnoozeSheetOpen = false
					}
				}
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
	if th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting || (st != nil && len(st.PendingRequestsFor(th.ID)) > 0) {
		return bucketInbox, true
	}
	if th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != "" {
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

func threadMetaLine(c *ui.Context, st *state.AppState, th protocol.Thread) string {
	if pl := st.PendingLaunch(th.ID); pl != nil && !pl.Failed {
		if stepLbl := st.ActivePendingStepLabel(th.ID); stepLbl != "" {
			return stepLbl
		}
	}
	var parts []string
	if proj := projectNameByID(st, th.ProjectID); proj != "" {
		parts = append(parts, proj)
	}
	if host := st.HostDisplayName(th.HostID); host != "" {
		parts = append(parts, host)
	}
	if th.Disposition == protocol.DispositionSnoozed && th.SnoozedUntil != nil && !th.SnoozedUntil.IsZero() {
		parts = append(parts, "until "+th.SnoozedUntil.Local().Format("Mon 3:04 PM"))
	} else {
		ts := th.UpdatedAt
		if th.LastMessageAt != nil && !th.LastMessageAt.IsZero() {
			ts = *th.LastMessageAt
		}
		if ago := relativeTime(c.Now(), ts); ago != "" {
			parts = append(parts, ago)
		}
	}
	return strings.Join(parts, " · ")
}

func threadStatusColor(st *state.AppState, p theme.Palette, th protocol.Thread) (ui.Color, bool) {
	if th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting || len(st.PendingRequestsFor(th.ID)) > 0 {
		return p.Amber, true
	}
	if th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != "" {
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
