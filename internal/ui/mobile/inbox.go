package mobile

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	umobile "github.com/egoist/mygo/ui/mobile"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

func renderInboxTab(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette) {
	ui.Box(c.Key("mobile-inbox-wrap")).Fill().Children(func() {
		ui.Column(c).Fill().Children(func() {
			// Search bar
			ui.Row(c.Key("mobile-inbox-search-bar")).
				FillWidth().
				Padding(10, 14, 8, 14).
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

			// Scrollable threads list with pull-to-refresh.
			list := ui.Scroll(c.Key("mobile-inbox-scroll")).
				TrackScroll(&s.InboxScroll).
				Grow(1).
				Basis(0).
				FillWidth()
			if list.PullToRefresh(&s.Refresh) {
				refreshAll(st, s)
			}

			active, recent := partitionInboxThreads(st, s.SearchQuery)

			list.Children(func() {
				ui.Column(c).
					FillWidth().
					Padding(4, 0, 96, 0).
					Gap(16).
					Children(func() {
						if len(active) == 0 && len(recent) == 0 {
							renderInboxEmpty(c, st, s, p)
							return
						}

						if len(active) > 0 {
							umobile.Section(c.Key("inbox-sec-active"), "Active & needs attention", func() {
								for _, th := range active {
									renderThreadSwipeRow(c, st, s, p, th)
								}
							})
						}

						if len(recent) > 0 {
							umobile.Section(c.Key("inbox-sec-recent"), "Recent", func() {
								for _, th := range recent {
									renderThreadSwipeRow(c, st, s, p, th)
								}
							})
						}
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

func renderInboxEmpty(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette) {
	msg := "No threads yet."
	sub := "Start a thread to run an agent on your hub."
	if strings.TrimSpace(s.SearchQuery) != "" {
		msg = "No matching threads."
		sub = "Try another keyword or clear your search."
	}
	ui.Column(c.Key("mobile-inbox-empty")).
		FillWidth().
		AlignItems(ui.Center).
		Padding(48, 24).
		Gap(10).
		Children(func() {
			ui.Text(c, msg).FontSize(16).FontWeight(600).TextColor(p.Text)
			ui.Text(c, sub).FontSize(14).TextColor(p.TextMuted).TextAlign(ui.Center)
			if strings.TrimSpace(s.SearchQuery) == "" {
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

func renderThreadSwipeRow(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette, th protocol.Thread) {
	sw, ok := s.SwipeStates[th.ID]
	if !ok {
		sw = &umobile.SwipeState{}
		s.SwipeStates[th.ID] = sw
	}

	threadID := th.ID
	title := threadDisplayTitle(th)
	sub := threadMetaLine(c, st, th)
	dotColor, hasPulse := threadStatusColor(st, p, th)

	umobile.SwipeRow(c.Key("swipe-"+threadID), sw, umobile.SwipeOptions{
		Trailing: []umobile.SwipeAction{
			{
				Label:       "Archive",
				Destructive: true,
				OnTap: func() {
					mygo.Haptics.Medium()
					archiveThread(st, threadID)
				},
			},
		},
	}, func() {
		row := umobile.ListRow(c.Key("row-"+threadID), umobile.RowOptions{
			Title:      title,
			Subtitle:   sub,
			Disclosure: true,
			Leading: func() {
				ui.Box(c).Size(10, 10).Radius(5).Background(dotColor).Shrink(0)
			},
			Trailing: func() {
				if hasPulse {
					statusLabel := "Working"
					statusCol := p.Accent
					if th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting || len(st.PendingRequestsFor(th.ID)) > 0 {
						statusLabel = "Needs input"
						statusCol = p.Amber
					}
					ui.Text(c, statusLabel).FontSize(12).FontWeight(500).TextColor(statusCol).SingleLine()
				}
			},
		})
		if row.Clicked() {
			mygo.Haptics.Selection()
			s.openThread(st, threadID)
		}
	})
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

func partitionInboxThreads(st *state.AppState, query string) (active, recent []protocol.Thread) {
	if st == nil {
		return nil, nil
	}
	q := strings.ToLower(strings.TrimSpace(query))
	for _, th := range st.Threads {
		if th.Archived || th.ArchivedAt != nil {
			continue
		}
		if q != "" && !threadMatchesQuery(st, th, q) {
			continue
		}
		isActive := th.NeedsAttention ||
			th.Status == protocol.ThreadStatusWaiting ||
			th.Status == protocol.ThreadStatusWorking ||
			th.ActiveRunID != "" ||
			len(st.PendingRequestsFor(th.ID)) > 0
		if isActive {
			active = append(active, th)
		} else {
			recent = append(recent, th)
		}
	}
	sortThreadsDesc(active)
	sortThreadsDesc(recent)
	return active, recent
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
	var parts []string
	if proj := projectNameByID(st, th.ProjectID); proj != "" {
		parts = append(parts, proj)
	}
	if host := st.HostDisplayName(th.HostID); host != "" {
		parts = append(parts, host)
	}
	ts := th.UpdatedAt
	if th.LastMessageAt != nil && !th.LastMessageAt.IsZero() {
		ts = *th.LastMessageAt
	}
	if ago := relativeTime(c.Now(), ts); ago != "" {
		parts = append(parts, ago)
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
