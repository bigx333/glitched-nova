package mobile

import (
	"cmp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/pulls"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// Search is the desktop's command palette: what matches, in which order and
// group, is shell.PaletteItems.

const searchPage = "search"

func init() {
	registerPage(phonePage{Key: searchPage, Title: "Search", Icon: "magnifyingglass", Render: renderSearchPage})
}

// searchOmits are the results of the desktop that the phone leaves out though
// it has their page, or that are no page, by their ID, each with the reason.
var searchOmits = map[string]string{
	"act-new-tab":        "The phone has no window tabs.",
	"act-reopen-tab":     "The phone has no window tabs.",
	"act-toggle-sidebar": "The phone has no sidebar.",
	"act-sidebar-split":  "The phone has no sidebar.",
	"act-nav-pos":        "The phone has no sidebar.",
	"act-toggle-pane":    "The phone has no panes; the menu of a thread has what they show.",
	"act-open-shell":     "The phone has no terminal.",
	"act-open-diffs":     "It is about the thread on the screen, whose menu has Changes.",

	"set-general-external-editor": "The editor opens on the computer that runs the desktop app.",
	"set-projects-repos":          "not built yet",
	"set-projects-setup-scripts":  "not built yet",
	"set-projects-env-vars":       "not built yet",
}

// searchUI is what the page keeps while the phone is on one hub.
type searchUI struct {
	query *ui.Signal[string]
	focus bool // it was just opened, to type
}

func newSearchUI() *searchUI { return &searchUI{query: ui.NewSignal("")} }

// searchButton opens an empty search from the bar of a tab.
func searchButton(s *Shell) {
	navIconButton("mobile-search", "Search", func() {
		theme.Icon("magnifyingglass", IconNav, style.Palette.Text)
	}).OnClick(func() {
		mygo.Haptics.Selection()
		se := perHub(s, newSearchUI)
		se.query.Set("")
		se.focus = true
		s.openPage(searchPage, "")
	})
}

// resultOpener returns what a tap on a result does, or nil if the phone can't.
func (s *Shell) resultOpener(st *state.AppState, it shell.PaletteItem) func() {
	if searchOmits[it.ID] != "" {
		return nil
	}
	page := func(key, id string) func() {
		if findPage(key) == nil {
			return nil
		}
		return func() { s.openPage(key, id) }
	}
	switch it.ID {
	case "act-next-needs-you":
		return func() {
			from := "" // the chat that the search was opened from
			if n := len(s.trail); n > 0 {
				from = cmp.Or(s.trail[n-1].thread, s.trail[n-1].last)
			}
			if id := st.NextAttentionThreadID(from); id != "" {
				s.openNeedsYou(st, id)
			} else {
				s.setNeedsYouSheet(true) // it says that nothing does
			}
		}
	case "act-new-captain":
		return func() { openMobileNewCaptainSheet(st, s) }
	case "act-add-project":
		return func() { // for a new thread, where the phone has it
			s.startNewThread(st)
			s.ProjectSheetMode, s.ProjectSheetOpen = 1, true
			s.projectSheetSig.Set(true)
		}
	case "act-toggle-theme":
		return func() { // not the desktop's, which saves its sidebar too
			mode := "dark"
			if st.DarkMode {
				mode = "light"
			}
			st.SetThemeMode(mode)
			st.SavePreferences(st.Preferences)
		}
	}
	switch r := it.Route; r.Kind {
	case state.RouteThread:
		return func() { s.openNeedsYou(st, r.ID) }
	case state.RouteNew:
		return func() { s.startThreadWith(st, r.Query) }
	case state.RouteIssues:
		return func() { s.openTab(TabIssues) }
	case state.RouteIssueDetail:
		return func() {
			s.openTab(TabIssues)
			s.issues.open.Set(r.ID)
		}
	case state.RoutePullDetail:
		return page(pullsPage, r.ID)
	case state.RouteSettings:
		return page(settingsPage(r.Section), "")
	case state.RouteDrive:
		switch r.Section {
		case "memory":
			return page(memoryPage, "")
		case "skills", "mcp":
			tab := exploreInstalled
			if r.Section == "mcp" {
				tab = exploreServers
			}
			return func() {
				perHub(s, newExploreUI).tab.Set(tab)
				s.openPage(explorePage, "")
			}
		}
	}
	return page(string(it.Route.Kind), "")
}

func renderSearchPage(st *state.AppState, s *Shell, _ string) {
	se, scroll := perHub(s, newSearchUI), s.screenScroll(st)
	items := ui.NewMemoFunc(func() []shell.PaletteItem {
		_ = st.Track(state.DomainData, state.DomainThreads, state.DomainNav, state.DomainConnection)
		return shell.PaletteItems(st, se.query.Get(), func(it shell.PaletteItem) bool { return s.resultOpener(st, it) != nil })
	}, shell.SamePaletteItems)
	pulls.KeepListed(st)
	last := se.query.Peek()
	ui.Watch(se.query.Get, func(q, _ string) {
		if q != last { // and not on the way back to these results
			last = q
			scroll.ScrollTo(0, 0)
		}
	})

	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Padding(8, ScreenMargin, 0, ScreenMargin), style.NoShrink(true)).Children(func() {
			in := searchField("mobile-search-in", se.query, "Threads, issues, PRs, settings…", "Search")
			if se.focus {
				se.focus = false
				in.AutoFocus()
			}
			ui.Row().Style(style.Width(style.Fill), style.Gap(4)).Children(func() { // all four fit 320 points
				for _, f := range []struct{ key, label, access string }{
					{">", "Actions", "Toggle actions"}, {"kind:", "kind:", "Filter by kind"}, {"status:", "status:", "Filter by status"}, {"project:", "project:", "Filter by project"},
				} {
					ui.DynamicOn(func() bool {
						if f.key == ">" {
							return strings.HasPrefix(strings.TrimSpace(se.query.Get()), ">")
						}
						return slices.ContainsFunc(strings.Fields(strings.ToLower(se.query.Get())), func(w string) bool { return strings.HasPrefix(w, f.key) })
					}, func(on bool) {
						ChoiceChip("mobile-search-"+f.key, ChoiceChipSpec{Label: f.label, AccessLabel: f.access, Selected: on}).OnClick(func() {
							mygo.Haptics.Selection()
							q := se.query.Peek()
							next, from, to := shell.PaletteFilterEdit(q, f.key)
							in.ReplaceText(0, utf8.RuneCountInString(q), next)
							in.Focus()
							in.SetTextSelection(from, to)
						})
					})
				}
			})
		})
		ui.ScrollView().Key("mobile-search-results").TrackScroll(scroll).Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(8, ScreenMargin, 36, ScreenMargin), style.Gap(GroupGap)).Children(func() {
				ui.DynamicOnFunc(items.Get, func(all []shell.PaletteItem) {
					if len(all) == 0 {
						EmptyState(theme.EmptyStateSpec{Icon: "magnifyingglass", Title: "No matches", Body: "Try another search term, key:value filter (status:, kind:), or > for actions."})
					}
					for len(all) > 0 {
						n := slices.IndexFunc(all, func(it shell.PaletteItem) bool { return it.Category != all[0].Category })
						if n < 0 {
							n = len(all)
						}
						group := all[:n]
						all = all[n:]
						groupSection("search-"+group[0].Category, group[0].Category, "", func() {
							for _, it := range group {
								renderSearchResult(st, s, it)
							}
						})
					}
				}, shell.SamePaletteItems)
			})
		})
	})
}

func renderSearchResult(st *state.AppState, s *Shell, it shell.PaletteItem) {
	sub := it.Subtitle
	if it.Place != (state.HostPlace{}) {
		sub = strings.Trim(sub+" · "+it.Place.NamedLabel(), " ·")
	}
	GroupRow("search-"+it.ID, GroupRowSpec{
		Leading:  func() { IconTile(it.Icon, nil) },
		Title:    cmp.Or(it.Title, "Untitled thread"),
		Subtitle: sub,
		Chevron:  it.Route.Kind != "",
	}).OnClick(func() {
		mygo.Haptics.Selection()
		if open := s.resultOpener(st, it); open != nil {
			open()
		}
	})
}
