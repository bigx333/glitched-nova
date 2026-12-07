package panes

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// ThreadTodosUpdateParams carries thread todo mutations over protocol.MethodThreadUpdate.
type ThreadTodosUpdateParams struct {
	ID    string              `json:"id"`
	Todos []protocol.TodoItem `json:"todos"`
}

// TODO(mygo 1.0): ui.Handle is gone: an ui.Element lasts as long as the element; keep it with .Ref(&el)
type overviewPaneState struct {
	loadedChildren bool
	loading        bool
	// showClosedPRs expands merged/closed rows in the Linked pull requests card.
	showClosedPRs  bool
	remoteChildren []protocol.Thread
	// syncedSeq is the st.ThreadsSeq the side fetches below were taken at;
	// a newer seq means some thread changed and children/crew are refetched.
	syncedSeq uint64
	// crew is the Captain roster from captain.crew.list. It includes
	// kind=subagent crew, which the desktop thread list never carries.
	crew        []protocol.Thread
	crewLoaded  bool
	crewErr     string
	newTodoText string
	showNewTodo bool
	todoInput   ui.Handle
}

func (m *Manager) overviewStateFor(key string) *overviewPaneState {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.overviews[key]; ok {
		return s
	}
	s := &overviewPaneState{}
	m.overviews[key] = s
	return s
}

func (m *Manager) renderOverview(st *state.AppState, threadID string, tab state.PaneTab, leafID string, _ bool) ui.Element {
	p := theme.Current()
	key := paneKey(threadID, tab.ID)
	os := m.overviewStateFor(key)
	scroll := m.scrollFor(key)
	th, _ := st.FindThread(threadID)

	// Fetch subagent children (and Captain crew) on open, then again whenever
	// the hub reports a thread change, so crew status stays live.
	isCaptain := th != nil && (th.Kind == protocol.ThreadKindCaptain || th.CaptainMeta != nil)
	if !os.loading && st.Backend != nil && (!os.loadedChildren || os.syncedSeq != st.ThreadsSeq || (isCaptain && !os.crewLoaded && os.crewErr == "")) {
		os.loading = true
		backend := st.Backend
		seq := st.ThreadsSeq
		go func() {
			// Separate deadlines so a slow children call can't starve the crew call.
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			var res protocol.ThreadChildrenResult
			err := backend.Call(ctx, protocol.MethodThreadChildren, protocol.IDParams{ID: threadID}, &res)
			cancel()
			var crewRes protocol.ThreadListResult
			var crewErr error
			if isCaptain {
				crewCtx, crewCancel := context.WithTimeout(context.Background(), 15*time.Second)
				crewErr = backend.Call(crewCtx, protocol.MethodCaptainCrewList, protocol.IDParams{ID: threadID}, &crewRes)
				crewCancel()
			}
			m.postUI(st, func() {
				os.loading = false
				os.loadedChildren = true
				os.syncedSeq = seq
				if err == nil {
					os.remoteChildren = res.Children
				}
				if isCaptain {
					if crewErr != nil {
						os.crewErr = crewErr.Error()
					} else {
						os.crew = crewRes.Threads
						os.crewErr = ""
						os.crewLoaded = true
					}
				}
			})
		}()
	}

	// TODO(mygo 1.0): .Background(p.Panel) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	root := ui.Column().Key("pane-overview-"+key).
		Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), style.Background(p.Panel))
	// The flag lives on the pane's root, so it starts over each time the
	// pane is shown again (tab re-selected, thread switched back to).
	// TODO(mygo 1.0): ui.Local is gone: make the state in the component with ui.NewSignal, and clean up with ui.OnCleanup
	shown := ui.Local(root, overviewShownKey{}, func() bool { return false })
	if m.pollOverviewPulls(st, threadID, th, !*shown) {
		*shown = true
	}

	open := func(kind state.PaneKind, title string) func() {
		return func() {
			st.OpenPaneTab(threadID, leafID, state.PaneTab{Kind: kind, Title: title, Closable: true})
		}
	}
	root.Children(func() {
		paneToolbar("ov-bar-"+key, func() {
			theme.Label(theme.SmallStrong, "Workspace Overview", p.TextMuted).Padding(0, theme.Space4).SingleLine()
			ui.Spacer()
			paneIconButton("ov-act-files-"+key, "folder", "Files", false).OnClick(open(state.PaneFiles, "Files"))
			paneIconButton("ov-act-diffs-"+key, "doc.on.doc", "Diffs", false).OnClick(open(state.PaneDiffs, "Diffs"))
			paneIconButton("ov-act-shell-"+key, "terminal", "Shell", false).OnClick(open(state.PaneShell, "Shell"))
			paneIconButton("ov-act-preview-"+key, "globe", "Preview", false).OnClick(open(state.PaneServicePreview, "Preview"))
			paneIconButton("ov-act-setup-"+key, "wrench.and.screwdriver", "Setup", false).OnClick(open(state.PaneSetup, "Setup"))
		})
		theme.Divider()

		ui.ScrollView().Key("ov-scroll-"+key).
			TrackScroll(scroll).
			Style(style.Grow(1), style.Width(style.Fill), style.Padding(theme.Space12, theme.Space8), style.Gap(theme.Space12)).
			Children(func() {
				if th != nil {
					renderOverviewSummaryCard(st, th, key)
					theme.Divider()
				}
				m.renderOverviewTodos(st, threadID, th, os, key)
				theme.Divider()
				renderOverviewSubagents(st, threadID, leafID, os, key)
				if isCaptainThread(th) {
					theme.Divider()
					renderOverviewCaptainCrew(st, threadID, leafID, th, os, key)
				}
				theme.Divider()
				renderOverviewLinkedPRs(st, threadID, leafID, th, os, key)
				theme.Divider()
				renderOverviewDriveSection(st, threadID, leafID, th, key)
			})
	})

	return root
}

// overviewSection lays out one Overview section: a quiet label, then its
// rows, or one muted line when it is empty.
func overviewSection(key string, label theme.SectionLabelSpec, empty string, rows func()) {
	p := theme.Current()
	ui.Column().Key(key).Style(style.Width(style.Fill), style.Gap(theme.Space2)).Children(func() {
		theme.SectionLabel(label)
		if rows == nil {
			theme.Label(theme.Small, empty, p.TextMuted).Padding(0, theme.Space8)
			return
		}
		rows()
	})
}

// overviewRow is a clickable Overview row: hover fill, title and trailing
// meta laid out by the caller.
func overviewRow(key string, indent float32) ui.Element {
	return theme.ListRow(key, theme.ListRowSpec{}).Padding(0, theme.Space8, 0, theme.Space8+indent)
}

func renderOverviewSummaryCard(st *state.AppState, th *protocol.Thread, key string) {
	p := theme.Current()
	ui.Column().Key("ov-summary-"+key).
		Style(style.Width(style.Fill), style.Padding(theme.Space4, theme.Space8), style.Gap(theme.Space8)).
		Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
				title := th.Title
				if title == "" {
					title = "Untitled Thread"
				}
				theme.Label(theme.Title, title, p.Text).Grow(1).Shrink(1).SingleLine()
				theme.TonalChip(threadStatusTone(th.Status), string(th.Status))
			})
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6), style.Wrap(true)).Children(func() {
				prop := func(icon, label string) {
					theme.Chip(theme.ChipSpec{Kind: theme.ChipNeutral, Icon: icon, Label: label})
				}
				hostID := resolveThreadHostID(st, th.ID)
				if st.IsRemoteHost(hostID) {
					hostIcon := "laptopcomputer"
					if h, ok := st.HostByID(hostID); ok && h.Kind == protocol.HostKindSandbox {
						if h.Sandbox != nil && h.Sandbox.ProviderID == protocol.SandboxProviderDocker {
							hostIcon = "shippingbox"
						} else {
							hostIcon = "cloud"
						}
					}
					prop(hostIcon, st.HostDisplayName(hostID))
				}
				if th.Branch != "" {
					prop("arrow.triangle.branch", th.Branch)
				}
				if th.ModelID != "" {
					prop("sparkles", th.ModelID)
				}
				if pr := projectForThread(st, th.ID); pr != nil {
					prop("folder", pr.Name)
				}
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if ds := th.DiffStat; ds != nil && (ds.FilesChanged > 0 || ds.Additions > 0 || ds.Deletions > 0) {
					// TODO(mygo 1.0): .Background(p.Hover) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.Height(20), style.Padding(0, theme.Space8), style.Radius(theme.PillRadius), style.Background(p.Hover), style.NoShrink(true)).Children(func() {
						theme.Tabular(theme.Label(theme.SmallStrong, fmt.Sprintf("%d files", ds.FilesChanged), p.TextSecondary)).SingleLine()
						diffStat(ds.Additions, ds.Deletions)
					})
				}
			})
		})
}

func (m *Manager) persistThreadTodos(st *state.AppState, threadID string, todos []protocol.TodoItem) {
	if st == nil || st.Backend == nil || threadID == "" {
		return
	}
	cloned := make([]protocol.TodoItem, len(todos))
	copy(cloned, todos)
	params := ThreadTodosUpdateParams{
		ID:    threadID,
		Todos: cloned,
	}
	backend := st.Backend
	apply := func(err error, updated protocol.Thread) {
		if err != nil {
			if !errors.Is(err, state.ErrBackendUnavailable) {
				st.PushToast(state.ToastError, "Failed to save todos", err.Error())
			}
			return
		}
		if updated.ID != "" && len(updated.Todos) > 0 {
			if th, ok := st.FindThread(threadID); ok && th != nil {
				th.Todos = slices.Clone(updated.Todos)
			}
		}
	}
	if st.Window() == nil {
		var updated protocol.Thread
		err := backend.Call(context.Background(), protocol.MethodThreadUpdate, params, &updated)
		apply(err, updated)
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		var updated protocol.Thread
		err := backend.Call(ctx, protocol.MethodThreadUpdate, params, &updated)
		m.postUI(st, func() {
			apply(err, updated)
		})
	}()
}

func (m *Manager) renderOverviewTodos(st *state.AppState, threadID string, th *protocol.Thread, os *overviewPaneState, key string) {
	c := ui.Current()
	p := theme.Current()
	var todos []protocol.TodoItem
	if th != nil {
		todos = th.Todos
	}
	doneCount := 0
	for _, td := range todos {
		if td.Status == "completed" {
			doneCount++
		}
	}
	count := ""
	if len(todos) > 0 {
		count = fmt.Sprintf("%d/%d", doneCount, len(todos))
	}
	label := theme.SectionLabelSpec{Title: "Todos", Count: count, Trailing: func() {
		paneIconButton("ov-add-todo-"+key, "plus", "Add", os.showNewTodo).OnClick(func() {
			os.showNewTodo = !os.showNewTodo
			if os.showNewTodo {
				os.todoInput.Focus()
			}
		})
	}}
	var rows func()
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if len(todos) > 0 || os.showNewTodo {
		rows = func() {
			if os.showNewTodo {
				ui.Row().Key("ov-todo-new-row-"+key).
					Style(style.Width(style.Fill), style.Padding(theme.Space2, theme.Space8), style.Gap(theme.Space6), style.Align(style.Center)).
					Children(func() {
						// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
						inp := theme.Field(c.Key("ov-todo-input-"+key), &os.newTodoText, theme.FieldSpec{Size: theme.SizeCompact}).
							Bind(&os.todoInput).
							Placeholder("Add thread todo...").
							Label("Add thread todo...").
							Grow(1)
						addFn := func() {
							txt := strings.TrimSpace(os.newTodoText)
							if txt == "" || th == nil {
								return
							}
							th.Todos = append(th.Todos, protocol.TodoItem{
								ID:     fmt.Sprintf("todo-%d", time.Now().UnixNano()),
								Title:  txt,
								Status: "pending",
							})
							os.newTodoText = ""
							os.showNewTodo = false
							m.persistThreadTodos(st, threadID, th.Todos)
						}
						inp.OnSubmit(addFn)
						paneButton("ov-todo-save-"+key, theme.ButtonPrimary, "checkmark", "Save", false).OnClick(addFn)
					})
			}
			for i := range todos {
				idx := i
				td := todos[i]
				checked := td.Status == "completed"
				// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
				row := ui.Row().Key(fmt.Sprintf("ov-todo-%s-%d-%s", key, idx, td.ID)).
					Style(style.Width(style.Fill), style.MinHeight(theme.RowHeight), style.Padding(theme.Space4, theme.Space4, theme.Space4, theme.Space8), style.Align(style.Center), style.Gap(theme.Space8), style.Radius(theme.RowRadius)).
					Transition(theme.HoverFade)
				// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
				if row.Hovered() {
					// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
					row.Background(p.Hover)
				}
				row.Children(func() {
					// TODO(mygo 1.0): ui.Checkbox takes a signal in 1.0, not a pointer: keep checked in a *ui.Signal and pass it
					cb := ui.Checkbox(&checked, "").Key(fmt.Sprintf("ov-todo-cb-%s-%d", key, idx)).
						Label("Toggle " + td.Title)
					cb.OnClick(func() {
						if th == nil || idx >= len(th.Todos) {
							return
						}
						if th.Todos[idx].Status == "completed" {
							th.Todos[idx].Status = "pending"
						} else {
							th.Todos[idx].Status = "completed"
						}
						m.persistThreadTodos(st, threadID, th.Todos)
					})
					textColor := p.Text
					if checked {
						textColor = p.TextMuted
					}
					theme.Label(theme.Body, td.Title, textColor).Grow(1).Shrink(1)
					if td.Status == "in_progress" {
						theme.TonalChip(theme.ToneAccent, "active")
					}
					paneIconButton(fmt.Sprintf("ov-todo-del-%s-%d-%s", key, idx, td.ID), "xmark", "Delete "+td.Title, false).OnClick(func() {
						if th == nil || idx < 0 || idx >= len(th.Todos) {
							return
						}
						th.Todos = slices.Delete(th.Todos, idx, idx+1)
						m.persistThreadTodos(st, threadID, th.Todos)
					})
				})
			}
		}
	}
	overviewSection("ov-todos-"+key, label, "No todos tracked for this thread yet.", rows)
}

func renderOverviewSubagents(st *state.AppState, threadID, leafID string, os *overviewPaneState, key string) {
	p := theme.Current()

	var crewIDs []string
	if th, ok := st.FindThread(threadID); ok && th.CaptainMeta != nil {
		crewIDs = th.CaptainMeta.CrewIDs
	}
	roots, childrenOf := overviewSubagents(threadID, crewIDs, os.crew, st.Threads, os.remoteChildren)
	count := ""
	if len(roots) > 0 {
		count = fmt.Sprintf("%d", len(roots))
	}
	var rows func()
	if len(roots) > 0 {
		rows = func() {
			var walk func(items []protocol.Thread, depth int)
			walk = func(items []protocol.Thread, depth int) {
				if depth > 3 {
					return
				}
				for _, child := range items {
					ch := child
					row := overviewRow(fmt.Sprintf("ov-sub-%s-%s", key, ch.ID), float32(depth)*theme.Space16)
					row.OnClick(func() {
						kind := state.PaneTask
						if ch.Kind == protocol.ThreadKindSideThread {
							kind = state.PaneSideThread
						}
						title := ch.Title
						if title == "" {
							title = "Task " + ch.ID
						}
						st.OpenPaneTab(threadID, leafID, state.PaneTab{
							Kind:       kind,
							Title:      title,
							ResourceID: ch.ID,
							Closable:   true,
						})
					})
					row.Children(func() {
						icon := "sparkles"
						if ch.Kind == protocol.ThreadKindSideThread {
							icon = "bubble.left.and.bubble.right"
						}
						if isCrewActive(ch) {
							theme.Spinner(theme.IconControl, p.Accent)
						} else {
							theme.Icon(icon, theme.IconControl, p.TextMuted)
						}
						title := ch.Title
						if title == "" {
							title = ch.ID
						}
						theme.Label(theme.Body, title, p.Text).Grow(1).Shrink(1).SingleLine()
						if st.IsRemoteHost(ch.HostID) {
							theme.NeutralChip(st.HostDisplayName(ch.HostID))
						}
						theme.TonalChip(threadStatusTone(ch.Status), string(ch.Status))
					})
					if depth < 3 {
						if grand := childrenOf(ch.ID); len(grand) > 0 {
							walk(grand, depth+1)
						}
					}
				}
			}
			walk(roots, 0)
		}
	}
	overviewSection("ov-subagents-"+key, theme.SectionLabelSpec{Title: "Subagents & tasks", Count: count}, "No nested subagents or side threads spawned.", rows)
}

// overviewSubagents returns the direct children listed in a thread's
// "Subagents & tasks" card plus a lookup for their descendants. It merges the
// synced cache with fetched thread.children (fetched wins), drops archived
// threads, and leaves out Captain crew, which the "Captain crew" card shows.
func overviewSubagents(threadID string, crewIDs []string, crew, cached, fetched []protocol.Thread) ([]protocol.Thread, func(string) []protocol.Thread) {
	byID := make(map[string]protocol.Thread, len(cached)+len(fetched))
	for _, t := range cached {
		byID[t.ID] = t
	}
	for _, t := range fetched {
		byID[t.ID] = t
	}
	byParent := make(map[string][]protocol.Thread)
	for _, t := range byID {
		if t.Archived || t.ParentThreadID == "" || t.ParentThreadID == t.ID {
			continue
		}
		byParent[t.ParentThreadID] = append(byParent[t.ParentThreadID], t)
	}
	for _, kids := range byParent {
		slices.SortFunc(kids, func(a, b protocol.Thread) int {
			return strings.Compare(a.ID, b.ID)
		})
	}
	isCrew := make(map[string]bool, len(crewIDs)+len(crew))
	for _, id := range crewIDs {
		isCrew[id] = true
	}
	for _, t := range crew {
		isCrew[t.ID] = true
	}
	var roots []protocol.Thread
	for _, t := range byParent[threadID] {
		if !isCrew[t.ID] && t.CaptainID != threadID {
			roots = append(roots, t)
		}
	}
	return roots, func(parentID string) []protocol.Thread { return byParent[parentID] }
}

// mergeCaptainCrew combines the fetched crew roster with any crew present in
// the synced thread cache. Cache entries win (they refresh on every hint);
// fetched-only entries (kind=subagent) keep their fetched data. Order follows
// the fetched roster, then cache-only crew.
func mergeCaptainCrew(captainID string, crewIDs []string, fetched, cached []protocol.Thread) []protocol.Thread {
	crewSet := make(map[string]bool, len(crewIDs))
	for _, cid := range crewIDs {
		crewSet[cid] = true
	}
	cacheByID := make(map[string]protocol.Thread)
	var cacheOrder []string
	for _, t := range cached {
		if t.ID == captainID || t.Archived || !(t.CaptainID == captainID || crewSet[t.ID]) {
			continue
		}
		if _, dup := cacheByID[t.ID]; !dup {
			cacheOrder = append(cacheOrder, t.ID)
		}
		cacheByID[t.ID] = t
	}
	seen := make(map[string]bool)
	var out []protocol.Thread
	archived := make(map[string]bool)
	for _, t := range cached {
		if t.Archived {
			archived[t.ID] = true
		}
	}
	for _, t := range fetched {
		if t.ID == "" || t.ID == captainID || seen[t.ID] || t.Archived || archived[t.ID] {
			continue
		}
		seen[t.ID] = true
		if ct, ok := cacheByID[t.ID]; ok {
			t = ct
		}
		out = append(out, t)
	}
	for _, id := range cacheOrder {
		if !seen[id] {
			seen[id] = true
			out = append(out, cacheByID[id])
		}
	}
	return out
}

func isCrewActive(t protocol.Thread) bool {
	return t.Status == protocol.ThreadStatusWorking || t.Status == protocol.ThreadStatusWaiting
}

func renderOverviewCaptainCrew(st *state.AppState, threadID, leafID string, th *protocol.Thread, os *overviewPaneState, key string) {
	p := theme.Current()
	var crewIDs []string
	if th.CaptainMeta != nil {
		crewIDs = th.CaptainMeta.CrewIDs
	}
	crew := mergeCaptainCrew(threadID, crewIDs, os.crew, st.Threads)
	active := 0
	for _, t := range crew {
		if isCrewActive(t) {
			active++
		}
	}
	// Still waiting on the first roster fetch while the Captain reports more
	// crew than we can resolve (subagent crew only arrive via the roster).
	pending := !os.crewLoaded && os.crewErr == "" && len(crewIDs) > len(crew)
	retry := func() {
		os.crewErr = ""
		os.loadedChildren = false
	}
	var rows func()
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if os.crewErr != "" || len(crew) > 0 || pending {
		rows = func() {
			// Errors are surfaced even when (possibly stale) rows exist.
			if os.crewErr != "" {
				ui.Row().Style(style.Width(style.Fill), style.Padding(0, theme.Space4, 0, theme.Space8), style.Height(theme.RowHeight), style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
					theme.Icon("exclamationmark.triangle", theme.IconControl, p.DangerInk)
					theme.Label(theme.Small, "Couldn't load crew: "+os.crewErr, p.DangerInk).Grow(1).Shrink(1).SingleLine()
					compactButton("ov-crew-retry-"+key, "arrow.clockwise", "Retry", false).OnClick(retry)
				})
			}
			for _, member := range crew {
				mb := member
				title := mb.Title
				if title == "" {
					title = mb.ID
				}
				row := overviewRow("ov-crew-row-"+key+"-"+mb.ID, 0)
				row.OnClick(func() {
					kind := state.PaneTask
					if mb.Kind == protocol.ThreadKindSideThread {
						kind = state.PaneSideThread
					}
					st.OpenPaneTab(threadID, leafID, state.PaneTab{
						Kind:       kind,
						Title:      title,
						ResourceID: mb.ID,
						Closable:   true,
					})
				})
				row.Children(func() {
					if isCrewActive(mb) {
						theme.Spinner(theme.IconControl, p.Accent)
					} else {
						theme.Icon("person.crop.circle", theme.IconControl, p.TextMuted)
					}
					theme.Label(theme.Body, title, p.Text).Grow(1).Shrink(1).SingleLine()
					if st.IsRemoteHost(mb.HostID) {
						theme.NeutralChip(st.HostDisplayName(mb.HostID))
					}
					theme.TonalChip(threadStatusTone(mb.Status), string(mb.Status))
				})
			}
			if pending {
				ui.Row().Style(style.Padding(0, theme.Space8), style.Height(theme.RowHeight), style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
					theme.Spinner(12, p.TextMuted)
					theme.Label(theme.Small, "Loading crew…", p.TextMuted)
				})
			}
		}
	}
	count := ""
	if !pending {
		count = fmt.Sprintf("%d", len(crew))
	}
	label := theme.SectionLabelSpec{Title: "Captain crew", Count: count, Trailing: func() {
		if active > 0 {
			theme.TonalChip(theme.ToneAccent, fmt.Sprintf("%d working", active))
		}
		paneIconButton("ov-cap-issues-"+key, "circle.inset.filled", "Issues", false).OnClick(func() {
			st.OpenPaneTab(threadID, leafID, state.PaneTab{
				Kind:       state.PaneCaptainIssues,
				Title:      "Captain issues",
				ResourceID: threadID,
				Closable:   true,
			})
		})
	}}
	overviewSection("ov-crew-"+key, label, "No crew threads assigned to this Captain yet.", rows)
}

func isCaptainThread(th *protocol.Thread) bool {
	return th != nil && (th.Kind == protocol.ThreadKindCaptain || th.CaptainMeta != nil)
}

// captainPullOwners returns the Captain's direct children and crew from every
// source the Overview has. Subagent-kind crew never reach the thread cache, so
// thread.children and the crew roster are needed too. The cache copy of a
// thread wins over a fetched one.
func captainPullOwners(captain *protocol.Thread, cached, children, roster []protocol.Thread) []protocol.Thread {
	member := make(map[string]bool)
	if captain.CaptainMeta != nil {
		for _, id := range captain.CaptainMeta.CrewIDs {
			member[id] = true
		}
	}
	for _, t := range children {
		member[t.ID] = true
	}
	for _, t := range roster {
		member[t.ID] = true
	}
	seen := map[string]bool{captain.ID: true}
	var out []protocol.Thread
	for _, src := range [][]protocol.Thread{cached, children, roster} {
		for _, t := range src {
			if t.ID == "" || seen[t.ID] {
				continue
			}
			if member[t.ID] || t.ParentThreadID == captain.ID || t.CaptainID == captain.ID {
				seen[t.ID] = true
				out = append(out, t)
			}
		}
	}
	return out
}

// linkedPull is a PR shown on a thread's Overview. Source is the crew thread
// that owns it, or nil when it belongs to the viewed thread itself.
type linkedPull struct {
	PR     protocol.PullRequest
	Source *protocol.Thread
}

// overviewLinkedPulls collects PRs owned by the thread and, for a Captain, by
// the given crew and children (see captainPullOwners). A PR is owned by a thread when the hub linked
// it there or its head branch is the thread's branch. Open PRs sort first.
func overviewLinkedPulls(pulls []protocol.PullRequest, threadID string, th *protocol.Thread, crew []protocol.Thread) []linkedPull {
	type owner struct {
		thread *protocol.Thread
		source *protocol.Thread
	}
	owners := []owner{{thread: th}}
	for i := range crew {
		owners = append(owners, owner{thread: &crew[i], source: &crew[i]})
	}
	owns := func(o owner, pr protocol.PullRequest) bool {
		id := threadID
		if o.thread != nil {
			id = o.thread.ID
		}
		if pr.LinkedThreadID != "" {
			return pr.LinkedThreadID == id
		}
		t := o.thread
		if t == nil || t.Branch == "" || pr.HeadBranch != t.Branch {
			return false
		}
		return pr.ProjectID == "" || t.ProjectID == "" || pr.ProjectID == t.ProjectID
	}

	var out []linkedPull
	for _, pr := range pulls {
		for _, o := range owners {
			if owns(o, pr) {
				out = append(out, linkedPull{PR: pr, Source: o.source})
				break
			}
		}
	}
	slices.SortStableFunc(out, func(a, b linkedPull) int {
		if oa, ob := isPullOpen(a.PR.State), isPullOpen(b.PR.State); oa != ob {
			if oa {
				return -1
			}
			return 1
		}
		return b.PR.UpdatedAt.Compare(a.PR.UpdatedAt)
	})
	return out
}

func renderOverviewLinkedPRs(st *state.AppState, threadID, leafID string, th *protocol.Thread, os *overviewPaneState, key string) {
	p := theme.Current()
	var crew []protocol.Thread
	if isCaptainThread(th) {
		crew = captainPullOwners(th, st.Threads, os.remoteChildren, os.crew)
	}
	linked := overviewLinkedPulls(st.Pulls, threadID, th, crew)
	// overviewLinkedPulls sorts open/draft first, so this splits the list.
	nOpen := slices.IndexFunc(linked, func(lp linkedPull) bool { return !isPullOpen(lp.PR.State) })
	if nOpen < 0 {
		nOpen = len(linked)
	}
	open, closed := linked[:nOpen], linked[nOpen:]
	renderRow := func(lp linkedPull) {
		item := lp.PR
		source := lp.Source
		row := overviewRow("ov-pr-"+key+"-"+item.ID, 0)
		row.OnClick(func() {
			st.OpenPaneTab(threadID, leafID, state.PaneTab{
				Kind:       state.PanePR,
				Title:      fmt.Sprintf("PR #%d", item.Number),
				ResourceID: item.ID,
				Closable:   true,
			})
		})
		row.Children(func() {
			theme.Icon("arrow.triangle.pull", theme.IconControl, pullStateTone(p, item.State).Solid)
			theme.Label(theme.Body, fmt.Sprintf("#%d %s", item.Number, item.Title), p.Text).Grow(1).Shrink(1).SingleLine()
			if source != nil {
				theme.Label(theme.Small, crewLabel(source), p.TextMuted).SingleLine().MaxWidth(160)
			}
			diffStat(item.Additions, item.Deletions)
			pullStateChip(item.State)
		})
	}

	var rows func()
	if len(linked) > 0 {
		rows = func() {
			for _, lp := range open {
				renderRow(lp)
			}
			if len(closed) == 0 {
				return
			}
			label, icon := fmt.Sprintf("Show %d merged/closed", len(closed)), "chevron.right"
			if os.showClosedPRs {
				label, icon = "Hide merged/closed", "chevron.down"
			}
			toggle := overviewRow("ov-pr-toggle-"+key, 0).Style(style.Gap(theme.Space6))
			toggle.OnClick(func() { os.showClosedPRs = !os.showClosedPRs })
			toggle.Children(func() {
				theme.Icon(icon, 11, p.TextMuted)
				theme.Label(theme.Small, label, p.TextMuted).SingleLine()
			})
			if os.showClosedPRs {
				for _, lp := range closed {
					renderRow(lp)
				}
			}
		}
	}
	// The count is of open and draft PRs; merged and closed are counted on the toggle row.
	count := ""
	if len(open) > 0 {
		count = fmt.Sprintf("%d", len(open))
	}
	empty := "No pull requests linked to this branch."
	if th != nil && th.ProjectID != "" {
		if ps := st.ProjectPullsSync(th.ProjectID); ps.FetchedAt.IsZero() {
			switch {
			case ps.Loading:
				empty = overviewPullsLoadingText
			case ps.Failures > 0:
				empty = overviewPullsFailedText
			}
		}
	}
	overviewSection("ov-prs-"+key, theme.SectionLabelSpec{Title: "Linked pull requests", Count: count}, empty, rows)
}

func renderOverviewDriveSection(st *state.AppState, threadID, leafID string, th *protocol.Thread, key string) {
	p := theme.Current()
	var vols []protocol.DriveVolume
	for _, v := range st.DriveVolumes {
		if v.ScopeID == threadID || (th != nil && th.ProjectID != "" && v.ScopeID == th.ProjectID) || v.Scope == protocol.DriveScopeUser {
			vols = append(vols, v)
		}
	}

	count := ""
	if len(vols) > 0 {
		count = fmt.Sprintf("%d", len(vols))
	}
	var rows func()
	if len(vols) > 0 {
		rows = func() {
			for _, vol := range vols {
				v := vol
				row := overviewRow("ov-drv-"+key+"-"+v.ID, 0)
				row.OnClick(func() {
					st.OpenPaneTab(threadID, leafID, state.PaneTab{
						Kind:       state.PaneFiles,
						Title:      "Files",
						ResourceID: v.ID,
						Closable:   true,
					})
				})
				row.Children(func() {
					theme.Icon("externaldrive", theme.IconControl, p.TextMuted)
					theme.Label(theme.Body, v.Name, p.Text).Grow(1).Shrink(1).SingleLine()
					theme.Tabular(theme.Label(theme.Small, fmt.Sprintf("v%d · %d files", v.CurrentVersion, v.FileCount), p.TextMuted)).SingleLine()
				})
			}
		}
	}
	overviewSection("ov-drive-"+key, theme.SectionLabelSpec{Title: "Recent Drive volumes", Count: count}, "No Drive volumes attached.", rows)
}

func threadStatusTone(s protocol.ThreadStatus) theme.Tone {
	switch s {
	case protocol.ThreadStatusWorking:
		return theme.ToneAccent
	case protocol.ThreadStatusWaiting:
		return theme.ToneWarning
	case protocol.ThreadStatusError:
		return theme.ToneDanger
	}
	return theme.ToneNeutral
}

// pullStateTone is the tone of a pull request state: merged takes the
// palette's Complete hue.
func pullStateTone(p theme.Palette, s protocol.PullState) theme.ToneColors {
	switch s {
	case protocol.PullStateOpen:
		return p.Tone(theme.ToneSuccess)
	case protocol.PullStateMerged:
		return p.Tint(p.Complete)
	case protocol.PullStateClosed:
		return p.Tone(theme.ToneDanger)
	}
	return p.Tone(theme.ToneNeutral)
}

// pullStateChip is a tonal chip naming a pull request state.
func pullStateChip(s protocol.PullState) ui.Element {
	p := theme.Current()
	spec := theme.ChipSpec{Kind: theme.ChipTonal, Label: string(s)}
	switch s {
	case protocol.PullStateOpen:
		spec.Tone = theme.ToneSuccess
	case protocol.PullStateMerged:
		spec.Hue = p.Complete
	case protocol.PullStateClosed:
		spec.Tone = theme.ToneDanger
	}
	return theme.Chip(spec)
}

// pullsRetryDelay is 5s doubling per consecutive failure, capped at 2m.
func pullsRetryDelay(failures int) time.Duration {
	d := 5 * time.Second
	for i := 1; i < failures && d < 2*time.Minute; i++ {
		d *= 2
	}
	return min(d, 2*time.Minute)
}

func isPullOpen(s protocol.PullState) bool {
	return s == protocol.PullStateOpen || s == protocol.PullStateDraft
}

func crewLabel(t *protocol.Thread) string {
	if t.Title != "" {
		return t.Title
	}
	return t.ID
}

const (
	// overviewPullsRefreshInterval is how often a visible Overview in the
	// active window refetches its project's PRs, so merges made elsewhere
	// show up.
	overviewPullsRefreshInterval = 60 * time.Second
	// overviewPullsReshowMinAge is how old a project's last fetch must be for
	// showing a pane anew to refetch, so clicking through threads does not
	// run gh for each.
	overviewPullsReshowMinAge = 15 * time.Second
	// overviewPullsLoadingText stands in for the empty state until a
	// project's first fetch lands.
	overviewPullsLoadingText = "Loading pull requests…"
	// overviewPullsFailedText stands in for the empty state while a
	// project's first fetch has failed and its retry waits.
	overviewPullsFailedText = "Couldn't load pull requests."
)

type overviewShownKey struct{}

// pollOverviewPulls keeps the Linked pull requests card current for local
// threads; the hub links each PR to its owning thread. The poll is the
// project's (st.ProjectPullsSync), shared by every pane showing one of its
// threads, so they join one fetch. It runs only while a pane renders in the
// active window: a pane shown anew fetches once the last fetch is
// overviewPullsReshowMinAge old, and a visible one every
// overviewPullsRefreshInterval. Failures back off from when they land, and
// a permanent RPC error stops the poll until a hub switch. Activation
// redraws a frame that read WindowActive, so no timer is kept while the
// window is in the background; only a project's first load runs while it is
// inactive. It reports false when a refresh waits for activation, so a
// re-show is not used up meanwhile.
func (m *Manager) pollOverviewPulls(st *state.AppState, threadID string, th *protocol.Thread, reshown bool) bool {
	c := ui.Current()
	if th == nil || th.ProjectID == "" || st.Backend == nil || st.IsRemoteHost(resolveThreadHostID(st, threadID)) {
		return true
	}
	projectID := th.ProjectID
	ps := st.ProjectPullsSync(projectID)
	if ps.Loading || ps.Stopped {
		return true
	}
	// The first load runs whatever the window's state, since the card has
	// nothing to show until it lands; refreshes wait for an active window.
	// TODO(mygo 1.0): c.WindowActive() returns a ui.Reader[bool] in 1.0: read it with Get in a binding to follow it
	if initial := ps.FetchedAt.IsZero() && ps.Failures == 0; !initial && !c.WindowActive() {
		return false
	}
	now := c.Now()
	if now.Before(ps.RetryAt) {
		// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
		c.After(ps.RetryAt.Sub(now))
		return true
	}
	if ps.Failures == 0 && !ps.FetchedAt.IsZero() {
		minAge := overviewPullsRefreshInterval
		if reshown {
			minAge = overviewPullsReshowMinAge
		}
		if now.Sub(ps.FetchedAt) < minAge {
			// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
			c.After(ps.FetchedAt.Add(overviewPullsRefreshInterval).Sub(now))
			return true
		}
	}

	ps.Loading = true
	backend := st.Backend
	gen, created := st.PullsGen(), st.PullsCreated()
	params := protocol.PRListParams{ProjectID: projectID}
	started := time.Now()
	go func() {
		// Bounded so a hung gh still reaches the retry path below.
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		res, err := backend.ListPulls(ctx, params)
		cancel()
		m.postUI(st, func() {
			// A hub switch since the call: the answer belongs to the old hub.
			if gen != st.PullsGen() {
				return
			}
			// On the UI clock, when the answer lands, however long the call took.
			applied := now.Add(time.Since(started))
			ps.Loading = false
			switch {
			case isPermanentPullsError(err):
				ps.Failures = 0
				ps.Stopped = true
			case err != nil:
				ps.Failures++
				ps.RetryAt = applied.Add(pullsRetryDelay(ps.Failures))
			case created != st.PullsCreated():
				// A PR created meanwhile may be missing from this list: merge
				// to keep it, and leave FetchedAt at the last full list so the
				// next due poll replaces.
				ps.Failures = 0
				st.MergePulls(res.Pulls)
			default:
				ps.Failures = 0
				ps.FetchedAt = applied
				st.ReplaceRepoPulls(projectID, res.Pulls)
			}
		})
	}()
	return true
}

// isPermanentPullsError reports a pr.list failure retrying cannot fix: a
// permanent RPC error, or the hub's non-retryable unavailable for gh missing,
// signed out or without a GitHub repository. Other gh failures arrive as
// git_error and are retried.
func isPermanentPullsError(err error) bool {
	var rpcErr *protocol.RPCError
	return state.IsPermanentRPCError(err) ||
		errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrCodeUnavailable && !rpcErr.Retryable
}
