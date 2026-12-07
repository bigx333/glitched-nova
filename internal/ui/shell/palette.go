package shell

import (
	"fmt"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type paletteItem struct {
	ID       string
	Category string
	Title    string
	Subtitle string
	Icon     string
	Shortcut string
	Run      func()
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

		itemsMemo := ui.NewMemoFunc(func() []paletteItem {
			_ = st.Track(state.DomainData, state.DomainThreads, state.DomainNav, state.DomainPalette)
			return buildPaletteItemsForQuery(st, querySig.Get())
		}, func(a, b []paletteItem) bool {
			if len(a) != len(b) {
				return false
			}
			for i := range a {
				if a[i].ID != b[i].ID ||
					a[i].Category != b[i].Category ||
					a[i].Title != b[i].Title ||
					a[i].Subtitle != b[i].Subtitle ||
					a[i].Icon != b[i].Icon ||
					a[i].Shortcut != b[i].Shortcut {
					return false
				}
			}
			return true
		})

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
			fn := items[idx].Run
			st.CloseCommandPalette()
			if fn != nil {
				fn()
			}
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
				s.Width(620),
				s.MaxHeight(460),
				s.Overflow(s.Clip),
				theme.Enter(theme.EnterPop),
			).
			OverlayShortcut(0, ui.KeyDown, func() { moveSelection(1) }).
			OverlayShortcut(0, ui.KeyUp, func() { moveSelection(-1) }).
			OverlayShortcut(0, ui.KeyEnter, runSelected)

		// Search field: the palette's own edge is its border.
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
					theme.Icon(icon, theme.IconRow, s.Palette.TextMuted)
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
				inp.Style(s.Grow(1)).Key("cmdk-input").AutoFocus()
				st.CommandPalette.InputHandle = inp.Element

				theme.Keycap("ESC")
			})

		theme.Divider()

		// Results list
		hasItems := ui.NewMemo(func() bool { return len(itemsMemo.Get()) > 0 })
		ui.Show(hasItems, func() {
			ui.ScrollView().Key("cmdk-results").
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
								theme.Label(theme.Caption, it.Category, p.TextMuted).
									Style(s.Padding(theme.Space6, 10, theme.Space4, 10))
							}
							isSel := func() bool { return clampedIdx.Get() == i }
							fgFn := func() s.Color {
								cur := theme.Current()
								if isSel() {
									return cur.Text
								}
								return cur.TextSecondary
							}
							hovered := ui.NewSignal(false)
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
										cur := theme.Current()
										if isSel() {
											return cur.SurfaceElevated
										}
										if hovered.Get() {
											return cur.Hover
										}
										return s.Transparent
									}),
								).
								Label(it.Title).
								OnHover(func(in bool) { hovered.Set(in) })

							row.OnClick(func() {
								st.CloseCommandPalette()
								if it.Run != nil {
									it.Run()
								}
							})

							row.Children(func() {
								ui.DynamicOn(isSel, func(sel bool) {
									fg := p.TextSecondary
									if sel {
										fg = p.Text
									}
									theme.Icon(it.Icon, theme.IconRow, fg)
								})
								theme.Body.Apply(ui.Text(it.Title)).Style(s.TextColor(fgFn), s.SingleLine(true), s.Shrink(1))
								if it.Subtitle != "" {
									theme.Label(theme.Small, it.Subtitle, p.TextMuted).Style(s.SingleLine(true), s.Shrink(1))
								}
								ui.Box().Style(s.Grow(1))
								if it.Shortcut != "" {
									theme.Keycap(it.Shortcut)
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
			Style(s.Width(s.Fill), s.Height(36), s.Padding(0, theme.Space16), s.Align(s.Center), s.Gap(theme.Space12), s.NoShrink(true)).
			Children(func() {
				hint := func(key, label string) {
					ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space6)).Children(func() {
						theme.Keycap(key)
						theme.Label(theme.Small, label, s.Color{}).Style(s.SingleLine(true))
					})
				}
				hint("↑↓", "Navigate")
				hint("↵", "Open")
				hint(">", "Actions")
				theme.Label(theme.Small, "kind: status: project:", s.Palette.TextMuted).Style(s.SingleLine(true))
				ui.Box().Style(s.Grow(1))
				theme.Tabular(theme.Small.Apply(ui.Text(func() string {
					return fmt.Sprintf("%d results", len(itemsMemo.Get()))
				}))).Style(s.TextColor(func() s.Color { return pal.Get().TextFaint }), s.SingleLine(true))
			})
	})
}

type parsedQuery struct {
	actionsOnly bool
	filters     map[string]string
	terms       []string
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
		if k, v, ok := strings.Cut(tok, ":"); ok && k != "" && v != "" {
			pq.filters[strings.ToLower(k)] = strings.ToLower(v)
		} else {
			pq.terms = append(pq.terms, strings.ToLower(tok))
		}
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

func buildPaletteItemsForQuery(st *state.AppState, query string) []paletteItem {
	pq := parsePaletteQuery(query)
	kindFilter := pq.filters["kind"]
	statusFilter := pq.filters["status"]
	projectFilter := pq.filters["project"]

	var items []paletteItem
	attention := AttentionThreads(st)
	projNames := make(map[string]string, len(st.Projects))
	for _, pr := range st.Projects {
		projNames[pr.ID] = strings.ToLower(pr.Name)
	}

	// Quick compose action when user types a freeform prompt in search mode
	if !pq.actionsOnly && len(pq.terms) > 0 && kindFilter == "" {
		prompt := strings.Join(pq.terms, " ")
		items = append(items, paletteItem{
			ID:       "quick-new-thread",
			Category: "Quick start",
			Title:    "New thread: " + pq.rawText,
			Subtitle: "Start a local agent thread",
			Icon:     "square.and.pencil",
			Shortcut: "⌘N",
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
			items = append(items, paletteItem{
				ID:       "needs-you-" + tid,
				Category: "Needs you",
				Title:    title,
				Subtitle: ask,
				Icon:     icon,
				Run:      func() { st.OpenOrFocusThread(tid) },
			})
		}
	}

	// Actions (always available in ">" mode, and matched in search mode)
	if kindFilter == "" || kindFilter == "action" || kindFilter == "actions" {
		actions := []paletteItem{
			{
				ID: "act-next-needs-you", Category: "Actions", Title: "Jump to Next Needs You", Subtitle: needsYouCountSubtitle(len(attention)), Icon: "bell.badge", Shortcut: "⇧⌘U",
				Run: func() { jumpToNextNeedsYouWithFeedback(st) },
			},
			{
				ID: "act-new-thread", Category: "Actions", Title: "New Thread", Icon: "square.and.pencil", Shortcut: "⌘N",
				Run: func() { st.Navigate(state.Route{Kind: state.RouteNew}) },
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
				ID: "act-new-tab", Category: "Actions", Title: "New Window Tab", Icon: "plus", Shortcut: "⌘T",
				Run: func() { st.NewTab(state.Route{Kind: state.RouteNew}) },
			},
			{
				ID: "act-toggle-sidebar", Category: "Actions", Title: "Toggle Left Sidebar", Icon: "sidebar.left", Shortcut: "⌘B",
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
				ID: "act-reopen-tab", Category: "Actions", Title: "Reopen Closed Tab", Icon: "arrow.uturn.backward", Shortcut: "⇧⌘T",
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
				ID: "act-settings", Category: "Actions", Title: "Open Settings", Icon: "gearshape", Shortcut: "⌘,",
				Run: func() { st.Navigate(state.Route{Kind: state.RouteSettings, Section: "general"}) },
			},
		}
		if r := st.ActiveRoute(); r.Kind == state.RouteThread && r.ID != "" {
			tid := r.ID
			actions = append(actions,
				paletteItem{
					ID: "act-toggle-pane", Category: "Actions", Title: "Toggle Right Inspector Pane", Icon: "rectangle.split.2x1", Shortcut: "⌘\\",
					Run: func() { st.ToggleRightPane(tid) },
				},
				paletteItem{
					ID: "act-open-shell", Category: "Actions", Title: "Open Shell Terminal Pane", Icon: "terminal", Shortcut: "⌘J",
					Run: func() {
						st.OpenPaneTab(tid, "", state.PaneTab{Kind: state.PaneShell, Title: "Shell", Icon: "terminal", Closable: true})
					},
				},
				paletteItem{
					ID: "act-open-diffs", Category: "Actions", Title: "Open Diffs Pane", Icon: "doc.on.doc", Shortcut: "⌘D",
					Run: func() {
						st.OpenPaneTab(tid, "", state.PaneTab{Kind: state.PaneDiffs, Title: "Diffs", Icon: "doc.on.doc", Closable: true})
					},
				},
			)
		}
		for _, act := range actions {
			if fuzzyMatch(act.Title+" "+act.Subtitle, pq.terms) {
				items = append(items, act)
			}
		}
	}

	if pq.actionsOnly {
		return items
	}

	// Navigation Pages
	if kindFilter == "" || kindFilter == "nav" || kindFilter == "page" {
		for _, pg := range st.Sidebar.NavPages {
			p := pg
			if !fuzzyMatch(p.Label, pq.terms) {
				continue
			}
			items = append(items, paletteItem{
				ID:       "nav-" + p.ID,
				Category: "Navigation",
				Title:    p.Label,
				Icon:     p.Icon,
				Run:      func() { st.Navigate(state.Route{Kind: p.Route}) },
			})
		}
		quickNav := []struct {
			id       string
			title    string
			subtitle string
			icon     string
			search   string
			run      func()
		}{
			{
				id:       "nav-drive-memory",
				title:    "Drive · Memory",
				subtitle: "Agent memory topics & Markdown notes",
				icon:     "brain",
				search:   "drive memory topics notes",
				run:      func() { st.Navigate(state.Route{Kind: state.RouteDrive, Section: "memory"}) },
			},
			{
				id:       "nav-drive-skills",
				title:    "Drive · Skills",
				subtitle: "Installed SKILL.md modules & skills.sh directory",
				icon:     "sparkles",
				search:   "drive skills skill.md skills.sh explore",
				run:      func() { st.Navigate(state.Route{Kind: state.RouteDrive, Section: "skills"}) },
			},
			{
				id:       "nav-drive-mcp",
				title:    "Drive · MCP Servers",
				subtitle: "Local stdio / HTTP / SSE MCP servers & starter templates",
				icon:     "bolt",
				search:   "drive mcp servers tools plugins explore",
				run:      func() { st.Navigate(state.Route{Kind: state.RouteDrive, Section: "mcp"}) },
			},
			{
				id:       "nav-themes",
				title:    "Themes (Settings → Appearance)",
				subtitle: "Color presets & custom palette",
				icon:     "paintbrush",
				search:   "themes presets custom colors palette appearance settings",
				run: func() {
					st.Sidebar.ActiveSettingsSection = "appearance"
					st.Navigate(state.Route{Kind: state.RouteSettings, Section: "appearance"})
				},
			},
		}
		for _, qn := range quickNav {
			q := qn
			if !fuzzyMatch(q.title+" "+q.subtitle+" "+q.search, pq.terms) {
				continue
			}
			items = append(items, paletteItem{
				ID:       q.id,
				Category: "Navigation",
				Title:    q.title,
				Subtitle: q.subtitle,
				Icon:     q.icon,
				Run:      q.run,
			})
		}
	}

	// Threads
	if kindFilter == "" || kindFilter == "thread" || kindFilter == "threads" {
		for _, th := range st.Threads {
			if th.Archived || shownInNeedsYou[th.ID] {
				continue
			}
			if statusFilter != "" && strings.ToLower(string(th.Status)) != statusFilter {
				continue
			}
			if projectFilter != "" && !strings.Contains(projNames[th.ProjectID], projectFilter) {
				continue
			}
			if !fuzzyMatch(th.Title+" "+th.Code+" "+th.Branch, pq.terms) {
				continue
			}
			tid := th.ID
			sub := string(th.Status)
			if th.Branch != "" {
				sub = th.Branch + " · " + sub
			}
			items = append(items, paletteItem{
				ID:       "thr-" + tid,
				Category: "Threads",
				Title:    th.Title,
				Subtitle: sub,
				Icon:     "bubble.left.and.bubble.right",
				Run:      func() { st.OpenOrFocusThread(tid) },
			})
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
			items = append(items, paletteItem{
				ID:       "iss-" + id,
				Category: "Issues",
				Title:    strings.TrimSpace(code + " " + is.Title),
				Icon:     "circle.inset.filled",
				Run:      func() { st.Navigate(state.Route{Kind: state.RouteIssueDetail, ID: id}) },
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
			items = append(items, paletteItem{
				ID:       "pr-" + prID,
				Category: "Pull requests",
				Title:    fmt.Sprintf("#%d %s", pr.Number, pr.Title),
				Subtitle: pr.RepoFullName,
				Icon:     "arrow.triangle.pull",
				Run:      func() { st.Navigate(state.Route{Kind: state.RoutePullDetail, ID: prID}) },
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
				items = append(items, paletteItem{
					ID:       "set-" + r.Section + "-" + r.RowID,
					Category: "Settings",
					Title:    r.Title,
					Subtitle: secTitle,
					Icon:     sec.Icon,
					Run: func() {
						st.Sidebar.ActiveSettingsSection = r.Section
						st.Navigate(state.Route{Kind: state.RouteSettings, Section: r.Section, SubPath: r.RowID})
					},
				})
			}
		}
	}

	const maxItems = 40
	if len(items) > maxItems {
		items = items[:maxItems]
	}
	return items
}
