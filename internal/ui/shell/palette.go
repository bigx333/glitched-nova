package shell

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/hostplace"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// PaletteItem is a result of the search, in the desktop's palette and on the
// phone. Route says where it leads, if it leads somewhere. Run is what the
// desktop does instead of going there.
type PaletteItem struct {
	ID       string
	Category string
	Title    string
	Subtitle string
	Icon     string
	Shortcut string
	Place    state.HostPlace // where a thread runs, or zero if that needs no mark
	Route    state.Route
	Run      func()
	parent   string // of a subagent, the thread it is listed below
}

func (it PaletteItem) open(st *state.AppState) {
	switch {
	case it.Run != nil:
		it.Run()
	case it.Route.Kind == state.RouteThread:
		st.OpenOrFocusThread(it.Route.ID)
	default:
		st.Navigate(it.Route)
	}
}

// SamePaletteItems says that two results look the same.
func SamePaletteItems(a, b []PaletteItem) bool {
	return slices.EqualFunc(a, b, func(a, b PaletteItem) bool {
		return a.ID == b.ID && a.Category == b.Category && a.Title == b.Title && a.Subtitle == b.Subtitle &&
			a.Icon == b.Icon && a.Place == b.Place && a.Shortcut == b.Shortcut
	})
}

func markedPlace(st *state.AppState, th protocol.Thread) state.HostPlace {
	if place, marked := st.ThreadPlace(th); marked {
		return place
	}
	return state.HostPlace{}
}

// CommandPalette renders Nova's Cmd+K modal overlay with fuzzy search across
// threads, captains, issues, PRs, automations, settings rows, navigation, and
// ">" action mode, plus structured key:value filter tokens and quick New Thread.
func CommandPalette(st *state.AppState) {
	open := ui.NewSignal(st != nil && st.CommandPalette.Open)
	ui.Watch(func() bool {
		_ = st.Track(state.DomainPalette)
		return st != nil && st.CommandPalette.Open
	}, func(v, _ bool) {
		open.Set(v)
	})
	ui.Watch(open.Get, func(isOpen, wasOpen bool) {
		if !isOpen && wasOpen && st != nil && st.CommandPalette.Open {
			st.CloseCommandPalette()
		}
	})

	theme.CoverWhile(open)
	ui.DialogBase(open, func(backdrop, panel ui.Element) {
		if st == nil {
			return
		}
		querySig := ui.NewSignal(st.CommandPalette.Query)
		selectedIdx := ui.NewSignal(st.CommandPalette.SelectedIndex)

		ui.Watch(func() string {
			_ = st.Track(state.DomainPalette)
			return st.CommandPalette.Query
		}, func(q, _ string) {
			if querySig.Peek() != q {
				querySig.Set(q)
			}
		})
		ui.Watch(func() int {
			_ = st.Track(state.DomainPalette)
			return st.CommandPalette.SelectedIndex
		}, func(idx, _ int) {
			if selectedIdx.Peek() != idx {
				selectedIdx.Set(idx)
			}
		})
		ui.Watch(querySig.Get, func(q, prev string) {
			if st.CommandPalette.Query != q {
				st.CommandPalette.Query = q
				selectedIdx.Set(0)
				st.CommandPalette.SelectedIndex = 0
				if strings.HasPrefix(strings.TrimSpace(q), ">") {
					st.CommandPalette.Mode = state.CmdModeActions
				} else {
					st.CommandPalette.Mode = state.CmdModeSearch
				}
			}
		})

		itemsMemo := ui.NewMemoFunc(func() []PaletteItem {
			_ = st.Track(state.DomainData, state.DomainThreads, state.DomainNav, state.DomainPalette, state.DomainConnection)
			return buildPaletteItemsForQuery(st, querySig.Get())
		}, SamePaletteItems)

		clampedIdx := ui.NewMemo(func() int {
			n := len(itemsMemo.Get())
			if n == 0 {
				return 0
			}
			idx := selectedIdx.Get()
			if idx < 0 {
				return 0
			}
			if idx >= n {
				return n - 1
			}
			return idx
		})

		runSelected := func() {
			if !st.CommandPalette.Open {
				return
			}
			items := itemsMemo.Peek()
			if len(items) == 0 {
				return
			}
			idx := clampedIdx.Peek()
			if idx < 0 || idx >= len(items) {
				return
			}
			st.CloseCommandPalette()
			st.ByKeyboard(func() { items[idx].open(st) })
		}

		moveSelection := func(delta int) {
			items := itemsMemo.Peek()
			if len(items) == 0 {
				return
			}
			n := len(items)
			next := (clampedIdx.Peek() + delta%n + n) % n
			selectedIdx.Set(next)
			st.CommandPalette.SelectedIndex = next
		}

		pal := watchPalette(st)
		backdrop.Style(
			s.Background(func() s.Color { return pal.Get().Scrim }),
			s.Justify(s.Start),
			s.Align(s.Center),
			s.Padding(72, theme.Space16, theme.Space16, theme.Space16),
		)

		theme.ModalSurface(panel, theme.Palette{}).
			Key("cmdk-dialog").
			Style(
				s.Width(654),
				s.MaxHeight(474),
				s.Overflow(s.Clip),
				theme.Enter(theme.EnterPop),
			).
			OverlayShortcut(0, ui.KeyDown, func() { moveSelection(1) }).
			OverlayShortcut(0, ui.KeyUp, func() { moveSelection(-1) }).
			OverlayShortcut(0, ui.KeyEnter, runSelected)

		var input *ui.TextInputElement
		// The search edge picks up the same accent as the composer.
		theme.WorkingGlow(panel, false, theme.ModalRadius, s.Color{}, querySig.Get)
		ui.Row().Key("cmdk-header").
			Style(s.Width(s.Fill), s.Height(48), s.Padding(0, theme.Space16), s.Align(s.Center), s.Gap(10), s.NoShrink(true)).
			Children(func() {
				isActionMode := func() bool {
					return strings.HasPrefix(strings.TrimSpace(querySig.Get()), ">")
				}
				ui.DynamicOn(func() string {
					if isActionMode() {
						return "chevron.right"
					}
					return "magnifyingglass"
				}, func(icon string) {
					theme.Icon(icon, 18, s.Palette.Accent)
				})

				inp := theme.Field(querySig, theme.FieldSpec{Bare: true, Size: theme.SizeLarge}).
					Placeholder("Search threads, issues, PRs, settings, or type > for actions...").
					OnSubmit(runSelected).
					OnTextKey(func(k ui.TextKey) bool {
						switch k.Key {
						case ui.KeyDown:
							moveSelection(1)
							return true
						case ui.KeyUp:
							moveSelection(-1)
							return true
						}
						return false
					})
				input = inp
				inp.Style(s.Grow(1), s.FontSize(14)).Key("cmdk-input").AutoFocus()
				st.CommandPalette.InputHandle = inp.Element

				ui.Show(func() bool { return querySig.Get() != "" }, func() {
					theme.SurfaceRow(theme.Roles.Popover).Children(func() {
						theme.Button("cmdk-clear", theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "xmark.circle", Tooltip: "Clear search"}).OnClick(func() {
							input.ReplaceText(0, utf8.RuneCountInString(querySig.Peek()), "")
							input.Focus()
						})
					})
				})
				theme.Keycap("ESC")
			})

		theme.Divider()

		// Results list
		hasItems := ui.NewMemo(func() bool { return len(itemsMemo.Get()) > 0 })
		ui.Show(hasItems, func() {
			results := ui.ScrollView().Key("cmdk-results").Role(ui.RoleListBox).Label("Search results")
			results.
				Style(s.Grow(1), s.Width(s.Fill), s.Padding(theme.Space6), s.Gap(1)).
				Children(func() {
					ui.Dynamic(func() {
						_ = st.Track(state.DomainTheme)
						items := itemsMemo.Get()
						p := theme.Current()
						lastCat := ""
						for idx, item := range items {
							it := item
							i := idx
							if it.Category != lastCat {
								if lastCat != "" {
									ui.Box().Style(s.Height(theme.Space4), s.NoShrink(true))
								}
								lastCat = it.Category
								theme.Label(theme.Readout, it.Category, resultColor(it.Category, p)).
									Style(s.Padding(theme.Space6, 10, theme.Space4, 10))
							}
							isSel := func() bool { return clampedIdx.Get() == i }
							fgFn := func() s.Color {
								cur := pal.Get()
								if isSel() {
									return cur.Text
								}
								return cur.TextSecondary
							}
							hovered := ui.NewSignal(false)
							access := it.Title
							if it.Place != (state.HostPlace{}) {
								access += ", " + it.Place.Description()
							}
							row := ui.ButtonBase().Key("cmdk-row-"+it.ID).
								Style(
									s.Width(s.Fill),
									s.Height(36),
									s.Padding(0, 10),
									s.Radius(theme.RowRadius),
									s.Align(s.Center),
									s.Gap(10),
									s.NoShrink(true),
									s.Background(func() s.Color {
										cur := pal.Get()
										if isSel() {
											return cur.Active
										}
										if hovered.Get() {
											return cur.Hover
										}
										return s.Transparent
									}),
								).
								Label(access).Role(ui.RoleOption).Checked(isSel).
								OnHover(func(in bool) { hovered.Set(in) })

							// Keep the keyboard selection visible, including wraparound.
							ui.Watch(isSel, func(sel, _ bool) {
								if !sel {
									return
								}
								input.ActiveDescendant(row)
								if i == 0 {
									results.ScrollTo(0, 0)
								} else {
									row.ScrollIntoView(ui.ScrollIntoViewOptions{})
								}
							})
							row.OnClick(func() {
								st.CloseCommandPalette()
								st.ByKeyboard(func() { it.open(st) })
							})

							row.Children(func() {
								ui.DynamicOn(isSel, func(sel bool) {
									fg := p.TextSecondary
									if sel {
										fg = resultColor(it.Category, p)
									}
									theme.Icon(it.Icon, theme.IconRow, fg)
								})
								theme.BodyStrong.Apply(ui.Text(it.Title)).Style(s.TextColor(fgFn), s.SingleLine(true), s.Shrink(1), s.MinWidth(0))
								if it.Subtitle != "" {
									theme.Label(theme.Small, it.Subtitle, p.TextMuted).Style(s.SingleLine(true), s.Shrink(1), s.MaxWidth(258)).Tooltip(it.Subtitle)
								}
								ui.Box().Style(s.Grow(1))
								if it.Place != (state.HostPlace{}) {
									hostplace.Chip(it.Place)
								}
								if it.Shortcut != "" {
									theme.Keycap(it.Shortcut)
								} else {
									ui.Show(isSel, func() { theme.Icon("return", 12, p.AccentInk) })
								}
							})
						}
					})
				})
		}, func() {
			theme.EmptyState("magnifyingglass", "No matches", "Try another search term, key:value filter (status:, kind:), or > for actions.", nil)
		})

		theme.Divider()

		// Footer hint bar
		ui.Row().Key("cmdk-footer").
			Style(s.Width(s.Fill), s.Height(38), s.Padding(0, theme.Space12), s.Align(s.Center), s.Gap(theme.Space8), s.NoShrink(true), s.Background(func() s.Color { return pal.Get().Card })).
			Children(func() {
				hint := func(key, label string) {
					ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space6)).Children(func() {
						theme.Keycap(key)
						theme.Label(theme.Small, label, s.Color{}).Style(s.SingleLine(true))
					})
				}
				hint("↑↓", "Navigate")
				hint("↵", "Open")
				for _, token := range []string{">", "kind:", "status:", "project:"} {
					key := token
					name := "Filter by " + strings.TrimSuffix(key, ":")
					if key == ">" {
						name = "Toggle actions"
					}
					theme.ButtonFrame("cmdk-filter-"+key, theme.ButtonGhost, theme.SizeCompact, false).
						Style(s.Padding(0, theme.Space4)).
						Label(name).Tooltip(name).
						OnClick(func() {
							q := querySig.Peek()
							next, lo, hi := PaletteFilterEdit(q, key)
							input.ReplaceText(0, utf8.RuneCountInString(q), next)
							input.Focus()
							input.SetTextSelection(lo, hi)
						}).Children(func() {
						if key == ">" {
							hint(">", "Actions")
							return
						}
						theme.Readout.Apply(ui.Text(key)).Style(s.SingleLine(true))
					})
				}
				ui.Box().Style(s.Grow(1))
				theme.Tabular(theme.Readout.Apply(ui.Text(func() string {
					if len(itemsMemo.Get()) == 1 {
						return "1 result"
					}
					return fmt.Sprintf("%d results", len(itemsMemo.Get()))
				}))).Style(s.TextColor(func() s.Color { return pal.Get().TextFaint }), s.SingleLine(true))
			})
	})
}

// PaletteFilterEdit is the query after a click on a filter: ready to enter a
// value, or with its current value selected for replacement. MyGo selection
// offsets are runes, including in project names.
func PaletteFilterEdit(query, key string) (text string, start, end int) {
	if key == ">" {
		text = strings.TrimSpace(query)
		if strings.HasPrefix(text, ">") {
			text = strings.TrimLeft(strings.TrimPrefix(text, ">"), " ")
		} else {
			text = "> " + text
		}
		n := utf8.RuneCountInString(text)
		return text, n, n
	}
	text = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(query), ">"))
	offset := 0
	for _, token := range strings.Fields(text) {
		i := offset + strings.Index(text[offset:], token)
		offset = i + len(token)
		if strings.HasPrefix(strings.ToLower(token), key) {
			return text, utf8.RuneCountInString(text[:i]) + len(key), utf8.RuneCountInString(text[:offset])
		}
	}
	if text != "" {
		text += " "
	}
	text += key
	n := utf8.RuneCountInString(text)
	return text, n, n
}

func resultColor(category string, p theme.Palette) s.Color {
	switch category {
	case "Needs you":
		return p.WarningInk
	case "Issues":
		return p.Tint(p.Progress).Ink
	case "Pull requests":
		return p.SuccessInk
	case "Threads", "Navigation":
		return p.InfoInk
	default:
		return p.AccentInk
	}
}

type parsedQuery struct {
	actionsOnly bool
	filters     map[string]string
	terms       []string
	words       []string // the terms as they were typed
	rawText     string
}

func parsePaletteQuery(raw string) parsedQuery {
	trimmed := strings.TrimSpace(raw)
	pq := parsedQuery{
		filters: make(map[string]string),
		rawText: trimmed,
	}
	if strings.HasPrefix(trimmed, ">") {
		pq.actionsOnly = true
		trimmed = strings.TrimSpace(strings.TrimPrefix(trimmed, ">"))
	}
	for _, tok := range strings.Fields(trimmed) {
		k, v, ok := strings.Cut(tok, ":")
		k = strings.ToLower(k)
		// Other words with a colon are words: an address, main.go:12.
		if ok && v != "" && (k == "kind" || k == "status" || k == "project") {
			pq.filters[k] = strings.ToLower(v)
			continue
		}
		pq.terms = append(pq.terms, strings.ToLower(tok))
		pq.words = append(pq.words, tok)
	}
	return pq
}

func fuzzyMatch(haystack string, terms []string) bool {
	if len(terms) == 0 {
		return true
	}
	low := strings.ToLower(haystack)
	for _, term := range terms {
		if strings.Contains(low, term) {
			continue
		}
		if !subsequenceMatch(low, term) {
			return false
		}
	}
	return true
}

func subsequenceMatch(hay, needle string) bool {
	if needle == "" {
		return true
	}
	ni := 0
	for i := 0; i < len(hay) && ni < len(needle); i++ {
		if hay[i] == needle[ni] {
			ni++
		}
	}
	return ni == len(needle)
}

func buildPaletteItemsForQuery(st *state.AppState, query string) []PaletteItem {
	return PaletteItems(st, query, func(PaletteItem) bool { return true })
}

// PaletteItems finds what matches the query, in the order it is shown. It leaves
// out what the app can't open.
func PaletteItems(st *state.AppState, query string, can func(PaletteItem) bool) []PaletteItem {
	pq := parsePaletteQuery(query)
	kindFilter := pq.filters["kind"]
	statusFilter := pq.filters["status"]
	projectFilter := pq.filters["project"]

	var items []PaletteItem
	add := func(it PaletteItem) {
		if can(it) {
			items = append(items, it)
		}
	}
	attention := AttentionThreads(st)
	projNames := make(map[string]string, len(st.Projects))
	for _, pr := range st.Projects {
		projNames[pr.ID] = strings.ToLower(pr.Name)
	}

	// Quick compose action when user types a freeform prompt in search mode
	if !pq.actionsOnly && len(pq.terms) > 0 && kindFilter == "" {
		prompt := strings.Join(pq.words, " ")
		add(PaletteItem{
			ID:       quickNewThread,
			Category: "Quick start",
			Title:    "New thread: " + pq.rawText,
			Subtitle: "Start a local agent thread",
			Icon:     "square.and.pencil",
			Shortcut: shortcutLabel(st, "thread.new"),
			Route:    state.Route{Kind: state.RouteNew, Query: prompt},
			Run: func() {
				st.CommandPalette.ComposeDraft = prompt
				st.Navigate(state.Route{Kind: state.RouteNew, Query: prompt})
			},
		})
	}

	// High-priority "Needs you" queue (waiting Captains & threads for instant jump)
	shownInNeedsYou := make(map[string]bool, len(attention))
	if !pq.actionsOnly && len(attention) > 0 &&
		(kindFilter == "" || kindFilter == "thread" || kindFilter == "threads" || kindFilter == "needs-you" || kindFilter == "attention") {
		for _, th := range attention {
			if statusFilter != "" &&
				strings.ToLower(string(th.Status)) != statusFilter &&
				statusFilter != "waiting" &&
				statusFilter != "needs-you" {
				continue
			}
			if projectFilter != "" && !strings.Contains(projNames[th.ProjectID], projectFilter) {
				continue
			}
			ask := st.AttentionLabel(th)
			title := needsYouDisplayTitle(th)
			if !fuzzyMatch(title+" "+th.Code+" "+th.Branch+" "+ask+" needs you", pq.terms) {
				continue
			}
			tid := th.ID
			icon := "bell.badge"
			if isCaptainThread(st, th) {
				icon = "sparkles"
			}
			shownInNeedsYou[tid] = true
			add(PaletteItem{
				ID:       "needs-you-" + tid,
				Category: "Needs you",
				Title:    title,
				Subtitle: ask,
				Icon:     icon,
				Place:    markedPlace(st, th),
				Route:    state.Route{Kind: state.RouteThread, ID: tid},
			})
		}
	}

	// Actions (always available in ">" mode, and matched in search mode)
	if kindFilter == "" || kindFilter == "action" || kindFilter == "actions" {
		actions := []PaletteItem{
			{
				ID: "act-next-needs-you", Category: "Actions", Title: "Jump to Next Needs You", Subtitle: needsYouCountSubtitle(len(attention)), Icon: "bell.badge", Shortcut: shortcutLabel(st, "thread.nextNeedsYou"),
				Run: func() { jumpToNextNeedsYouWithFeedback(st) },
			},
			{
				ID: "act-new-thread", Category: "Actions", Title: "New Thread", Icon: "square.and.pencil", Shortcut: shortcutLabel(st, "thread.new"),
				Route: state.Route{Kind: state.RouteNew},
			},
			{
				ID: "act-new-captain", Category: "Actions", Title: "New Captain", Subtitle: "Launch a persistent Captain", Icon: "sparkles",
				Run: func() { st.OpenNewCaptainModal() },
			},
			{
				ID: "act-add-project", Category: "Actions", Title: "Add Project", Subtitle: "Search GitHub, pick a folder, or clone a repo", Icon: "folder.badge.plus",
				Run: func() { st.OpenAddProjectModal("", "", nil) },
			},
			{
				ID: "act-new-tab", Category: "Actions", Title: "New Window Tab", Icon: "plus", Shortcut: shortcutLabel(st, "tab.new"),
				Run: func() { st.NewTab(state.Route{Kind: state.RouteNew}) },
			},
			{
				ID: "act-toggle-sidebar", Category: "Actions", Title: "Toggle Left Sidebar", Icon: "sidebar.left", Shortcut: shortcutLabel(st, "sidebar.toggle"),
				Run: func() { st.ToggleSidebar() },
			},
			{
				ID: "act-toggle-theme", Category: "Actions", Title: "Toggle Light / Dark Mode", Icon: "paintbrush",
				Run: func() {
					if st.DarkMode {
						st.SetThemeMode("light")
					} else {
						st.SetThemeMode("dark")
					}
					persistShellLayoutPrefs(st)
				},
			},
			{
				ID: "act-reopen-tab", Category: "Actions", Title: "Reopen Closed Tab", Icon: "arrow.uturn.backward", Shortcut: shortcutLabel(st, "tab.reopen"),
				Run: func() { st.ReopenClosedTab() },
			},
			{
				ID: "act-sidebar-split", Category: "Actions", Title: "Switch Sidebar Hybrid / Split Mode", Icon: "rectangle.split.2x1",
				Run: func() {
					if st.Sidebar.Mode == state.SidebarSplit {
						st.Sidebar.Mode = state.SidebarHybrid
					} else {
						st.Sidebar.Mode = state.SidebarSplit
					}
					st.Touch(state.DomainSidebar)
					persistShellLayoutPrefs(st)
				},
			},
			{
				ID: "act-nav-pos", Category: "Actions", Title: "Toggle Sidebar Pages Top / Bottom", Icon: "rectangle.split.1x2",
				Run: func() {
					if st.Sidebar.NavPosition == state.NavTop {
						st.Sidebar.NavPosition = state.NavBottom
					} else {
						st.Sidebar.NavPosition = state.NavTop
					}
					st.Touch(state.DomainSidebar)
					persistShellLayoutPrefs(st)
				},
			},
			{
				ID: "act-settings", Category: "Actions", Title: "Open Settings", Icon: "gearshape", Shortcut: shortcutLabel(st, "settings.open"),
				Route: state.Route{Kind: state.RouteSettings, Section: "general"},
			},
		}
		if r := st.ActiveRoute(); r.Kind == state.RouteThread && r.ID != "" {
			tid := r.ID
			actions = append(actions,
				PaletteItem{
					ID: "act-toggle-pane", Category: "Actions", Title: "Toggle Right Inspector Pane", Icon: "rectangle.split.2x1", Shortcut: shortcutLabel(st, "pane.toggle"),
					Run: func() { st.ToggleRightPane(tid) },
				},
				PaletteItem{
					ID: "act-open-shell", Category: "Actions", Title: "Open Shell Terminal Pane", Icon: "terminal", Shortcut: shortcutLabel(st, "shell.focus"),
					Run: func() {
						st.FocusShell(tid)
					},
				},
				PaletteItem{
					ID: "act-open-diffs", Category: "Actions", Title: "Open Diffs Pane", Icon: "doc.on.doc", Shortcut: shortcutLabel(st, "diffs.open"),
					Run: func() {
						st.OpenPaneTab(tid, "", state.PaneTab{Kind: state.PaneDiffs, Title: "Diffs", Icon: "doc.on.doc", Closable: true})
					},
				},
			)
		}
		for _, act := range actions {
			if fuzzyMatch(act.Title+" "+act.Subtitle, pq.terms) {
				add(act)
			}
		}
	}

	if pq.actionsOnly {
		return byName(items, pq.words)
	}

	// Navigation Pages
	if kindFilter == "" || kindFilter == "nav" || kindFilter == "page" {
		for _, pg := range st.Sidebar.NavPages {
			p := pg
			if !fuzzyMatch(p.Label, pq.terms) {
				continue
			}
			add(PaletteItem{
				ID:       "nav-" + p.ID,
				Category: "Navigation",
				Title:    p.Label,
				Icon:     p.Icon,
				Route:    state.Route{Kind: p.Route},
			})
		}
		quickNav := []struct {
			id       string
			title    string
			subtitle string
			icon     string
			search   string
			route    state.Route
		}{
			{
				id:       "nav-drive-memory",
				title:    "Drive · Memory",
				subtitle: "Agent memory topics & Markdown notes",
				icon:     "brain",
				search:   "drive memory topics notes",
				route:    state.Route{Kind: state.RouteDrive, Section: "memory"},
			},
			{
				id:       "nav-drive-skills",
				title:    "Drive · Skills",
				subtitle: "Installed SKILL.md modules & skills.sh directory",
				icon:     "sparkles",
				search:   "drive skills skill.md skills.sh explore",
				route:    state.Route{Kind: state.RouteDrive, Section: "skills"},
			},
			{
				id:       "nav-drive-mcp",
				title:    "Drive · MCP Servers",
				subtitle: "Local stdio / HTTP / SSE MCP servers & starter templates",
				icon:     "bolt",
				search:   "drive mcp servers tools plugins explore",
				route:    state.Route{Kind: state.RouteDrive, Section: "mcp"},
			},
			{
				id:       "nav-themes",
				title:    "Themes (Settings → Appearance)",
				subtitle: "Color presets & custom palette",
				icon:     "paintbrush",
				search:   "themes presets custom colors palette appearance settings",
				route:    state.Route{Kind: state.RouteSettings, Section: "appearance"},
			},
		}
		for _, qn := range quickNav {
			q := qn
			if !fuzzyMatch(q.title+" "+q.subtitle+" "+q.search, pq.terms) {
				continue
			}
			add(PaletteItem{
				ID:       q.id,
				Category: "Navigation",
				Title:    q.title,
				Subtitle: q.subtitle,
				Icon:     q.icon,
				Route:    q.route,
			})
		}
	}

	// Threads
	if kindFilter == "" || kindFilter == "thread" || kindFilter == "threads" {
		subagents := st.SubagentSearch(strings.Join(pq.terms, " "), statusFilter)
		for _, th := range st.Threads {
			if th.Archived {
				continue
			}
			if projectFilter != "" && !strings.Contains(projNames[th.ProjectID], projectFilter) {
				continue
			}
			found := slices.DeleteFunc(subagents(th), func(sub state.NestedSubagent) bool { return shownInNeedsYou[sub.ID] })
			if len(found) == 0 && ((statusFilter != "" && strings.ToLower(string(th.Status)) != statusFilter) || !fuzzyMatch(th.Title+" "+th.Code+" "+th.Branch, pq.terms)) {
				continue
			}
			tid := th.ID
			sub := state.StatusLabel(th.Status)
			if th.Branch != "" {
				sub = th.Branch + " · " + sub
			}
			if !shownInNeedsYou[tid] {
				add(PaletteItem{
					ID:       "thr-" + tid,
					Category: "Threads",
					Title:    th.Title,
					Subtitle: sub,
					Icon:     "bubble.left.and.bubble.right",
					Place:    markedPlace(st, th),
					Route:    state.Route{Kind: state.RouteThread, ID: tid},
				})
			}
			for _, sub := range found { // below their thread
				add(PaletteItem{
					ID:       "sub-" + sub.ID,
					Category: "Threads",
					Title:    sub.Title,
					Subtitle: "Subagent of " + th.Title,
					parent:   tid,
					Icon:     "arrow.turn.down.right",
					Place:    markedPlace(st, sub.Thread),
					Route:    state.Route{Kind: state.RouteThread, ID: sub.ID},
				})
			}
		}
	}

	// Issues
	if kindFilter == "" || kindFilter == "issue" || kindFilter == "issues" {
		for _, is := range st.Issues {
			if !fuzzyMatch(is.Code+" "+is.Title, pq.terms) {
				continue
			}
			id := is.ID
			code := is.Code
			add(PaletteItem{
				ID:       "iss-" + id,
				Category: "Issues",
				Title:    strings.TrimSpace(code + " " + is.Title),
				Icon:     "circle.inset.filled",
				Route:    state.Route{Kind: state.RouteIssueDetail, ID: id},
			})
		}
	}

	// Pull Requests
	if kindFilter == "" || kindFilter == "pr" || kindFilter == "pull" || kindFilter == "pulls" {
		for _, pr := range st.Pulls {
			if !fuzzyMatch(fmt.Sprintf("#%d %s %s", pr.Number, pr.Title, pr.HeadBranch), pq.terms) {
				continue
			}
			prID := pr.ID
			add(PaletteItem{
				ID:       "pr-" + prID,
				Category: "Pull requests",
				Title:    fmt.Sprintf("#%d %s", pr.Number, pr.Title),
				Subtitle: pr.RepoFullName,
				Icon:     "arrow.triangle.pull",
				Route:    state.Route{Kind: state.RoutePullDetail, ID: prID},
			})
		}
	}

	// Settings Rows
	if kindFilter == "" || kindFilter == "settings" || kindFilter == "setting" {
		for _, sec := range SettingsCatalog() {
			for _, row := range sec.Rows {
				if !fuzzyMatch(sec.Title+" "+row.Title+" "+row.Keywords, pq.terms) {
					continue
				}
				r := row
				secTitle := sec.Title
				add(PaletteItem{
					ID:       "set-" + r.Section + "-" + r.RowID,
					Category: "Settings",
					Title:    r.Title,
					Subtitle: secTitle,
					Icon:     sec.Icon,
					Route:    state.Route{Kind: state.RouteSettings, Section: r.Section, SubPath: r.RowID},
				})
			}
		}
	}

	items = byName(items, pq.words)
	const maxItems = 40
	if len(items) > maxItems {
		items = items[:maxItems]
	}
	return items
}

const quickNewThread = "quick-new-thread"

// startsAWord reports whether part is in text at the start of a word.
func startsAWord(text, part string) bool {
	for from := 0; ; {
		i := strings.Index(text[from:], part)
		if i < 0 {
			return false
		}
		if i += from; i == 0 {
			return true
		}
		if r, _ := utf8.DecodeLastRuneInString(text[:i]); !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return true
		}
		_, n := utf8.DecodeRuneInString(text[i:])
		from = i + n
	}
}

// byName puts what is called just that first, then what starts with it, then
// what has a word that starts with it, and leaves the rest in its order. Subagents stay below their thread.
func byName(items []PaletteItem, words []string) []PaletteItem {
	name := strings.ToLower(strings.Join(words, " "))
	if name == "" {
		return items
	}
	rank := func(it PaletteItem) int {
		title := strings.ToLower(strings.TrimSpace(it.Title))
		if it.ID == quickNewThread {
			return 3 // It has the words because they were typed.
		}
		best := 3
		names := []string{title}
		if it.Category == "Issues" || it.Category == "Pull requests" { // Their number comes first.
			number, rest, _ := strings.Cut(title, " ")
			names = append(names, rest, number, strings.TrimPrefix(number, "#"))
		}
		for _, n := range names {
			if n == name {
				return 0
			}
			if strings.HasPrefix(n, name) {
				best = min(best, 1)
			} else if startsAWord(n, name) {
				best = min(best, 2)
			}
		}
		return best
	}
	type group struct {
		thread string
		items  []PaletteItem
		rank   int
	}
	var groups []group
	for _, it := range items {
		if n := len(groups); n > 0 && it.parent != "" && groups[n-1].thread == it.parent {
			g := &groups[n-1]
			g.items, g.rank = append(g.items, it), min(g.rank, rank(it))
			continue
		}
		thread := it.parent
		if it.Route.Kind == state.RouteThread && thread == "" {
			thread = it.Route.ID
		}
		groups = append(groups, group{thread, []PaletteItem{it}, rank(it)})
	}
	slices.SortStableFunc(groups, func(a, b group) int { return a.rank - b.rank })
	items = items[:0:0]
	for _, g := range groups {
		items = append(items, g.items...)
	}
	return items
}
