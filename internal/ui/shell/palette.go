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
func CommandPalette(st *state.AppState) ui.Element {
	c := ui.Current()
	if !st.CommandPalette.Open {
		return ui.Element{}
	}

	p := theme.Current()
	items := buildPaletteItems(st)

	if st.CommandPalette.SelectedIndex >= len(items) {
		st.CommandPalette.SelectedIndex = max(len(items)-1, 0)
	}
	if st.CommandPalette.SelectedIndex < 0 {
		st.CommandPalette.SelectedIndex = 0
	}

	var toExecute func()

	// TODO(mygo 1.0): ui.DialogBase takes a signal in 1.0, not a pointer: keep st.CommandPalette.Open in a *ui.Signal and pass it
	dlg := ui.DialogBase(&st.CommandPalette.Open, func(backdrop, panel ui.Element) {
		backdrop.
			Background(p.Scrim).
			Justify(s.Start).
			AlignItems(s.Center).
			Padding(72, theme.Space16, theme.Space16, theme.Space16)

		theme.ModalSurface(panel, p).
			Width(620).
			MaxHeight(460).
			Clip().
			Transition(theme.Enter(theme.EnterPop))

		// Keyboard navigation inside Command Palette
		if panel.OverlayShortcut(0, ui.KeyDown) && len(items) > 0 {
			st.CommandPalette.SelectedIndex = (st.CommandPalette.SelectedIndex + 1) % len(items)
		}
		if panel.OverlayShortcut(0, ui.KeyUp) && len(items) > 0 {
			st.CommandPalette.SelectedIndex = (st.CommandPalette.SelectedIndex - 1 + len(items)) % len(items)
		}
		if panel.OverlayShortcut(0, ui.KeyEnter) && len(items) > 0 {
			toExecute = items[st.CommandPalette.SelectedIndex].Run
		}

		// Search field: the palette's own edge is its border.
		ui.Row().Key("cmdk-header").
			Style(s.Width(s.Fill), s.Height(48), s.Padding(0, theme.Space16), s.Align(s.Center), s.Gap(10), s.NoShrink(true)).
			Children(func() {
				icon := "magnifyingglass"
				if strings.HasPrefix(strings.TrimSpace(st.CommandPalette.Query), ">") {
					icon = "chevron.right"
				}
				theme.Icon(icon, theme.IconRow, p.TextMuted)

				// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
				inp := theme.Field(c.Key("cmdk-input"), &st.CommandPalette.Query, theme.FieldSpec{Bare: true, Size: theme.SizeLarge}).
					Bind(&st.CommandPalette.InputHandle).
					Placeholder("Search threads, issues, PRs, settings, or type > for actions...").
					AutoFocus().
					Grow(1)
				if inp.Changed() {
					st.CommandPalette.SelectedIndex = 0
					if strings.HasPrefix(strings.TrimSpace(st.CommandPalette.Query), ">") {
						st.CommandPalette.Mode = state.CmdModeActions
					} else {
						st.CommandPalette.Mode = state.CmdModeSearch
					}
				}
				if inp.Submitted() && len(items) > 0 {
					toExecute = items[st.CommandPalette.SelectedIndex].Run
				}
				theme.Keycap("ESC")
			})

		theme.Divider()

		// Results list
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if len(items) == 0 {
			theme.EmptyState("magnifyingglass", "No matches", "Try another search term, key:value filter (status:, kind:), or > for actions.", nil)
		} else {
			ui.ScrollView().Key("cmdk-results").
				Style(s.Grow(1), s.Width(s.Fill), s.Padding(theme.Space6), s.Gap(1)).
				Children(func() {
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
								Padding(theme.Space6, 10, theme.Space4, 10)
						}
						selected := i == st.CommandPalette.SelectedIndex
						row := ui.ButtonBase().Key("cmdk-row-"+it.ID).
							Style(s.Width(s.Fill), s.Height(36), s.Padding(0, 10), s.Radius(theme.RowRadius), s.Align(s.Center), s.Gap(10), s.NoShrink(true)).
							Label(it.Title)

						fg := p.TextSecondary
						// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
						switch {
						case selected:
							// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
							row.Background(p.SurfaceElevated)
							fg = p.Text
						case row.Hovered():
							// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
							row.Background(p.Hover)
						}

						row.OnClick(func() {
							st.CloseCommandPalette()
							if it.Run != nil {
								it.Run()
							}
						})

						row.Children(func() {
							theme.Icon(it.Icon, theme.IconRow, fg)
							theme.Label(theme.Body, it.Title, fg).SingleLine().Shrink(1)
							if it.Subtitle != "" {
								theme.Label(theme.Small, it.Subtitle, p.TextMuted).SingleLine().Shrink(1)
							}
							ui.Box().Style(s.Grow(1))
							if it.Shortcut != "" {
								theme.Keycap(it.Shortcut)
							}
						})
					}
				})
		}

		theme.Divider()

		// Footer hint bar
		ui.Row().Key("cmdk-footer").
			Style(s.Width(s.Fill), s.Height(36), s.Padding(0, theme.Space16), s.Align(s.Center), s.Gap(theme.Space12), s.NoShrink(true)).
			Children(func() {
				hint := func(key, label string) {
					ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space6)).Children(func() {
						theme.Keycap(key)
						theme.Label(theme.Small, label, p.TextMuted).SingleLine()
					})
				}
				hint("↑↓", "Navigate")
				hint("↵", "Open")
				hint(">", "Actions")
				theme.Label(theme.Small, "kind: status: project:", p.TextFaint).SingleLine()
				ui.Box().Style(s.Grow(1))
				theme.Tabular(theme.Label(theme.Small, fmt.Sprintf("%d results", len(items)), p.TextFaint)).SingleLine()
			})
	}).Key("cmdk-dialog")

	if toExecute != nil {
		st.CloseCommandPalette()
		toExecute()
	}
	return dlg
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

func buildPaletteItems(st *state.AppState) []paletteItem {
	pq := parsePaletteQuery(st.CommandPalette.Query)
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
