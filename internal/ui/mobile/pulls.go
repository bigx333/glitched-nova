package mobile

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/pulls"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

const pullsPage = string(state.RoutePulls)

func init() {
	registerPage(phonePage{
		Key: pullsPage, Title: "Pull requests", Icon: "arrow.triangle.pull", Order: 10,
		Render: renderPullsPage,
		ItemTitle: func(st *state.AppState, id string) string {
			_ = st.Track(state.DomainData)
			if _, part, ok := strings.Cut(id, "?"); ok {
				return pullPlaceTitle(part)
			}
			if pr := pulls.Find(st, id); pr != nil {
				return "#" + strconv.Itoa(pr.Number)
			}
			return "Pull request"
		},
	})
}

// pullsUI is what the Pull requests page holds.
type pullsUI struct {
	*pulls.State
	hubEpoch   uint64
	refreshing *ui.Signal[bool]
	review     *ui.Signal[bool] // the sheet a review is written in
	chat       *ui.Signal[bool] // the sheet a thread is started in
}

// pullsFor returns the page's state for the hub in use. What is being written
// outlives a switch to another one.
func (s *Shell) pullsFor(st *state.AppState) *pullsUI {
	epoch := st.HubEpoch()
	if s.pulls == nil {
		s.pulls = &pullsUI{State: pulls.New(), hubEpoch: epoch, refreshing: ui.NewSignal(false), review: ui.NewSignal(false), chat: ui.NewSignal(false)}
	}
	if s.pulls.hubEpoch != epoch {
		s.pulls = &pullsUI{State: s.pulls.OnlyDrafts(), hubEpoch: epoch, refreshing: ui.NewSignal(false), review: ui.NewSignal(false), chat: ui.NewSignal(false)}
	}
	return s.pulls
}

// openPullLink opens the pull request that dest links to, or the page of all.
func (s *Shell) openPullLink(st *state.AppState, dest string) bool {
	route, ok := state.ParseNovaEntityRoute(dest)
	if !ok || route.Kind != state.RoutePulls && route.Kind != state.RoutePullDetail {
		return false
	}
	mygo.Haptics.Selection()
	id := route.ID
	if pulls.Find(st, id) == nil {
		id = "" // The list, as on the desktop.
	}
	s.openPage(pullsPage, id)
	return true
}

func renderPullsPage(st *state.AppState, s *Shell, id string) {
	ui.DynamicOn(func() uint64 {
		_ = st.Track(state.DomainConnection, state.DomainData)
		return st.HubEpoch()
	}, func(uint64) {
		ps := s.pullsFor(st)
		pulls.KeepListed(st)
		if id, part, ok := strings.Cut(id, "?"); ok {
			renderPullPlace(st, s, ps, id, part)
		} else if id != "" {
			renderPull(st, s, ps, id)
		} else {
			renderPullList(st, s, ps)
		}
	})
}

// pullItem is a row of the list: a state's heading, or a pull request.
type pullItem struct {
	key         string
	id          string // "" for a heading
	title       string
	count       string
	dot         style.Color
	meta        string
	where       string
	checks      string
	failed      bool
	first, last bool // of its state
}

func pullItems(st *state.AppState, ps *pullsUI, c *ui.Context) []pullItem {
	var out []pullItem
	for _, g := range pulls.Groups(theme.Current(), ps.Filtered(st.Pulls)) {
		out = append(out, pullItem{key: "state-" + g.Key, title: g.Title, count: strconv.Itoa(len(g.Items)), dot: g.Dot})
		for i, pr := range g.Items {
			it := pullItem{key: "pr-" + pr.ID, id: pr.ID, title: pr.Title, dot: g.Dot, first: i == 0, last: i == len(g.Items)-1}
			meta := []string{"#" + strconv.Itoa(pr.Number)}
			if pr.Author != "" {
				meta = append(meta, "@"+pr.Author)
			}
			if !pr.UpdatedAt.IsZero() {
				meta = append(meta, shortAgo(c.Now(), pr.UpdatedAt))
			}
			it.meta = strings.Join(meta, " · ")
			it.where = pr.RepoFullName + " · " + pr.HeadBranch + " → " + pr.BaseBranch
			if passed, failed := pulls.SummarizeChecks(pr.Checks); failed > 0 {
				it.checks, it.failed = fmt.Sprintf("%d failed", failed), true
			} else if len(pr.Checks) > 0 {
				it.checks = fmt.Sprintf("%d/%d", passed, len(pr.Checks))
			}
			out = append(out, it)
		}
	}
	return out
}

func renderPullList(st *state.AppState, s *Shell, ps *pullsUI) {
	c := ui.Current()
	items := ui.NewMemoFunc(func() []pullItem {
		_ = st.Track(state.DomainData)
		return pullItems(st, ps, c)
	}, slices.Equal)
	lists := ui.NewMemo(func() pulls.ListState {
		_ = st.Track(state.DomainData)
		return pulls.ListStateOf(st)
	})
	counts := ui.NewMemo(func() pulls.Counts {
		_ = st.Track(state.DomainData)
		return pulls.Count(st.Pulls)
	})
	ui.Watch(func() bool { return lists.Get().Asking }, func(asking, _ bool) {
		if !asking {
			ps.refreshing.Set(false)
		}
	})
	refresh := func() {
		pulls.Refresh(st, c.Now())
		ps.refreshing.Set(pulls.ListStateOf(st).Asking)
	}

	ui.Column().Key("mobile-pulls").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Padding(8, ScreenMargin, 4, ScreenMargin), style.Gap(8), style.NoShrink(true)).Children(func() {
			Field("mobile-pulls-search", ps.Search, FieldSpec{
				Leading: func() {
					theme.Icon("magnifyingglass", IconRow, style.Palette.TextMuted).Style(style.NoShrink(true))
				},
				Trailing: func() {
					ui.Show(func() bool { return strings.TrimSpace(ps.Search.Get()) != "" }, func() {
						Button("mobile-pulls-search-clear", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Clear", AccessLabel: "Clear search"}).
							OnClick(func() { ps.Search.Set("") })
					}, func() { ui.Box().Style(style.Width(10)) })
				},
			}).Placeholder("Title, branch, repo…").ReturnKey(ui.ReturnSearch).Label("Search pull requests")
			ui.Dynamic(func() {
				n := counts.Get()
				filters := []pulls.Filter{pulls.FilterOpen, pulls.FilterDraft, pulls.FilterMerged, pulls.FilterAll}
				SegmentedFit("mobile-pulls-filter", slices.Index(filters, ps.Filter.Get()), []Segment{
					{Label: "Open", Count: strconv.Itoa(n.Open)},
					{Label: "Draft", Count: strconv.Itoa(n.Draft)},
					{Label: "Merged", Count: strconv.Itoa(n.Merged)},
					{Label: "All", Count: strconv.Itoa(n.All)},
				}, func(i int) { ps.Filter.Set(filters[i]) })
			})
			ui.Dynamic(func() {
				if len(items.Get()) == 0 {
					return // The empty state says it.
				}
				if issuesOffline(st) {
					Notice(theme.ToneWarning, "Not connected to the hub. This list may be out of date.")
				} else if why := lists.Get().Problem; why != "" {
					Notice(theme.ToneDanger, "Some lists couldn't be loaded. "+why)
				}
			})
		})
		ui.Show(func() bool { return len(items.Get()) > 0 }, func() {
			ui.Box().Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
				ui.List(items.Get, func(it pullItem) string { return it.key }, func(it pullItem, _ ui.ListRow) {
					if it.id == "" {
						ui.Row().Style(style.Width(style.Fill), style.Padding(12, 0, 0, 0)).Children(func() {
							SectionLabel(theme.SectionLabelSpec{Title: it.title, Count: it.count, Dot: it.dot})
						})
						return
					}
					renderPullRow(it, func() { s.openPage(pullsPage, it.id) })
				}).Key("mobile-pulls-scroll").TrackScroll(s.screenScroll(st)).
					PullToRefresh(ps.refreshing, refresh).
					Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(0, ScreenMargin, 96, ScreenMargin))
			})
		}, func() {
			ui.ScrollView().Key("mobile-pulls-empty").PullToRefresh(ps.refreshing, refresh).
				Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).
				Children(func() {
					ui.Dynamic(func() {
						_ = st.Track(state.DomainData)
						renderPullsEmpty(st, ps, lists.Get(), refresh)
					})
				})
		})
		addButton("mobile-pulls-add", "New pull request", func() { s.openPage(pullsPage, pullPlace("", pullNew)) })
	})
}

func renderPullsEmpty(st *state.AppState, ps *pullsUI, ls pulls.ListState, refresh func()) {
	again := func() {
		Button("mobile-pulls-refresh", ButtonSpec{Variant: ButtonSecondary, Icon: "arrow.clockwise", Label: "Refresh", Loading: ls.Asking, Disabled: ls.Asking}).OnClick(refresh)
	}
	switch {
	case issuesOffline(st):
		EmptyState(theme.EmptyStateSpec{Icon: "exclamationmark.triangle", Title: "Not connected to the hub", Body: "The pull requests appear once the app reaches the hub again."})
	case ls.Loading:
		phoneLoading("Loading pull requests…")
	case ls.Problem != "":
		EmptyState(theme.EmptyStateSpec{Icon: "exclamationmark.triangle", Title: "Couldn't load all pull requests", Body: ls.Problem, Action: again})
	case len(st.Pulls) > 0:
		EmptyState(theme.EmptyStateSpec{Icon: "magnifyingglass", Title: "No pull requests here", Body: "Nothing in this view matches.", Action: func() {
			Button("mobile-pulls-reset", ButtonSpec{Variant: ButtonSecondary, Label: "Show all pull requests"}).OnClick(func() {
				ps.Search.Set("")
				ps.Filter.Set(pulls.FilterAll)
			})
		}})
	default:
		EmptyState(theme.EmptyStateSpec{Icon: "arrow.triangle.pull", Title: "No pull requests", Body: "They come from the gh CLI on the hub's machine, for each project there.", Action: again})
	}
}

// phoneLoading says that a screen's content is on its way.
func phoneLoading(what string) {
	ui.Column().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(12), style.Padding(48, 0)).Children(func() {
		theme.Spinner(IconTab, theme.Current().TextMuted)
		Label(Body, what, style.Color{})
	})
}

// cardRow gives a row of a virtual list the part of a Group's card that it
// has: the round corners at the ends, the hairline to the row above.
func cardRow(row ui.Element, first, last bool) ui.Element {
	var top, bottom float32
	if first {
		top = RadiusGroup
	}
	if last {
		bottom = RadiusGroup
	}
	return row.Style(
		style.Width(style.Fill),
		style.Overflow(style.Clip),
		style.Radius(top, top, bottom, bottom),
		style.Background(func() style.Color { return theme.Current().Card }),
		style.BorderColor(func() style.Color { return theme.Current().Border }),
		style.Dynamic(func() style.Attr {
			if theme.Current().Dark {
				return style.BorderWidth(0)
			}
			return style.BorderWidth(min(top, theme.HairlineWidth), theme.HairlineWidth, min(bottom, theme.HairlineWidth), theme.HairlineWidth)
		}),
	)
}

func renderPullRow(it pullItem, open func()) {
	cardRow(ui.Column(), it.first, it.last).Children(func() {
		if !it.first {
			theme.Divider().Style(style.Margin(0, 0, 0, ScreenMargin+IconRow+rowGap))
		}
		label := it.title + ", " + it.meta
		if it.checks != "" {
			label += ", checks " + it.checks
		}
		row := ui.Row().
			Style(style.Width(style.Fill), style.MinHeight(RowHeightTwoLine), style.Padding(10, ScreenMargin), style.Gap(rowGap), style.Align(style.Center)).
			Role(ui.RoleButton).Label(label).
			OnClick(func() {
				mygo.Haptics.Selection()
				open()
			})
		PressFill(row, theme.Palette{}).Children(func() {
			theme.Icon("arrow.triangle.pull", IconRow, it.dot).Style(style.NoShrink(true))
			ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(2)).Children(func() {
				Label(RowTitle, it.title, style.Color{}).Style(style.MaxLines(2))
				ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center)).Children(func() {
					theme.Tabular(Label(Meta, it.meta, style.Color{})).Style(style.SingleLine(true), style.Shrink(1))
					if it.failed {
						Chip(theme.ChipSpec{Kind: theme.ChipTonal, Tone: theme.ToneDanger, Label: it.checks})
					} else if it.checks != "" {
						Chip(theme.ChipSpec{Kind: theme.ChipTonal, Tone: theme.ToneSuccess, Icon: "checkmark", Label: it.checks})
					}
				})
				Label(Meta, it.where, style.Color{}).Style(style.SingleLine(true))
			})
		})
	})
}
