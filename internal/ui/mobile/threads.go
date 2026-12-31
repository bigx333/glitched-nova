package mobile

import (
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/threads"
)

const threadsPage = string(state.RouteThreads)

func init() {
	registerPage(phonePage{
		Key: threadsPage, Title: "Threads", Icon: "tray.full", Order: 5,
		Render: func(st *state.AppState, s *Shell, _ string) { renderThreadsPage(st, s) },
	})
}

// threadsUI is what the Threads page holds.
type threadsUI struct {
	*threads.State
	selecting *ui.Signal[bool]
	sheet     *ui.Signal[bool] // with the filters, or what to do with the selected
	page      *ui.Signal[*pickPage]
}

func newThreadsUI() *threadsUI {
	return &threadsUI{State: threads.New(), selecting: ui.NewSignal(false), sheet: ui.NewSignal(false), page: ui.NewSignal[*pickPage](nil)}
}

// stop ends the selection.
func (m *threadsUI) stop() {
	m.Selected.Clear()
	m.selecting.Set(false)
}

func (m *threadsUI) show(pg *pickPage) {
	mygo.Haptics.Selection()
	m.page.Set(pg)
	m.sheet.Set(true)
}

// pickPage is a page of the sheet: rows to choose from.
type pickPage struct {
	title string
	acts  bool // on the selected threads
	rows  func() []pickRow
	back  *pickPage
}

type pickRow struct {
	key, title, value, icon string
	checked                 bool
	more                    *pickPage // opens this page, or
	do                      func()    // closes the sheet first, or
	pick                    func()    // goes back to the page before
}

type threadView struct {
	view         threads.View
	title, empty string
	count        func(threads.Counts) int
}

// threadViews are the desktop's views.
var threadViews = []threadView{
	{threads.ViewAll, "All", "No threads yet", func(c threads.Counts) int { return c.All }},
	{threads.ViewActive, "Active", "No active threads", func(c threads.Counts) int { return c.Active }},
	{threads.ViewNeedsYou, "Needs you", "Nothing needs you", func(c threads.Counts) int { return c.NeedsYou }},
	{threads.ViewPinned, "Pinned", "No pinned threads", func(c threads.Counts) int { return c.Pinned }},
	{threads.ViewArchived, "Archived", "No archived threads", func(c threads.Counts) int { return c.Archived }},
}

// listedItem is a row of the list: a group's heading, or a thread.
type listedItem struct {
	key          string
	id           string // "" for a heading
	title, count string
	first, last  bool // of its group
}

func listedItems(st *state.AppState, m *threadsUI) []listedItem {
	var out []listedItem
	for _, g := range m.Groups(st, m.Shown(st)) {
		if m.Grouping.Get() != threads.Flat {
			out = append(out, listedItem{key: "group-" + g.ID, title: g.Title, count: strconv.Itoa(len(g.Threads))})
		}
		for i, th := range g.Threads {
			out = append(out, listedItem{key: "thread-" + th.ID, id: th.ID, first: i == 0, last: i == len(g.Threads)-1})
		}
	}
	return out
}

func renderThreadsPage(st *state.AppState, s *Shell) {
	m := perHub(s, newThreadsUI)
	m.KeepFilters(st)
	m.FollowArchived(st)
	items := ui.NewMemoFunc(func() []listedItem {
		_ = st.Track(state.DomainThreads, state.DomainData)
		return listedItems(st, m)
	}, slices.Equal)
	picked := ui.NewMemoFunc(func() []string {
		_ = st.Track(state.DomainThreads, state.DomainData)
		return m.SelectedOf(m.Shown(st))
	}, slices.Equal)
	refresh := func() {
		refreshAll(st, s)
		st.LoadArchivedThreads()
	}

	ui.Column().Key("mobile-threads").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		renderThreadsHeader(st, m, items, picked)
		ui.Dynamic(func() {
			_ = st.Track(state.DomainThreads)
			if err := st.Archived.Err; err != nil && m.ViewTab.Get() == threads.ViewArchived && len(items.Get()) > 0 {
				sheetInset().Style(style.Gap(4)).Children(func() {
					Notice(theme.ToneWarning, "This list may be out of date. "+err.Error())
					Button("mobile-threads-again", ButtonSpec{Variant: ButtonGhost, Compact: true, Icon: "arrow.clockwise", Label: "Try again"}).OnClick(st.LoadArchivedThreads)
				})
			}
		})
		ui.Show(func() bool { return len(items.Get()) > 0 }, func() {
			ui.Box().Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
				ui.List(items.Get, func(it listedItem) string { return it.key }, func(it listedItem, _ ui.ListRow) {
					if it.id == "" {
						ui.Row().Style(style.Width(style.Fill), style.Padding(12, 0, 0, 0)).Children(func() {
							SectionLabel(theme.SectionLabelSpec{Title: it.title, Count: it.count})
						})
						return
					}
					renderListedThread(st, s, m, it)
				}).Key("mobile-threads-scroll").TrackScroll(s.screenScroll(st)).
					PullToRefresh(s.Refreshing, refresh).
					Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(4, ScreenMargin, 24, ScreenMargin))
			})
		}, func() {
			ui.ScrollView().Key("mobile-threads-empty").PullToRefresh(s.Refreshing, refresh).
				Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).
				Children(func() {
					ui.Dynamic(func() { renderThreadsEmpty(st, s, m) })
				})
		})
		ui.Show(func() bool { return m.selecting.Get() && len(picked.Get()) > 0 }, func() {
			renderThreadsBar(st, m, picked.Peek)
		})
	})
	ui.Watch(func() string { return strings.Join(slices.Sorted(slices.Values(picked.Get())), " ") }, func(_, _ string) {
		// What the sheet offers is for the threads selected as it opened.
		if pg := m.page.Peek(); pg != nil && pg.acts {
			m.sheet.Set(false)
		}
	})
	renderPickSheet(st, s, m)
}

func renderThreadsHeader(st *state.AppState, m *threadsUI, items *ui.Memo[[]listedItem], picked *ui.Memo[[]string]) {
	counts := ui.NewMemo(func() threads.Counts {
		_ = st.Track(state.DomainThreads, state.DomainData)
		return threads.Count(st)
	})
	shown := ui.NewMemo(func() int {
		n := 0
		for _, it := range items.Get() {
			if it.id != "" {
				n++
			}
		}
		return n
	})
	ui.Column().Style(style.Width(style.Fill), style.Padding(8, 0, 0, 0), style.Gap(4), style.NoShrink(true)).Children(func() {
		sheetInset().Children(func() {
			Field("mobile-threads-search", m.Search, FieldSpec{
				Leading: func() {
					theme.Icon("magnifyingglass", IconRow, style.Palette.TextMuted).Style(style.NoShrink(true))
				},
				Trailing: func() {
					ui.Show(func() bool { return m.Search.Get() != "" }, func() {
						Button("mobile-threads-search-clear", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Clear", AccessLabel: "Clear search"}).
							OnClick(func() { m.Search.Set("") })
					}, func() { ui.Box().Style(style.Width(10)) })
				},
			}).Placeholder("Title, code, branch, tag…").ReturnKey(ui.ReturnSearch).Label("Search threads")
		})
		// Each chip changes by itself, so that the row stays where it is.
		edgeScroll(ui.ScrollView().Key("mobile-threads-views").Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.Width(style.Fill), style.NoShrink(true)), ScreenMargin, 8, func() {
			for _, v := range threadViews {
				type chip struct {
					on bool
					n  int
				}
				ui.DynamicOn(func() chip { return chip{m.ViewTab.Get() == v.view, v.count(counts.Get())} }, func(c chip) {
					label := v.title
					if c.n > 0 {
						label += " " + strconv.Itoa(c.n)
					}
					chip := ChoiceChip("mobile-threads-view-"+string(v.view), ChoiceChipSpec{Label: label, Selected: c.on, AccessLabel: "Show " + v.title}).OnClick(func() {
						mygo.Haptics.Selection()
						m.ViewTab.Set(v.view)
					})
					if c.on {
						chip.ScrollIntoView(ui.ScrollIntoViewOptions{Align: style.Center, NearestContainer: true})
					}
				})
			}
		})
		ui.Dynamic(func() {
			n, sel := shown.Get(), len(picked.Get())
			what, selecting := countOf(n, "thread"), m.selecting.Get()
			filters := filtersOn(m.ProjectFilter.Get(), m.Provider.Get(), m.TagFilter.Get(), m.FolderFilter.Get())
			if selecting {
				what = strconv.Itoa(sel) + " selected"
			}
			ui.Row().Style(style.Width(style.Fill), style.Padding(0, 4, 0, ScreenMargin), style.Align(style.Center)).Children(func() {
				theme.Tabular(Label(Meta, what, style.Color{})).Style(style.Grow(1), style.SingleLine(true))
				button := func(key, label string, do func()) {
					Button(key, ButtonSpec{Variant: ButtonGhost, Compact: true, Label: label}).OnClick(do)
				}
				switch {
				case selecting && n > 0 && sel == n:
					button("mobile-threads-none", "Select none", func() { m.Selected.Clear() })
				case selecting && n > 0:
					button("mobile-threads-all", "Select all", func() {
						for _, it := range items.Peek() {
							if it.id != "" {
								m.Selected.Add(it.id)
							}
						}
					})
				case !selecting:
					filter := "Filter"
					if filters > 0 {
						filter += " · " + strconv.Itoa(filters)
					}
					button("mobile-threads-filter", filter, func() { m.show(filterPage(st, m)) })
				}
				if selecting {
					button("mobile-threads-done", "Done", m.stop)
				} else if n > 0 {
					button("mobile-threads-select", "Select", func() {
						mygo.Haptics.Selection()
						m.selecting.Set(true)
					})
				}
			})
		})
	})
}

func countOf(n int, what string) string {
	if n != 1 {
		what += "s"
	}
	return strconv.Itoa(n) + " " + what
}

func renderListedThread(st *state.AppState, s *Shell, m *threadsUI, it listedItem) {
	cardRow(ui.Column(), it.first, it.last).Children(func() {
		if !it.first {
			theme.Divider().Style(style.Margin(0, 0, 0, ScreenMargin+IconRow+rowGap))
		}
		ui.Dynamic(func() {
			_ = st.Track(state.DomainThreads, state.DomainData)
			found, ok := chatThread(st, it.id)
			if !ok {
				return
			}
			th, p, title := *found, theme.Current(), threadDisplayTitle(*found)
			needsYou := !th.Archived && threadNeedsYou(st, th)
			parts := rowParts{details: threadDetails(st, th), tags: threads.TagsOf(st, th)}
			open := func() {
				mygo.Haptics.Selection()
				s.openThread(st, it.id)
			}
			toggle := func() {
				mygo.Haptics.Selection()
				m.Selected.Toggle(it.id)
			}
			if m.selecting.Get() {
				on := m.Selected.Has(it.id)
				parts.lead = func() { pickMark(on) }
				threadRow(st, p, th, title, needsYou, nil, parts).Checked(on).OnClick(toggle)
				return
			}
			if !th.Archived {
				threadRow(st, p, th, title, needsYou, nil, parts).OnClick(open).OnLongPress(func() { s.openThreadMenu(st, it.id) })
				return
			}
			// An archived thread has no menu.
			threadRow(st, p, th, title, false, []rowAction{{"unarchive-" + it.id, "undo", chat.Unarchive + " " + title, func() {
				mygo.Haptics.Selection()
				st.BringBack(it.id)
			}, st.BringingBack(it.id)}}, parts).OnClick(open).OnLongPress(func() {
				m.selecting.Set(true)
				toggle()
			})
		})
	})
}

// threadDetails says what the desktop's page has in columns: the code, the
// model and the folder. The folder is last, as its name can be long and is cut.
func threadDetails(st *state.AppState, th protocol.Thread) string {
	var parts []string
	if th.Code != "" {
		parts = append(parts, th.Code)
	}
	if th.ModelID != "" {
		parts = append(parts, shortModelLabel(st, th.HostID, th.ModelID))
	}
	if name := threads.FolderName(st, th.FolderID); name != "" && th.FolderID != "" {
		parts = append(parts, name)
	}
	return strings.Join(parts, " · ")
}

// renderRowDetails draws the details, on two lines if they need it, and the first
// two tags. Both start at the title.
func renderRowDetails(parts rowParts) {
	line := func() ui.Element {
		return ui.Row().Style(style.Width(style.Fill), style.Padding(0, 0, 0, IconRow+rowGap), style.Align(style.Center), style.Gap(10))
	}
	if parts.details != "" {
		line().Children(func() {
			Label(Meta, parts.details, style.Color{}).Style(style.MaxLines(2), style.Grow(1), style.Basis(0), style.MinWidth(0))
		})
	}
	if len(parts.tags) == 0 {
		return
	}
	line().Children(func() {
		for i, tg := range parts.tags[:min(len(parts.tags), 2)] {
			tag := ui.Row().Style(style.Align(style.Center), style.Gap(5), style.Shrink(1), style.MinWidth(0))
			if i == 0 && len(parts.tags) > 1 {
				tag.Style(style.NoShrink(true), style.MaxWidth(style.Percent(50))) // the other gives way
			}
			tag.Children(func() {
				ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.NoShrink(true),
					style.Background(func() style.Color { return threads.TagColor(tg, theme.Current()) }))
				Label(Meta, tg.Name, style.Color{}).Style(style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
			})
		}
		if more := len(parts.tags) - 2; more > 0 {
			theme.Tabular(Label(Meta, "+"+strconv.Itoa(more), style.Color{})).Style(style.NoShrink(true))
		}
	})
}

// pickMark says whether a row is selected.
func pickMark(on bool) {
	ui.Row().Style(
		style.Width(IconRow), style.Height(IconRow), style.Radius(IconRow/2), style.Margin(1, 0, 0, 0),
		style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
		style.Dynamic(func() style.Attr {
			if on {
				return style.Background(theme.Current().Accent)
			}
			return style.Of(style.BorderWidth(1.5), style.BorderColor(theme.Current().TextMuted))
		}),
	).Children(func() {
		if on {
			theme.Icon("checkmark", 12, style.Palette.AccentText)
		}
	})
}

func renderThreadsEmpty(st *state.AppState, s *Shell, m *threadsUI) {
	_ = st.Track(state.DomainThreads, state.DomainData)
	view, a := m.ViewTab.Get(), st.Archived
	action := func(key, label string, do func()) func() {
		return func() {
			Button(key, ButtonSpec{Variant: ButtonSecondary, Label: label}).OnClick(do)
		}
	}
	switch {
	case view == threads.ViewArchived && a.Loading && !a.Loaded:
		phoneLoading("Loading archived threads…")
	case issuesOffline(st) && (len(st.Threads) == 0 || view == threads.ViewArchived && !a.Loaded):
		EmptyState(theme.EmptyStateSpec{Icon: "exclamationmark.triangle", Title: "Not connected to the hub", Body: "The threads appear once the app reaches the hub again."})
	case view == threads.ViewArchived && !a.Loading && a.Err != nil:
		EmptyState(theme.EmptyStateSpec{
			Icon: "exclamationmark.triangle", Title: "Couldn't load the archived threads", Body: a.Err.Error(),
			Action: action("mobile-threads-retry", "Try again", st.LoadArchivedThreads),
		})
	case m.Filtering():
		EmptyState(theme.EmptyStateSpec{
			Icon: "magnifyingglass", Title: "No threads match", Body: "Nothing in this view matches the search and filters.",
			Action: action("mobile-threads-reset", "Clear filters", m.ClearFilters),
		})
	case st.ThreadsUnknown() != "":
		EmptyState(theme.EmptyStateSpec{Icon: "tray.full", Title: st.ThreadsUnknown()})
	default:
		i := slices.IndexFunc(threadViews, func(v threadView) bool { return v.view == view })
		spec := theme.EmptyStateSpec{Icon: "tray.full", Title: threadViews[i].empty}
		if view == threads.ViewAll {
			spec.Body = "Start a thread to run an agent on your hub."
			spec.Action = action("mobile-threads-new", "Start a thread", func() { s.chooseNewThread(st) })
		}
		EmptyState(spec)
	}
}
